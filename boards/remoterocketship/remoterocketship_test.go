package remoterocketship

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"jobscan/boards"
)

func TestFetchRRPaginatesAndMaps(t *testing.T) {
	pages := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-key" || r.Header.Get("RR-API-Version") != "1" {
			w.WriteHeader(401)
			w.Write([]byte(`{"message":"no","code":"unauthorized","hint":"key"}`))
			return
		}
		var body struct {
			Filters map[string]any `json:"filters"`
			Desc    bool           `json:"includeJobDescription"`
		}
		json.NewDecoder(r.Body).Decode(&body)
		if !body.Desc || body.Filters["minSalaryFilter"].(float64) != 170000 {
			t.Errorf("bad body: %+v", body)
		}
		pages++
		page := int(body.Filters["page"].(float64))
		w.Header().Set("X-JobLimit-Remaining", "2900")
		desc := "soil health, React"
		resp := map[string]any{
			"jobOpenings": []map[string]any{{"id": page*10 + 1, "roleTitle": "Senior Engineer", "url": "https://x/1",
				"slug": "s", "roleDescription": desc, "roleRequirements": nil,
				"company":     map[string]any{"id": "c1", "name": "AcmeSoil", "slug": "acme"},
				"salaryRange": map[string]any{"min": 150000, "max": 190000, "currency": "USD"}}},
			"totalCount": 2,
			"pagination": map[string]any{"page": page, "itemsPerPage": 50, "totalCount": 2, "totalPages": 2,
				"hasNextPage": page < 2, "hasPreviousPage": page > 1},
		}
		json.NewEncoder(w).Encode(resp)
	}))
	defer srv.Close()
	t.Setenv("RR_BASE_URL", srv.URL)
	t.Setenv("RR_API_KEY", "test-key")
	out := filepath.Join(t.TempDir(), "rr.json")
	if err := Run([]string{"-sizes", "201,500", "-out", out}, Default(), 0); err != nil {
		t.Fatal(err)
	}
	var jobs []boards.Job
	b, _ := os.ReadFile(out)
	if err := json.Unmarshal(b, &jobs); err != nil || len(jobs) != 2 {
		t.Fatalf("jobs=%d err=%v", len(jobs), err)
	}
	if jobs[0].Company != "AcmeSoil" || jobs[0].Size != "201-500" || jobs[0].Source != "remoterocketship" {
		t.Errorf("mapping: %+v", jobs[0])
	}
	if lo := string(jobs[0].SalaryMin); lo != `"150000"` {
		t.Errorf("salary min: %s", lo)
	}
	if hi := string(jobs[0].SalaryMax); hi != `"190000"` {
		t.Errorf("salary max: %s", hi)
	}
	if pages != 2 {
		t.Errorf("expected 2 pages, got %d", pages)
	}
}

func TestFetchRRHandles429AndMissingKey(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "3600")
		w.WriteHeader(429)
		w.Write([]byte(`{"message":"slow","code":"rate_limited","hint":"wait"}`))
	}))
	defer srv.Close()
	t.Setenv("RR_BASE_URL", srv.URL)
	t.Setenv("RR_API_KEY", "")
	noEnv := filepath.Join(t.TempDir(), "absent.env") // never read the real ./.env in tests
	if err := Run([]string{"-env-file", noEnv, "-out", filepath.Join(t.TempDir(), "x.json")}, Default(), 0); err == nil {
		t.Error("expected missing-key error")
	}
	t.Setenv("RR_API_KEY", "k")
	out := filepath.Join(t.TempDir(), "y.json")
	if err := Run([]string{"-env-file", noEnv, "-out", out}, Default(), 0); err != nil {
		t.Fatalf("429 should end gracefully, got %v", err)
	}
	if _, err := os.Stat(out); err != nil {
		t.Error("output file should still be written")
	}
}

func TestLoadKeyFromDotEnv(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, ".env")
	os.WriteFile(p, []byte("# comment\nOTHER=x\nexport RR_API_KEY=\"from-file\"\n"), 0o600)

	t.Setenv("RR_API_KEY", "")
	if err := loadKeyFromDotEnv(p); err != nil || os.Getenv("RR_API_KEY") != "from-file" {
		t.Errorf("load: err=%v got=%q", err, os.Getenv("RR_API_KEY"))
	}
	if os.Getenv("OTHER") != "" {
		t.Error("only RR_API_KEY should be loaded")
	}
	t.Setenv("RR_API_KEY", "from-env") // environment wins
	loadKeyFromDotEnv(p)
	if os.Getenv("RR_API_KEY") != "from-env" {
		t.Error("environment should take precedence over .env")
	}
	t.Setenv("RR_API_KEY", "")
	if err := loadKeyFromDotEnv(filepath.Join(dir, "missing.env")); err != nil || os.Getenv("RR_API_KEY") != "" {
		t.Errorf("missing file should be a no-op: %v", err)
	}
}

func TestSalaryFromRawShapes(t *testing.T) {
	cases := map[string][2]string{
		`{"min":120000,"max":160000}`: {"120000", "160000"},
		`"$120k - $160k"`:             {"120000", "160000"},
		`null`:                        {"", ""},
		`{"max":150000,"min":90000}`:  {"90000", "150000"},
		// distractor numbers must not be read as pay
		`{"id":7,"min":170000,"max":210000,"currency":"USD","year":2026}`: {"170000", "210000"},
		// hourly / monthly normalize to annual (2080 h, 12 mo)
		`{"min":80,"max":100,"currency":"USD","period":"hourly"}`: {"166400", "208000"},
		`{"minValue":15000,"maxValue":18000,"unit":"MONTH"}`:      {"180000", "216000"},
		// non-USD is unknown rather than a misleading number
		`{"min":90000,"max":120000,"currency":"EUR"}`: {"", ""},
		// nested and string-valued amounts
		`{"salary":{"from":"$150k","to":"$190k"}}`: {"150000", "190000"},
		`{"max":200000}`: {"200000", ""},
		// live Remote Rocketship shape (2026-11-23)
		`{"max":400000,"min":180000,"salaryType":"per year","currencyCode":"USD","currencySymbol":"$","maxSalaryAsUSD":400000,"minSalaryAsUSD":180000,"salaryHumanReadableText":"$180,000 - $400,000 per year"}`: {"180000", "400000"},
		`{"max":100,"min":80,"salaryType":"per hour","currencyCode":"USD","currencySymbol":"$","maxSalaryAsUSD":100,"minSalaryAsUSD":80}`:                                                                        {"166400", "208000"},
		// "$" symbol must not mask a non-USD code; the API's USD conversion is used instead
		`{"max":200000,"min":150000,"salaryType":"per year","currencyCode":"CAD","currencySymbol":"$","maxSalaryAsUSD":145000,"minSalaryAsUSD":109000}`: {"109000", "145000"},
		`{"max":200000,"min":150000,"currencyCode":"CAD","currencySymbol":"$"}`:                                                                         {"", ""},
		`{}`: {"", ""},
	}
	for in, want := range cases {
		lo, hi := salaryFromRaw(json.RawMessage(in))
		if lo != want[0] || hi != want[1] {
			t.Errorf("%s -> %s,%s want %v", in, lo, hi, want)
		}
	}
}

func TestFlexIDAcceptsNumberAndString(t *testing.T) {
	var j rrJob
	in := `{"id":123,"roleTitle":"x","company":{"id":456,"name":"Co"}}`
	if err := json.Unmarshal([]byte(in), &j); err != nil {
		t.Fatal(err)
	}
	if j.ID != "123" || j.Company.ID != "456" {
		t.Fatalf("got %q %q", j.ID, j.Company.ID)
	}
	in = `{"id":"abc","company":{"id":"def"}}`
	if err := json.Unmarshal([]byte(in), &j); err != nil {
		t.Fatal(err)
	}
	if j.ID != "abc" || j.Company.ID != "def" {
		t.Fatalf("got %q %q", j.ID, j.Company.ID)
	}
}

func TestPostedDateFormats(t *testing.T) {
	cases := map[string]string{
		`{"id":1,"created_at":"2026-11-20T14:03:00.000Z"}`:   "2026-11-20",
		`{"id":1,"createdAt":"2026-11-20 14:03:00.123+00"}`:  "2026-11-20",
		`{"id":1,"dateAdded":"2026-11-20"}`:                  "2026-11-20",
		`{"id":1,"created_at":1795132800}`:                   "2026-11-20",
		`{"id":1,"created_at":1795132800000}`:                "2026-11-20",
		`{"id":1,"created_at":null,"postedAt":"2026-11-19"}`: "2026-11-19",
		`{"id":1,"created_at":"yesterday"}`:                  "",
		`{"id":1}`:                                           "",
	}
	for in, want := range cases {
		var j rrJob
		if err := json.Unmarshal([]byte(in), &j); err != nil {
			t.Fatal(err)
		}
		if got := toJob(j, "").Posted; got != want {
			t.Errorf("%s: posted %q, want %q", in, got, want)
		}
	}
}

// Pages are newest first; page 2 holds a job past a 14-day cutoff, so each
// band fetches pages 1-2 and skips 3-4. Each band pages on its own.
func TestFetchRRStopsAtAgeCutoff(t *testing.T) {
	old := now
	now = func() time.Time { return time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC) }
	t.Cleanup(func() { now = old })
	dates := map[int][]string{1: {"2026-12-01", "2026-11-25"}, 2: {"2026-11-20", "2026-11-10"},
		3: {"2026-11-01"}, 4: {"2026-10-01"}}
	requests := map[string][]int{} // band -> pages fetched
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Filters map[string]any `json:"filters"`
		}
		json.NewDecoder(r.Body).Decode(&body)
		page := int(body.Filters["page"].(float64))
		band := body.Filters["companySizeFilters"].([]any)[0].(string)
		requests[band] = append(requests[band], page)
		var jobs []map[string]any
		for i, d := range dates[page] {
			jobs = append(jobs, map[string]any{"id": band + d + string(rune('a'+i)), "roleTitle": "Engineer",
				"url": "https://x/" + band + d, "created_at": d + "T10:00:00Z"})
		}
		json.NewEncoder(w).Encode(map[string]any{"jobOpenings": jobs,
			"pagination": map[string]any{"page": page, "hasNextPage": page < 4}})
	}))
	defer srv.Close()
	t.Setenv("RR_BASE_URL", srv.URL)
	t.Setenv("RR_API_KEY", "test-key")
	out := filepath.Join(t.TempDir(), "rr.json")
	if err := Run([]string{"-sizes", "51,200;201,500", "-out", out}, Default(), 14); err != nil {
		t.Fatal(err)
	}
	for _, band := range []string{"51,200", "201,500"} {
		if got := requests[band]; len(got) != 2 {
			t.Errorf("band %s fetched pages %v, want [1 2]", band, got)
		}
	}
	var jobs []boards.Job
	b, _ := os.ReadFile(out)
	json.Unmarshal(b, &jobs)
	if len(jobs) != 8 || jobs[0].Posted != "2026-12-01" {
		t.Errorf("got %d jobs, first %+v", len(jobs), jobs[0])
	}
	// -max-age-days 0 overrides the config and fetches every page.
	requests = map[string][]int{}
	if err := Run([]string{"-sizes", "201,500", "-max-age-days", "0", "-out", out}, Default(), 14); err != nil {
		t.Fatal(err)
	}
	if got := requests["201,500"]; len(got) != 4 {
		t.Errorf("no limit: fetched pages %v, want 1-4", got)
	}
}
