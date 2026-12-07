package capacity

//ci:reads packages/daemon/internal/sim/raw/testdata/captured/** the cancel call time and webhook canceller tests read the policy fixture's captured actor runs, jobs, log extracts and annotations
//ci:reads .github/workflows/*.yaml the webhook canceller test holds the head's ci.yaml and merge-group-removed.yaml as a candidate revision's workflows

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/capacity/selection"
	"github.com/sjawhar/legion/daemon/internal/sim/raw"
)

// sha256Hex is the lower-case hex SHA-256 of data.
func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// The request fixtures (testdata/requests) are hand-written contract fixtures in API contract v9's
// derived shapes, written before the exporter exists: acme/widgets is a controlled repository, and
// the cancel-started trace binds the captured cancel-started job of the policy fixtures.
const (
	requestFixtures = "testdata/requests"
	widgetsRepo     = "acme/widgets"
)

func requestFixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(requestFixtures, name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// writeRequestFile writes data to a file of the test's own and answers its path.
func writeRequestFile(t *testing.T, name string, data []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// mutated is data, one JSON document, with change applied to its decoded members (numbers kept as
// written), encoded again; it fails the test where change leaves the document as it was.
func mutated(t *testing.T, data []byte, change func(doc map[string]any)) []byte {
	t.Helper()
	after := rewritten(t, data, change)
	if bytes.Equal(rewritten(t, data, func(map[string]any) {}), after) {
		t.Fatal("the case changed nothing")
	}
	return after
}

// rewritten is data, one JSON document, with change applied to its decoded members (numbers kept
// as written), encoded again.
func rewritten(t *testing.T, data []byte, change func(doc map[string]any)) []byte {
	t.Helper()
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var doc map[string]any
	if err := decoder.Decode(&doc); err != nil {
		t.Fatal(err)
	}
	change(doc)
	after, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	return after
}

// member is the object at the path of keys and list indexes under doc.
func member(doc map[string]any, path ...any) map[string]any {
	var at any = doc
	for _, step := range path {
		switch s := step.(type) {
		case string:
			at = at.(map[string]any)[s]
		case int:
			at = at.([]any)[s]
		}
	}
	return at.(map[string]any)
}

// widgetsInput is a controlled capacity input of acme/widgets holding the two runs the trace
// fixture names as `collect --trace-manifest` reads them: run 7001 (a pull request's run, head a…,
// attempt 1, proven at workflow revision c…) and run 7002 (a merge group's run, head b…, attempts 1
// and 2, its attempt 2 proven at workflow revision d…), with every job of every attempt.
func widgetsInput() Inputs {
	at := func(s string) *time.Time { v := utc(s); return &v }
	success := "success"
	job := func(id, run int64, attempt int, name, started string) raw.Job {
		return raw.Job{ID: id, Name: name, RunID: run, Attempt: attempt, Started: at(started), Status: "completed", Conclusion: &success}
	}
	r := &raw.CapacityRepository{
		TracedRuns: []raw.Run{
			{ID: 7001, Name: "CI", Event: "pull_request", Path: ".github/workflows/ci.yaml", HeadSHA: strings.Repeat("a", 40), Attempt: 1, Status: "completed",
				Conclusion: "success", Created: utc("2026-11-23T09:59:30Z"), Updated: utc("2026-11-23T11:05:00Z")},
			{ID: 7002, Name: "CI", Event: "merge_group", Path: ".github/workflows/ci.yaml", HeadSHA: strings.Repeat("b", 40), Attempt: 2, Status: "completed",
				Conclusion: "success", Created: utc("2026-11-24T08:59:30Z"), Updated: utc("2026-11-24T09:45:00Z")},
		},
		TracedJobs: map[int64][]raw.Job{
			7001: {job(71001, 7001, 1, "build", "2026-11-23T10:00:00Z"), job(71002, 7001, 1, "test", "2026-11-23T10:00:05Z")},
			7002: {job(72001, 7002, 1, "build (ubuntu-24.04)", "2026-11-24T09:00:00Z"), job(72002, 7002, 2, "build (ubuntu-24.04)", "2026-11-24T09:30:00Z")},
		},
	}
	proven := func(run int64, attempt int, event, commit string) selection.Provenance {
		return selection.Provenance{Repository: widgetsRepo, Run: run, Attempt: attempt, Event: event, Workflow: ".github/workflows/ci.yaml", Status: selection.Exact,
			WorkflowRevision: &selection.Revision{Commit: commit, Source: "controlled"}}
	}
	facts := &selection.Facts{Provenance: []selection.Provenance{proven(7001, 1, "pull_request", strings.Repeat("c", 40)),
		proven(7002, 2, "merge_group", strings.Repeat("d", 40))}}
	return Inputs{Repositories: map[string]*raw.CapacityRepository{widgetsRepo: r}, Selection: map[string]*selection.Facts{widgetsRepo: facts}}
}

// readTraceSet reads the trace manifest and bindings bytes given through their strict decoders
// and binds them to in under workload.
func readTraceSet(t *testing.T, in Inputs, manifest, bindings []byte, workload string) (TraceSet, error) {
	t.Helper()
	m, manifestDigest, err := ReadTraceManifest(writeRequestFile(t, "traces.json", manifest))
	if err != nil {
		t.Fatal(err)
	}
	b, bindingsDigest, err := ReadTraceBindings(writeRequestFile(t, "trace-bindings.json", bindings), m, manifestDigest)
	if err != nil {
		t.Fatal(err)
	}
	return BindTraces(in, m, manifestDigest, b, bindingsDigest, workload)
}

// rebound is the bindings fixture with change applied, its trace_manifest_digest that of manifest.
func rebound(t *testing.T, manifest []byte, change func(doc map[string]any)) []byte {
	t.Helper()
	return rewritten(t, requestFixture(t, "trace-bindings.json"), func(doc map[string]any) {
		doc["trace_manifest_digest"] = sha256Hex(manifest)
		change(doc)
	})
}

func traceNamed(t *testing.T, s TraceSet, id string) BoundTrace {
	t.Helper()
	i := slices.IndexFunc(s.Traces, func(bt BoundTrace) bool { return bt.Job.TraceID == id })
	if i < 0 {
		t.Fatalf("no trace %s", id)
	}
	return s.Traces[i]
}

func TestTheTraceBindingsAreReadStrictly(t *testing.T) {
	t.Parallel()
	manifest := requestFixture(t, "traces.json")
	m, digest, err := ReadTraceManifest(filepath.Join(requestFixtures, "traces.json"))
	if err != nil {
		t.Fatal(err)
	}
	read := func(t *testing.T, bindings []byte) error {
		t.Helper()
		_, _, err := ReadTraceBindings(writeRequestFile(t, "trace-bindings.json", bindings), m, digest)
		return err
	}

	t.Run("the fixture, with one ambiguous binding, is accepted", func(t *testing.T) {
		b, _, err := ReadTraceBindings(filepath.Join(requestFixtures, "trace-bindings.json"), m, digest)
		if err != nil {
			t.Fatal(err)
		}
		if ambiguous := b.bindingOf("trace-7001-test"); ambiguous.Join != "ambiguous" || ambiguous.InventoryJobID != nil {
			t.Fatalf("the ambiguous binding reads as %+v", ambiguous)
		}
		if !b.ReaderIdentity.DedicatedSharedReader || b.ReaderIdentity.InstallationID != "100000001" {
			t.Fatalf("the reader identity reads as %+v", b.ReaderIdentity)
		}
	})

	source := func(doc map[string]any) map[string]any { return member(doc, "jobs", 0) }
	for _, row := range []struct {
		name   string
		change func(doc map[string]any)
	}{
		{"an unknown member", func(doc map[string]any) { doc["unknown"] = true }},
		{"an unknown member of a binding", func(doc map[string]any) { source(doc)["inventory_run_id"] = "7001" }},
		{"a schema_version other than 1", func(doc map[string]any) { doc["schema_version"] = json.Number("2") }},
		{"a trace_manifest_digest that is not the manifest's", func(doc map[string]any) { doc["trace_manifest_digest"] = strings.Repeat("0", 64) }},
		{"a trace of the manifest missing", func(doc map[string]any) { doc["jobs"] = doc["jobs"].([]any)[:2] }},
		{"a trace bound twice", func(doc map[string]any) { doc["jobs"] = append(doc["jobs"].([]any), doc["jobs"].([]any)[1]) }},
		{"a trace the manifest lacks", func(doc map[string]any) { member(doc, "jobs", 2)["trace_id"] = "trace-elsewhere" }},
		{"a source_job trace whose join is ambiguous", func(doc map[string]any) {
			b := source(doc)
			b["join"], b["inventory_job_id"], b["inventory_job_started_at"] = "ambiguous", nil, nil
		}},
		{"a source_job trace whose coverage is not complete", func(doc map[string]any) { source(doc)["coverage"] = "missing close" }},
		{"a source_job trace whose timing is incomplete while its coverage is complete", func(doc map[string]any) {
			member(source(doc), "timing")["status"] = "incomplete"
		}},
		{"an inventory job id with no unambiguous join", func(doc map[string]any) { member(doc, "jobs", 2)["inventory_job_id"] = "71002" }},
		{"an inventory start that is no whole UTC second", func(doc map[string]any) { source(doc)["inventory_job_started_at"] = "2026-11-23T10:00:00.5Z" }},
		{"a clock anchor value that is no decimal string", func(doc map[string]any) { member(source(doc), "clock_anchor")["utc_ns"] = "+1763891999000000000" }},
	} {
		t.Run("refused: "+row.name, func(t *testing.T) {
			bindings := mutated(t, requestFixture(t, "trace-bindings.json"), row.change)
			err := read(t, bindings)
			if err == nil {
				t.Fatal("accepted it")
			}
			t.Logf("refused: %v", err)
		})
	}
	// The manifest's bytes, not its meaning, are what the digest names.
	if sha256Hex(manifest) != digest {
		t.Fatal("the manifest's digest is not the SHA-256 of its bytes")
	}
}

func TestObservationCoverageIsReadStrictly(t *testing.T) {
	t.Parallel()
	const source = "sha256:2222222222222222222222222222222222222222222222222222222222222222"
	evidence := &EvidenceRef{Digest: "sha256:b9f7b32457be92db6d91f36146eb0b08b21370dfeea977b314b41315dec3e49c",
		Files: []EvidenceFile{{Artifact: "acme/webhook-cancel-calls", Digest: "sha256:" + strings.Repeat("a", 64), Version: "3"}}}
	own := &EvidenceRef{Digest: source, Files: evidence.Files}
	from, end := utc("2026-11-23T08:00:00Z"), utc("2026-11-23T11:00:00Z")
	interval := func(start, stop, status string, ref *EvidenceRef, gaps ...CoverageGap) CoverageInterval {
		return CoverageInterval{Basis: "per_call_log", Start: utc(start), End: utc(stop), Status: status, EvidenceRef: ref, Gaps: append([]CoverageGap{}, gaps...)}
	}
	caller := func(intervals ...CoverageInterval) BackgroundCaller {
		return BackgroundCaller{CallerID: "c", LoadRelation: RelationFixed, ObservationCoverage: &intervals, ObservedEvents: []ObservedEvent{}}
	}
	gap := CoverageGap{Start: utc("2026-11-23T08:30:00Z"), End: utc("2026-11-23T09:00:00Z"), Reason: "the per-call log rotated"}
	observedOnly := interval("2026-11-23T08:00:00Z", "2026-11-23T11:00:00Z", "complete", evidence)
	observedOnly.Basis = "observed_events"

	for _, row := range []struct {
		name   string
		caller BackgroundCaller
	}{
		{"overlapping intervals", caller(interval("2026-11-23T08:00:00Z", "2026-11-23T09:30:00Z", "complete", evidence),
			interval("2026-11-23T09:00:00Z", "2026-11-23T11:00:00Z", "complete", evidence))},
		{"an end before its start", caller(interval("2026-11-23T10:00:00Z", "2026-11-23T09:00:00Z", "partial", evidence))},
		{"a complete interval without an evidence_ref", caller(interval("2026-11-23T08:00:00Z", "2026-11-23T11:00:00Z", "complete", nil))},
		{"a complete interval on the observed list alone, by its basis", caller(observedOnly)},
		{"a complete interval on the observed list alone, by its evidence's digest", caller(interval("2026-11-23T08:00:00Z", "2026-11-23T11:00:00Z", "complete", own))},
		{"gaps on a complete interval", caller(interval("2026-11-23T08:00:00Z", "2026-11-23T11:00:00Z", "complete", evidence, gap))},
	} {
		t.Run("invalid, read as unknown: "+row.name, func(t *testing.T) {
			spans := row.caller.CoverageOver(source, from, end)
			if len(spans) != 1 || spans[0].Status != CoverageStatusUnknown || !spans[0].Start.Equal(from) || !spans[0].End.Equal(end) ||
				!strings.Contains(spans[0].Reason, "invalid") {
				t.Fatalf("coverage %+v, want the whole span unknown as invalid", spans)
			}
		})
	}

	t.Run("an invalid coverage is no refusal of the manifest", func(t *testing.T) {
		data := mutated(t, requestFixture(t, "background.json"), func(doc map[string]any) {
			coverage := member(doc, "callers", 0)["observation_coverage"].([]any)
			overlapping := map[string]any{}
			for k, v := range coverage[0].(map[string]any) {
				overlapping[k] = v
			}
			overlapping["start"], overlapping["end"] = "2026-11-24T00:00:00Z", "2026-12-01T00:00:00Z"
			member(doc, "callers", 0)["observation_coverage"] = append(coverage, overlapping)
		})
		m, _, err := ReadBackgroundManifest(writeRequestFile(t, "background.json", data))
		if err != nil {
			t.Fatal(err)
		}
		spans := m.Callers[0].CoverageOver(m.SourceDigest, utc("2026-11-23T00:00:00Z"), utc("2026-11-30T00:00:00Z"))
		if len(spans) != 1 || spans[0].Status != CoverageStatusUnknown {
			t.Fatalf("overlapping coverage reads as %+v", spans)
		}
	})

	t.Run("time between two intervals is unknown", func(t *testing.T) {
		spans := caller(interval("2026-11-23T08:00:00Z", "2026-11-23T09:00:00Z", "complete", evidence),
			interval("2026-11-23T10:00:00Z", "2026-11-23T11:00:00Z", "complete", evidence)).CoverageOver(source, from, end)
		want := []string{"complete 08:00-09:00", "unknown 09:00-10:00", "complete 10:00-11:00"}
		if got := spanWords(spans); !slices.Equal(got, want) {
			t.Fatalf("coverage %v, want %v", got, want)
		}
	})

	t.Run("two complete intervals that meet cover their union with no gap", func(t *testing.T) {
		spans := caller(interval("2026-11-23T08:00:00Z", "2026-11-23T09:30:00Z", "complete", evidence),
			interval("2026-11-23T09:30:00Z", "2026-11-23T11:00:00Z", "complete", evidence)).CoverageOver(source, from, end)
		if got, want := spanWords(spans), []string{"complete 08:00-11:00"}; !slices.Equal(got, want) {
			t.Fatalf("coverage %v, want %v", got, want)
		}
	})

	t.Run("a missing observation_coverage is unknown for the whole period", func(t *testing.T) {
		c := BackgroundCaller{CallerID: "c", LoadRelation: RelationFixed}
		if got, want := spanWords(c.CoverageOver(source, from, end)), []string{"unknown 08:00-11:00"}; !slices.Equal(got, want) {
			t.Fatalf("coverage %v, want %v", got, want)
		}
	})

	t.Run("a valid partial interval keeps its gaps", func(t *testing.T) {
		spans := caller(interval("2026-11-23T08:00:00Z", "2026-11-23T11:00:00Z", "partial", evidence, gap)).CoverageOver(source, from, end)
		if len(spans) != 1 || spans[0].Status != CoverageStatusPartial || !reflect.DeepEqual(spans[0].Gaps, []CoverageGap{gap}) {
			t.Fatalf("coverage %+v, want one partial span with its gap", spans)
		}
	})

	t.Run("a complete interval with no events reads as zero requests", func(t *testing.T) {
		c := caller(interval("2026-11-23T08:00:00Z", "2026-11-23T11:00:00Z", "complete", evidence))
		if got := spanWords(c.CoverageOver(source, from, end)); !slices.Equal(got, []string{"complete 08:00-11:00"}) || c.ObservedRequests(from, end) != 0 {
			t.Fatalf("coverage %v with %d requests, want complete and zero", got, c.ObservedRequests(from, end))
		}
	})

	t.Run("the bound and the load relation change no coverage verdict", func(t *testing.T) {
		base := caller(interval("2026-11-23T08:00:00Z", "2026-11-23T09:00:00Z", "complete", evidence),
			interval("2026-11-23T09:00:00Z", "2026-11-23T11:00:00Z", "partial", evidence, CoverageGap{Start: utc("2026-11-23T10:00:00Z"),
				End: utc("2026-11-23T10:30:00Z"), Reason: "rotated"}))
		bounded := base
		bounded.LoadRelation = RelationBounded
		bounded.Bound = &CallerBound{Interval: BoundInterval{Start: from, End: end}, Justification: "a bound", Value: 40}
		unknown := base
		unknown.LoadRelation = RelationUnknown
		want := base.CoverageOver(source, from, end)
		for _, c := range []BackgroundCaller{bounded, unknown} {
			if got := c.CoverageOver(source, from, end); !reflect.DeepEqual(got, want) {
				t.Fatalf("a %s caller's coverage %+v, want %+v", c.LoadRelation, got, want)
			}
		}
	})
}

// spanWords is each span as "<status> <hh:mm>-<hh:mm>".
func spanWords(spans []CoverageSpan) []string {
	var out []string
	for _, s := range spans {
		out = append(out, s.Status+" "+s.Start.Format("15:04")+"-"+s.End.Format("15:04"))
	}
	return out
}

func TestTheCancelCallTimeComesFromItsTraceBinding(t *testing.T) {
	t.Parallel()
	in, digest := fixturePolicyInput(t)
	manifest, bindings := requestFixture(t, "cancel-traces.json"), requestFixture(t, "cancel-bindings.json")
	policy := func(t *testing.T, manifest, bindings []byte) CancellationPolicy {
		t.Helper()
		set, err := readTraceSet(t, in, manifest, bindings, selection.WorkloadHistorical)
		if err != nil {
			t.Fatal(err)
		}
		p, err := BuildCancellationPolicy(in, digest, PolicyInputs{Traces: &set}, selection.WorkloadHistorical, fixtureProducer)
		if err != nil {
			t.Fatal(err)
		}
		if p.TraceManifestDigest == nil || *p.TraceManifestDigest != set.ManifestDigest || p.TraceBindingsDigest == nil || *p.TraceBindingsDigest != set.BindingsDigest {
			t.Fatalf("the policy names the traces %v and %v", p.TraceManifestDigest, p.TraceBindingsDigest)
		}
		return p
	}

	// Job 146269995458, the cancel-started job of run 47708988246, was collected started at
	// 22:16:10Z; its force-cancel of run 47707008048 is at offset 4.25 s, so the request is
	// 22:16:14.25Z, and run 47707008048's 13 running jobs, which stopped at 22:16:19Z, each give
	// 4.75 s, 4 whole seconds. The step that wrote the decision began at 22:16:14Z (5 s).
	t.Run("a source_job trace gives the call's own time", func(t *testing.T) {
		delays, request := delaysOf(t, actsOf(policy(t, manifest, bindings))["started_act"], 47707008048)
		if !request.Equal(utc("2026-12-06T22:16:10Z").Add(4250*time.Millisecond)) || !slices.Equal(delays, repeated(13, 4)) {
			t.Fatalf("the started act's request %s with delays %v, want 22:16:14.25Z and thirteen of 4", request, delays)
		}
	})

	stepStart := func(t *testing.T, p CancellationPolicy) {
		t.Helper()
		delays, request := delaysOf(t, actsOf(p)["started_act"], 47707008048)
		if !request.Equal(utc("2026-12-06T22:16:14Z")) || !slices.Equal(delays, repeated(13, 5)) {
			t.Fatalf("the started act's request %s with delays %v, want the step's start 22:16:14Z and thirteen of 5", request, delays)
		}
	}
	t.Run("an unbounded trace keeps the step's start", func(t *testing.T) {
		unbounded := mutated(t, manifest, func(doc map[string]any) { member(doc, "jobs", 0)["selection_rule"] = SelectionUnbounded })
		stepStart(t, policy(t, unbounded, mutated(t, bindings, func(doc map[string]any) { doc["trace_manifest_digest"] = sha256Hex(unbounded) })))
	})
	t.Run("a binding that names no inventory job keeps the step's start", func(t *testing.T) {
		unbounded := mutated(t, manifest, func(doc map[string]any) { member(doc, "jobs", 0)["selection_rule"] = SelectionUnbounded })
		ambiguous := mutated(t, bindings, func(doc map[string]any) {
			doc["trace_manifest_digest"] = sha256Hex(unbounded)
			b := member(doc, "jobs", 0)
			b["join"], b["inventory_job_id"], b["inventory_job_started_at"], b["job_name"] = "ambiguous", nil, nil, nil
			member(b, "timing")["join"], member(b, "timing")["status"] = "ambiguous", TimingIncomplete
		})
		stepStart(t, policy(t, unbounded, ambiguous))
	})
	t.Run("no trace of the job keeps the step's start", func(t *testing.T) {
		empty := mutated(t, manifest, func(doc map[string]any) { doc["jobs"] = []any{} })
		stepStart(t, policy(t, empty, mutated(t, bindings, func(doc map[string]any) {
			doc["trace_manifest_digest"], doc["jobs"] = sha256Hex(empty), []any{}
		})))
	})
}

// candidatePolicyInput is the policy fixture's input with the head's ci.yaml and
// merge-group-removed.yaml as the candidate's workflows, as the candidate row of
// TestTheCancellationPolicyIsWrittenFromTheRecord holds them.
func candidatePolicyInput(t *testing.T, candidate string) Inputs {
	t.Helper()
	in := policyFixtureInput(t)
	r := in.Repositories[legionRepo]
	r.Coverage.CandidateRevision = candidate
	for _, path := range []string{".github/workflows/ci.yaml", ".github/workflows/merge-group-removed.yaml"} {
		data, err := os.ReadFile(filepath.Join(inventoryRoot(), filepath.FromSlash(path)))
		if err != nil {
			t.Fatal(err)
		}
		content := string(data)
		r.Sources = append(r.Sources, raw.SourceFile{Repository: legionRepo, Revision: candidate, Path: path, BlobSHA: raw.BlobSHA(data), Content: &content,
			Source: "git", ReadAt: in.End})
	}
	return in
}

func TestTheWebhookCancellerIsPlayedOnce(t *testing.T) {
	t.Parallel()
	const candidate = "abcdefabcdefabcdefabcdefabcdefabcdefabcd"
	in := candidatePolicyInput(t, candidate)
	_, digest := fixturePolicyInput(t)
	background, backgroundDigest, err := ReadBackgroundManifest(filepath.Join(requestFixtures, "background.json"))
	if err != nil {
		t.Fatal(err)
	}
	extra := func(caller string) PolicyInputs {
		return PolicyInputs{Background: &background, BackgroundDigest: &backgroundDigest, CancellerCaller: caller}
	}

	t.Run("the caller the background manifest holds is written into the policy", func(t *testing.T) {
		p, err := BuildCancellationPolicy(in, digest, extra("dispatch-webhook-canceller"), candidate, fixtureProducer)
		if err != nil {
			t.Fatal(err)
		}
		webhook := actsOf(p)[ActWebhook]
		if p.CancellerCaller == nil || *p.CancellerCaller != "dispatch-webhook-canceller" || p.BackgroundDigest == nil || *p.BackgroundDigest != backgroundDigest {
			t.Fatalf("the policy names the canceller %v of the background %v", p.CancellerCaller, p.BackgroundDigest)
		}
		if webhook.APICalls.Status != CallsRecorded || webhook.APICalls.Bound != nil || !strings.Contains(webhook.APICalls.Source, "dispatch-webhook-canceller") {
			t.Fatalf("the webhook canceller's calls are %+v, want the caller's per-call records and no bound", webhook.APICalls)
		}
		path := filepath.Join(t.TempDir(), "cancellation-policy.json")
		if _, _, err := WriteCancellationPolicy(path, p); err != nil {
			t.Fatal(err)
		}
		if read, _, err := ReadCancellationPolicy(path); err != nil || !reflect.DeepEqual(read, p) {
			t.Fatalf("the policy reads back as another (%v)", err)
		}
	})

	t.Run("an id the background manifest lacks is refused", func(t *testing.T) {
		if _, err := BuildCancellationPolicy(in, digest, extra("another-canceller"), candidate, fixtureProducer); err == nil ||
			!strings.Contains(err.Error(), "another-canceller") {
			t.Fatalf("the policy took a caller the manifest lacks (%v)", err)
		}
	})

	t.Run("with no caller named, the calls stay #7310's bound", func(t *testing.T) {
		p, err := BuildCancellationPolicy(in, digest, extra(""), candidate, fixtureProducer)
		if err != nil {
			t.Fatal(err)
		}
		if calls := actsOf(p)[ActWebhook].APICalls; p.CancellerCaller != nil || calls.Status != CallsBounded || calls.Bound == nil {
			t.Fatalf("the webhook canceller's calls are %+v", calls)
		}
	})
}

func TestHistoricalTraceManifestAcceptsMultipleRevisions(t *testing.T) {
	t.Parallel()
	manifest, bindings := requestFixture(t, "traces.json"), requestFixture(t, "trace-bindings.json")
	set, err := readTraceSet(t, widgetsInput(), manifest, bindings, selection.WorkloadHistorical)
	if err != nil {
		t.Fatal(err)
	}
	// Two runs at two physical heads and two proven workflow revisions, and two recorder UUIDs,
	// each trace bound to its own inventory job.
	for _, want := range []struct {
		trace, uuid, head, revision string
		job                         int64
	}{
		{"trace-7001-build", "0b6f3c1e-4a2d-4c5e-9f10-2a3b4c5d6e71", strings.Repeat("a", 40), strings.Repeat("c", 40), 71001},
		{"trace-7002-build-attempt-2", "5d2e8f90-1c3b-4a7d-8e6f-0a1b2c3d4e5f", strings.Repeat("b", 40), strings.Repeat("d", 40), 72002},
	} {
		bt := traceNamed(t, set, want.trace)
		if bt.Status != TraceBound || bt.Inventory.ID != want.job || bt.Job.SourceJobInstanceID != want.uuid || bt.Run.HeadSHA != want.head || bt.Revision != want.revision {
			t.Errorf("%s is %s (%s), bound to job %v at head %s and revision %s", want.trace, bt.Status, bt.Reason, bt.Inventory, bt.Run.HeadSHA, bt.Revision)
		}
	}
	contributions, err := set.Place(modeRecordedSchedule, []TracedInstance{
		{Instance: "recorded:71001", Repository: widgetsRepo, RunID: 7001, RunAttempt: 1, JobID: 71001, Start: utc("2026-11-23T10:00:00Z")},
		{Instance: "recorded:72002", Repository: widgetsRepo, RunID: 7002, RunAttempt: 2, JobID: 72002, Start: utc("2026-11-24T09:30:00Z")},
	})
	if err != nil {
		t.Fatal(err)
	}
	for i, trace := range []string{"trace-7001-build", "trace-7002-build-attempt-2"} {
		c := contributions[i]
		if c.TraceID != trace || c.Status != ContributionComplete || slices.ContainsFunc(c.Requests, func(p PlacedRequest) bool { return p.TraceID != trace }) {
			t.Errorf("instance %s takes %+v, want %s's requests alone", c.Instance, c, trace)
		}
	}

	t.Run("the request input binds each trace to its own job and names no common head", func(t *testing.T) {
		reference := sha256Hex([]byte("reference"))
		sidecar, err := BuildRequestInput(modeSimulatedHistorical, selection.WorkloadHistorical, set, reference, nil, "")
		if err != nil {
			t.Fatal(err)
		}
		if sidecar.TracesWorkloadHead != nil || sidecar.RecordedObservations != nil {
			t.Fatalf("a historical request input names the head %v and recorded observations %v", sidecar.TracesWorkloadHead, sidecar.RecordedObservations)
		}
		traces := sidecar.Templates.Traces
		if len(traces) != 3 || *traces[0].InventoryJobID != "71001" || *traces[0].WorkflowRevision != strings.Repeat("c", 40) ||
			*traces[1].InventoryJobID != "72002" || *traces[1].WorkflowRevision != strings.Repeat("d", 40) || traces[2].InventoryJobID != nil ||
			traces[2].SelectionRule != SelectionUnbounded || traces[2].Status != TraceIncomplete {
			t.Fatalf("the request input's traces are %+v", traces)
		}
		first, second := filepath.Join(t.TempDir(), "a.json"), filepath.Join(t.TempDir(), "b.json")
		digest, _, err := WriteRequestInput(first, sidecar)
		if err != nil {
			t.Fatal(err)
		}
		again, _, err := WriteRequestInput(second, sidecar)
		if err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(first)
		if err != nil {
			t.Fatal(err)
		}
		if digest != again || digest != sha256Hex(data) || !bytes.Contains(data, []byte(`"traces_workload_head": null`)) {
			t.Fatalf("the request input's bytes are not one canonical document: %s and %s", digest, again)
		}
	})
}

func TestTraceBindingMismatchIsRefused(t *testing.T) {
	t.Parallel()
	manifest := requestFixture(t, "traces.json")
	bind := func(t *testing.T, manifest []byte, change func(doc map[string]any)) (TraceSet, error) {
		t.Helper()
		return readTraceSet(t, widgetsInput(), manifest, rebound(t, manifest, change), selection.WorkloadHistorical)
	}
	for _, row := range []struct {
		name     string
		manifest []byte
		change   func(doc map[string]any)
	}{
		{"a trace mapped to another job's run", manifest, func(doc map[string]any) {
			member(doc, "jobs", 0)["inventory_job_id"], member(doc, "jobs", 0)["inventory_job_started_at"] = "72002", "2026-11-24T09:30:00Z"
		}},
		{"a trace mapped to another attempt of its run", mutated(t, manifest, func(doc map[string]any) {
			member(doc, "jobs", 1)["source_run_attempt"] = json.Number("1")
		}), func(map[string]any) {}},
		{"one recorder UUID bound to two jobs", mutated(t, manifest, func(doc map[string]any) {
			member(doc, "jobs", 1)["source_job_instance_id"] = member(doc, "jobs", 0)["source_job_instance_id"]
		}), func(map[string]any) {}},
		{"one inventory job bound to two traces", mutated(t, manifest, func(doc map[string]any) {
			member(doc, "jobs", 1)["source_run_id"], member(doc, "jobs", 1)["source_run_attempt"], member(doc, "jobs", 1)["event_name"] = "7001", json.Number("1"), "pull_request"
		}), func(doc map[string]any) {
			b := member(doc, "jobs", 1)
			b["inventory_job_id"], b["inventory_job_started_at"], b["job_name"] = "71001", "2026-11-23T10:00:00Z", "build"
		}},
		{"a trace of another workflow event than its run", mutated(t, manifest, func(doc map[string]any) {
			member(doc, "jobs", 0)["event_name"] = "push"
		}), func(map[string]any) {}},
	} {
		t.Run("refused: "+row.name, func(t *testing.T) {
			if _, err := bind(t, row.manifest, row.change); err == nil {
				t.Fatal("accepted it")
			}
		})
	}

	t.Run("refused: a trace whose proven revision is not its instance's", func(t *testing.T) {
		set, err := bind(t, manifest, func(map[string]any) {})
		if err == nil {
			_, err = set.Place(modeSimulatedHistorical, []TracedInstance{{Instance: "sim-1", Repository: widgetsRepo, RunID: 7001, RunAttempt: 1, JobID: 71001,
				Revision: strings.Repeat("e", 40), Start: utc("2026-11-25T10:00:00Z")}})
		}
		if err == nil || !strings.Contains(err.Error(), strings.Repeat("c", 40)) {
			t.Fatalf("a trace of revision c… served an instance of revision e… (%v)", err)
		}
	})

	t.Run("an ambiguous UUID/inventory join is incomplete", func(t *testing.T) {
		set, err := bind(t, manifest, func(map[string]any) {})
		if err != nil {
			t.Fatal(err)
		}
		if bt := traceNamed(t, set, "trace-7001-test"); bt.Status != TraceIncomplete || bt.Inventory != nil || !strings.Contains(bt.Reason, "ambiguous") {
			t.Fatalf("the ambiguous trace is %s (%s)", bt.Status, bt.Reason)
		}
		contributions, err := set.Place(modeRecordedSchedule, []TracedInstance{{Instance: "recorded:71002", Repository: widgetsRepo, RunID: 7001, RunAttempt: 1,
			JobID: 71002, Start: utc("2026-11-23T10:00:05Z")}})
		if err != nil {
			t.Fatal(err)
		}
		if c := contributions[0]; c.Status != ContributionIncomplete || c.TraceID != "" || len(c.Reasons) != 1 || !strings.Contains(c.Reasons[0], "job 71002") {
			t.Fatalf("the job no trace binds contributes %+v, want incomplete naming it", c)
		}
	})
}

func TestABindingToAnotherJobIsRefused(t *testing.T) {
	t.Parallel()
	manifest := requestFixture(t, "traces.json")
	for _, row := range []struct {
		name, says string
		change     func(doc map[string]any)
	}{
		{"an inventory job of another run attempt", "attempt 1", func(doc map[string]any) {
			member(doc, "jobs", 1)["inventory_job_id"], member(doc, "jobs", 1)["inventory_job_started_at"] = "72001", "2026-11-24T09:00:00Z"
		}},
		{"an inventory start that is not the collected started_at", "started_at", func(doc map[string]any) {
			member(doc, "jobs", 0)["inventory_job_started_at"] = "2026-11-23T10:00:01Z"
		}},
		{"an inventory job no run of the input holds", "no job of run 7001", func(doc map[string]any) {
			member(doc, "jobs", 0)["inventory_job_id"] = "79999"
		}},
		{"a rendered name that is not the collected job's", "test", func(doc map[string]any) { member(doc, "jobs", 0)["job_name"] = "test" }},
	} {
		t.Run(row.name, func(t *testing.T) {
			_, err := readTraceSet(t, widgetsInput(), manifest, rebound(t, manifest, row.change), selection.WorkloadHistorical)
			if err == nil || !strings.Contains(err.Error(), row.says) {
				t.Fatalf("accepted it, or refused it without naming %q (%v)", row.says, err)
			}
		})
	}
}

func TestRecordedScheduleRequestsKeepObservedTimes(t *testing.T) {
	t.Parallel()
	set, err := readTraceSet(t, widgetsInput(), requestFixture(t, "traces.json"), requestFixture(t, "trace-bindings.json"), selection.WorkloadHistorical)
	if err != nil {
		t.Fatal(err)
	}
	// The recorded play starts each job at its collected started_at; placement takes its origin
	// from the job the binding names, I, whatever start the instance was played at.
	contributions, err := set.Place(modeRecordedSchedule, []TracedInstance{
		{Instance: "recorded:71001", Repository: widgetsRepo, RunID: 7001, RunAttempt: 1, JobID: 71001, Start: utc("2026-11-23T10:00:00Z")},
		{Instance: "recorded:72002", Repository: widgetsRepo, RunID: 7002, RunAttempt: 2, JobID: 72002, Start: utc("2026-11-24T09:30:00Z")},
		{Instance: "recorded:71002", Repository: widgetsRepo, RunID: 7001, RunAttempt: 1, JobID: 71002, Start: utc("2026-11-23T10:00:05Z")},
	})
	if err != nil {
		t.Fatal(err)
	}
	at := func(s string, ns int) time.Time { return utc(s).Add(time.Duration(ns)) }
	type placed struct {
		seq      int64
		at       time.Time
		response *time.Time
	}
	response := func(s string, ns int) *time.Time { v := at(s, ns); return &v }
	// Job 71001, I = 10:00:00Z: request 1 at +1 000 000 123 ns, its response at +1.25 s; request 2
	// at -0.5 s, before I, with no response; request 3 at +3 600 000 000 987 ns, its response at
	// +3 600.1 s. Job 72002, I = 09:30:00Z of the next day: request 1 at +2 s, response +2.1 s.
	want := map[string][]placed{
		"recorded:71001": {
			{1, at("2026-11-23T10:00:01Z", 123), response("2026-11-23T10:00:01Z", 250000000)},
			{2, at("2026-11-23T09:59:59Z", 500000000), nil},
			{3, at("2026-11-23T11:00:00Z", 987), response("2026-11-23T11:00:00Z", 100000000)},
		},
		"recorded:72002": {{1, at("2026-11-24T09:30:02Z", 0), response("2026-11-24T09:30:02Z", 100000000)}},
	}
	for _, c := range contributions[:2] {
		var got []placed
		for _, p := range c.Requests {
			got = append(got, placed{p.RequestSeq, p.At, p.ResponseAt})
		}
		if !reflect.DeepEqual(got, want[c.Instance]) || c.Status != ContributionComplete {
			t.Errorf("%s places %+v (%s), want %+v", c.Instance, got, c.Status, want[c.Instance])
		}
	}
	// Job 71002's trace has no unambiguous join and no selection_rule: the job's contribution is
	// incomplete, naming the job, never zero traffic, and no identity is invented for the trace,
	// which stays in the set, incomplete, its one request kept.
	if c := contributions[2]; c.Status != ContributionIncomplete || c.TraceID != "" || len(c.Requests) != 0 || !strings.Contains(c.Reasons[0], "job 71002") {
		t.Fatalf("the job of the unbounded trace contributes %+v", c)
	}
	if bt := traceNamed(t, set, "trace-7001-test"); bt.Status != TraceIncomplete || bt.Rule != SelectionUnbounded || len(bt.Job.Requests) != 1 {
		t.Fatalf("the unbounded trace is %s under %s with %d requests", bt.Status, bt.Rule, len(bt.Job.Requests))
	}
}

func TestCandidatePrAndMergeGroupTracesMatchPerJob(t *testing.T) {
	t.Parallel()
	final := strings.Repeat("f", 40)
	workflow := "on: [pull_request, merge_group]\njobs:\n  build:\n    runs-on: ubuntu-24.04\n    steps:\n      - uses: ./.github/actions/setup\n" +
		"      - run: bash .github/scripts/build.sh --all\n"
	source := func(revision, path, content string) raw.SourceFile {
		return raw.SourceFile{Repository: widgetsRepo, Revision: revision, Path: path, BlobSHA: raw.BlobSHA([]byte(content)), Content: &content, Source: "git",
			ReadAt: utc("2026-11-30T00:00:00Z")}
	}
	// The pull request's run stands at head a…, the merge group's at head b…: two physical commits,
	// each holding the final workload's workflow, script and local action.
	files := func(script string) []raw.SourceFile {
		var out []raw.SourceFile
		for _, revision := range []string{strings.Repeat("a", 40), strings.Repeat("b", 40), final} {
			body := "#!/bin/bash\nmake all\n"
			if revision == strings.Repeat("b", 40) {
				body = script
			}
			out = append(out, source(revision, ".github/workflows/ci.yaml", workflow), source(revision, ".github/scripts/build.sh", body),
				source(revision, ".github/actions/setup/action.yml", "runs:\n  using: composite\n  steps: []\n"))
		}
		return out
	}
	manifest, bindings := requestFixture(t, "traces.json"), requestFixture(t, "trace-bindings.json")
	bind := func(t *testing.T, script string) TraceSet {
		t.Helper()
		in := widgetsInput()
		in.Repositories[widgetsRepo].Sources = files(script)
		set, err := readTraceSet(t, in, manifest, bindings, final)
		if err != nil {
			t.Fatal(err)
		}
		return set
	}

	t.Run("both traces match the final workload, job by job", func(t *testing.T) {
		set := bind(t, "#!/bin/bash\nmake all\n")
		for _, trace := range []string{"trace-7001-build", "trace-7002-build-attempt-2"} {
			bt := traceNamed(t, set, trace)
			if bt.Status != TraceBound || bt.Content == nil || bt.Content.Status != ContentProven || len(bt.Content.Files) != 3 {
				t.Fatalf("%s is %s (%s) with content %+v", trace, bt.Status, bt.Reason, bt.Content)
			}
		}
		sidecar, err := BuildRequestInput(modeCandidate, final, set, sha256Hex([]byte("reference")), nil, "")
		if err != nil {
			t.Fatal(err)
		}
		if sidecar.TracesWorkloadHead == nil || *sidecar.TracesWorkloadHead != final || sidecar.Templates.Traces[0].Content == nil ||
			sidecar.Templates.Traces[0].Content.Status != ContentProven {
			t.Fatalf("the candidate's request input names the head %v and the content %+v", sidecar.TracesWorkloadHead, sidecar.Templates.Traces[0].Content)
		}
	})

	t.Run("one required blob changed refuses that trace alone", func(t *testing.T) {
		set := bind(t, "#!/bin/bash\nmake some\n")
		refused := traceNamed(t, set, "trace-7002-build-attempt-2")
		if refused.Status != TraceRefused || !strings.Contains(refused.Reason, ".github/scripts/build.sh") {
			t.Fatalf("the merge group's trace is %s (%s)", refused.Status, refused.Reason)
		}
		if kept := traceNamed(t, set, "trace-7001-build"); kept.Status != TraceBound {
			t.Fatalf("the pull request's trace is %s (%s)", kept.Status, kept.Reason)
		}
		contributions, err := set.Place(modeCandidate, []TracedInstance{{Instance: "sim-1", Repository: widgetsRepo, RunID: 7002, RunAttempt: 2, JobID: 72002,
			Revision: final, Start: utc("2026-11-25T10:00:00Z")}})
		if err != nil {
			t.Fatal(err)
		}
		if c := contributions[0]; c.Status != ContributionIncomplete || len(c.Requests) != 0 {
			t.Fatalf("a refused trace contributes %+v", c)
		}
	})
}
