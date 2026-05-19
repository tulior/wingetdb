package main

import (
	"bytes"
	"embed"
	"encoding/json"
	"encoding/xml"
	"flag"
	"fmt"
	"html/template"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"runtime/pprof"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

const (
	siteName                 = "wingetdb"
	siteDomain               = "winget.tulio.org"
	baseURL                  = "https://" + siteDomain
	sourceRepoURL            = "https://github.com/tulior/wingetdb"
	upstreamRepoURL          = "https://github.com/microsoft/winget-pkgs"
	authorName               = "Túlio Ribeiro"
	authorURL                = "https://tulio.org/"
	enUSLocaleManifestSuffix = ".locale.en-US.yaml"
	localeManifestSuffix     = ".yaml"
	localeManifestMarker     = ".locale."
	maxHistoryRows           = 20
	maxPageBytes             = 20 * 1024
	packageTemplateName      = "package.html"
	indexTemplateName        = "index.html"
	previewImagePath         = "og-image.png"
	previewImageURL          = baseURL + "/assets/" + previewImagePath
	faviconPath              = "favicon.ico"
	debugTimestampSamplePath = "manifests/p/PostgreSQL/PostgreSQL/18/18.3-3/PostgreSQL.PostgreSQL.18.locale.en-US.yaml"
)

type localeManifest struct {
	PackageIdentifier string   `yaml:"PackageIdentifier"`
	PackageName       string   `yaml:"PackageName"`
	Publisher         string   `yaml:"Publisher"`
	PublisherURL      string   `yaml:"PublisherUrl"`
	SupportURL        string   `yaml:"PublisherSupportUrl"`
	PackageURL        string   `yaml:"PackageUrl"`
	License           string   `yaml:"License"`
	LicenseURL        string   `yaml:"LicenseUrl"`
	ShortDescription  string   `yaml:"ShortDescription"`
	Description       string   `yaml:"Description"`
	Tags              []string `yaml:"Tags"`
	ReleaseNotes      string   `yaml:"ReleaseNotes"`
	ReleaseNotesURL   string   `yaml:"ReleaseNotesUrl"`
}

type packageJob struct {
	id       string
	versions []versionDir
}

type versionDir struct {
	name             string
	path             string
	localePath       string
	tokens           []versionToken
	fallbackLocale   bool
	manifest         localeManifest
	updatedAt        string
	updatedAtDisplay string
}

type versionEntry struct {
	Version          string
	UpdatedAt        string
	UpdatedAtDisplay string
	Notes            string
	ReleaseNotesURL  string
}

type pageData struct {
	AssetBase          string
	SiteName           string
	CanonicalURL       string
	SourceRepoURL      string
	UpstreamRepoURL    string
	AuthorName         string
	AuthorURL          string
	ID                 string
	PathID             string
	Initial            string
	Name               string
	Publisher          string
	PublisherURL       string
	SupportURL         string
	HomepageURL        string
	License            string
	LicenseURL         string
	ShortDescription   string
	Description        string
	Tags               []string
	Version            string
	UpdatedAt          string
	UpdatedAtDisplay   string
	ReleaseNotes       string
	ReleaseNotesURL    string
	History            []versionEntry
	GeneratedAt        string
	GeneratedAtDisplay string
	MetaDescription    string
	JSONLD             template.JS
	PreviewImageURL    string
	InstallCommand     string
	UpgradeCommand     string
	UninstallCommand   string
}

type indexData struct {
	AssetBase          string
	SiteName           string
	CanonicalURL       string
	SourceRepoURL      string
	UpstreamRepoURL    string
	AuthorName         string
	AuthorURL          string
	GeneratedAt        string
	GeneratedAtDisplay string
	PackageCount       int
	ManifestCount      int
	VersionCount       int
	LatestUpdates      []pageData
	PreviewImageURL    string
}

type searchIndexRecord struct {
	ID               string   `json:"i"`
	Name             string   `json:"n"`
	Publisher        string   `json:"p"`
	Version          string   `json:"v"`
	ShortDescription string   `json:"d"`
	Tags             []string `json:"t"`
	UpdatedAt        string   `json:"u"`
	Href             string   `json:"h"`
}

type sitemapURLSet struct {
	XMLName xml.Name     `xml:"urlset"`
	XMLNS   string       `xml:"xmlns,attr"`
	URLs    []sitemapURL `xml:"url"`
}

type sitemapURL struct {
	Loc     string `xml:"loc"`
	LastMod string `xml:"lastmod,omitempty"`
}

type selectedLocale struct {
	versionDir       string
	versionName      string
	localePath       string
	fallbackLocale   bool
	updatedAt        string
	updatedAtDisplay string
}

type generatorStats struct {
	packageJobs                   atomic.Int64
	packagesGenerated             atomic.Int64
	localeManifestFilesDiscovered atomic.Int64
	versionCandidates             atomic.Int64
	selectedLocaleManifests       atomic.Int64
	fallbackLocaleVersions        atomic.Int64
	localeManifestsParsed         atomic.Int64
	skippedPackages               atomic.Int64
	timestampsResolved            atomic.Int64
	timestampsMissing             atomic.Int64
}

type timestampStats struct {
	wanted            int
	resolved          int
	missing           int
	shallowBoundaries int
}

//go:embed templates/package.html templates/index.html assets/favicon.ico assets/og-image.png static/app.css static/app.js static/search.js
var templateFiles embed.FS

var templates = template.Must(template.New("wingetdb").ParseFS(
	templateFiles,
	"templates/"+packageTemplateName,
	"templates/"+indexTemplateName,
))

func main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "wingetgen: %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	start := time.Now()
	source := flag.String("source", "winget-pkgs", "path to winget-pkgs checkout")
	out := flag.String("out", "site", "output directory")
	limit := flag.Int("limit", 100, "maximum package directories to process; use 0 for all")
	workers := flag.Int("workers", runtime.GOMAXPROCS(0), "number of package workers")
	cpuProfile := flag.String("cpuprofile", "", "write CPU profile to path")
	memProfile := flag.String("memprofile", "", "write heap profile to path")
	debugTimestamps := flag.Bool("debug-timestamps", false, "print Git timestamp resolver diagnostics")
	flag.Parse()

	if *workers <= 0 {
		return fmt.Errorf("--workers must be > 0")
	}

	cpuFile, err := startCPUProfile(*cpuProfile)
	if err != nil {
		return err
	}
	if cpuFile != nil {
		defer func() {
			pprof.StopCPUProfile()
			_ = cpuFile.Close()
		}()
	}

	stats := &generatorStats{}
	jobs := collectPackageJobsWithTimestampDebug(*source, *limit, stats, *debugTimestamps || os.Getenv("PROFILE_WORKFLOW") == "1")
	generatedAt := time.Now().UTC().Format(time.RFC3339)
	generatedAtDisplay := displayTimestamp(generatedAt)
	pages := processJobs(jobs, generatedAt, generatedAtDisplay, *workers, stats)

	sort.Slice(pages, func(i, j int) bool {
		left := strings.ToLower(pages[i].ID)
		right := strings.ToLower(pages[j].ID)
		if left == right {
			return pages[i].ID < pages[j].ID
		}
		return left < right
	})

	if err := os.MkdirAll(*out, 0755); err != nil {
		return fmt.Errorf("create output directory %q: %w", *out, err)
	}
	if err := writeStaticAssets(*out); err != nil {
		return err
	}
	if err := writeCNAME(*out); err != nil {
		return err
	}
	if err := writeRobots(*out); err != nil {
		return err
	}
	if err := writeLLMs(*out); err != nil {
		return err
	}
	for _, page := range pages {
		if err := writePackagePage(*out, page); err != nil {
			return err
		}
	}

	index := indexData{
		AssetBase:          "./assets/",
		SiteName:           siteName,
		CanonicalURL:       baseURL + "/",
		SourceRepoURL:      sourceRepoURL,
		UpstreamRepoURL:    upstreamRepoURL,
		AuthorName:         authorName,
		AuthorURL:          authorURL,
		GeneratedAt:        generatedAt,
		GeneratedAtDisplay: generatedAtDisplay,
		PackageCount:       len(pages),
		ManifestCount:      int(stats.localeManifestFilesDiscovered.Load()),
		VersionCount:       int(stats.selectedLocaleManifests.Load()),
		LatestUpdates:      latestUpdates(pages, 12),
		PreviewImageURL:    previewImageURL,
	}
	if err := writeIndex(*out, index); err != nil {
		return err
	}
	if err := writeSearchIndex(*out, pages); err != nil {
		return err
	}
	if err := writeSitemap(*out, pages); err != nil {
		return err
	}
	if err := writeMemoryProfile(*memProfile); err != nil {
		return err
	}

	printStats(stats, time.Since(start))
	return nil
}

func startCPUProfile(path string) (*os.File, error) {
	if path == "" {
		return nil, nil
	}
	file, err := os.Create(path)
	if err != nil {
		return nil, fmt.Errorf("create CPU profile %q: %w", path, err)
	}
	if err := pprof.StartCPUProfile(file); err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("start CPU profile %q: %w", path, err)
	}
	return file, nil
}

func writeMemoryProfile(path string) error {
	if path == "" {
		return nil
	}
	runtime.GC()
	file, err := os.Create(path)
	if err != nil {
		return fmt.Errorf("create memory profile %q: %w", path, err)
	}
	if err := pprof.WriteHeapProfile(file); err != nil {
		_ = file.Close()
		return fmt.Errorf("write memory profile %q: %w", path, err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("close memory profile %q: %w", path, err)
	}
	return nil
}

func printStats(stats *generatorStats, duration time.Duration) {
	fmt.Fprintf(
		os.Stderr,
		"wingetgen: package_jobs=%d packages_generated=%d locale_manifest_files_discovered=%d version_candidates=%d selected_locale_manifests=%d fallback_locale_versions=%d locale_manifests_parsed=%d skipped_packages=%d timestamps_resolved=%d timestamps_missing=%d duration=%s\n",
		stats.packageJobs.Load(),
		stats.packagesGenerated.Load(),
		stats.localeManifestFilesDiscovered.Load(),
		stats.versionCandidates.Load(),
		stats.selectedLocaleManifests.Load(),
		stats.fallbackLocaleVersions.Load(),
		stats.localeManifestsParsed.Load(),
		stats.skippedPackages.Load(),
		stats.timestampsResolved.Load(),
		stats.timestampsMissing.Load(),
		duration.Round(time.Millisecond),
	)
}

func collectPackageJobs(source string, limit int, stats *generatorStats) []packageJob {
	return collectPackageJobsWithTimestampDebug(source, limit, stats, false)
}

func collectPackageJobsWithTimestampDebug(source string, limit int, stats *generatorStats, debugTimestamps bool) []packageJob {
	selectedLocales := discoverSelectedLocales(source, stats)
	selectedPaths := make([]string, 0, len(selectedLocales))
	for _, selected := range selectedLocales {
		selectedPaths = append(selectedPaths, selected.localePath)
	}

	timestamps, timestampStats := loadGitTimestampsWithDebug(source, selectedPaths, debugTimestamps)
	stats.timestampsResolved.Store(int64(timestampStats.resolved))
	stats.timestampsMissing.Store(int64(timestampStats.missing))

	groups := make(map[string][]versionDir)
	for _, selected := range selectedLocales {
		relativePath := manifestRelPath(source, selected.localePath)
		if relativePath != "" {
			if updatedAt, ok := timestamps[relativePath]; ok && updatedAt != "" {
				selected.updatedAt = updatedAt
				selected.updatedAtDisplay = displayTimestamp(updatedAt)
			} else {
				selected.updatedAt = ""
				selected.updatedAtDisplay = ""
			}
		}

		manifest, ok := readLocaleManifest(selected.localePath)
		if !ok {
			continue
		}
		stats.localeManifestsParsed.Add(1)

		id := firstNonEmpty(manifest.PackageIdentifier, packageIDFromLocaleFilename(selected.localePath))
		if id == "" {
			continue
		}

		groups[id] = append(groups[id], versionDir{
			name:             selected.versionName,
			path:             selected.versionDir,
			localePath:       selected.localePath,
			tokens:           tokenizeComparableVersion(selected.versionName),
			fallbackLocale:   selected.fallbackLocale,
			manifest:         manifest,
			updatedAt:        selected.updatedAt,
			updatedAtDisplay: selected.updatedAtDisplay,
		})
	}

	jobs := make([]packageJob, 0, len(groups))
	for id, versions := range groups {
		sortVersions(versions)
		jobs = append(jobs, packageJob{
			id:       id,
			versions: versions,
		})
	}

	sort.Slice(jobs, func(i, j int) bool {
		left := strings.ToLower(jobs[i].id)
		right := strings.ToLower(jobs[j].id)
		if left == right {
			return jobs[i].id < jobs[j].id
		}
		return left < right
	})

	if limit > 0 && len(jobs) > limit {
		jobs = jobs[:limit]
	}
	stats.packageJobs.Store(int64(len(jobs)))
	return jobs
}

func discoverSelectedLocales(source string, stats *generatorStats) []selectedLocale {
	manifestsDir := filepath.Join(source, "manifests")
	byVersionDir := make(map[string][]string)

	_ = filepath.WalkDir(manifestsDir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return nil
		}
		if !isLocaleManifestFile(entry.Name()) {
			return nil
		}

		stats.localeManifestFilesDiscovered.Add(1)
		versionDir := filepath.Dir(path)
		byVersionDir[versionDir] = append(byVersionDir[versionDir], path)
		return nil
	})

	versionDirs := make([]string, 0, len(byVersionDir))
	for versionDir := range byVersionDir {
		versionDirs = append(versionDirs, versionDir)
	}
	sort.Strings(versionDirs)

	selected := make([]selectedLocale, 0, len(versionDirs))
	for _, versionDir := range versionDirs {
		localePath, fallback := chooseLocaleManifest(byVersionDir[versionDir])
		if localePath == "" {
			continue
		}

		stats.versionCandidates.Add(1)
		stats.selectedLocaleManifests.Add(1)
		if fallback {
			stats.fallbackLocaleVersions.Add(1)
		}

		selected = append(selected, selectedLocale{
			versionDir:     versionDir,
			versionName:    filepath.Base(versionDir),
			localePath:     localePath,
			fallbackLocale: fallback,
		})
	}
	return selected
}

func isLocaleManifestFile(name string) bool {
	return strings.Contains(name, localeManifestMarker) && strings.HasSuffix(name, localeManifestSuffix)
}

func chooseLocaleManifest(paths []string) (string, bool) {
	sort.Slice(paths, func(i, j int) bool {
		left := filepath.Base(paths[i])
		right := filepath.Base(paths[j])
		if left == right {
			return paths[i] < paths[j]
		}
		return left < right
	})

	for _, path := range paths {
		if strings.HasSuffix(filepath.Base(path), enUSLocaleManifestSuffix) {
			return path, false
		}
	}
	if len(paths) == 0 {
		return "", false
	}
	return paths[0], true
}

func packageIDFromLocaleFilename(path string) string {
	name := filepath.Base(path)
	if idx := strings.Index(name, localeManifestMarker); idx > 0 {
		return strings.TrimSpace(name[:idx])
	}
	return strings.TrimSpace(strings.TrimSuffix(name, localeManifestSuffix))
}

func loadGitTimestamps(source string, selectedLocalePaths []string) (map[string]string, timestampStats) {
	return loadGitTimestampsWithDebug(source, selectedLocalePaths, false)
}

func loadGitTimestampsWithDebug(source string, selectedLocalePaths []string, debug bool) (map[string]string, timestampStats) {
	timestamps := make(map[string]string)
	wanted := buildWantedTimestampPaths(source, selectedLocalePaths)
	stats := timestampStats{wanted: len(wanted), missing: len(wanted)}
	shallowCommits := loadShallowCommits(source)
	stats.shallowBoundaries = len(shallowCommits)
	if len(wanted) == 0 || !isGitWorktree(source) {
		if debug {
			printTimestampDebug(source, wanted, timestamps, stats, shallowCommits)
		}
		return timestamps, stats
	}

	args := gitTimestampLogArgs(source, shallowCommits)
	output, err := exec.Command("git", args...).Output()
	if err != nil {
		fmt.Fprintf(os.Stderr, "wingetgen: warning: git timestamp log failed for %q: %v\n", source, err)
		if debug {
			printTimestampDebug(source, wanted, timestamps, stats, shallowCommits)
		}
		return timestamps, stats
	}

	timestamps = parseGitTimestampLogSkipping(source, string(output), wanted, shallowCommits)
	stats.resolved = len(timestamps)
	stats.missing = len(wanted) - stats.resolved
	if debug {
		printTimestampDebug(source, wanted, timestamps, stats, shallowCommits)
	}
	return timestamps, stats
}

func buildWantedTimestampPaths(source string, selectedLocalePaths []string) map[string]struct{} {
	wanted := make(map[string]struct{}, len(selectedLocalePaths))
	for _, path := range selectedLocalePaths {
		relativePath := manifestRelPath(source, path)
		if relativePath != "" {
			wanted[relativePath] = struct{}{}
		}
	}
	return wanted
}

func parseGitTimestampLog(source, output string, wanted map[string]struct{}) map[string]string {
	return parseGitTimestampLogSkipping(source, output, wanted, nil)
}

func parseGitTimestampLogSkipping(source, output string, wanted, skippedCommits map[string]struct{}) map[string]string {
	timestamps := make(map[string]string)
	if len(wanted) == 0 {
		return timestamps
	}

	currentTimestamp := ""
	skipCurrentCommit := false
	for _, rawLine := range strings.Split(output, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "@@@") {
			currentTimestamp, skipCurrentCommit = parseGitTimestampHeader(line, skippedCommits)
			continue
		}
		if currentTimestamp == "" || skipCurrentCommit {
			continue
		}

		relativePath := manifestRelPath(source, line)
		if _, ok := wanted[relativePath]; !ok {
			continue
		}
		if _, exists := timestamps[relativePath]; exists {
			continue
		}

		timestamps[relativePath] = currentTimestamp
		if len(timestamps) == len(wanted) {
			break
		}
	}

	return timestamps
}

func parseGitTimestampHeader(line string, skippedCommits map[string]struct{}) (string, bool) {
	header := strings.TrimSpace(strings.TrimPrefix(line, "@@@"))
	fields := strings.Fields(header)
	if len(fields) >= 2 {
		if _, skip := skippedCommits[fields[0]]; skip {
			return fields[1], true
		}
		return fields[1], false
	}
	return header, false
}

func gitTimestampLogArgs(source string, shallowCommits map[string]struct{}) []string {
	args := []string{"-C", source, "log", "--format=@@@%H %cI", "--name-only"}
	if len(shallowCommits) > 0 {
		args = append(args, "HEAD", "--not")
		for _, commit := range sortedMapKeys(shallowCommits) {
			args = append(args, commit)
		}
	}
	return append(args, "--", "manifests")
}

func sortedMapKeys(values map[string]struct{}) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func manifestRelPath(source, path string) string {
	path = strings.TrimSpace(path)
	if path == "" {
		return ""
	}
	if source == "" {
		return normalizeManifestRelPath(path)
	}

	absSource, err := filepath.Abs(source)
	if err != nil {
		return normalizeManifestRelPath(path)
	}

	var absPath string
	if filepath.IsAbs(path) {
		absPath = path
	} else {
		candidate, err := filepath.Abs(path)
		if err == nil && pathWithin(absSource, candidate) {
			absPath = candidate
		} else {
			absPath = filepath.Join(absSource, filepath.FromSlash(path))
		}
	}

	if absPath != "" {
		absPath, err = filepath.Abs(absPath)
		if err == nil {
			relativePath, err := filepath.Rel(absSource, absPath)
			if err == nil && relativePath != "." && relativePath != ".." && !strings.HasPrefix(relativePath, ".."+string(filepath.Separator)) {
				return normalizeManifestRelPath(relativePath)
			}
		}
	}
	return normalizeManifestRelPath(path)
}

func normalizeManifestRelPath(path string) string {
	normalized := strings.ReplaceAll(filepath.ToSlash(strings.TrimSpace(path)), "\\", "/")
	for strings.HasPrefix(normalized, "./") {
		normalized = strings.TrimPrefix(normalized, "./")
	}
	if strings.HasPrefix(normalized, "manifests/") {
		return normalized
	}
	if idx := strings.Index(normalized, "/manifests/"); idx >= 0 {
		return normalized[idx+1:]
	}
	return normalized
}

func printTimestampDebug(source string, wanted map[string]struct{}, timestamps map[string]string, stats timestampStats, shallowCommits map[string]struct{}) {
	fmt.Fprintf(
		os.Stderr,
		"wingetgen: timestamp_debug wanted=%d resolved=%d missing=%d shallow_boundary_commits=%d\n",
		stats.wanted,
		stats.resolved,
		stats.missing,
		stats.shallowBoundaries,
	)

	missing := make([]string, 0, stats.missing)
	for path := range wanted {
		if _, ok := timestamps[path]; !ok {
			missing = append(missing, path)
		}
	}
	sort.Strings(missing)
	for i := 0; i < len(missing) && i < 5; i++ {
		fmt.Fprintf(os.Stderr, "wingetgen: timestamp_debug missing[%d]=%s\n", i, missing[i])
	}

	if _, ok := wanted[debugTimestampSamplePath]; ok {
		if timestamp, resolved := timestamps[debugTimestampSamplePath]; resolved {
			fmt.Fprintf(os.Stderr, "wingetgen: timestamp_debug sample=%s resolved=true timestamp=%s\n", debugTimestampSamplePath, timestamp)
		} else {
			fmt.Fprintf(os.Stderr, "wingetgen: timestamp_debug sample=%s resolved=false\n", debugTimestampSamplePath)
		}
		printTimestampGitLogDebug(source, "sample", []string{"-C", source, "log", "-1", "--format=%cI %s", "--", debugTimestampSamplePath})
		printTimestampGitLogDebug(source, "sample_trusted", trustedGitLogDebugArgs(source, shallowCommits, debugTimestampSamplePath))
	}
	printTimestampGitLogDebug(source, "fetch_head", []string{"-C", source, "log", "-1", "--format=%cI %s", "FETCH_HEAD"})
}

func trustedGitLogDebugArgs(source string, shallowCommits map[string]struct{}, path string) []string {
	args := []string{"-C", source, "log", "-1", "--format=%cI %s"}
	if len(shallowCommits) > 0 {
		args = append(args, "HEAD", "--not")
		for _, commit := range sortedMapKeys(shallowCommits) {
			args = append(args, commit)
		}
	}
	return append(args, "--", path)
}

func printTimestampGitLogDebug(source, label string, args []string) {
	if !isGitWorktree(source) {
		return
	}
	output, err := exec.Command("git", args...).CombinedOutput()
	text := strings.TrimSpace(string(output))
	if text == "" {
		text = "(no output)"
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "wingetgen: timestamp_debug git_%s_error=%v output=%q\n", label, err, text)
		return
	}
	fmt.Fprintf(os.Stderr, "wingetgen: timestamp_debug git_%s=%q\n", label, text)
}

func loadShallowCommits(source string) map[string]struct{} {
	output, err := exec.Command("git", "-C", source, "rev-parse", "--is-shallow-repository").Output()
	if err != nil || strings.TrimSpace(string(output)) != "true" {
		return nil
	}

	output, err = exec.Command("git", "-C", source, "rev-parse", "--git-path", "shallow").Output()
	if err != nil {
		return nil
	}
	shallowPath := strings.TrimSpace(string(output))
	if shallowPath == "" {
		return nil
	}
	if !filepath.IsAbs(shallowPath) {
		shallowPath = filepath.Join(source, shallowPath)
	}

	data, err := os.ReadFile(shallowPath)
	if err != nil {
		return nil
	}
	commits := make(map[string]struct{})
	for _, commit := range strings.Fields(string(data)) {
		commits[commit] = struct{}{}
	}
	return commits
}

func isGitWorktree(source string) bool {
	if _, err := os.Stat(filepath.Join(source, ".git")); err != nil {
		return false
	}
	output, err := exec.Command("git", "-C", source, "rev-parse", "--is-inside-work-tree").Output()
	return err == nil && strings.TrimSpace(string(output)) == "true"
}

func pathWithin(root, path string) bool {
	relativePath, err := filepath.Rel(root, path)
	return err == nil && relativePath != "." && relativePath != ".." && !strings.HasPrefix(relativePath, ".."+string(filepath.Separator))
}

func processJobs(jobs []packageJob, generatedAt, generatedAtDisplay string, workers int, stats *generatorStats) []pageData {
	jobCh := make(chan packageJob)
	resultCh := make(chan pageData)
	var wg sync.WaitGroup

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for job := range jobCh {
				page, ok := processPackage(job, generatedAt, generatedAtDisplay)
				if ok {
					stats.packagesGenerated.Add(1)
					resultCh <- page
				} else {
					stats.skippedPackages.Add(1)
				}
			}
		}()
	}

	go func() {
		for _, job := range jobs {
			jobCh <- job
		}
		close(jobCh)
		wg.Wait()
		close(resultCh)
	}()

	pages := make([]pageData, 0, len(jobs))
	for page := range resultCh {
		pages = append(pages, page)
	}
	return pages
}

func processPackage(job packageJob, generatedAt, generatedAtDisplay string) (pageData, bool) {
	var page pageData
	history := make([]versionEntry, 0, maxHistoryRows)
	latestSet := false

	for _, version := range job.versions {
		if latestSet && len(history) >= maxHistoryRows {
			break
		}

		manifest := version.manifest
		entry := versionEntry{
			Version:          version.name,
			UpdatedAt:        version.updatedAt,
			UpdatedAtDisplay: version.updatedAtDisplay,
			Notes:            compactText(manifest.ReleaseNotes, 220),
			ReleaseNotesURL:  strings.TrimSpace(manifest.ReleaseNotesURL),
		}
		if len(history) < maxHistoryRows {
			history = append(history, entry)
		}

		if latestSet {
			continue
		}

		id := firstNonEmpty(manifest.PackageIdentifier, job.id)
		name := firstNonEmpty(manifest.PackageName, id)
		shortDescription := firstNonEmpty(manifest.ShortDescription, manifest.Description, name)
		description := firstNonEmpty(manifest.Description, manifest.ShortDescription, name)

		page = pageData{
			SiteName:           siteName,
			CanonicalURL:       baseURL + "/pkg/" + url.PathEscape(id) + "/",
			SourceRepoURL:      sourceRepoURL,
			UpstreamRepoURL:    upstreamRepoURL,
			AuthorName:         authorName,
			AuthorURL:          authorURL,
			ID:                 id,
			PathID:             url.PathEscape(id),
			Initial:            initial(name),
			Name:               name,
			Publisher:          firstNonEmpty(manifest.Publisher, publisherFromID(id)),
			PublisherURL:       strings.TrimSpace(manifest.PublisherURL),
			SupportURL:         strings.TrimSpace(manifest.SupportURL),
			HomepageURL:        strings.TrimSpace(manifest.PackageURL),
			License:            strings.TrimSpace(manifest.License),
			LicenseURL:         strings.TrimSpace(manifest.LicenseURL),
			ShortDescription:   compactText(shortDescription, 240),
			Description:        compactText(description, 520),
			Tags:               cleanTags(manifest.Tags),
			Version:            version.name,
			UpdatedAt:          version.updatedAt,
			UpdatedAtDisplay:   version.updatedAtDisplay,
			ReleaseNotes:       compactText(manifest.ReleaseNotes, 1600),
			ReleaseNotesURL:    strings.TrimSpace(manifest.ReleaseNotesURL),
			GeneratedAt:        generatedAt,
			GeneratedAtDisplay: generatedAtDisplay,
			PreviewImageURL:    previewImageURL,
			InstallCommand:     "winget install --id " + id,
			UpgradeCommand:     "winget upgrade --id " + id,
			UninstallCommand:   "winget uninstall --id " + id,
		}
		page.MetaDescription = compactText("Install "+page.Name+" with winget. "+page.ShortDescription, 155)
		page.JSONLD = buildJSONLD(page)
		latestSet = true
	}

	if !latestSet {
		return pageData{}, false
	}
	page.History = history
	return page, true
}

func sortVersions(versions []versionDir) {
	sort.Slice(versions, func(i, j int) bool {
		cmp := compareVersionTokenSlices(versions[i].tokens, versions[j].tokens)
		if cmp == 0 {
			return versions[i].name > versions[j].name
		}
		return cmp > 0
	})
}

func readLocaleManifest(path string) (localeManifest, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return localeManifest{}, false
	}

	var manifest localeManifest
	if err := yaml.Unmarshal(data, &manifest); err != nil {
		return localeManifest{}, false
	}
	return manifest, true
}

func displayTimestamp(value string) string {
	if value == "" {
		return ""
	}
	timestamp, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		timestamp, err = time.Parse(time.RFC3339, value)
		if err != nil {
			return value
		}
	}
	return timestamp.UTC().Format("2006-01-02 15:04:05 UTC")
}

func writeStaticAssets(out string) error {
	assetDir := filepath.Join(out, "assets")
	if err := os.MkdirAll(assetDir, 0755); err != nil {
		return fmt.Errorf("create assets directory %q: %w", assetDir, err)
	}

	assets := []struct {
		source string
		target string
	}{
		{source: "assets/" + faviconPath, target: filepath.Join("assets", faviconPath)},
		{source: "assets/" + previewImagePath, target: filepath.Join("assets", previewImagePath)},
		{source: "static/app.css", target: filepath.Join("assets", "app.css")},
		{source: "static/app.js", target: filepath.Join("assets", "app.js")},
		{source: "static/search.js", target: filepath.Join("assets", "search.js")},
	}

	for _, asset := range assets {
		data, err := templateFiles.ReadFile(asset.source)
		if err != nil {
			return fmt.Errorf("read embedded asset %q: %w", asset.source, err)
		}
		target := filepath.Join(out, asset.target)
		if err := os.WriteFile(target, data, 0644); err != nil {
			return fmt.Errorf("write static asset %q: %w", target, err)
		}
	}
	return nil
}

func writeCNAME(out string) error {
	return writeRootTextFile(out, "CNAME", siteDomain+"\n")
}

func writeRobots(out string) error {
	content := fmt.Sprintf("User-agent: *\nAllow: /\n\nSitemap: %s/sitemap.xml\n", baseURL)
	return writeRootTextFile(out, "robots.txt", content)
}

func writeLLMs(out string) error {
	content := fmt.Sprintf(`# %[1]s

%[1]s is a fast static index of Windows packages from microsoft/winget-pkgs.

Canonical site: %[2]s/
Source code: %[3]s
Upstream data: %[4]s
Author: %[5]s - %[6]s

## What this site provides

- Static package pages for winget package identifiers.
- Copy-ready winget install, upgrade, and uninstall commands.
- Package metadata parsed from winget locale manifests.
- Version history derived from available winget locale manifests.
- Manifest update timestamps derived from Git commit metadata when available.

## Important caveats

- Manifest update timestamps are not vendor release dates.
- Package data comes from microsoft/winget-pkgs.
- Some package metadata may be missing or incomplete upstream.
- Search is lexical/package-ID oriented, not semantic AI search.

## Useful paths

- Homepage and search: %[2]s/
- Sitemap: %[2]s/sitemap.xml
- Search index: %[2]s/assets/search-index.json
- Package pages: %[2]s/pkg/<PackageIdentifier>/
`, siteName, baseURL, sourceRepoURL, upstreamRepoURL, authorName, authorURL)
	return writeRootTextFile(out, "llms.txt", content)
}

func writeRootTextFile(out, name, content string) error {
	target := filepath.Join(out, name)
	if err := os.WriteFile(target, []byte(content), 0644); err != nil {
		return fmt.Errorf("write %s %q: %w", name, target, err)
	}
	return nil
}

func writePackagePage(out string, page pageData) error {
	page.AssetBase = "../../assets/"
	targetDir := filepath.Join(out, "pkg", page.ID)
	if err := os.MkdirAll(targetDir, 0755); err != nil {
		return fmt.Errorf("create package directory %q: %w", targetDir, err)
	}

	var buf bytes.Buffer
	if err := templates.ExecuteTemplate(&buf, packageTemplateName, page); err != nil {
		return fmt.Errorf("render package page for %q: %w", page.ID, err)
	}
	if buf.Len() > maxPageBytes {
		page.ReleaseNotes = compactText(page.ReleaseNotes, 600)
		for i := range page.History {
			page.History[i].Notes = compactText(page.History[i].Notes, 100)
		}
		buf.Reset()
		if err := templates.ExecuteTemplate(&buf, packageTemplateName, page); err != nil {
			return fmt.Errorf("render compact package page for %q: %w", page.ID, err)
		}
	}

	target := filepath.Join(targetDir, "index.html")
	if err := os.WriteFile(target, buf.Bytes(), 0644); err != nil {
		return fmt.Errorf("write package page %q: %w", target, err)
	}
	return nil
}

func writeSearchIndex(out string, pages []pageData) error {
	records := make([]searchIndexRecord, 0, len(pages))
	for _, page := range pages {
		tags := page.Tags
		if tags == nil {
			tags = []string{}
		}
		records = append(records, searchIndexRecord{
			ID:               page.ID,
			Name:             page.Name,
			Publisher:        page.Publisher,
			Version:          page.Version,
			ShortDescription: page.ShortDescription,
			Tags:             tags,
			UpdatedAt:        page.UpdatedAt,
			Href:             "./pkg/" + page.PathID + "/",
		})
	}

	sort.Slice(records, func(i, j int) bool {
		left := strings.ToLower(records[i].ID)
		right := strings.ToLower(records[j].ID)
		if left == right {
			return records[i].ID < records[j].ID
		}
		return left < right
	})

	data, err := json.Marshal(records)
	if err != nil {
		return fmt.Errorf("render search index JSON: %w", err)
	}

	assetDir := filepath.Join(out, "assets")
	if err := os.MkdirAll(assetDir, 0755); err != nil {
		return fmt.Errorf("create assets directory %q: %w", assetDir, err)
	}

	target := filepath.Join(assetDir, "search-index.json")
	if err := os.WriteFile(target, data, 0644); err != nil {
		return fmt.Errorf("write search index %q: %w", target, err)
	}
	return nil
}

func latestUpdates(pages []pageData, limit int) []pageData {
	updates := append([]pageData(nil), pages...)
	sort.SliceStable(updates, func(i, j int) bool {
		leftTime, leftOK := parseTimestamp(updates[i].UpdatedAt)
		rightTime, rightOK := parseTimestamp(updates[j].UpdatedAt)
		if leftOK != rightOK {
			return leftOK
		}
		if leftOK && !leftTime.Equal(rightTime) {
			return leftTime.After(rightTime)
		}

		leftName := strings.ToLower(updates[i].Name)
		rightName := strings.ToLower(updates[j].Name)
		if leftName != rightName {
			return leftName < rightName
		}
		return updates[i].ID < updates[j].ID
	})

	if limit > 0 && len(updates) > limit {
		updates = updates[:limit]
	}
	return updates
}

func parseTimestamp(value string) (time.Time, bool) {
	if value == "" {
		return time.Time{}, false
	}
	timestamp, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		timestamp, err = time.Parse(time.RFC3339, value)
		if err != nil {
			return time.Time{}, false
		}
	}
	return timestamp, true
}

func writeIndex(out string, data indexData) error {
	var buf bytes.Buffer
	if err := templates.ExecuteTemplate(&buf, indexTemplateName, data); err != nil {
		return fmt.Errorf("render index page: %w", err)
	}
	target := filepath.Join(out, "index.html")
	if err := os.WriteFile(target, buf.Bytes(), 0644); err != nil {
		return fmt.Errorf("write index page %q: %w", target, err)
	}
	return nil
}

func writeSitemap(out string, pages []pageData) error {
	urls := make([]sitemapURL, 0, len(pages))
	for _, page := range pages {
		urls = append(urls, sitemapURL{
			Loc:     baseURL + "/pkg/" + page.PathID + "/",
			LastMod: page.UpdatedAt,
		})
	}

	payload := sitemapURLSet{
		XMLNS: "http://www.sitemaps.org/schemas/sitemap/0.9",
		URLs:  urls,
	}

	var buf bytes.Buffer
	buf.WriteString(xml.Header)
	encoder := xml.NewEncoder(&buf)
	encoder.Indent("", "  ")
	if err := encoder.Encode(payload); err != nil {
		return fmt.Errorf("render sitemap XML: %w", err)
	}
	buf.WriteByte('\n')
	target := filepath.Join(out, "sitemap.xml")
	if err := os.WriteFile(target, buf.Bytes(), 0644); err != nil {
		return fmt.Errorf("write sitemap %q: %w", target, err)
	}
	return nil
}

func buildJSONLD(page pageData) template.JS {
	schema := map[string]any{
		"@context":            "https://schema.org",
		"@type":               "SoftwareApplication",
		"applicationCategory": "UtilitiesApplication",
		"description":         firstNonEmpty(page.Description, page.ShortDescription),
		"identifier":          page.ID,
		"name":                page.Name,
		"operatingSystem":     "Windows",
		"softwareVersion":     page.Version,
	}
	if page.HomepageURL != "" {
		schema["url"] = page.HomepageURL
	}
	if page.Publisher != "" {
		schema["publisher"] = map[string]string{
			"@type": "Organization",
			"name":  page.Publisher,
		}
	}
	if page.LicenseURL != "" {
		schema["license"] = page.LicenseURL
	} else if page.License != "" {
		schema["license"] = page.License
	}
	if page.UpdatedAt != "" {
		schema["dateModified"] = page.UpdatedAt
	}

	data, err := json.Marshal(schema)
	if err != nil {
		return "{}"
	}
	return template.JS(data)
}

func compareVersions(a, b string) int {
	return compareVersionTokenSlices(tokenizeComparableVersion(a), tokenizeComparableVersion(b))
}

func tokenizeComparableVersion(version string) []versionToken {
	return tokenizeVersion(strings.TrimLeft(strings.TrimSpace(version), "vV"))
}

func compareVersionTokenSlices(aTokens, bTokens []versionToken) int {
	maxLen := len(aTokens)
	if len(bTokens) > maxLen {
		maxLen = len(bTokens)
	}

	for i := 0; i < maxLen; i++ {
		if i >= len(aTokens) {
			if bTokens[i].numeric {
				return -1
			}
			return 1
		}
		if i >= len(bTokens) {
			if aTokens[i].numeric {
				return 1
			}
			return -1
		}

		cmp := compareVersionTokens(aTokens[i], bTokens[i])
		if cmp != 0 {
			return cmp
		}
	}
	return 0
}

type versionToken struct {
	value   string
	numeric bool
}

func tokenizeVersion(version string) []versionToken {
	tokens := make([]versionToken, 0, 8)
	for i := 0; i < len(version); {
		r, size := utf8.DecodeRuneInString(version[i:])

		if unicode.IsDigit(r) {
			start := i
			for i < len(version) {
				next, nextSize := utf8.DecodeRuneInString(version[i:])
				if !unicode.IsDigit(next) {
					break
				}
				i += nextSize
			}
			tokens = append(tokens, versionToken{value: version[start:i], numeric: true})
			continue
		}

		if unicode.IsLetter(r) {
			start := i
			for i < len(version) {
				next, nextSize := utf8.DecodeRuneInString(version[i:])
				if !unicode.IsLetter(next) {
					break
				}
				i += nextSize
			}
			tokens = append(tokens, versionToken{value: strings.ToLower(version[start:i])})
			continue
		}

		i += size
	}
	return tokens
}

func compareVersionTokens(a, b versionToken) int {
	if a.numeric && b.numeric {
		aValue := strings.TrimLeft(a.value, "0")
		bValue := strings.TrimLeft(b.value, "0")
		if aValue == "" {
			aValue = "0"
		}
		if bValue == "" {
			bValue = "0"
		}
		if len(aValue) != len(bValue) {
			if len(aValue) > len(bValue) {
				return 1
			}
			return -1
		}
		if aValue > bValue {
			return 1
		}
		if aValue < bValue {
			return -1
		}
		return 0
	}

	if a.numeric {
		return 1
	}
	if b.numeric {
		return -1
	}
	if a.value > b.value {
		return 1
	}
	if a.value < b.value {
		return -1
	}
	return 0
}

func cleanTags(tags []string) []string {
	cleaned := make([]string, 0, len(tags))
	seen := map[string]struct{}{}
	for _, tag := range tags {
		tag = compactText(tag, 40)
		key := strings.ToLower(tag)
		if tag == "" {
			continue
		}
		if _, exists := seen[key]; exists {
			continue
		}
		seen[key] = struct{}{}
		cleaned = append(cleaned, tag)
		if len(cleaned) >= 12 {
			break
		}
	}
	return cleaned
}

func compactText(value string, maxRunes int) string {
	value = strings.TrimSpace(strings.Join(strings.Fields(value), " "))
	if maxRunes <= 0 || value == "" {
		return value
	}
	runes := []rune(value)
	if len(runes) <= maxRunes {
		return value
	}
	return strings.TrimSpace(string(runes[:maxRunes])) + "..."
}

func initial(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return "#"
	}
	r, _ := utf8.DecodeRuneInString(value)
	if r == utf8.RuneError {
		return "#"
	}
	return strings.ToUpper(string(r))
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

func publisherFromID(id string) string {
	if idx := strings.Index(id, "."); idx > 0 {
		return id[:idx]
	}
	return ""
}
