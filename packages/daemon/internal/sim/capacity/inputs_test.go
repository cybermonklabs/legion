package capacity

//ci:reads packages/daemon/internal/sim/raw/testdata/captured/** capacityInputFixture and capturedCapacity read real Actions runs, jobs, actor log extracts and check-run annotations through raw's parsers

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/capacity/selection"
	"github.com/sjawhar/legion/daemon/internal/sim/raw"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

func capacityInputFixture(t *testing.T) Inputs {
	t.Helper()
	from := time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC)
	file, err := os.Open("../raw/testdata/captured/github/jobs-legion-47635913693.json")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	decoder := json.NewDecoder(file)
	var jobs []raw.Job
	for {
		var page json.RawMessage
		if err := decoder.Decode(&page); err == io.EOF {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		_, more, err := raw.ParseJobs(page)
		if err != nil {
			t.Fatal(err)
		}
		jobs = append(jobs, more...)
	}
	return Inputs{SchemaVersion: InputVersion, SourceDigest: strings.Repeat("a", 64), WindowDigest: strings.Repeat("b", 64),
		ProducerRevision: strings.Repeat("c", 40), From: from, End: from.Add(24 * time.Hour), Missing: []InputGap{},
		OccupancyRepositories: []raw.OccupancyRepository{},
		PullRequestDiscovery:  notCollectedDiscovery(),
		Repositories: map[string]*raw.CapacityRepository{"cybermonklabs/legion": {
			Coverage: &raw.CapacityCoverage{Repository: "cybermonklabs/legion", From: from, End: from.Add(24 * time.Hour), ReadAt: from.Add(48 * time.Hour)},
			Jobs:     map[int64][]raw.Job{47635913693: jobs},
		}},
	}
}

func TestTheCapacityInputRoundTrips(t *testing.T) {
	in := capacityInputFixture(t)
	one, two := filepath.Join(t.TempDir(), "one.json.gz"), filepath.Join(t.TempDir(), "two.json.gz")
	digest, size, err := WriteInputs(one, in)
	if err != nil {
		t.Fatal(err)
	}
	read, got, err := ReadInputs(one, digest)
	if err != nil {
		t.Fatal(err)
	}
	if got != digest || size <= 0 || !reflect.DeepEqual(in, read) {
		t.Fatalf("capacity facts changed: digest=%s size=%d equal=%t", got, size, reflect.DeepEqual(in, read))
	}
	second, _, err := WriteInputs(two, read)
	if err != nil {
		t.Fatal(err)
	}
	if second != digest {
		t.Fatalf("repeat digest = %s, want %s", second, digest)
	}
	a, err := os.ReadFile(one)
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(two)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(a, b) {
		t.Fatal("identical inputs did not round-trip byte for byte")
	}
	if _, _, err := ReadInputs(one, strings.Repeat("0", 64)); err == nil {
		t.Fatal("accepted a different input digest")
	}
	for name, discovery := range discoveryReadings() {
		t.Run(name, func(t *testing.T) {
			value := in
			value.PullRequestDiscovery = discovery
			if discovery != nil {
				// A discovery record is the census repository's, which the input names.
				value.CensusRepository = "cybermonklabs/legion"
			}
			file := filepath.Join(t.TempDir(), "discovery.json.gz")
			digest, _, err := WriteInputs(file, value)
			if err != nil {
				t.Fatal(err)
			}
			read, _, err := ReadInputs(file, digest)
			if err != nil {
				t.Fatal(err)
			}
			want := discovery
			if want == nil {
				want = notCollectedDiscovery()
			}
			if !reflect.DeepEqual(read.PullRequestDiscovery, want) || read.CensusRepository != value.CensusRepository {
				t.Fatalf("discovery handoff changed:\n got %q %+v\nwant %q %+v", read.CensusRepository, read.PullRequestDiscovery, value.CensusRepository, want)
			}
		})
	}
	checkDiscoveryDerivation(t)
	t.Run("workflow listings", func(t *testing.T) { checkWorkflowListings(t, in) })
	// A missing field is not a complete empty inventory.
	text, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(text, &fields); err != nil {
		t.Fatal(err)
	}
	delete(fields, "pull_request_discovery")
	text, err = json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	absent := filepath.Join(t.TempDir(), "absent.json.gz")
	writeCapacityText(t, absent, text)
	missing, _, err := ReadInputs(absent, "")
	if err != nil || missing.PullRequestDiscovery == nil || missing.PullRequestDiscovery.Status != DiscoveryNotCollected {
		t.Fatalf("missing discovery became a known empty population: %+v %v", missing.PullRequestDiscovery, err)
	}
}

func TestTheCapacityInputRefusesAnUnknownField(t *testing.T) {
	in := capacityInputFixture(t)
	data, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string][]byte{
		"top-level":        append([]byte(`{"unknown":true,`), data[1:]...),
		"nested-job":       bytes.Replace(data, []byte(`"name":"ci-ok"`), []byte(`"name":"ci-ok","unknown":true`), 1),
		"version":          bytes.Replace(data, []byte(`"schema_version":1`), []byte(`"schema_version":2`), 1),
		"trailing":         append(bytes.Clone(data), []byte(` {}`)...),
		"nested-discovery": bytes.Replace(data, []byte(`"status":"not_collected"`), []byte(`"status":"not_collected","unknown":true`), 1),
	}
	for name, text := range malformedDiscoveryReadings(t, in) {
		cases[name] = text
	}
	for name, data := range cases {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "bad.json.gz")
			writeCapacityText(t, path, data)
			if _, _, err := ReadInputs(path, ""); err == nil {
				t.Fatal("accepted an unknown field, version or trailing JSON")
			}
		})
	}
}

func writeCapacityText(t *testing.T, path string, data []byte) {
	t.Helper()
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(file)
	if _, err := gz.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
}

// capturedCapacity is a captured GitHub sample of raw's, which raw's testdata/captured/CAPTURED.md
// says how each was captured.
func capturedCapacity(t *testing.T, name string) []byte {
	t.Helper()
	body, err := os.ReadFile(filepath.Join("..", "raw", "testdata", "captured", "github", name))
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func TestTheCapacityInputCarriesTheCancellationEvidence(t *testing.T) {
	const repo = "cybermonklabs/legion"
	from := time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC)
	end := from.Add(48 * time.Hour)
	readAt := time.Date(2026, 12, 7, 2, 38, 55, 0, time.UTC)
	started, removal := raw.StartedAct, raw.RemovalAct
	r := &raw.CapacityRepository{
		Coverage: &raw.CapacityCoverage{Repository: repo, From: from, End: end, ReadAt: readAt, CandidateRevision: strings.Repeat("c", 40)},
		Jobs:     map[int64][]raw.Job{}, CancelLogs: map[int64]raw.CancelLog{}, CancelDiagnostics: map[int64]raw.CancelDiagnostics{},
	}
	// An actor run captured whole: the run and every page of its jobs.
	capturedRun := func(id string) {
		run, err := raw.ParseRun(capturedCapacity(t, "run-"+id+".json"))
		if err != nil {
			t.Fatal(err)
		}
		jobs := []raw.Job{}
		decoder := json.NewDecoder(bytes.NewReader(capturedCapacity(t, "jobs-actor-"+id+".json")))
		for decoder.More() {
			var page json.RawMessage
			if err := decoder.Decode(&page); err != nil {
				t.Fatal(err)
			}
			_, more, err := raw.ParseJobs(page)
			if err != nil {
				t.Fatal(err)
			}
			jobs = append(jobs, more...)
		}
		r.Runs, r.Jobs[run.ID] = append(r.Runs, run), jobs
	}
	// A pull request's run of ci.yaml with the jobs given.
	pullRun := func(id int64, conclusion string, jobs ...string) {
		run, err := raw.ParseRun(fmt.Appendf(nil, `{"id":%d,"name":"CI","event":"pull_request","path":".github/workflows/ci.yaml",`+
			`"head_branch":"legion/ACME-1","head_sha":%q,"status":"completed","conclusion":%q,"run_attempt":1,`+
			`"created_at":"2026-12-07T01:05:36Z","updated_at":"2026-12-07T01:15:00Z"}`, id, strings.Repeat("e", 40), conclusion))
		if err != nil {
			t.Fatal(err)
		}
		_, parsed, err := raw.ParseJobs(fmt.Appendf(nil, `{"total_count":%d,"jobs":[%s]}`, len(jobs), strings.Join(jobs, ",")))
		if err != nil {
			t.Fatal(err)
		}
		r.Runs, r.Jobs[run.ID] = append(r.Runs, run), parsed
	}
	// A cancelled run whose one job was cancelled while queued, so no check run of it is read.
	pullRun(9300, "cancelled", `{"id":9301,"name":"ci-ok","run_id":9300,"run_attempt":1,"status":"completed","conclusion":"cancelled",`+
		`"started_at":"2026-12-07T01:05:40Z","runner_id":0,"runner_name":"","steps":[]}`)
	capturedRun("45894967902") // the scored week's dequeued act, whose log was read
	capturedRun("47708986669") // a removal act whose log was not read
	capturedRun("47708988246") // the started act's run, cancelled in its turn, whose diagnostic was not read
	capturedRun("47710288684") // a removal act whose log GitHub answered 404 for
	// A run a newer run of its concurrency group cancelled, whose diagnostic was read.
	pullRun(47726702534, "cancelled", `{"id":146327568936,"name":"dispatch-ui / dispatch-ui-harness","run_id":47726702534,"run_attempt":1,`+
		`"status":"completed","conclusion":"cancelled","runner_id":1,"runner_name":"GitHub Actions 1002159911",`+
		`"check_run_url":"https://api.github.com/repos/cybermonklabs/legion/check-runs/146327568936",`+
		`"steps":[{"number":1,"name":"Set up job","status":"completed","conclusion":"success"}]}`)
	capturedRun("47726720661") // a removal act whose log was read
	// The text of each line of a captured extract, by its number in the whole log.
	extract := func(name string) map[int]string {
		var e struct {
			Lines []struct {
				Number int    `json:"line_number"`
				Text   string `json:"text"`
			} `json:"lines"`
		}
		if err := json.Unmarshal(capturedCapacity(t, name), &e); err != nil {
			t.Fatal(err)
		}
		lines := map[int]string{}
		for _, line := range e.Lines {
			lines[line.Number] = line.Text
		}
		return lines
	}
	// Each kept line hand-worked from its captured extract; each digest is the whole log's.
	startedLines, acceptedLines := extract("cancel-log-146269995458.json"), extract("cancel-log-146326592723.json")
	dequeuedLines := extract("cancel-log-140166518622.json")
	r.CancelLogs[140166518622] = raw.CancelLog{JobID: 140166518622, RunID: 45894967902, Attempt: 1, Act: raw.DequeuedAct, ReadAt: readAt,
		Digest: "d27d9ab405db6efa24400ee0c90b900955f6948347ac6c4745aa012a1b603016",
		Lines: []raw.CancelLine{
			{Number: 232, Kind: raw.CancelDecision, Run: 45891304040, Text: dequeuedLines[232]},
			{Number: 232, Kind: raw.CancelCall, Run: 45891304040, Text: dequeuedLines[232], Inferred: true},
		}}
	r.CancelLogs[146269995458] = raw.CancelLog{JobID: 146269995458, RunID: 47708988246, Attempt: 1, Act: started, ReadAt: readAt,
		Digest: "78cd7e899e1211f67189ca6d39c136823d7265ed8e24142426eefd4281f9beea",
		Lines: []raw.CancelLine{
			{Number: 280, Kind: raw.CancelDecision, Run: 47707008048, Text: startedLines[280]},
			{Number: 280, Kind: raw.CancelCall, Run: 47707008048, Text: startedLines[280], Inferred: true},
		}}
	r.CancelLogs[146326592723] = raw.CancelLog{JobID: 146326592723, RunID: 47726720661, Attempt: 1, Act: removal, ReadAt: readAt,
		Digest: "cdcebd6647b5b230365f14e69eb742f7df2b586acab6e054541e4d5badb602cc",
		Lines: []raw.CancelLine{
			{Number: 262, Kind: raw.CancelDecision, Run: 47725733999, Text: acceptedLines[262]},
			{Number: 263, Kind: raw.CancelCall, Run: 47725733999, Text: acceptedLines[263]},
			{Number: 264, Kind: raw.CancelAccepted, Run: 47725733999, Text: acceptedLines[264]},
		}}
	r.CancelLogs[146274141799] = raw.CancelLog{JobID: 146274141799, RunID: 47710288684, Attempt: 1, Act: removal, ReadAt: readAt,
		Lines: []raw.CancelLine{}, Unavailable: "http-404"}
	page := bytes.TrimSuffix(capturedCapacity(t, "annotations-146327568936.json"), []byte("\n"))
	diagnostic, err := raw.FilterCancelAnnotations(r.Jobs[47726702534][0], 146327568936, readAt, []json.RawMessage{page})
	if err != nil {
		t.Fatal(err)
	}
	r.CancelDiagnostics[47726702534] = diagnostic

	facts := raw.CapacityFacts{Manifest: raw.RawManifest{Project: "ACME", From: from, To: end, Collector: strings.Repeat("c", 40)},
		SourceDigest: strings.Repeat("a", 64), Repositories: map[string]*raw.CapacityRepository{repo: r}}
	in, err := BuildInputs(facts, window.Window{Format: window.Format, Project: "ACME", From: from, To: end}, strings.Repeat("b", 64))
	if err != nil {
		t.Fatal(err)
	}
	// A read missing or unavailable is a gap, never no cancellation: the removal act's log not
	// read, the log GitHub answered 404 for, and the annotations of the started act's run, which a
	// removal act cancelled while 21 of its jobs ran, not read. A run none of whose jobs ran and was
	// cancelled had nothing to read, and says so.
	want := []InputGap{
		{repo, "run 9300 cancellation diagnostics", "no job of its attempt ran and concluded cancelled, so no check run's annotations were read"},
		{repo, "job 146269988295 cancellation log", "not collected"},
		{repo, "run 47708988246 cancellation diagnostics", "not collected"},
		{repo, "job 146274141799 cancellation log", "http-404"},
	}
	if !reflect.DeepEqual(in.Missing, want) {
		t.Fatalf("the input names the gaps\n  %+v\nwant\n  %+v", in.Missing, want)
	}
	file := filepath.Join(t.TempDir(), "capacity.json.gz")
	digest, _, err := WriteInputs(file, in)
	if err != nil {
		t.Fatal(err)
	}
	read, _, err := ReadInputs(file, digest)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(read, in) {
		t.Fatal("the cancellation evidence changed entering the capacity input")
	}
	if kept := read.Repositories[repo].CancelDiagnostics[47726702534].Annotations; len(kept) != 1 || kept[0].Kind != raw.CancelConcurrency || kept[0].Group != "ci-5781" {
		t.Fatalf("the concurrency cancel's annotation reads back as %+v", kept)
	}
	// The started and dequeued acts' records name their act, and each call as inferred from its
	// decision; the removal act's call is its own line.
	logs := read.Repositories[repo].CancelLogs
	for job, act := range map[int64]string{140166518622: "dequeued_act", 146269995458: "started_act"} {
		if kept := logs[job]; kept.Act.Name != act || len(kept.Lines) != 2 || !kept.Lines[1].Inferred || kept.Lines[1].Kind != raw.CancelCall {
			t.Fatalf("job %d's record reads back as %+v, want the %s with an inferred call", job, kept, act)
		}
	}
	if kept := logs[146326592723]; kept.Act.Name != "removal_act" || kept.Lines[1].Kind != raw.CancelCall || kept.Lines[1].Inferred {
		t.Fatalf("the removal act's record reads back as %+v, want its observed call", kept)
	}
	data, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string][]byte{
		"a line kept as another kind":      bytes.Replace(data, []byte(`"kind":"decision"`), []byte(`"kind":"call"`), 1),
		"an unknown field of a log":        bytes.Replace(data, []byte(`"act":{`), []byte(`"unknown":true,"act":{`), 1),
		"an unknown field of a diagnostic": bytes.Replace(data, []byte(`"check_run_id":`), []byte(`"unknown":true,"check_run_id":`), 1),
		"a diagnostic with no digest":      bytes.Replace(data, []byte(`"digest":"69b0ec18`), []byte(`"digest":"`), 1),
		"an inferred call as observed":     bytes.Replace(data, []byte(`,"inferred":true`), nil, 1),
		"an act under another name":        bytes.Replace(data, []byte(`"name":"dequeued_act"`), []byte(`"name":"removal_act"`), 1),
	} {
		t.Run(name, func(t *testing.T) {
			if bytes.Equal(text, data) {
				t.Fatal("the case changed nothing")
			}
			path := filepath.Join(t.TempDir(), "bad.json.gz")
			writeCapacityText(t, path, text)
			if _, _, err := ReadInputs(path, ""); err == nil {
				t.Fatal("accepted it")
			}
		})
	}
}

// checkWorkflowListings holds the selection facts' workflow listings to a strict round trip: facts
// with none write no member for them and read back as they were, as an input written before the
// listings were read does; the two captured listings (testdata/policies) read back as written; and a
// listing out of its shape, with the facts' digest made over it, is refused.
func checkWorkflowListings(t *testing.T, in Inputs) {
	roundTrip := func(t *testing.T, facts *selection.Facts) {
		t.Helper()
		value := in
		value.Selection = map[string]*selection.Facts{"cybermonklabs/legion": facts}
		path := filepath.Join(t.TempDir(), "listed.json.gz")
		digest, _, err := WriteInputs(path, value)
		if err != nil {
			t.Fatal(err)
		}
		read, _, err := ReadInputs(path, digest)
		if err != nil || !reflect.DeepEqual(read, value) {
			t.Fatalf("the selection facts changed in the capacity input: %v", err)
		}
	}
	digested := func(f selection.Facts) *selection.Facts {
		f.WorkflowInputDigest, _ = f.Digest()
		return &f
	}
	none := digested(selection.Facts{Provenance: []selection.Provenance{}, Paths: []selection.RunPaths{}, SimulatedWorkloads: map[string]selection.Workload{}})
	roundTrip(t, none)
	if data, err := json.Marshal(none); err != nil || bytes.Contains(data, []byte("workflow_listings")) {
		t.Fatalf("facts with no listing write a member for them: %s", data)
	}
	listed := *none
	listed.WorkflowListings = capturedListings(t)
	roundTrip(t, digested(listed))
	for name, change := range map[string]func([]selection.WorkflowListing){
		"a file outside the directory": func(l []selection.WorkflowListing) { l[0].Files[0].Path = "README.md" },
		"revisions out of order":       func(l []selection.WorkflowListing) { l[0], l[1] = l[1], l[0] },
		"an unread listing with files": func(l []selection.WorkflowListing) { l[0].Unavailable = "the clone holds no " + l[0].Revision },
		"a file listed twice":          func(l []selection.WorkflowListing) { l[0].Files[1] = l[0].Files[0] },
	} {
		t.Run(name, func(t *testing.T) {
			bad := listed
			bad.WorkflowListings = capturedListings(t)
			change(bad.WorkflowListings)
			value := in
			value.Selection = map[string]*selection.Facts{"cybermonklabs/legion": digested(bad)}
			text, err := json.Marshal(value)
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(t.TempDir(), "bad.json.gz")
			writeCapacityText(t, path, text)
			if _, _, err := ReadInputs(path, ""); err == nil {
				t.Fatal("accepted it")
			}
		})
	}
}

// TestTheReplayInputsDecodeStrictly holds the decoders of API-contract v18's replay inputs (the
// trace manifest, the background manifest in its confirmed layout and the limit manifest) to the
// fixtures of testdata/requests and to one changed member each.
func TestTheReplayInputsDecodeStrictly(t *testing.T) {
	t.Parallel()
	refused := func(t *testing.T, read func(path string) error, data []byte) {
		t.Helper()
		err := read(writeRequestFile(t, "input.json", data))
		if err == nil {
			t.Fatal("accepted it")
		}
		t.Logf("refused: %v", err)
	}

	t.Run("trace manifest", func(t *testing.T) {
		data := requestFixture(t, "traces.json")
		read := func(path string) error { _, _, err := ReadTraceManifest(path); return err }
		m, _, err := ReadTraceManifest(filepath.Join(requestFixtures, "traces.json"))
		if err != nil {
			t.Fatal(err)
		}
		// A missing selection_rule decodes as unbounded; each null stays unknown, never 0 or false.
		if rule, why := m.Jobs[2].Rule(); rule != SelectionUnbounded || !strings.Contains(why, "no selection_rule") {
			t.Fatalf("a missing selection_rule reads as %s (%s)", rule, why)
		}
		unknown, graphql := m.Jobs[0].Requests[1], m.Jobs[0].Requests[2]
		if unknown.ChargedUnits != nil || unknown.ContentCreation != nil || unknown.ResponseOffsetNS != nil || unknown.RateResource != nil || m.Jobs[1].JobDurationNS != nil {
			t.Fatalf("a null member was read as a value: %+v", unknown)
		}
		if graphql.GraphQLCost != nil || graphql.ChargeUpperBound == nil || *graphql.ChargeUpperBound != 5 || *m.Jobs[0].Requests[0].OffsetNS != 1000000123 {
			t.Fatalf("the bounded GraphQL query reads as %+v", graphql)
		}
		request := func(doc map[string]any) map[string]any { return member(doc, "jobs", 0, "requests", 0) }
		for _, row := range []struct {
			name   string
			change func(doc map[string]any)
		}{
			{"an unknown member", func(doc map[string]any) { doc["unknown"] = true }},
			{"an unknown member of a request", func(doc map[string]any) { request(doc)["step_key"] = "build" }},
			{"a missing required member", func(doc map[string]any) { delete(request(doc), "route") }},
			{"a missing trace_id", func(doc map[string]any) { delete(member(doc, "jobs", 0), "trace_id") }},
			{"a null where a value is due", func(doc map[string]any) { request(doc)["method"] = nil }},
			{"a schema_version other than 1", func(doc map[string]any) { doc["schema_version"] = json.Number("2") }},
			{"a request_count of 2", func(doc map[string]any) { request(doc)["request_count"] = json.Number("2") }},
			{"a charged GraphQL query with no cost and no upper bound", func(doc map[string]any) {
				member(doc, "jobs", 0, "requests", 2)["charge_upper_bound"] = nil
			}},
			{"a charged GraphQL query with no cost and no basis", func(doc map[string]any) {
				member(doc, "jobs", 0, "requests", 2)["charge_basis"] = nil
			}},
			{"an offset that is no integer", func(doc map[string]any) { request(doc)["offset_ns"] = json.Number("1.5") }},
			{"a source_job_instance_id that is no UUID", func(doc map[string]any) { member(doc, "jobs", 0)["source_job_instance_id"] = "71001" }},
		} {
			t.Run("refused: "+row.name, func(t *testing.T) { refused(t, read, mutated(t, data, row.change)) })
		}
		for _, row := range []struct {
			name, rule string
			value      any
		}{{"a null selection_rule", "no selection_rule", nil}, {"an unsupported selection_rule", "no rule this build supports", "cheapest"}} {
			t.Run("unbounded: "+row.name, func(t *testing.T) {
				m, _, err := ReadTraceManifest(writeRequestFile(t, "traces.json", mutated(t, data, func(doc map[string]any) {
					member(doc, "jobs", 0)["selection_rule"] = row.value
				})))
				if err != nil {
					t.Fatal(err)
				}
				if rule, why := m.Jobs[0].Rule(); rule != SelectionUnbounded || !strings.Contains(why, row.rule) {
					t.Fatalf("it reads as %s (%s)", rule, why)
				}
			})
		}
	})

	t.Run("background manifest", func(t *testing.T) {
		data := requestFixture(t, "background.json")
		read := func(path string) error { _, _, err := ReadBackgroundManifest(path); return err }
		m, _, err := ReadBackgroundManifest(filepath.Join(requestFixtures, "background.json"))
		if err != nil {
			t.Fatal(err)
		}
		content := map[string]string{}
		for _, c := range m.Callers {
			n, known := c.ContentUnits()
			content[c.CallerID] = map[bool]string{true: strconv.FormatInt(n, 10), false: "unknown"}[known]
		}
		if want := map[string]string{"dispatch-webhook-canceller": "unknown", "bounded-zero": "0", "bounded-three": "3", "bounded-unknown": "unknown",
			"arrival-copies": "unknown", "fixed-poller": "unknown"}; !reflect.DeepEqual(content, want) {
			t.Fatalf("content_creating_units read as %v, want %v", content, want)
		}
		zero, _ := m.Caller("bounded-zero")
		if zero.Bound == nil || zero.Bound.Value != 6 || !zero.Bound.Interval.Start.Equal(utc("2026-11-23T08:00:00Z")) || zero.ObservationCoverage != nil {
			t.Fatalf("the bounded caller reads as %+v", zero)
		}
		budget := BudgetKey{OwnerKind: "app_installation", OwnerID: "177587268", Resource: "core"}
		if got := m.ContentIncomplete(); !reflect.DeepEqual(got, map[BudgetKey][]string{budget: {"bounded-unknown"}}) {
			t.Fatalf("the budgets whose content comparison is incomplete are %v, want %s for bounded-unknown", got, budget)
		}
		caller := func(doc map[string]any, i int) map[string]any { return member(doc, "callers", i) }
		bound := func(doc map[string]any) map[string]any { return member(doc, "callers", 1, "bound") }
		firstFile := func(doc map[string]any) map[string]any { return member(doc, "callers", 0, "evidence_ref", "files", 0) }
		mapping := func(doc map[string]any, i int) map[string]any { return member(doc, "callers", i, "arrival_mapping") }

		t.Run("a valid open_copy_per_hour mapping and a valid cancellation_policy mapping decode", func(t *testing.T) {
			copies, policy := m.Callers[4].ArrivalMapping, m.Callers[0].ArrivalMapping
			if copies == nil || copies.Problem != "" || copies.Unit != UnitOpenCopyPerHour || copies.WindowSeconds != 600 || copies.PerUnit != 2_000_000 ||
				copies.ContentCreatingPerUnit == nil || *copies.ContentCreatingPerUnit != 0 || copies.ObservedUnits != 3600 || copies.ObservedResourceUnits != 2 {
				t.Fatalf("the open_copy_per_hour mapping reads as %+v", copies)
			}
			if policy == nil || policy.Problem != "" || policy.Unit != UnitCancellationPolicy || policy.ContentCreatingPerUnit != nil {
				t.Fatalf("the cancellation_policy mapping reads as %+v", policy)
			}
			if slices.ContainsFunc(m.Callers[1:4], func(c BackgroundCaller) bool { return c.ArrivalMapping != nil }) || m.Callers[5].ArrivalMapping != nil {
				t.Fatal("a caller that is not arrival_driven reads with a mapping")
			}
		})
		// Each malformed or missing mapping of an arrival_driven caller decodes, and at target load
		// makes its budget incomplete, naming the caller and the fault.
		for _, row := range []struct {
			name, caller, says string
			change             func(doc map[string]any)
		}{
			{"an arrival_driven caller with no arrival_mapping", "arrival-copies", "no arrival_mapping", func(doc map[string]any) { delete(caller(doc, 4), "arrival_mapping") }},
			{"a per_unit of 1.5", "arrival-copies", "per_unit", func(doc map[string]any) { mapping(doc, 4)["per_unit"] = "1.5" }},
			{"a window_seconds of 0", "arrival-copies", "window_seconds", func(doc map[string]any) { mapping(doc, 4)["window_seconds"] = json.Number("0") }},
			{"a content_creating_per_unit above per_unit", "arrival-copies", "content_creating_per_unit", func(doc map[string]any) {
				mapping(doc, 4)["content_creating_per_unit"] = "2.000001"
			}},
			{"a non-null per_unit under cancellation_policy", "dispatch-webhook-canceller", "per_unit", func(doc map[string]any) { mapping(doc, 0)["per_unit"] = "1.000000" }},
		} {
			t.Run("decodes, and its budget's target-load verdict is incomplete: "+row.name, func(t *testing.T) {
				m, _, err := ReadBackgroundManifest(writeRequestFile(t, "background.json", mutated(t, data, row.change)))
				if err != nil {
					t.Fatal(err)
				}
				in := targetLoad()
				in.Background, in.ReaderInstallation, in.Population = m, readerCore.OwnerID, Population{Multiplicity: 1}
				in.Background.Callers = append(slices.Clone(m.Callers), readerWindows()...)
				in.Limits = limits(limitOf(budget, 12500, new(int64(80)), new(int64(500))))
				b := budgetIn(t, accounted(t, in), budget)
				if b.Verdict != VerdictIncomplete || !slices.ContainsFunc(b.MissingContributions, func(c MissingContribution) bool {
					return c.Source == "background caller "+row.caller && strings.Contains(c.Reason, row.says)
				}) {
					t.Fatalf("the budget is %s, missing %+v; want incomplete naming %s and its %s", b.Verdict, b.MissingContributions, row.caller, row.says)
				}
			})
		}

		t.Run("an absent content_creating_units on a bounded caller is unknown, no refusal", func(t *testing.T) {
			m, _, err := ReadBackgroundManifest(writeRequestFile(t, "background.json", mutated(t, data, func(doc map[string]any) {
				delete(caller(doc, 2), "content_creating_units")
			})))
			if err != nil {
				t.Fatal(err)
			}
			if _, known := m.Callers[2].ContentUnits(); known || len(m.ContentIncomplete()[budget]) != 2 {
				t.Fatalf("an absent count reads as known, or leaves %v", m.ContentIncomplete())
			}
		})
		t.Run("a complete coverage interval with no evidence_ref decodes, and its coverage is unknown", func(t *testing.T) {
			m, _, err := ReadBackgroundManifest(writeRequestFile(t, "background.json", mutated(t, data, func(doc map[string]any) {
				member(doc, "callers", 0, "observation_coverage", 0)["evidence_ref"] = nil
			})))
			if err != nil {
				t.Fatal(err)
			}
			spans := m.Callers[0].CoverageOver(m.SourceDigest, utc("2026-11-23T00:00:00Z"), utc("2026-11-30T00:00:00Z"))
			if len(spans) != 1 || spans[0].Status != CoverageStatusUnknown {
				t.Fatalf("its coverage reads as %+v", spans)
			}
		})
		for _, row := range []struct {
			name   string
			change func(doc map[string]any)
		}{
			{"content_creating_units nested inside bound", func(doc map[string]any) { bound(doc)["content_creating_units"] = json.Number("0") }},
			{"a bounded caller with no bound key", func(doc map[string]any) { delete(caller(doc, 1), "bound") }},
			{"a bounded caller whose bound is null", func(doc map[string]any) { caller(doc, 1)["bound"] = nil }},
			{"a bound.value of -1", func(doc map[string]any) { bound(doc)["value"] = json.Number("-1") }},
			{"a bound.value of 1.5", func(doc map[string]any) { bound(doc)["value"] = json.Number("1.5") }},
			{"a bound.interval whose end is before its start", func(doc map[string]any) { member(bound(doc), "interval")["end"] = "2026-11-23T07:00:00Z" }},
			{"a bound on a fixed caller", func(doc map[string]any) { caller(doc, 5)["bound"] = caller(doc, 1)["bound"] }},
			{"a non-null content_creating_units on a fixed caller", func(doc map[string]any) { caller(doc, 5)["content_creating_units"] = json.Number("0") }},
			{"a content_creating_units of -1", func(doc map[string]any) { caller(doc, 2)["content_creating_units"] = json.Number("-1") }},
			{"a content_creating_units of 1.5", func(doc map[string]any) { caller(doc, 2)["content_creating_units"] = json.Number("1.5") }},
			{"a content_creating_units of bound.value + 1", func(doc map[string]any) { caller(doc, 2)["content_creating_units"] = json.Number("7") }},
			{"an evidence_ref file with no version key", func(doc map[string]any) { delete(firstFile(doc), "version") }},
			{"an evidence_ref file whose version is null", func(doc map[string]any) { firstFile(doc)["version"] = nil }},
			{"an evidence_ref digest that is not its files' own", func(doc map[string]any) {
				member(doc, "callers", 0, "evidence_ref")["digest"] = "sha256:" + strings.Repeat("0", 64)
			}},
			{"an unknown member", func(doc map[string]any) { caller(doc, 4)["arrival_mappings"] = []any{} }},
			{"a non-null arrival_mapping on a fixed caller", func(doc map[string]any) { caller(doc, 5)["arrival_mapping"] = caller(doc, 4)["arrival_mapping"] }},
			{"an unknown member of an arrival_mapping", func(doc map[string]any) { mapping(doc, 4)["scale"] = json.Number("1") }},
			{"a fixed caller with no arrival_mapping key", func(doc map[string]any) { delete(caller(doc, 5), "arrival_mapping") }},
			{"a schema_version other than 1", func(doc map[string]any) { doc["schema_version"] = json.Number("2") }},
			{"an unknown load_relation", func(doc map[string]any) { caller(doc, 4)["load_relation"] = "scaled" }},
		} {
			t.Run("refused: "+row.name, func(t *testing.T) { refused(t, read, mutated(t, data, row.change)) })
		}
	})

	t.Run("limit manifest", func(t *testing.T) {
		data := requestFixture(t, "limits.json")
		read := func(path string) error { _, _, err := ReadLimitManifest(path); return err }
		m, _, err := ReadLimitManifest(filepath.Join(requestFixtures, "limits.json"))
		if err != nil {
			t.Fatal(err)
		}
		if unknown := m.Budgets[1]; unknown.PrimaryHourlyLimit != nil || unknown.ContentMinuteLimit != nil || unknown.ContentHourLimit != nil {
			t.Fatalf("an unknown limit reads as a value: %+v", unknown)
		}
		if known := m.Budgets[0]; *known.PrimaryHourlyLimit != 12500 || len(known.ResetObservations) != 1 || known.ResetObservations[0].Limit != 12500 {
			t.Fatalf("the installation's limits read as %+v", known)
		}
		for _, row := range []struct {
			name   string
			change func(doc map[string]any)
		}{
			{"an unknown member", func(doc map[string]any) { member(doc, "budgets", 0)["limit"] = json.Number("1") }},
			{"a schema_version other than 1", func(doc map[string]any) { doc["schema_version"] = json.Number("2") }},
			{"a budget listed twice", func(doc map[string]any) { doc["budgets"] = append(doc["budgets"].([]any), doc["budgets"].([]any)[0]) }},
			{"a limit below zero", func(doc map[string]any) { member(doc, "budgets", 0)["content_minute_limit"] = json.Number("-1") }},
			{"a missing member", func(doc map[string]any) { delete(member(doc, "budgets", 1), "primary_hourly_limit") }},
		} {
			t.Run("refused: "+row.name, func(t *testing.T) { refused(t, read, mutated(t, data, row.change)) })
		}
	})
}
