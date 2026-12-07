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
