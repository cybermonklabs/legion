package main

//ci:reads packages/daemon/internal/sim/raw/testdata/captured/github/ruleset.json the writer's stream tests compute the fixture required-check course digest from the captured ruleset response

import (
	"bufio"
	"bytes"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/sim"
	"github.com/sjawhar/legion/daemon/internal/sim/capacity"
	"github.com/sjawhar/legion/daemon/internal/sim/capacity/events"
	"github.com/sjawhar/legion/daemon/internal/sim/capacity/selection"
	"github.com/sjawhar/legion/daemon/internal/sim/raw"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

const (
	streamTestRepo        = "cybermonklabs/legion"
	streamTestCommit      = "4803fa099a4d9cf439f8814daa4d8f76bdf4ff65"
	streamTestManifestRef = "dispatch://ACME-1/artifact/capacity-arrival-manifest-json@v1"
	streamTestContractRef = "dispatch://ACME-1/artifact/event-contract-md@v19"
	capturedRulesetPath   = "../../internal/sim/raw/testdata/captured/github/ruleset.json"
)

// fixtureRequiredCheckCourse builds the hand-written RequiredCheckCourse for cybermonklabs/legion
// main matching the captured ruleset 12331919 response, with Digest computed from the file.
func fixtureRequiredCheckCourse(t *testing.T) *capacity.RequiredCheckCourse {
	t.Helper()
	data, err := os.ReadFile(capturedRulesetPath)
	if err != nil {
		t.Fatalf("read captured ruleset: %v", err)
	}
	sum := sha256.Sum256(data)
	return &capacity.RequiredCheckCourse{
		Repository: streamTestRepo,
		Branch:     "main",
		Source:     "github:ruleset/12331919",
		Digest:     hex.EncodeToString(sum[:]),
		Versions: []capacity.RequiredCheckVersion{
			{
				Version:       "ruleset:12331919@window_assumed",
				From:          time.Date(2026, 12, 6, 9, 0, 0, 0, time.UTC),
				TimingQuality: sim.TimingWindowAssumed,
				Checks: []capacity.RequiredContext{
					{Context: "ci-ok", AppID: 15368},
					{Context: "pr-title", AppID: 15368},
				},
			},
		},
	}
}

type streamFixturePaths struct {
	dir           string
	window        string
	capacityInput string
	manifest      string
	sources       string
	selectionIn   string
	runnerPolicy  string
	cancelPolicy  string
	traces        string
	traceBindings string
	traceRef      string
	background    string
	limits        string
	workflowDig   string
}

func gitBlobSHA(content string) string {
	b := []byte(content)
	h := sha1.New()
	fmt.Fprintf(h, "blob %d\x00", len(b))
	h.Write(b)
	return hex.EncodeToString(h.Sum(nil))
}

// buildStreamFixture writes a small, complete set of capacity-run inputs in t.TempDir() so in-process
// writer tests exercise the real simulator, queue, job model, in-run request/background placement
// and events.Writer end-to-end with every v19 field populated.
func buildStreamFixture(t *testing.T, edits ...func(*capacity.Inputs)) streamFixturePaths {
	t.Helper()
	dir := t.TempDir()
	at := func(clock string) time.Time {
		v, err := time.Parse(time.RFC3339, "2026-12-06T"+clock+"Z")
		if err != nil {
			t.Fatal(err)
		}
		return v
	}

	const (
		head101 = "1010101010101010101010101010101010101010"
		head102 = "2020202020202020202020202020202020202020"
		run101  = int64(81001)
		run102  = int64(81002)
		job101A = int64(81101)
		job101B = int64(81102)
		job102A = int64(81201)
		job102B = int64(81202)
	)

	w := window.Window{
		Format:       window.Format,
		Project:      "ACME",
		From:         at("10:00:00"),
		To:           at("11:00:00"),
		TickInterval: window.Duration(time.Minute),
		Parts: []window.Part{{
			From: at("09:55:00"), To: at("11:05:00"), Release: "legion-v20.42.5", Commit: streamTestCommit, Rule: "legion-v20.42.5",
		}},
		Caps: []window.CapAt{{At: at("09:55:00"), Cap: 2}},
		Issues: map[string]*window.Issue{
			"ACME-1": {
				Key: "ACME-1", Project: "ACME", Repo: streamTestRepo,
				Priority: []window.PriorityAt{{At: at("09:55:00"), Priority: "P1"}},
				Rank:     []window.RankAt{{At: at("09:55:00"), Rank: "a"}},
				Status:   []window.StatusAt{{At: at("09:55:00"), Status: "in_progress"}},
				Labels:   []window.LabelsAt{{At: at("09:55:00"), Labels: []string{"legion"}}},
				Timeline: window.IssueTimeline{
					Segments: []window.WorkSegment{{Phase: string(phase.Testing), Start: at("10:00:00"), End: at("10:15:00"), EndedBy: "move"}},
					Moves:    []window.PhaseMove{{At: at("10:15:00"), From: string(phase.Testing), To: "done", Trigger: "merged"}},
				},
			},
		},
		Repositories: map[string]*window.Repository{
			streamTestRepo: {
				BaseBranch: "main",
				BaseCommits: []window.BaseCommit{
					{SHA: streamTestCommit, At: at("09:50:00"), Branch: "main"},
				},
				QueueSettings: []window.QueueSettings{{
					Branch: "main",
					Params: &window.QueueParams{
						MergeMethod: "SQUASH", MaxEntriesToBuild: 5, MinEntriesToMerge: 1, MaxEntriesToMerge: 5,
						MinEntriesToMergeWaitMinutes: 5, GroupingStrategy: "ALLGREEN", CheckResponseTimeoutMinutes: 30,
					},
					Source: "taken",
					ReadAt: at("11:05:00"),
				}},
				PullRequests: []window.PullRequest{
					{
						Number: 101, Base: "main", State: "closed", Merged: at("10:06:00"),
						Heads:      []window.PRHead{{SHA: head101, At: at("09:55:00"), PathSet: -1}},
						QueueStays: []window.QueueStay{{Entered: at("10:02:00"), Exited: at("10:06:00"), Merged: true, ExitCause: "merged"}},
					},
					{
						Number: 102, Base: "main", State: "closed", Merged: at("10:10:00"),
						Heads:      []window.PRHead{{SHA: head102, At: at("09:56:00"), PathSet: -1}},
						QueueStays: []window.QueueStay{{Entered: at("10:05:00"), Exited: at("10:10:00"), Merged: true, ExitCause: "merged"}},
					},
				},
			},
		},
	}
	wPath := filepath.Join(dir, "window.json")
	wDigest, _, err := window.Write(wPath, w)
	if err != nil {
		t.Fatal(err)
	}

	ciYAML := `name: CI
on:
  merge_group:
jobs:
  ci-ok:
    runs-on: ubuntu-24.04
    steps:
      - name: Verdict
        run: echo ok
  pr-title:
    runs-on: ubuntu-24.04
    steps:
      - name: Check title
        run: echo title
`
	ciBlob := gitBlobSHA(ciYAML)
	mkJob := func(id, runID int64, name string, start, end time.Time, runner string) raw.Job {
		conc := "success"
		rID := id
		s1, e1 := start.Add(5*time.Second), end.Add(-5*time.Second)
		return raw.Job{
			ID: id, Name: name, RunID: runID, Attempt: 1,
			Created: &start, Started: &start, Completed: &end,
			Status: "completed", Conclusion: &conc, RunnerID: &rID, RunnerName: &runner,
			Labels: []string{"ubuntu-24.04"},
			Steps:  []raw.Step{{Number: 1, Name: "Run " + name, Status: "completed", Conclusion: &conc, Started: &s1, Completed: &e1}},
		}
	}
	facts := &selection.Facts{
		Provenance: []selection.Provenance{
			{
				Repository: streamTestRepo, Run: run101, Attempt: 1, Event: "merge_group", Workflow: ".github/workflows/ci.yaml",
				Status: selection.Exact, WorkflowRevision: &selection.Revision{Commit: streamTestCommit, Source: selection.SourceSimulated},
			},
			{
				Repository: streamTestRepo, Run: run102, Attempt: 1, Event: "merge_group", Workflow: ".github/workflows/ci.yaml",
				Status: selection.Exact, WorkflowRevision: &selection.Revision{Commit: streamTestCommit, Source: selection.SourceSimulated},
			},
		},
		Paths: []selection.RunPaths{
			{Repository: streamTestRepo, Run: run101, Paths: []string{"README.md"}, Read: true},
			{Repository: streamTestRepo, Run: run102, Paths: []string{"README.md"}, Read: true},
		},
		SimulatedWorkloads: map[string]selection.Workload{},
		WorkflowListings: []selection.WorkflowListing{{
			Revision: streamTestCommit,
			Files:    []selection.TreeFile{{Blob: ciBlob, Path: ".github/workflows/ci.yaml"}},
		}},
	}

	in := capacity.Inputs{
		SchemaVersion:    capacity.InputVersion,
		SourceDigest:     strings.Repeat("a", 64),
		WindowDigest:     wDigest,
		ProducerRevision: "fixture",
		From:             at("10:00:00"),
		End:              at("11:00:00"),
		CensusRepository: streamTestRepo,
		PullRequestDiscovery: &capacity.PullRequestDiscovery{
			Status:       capacity.DiscoveryComplete,
			Repositories: []string{streamTestRepo},
			Pages: []capacity.DiscoveryPage{{
				Repository: streamTestRepo, Query: "/repos/" + streamTestRepo + "/pulls?state=all&sort=created&direction=asc&per_page=100",
				Page: 1, RawPath: "pulls-1.json", SHA256: strings.Repeat("1", 64),
			}},
			Candidates: []capacity.DiscoveryCandidate{
				{Repository: streamTestRepo, Number: 101},
				{Repository: streamTestRepo, Number: 102},
			},
			Reasons: []capacity.DiscoveryReason{},
		},
		OccupancyRepositories: []raw.OccupancyRepository{{
			Repository: "cybermonklabs/oh-my-pi", From: at("10:00:00"), End: at("11:00:00"),
		}},
		Missing:   []capacity.InputGap{},
		Selection: map[string]*selection.Facts{streamTestRepo: facts},
		Repositories: map[string]*raw.CapacityRepository{
			streamTestRepo: {
				Coverage:      &raw.CapacityCoverage{Repository: streamTestRepo, From: at("10:00:00"), End: at("11:00:00"), ReadAt: at("11:05:00")},
				DefaultBranch: "main",
				Runs: []raw.Run{
					{
						ID: run101, Name: "CI", Event: "merge_group", Path: ".github/workflows/ci.yaml",
						HeadBranch: "gh-readonly-queue/main/pr-101-" + streamTestCommit, HeadSHA: streamTestCommit,
						Status: "completed", Conclusion: "success", Attempt: 1,
						Created: at("10:02:10"), Started: at("10:02:10"), Updated: at("10:04:00"),
						Group: &raw.QueueGroup{Base: "main", PullRequest: 101, BaseSHA: streamTestCommit},
					},
					{
						ID: run102, Name: "CI", Event: "merge_group", Path: ".github/workflows/ci.yaml",
						HeadBranch: "gh-readonly-queue/main/pr-102-" + streamTestCommit, HeadSHA: streamTestCommit,
						Status: "completed", Conclusion: "success", Attempt: 1,
						Created: at("10:05:10"), Started: at("10:05:10"), Updated: at("10:07:00"),
						Group: &raw.QueueGroup{Base: "main", PullRequest: 102, BaseSHA: streamTestCommit},
					},
				},
				Jobs: map[int64][]raw.Job{
					run101: {
						mkJob(job101A, run101, "ci-ok", at("10:02:15"), at("10:03:15"), "GitHub Actions 1"),
						mkJob(job101B, run101, "pr-title", at("10:02:15"), at("10:02:45"), "GitHub Actions 2"),
					},
					run102: {
						mkJob(job102A, run102, "ci-ok", at("10:05:15"), at("10:06:15"), "GitHub Actions 3"),
						mkJob(job102B, run102, "pr-title", at("10:05:15"), at("10:05:45"), "GitHub Actions 4"),
					},
				},
				Sources: []raw.SourceFile{{
					Repository: streamTestRepo, Revision: streamTestCommit, Path: ".github/workflows/ci.yaml",
					BlobSHA: ciBlob, Content: new(ciYAML), Source: "fixture", ReadAt: at("11:05:00"),
				}},
			},
			"cybermonklabs/oh-my-pi": {
				Coverage:      &raw.CapacityCoverage{Repository: "cybermonklabs/oh-my-pi", From: at("10:00:00"), End: at("11:00:00"), ReadAt: at("11:05:00"), OccupancyOnly: true},
				DefaultBranch: "main",
				Runs: []raw.Run{{
					ID: 91001, Name: "CI", Event: "push", Path: ".github/workflows/ci.yaml", HeadBranch: "main", HeadSHA: streamTestCommit,
					Status: "completed", Conclusion: "success", Attempt: 1, Created: at("10:03:00"), Started: at("10:03:00"), Updated: at("10:04:00"),
				}},
				Jobs: map[int64][]raw.Job{
					91001: {mkJob(91101, 91001, "test", at("10:03:00"), at("10:04:00"), "GitHub Actions 9")},
				},
			},
		},
	}
	in.Selection["cybermonklabs/oh-my-pi"] = &selection.Facts{Provenance: []selection.Provenance{{
		Repository: "cybermonklabs/oh-my-pi", Run: 91001, Attempt: 1, Event: "push", Workflow: ".github/workflows/ci.yaml",
		Status: selection.Exact, WorkflowRevision: &selection.Revision{Commit: streamTestCommit, Source: selection.SourceHeadSHA},
	}}}
	for _, edit := range edits {
		edit(&in)
	}
	for _, prepared := range in.Selection {
		digest, err := prepared.Digest()
		if err != nil {
			t.Fatal(err)
		}
		prepared.WorkflowInputDigest = digest
	}
	wfDigest := facts.WorkflowInputDigest
	inPath := filepath.Join(dir, "capacity-input.json.gz")
	inDigest, _, err := capacity.WriteInputs(inPath, in)
	if err != nil {
		t.Fatal(err)
	}

	courseDigest := strings.Repeat("d", 64)
	courseSource := "window"
	census := capacity.Census{
		SchemaVersion:       capacity.CensusVersion,
		WindowDigest:        wDigest,
		CapacityInputDigest: inDigest,
		CensusRepository:    streamTestRepo,
		CohortFrom:          at("10:00:00"),
		CohortEnd:           at("11:00:00"),
		DiscoveryStatus:     capacity.DiscoveryComplete,
		DiscoveryReasons:    []capacity.DiscoveryReason{},
		RequiredCheckCourse: capacity.CensusCourse{Status: "collected", Source: &courseSource, Digest: &courseDigest},
		ProducerRevision:    "fixture",
		Rows: []capacity.CensusRow{
			{
				Repository: streamTestRepo, Number: 101, Status: capacity.CensusReady,
				Head: new(head101), BaseAtReadiness: new("main"), ReadyAt: new(at("10:02:00")),
				Evidence: capacity.GateEvidence{Approvals: []capacity.Approval{}, CodeOwners: []capacity.CodeOwner{}, QueueEntries: []capacity.QueueEntry{}, RequiredChecks: []capacity.CheckEvidence{}},
			},
			{
				Repository: streamTestRepo, Number: 102, Status: capacity.CensusReady,
				Head: new(head102), BaseAtReadiness: new("main"), ReadyAt: new(at("10:05:00")),
				Evidence: capacity.GateEvidence{Approvals: []capacity.Approval{}, CodeOwners: []capacity.CodeOwner{}, QueueEntries: []capacity.QueueEntry{}, RequiredChecks: []capacity.CheckEvidence{}},
			},
		},
	}
	censusPath := filepath.Join(dir, "census.json")
	censusDigest, _, err := capacity.WriteCensus(censusPath, census)
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := capacity.BuildManifest(census, censusDigest, 7, 9440, "fixture")
	if err != nil {
		t.Fatal(err)
	}
	manifestPath := filepath.Join(dir, "manifest.json")
	manifestDigest, _, err := capacity.WriteManifest(manifestPath, manifest)
	if err != nil {
		t.Fatal(err)
	}

	evSources, err := capacity.BuildEventSources(w, wDigest, in, inDigest, manifest, manifestDigest, "fixture")
	if err != nil {
		t.Fatal(err)
	}
	sourcesPath := filepath.Join(dir, "event-sources.json")
	if _, _, err := capacity.WriteEventSources(sourcesPath, evSources); err != nil {
		t.Fatal(err)
	}

	emptyFilters := filepath.Join(dir, "empty-filters")
	if err := os.MkdirAll(emptyFilters, 0o755); err != nil {
		t.Fatal(err)
	}
	selIn, err := selection.BuildSelectionInput(emptyFilters)
	if err != nil {
		t.Fatal(err)
	}
	selInPath := filepath.Join(dir, "selection-input.json")
	if _, err := selection.WriteSelectionInput(selInPath, selIn); err != nil {
		t.Fatal(err)
	}

	evRef := func(art, dig, ver string) map[string]any {
		files := []map[string]any{{"artifact": art, "digest": "sha256:" + dig, "version": ver}}
		b, _ := json.Marshal(files)
		sum := sha256.Sum256(b)
		return map[string]any{"digest": "sha256:" + hex.EncodeToString(sum[:]), "files": files}
	}
	writeJSON := func(name string, v any) string {
		p := filepath.Join(dir, name)
		data, err := json.MarshalIndent(v, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, append(data, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}

	bgEv := evRef("acme/stream-bg", strings.Repeat("b", 64), "1")
	bgPath := writeJSON("background.json", map[string]any{
		"callers": []any{map[string]any{
			"arrival_mapping": nil,
			"bound": map[string]any{
				"interval":      map[string]any{"end": "2026-12-06T11:00:00Z", "start": "2026-12-06T10:00:00Z"},
				"justification": "stream test fixture bound",
				"value":         20,
			},
			"budget_owner_id":        streamTestRepo,
			"budget_owner_kind":      "actions_repository",
			"caller_id":              "stream-fixture-caller",
			"content_creating_units": 0,
			"evidence_ref":           bgEv,
			"load_relation":          "bounded",
			"observation_coverage": []any{map[string]any{
				"basis": "fixture_schedule", "end": "2026-12-06T11:00:00Z", "evidence_ref": bgEv,
				"gaps": []any{}, "start": "2026-12-06T10:00:00Z", "status": "complete",
			}},
			"observed_events": []any{map[string]any{
				"at": "2026-12-06T10:03:30Z", "charge_class": "charged_rest", "charge_upper_bound": nil,
				"charged_units": 1, "content_creation": false, "request_count": 1,
			}},
			"rate_resource": "core",
		}},
		"producer_revision": "fixture",
		"schema_version":    1,
		"source_digest":     "sha256:" + strings.Repeat("d", 64),
	})

	limEv := evRef("acme/stream-limits", strings.Repeat("c", 64), "1")
	limitsPath := writeJSON("limits.json", map[string]any{
		"budgets": []any{map[string]any{
			"budget_owner_id":      streamTestRepo,
			"budget_owner_kind":    "actions_repository",
			"content_hour_limit":   500,
			"content_minute_limit": 80,
			"evidence_ref":         limEv,
			"primary_hourly_limit": 15000,
			"rate_resource":        "core",
			"reset_observations":   []any{map[string]any{"limit": 15000, "observed_at": "2026-12-06T10:00:00Z", "reset_at": "2026-12-06T10:50:00Z"}},
		}},
		"producer_revision": "fixture",
		"schema_version":    1,
		"source_digest":     "sha256:" + strings.Repeat("e", 64),
	})

	type traceSpec struct {
		traceID, jobKey, jobName, uuid string
		runID, jobID                   int64
		start                          time.Time
		durationNS                     int64
	}
	specs := []traceSpec{
		{"trace-101-ci-ok", "ci-ok", "ci-ok", "22222222-2222-4222-8222-222222222101", run101, job101A, at("10:02:15"), 60_000_000_000},
		{"trace-101-pr-title", "pr-title", "pr-title", "22222222-2222-4222-8222-222222222102", run101, job101B, at("10:02:15"), 30_000_000_000},
		{"trace-102-ci-ok", "ci-ok", "ci-ok", "22222222-2222-4222-8222-222222222201", run102, job102A, at("10:05:15"), 60_000_000_000},
		{"trace-102-pr-title", "pr-title", "pr-title", "22222222-2222-4222-8222-222222222202", run102, job102B, at("10:05:15"), 30_000_000_000},
	}
	traceSrcDig := "sha256:" + strings.Repeat("f", 64)
	var traceJobs, bindJobs []any
	var refBuf bytes.Buffer
	writeRefLine := func(v any) {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		refBuf.Write(b)
		refBuf.WriteByte('\n')
	}
	writeRefLine(map[string]any{
		"producer_revision": "fixture", "schema_version": 1,
		"scope": map[string]any{
			"interval":          map[string]any{"end": "2026-12-06T11:00:00Z", "start": "2026-12-06T10:00:00Z"},
			"inventory_capture": "fixture", "repository": streamTestRepo,
		},
		"source_digest": traceSrcDig,
	})
	for i, sp := range specs {
		offNS := int64(2_000_000_000)
		respNS := int64(2_150_000_000)
		traceJobs = append(traceJobs, map[string]any{
			"event_name": "merge_group", "job_duration_ns": sp.durationNS, "job_key": sp.jobKey, "matrix": map[string]any{},
			"repository": streamTestRepo, "selection_rule": "source_job",
			"source_job_instance_id": sp.uuid, "source_run_attempt": 1, "source_run_id": strconv.FormatInt(sp.runID, 10),
			"trace_id": sp.traceID, "workflow_path": ".github/workflows/ci.yaml",
			"requests": []any{map[string]any{
				"api_host": "api.github.com", "budget_owner_id": streamTestRepo, "budget_owner_kind": "actions_repository",
				"charge_basis": nil, "charge_class": "charged_rest", "charge_upper_bound": nil, "charged_units": 1,
				"content_creation": false, "graphql_cost": nil, "method": "GET", "offset_ns": offNS,
				"rate_limit": 15000, "rate_reset": 1796554200, "rate_resource": "core", "request_count": 1,
				"request_seq": 1, "response_offset_ns": respNS, "route": "/repos/cybermonklabs/legion/actions/runs/" + strconv.FormatInt(sp.runID, 10),
			}},
		})
		mono := strconv.FormatInt(int64(i+1)*10_000_000_000, 10)
		utcNS := strconv.FormatInt(sp.start.UnixNano(), 10)
		bindJobs = append(bindJobs, map[string]any{
			"clock_anchor": map[string]any{
				"mono_ns": mono, "offset_origin_mono_ns": mono, "sample_gap_ns": "1000",
				"utc_ns": utcNS, "utc_resolution_ns": "1000000", "utc_source": "fixture",
			},
			"coverage": "complete", "inventory_job_id": strconv.FormatInt(sp.jobID, 10),
			"inventory_job_started_at": sp.start.UTC().Format(time.RFC3339), "job_name": sp.jobName,
			"job_started_at_source": "inventory", "join": "unambiguous",
			"request_steps":                 []any{map[string]any{"request_seq": 1, "step_key": "__run"}},
			"run_attempt_started_at":        sp.start.Add(-5 * time.Second).UTC().Format(time.RFC3339),
			"run_attempt_started_at_source": "inventory",
			"timing":                        map[string]any{"bases": []any{"anchor"}, "join": "unambiguous", "reasons": []any{}, "status": "complete"},
			"trace_id":                      sp.traceID,
		})
		for _, pair := range []struct {
			ev, tag string
			off     int64
		}{{"request", "start", offNS}, {"response", "response", respNS}} {
			writeRefLine(map[string]any{
				"basis": "anchored", "event": pair.ev, "inventory_job_id": strconv.FormatInt(sp.jobID, 10),
				"inventory_job_started_at": sp.start.UTC().Format(time.RFC3339), "inventory_job_started_at_precision_ns": "1000000000",
				"job_instance_id": sp.uuid, "join": "unambiguous", "mono_ns": mono,
				"observation_id": sp.uuid + "/1/" + pair.tag, "offset_origin_mono_ns": mono,
				"raw_offset_ns": strconv.FormatInt(pair.off, 10), "reason": nil, "repository": streamTestRepo,
				"request_seq": "1", "run_attempt": "1", "run_id": strconv.FormatInt(sp.runID, 10),
				"stored_at": sp.start.Add(time.Duration(pair.off)).UTC().Format("2006-01-02T15:04:05.000000Z"),
				"trace_id":  sp.traceID, "utc_ns": utcNS,
			})
		}
	}
	tracesPath := writeJSON("traces.json", map[string]any{
		"jobs": traceJobs, "producer_revision": "fixture", "schema_version": 1, "source_digest": traceSrcDig,
	})
	tracesDig, err := fileDigest(tracesPath)
	if err != nil {
		t.Fatal(err)
	}
	bindingsPath := writeJSON("trace-bindings.json", map[string]any{
		"jobs": bindJobs, "producer_revision": "fixture",
		"reader_identity": map[string]any{"app": "fixture-reader", "dedicated_shared_reader": false, "installation_id": "900001"},
		"reader_reads":    map[string]any{"archive_calls": 4, "inventory_calls": 4, "log_calls": 0, "pages": 4},
		"schema_version":  1, "trace_manifest_digest": tracesDig,
	})
	refPath := filepath.Join(dir, "trace-reference.jsonl")
	if err := os.WriteFile(refPath, refBuf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}

	bgDoc, bgDig, err := capacity.ReadBackgroundManifest(bgPath)
	if err != nil {
		t.Fatal(err)
	}
	traceSet, err := readTraceSet(in, tracesPath, bindingsPath, selection.WorkloadHistorical)
	if err != nil {
		t.Fatal(err)
	}
	runnerPol, err := capacity.BuildRunnerPolicy(in, inDigest, &bgDig, selection.WorkloadHistorical, "fixture")
	if err != nil {
		t.Fatal(err)
	}
	cancelPol, err := capacity.BuildCancellationPolicy(in, inDigest, capacity.PolicyInputs{Background: &bgDoc, BackgroundDigest: &bgDig, Traces: &traceSet}, selection.WorkloadHistorical, "fixture")
	if err != nil {
		t.Fatal(err)
	}
	runnerPath := filepath.Join(dir, "runner-policy.json")
	cancelPath := filepath.Join(dir, "cancellation-policy.json")
	if _, _, err := capacity.WriteRunnerPolicy(runnerPath, runnerPol); err != nil {
		t.Fatal(err)
	}
	if _, _, err := capacity.WriteCancellationPolicy(cancelPath, cancelPol); err != nil {
		t.Fatal(err)
	}

	return streamFixturePaths{
		dir: dir, window: wPath, capacityInput: inPath, manifest: manifestPath, sources: sourcesPath,
		selectionIn: selInPath, runnerPolicy: runnerPath, cancelPolicy: cancelPath,
		traces: tracesPath, traceBindings: bindingsPath, traceRef: refPath, background: bgPath, limits: limitsPath,
		workflowDig: wfDigest,
	}
}

func (p streamFixturePaths) flags(mode, seeds, scenarios, eventsDir, reqOut string) capacityRunFlags {
	return capacityRunFlags{
		window: p.window, capacityInput: p.capacityInput, manifest: p.manifest, sources: p.sources,
		selectionInput: p.selectionIn, runnerPolicy: p.runnerPolicy, cancellationPolicy: p.cancelPolicy,
		mode: mode, multiplicity: multiplicityOne, workload: selection.WorkloadHistorical,
		seeds: seeds, scenarios: scenarios, manifestRef: streamTestManifestRef, contractRef: streamTestContractRef,
		eventsDir: eventsDir,
		requests: capacityRequestFlags{
			traces: p.traces, traceBindings: p.traceBindings, traceReference: p.traceRef,
			recorded: p.traces, recordedBindings: p.traceBindings, recordedReference: p.traceRef,
			background: p.background, limits: p.limits, requestInputOut: reqOut,
		},
	}
}

func readStreamLines(t *testing.T, path string) (map[string]any, []map[string]any) {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	var header map[string]any
	var recs []map[string]any
	for sc.Scan() {
		dec := json.NewDecoder(bytes.NewReader(sc.Bytes()))
		dec.UseNumber()
		var obj map[string]any
		if err := dec.Decode(&obj); err != nil {
			t.Fatalf("%s: decode line: %v", path, err)
		}
		if header == nil {
			header = obj
		} else {
			recs = append(recs, obj)
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	if header == nil {
		t.Fatalf("%s: empty stream", path)
	}
	return header, recs
}

func setTestCommit(t *testing.T, commit string) {
	t.Helper()
	prev := linkedSimulatorCommit
	linkedSimulatorCommit = commit
	t.Cleanup(func() { linkedSimulatorCommit = prev })
}

// Not parallel: sets linkedSimulatorCommit for in-process writer execution.
func TestTheSameInputsGiveTheSameStream(t *testing.T) {
	setTestCommit(t, streamTestCommit)
	fix := buildStreamFixture(t)
	course := fixtureRequiredCheckCourse(t)
	t.Run("recorded workflow evidence", testRecordedWorkflowEvidence)
	t.Run("background charge evidence", testBackgroundChargeEvidence)

	t.Run("identical inputs give byte-identical streams and identities", func(t *testing.T) {
		dir1, dir2 := filepath.Join(t.TempDir(), "events1"), filepath.Join(t.TempDir(), "events2")
		req1, req2 := filepath.Join(t.TempDir(), "req1.json"), filepath.Join(t.TempDir(), "req2.json")
		var out1, out2 bytes.Buffer
		if err := fix.flags("simulated_historical", "1", "fitted", dir1, req1).play(&out1, course); err != nil {
			t.Fatalf("first run failed: %v\n%s", err, out1.String())
		}
		if err := fix.flags("simulated_historical", "1", "fitted", dir2, req2).play(&out2, course); err != nil {
			t.Fatalf("second run failed: %v\n%s", err, out2.String())
		}
		files1, _ := filepath.Glob(filepath.Join(dir1, "*.jsonl"))
		files2, _ := filepath.Glob(filepath.Join(dir2, "*.jsonl"))
		if len(files1) != 1 || len(files2) != 1 {
			t.Fatalf("got %d and %d stream files; want 1 each", len(files1), len(files2))
		}
		if filepath.Base(files1[0]) != filepath.Base(files2[0]) {
			t.Fatalf("run identities differ: %s vs %s", filepath.Base(files1[0]), filepath.Base(files2[0]))
		}
		b1, err := os.ReadFile(files1[0])
		if err != nil {
			t.Fatal(err)
		}
		b2, err := os.ReadFile(files2[0])
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(b1, b2) {
			t.Fatalf("two runs of identical inputs produced different stream bytes (%d vs %d bytes)", len(b1), len(b2))
		}

		header, recs := readStreamLines(t, files1[0])
		id, _ := header["run_identity"].(string)
		if id == "" || filepath.Base(files1[0]) != events.StreamFile(id) {
			t.Fatalf("stream filename %s does not match header run_identity %q", filepath.Base(files1[0]), id)
		}
		if header["record_type"] != "header" || header["api_projection"] != "full" || header["run_purpose"] != "capacity" {
			t.Fatalf("unexpected header metadata: %+v", header)
		}
		if header["required_check_manifest_digest"] != course.Digest {
			t.Errorf("required_check_manifest_digest = %v, want %s", header["required_check_manifest_digest"], course.Digest)
		}
		if header["arrival_manifest_ref"] != streamTestManifestRef || header["contract_artifact_ref"] != streamTestContractRef ||
			header["contract_content_digest"] != capacity.ContractContentDigest {
			t.Errorf("header refs/contract mismatch: manifest=%v contract=%v digest=%v",
				header["arrival_manifest_ref"], header["contract_artifact_ref"], header["contract_content_digest"])
		}
		if header["workflow_input_digest"] != fix.workflowDig {
			t.Errorf("workflow_input_digest = %v, want %s", header["workflow_input_digest"], fix.workflowDig)
		}
		if header["simulator_commit"] != streamTestCommit || header["simulator_binary_digest"] == "" {
			t.Errorf("simulator identity: commit=%v binary=%v", header["simulator_commit"], header["simulator_binary_digest"])
		}
		for _, nullKey := range []string{"traces_workload_head", "fit_window_digests", "heldout_from", "heldout_to", "duration_model_digest", "outcome_model_digest", "merger_rules", "validation_ref"} {
			v, exists := header[nullKey]
			if !exists || v != nil {
				t.Errorf("header[%q] = %v (exists=%t); want explicit null for simulated_historical capacity run", nullKey, v, exists)
			}
		}
		for _, nonNullKey := range []string{
			"recorded_window_digest", "runner_input_digest", "request_input_digest", "arrival_manifest_digest",
			"event_source_manifest_digest", "background_manifest_digest", "resource_limit_manifest_digest",
			"required_check_manifest_digest", "conflict_model_digest", "reentry_model_digest",
			"selection_input_digest", "runner_policy_digest", "cancellation_policy_digest", "pools",
		} {
			if header[nonNullKey] == nil || header[nonNullKey] == "" {
				t.Errorf("header[%q] is null or empty", nonNullKey)
			}
		}

		// Verify sequence, clock order, cause order, and expected event kinds.
		seenKinds := map[string]int{}
		seenIDs := map[string]int{}
		var prevSimNS int64 = -1 << 62
		for i, rec := range recs {
			seqNum, err := rec["sequence"].(json.Number).Int64()
			if err != nil || int(seqNum) != i+1 {
				t.Fatalf("record %d has sequence %v; want %d", i, rec["sequence"], i+1)
			}
			evID, _ := rec["event_id"].(string)
			wantID := id + "/" + strconv.Itoa(i+1)
			if evID != wantID || rec["run_identity"] != id {
				t.Fatalf("record %d has event_id=%q run_identity=%v; want %s", i, evID, rec["run_identity"], wantID)
			}
			simNS, err := strconv.ParseInt(rec["sim_at_ns"].(string), 10, 64)
			if err != nil || simNS < prevSimNS {
				t.Fatalf("record %d sim_at_ns=%v goes backwards after %d", i, rec["sim_at_ns"], prevSimNS)
			}
			prevSimNS = simNS
			if cause := rec["cause_event_id"]; cause != nil {
				causeStr, _ := cause.(string)
				if prevIdx, ok := seenIDs[causeStr]; !ok || prevIdx >= i {
					t.Fatalf("record %d (%v) cause_event_id %q is not an earlier event", i, rec["kind"], causeStr)
				}
			} else if rec["provenance"] != sim.ProvenanceBoundary && rec["source_event_id"] == nil {
				t.Fatalf("record %d (%v) has null cause_event_id without boundary provenance or source_event_id", i, rec["kind"])
			}
			seenIDs[evID] = i
			kind, _ := rec["kind"].(string)
			seenKinds[kind]++
			if kind == string(sim.EventGroupCreated) {
				payload := rec["payload"].(map[string]any)
				if payload["required_check_manifest_digest"] != course.Digest {
					t.Errorf("group_created manifest digest = %v, want %s", payload["required_check_manifest_digest"], course.Digest)
				}
				checks := payload["required_checks"].([]any)
				if len(checks) != 2 {
					t.Errorf("group_created required_checks len = %d, want 2", len(checks))
				}
				for _, rawCheck := range checks {
					cm := rawCheck.(map[string]any)
					if attempts, ok := cm["workflow_attempt_ids"].([]any); !ok || len(attempts) != 1 {
						t.Errorf("group_created check %v lacks workflow_attempt_ids: %v", cm["context"], cm["workflow_attempt_ids"])
					}
				}
			}
		}
		for _, wantKind := range []string{
			"opening_snapshot", "ready_arrival", "queue_entered", "group_created", "workflow_created",
			"attempt_started", "job_ready", "job_started", "request_started", "response_received",
			"background_api_activity", "job_ended", "check_reported", "group_checks_completed",
			"group_merged", "queue_stay_ended", "copy_outcome", "boundary_snapshot",
		} {
			if seenKinds[wantKind] == 0 {
				t.Errorf("stream emitted 0 events of kind %s (seen: %v)", wantKind, seenKinds)
			}
		}
	})

	t.Run("CLI run without required-check course writes no stream and exits non-zero", func(t *testing.T) {
		binary := buildStampedLegionSim(t, streamTestCommit)
		eventsDir := filepath.Join(t.TempDir(), "events")
		reqOut := filepath.Join(t.TempDir(), "req.json")
		said, code := runLegionSimFailing(t, binary, "capacity", "run",
			"--window", fix.window, "--capacity-input", fix.capacityInput, "--manifest", fix.manifest,
			"--sources", fix.sources, "--selection-input", fix.selectionIn,
			"--runner-policy", fix.runnerPolicy, "--cancellation-policy", fix.cancelPolicy,
			"--traces", fix.traces, "--trace-bindings", fix.traceBindings, "--trace-reference", fix.traceRef,
			"--recorded-observations", fix.traces, "--recorded-observation-bindings", fix.traceBindings, "--recorded-reference", fix.traceRef,
			"--background", fix.background, "--limits", fix.limits, "--request-input-out", reqOut,
			"--manifest-ref", streamTestManifestRef, "--contract-ref", streamTestContractRef,
			"--mode", "simulated_historical", "--multiplicity", "one", "--workload", "historical",
			"--seeds", "1", "--scenarios", "fitted", "--events-dir", eventsDir)
		if code == 0 || !strings.Contains(said, "required_check_manifest") || !strings.Contains(said, "incomplete") {
			t.Fatalf("CLI without course exited %d saying:\n%s", code, said)
		}
		if streams, _ := filepath.Glob(filepath.Join(eventsDir, "*.jsonl")); len(streams) != 0 {
			t.Errorf("CLI without course wrote streams %v", streams)
		}
	})

	t.Run("dirty or unknown simulator commit is refused with no flag bypass", func(t *testing.T) {
		for _, bad := range []string{"unknown", streamTestCommit + "-dirty"} {
			binary := buildStampedLegionSim(t, bad)
			eventsDir := filepath.Join(t.TempDir(), "events")
			reqOut := filepath.Join(t.TempDir(), "req.json")
			said, code := runLegionSimFailing(t, binary, "capacity", "run",
				"--window", fix.window, "--capacity-input", fix.capacityInput, "--manifest", fix.manifest,
				"--sources", fix.sources, "--selection-input", fix.selectionIn,
				"--runner-policy", fix.runnerPolicy, "--cancellation-policy", fix.cancelPolicy,
				"--traces", fix.traces, "--trace-bindings", fix.traceBindings, "--trace-reference", fix.traceRef,
				"--background", fix.background, "--limits", fix.limits, "--request-input-out", reqOut,
				"--manifest-ref", streamTestManifestRef, "--contract-ref", streamTestContractRef,
				"--mode", "simulated_historical", "--multiplicity", "one", "--workload", "historical",
				"--seeds", "1", "--scenarios", "fitted", "--events-dir", eventsDir)
			if code == 0 || !strings.Contains(said, "unknown or dirty simulator commit") {
				t.Errorf("commit %q exited %d saying:\n%s", bad, code, said)
			}
			if streams, _ := filepath.Glob(filepath.Join(eventsDir, "*.jsonl")); len(streams) != 0 {
				t.Errorf("commit %q wrote streams %v", bad, streams)
			}
		}
		binary := buildStampedLegionSim(t, streamTestCommit)
		said, code := runLegionSimFailing(t, binary, "capacity", "run", "--commit", streamTestCommit)
		if code != 2 || !strings.Contains(said, "unknown flag: --commit") {
			t.Errorf("--commit bypass check exited %d saying:\n%s", code, said)
		}
	})

	t.Run("missing manifest-ref or contract-ref writes no stream", func(t *testing.T) {
		for _, missing := range []string{"manifest", "contract"} {
			eventsDir := filepath.Join(t.TempDir(), "events")
			reqOut := filepath.Join(t.TempDir(), "req.json")
			f := fix.flags("simulated_historical", "1", "fitted", eventsDir, reqOut)
			want := "--manifest-ref"
			if missing == "manifest" {
				f.manifestRef = ""
			} else {
				f.contractRef = ""
				want = "--contract-ref"
			}
			var out bytes.Buffer
			err := f.play(&out, course)
			if err == nil || !strings.Contains(out.String(), want) || !strings.Contains(out.String(), "incomplete") {
				t.Errorf("missing %s ref: err=%v out=%s", missing, err, out.String())
			}
			if streams, _ := filepath.Glob(filepath.Join(eventsDir, "*.jsonl")); len(streams) != 0 {
				t.Errorf("missing %s ref wrote streams %v", missing, streams)
			}
		}
	})

	t.Run("negative trace offset stays pending as incomplete under v19", func(t *testing.T) {
		// Under event-contract v19 (single sim_at_ns clock, nondecreasing order), a negative
		// trace offset (-750 ms) whose placed instant precedes job_started cannot be emitted
		// without violating order or clamping its accounting instant; it stays pending and is
		// reported incomplete until the contract revision defining accounting_at_ns lands.
		negDir := t.TempDir()
		tracesRaw, err := os.ReadFile(fix.traces)
		if err != nil {
			t.Fatal(err)
		}
		var doc map[string]any
		if err := json.Unmarshal(tracesRaw, &doc); err != nil {
			t.Fatal(err)
		}
		for _, rawJob := range doc["jobs"].([]any) {
			jm := rawJob.(map[string]any)
			if jm["job_key"] == "ci-ok" {
				req := jm["requests"].([]any)[0].(map[string]any)
				req["offset_ns"] = -750_000_000
				req["response_offset_ns"] = -500_000_000
			}
		}
		negTracesBytes, err := json.MarshalIndent(doc, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		negTraces := filepath.Join(negDir, "traces.json")
		if err := os.WriteFile(negTraces, append(negTracesBytes, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
		negDig, err := fileDigest(negTraces)
		if err != nil {
			t.Fatal(err)
		}
		bindRaw, err := os.ReadFile(fix.traceBindings)
		if err != nil {
			t.Fatal(err)
		}
		var bindDoc map[string]any
		if err := json.Unmarshal(bindRaw, &bindDoc); err != nil {
			t.Fatal(err)
		}
		bindDoc["trace_manifest_digest"] = negDig
		negBindBytes, err := json.MarshalIndent(bindDoc, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		negBindings := filepath.Join(negDir, "trace-bindings.json")
		if err := os.WriteFile(negBindings, append(negBindBytes, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
		in, inDig, err := capacity.ReadInputs(fix.capacityInput, "")
		if err != nil {
			t.Fatal(err)
		}
		bgDoc, bgDig, err := capacity.ReadBackgroundManifest(fix.background)
		if err != nil {
			t.Fatal(err)
		}
		tSet, err := readTraceSet(in, negTraces, negBindings, selection.WorkloadHistorical)
		if err != nil {
			t.Fatal(err)
		}
		cancelPol, err := capacity.BuildCancellationPolicy(in, inDig, capacity.PolicyInputs{Background: &bgDoc, BackgroundDigest: &bgDig, Traces: &tSet}, selection.WorkloadHistorical, "fixture")
		if err != nil {
			t.Fatal(err)
		}
		negCancel := filepath.Join(negDir, "cancellation-policy.json")
		if _, _, err := capacity.WriteCancellationPolicy(negCancel, cancelPol); err != nil {
			t.Fatal(err)
		}
		eventsDir := filepath.Join(negDir, "events")
		reqOut := filepath.Join(negDir, "req.json")
		f := fix.flags("simulated_historical", "1", "fitted", eventsDir, reqOut)
		f.cancellationPolicy = negCancel
		f.requests.traces, f.requests.traceBindings = negTraces, negBindings
		var out bytes.Buffer
		if err := f.play(&out, course); err != nil {
			t.Fatalf("negative-offset play failed unexpectedly: %v\n%s", err, out.String())
		}
		if !strings.Contains(out.String(), "falls before its causal transition") || !strings.Contains(out.String(), "-750000000 ns") {
			t.Errorf("negative-offset run did not report the pending negative-offset request as incomplete:\n%s", out.String())
		}
		files, _ := filepath.Glob(filepath.Join(eventsDir, "*.jsonl"))
		if len(files) != 1 {
			t.Fatalf("wrote %d streams, want 1", len(files))
		}
		_, recs := readStreamLines(t, files[0])
		for _, rec := range recs {
			if rec["kind"] == string(sim.EventRequestStarted) {
				payload := rec["payload"].(map[string]any)
				if tid, _ := payload["trace_id"].(string); strings.HasSuffix(tid, "-ci-ok") {
					t.Errorf("negative-offset %s request was clamped/emitted under v19: %+v", tid, rec)
				}
			}
		}
	})
}

// Not parallel: sets linkedSimulatorCommit for in-process writer execution.
func TestASimulatedStreamStatesJumpInferenceDisabled(t *testing.T) {
	setTestCommit(t, streamTestCommit)
	fix := buildStreamFixture(t)
	course := fixtureRequiredCheckCourse(t)

	eventsDir := filepath.Join(t.TempDir(), "events")
	reqOut := filepath.Join(t.TempDir(), "req.json")
	var out bytes.Buffer
	if err := fix.flags("simulated_historical", "1", "fitted", eventsDir, reqOut).play(&out, course); err != nil {
		t.Fatalf("simulated_historical run failed: %v\n%s", err, out.String())
	}
	files, _ := filepath.Glob(filepath.Join(eventsDir, "*.jsonl"))
	if len(files) != 1 {
		t.Fatalf("wrote %d stream files, want 1", len(files))
	}
	header, recs := readStreamLines(t, files[0])
	status, ok := header["jump_inference_status"].(map[string]any)
	if !ok {
		t.Fatalf("header jump_inference_status = %T (%v)", header["jump_inference_status"], header["jump_inference_status"])
	}
	enabled, _ := status["enabled"].(bool)
	reason, _ := status["reason"].(string)
	if enabled || reason == "" {
		t.Errorf("jump_inference_status = %+v; want enabled=false with non-empty reason", status)
	}
	for i, rec := range recs {
		if rec["kind"] == string(sim.EventJump) {
			t.Errorf("simulated stream emitted jump event at record %d: %+v", i, rec)
		}
	}
}

// Not parallel: sets linkedSimulatorCommit for in-process writer execution.
func TestEachSeedAndScenarioWritesItsOwnStream(t *testing.T) {
	setTestCommit(t, streamTestCommit)
	fix := buildStreamFixture(t)
	course := fixtureRequiredCheckCourse(t)

	eventsDir := filepath.Join(t.TempDir(), "events")
	reqOut := filepath.Join(t.TempDir(), "req.json")
	var out bytes.Buffer
	if err := fix.flags("simulated_historical", "1,2", "fitted,all_conflict,no_conflict", eventsDir, reqOut).play(&out, course); err != nil {
		t.Fatalf("multi-seed/scenario run failed: %v\n%s", err, out.String())
	}
	files, _ := filepath.Glob(filepath.Join(eventsDir, "*.jsonl"))
	if len(files) != 6 {
		t.Fatalf("wrote %d stream files (%v); want 6 (2 seeds x 3 scenarios)", len(files), files)
	}
	seenIDs := map[string]bool{}
	seenPairs := map[[2]string]bool{}
	for _, file := range files {
		header, recs := readStreamLines(t, file)
		id, _ := header["run_identity"].(string)
		if id == "" || seenIDs[id] {
			t.Fatalf("duplicate or empty run_identity %q in %s", id, file)
		}
		seenIDs[id] = true
		if filepath.Base(file) != events.StreamFile(id) {
			t.Errorf("file %s does not match run_identity %s", filepath.Base(file), id)
		}
		seed, _ := header["seed"].(string)
		scenario, _ := header["copy_conflict_scenario"].(string)
		seenPairs[[2]string{seed, scenario}] = true
		if len(recs) == 0 {
			t.Errorf("stream %s holds no events", id)
		}
		for i, rec := range recs {
			if rec["run_identity"] != id {
				t.Fatalf("stream %s interleaved event with run_identity %v at index %d", id, rec["run_identity"], i)
			}
			seqNum, err := rec["sequence"].(json.Number).Int64()
			if err != nil || int(seqNum) != i+1 {
				t.Fatalf("stream %s record %d has sequence %v; want %d", id, i, rec["sequence"], i+1)
			}
		}
	}
	wantPairs := [][2]string{
		{"1", "fitted"}, {"1", "all_conflict"}, {"1", "no_conflict"},
		{"2", "fitted"}, {"2", "all_conflict"}, {"2", "no_conflict"},
	}
	for _, pair := range wantPairs {
		if !seenPairs[pair] {
			t.Errorf("missing stream for seed=%s scenario=%s (got %v)", pair[0], pair[1], slices.Collect(func(yield func([2]string) bool) {
				for k := range seenPairs {
					if !yield(k) {
						return
					}
				}
			}))
		}
	}
}

// Not parallel: sets linkedSimulatorCommit to exercise the actual CLI run path with a fixture course.
func TestIncrementalRequestPlacementMatchesRecordedSemantics(t *testing.T) {
	setTestCommit(t, streamTestCommit)
	const otherRevision = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	fix := buildStreamFixture(t, func(in *capacity.Inputs) {
		facts := in.Selection[streamTestRepo]
		for i := range facts.Provenance {
			// The selected run uses its current proof; the traced earlier attempt has an
			// independently retained exact revision. Their same blobs do not make commits equal.
			facts.Provenance[i].Attempt = 2
			proof := facts.Provenance[i]
			proof.Attempt = 1
			proof.WorkflowRevision = &selection.Revision{Commit: otherRevision, Source: selection.SourceReferenced}
			facts.TracedProvenance = append(facts.TracedProvenance, proof)
		}
		r := in.Repositories[streamTestRepo]
		for _, file := range r.Sources {
			file.Revision = otherRevision
			r.Sources = append(r.Sources, file)
		}
	})
	t.Run("runtime mismatch refuses and discards the partial stream", func(t *testing.T) {
		dir := t.TempDir()
		f := fix.flags("simulated_historical", "1", "fitted", dir, filepath.Join(t.TempDir(), "request-input.json"))
		// Strict input reading succeeds; the refusal must come from the instance that actually
		// starts during the run, not a rejected fixture or a direct placement-helper invocation.
		inputs, err := f.read(sim.ModeSimulatedHistorical, capacity.PurposeCapacity)
		if err != nil {
			t.Fatal(err)
		}
		for _, trace := range inputs.requests.templates.Traces {
			if trace.Status != capacity.TraceBound || trace.Revision != otherRevision {
				t.Fatalf("expected a bound source at the other exact revision: %+v", trace)
			}
		}
		var out bytes.Buffer
		err = f.play(&out, fixtureRequiredCheckCourse(t))
		if err == nil || !strings.Contains(err.Error(), "was recorded at proven revision "+otherRevision) || !strings.Contains(err.Error(), streamTestCommit) {
			t.Fatalf("runtime revision mismatch was not refused: %v\n%s", err, out.String())
		}
		entries, err := os.ReadDir(dir)
		if err != nil || len(entries) != 0 {
			t.Fatalf("failed run left published or partial stream files: %v, %v", entries, err)
		}
	})
	t.Run("CLI exits nonzero for the runtime mismatch", func(t *testing.T) {
		dir := t.TempDir()
		binary := buildStampedLegionSim(t, streamTestCommit)
		said, code := runLegionSimFailing(t, binary, "capacity", "run",
			"--window", fix.window, "--capacity-input", fix.capacityInput, "--manifest", fix.manifest,
			"--sources", fix.sources, "--selection-input", fix.selectionIn,
			"--runner-policy", fix.runnerPolicy, "--cancellation-policy", fix.cancelPolicy,
			"--traces", fix.traces, "--trace-bindings", fix.traceBindings, "--trace-reference", fix.traceRef,
			"--recorded-observations", fix.traces, "--recorded-observation-bindings", fix.traceBindings, "--recorded-reference", fix.traceRef,
			"--background", fix.background, "--limits", fix.limits, "--request-input-out", filepath.Join(t.TempDir(), "request-input.json"),
			"--manifest-ref", streamTestManifestRef, "--contract-ref", streamTestContractRef,
			"--mode", "simulated_historical", "--multiplicity", "one", "--workload", "historical",
			"--seeds", "1", "--scenarios", "fitted", "--events-dir", dir)
		if code == 0 || !strings.Contains(said, "was recorded at proven revision "+otherRevision) || !strings.Contains(said, streamTestCommit) {
			t.Fatalf("CLI runtime mismatch exited %d:\n%s", code, said)
		}
		entries, err := os.ReadDir(dir)
		if err != nil || len(entries) != 0 {
			t.Fatalf("CLI refusal left output: %v, %v", entries, err)
		}
	})
}
