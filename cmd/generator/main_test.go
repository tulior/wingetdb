package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestNestedPackageIdentifierDiscovery(t *testing.T) {
	source := filepath.Join("testdata", "winget-pkgs")
	stats := &generatorStats{}
	jobs := collectPackageJobs(source, 0, stats)

	var postgresql packageJob
	found := false
	for _, job := range jobs {
		if job.id == "PostgreSQL.PostgreSQL.18" {
			postgresql = job
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("PostgreSQL.PostgreSQL.18 was not discovered; jobs=%d", len(jobs))
	}
	if len(postgresql.versions) != 1 {
		t.Fatalf("versions = %d, want 1", len(postgresql.versions))
	}
	if got := postgresql.versions[0].name; got != "18.3-3" {
		t.Fatalf("version = %q, want %q", got, "18.3-3")
	}

	generatedAt := "2026-05-18T22:36:18Z"
	pages := processJobs([]packageJob{postgresql}, generatedAt, displayTimestamp(generatedAt), 1, stats)
	if len(pages) != 1 {
		t.Fatalf("generated pages = %d, want 1", len(pages))
	}
	if pages[0].ID != "PostgreSQL.PostgreSQL.18" {
		t.Fatalf("page ID = %q, want PostgreSQL.PostgreSQL.18", pages[0].ID)
	}
	if pages[0].Version != "18.3-3" {
		t.Fatalf("page version = %q, want 18.3-3", pages[0].Version)
	}

	out := t.TempDir()
	if err := writePackagePage(out, pages[0]); err != nil {
		t.Fatalf("write package page: %v", err)
	}
	if _, err := os.Stat(filepath.Join(out, "pkg", "PostgreSQL.PostgreSQL.18", "index.html")); err != nil {
		t.Fatalf("generated package page missing: %v", err)
	}
}

func TestLoadGitTimestampsUsesLatestCommitTouchingSelectedLocale(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not available")
	}

	repo := t.TempDir()
	runGit(t, repo, nil, "init")
	runGit(t, repo, nil, "config", "user.email", "wingetdb@example.test")
	runGit(t, repo, nil, "config", "user.name", "wingetdb test")

	manifestPath := filepath.Join(repo, "manifests", "p", "PostgreSQL", "PostgreSQL", "18", "18.3-3", "PostgreSQL.PostgreSQL.18.locale.en-US.yaml")
	if err := os.MkdirAll(filepath.Dir(manifestPath), 0755); err != nil {
		t.Fatalf("create manifest directory: %v", err)
	}
	if err := os.WriteFile(manifestPath, []byte("PackageIdentifier: PostgreSQL.PostgreSQL.18\nPackageName: PostgreSQL 18\n"), 0644); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
	runGit(t, repo, nil, "add", ".")
	runGit(t, repo, []string{
		"GIT_AUTHOR_DATE=2026-05-18T22:36:18+00:00",
		"GIT_COMMITTER_DATE=2026-05-18T22:36:18+00:00",
	}, "commit", "-m", "add manifest")

	if err := os.WriteFile(manifestPath, []byte("PackageIdentifier: PostgreSQL.PostgreSQL.18\nPackageName: PostgreSQL 18\nShortDescription: Advanced database.\n"), 0644); err != nil {
		t.Fatalf("update manifest: %v", err)
	}
	runGit(t, repo, nil, "add", ".")
	runGit(t, repo, []string{
		"GIT_AUTHOR_DATE=2026-05-19T10:11:12+00:00",
		"GIT_COMMITTER_DATE=2026-05-19T10:11:12+00:00",
	}, "commit", "-m", "update manifest")

	missingRelativePath := filepath.ToSlash(filepath.Join("manifests", "missing", "Missing.Package.locale.en-US.yaml"))
	timestamps, stats := loadGitTimestamps(repo, []string{
		manifestPath,
		missingRelativePath,
	})

	relativePath := manifestRelPath(repo, manifestPath)
	if relativePath == "" {
		t.Fatalf("manifestRelPath(%q) failed", manifestPath)
	}

	gotTimestamp, err := time.Parse(time.RFC3339, timestamps[relativePath])
	if err != nil {
		t.Fatalf("timestamp %q did not parse as RFC3339: %v", timestamps[relativePath], err)
	}
	wantTimestamp := time.Date(2026, 5, 19, 10, 11, 12, 0, time.UTC)
	if !gotTimestamp.Equal(wantTimestamp) {
		t.Fatalf("timestamp = %s, want %s", gotTimestamp, wantTimestamp)
	}
	if _, exists := timestamps[missingRelativePath]; exists {
		t.Fatalf("missing manifest unexpectedly resolved")
	}
	if stats.resolved != 1 || stats.missing != 1 {
		t.Fatalf("stats = %+v, want resolved=1 missing=1", stats)
	}
}

func TestProcessPackageMissingTimestampRendersUnknown(t *testing.T) {
	generatedAt := "2026-05-18T22:36:18Z"
	job := packageJob{
		id: "Foo.Foo",
		versions: []versionDir{
			{
				name: "1.0",
				localePath: filepath.FromSlash(
					"manifests/x/Foo/Foo/1.0/Foo.Foo.locale.en-US.yaml",
				),
				manifest: localeManifest{
					PackageIdentifier: "Foo.Foo",
					PackageName:       "Foo",
					ShortDescription:  "Foo package.",
				},
			},
		},
	}

	page, ok := processPackage(job, generatedAt, displayTimestamp(generatedAt))
	if !ok {
		t.Fatalf("processPackage returned ok=false")
	}
	if page.UpdatedAt != "" || page.UpdatedAtDisplay != "" {
		t.Fatalf("page update timestamp = %q/%q, want empty", page.UpdatedAt, page.UpdatedAtDisplay)
	}
	if len(page.History) != 1 {
		t.Fatalf("history rows = %d, want 1", len(page.History))
	}
	if page.History[0].UpdatedAt != "" || page.History[0].UpdatedAtDisplay != "" {
		t.Fatalf("history update timestamp = %q/%q, want empty", page.History[0].UpdatedAt, page.History[0].UpdatedAtDisplay)
	}

	out := t.TempDir()
	if err := writePackagePage(out, page); err != nil {
		t.Fatalf("write package page: %v", err)
	}
	html, err := os.ReadFile(filepath.Join(out, "pkg", "Foo.Foo", "index.html"))
	if err != nil {
		t.Fatalf("read package page: %v", err)
	}
	content := string(html)
	if !strings.Contains(content, "<dd>Unknown</dd>") {
		t.Fatalf("package details did not render Unknown for missing timestamp")
	}
	if !strings.Contains(content, "<td>Unknown</td>") {
		t.Fatalf("version history did not render Unknown for missing timestamp")
	}
	if strings.Contains(content, `datetime=""`) {
		t.Fatalf("package page rendered an empty datetime attribute")
	}
}

func TestParseGitTimestampLogOnlyAssignsExactWantedPath(t *testing.T) {
	postgresPath := "manifests/p/PostgreSQL/PostgreSQL/18/18.3-3/PostgreSQL.PostgreSQL.18.locale.en-US.yaml"
	output := `@@@2026-05-18T19:34:17+00:00

manifests/a/A/A/1.0/A.A.locale.en-US.yaml

@@@2026-01-01T10:00:00+00:00

manifests/p/PostgreSQL/PostgreSQL/18/18.3-3/PostgreSQL.PostgreSQL.18.locale.en-US.yaml
`

	timestamps := parseGitTimestampLog("", output, map[string]struct{}{
		postgresPath: struct{}{},
	})

	if len(timestamps) != 1 {
		t.Fatalf("timestamps = %v, want one PostgreSQL timestamp", timestamps)
	}
	if got := timestamps[postgresPath]; got != "2026-01-01T10:00:00+00:00" {
		t.Fatalf("PostgreSQL timestamp = %q, want 2026-01-01T10:00:00+00:00", got)
	}
	if _, exists := timestamps["manifests/a/A/A/1.0/A.A.locale.en-US.yaml"]; exists {
		t.Fatalf("non-wanted path unexpectedly received a timestamp")
	}
}

func TestParseGitTimestampLogSkipsShallowBoundaryCommit(t *testing.T) {
	postgresPath := "manifests/p/PostgreSQL/PostgreSQL/18/18.3-3/PostgreSQL.PostgreSQL.18.locale.en-US.yaml"
	shallowCommit := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	output := `@@@aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa 2026-05-18T19:34:17+00:00

manifests/p/PostgreSQL/PostgreSQL/18/18.3-3/PostgreSQL.PostgreSQL.18.locale.en-US.yaml
`

	timestamps := parseGitTimestampLogSkipping("", output, map[string]struct{}{
		postgresPath: struct{}{},
	}, map[string]struct{}{
		shallowCommit: struct{}{},
	})

	if len(timestamps) != 0 {
		t.Fatalf("timestamps = %v, want none from shallow boundary commit", timestamps)
	}
}

func TestManifestRelPathNormalizesSourcePaths(t *testing.T) {
	source := filepath.Join(t.TempDir(), "winget-pkgs")
	want := "manifests/p/PostgreSQL/PostgreSQL/18/18.3-3/PostgreSQL.PostgreSQL.18.locale.en-US.yaml"

	tests := []string{
		filepath.Join(source, filepath.FromSlash(want)),
		filepath.Join(filepath.Base(source), filepath.FromSlash(want)),
		".\\" + strings.ReplaceAll(want, "/", "\\"),
	}

	for _, testPath := range tests {
		got := manifestRelPath(source, testPath)
		if got != want {
			t.Fatalf("manifestRelPath(%q) = %q, want %q", testPath, got, want)
		}
		if strings.Contains(got, "\\") {
			t.Fatalf("manifestRelPath(%q) contains backslashes: %q", testPath, got)
		}
		if strings.HasPrefix(got, "winget-pkgs/") {
			t.Fatalf("manifestRelPath(%q) kept source prefix: %q", testPath, got)
		}
	}
}

func TestLoadGitTimestampsWithoutGitCheckoutReturnsMissing(t *testing.T) {
	source := t.TempDir()
	manifestPath := filepath.Join(source, "manifests", "p", "Package", "Package.locale.en-US.yaml")
	timestamps, stats := loadGitTimestamps(source, []string{manifestPath})

	if len(timestamps) != 0 {
		t.Fatalf("timestamps = %v, want empty", timestamps)
	}
	if stats.resolved != 0 || stats.missing != 1 {
		t.Fatalf("stats = %+v, want resolved=0 missing=1", stats)
	}
}

func TestDisplayTimestampUsesUTCFullTimestamp(t *testing.T) {
	got := displayTimestamp("2026-05-19T06:11:12-04:00")
	want := "2026-05-19 10:11:12 UTC"
	if got != want {
		t.Fatalf("displayTimestamp = %q, want %q", got, want)
	}
}

func runGit(t *testing.T, dir string, env []string, args ...string) {
	t.Helper()
	command := exec.Command("git", append([]string{"-C", dir}, args...)...)
	if env != nil {
		command.Env = append(os.Environ(), env...)
	}
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, output)
	}
}
