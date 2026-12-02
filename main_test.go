package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestMain points every test at an empty config, so no test reads the
// user's own config.yaml or ~/.config/jobscan/config.yaml.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "jobscan-test")
	if err != nil {
		panic(err)
	}
	empty := filepath.Join(dir, "empty.yaml")
	os.WriteFile(empty, nil, 0o644)
	os.Setenv("JOBSCAN_CONFIG", empty)
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

// chdir moves into dir for one test (t.Chdir needs Go 1.24; module is 1.21).
func chdir(t *testing.T, dir string) {
	t.Helper()
	old, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chdir(old) })
}

func TestScoreMissionWeightAndPenalty(t *testing.T) {
	c := defaultConfig()
	c.MissionTerms = []string{"soil"}
	c.MissionWeight, c.NoMissionPenalty = 10, 25
	base := Job{Title: "Senior Engineer", Company: "X", SalaryMax: json.RawMessage(`200000`), Size: "201-500"}
	match := base
	match.Description = "soil health maps"
	rc, _, _ := score(match, c)
	rg, _, _ := score(base, c)
	if rc.Score-rg.Score != 35 {
		t.Errorf("want 35-point gap (10 mission + 25 penalty), got %d vs %d", rc.Score, rg.Score)
	}
	if rg.Flags != "no mission match" {
		t.Errorf("flags = %q", rg.Flags)
	}
	// Defaults keep the old behaviour: 6 per hit, no penalty.
	d := defaultConfig()
	d.MissionTerms = []string{"soil"}
	dc, _, _ := score(match, d)
	dg, _, _ := score(base, d)
	if dc.Score-dg.Score != 6 || dg.Flags != "" {
		t.Errorf("defaults changed: %d vs %d, flags %q", dc.Score, dg.Score, dg.Flags)
	}
}

func TestCompanyKey(t *testing.T) {
	for _, n := range []string{"Afresh", "Afresh Technologies", "afresh technologies, inc.", " Afresh LLC "} {
		if k := companyKey(n); k != "afresh" {
			t.Errorf("companyKey(%q) = %q", n, k)
		}
	}
	if k := companyKey("Technologies"); k != "technologies" {
		t.Errorf("single-word name stripped: %q", k)
	}
}

func TestPostedAge(t *testing.T) {
	old := now
	now = func() time.Time { return time.Date(2026, 12, 2, 23, 30, 0, 0, time.Local) }
	t.Cleanup(func() { now = old })
	cases := []struct {
		posted   string
		max      int
		drop     bool
		wantFlag string
	}{
		{"2026-11-18", 14, false, ""},           // exactly 14 days: kept
		{"2026-11-17", 14, true, ""},            // 15 days: dropped
		{"2026-12-01T09:00:00Z", 14, false, ""}, // RFC 3339
		{"2026-01-01", 0, false, ""},            // no limit
		{"", 14, false, "posted date unknown"},  // kept, flagged
		{"3 days ago", 14, false, "posted date unreadable: 3 days ago"},
		{"", 0, false, ""}, // no limit, no flag
	}
	for _, tc := range cases {
		drop, flag := postedAge(Job{Posted: tc.posted}, tc.max)
		if (drop != "") != tc.drop || flag != tc.wantFlag {
			t.Errorf("postedAge(%q, %d) = drop %q, flag %q", tc.posted, tc.max, drop, flag)
		}
	}
}

func TestRankJobsDropsOldPostings(t *testing.T) {
	old := now
	now = func() time.Time { return time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC) }
	t.Cleanup(func() { now = old })
	c := defaultConfig()
	c.MaxAgeDays = 14
	jobs := []Job{
		{Title: "New", Company: "A", Posted: "2026-11-25"},
		{Title: "Old", Company: "B", Posted: "2026-10-01"},
		{Title: "Undated", Company: "C"},
	}
	ranked, dropped := rankJobs(jobs, c)
	if len(ranked) != 2 || len(dropped) != 1 || dropped[0].J.Title != "Old" {
		t.Fatalf("ranked %d, dropped %+v", len(ranked), dropped)
	}
	if !strings.HasPrefix(dropped[0].Why, "too old: posted 2026-10-01, 62 days ago") {
		t.Errorf("drop reason %q", dropped[0].Why)
	}
}
