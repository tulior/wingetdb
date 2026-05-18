package main

import (
	"os"
	"path/filepath"
	"testing"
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
