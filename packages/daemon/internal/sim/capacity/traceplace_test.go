package capacity_test

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim"
	"github.com/sjawhar/legion/daemon/internal/sim/capacity"
	"github.com/sjawhar/legion/daemon/internal/sim/capacity/jobs"
	"github.com/sjawhar/legion/daemon/internal/sim/capacity/selection"
	"github.com/sjawhar/legion/daemon/internal/sim/raw"
)

// simulatedTraceSet is one trace of acme/widgets' job 81001 (run 8001, attempt 1), collected started
// at 10:00:00Z: a request at +2 s answered at +3 s, and a request at +65.5 s with no response; bound
// to the job through its bindings file, both written here in API contract v9's shapes and read with
// the strict decoders.
func simulatedTraceSet(t *testing.T) capacity.TraceSet {
	t.Helper()
	dir := t.TempDir()
	request := func(seq int, offset, response string) string {
		return fmt.Sprintf(`{"api_host":"api.github.com","budget_owner_id":"acme/widgets","budget_owner_kind":"actions_repository","charge_basis":null,`+
			`"charge_class":"charged_rest","charge_upper_bound":null,"charged_units":1,"content_creation":false,"graphql_cost":null,"method":"GET",`+
			`"offset_ns":%s,"rate_limit":15000,"rate_reset":null,"rate_resource":"core","request_count":1,"request_seq":%d,"response_offset_ns":%s,`+
			`"route":"/repos/acme/widgets/pulls/5"}`, offset, seq, response)
	}
	manifest := []byte(`{"jobs":[{"event_name":"pull_request","job_duration_ns":70000000000,"job_key":"build","matrix":{},"repository":"acme/widgets",` +
		`"requests":[` + request(1, "2000000000", "3000000000") + `,` + request(2, "65500000000", "null") + `],"selection_rule":"source_job",` +
		`"source_job_instance_id":"6e5d4c3b-2a19-4f08-9e7d-6c5b4a392817","source_run_attempt":1,"source_run_id":"8001","trace_id":"trace-8001-build",` +
		`"workflow_path":".github/workflows/ci.yaml"}],"producer_revision":"producer","schema_version":1,"source_digest":"sha256:` + strings.Repeat("5", 64) + `"}`)
	sum := sha256.Sum256(manifest)
	bindings := []byte(`{"jobs":[{"clock_anchor":null,"coverage":"complete","inventory_job_id":"81001","inventory_job_started_at":"2026-11-23T10:00:00Z",` +
		`"job_name":"build","job_started_at_source":"inventory","join":"unambiguous","run_attempt_started_at":null,"run_attempt_started_at_source":null,` +
		`"timing":{"bases":["utc_fallback"],"join":"unambiguous","reasons":[],"status":"complete"},"trace_id":"trace-8001-build"}],"producer_revision":"producer",` +
		`"reader_identity":{"app":"acme-shared-reader","dedicated_shared_reader":true,"installation_id":"100000001"},"reader_reads":{},"schema_version":1,` +
		`"trace_manifest_digest":"` + hex.EncodeToString(sum[:]) + `"}`)
	for name, data := range map[string][]byte{"traces.json": manifest, "trace-bindings.json": bindings} {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	m, manifestDigest, err := capacity.ReadTraceManifest(filepath.Join(dir, "traces.json"))
	if err != nil {
		t.Fatal(err)
	}
	b, bindingsDigest, err := capacity.ReadTraceBindings(filepath.Join(dir, "trace-bindings.json"), m, manifestDigest)
	if err != nil {
		t.Fatal(err)
	}
	started := time.Date(2026, 11, 23, 10, 0, 0, 0, time.UTC)
	success := "success"
	in := capacity.Inputs{Repositories: map[string]*raw.CapacityRepository{"acme/widgets": {
		TracedRuns: []raw.Run{{ID: 8001, Name: "CI", Event: "pull_request", Path: ".github/workflows/ci.yaml", HeadSHA: strings.Repeat("a", 40), Attempt: 1,
			Status: "completed", Conclusion: "success", Created: started.Add(-time.Minute), Updated: started.Add(2 * time.Minute)}},
		TracedJobs: map[int64][]raw.Job{8001: {{ID: 81001, Name: "build", RunID: 8001, Attempt: 1, Started: &started, Status: "completed", Conclusion: &success}}},
	}}}
	set, err := capacity.BindTraces(in, m, manifestDigest, b, bindingsDigest, selection.WorkloadHistorical)
	if err != nil {
		t.Fatal(err)
	}
	return set
}

// simulatedReport is a run's records of one job instance of acme/widgets whose intrinsic work came
// from job 81001, started at 10:07:30Z and, where stop is set, cancelled with that effective stop;
// beside it, a competing repository's recorded job, which plays no attempt of the run's own, and an
// instance of a repository whose jobs take no trace.
func simulatedReport(stop time.Time) *sim.CapacityReport {
	start := time.Date(2026, 11, 23, 10, 7, 30, 0, time.UTC)
	source := &sim.JobSource{RunID: 8001, RunAttempt: 1, JobID: 81001}
	run := &sim.RunRecord{Run: "run-1", Attempt: "run-1/1", Number: 1, Event: "pull_request", Workflow: ".github/workflows/ci.yaml"}
	events := []sim.CapacityEvent{
		{Kind: sim.EventWorkflowCreated, At: start.Add(-time.Minute), Repo: "acme/widgets", Run: run},
		{Kind: sim.EventJobStarted, At: start, Repo: "acme/widgets", Job: &sim.JobRecord{Instance: "copy-1/build", Attempt: "run-1/1", StartedAt: start, Source: source}},
		{Kind: sim.EventJobStarted, At: start, Repo: "acme/other", Job: &sim.JobRecord{Instance: "competing", StartedAt: start, Source: source}},
		{Kind: sim.EventJobStarted, At: start, Repo: "acme/untraced", Job: &sim.JobRecord{Instance: "untraced/build", Attempt: "run-2/1", StartedAt: start, Source: source}},
	}
	if !stop.IsZero() {
		events = append(events, sim.CapacityEvent{Kind: sim.EventJobEnded, At: stop, Repo: "acme/widgets", Job: &sim.JobRecord{Instance: "copy-1/build",
			Attempt: "run-1/1", StartedAt: start, EndedAt: stop, Source: source, CancelClass: "replaced", Outcome: "cancelled"}})
	}
	return &sim.CapacityReport{Mode: sim.ModeSimulatedHistorical, Events: events}
}

// TestASimulatedJobPlaysItsTraceFromItsSimulatedStart: a trace whose inventory start was 10:00:00Z,
// with requests at +2 s and +65.5 s and a response at +3 s, played for an instance whose simulated
// start is 10:07:30Z, places its requests at 10:07:32Z and 10:08:35.5Z and the response at
// 10:07:33Z; with that instance cancelled at an effective stop of 10:08:00Z, the second request is
// not played. The run's instances are read from its records (jobs.TracedInstances).
func TestASimulatedJobPlaysItsTraceFromItsSimulatedStart(t *testing.T) {
	t.Parallel()
	set := simulatedTraceSet(t)
	keep := map[string]bool{"acme/widgets": true}
	place := func(t *testing.T, stop time.Time) capacity.TraceContribution {
		t.Helper()
		instances := jobs.TracedInstances(simulatedReport(stop), keep)
		if len(instances) != 1 || instances[0].Instance != "copy-1/build" {
			t.Fatalf("the run's traced instances are %+v, want copy-1/build alone", instances)
		}
		contributions, err := set.Place("simulated_historical", instances)
		if err != nil {
			t.Fatal(err)
		}
		return contributions[0]
	}
	at := func(clock string) time.Time {
		v, err := time.Parse(time.RFC3339Nano, "2026-11-23T"+clock+"Z")
		if err != nil {
			t.Fatal(err)
		}
		return v
	}

	t.Run("rebased onto the simulated start", func(t *testing.T) {
		c := place(t, time.Time{})
		if c.Status != capacity.ContributionComplete || len(c.Requests) != 2 || c.AfterStop != 0 {
			t.Fatalf("the instance contributes %+v", c)
		}
		first, second := c.Requests[0], c.Requests[1]
		if !first.At.Equal(at("10:07:32")) || first.ResponseAt == nil || !first.ResponseAt.Equal(at("10:07:33")) {
			t.Errorf("request 1 at %s answered at %v, want 10:07:32Z and 10:07:33Z", first.At, first.ResponseAt)
		}
		if !second.At.Equal(at("10:08:35.5")) || second.ResponseAt != nil {
			t.Errorf("request 2 at %s answered at %v, want 10:08:35.5Z and no response", second.At, second.ResponseAt)
		}
	})

	t.Run("no request after the effective stop", func(t *testing.T) {
		c := place(t, at("10:08:00"))
		if len(c.Requests) != 1 || c.AfterStop != 1 || c.Requests[0].RequestSeq != 1 || !c.Requests[0].ResponseAt.Equal(at("10:07:33")) {
			t.Fatalf("the cancelled instance contributes %+v, want request 1 alone with its response and request 2 not played", c)
		}
	})
}
