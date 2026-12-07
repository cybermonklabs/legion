package collect

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/sim/capacity"
	"github.com/sjawhar/legion/daemon/internal/sim/raw"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// traceSourcesOf reads a trace manifest with capacity's strict decoder, as `legion-sim collect`
// gives Config.ReadTraceManifest.
func traceSourcesOf(path string) (TraceSources, error) {
	m, digest, err := capacity.ReadTraceManifest(path)
	if err != nil {
		return TraceSources{}, err
	}
	return TraceSources{Digest: digest, Runs: m.SourceRuns()}, nil
}

// traceJob is one trace of acme/repo-1 in API-contract v18's trace-manifest shape: the job of the run
// and attempt given, its selection rule as given ("" for none), with one request.
func traceJob(id, uuid string, run, attempt int, rule string) string {
	selection := ""
	if rule != "" {
		selection = fmt.Sprintf(`"selection_rule":%q,`, rule)
	}
	return fmt.Sprintf(`{"event_name":"pull_request","job_duration_ns":null,"job_key":"build","matrix":{},"repository":"acme/repo-1","requests":[`+
		`{"api_host":"api.github.com","budget_owner_id":"acme/repo-1","budget_owner_kind":"actions_repository","charge_basis":null,"charge_class":"charged_rest",`+
		`"charge_upper_bound":null,"charged_units":1,"content_creation":false,"graphql_cost":null,"method":"GET","offset_ns":1000000000,"rate_limit":null,`+
		`"rate_reset":null,"rate_resource":"core","request_count":1,"request_seq":1,"response_offset_ns":null,"route":"/repos/acme/repo-1/pulls/10"}],%s`+
		`"source_job_instance_id":%q,"source_run_attempt":%d,"source_run_id":"%d","trace_id":%q,"workflow_path":".github/workflows/ci.yaml"}`,
		selection, uuid, attempt, run, id)
}

// traceManifestFile writes a trace manifest of the jobs given, with the top-level members given
// beside them, and answers its path.
func traceManifestFile(t *testing.T, top string, jobs ...string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "traces.json")
	body := fmt.Sprintf(`{"jobs":[%s],"producer_revision":"producer",%s"source_digest":"sha256:%s"}`, strings.Join(jobs, ","), top, strings.Repeat("6", 64))
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// tracedRunJSON is GitHub's single-run read of a pull request run of acme/repo-1.
func tracedRunJSON(id, attempt int, head string) string {
	return fmt.Sprintf(`{"id":%d,"name":"CI","event":"pull_request","path":".github/workflows/ci.yaml","head_branch":"legion/ACME-1","head_sha":%q,`+
		`"status":"completed","conclusion":"success","run_attempt":%d,"created_at":"2001-03-05T10:00:00Z","run_started_at":"2001-03-05T10:00:00Z",`+
		`"updated_at":"2001-03-05T10:30:00Z"}`, id, head, attempt)
}

// serveTracedRuns answers the reads of runs 9200 (two attempts, its jobs on two pages) and 9300 (one
// attempt, one page) of acme/repo-1.
func (f *fixture) serveTracedRuns(t *testing.T) func(http.ResponseWriter, *http.Request) bool {
	return func(w http.ResponseWriter, r *http.Request) bool {
		switch r.URL.Path {
		case "/repos/acme/repo-1/actions/runs/9200":
			fmt.Fprint(w, tracedRunJSON(9200, 2, strings.Repeat("7", 40)))
		case "/repos/acme/repo-1/actions/runs/9300":
			fmt.Fprint(w, tracedRunJSON(9300, 1, strings.Repeat("8", 40)))
		case "/repos/acme/repo-1/actions/runs/9200/jobs":
			if r.URL.Query().Get("filter") != "all" {
				t.Errorf("traced jobs query = %v", r.URL.Query())
			}
			if r.URL.Query().Get("page") == "2" {
				fmt.Fprintf(w, `{"total_count":3,"jobs":[%s]}`, jobJSON(92003, 9200, 2))
				return true
			}
			w.Header().Set("Link", "<"+f.cfg.GitHubAPI+r.URL.Path+"?filter=all&per_page=100&page=2>; rel=\"next\"")
			fmt.Fprintf(w, `{"total_count":3,"jobs":[%s,%s]}`, jobJSON(92001, 9200, 1), jobJSON(92002, 9200, 2))
		case "/repos/acme/repo-1/actions/runs/9300/jobs":
			if r.URL.Query().Get("filter") != "all" {
				t.Errorf("traced jobs query = %v", r.URL.Query())
			}
			fmt.Fprintf(w, `{"total_count":2,"jobs":[%s,%s]}`, jobJSON(93001, 9300, 1), jobJSON(93002, 9300, 1))
		default:
			return false
		}
		return true
	}
}

// TestACollectionReadsTheRunsATraceManifestNames: a collection with no census repository, given a
// trace manifest whose traces name run 9200 at attempts 1 and 2 and run 9300 twice at attempt 1,
// reads each run once and its jobs listing once, every page and every attempt with steps, and
// nothing else for the capacity facts; the capacity input then carries each run's head and jobs.
func TestACollectionReadsTheRunsATraceManifestNames(t *testing.T) {
	f := newFixture(t, filepath.Join(t.TempDir(), "raw"))
	f.cfg.TraceManifests = []string{traceManifestFile(t, `"schema_version":1,`,
		traceJob("trace-9200-1", "11111111-2222-4333-8444-555555555551", 9200, 1, "source_job"),
		traceJob("trace-9200-2", "11111111-2222-4333-8444-555555555552", 9200, 2, "source_job"),
		traceJob("trace-9300-a", "11111111-2222-4333-8444-555555555553", 9300, 1, "source_job"),
		traceJob("trace-9300-b", "11111111-2222-4333-8444-555555555554", 9300, 1, "unbounded"))}
	f.cfg.ReadTraceManifest = traceSourcesOf
	f.capacityHandler = f.serveTracedRuns(t)
	collected, err := Collect(context.Background(), f.cfg)
	if err != nil {
		t.Fatal(err)
	}
	reads := map[string]int{}
	for _, request := range f.github.all() {
		switch {
		case strings.HasPrefix(request.path, "/repos/acme/repo-1/actions/runs/9"):
			reads[request.path]++
		case capacityOnly(request):
			t.Errorf("a trace manifest enabled the capacity read %s?%s", request.path, request.query)
		}
	}
	if want := map[string]int{"/repos/acme/repo-1/actions/runs/9200": 1, "/repos/acme/repo-1/actions/runs/9200/jobs": 2,
		"/repos/acme/repo-1/actions/runs/9300": 1, "/repos/acme/repo-1/actions/runs/9300/jobs": 1}; !maps.Equal(reads, want) {
		t.Fatalf("traced reads = %v, want one read of each run and one listing of its jobs, every page", reads)
	}
	for name := range collected.Files {
		dir := capacityPath("acme/repo-1")
		if strings.HasPrefix(name, raw.RawCapacityDir+"/") && !strings.HasPrefix(name, dir+"/"+raw.TracedRunsDir+"/") && !strings.HasPrefix(name, dir+"/"+raw.TracedJobsDir+"/") {
			t.Errorf("a trace manifest enabled the capacity file %s", name)
		}
	}
	facts, err := raw.ReadCapacity(f.cfg.Out)
	if err != nil {
		t.Fatal(err)
	}
	w, err := raw.Build(f.cfg.Out, raw.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	windowDigest, _, err := window.Write(filepath.Join(t.TempDir(), "window.json.gz"), w)
	if err != nil {
		t.Fatal(err)
	}
	built, err := capacity.BuildInputs(facts, w, windowDigest)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "capacity.json.gz")
	digest, _, err := capacity.WriteInputs(path, built)
	if err != nil {
		t.Fatal(err)
	}
	input, _, err := capacity.ReadInputs(path, digest)
	if err != nil {
		t.Fatal(err)
	}
	r := input.Repositories["acme/repo-1"]
	if r == nil || len(r.TracedRuns) != 2 || r.TracedRuns[0].ID != 9200 || r.TracedRuns[0].HeadSHA != strings.Repeat("7", 40) || r.TracedRuns[0].Attempt != 2 ||
		r.TracedRuns[1].ID != 9300 || r.TracedRuns[1].HeadSHA != strings.Repeat("8", 40) {
		t.Fatalf("the capacity input's traced runs are %+v", r)
	}
	var jobs9200 []int
	for _, job := range r.TracedJobs[9200] {
		jobs9200 = append(jobs9200, job.Attempt)
		if len(job.Steps) != 1 {
			t.Errorf("traced job %d lost its steps", job.ID)
		}
	}
	if !slices.Equal(jobs9200, []int{1, 2, 2}) || len(r.TracedJobs[9300]) != 2 {
		t.Fatalf("the capacity input's traced jobs are %+v", r.TracedJobs)
	}
	if len(r.Runs) != 0 || len(r.Jobs) != 0 || r.Coverage != nil {
		t.Fatalf("the traced runs became the window's own runs or capacity coverage: %d runs, %d listings, %+v", len(r.Runs), len(r.Jobs), r.Coverage)
	}

	// A census collection whose window holds run 9100, which a trace names too, lists that run's
	// jobs once, for its capacity reads: the traced run takes that listing, reads it no second
	// time and writes no traced-jobs file of it.
	t.Run("a run the census reads list already has its jobs listing read once", func(t *testing.T) {
		f := newFixture(t, filepath.Join(t.TempDir(), "raw"))
		f.cfg.CensusRepository = "acme/repo-1"
		f.cfg.TraceManifests = []string{traceManifestFile(t, `"schema_version":1,`,
			traceJob("trace-9100", "11111111-2222-4333-8444-555555555555", 9100, 1, "source_job"))}
		f.cfg.ReadTraceManifest = traceSourcesOf
		f.capacityHandler = func(w http.ResponseWriter, r *http.Request) bool {
			switch r.URL.Path {
			case "/repos/acme/repo-1/actions/runs/9100":
				fmt.Fprint(w, tracedRunJSON(9100, 1, strings.Repeat("9", 40)))
			case "/repos/acme/repo-1/actions/runs/9100/jobs":
				fmt.Fprintf(w, `{"total_count":2,"jobs":[%s,%s]}`, jobJSON(91001, 9100, 1), jobJSON(91002, 9100, 1))
			default:
				return false
			}
			return true
		}
		collected, err := Collect(context.Background(), f.cfg)
		if err != nil {
			t.Fatal(err)
		}
		reads := map[string]int{}
		for _, request := range f.github.all() {
			if strings.HasPrefix(request.path, "/repos/acme/repo-1/actions/runs/9100") {
				reads[request.path]++
			}
		}
		if want := map[string]int{"/repos/acme/repo-1/actions/runs/9100": 1, "/repos/acme/repo-1/actions/runs/9100/jobs": 1}; !maps.Equal(reads, want) {
			t.Fatalf("run 9100's reads = %v, want %v", reads, want)
		}
		for name := range collected.Files {
			if strings.Contains(name, "/"+raw.TracedJobsDir+"/") {
				t.Errorf("the traced run's jobs were written again as %s", name)
			}
		}
		facts, err := raw.ReadCapacity(f.cfg.Out)
		if err != nil {
			t.Fatal(err)
		}
		if r := facts.Repositories["acme/repo-1"]; len(r.TracedRuns) != 1 || len(r.Jobs[9100]) != 2 || r.TracedJobs[9100] != nil {
			t.Fatalf("the census run's traced reads are %d runs, %d listed jobs and %d traced jobs", len(r.TracedRuns), len(r.Jobs[9100]), len(r.TracedJobs[9100]))
		}
	})
}

// TestACollectionRefusesAMalformedTraceManifest: a trace manifest with an unknown member, or a
// schema_version other than 1, stops the collection before it sends any request, to Dispatch or to
// GitHub; one whose trace names no selection_rule does not: that trace's run is collected, and the
// trace reads as unbounded.
func TestACollectionRefusesAMalformedTraceManifest(t *testing.T) {
	job := traceJob("trace-9300-a", "11111111-2222-4333-8444-555555555553", 9300, 1, "source_job")
	for _, row := range []struct {
		name, top, says string
	}{
		{"an unknown member", `"schema_version":1,"unknown":true,`, `"unknown"`},
		{"a schema_version other than 1", `"schema_version":2,`, "schema_version 2"},
	} {
		t.Run(row.name, func(t *testing.T) {
			f := newFixture(t, filepath.Join(t.TempDir(), "raw"))
			f.cfg.TraceManifests = []string{traceManifestFile(t, row.top, job)}
			f.cfg.ReadTraceManifest = traceSourcesOf
			f.capacityHandler = f.serveTracedRuns(t)
			_, err := Collect(context.Background(), f.cfg)
			if err == nil || !strings.Contains(err.Error(), row.says) {
				t.Fatalf("the collection ran on (%v), want a refusal naming %s", err, row.says)
			}
			if n := f.github.count() + f.dispatch.count(); n != 0 {
				t.Fatalf("the collection sent %d requests before refusing the manifest", n)
			}
			if entries, _ := os.ReadDir(f.cfg.Out); len(entries) != 0 {
				t.Fatalf("the collection wrote %d entries before refusing the manifest", len(entries))
			}
		})
	}

	t.Run("a missing selection_rule", func(t *testing.T) {
		f := newFixture(t, filepath.Join(t.TempDir(), "raw"))
		path := traceManifestFile(t, `"schema_version":1,`, traceJob("trace-9300-a", "11111111-2222-4333-8444-555555555553", 9300, 1, ""))
		f.cfg.TraceManifests = []string{path}
		f.cfg.ReadTraceManifest = traceSourcesOf
		f.capacityHandler = f.serveTracedRuns(t)
		if _, err := Collect(context.Background(), f.cfg); err != nil {
			t.Fatal(err)
		}
		facts, err := raw.ReadCapacity(f.cfg.Out)
		if err != nil {
			t.Fatal(err)
		}
		if r := facts.Repositories["acme/repo-1"]; r == nil || len(r.TracedRuns) != 1 || r.TracedRuns[0].ID != 9300 || len(r.TracedJobs[9300]) != 2 {
			t.Fatalf("the trace's run was not collected: %+v", r)
		}
		m, _, err := capacity.ReadTraceManifest(path)
		if err != nil {
			t.Fatal(err)
		}
		if rule, _ := m.Jobs[0].Rule(); rule != capacity.SelectionUnbounded {
			t.Fatalf("a missing selection_rule reads as %s", rule)
		}
	})
}
