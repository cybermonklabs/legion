package capacity

//ci:reads packages/daemon/internal/sim/raw/testdata/captured/** sourcesFixtureInput reads every page of runs-all-events.json, the captured runs of every event

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/capacity/selection"
	"github.com/sjawhar/legion/daemon/internal/sim/raw"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// The event-source fixtures (testdata/sources/CAPTURED.md): the captured runs of every event of
// cybermonklabs/legion over 2026-12-06T09:58:00Z to 10:36:00Z, a controlled window over them, the
// extracts of the two workflows a schedule and a workflow_run of the capture ran at revision
// sourcesRevision, a controlled arrival manifest of four of the capture's pull requests, and the
// event-source manifest `capacity sources` writes from them.
const (
	sourcesFixtures = "testdata/sources"
	sourcesRevision = "4803fa099a4d9cf439f8814daa4d8f76bdf4ff65"
)

var updateSources = flag.Bool("update-sources", false, "rewrite testdata/sources' capacity input, arrival manifest and expected event-source manifest from the captured runs")

// sourcesWindow is testdata/sources/window.json, the controlled window over the captured runs: its
// span from 09:58:20 to 10:36:00 with a reach of 20 s before it and a run-out of a minute after.
func sourcesWindow(t *testing.T) (window.Window, string) {
	t.Helper()
	w, digest, err := window.Read(filepath.Join(sourcesFixtures, "window.json"), "")
	if err != nil {
		t.Fatal(err)
	}
	return w, digest
}

// sourcesFixtureInput is the capacity input the captured runs make, through BuildInputs: every run
// of runs-all-events.json as cybermonklabs/legion's, its jobs not read, and the extracts of
// dispatch-browser-nightly.yaml and image-candidate.yaml at sourcesRevision as files a clone read.
// It is assembled from captures, not collected: its source digest and producer revision are
// placeholders, and it names no candidate head.
func sourcesFixtureInput(t *testing.T) Inputs {
	t.Helper()
	w, digest := sourcesWindow(t)
	var runs []raw.Run
	path := filepath.Join("..", "raw", "testdata", "captured", "github", "runs-all-events.json")
	for _, page := range readJSONPages(t, path) {
		_, more, err := raw.ParseRuns(page)
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		runs = append(runs, more...)
	}
	readAt := time.Date(2026, 12, 6, 19, 3, 14, 0, time.UTC)
	legion := &raw.CapacityRepository{Coverage: &raw.CapacityCoverage{Repository: legionRepo, From: w.From.Add(-time.Duration(w.Before)), End: w.End(),
		ReadAt: readAt}, DefaultBranch: "main", Runs: runs, Jobs: map[int64][]raw.Job{}}
	for _, name := range []string{"dispatch-browser-nightly.yaml", "image-candidate.yaml"} {
		data, err := os.ReadFile(filepath.Join(sourcesFixtures, "workflows-4803fa09", name))
		if err != nil {
			t.Fatal(err)
		}
		content := string(data)
		legion.Sources = append(legion.Sources, raw.SourceFile{Repository: legionRepo, Revision: sourcesRevision, Path: ".github/workflows/" + name,
			BlobSHA: raw.BlobSHA(data), Content: &content, Source: "clone", ReadAt: time.Date(2026, 12, 7, 6, 17, 36, 0, time.UTC)})
	}
	facts := raw.CapacityFacts{Manifest: raw.RawManifest{Project: w.Project, From: w.From, To: w.To, Before: w.Before, After: w.After,
		Collector: strings.Repeat("c", 40)}, SourceDigest: strings.Repeat("a", 64), Repositories: map[string]*raw.CapacityRepository{legionRepo: legion}}
	in, err := BuildInputs(facts, w, digest)
	if err != nil {
		t.Fatal(err)
	}
	return in
}

// sourcesFixtureManifest is the controlled arrival manifest over the fixture window: four of the
// capture's pull requests, each with its last head the capture shows, ready at a second the
// capture shows a review of it, drawn for ten copies with seed 7, so each has two copies and the
// two the seed draws a third.
func sourcesFixtureManifest(t *testing.T, w window.Window, windowDigest string) Manifest {
	t.Helper()
	source := func(number int, head, ready string) ManifestSource {
		return ManifestSource{Head: head, Number: number, ReadyAt: utc(ready), Repository: legionRepo}
	}
	m := Manifest{CohortEnd: w.To, CohortFrom: w.From, N: 4, ProducerRevision: fixtureProducer, Remainder: []string{}, SchemaVersion: ManifestVersion,
		Seed: 7, SourceDigest: strings.Repeat("d", 64), Target: 10, WindowDigest: windowDigest, Sources: []ManifestSource{
			source(7482, "af95afa8037149693d46bf86b5f25a01accafd07", "2026-12-06T10:02:35Z"),
			source(2918, "399149e2196bec69cbab8bdb4667bfac931a7b01", "2026-12-06T10:07:53Z"),
			source(7411, "4b9c7464ff5aa604f3d77795db8158da3f7325b8", "2026-12-06T10:18:51Z"),
			source(7364, "b1b802e20c520307880774a991195e4427e8c0de", "2026-12-06T10:26:23Z"),
		}}
	for i := range m.Sources {
		m.Sources[i].Copies = m.Target / m.N
	}
	for _, i := range drawRemainder(uint64(m.Seed), m.N, m.Target%m.N) {
		m.Remainder = append(m.Remainder, m.Sources[i].ID())
		m.Sources[i].Copies++
	}
	return m
}

// sourcesFixture is the fixture's window, capacity input and arrival manifest, each read from its
// checked-in file with its digest, after holding the two generated files to what the captured runs
// make; -update-sources writes them first.
type sourcesInputs struct {
	w              window.Window
	windowDigest   string
	in             Inputs
	inputDigest    string
	m              Manifest
	manifestDigest string
}

func sourcesFixture(t *testing.T) sourcesInputs {
	t.Helper()
	w, windowDigest := sourcesWindow(t)
	in := sourcesFixtureInput(t)
	m := sourcesFixtureManifest(t, w, windowDigest)
	inputPath, manifestPath := filepath.Join(sourcesFixtures, "capacity-input.json.gz"), filepath.Join(sourcesFixtures, "manifest.json")
	if *updateSources {
		if _, _, err := WriteInputs(inputPath, in); err != nil {
			t.Fatal(err)
		}
		if _, _, err := WriteManifest(manifestPath, m); err != nil {
			t.Fatal(err)
		}
	}
	readIn, inputDigest, err := ReadInputs(inputPath, "")
	if err != nil {
		t.Fatal(err)
	}
	readM, manifestDigest, err := ReadManifest(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(readIn, in) || !reflect.DeepEqual(readM, m) {
		t.Fatal("testdata/sources' capacity input or manifest is not what the captured runs make: run with -update-sources and review the diff")
	}
	return sourcesInputs{w, windowDigest, readIn, inputDigest, readM, manifestDigest}
}

func (f sourcesInputs) build(t *testing.T, in Inputs) EventSources {
	t.Helper()
	s, err := BuildEventSources(f.w, f.windowDigest, in, f.inputDigest, f.m, f.manifestDigest, fixtureProducer)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func sourceOf(t *testing.T, s EventSources, id string) EventSource {
	t.Helper()
	i := slices.IndexFunc(s.Sources, func(src EventSource) bool { return src.SourceID == id })
	if i < 0 {
		t.Fatalf("the manifest holds no source %s", id)
	}
	return s.Sources[i]
}

func withoutSource(s EventSources, id string) EventSources {
	s.Sources = slices.DeleteFunc(slices.Clone(s.Sources), func(src EventSource) bool { return src.SourceID == id })
	return s
}

// legionSource is the identity of cybermonklabs/legion's source of a workflow's event under kind and
// scaling.
func legionSource(workflow, event, kind, scaling string) string {
	return legionRepo + ":.github/workflows/" + workflow + "#" + event + ":" + kind + ":" + scaling
}

// legionQueueSource is the identity of cybermonklabs/legion's queue source of event.
func legionQueueSource(event string) string {
	return legionRepo + ":" + event + ":" + SourceQueue + ":" + ScaleOnceAtRecordedTime
}

// Every recorded (workflow, event) class of the fixture capacity input has its sources, and they
// hold each of its runs once; so does each queue settings change and each jump of the fixture
// window. The expected table is worked by hand from runs-all-events.json (jq over its
// workflow_runs, CAPTURED.md): a run created before 09:58:20 is carry-in, a pull request event of
// #7482, #2918, #7411 or #7364 follows its copies, any other pull request event is bounded, and a
// push is copied, independent or bounded by the branch it names. Each bound is its runs times
// ⌈10/4⌉ = 3. The window changes main's settings at 10:10, and #7166's stay, from 10:05 to 10:08,
// left ahead of #7477's, which entered at 09:50 and left at 10:20: one jump; #6862's, from 10:12
// to 10:30, left after it, and #7477's entered before the span. A source, a run, a settings change
// or a jump left out fails, and so do a schedule whose crons are dropped, a member v18 does not name
// and an evidence_ref whose digest is not its files'.
func TestTheEventSourceManifestAccountsForEveryRecordedClass(t *testing.T) {
	f := sourcesFixture(t)
	s := f.build(t, f.in)
	expected := filepath.Join(sourcesFixtures, "event-sources.json")

	t.Run("the manifest is what the fixture's inputs give, and reads back", func(t *testing.T) {
		if *updateSources {
			if _, _, err := WriteEventSources(expected, s); err != nil {
				t.Fatal(err)
			}
		}
		written := filepath.Join(t.TempDir(), "event-sources.json")
		if _, _, err := WriteEventSources(written, s); err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile(written)
		if err != nil {
			t.Fatal(err)
		}
		want, err := os.ReadFile(expected)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, want) {
			t.Fatal("the event-source manifest written from the fixture differs from testdata/sources/event-sources.json")
		}
		read, _, err := ReadEventSources(written)
		if err != nil || !reflect.DeepEqual(read, s) {
			t.Fatalf("the manifest reads back as another: %v", err)
		}
		if err := read.AccountsFor(f.w, f.windowDigest, f.in, f.inputDigest); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("each class's events are in its sources", func(t *testing.T) {
		want := map[string]int{
			legionSource("ci-caches.yaml", "workflow_dispatch", SourceManual, ScaleExplicitBound):                1,
			legionSource("ci-results-push.yaml", "push", SourceBranchPush, ScaleArrivalCopy):                     7,
			legionSource("ci-results-push.yaml", "push", SourceBranchPush, ScaleExplicitBound):                   41,
			legionSource("ci-results-push.yaml", "push", SourceBranchPush, ScaleOnceAtRecordedTime):              9,
			legionSource("ci.yaml", "merge_group", SourceQueue, ScaleSimulatedQueue):                             5,
			legionSource("ci.yaml", "pull_request", SourceOutsidePR, ScaleExplicitBound):                         42,
			legionSource("ci.yaml", "pull_request", SourceSelectedPR, ScaleArrivalCopy):                          7,
			legionSource("ci.yaml", "workflow_dispatch", SourceManual, ScaleExplicitBound):                       4,
			legionSource("codeql.yaml", "pull_request", SourceOutsidePR, ScaleExplicitBound):                     32,
			legionSource("codeql.yaml", "pull_request", SourceSelectedPR, ScaleArrivalCopy):                      7,
			legionSource("dispatch-browser-nightly.yaml", "schedule", SourceSchedule, ScaleOnceAtRecordedTime):   1,
			legionSource("dispatch-browser-nightly.yaml", "workflow_dispatch", SourceManual, ScaleExplicitBound): 1,
			legionSource("dispatch-unit-repeat.yaml", "pull_request", SourceOutsidePR, ScaleExplicitBound):       3,
			legionSource("dispatch-unit-repeat.yaml", "pull_request", SourceSelectedPR, ScaleArrivalCopy):        1,
			legionSource("e2e.yaml", "pull_request", SourceOutsidePR, ScaleExplicitBound):                        15,
			legionSource("image-candidate.yaml", "workflow_run", SourceWorkflowChain, ScaleParentCompletion):     1,
			legionSource("large-pr-label.yaml", "pull_request", SourceOutsidePR, ScaleExplicitBound):             137,
			legionSource("large-pr-label.yaml", "pull_request", SourceSelectedPR, ScaleArrivalCopy):              17,
			legionSource("large-pr-lanes.yaml", "pull_request_review", SourceCarryIn, ScaleOnceAtRecordedTime):   1,
			legionSource("large-pr-lanes.yaml", "pull_request_review", SourceOutsidePR, ScaleExplicitBound):      85,
			legionSource("large-pr-lanes.yaml", "pull_request_review", SourceSelectedPR, ScaleArrivalCopy):       55,
			legionSource("merge-group-removed.yaml", "delete", SourceBranchPush, ScaleExplicitBound):             1,
			legionSource("merge-group-removed.yaml", "delete", SourceCarryIn, ScaleOnceAtRecordedTime):           5,
			legionSource("pr-title.yaml", "pull_request", SourceOutsidePR, ScaleExplicitBound):                   94,
			legionSource("pr-title.yaml", "pull_request", SourceSelectedPR, ScaleArrivalCopy):                    10,
			legionSource("private-names.yaml", "pull_request_target", SourceOutsidePR, ScaleExplicitBound):       116,
			legionSource("private-names.yaml", "pull_request_target", SourceSelectedPR, ScaleArrivalCopy):        17,
			legionSource("workflow-files.yaml", "pull_request", SourceOutsidePR, ScaleExplicitBound):             20,
			legionSource("workflow-files.yaml", "pull_request", SourceSelectedPR, ScaleArrivalCopy):              1,
			legionQueueSource(EventSettingsChanged):                                                              1,
			legionQueueSource(EventJump):                                                                         1,
		}
		got, classes, runs := map[string]int{}, map[string]bool{}, 0
		for _, src := range s.Sources {
			params := src.RuleParameters
			got[src.SourceID] = src.RecordedCount
			if len(src.WorkflowPaths) == 1 {
				classes[src.WorkflowPaths[0]+"#"+src.EventName] = true
				runs += src.RecordedCount
			}
			if src.ScalingRule == ScaleExplicitBound && params.Bound.Value != 3*src.RecordedCount {
				t.Errorf("%s: bound %d, want 3 × %d", src.SourceID, params.Bound.Value, src.RecordedCount)
			}
			if params.Repository != legionRepo || params.WindowDigest != f.windowDigest || params.ArrivalManifestDigest != f.manifestDigest || params.Candidate != nil {
				t.Errorf("%s names repository %s, window %s, manifest %s and candidate %+v", src.SourceID, params.Repository, params.WindowDigest,
					params.ArrivalManifestDigest, params.Candidate)
			}
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("sources and their recorded counts:\n got %v\nwant %v", got, want)
		}
		if len(classes) != 17 || runs != 736 {
			t.Errorf("the sources hold %d classes and %d runs, want the capture's 17 and 736", len(classes), runs)
		}
		if gaps := s.Gaps(); s.Status() != PolicyIncomplete || len(gaps) != 1 || gaps[0].Subject != "candidate revision" {
			t.Errorf("status %s with gaps %+v: want incomplete for the candidate head the fixture names none of, and that alone", s.Status(), gaps)
		}
	})

	t.Run("a settings change and a jump are queue sources of the window", func(t *testing.T) {
		window := []EvidenceFile{{Artifact: "window", Digest: "sha256:" + f.windowDigest, Version: "3"}}
		for _, want := range []struct {
			id    string
			event QueueEvent
			modes []string
		}{
			{legionQueueSource(EventSettingsChanged), QueueEvent{At: utc("2026-12-06T10:10:00Z"), ID: legionRepo + ":main@2026-12-06T10:10:00Z"},
				[]string{"candidate", "recorded_schedule", "simulated_historical"}},
			{legionQueueSource(EventJump), QueueEvent{At: utc("2026-12-06T10:05:00Z"), ID: legionRepo + "#7166@2026-12-06T10:05:00Z"},
				[]string{"recorded_schedule"}},
		} {
			src := sourceOf(t, s, want.id)
			if !reflect.DeepEqual(src.RuleParameters.QueueEvents, []QueueEvent{want.event}) || !slices.Equal(src.SourceEventIDs, []string{want.event.ID}) ||
				!slices.Equal(src.RuleParameters.Modes, want.modes) || len(src.WorkflowPaths) != 0 || !src.CoverageComplete ||
				!reflect.DeepEqual(src.EvidenceRef.Files, window) {
				t.Errorf("%s: %+v", want.id, src)
			}
		}
	})

	t.Run("each evidence_ref is v18's, its digest over the canonical JSON of its files", func(t *testing.T) {
		src := sourceOf(t, s, legionSource("dispatch-browser-nightly.yaml", "schedule", SourceSchedule, ScaleOnceAtRecordedTime))
		canonical := fmt.Sprintf(`[{"artifact":"arrival-manifest","digest":"sha256:%s","version":"1"},`+
			`{"artifact":"capacity-input","digest":"sha256:%s","version":"1"},{"artifact":"window","digest":"sha256:%s","version":"3"}]`,
			f.manifestDigest, f.inputDigest, f.windowDigest)
		sum := sha256.Sum256([]byte(canonical))
		if want := "sha256:" + hex.EncodeToString(sum[:]); src.EvidenceRef.Digest != want || len(src.EvidenceRef.Files) != 3 {
			t.Errorf("evidence_ref %+v, want digest %s", src.EvidenceRef, want)
		}
	})

	t.Run("a schedule keeps its crons and a chain its parent", func(t *testing.T) {
		schedule := sourceOf(t, s, legionSource("dispatch-browser-nightly.yaml", "schedule", SourceSchedule, ScaleOnceAtRecordedTime))
		want := []TriggerAt{{Crons: []string{"17 2 * * *", "41 13 * * *"}, Revision: sourcesRevision, Status: TriggerHeld, Types: []string{}, Workflows: []string{}}}
		if got := schedule.RuleParameters.Triggers; len(got) != 1 || got[0].Evidence == "" {
			t.Fatalf("schedule triggers %+v", got)
		}
		want[0].Evidence = schedule.RuleParameters.Triggers[0].Evidence
		if !reflect.DeepEqual(schedule.RuleParameters.Triggers, want) || !schedule.CoverageComplete || !slices.Equal(schedule.SourceEventIDs, []string{"47638316782"}) {
			t.Errorf("schedule %+v", schedule)
		}
		chain := sourceOf(t, s, legionSource("image-candidate.yaml", "workflow_run", SourceWorkflowChain, ScaleParentCompletion))
		if got := chain.RuleParameters.Triggers; len(got) != 1 || got[0].Status != TriggerHeld || !slices.Equal(got[0].Workflows, []string{"Release Envoy Listener"}) ||
			!slices.Equal(got[0].Types, []string{"completed"}) || len(got[0].Crons) != 0 {
			t.Errorf("chain triggers %+v", got)
		}
	})

	t.Run("a selected pull request's events keep their offsets from its ready second", func(t *testing.T) {
		push := sourceOf(t, s, legionSource("ci-results-push.yaml", "push", SourceBranchPush, ScaleArrivalCopy))
		for _, want := range []CopiedEvent{
			// #7411 is ready at 10:18:51 and pushed at 10:17:16: 95 s before.
			{CreatedAt: utc("2026-12-06T10:17:16Z"), OffsetNS: -95 * int64(time.Second), PullRequest: legionRepo + "#7411", ReadyAt: utc("2026-12-06T10:18:51Z"), RunID: "47637634483"},
			// #7482 is ready at 10:02:35 and pushed at 10:26:39: 24 min 4 s after.
			{CreatedAt: utc("2026-12-06T10:26:39Z"), OffsetNS: 1444 * int64(time.Second), PullRequest: legionRepo + "#7482", ReadyAt: utc("2026-12-06T10:02:35Z"), RunID: "47638470230"},
		} {
			if !slices.Contains(push.RuleParameters.Copies, want) {
				t.Errorf("the copied pushes %+v hold no %+v", push.RuleParameters.Copies, want)
			}
		}
	})

	t.Run("a dropped class, source, run, settings change or jump fails", func(t *testing.T) {
		for name, dropped := range map[string]EventSources{
			"a schedule":        withoutSource(s, legionSource("dispatch-browser-nightly.yaml", "schedule", SourceSchedule, ScaleOnceAtRecordedTime)),
			"a class":           withoutSource(s, legionSource("image-candidate.yaml", "workflow_run", SourceWorkflowChain, ScaleParentCompletion)),
			"a source":          withoutSource(s, legionSource("ci.yaml", "pull_request", SourceOutsidePR, ScaleExplicitBound)),
			"a settings change": withoutSource(s, legionQueueSource(EventSettingsChanged)),
			"a jump":            withoutSource(s, legionQueueSource(EventJump)),
		} {
			if err := dropped.AccountsFor(f.w, f.windowDigest, f.in, f.inputDigest); err == nil {
				t.Errorf("a manifest without %s accounts for its inputs", name)
			}
		}
		sources := slices.Clone(s.Sources)
		i := slices.IndexFunc(sources, func(src EventSource) bool {
			return src.SourceID == legionSource("ci.yaml", "workflow_dispatch", SourceManual, ScaleExplicitBound)
		})
		sources[i].SourceEventIDs, sources[i].RecordedCount = sources[i].SourceEventIDs[1:], sources[i].RecordedCount-1
		dropped := s
		dropped.Sources = sources
		if err := dropped.validate(); err != nil {
			t.Fatal(err)
		}
		if err := dropped.AccountsFor(f.w, f.windowDigest, f.in, f.inputDigest); err == nil {
			t.Error("a manifest without one dispatch of ci.yaml accounts for its inputs")
		}
	})

	t.Run("the reader refuses dropped crons, a member v18 does not name and an evidence digest not its files'", func(t *testing.T) {
		data, err := os.ReadFile(expected)
		if err != nil {
			t.Fatal(err)
		}
		crons := []byte("\"crons\": [\n              \"17 2 * * *\",\n              \"41 13 * * *\"\n            ],")
		evidence := regexp.MustCompile(`"digest": "sha256:[0-9a-f]{64}",\n        "files"`)
		for name, text := range map[string][]byte{
			"a schedule whose crons are dropped": bytes.Replace(data, crons, []byte(`"crons": [],`), 1),
			"a top-level status":                 bytes.Replace(data, []byte("{\n"), []byte("{\n  \"status\": \"incomplete\",\n"), 1),
			"a source's repository":              bytes.Replace(data, []byte(`"coverage_complete": true,`), []byte(`"coverage_complete": true, "repository": "cybermonklabs/legion",`), 1),
			"an evidence digest not its files'":  evidence.ReplaceAll(data, []byte(`"digest": "sha256:`+strings.Repeat("0", 64)+"\",\n        \"files\"")),
			"an evidence file of no version":     bytes.Replace(data, []byte(`"version": "1"`), []byte(`"version": ""`), 1),
		} {
			t.Run(name, func(t *testing.T) {
				if bytes.Equal(text, data) {
					t.Fatal("the case changed nothing")
				}
				path := filepath.Join(t.TempDir(), "event-sources.json")
				if err := os.WriteFile(path, text, 0o644); err != nil {
					t.Fatal(err)
				}
				if _, _, err := ReadEventSources(path); err == nil {
					t.Fatal("read")
				}
			})
		}
	})

	t.Run("inputs that do not belong together are refused", func(t *testing.T) {
		otherWindow, otherManifest, late, census := sourcesFixtureInput(t), f.m, f.m, sourcesFixtureInput(t)
		otherWindow.WindowDigest = strings.Repeat("e", 64)
		otherManifest.WindowDigest = strings.Repeat("e", 64)
		late.CohortEnd = f.w.End().Add(time.Second)
		census.CensusRepository = "acme/repo-1"
		for _, row := range []struct {
			name string
			in   Inputs
			m    Manifest
		}{
			{"an input of another window", otherWindow, f.m},
			{"a manifest of another window", f.in, otherManifest},
			{"a cohort past the span", f.in, late},
			{"an input of another census repository", census, f.m},
		} {
			if _, err := BuildEventSources(f.w, f.windowDigest, row.in, f.inputDigest, row.m, f.manifestDigest, fixtureProducer); err == nil {
				t.Errorf("%s was accepted", row.name)
			}
		}
	})

	t.Run("a class the candidate's workflows add or remove is named", func(t *testing.T) {
		in := sourcesFixtureInput(t)
		const candidate = "cafecafecafecafecafecafecafecafecafecafe"
		r := in.Repositories[legionRepo]
		r.Coverage.CandidateRevision = candidate
		weekly := "name: Weekly\non:\n  schedule:\n    - cron: \"0 6 * * 1\"\n  workflow_dispatch:\njobs:\n  report:\n    runs-on: ubuntu-24.04\n    steps:\n      - run: true\n"
		r.Sources = append(r.Sources, raw.SourceFile{Repository: legionRepo, Revision: candidate, Path: ".github/workflows/weekly.yaml",
			BlobSHA: raw.BlobSHA([]byte(weekly)), Content: &weekly, Source: "clone", ReadAt: in.End})
		nightly := slices.IndexFunc(r.Sources, func(f raw.SourceFile) bool { return f.Path == ".github/workflows/dispatch-browser-nightly.yaml" })
		in.Selection = map[string]*selection.Facts{legionRepo: {WorkflowListings: []selection.WorkflowListing{{Revision: candidate, Files: []selection.TreeFile{
			{Blob: r.Sources[nightly].BlobSHA, Path: ".github/workflows/dispatch-browser-nightly.yaml"},
			{Blob: raw.BlobSHA([]byte(weekly)), Path: ".github/workflows/weekly.yaml"},
		}}}}}
		s := f.build(t, in)
		changes := map[string]map[string]bool{}
		for _, src := range s.Sources {
			c := src.RuleParameters.Candidate
			if c == nil {
				continue
			}
			if c.Revision != candidate || c.UnknownAdditions != "" || c.Evidence == "" {
				t.Errorf("%s: candidate %+v", src.SourceID, c)
			}
			if changes[c.Change] == nil {
				changes[c.Change] = map[string]bool{}
			}
			changes[c.Change][src.WorkflowPaths[0]+"#"+src.EventName] = true
		}
		// Each of the 17 recorded classes but dispatch-browser-nightly.yaml's two is of a file the
		// candidate's listing lacks; weekly.yaml adds a schedule and a dispatch.
		if len(changes[ClassKept]) != 2 || len(changes[ClassRemoved]) != 15 || len(changes[ClassAdded]) != 2 || len(changes[ClassUnknown]) != 0 {
			t.Errorf("changes %v, want 2 kept, 15 removed and 2 added", changes)
		}
		for key, change := range map[string]string{".github/workflows/image-candidate.yaml#workflow_run": ClassRemoved, ".github/workflows/ci.yaml#merge_group": ClassRemoved,
			".github/workflows/dispatch-browser-nightly.yaml#schedule": ClassKept, ".github/workflows/weekly.yaml#schedule": ClassAdded,
			".github/workflows/weekly.yaml#workflow_dispatch": ClassAdded} {
			if !changes[change][key] {
				t.Errorf("%s is not %s", key, change)
			}
		}
		added := sourceOf(t, s, legionSource("weekly.yaml", "schedule", SourceSchedule, ScaleOnceAtRecordedTime))
		if triggers := added.RuleParameters.Triggers; added.RecordedCount != 0 || !added.CoverageComplete || len(triggers) != 1 || !triggers[0].Candidate ||
			!slices.Equal(triggers[0].Crons, []string{"0 6 * * 1"}) {
			t.Errorf("the added schedule's source %+v", added)
		}
		dispatch := sourceOf(t, s, legionSource("weekly.yaml", "workflow_dispatch", SourceManual, ScaleExplicitBound))
		if dispatch.RecordedCount != 0 || dispatch.CoverageComplete || dispatch.RuleParameters.Bound != nil {
			t.Errorf("the added dispatch's source %+v: want no run, no bound and incomplete", dispatch)
		}
		schedule := sourceOf(t, s, legionSource("dispatch-browser-nightly.yaml", "schedule", SourceSchedule, ScaleOnceAtRecordedTime))
		last := schedule.RuleParameters.Triggers[len(schedule.RuleParameters.Triggers)-1]
		if !last.Candidate || last.Revision != candidate || last.Status != TriggerHeld || !slices.Equal(last.Crons, []string{"17 2 * * *", "41 13 * * *"}) {
			t.Errorf("the schedule's trigger at the candidate is %+v", last)
		}
		chain := sourceOf(t, s, legionSource("image-candidate.yaml", "workflow_run", SourceWorkflowChain, ScaleParentCompletion))
		if last := chain.RuleParameters.Triggers[len(chain.RuleParameters.Triggers)-1]; !last.Candidate || last.Status != TriggerAbsent {
			t.Errorf("the chain's trigger at the candidate is %+v", last)
		}
		if gaps := s.Gaps(); len(gaps) != 1 || gaps[0].Subject != dispatch.SourceID {
			t.Errorf("gaps %+v, want the added dispatch's alone", gaps)
		}
	})
}

// A class whose dependence on the target arrivals is not known takes an explicit conservative
// bound, never zero and never once_at_recorded_time: its runs times ⌈target/N⌉ = ⌈10/4⌉ = 3 over the
// span [09:58:20, 10:37:00), with its justification. The record decides what it can: a push the
// merge queue made is the simulated queue's, a group's branch deletion too, and an event no rule
// knows stays a source of unknown kind, bounded and incomplete.
func TestAnUnknownDependenceTakesABound(t *testing.T) {
	f := sourcesFixture(t)
	s := f.build(t, f.in)
	from, end := utc("2026-12-06T09:58:20Z"), utc("2026-12-06T10:37:00Z")

	t.Run("a dispatch and a pull request outside the ready population are bounded", func(t *testing.T) {
		for id, want := range map[string]int{
			legionSource("ci.yaml", "workflow_dispatch", SourceManual, ScaleExplicitBound): 12,
			legionSource("e2e.yaml", "pull_request", SourceOutsidePR, ScaleExplicitBound):  45,
		} {
			b := sourceOf(t, s, id).RuleParameters.Bound
			if b == nil || b.Value != want || !b.Interval.Start.Equal(from) || !b.Interval.End.Equal(end) || b.Justification == "" {
				t.Errorf("%s: bound %+v, want %d over [%s, %s) with its justification", id, b, want, from, end)
			}
		}
		why := sourceOf(t, s, legionSource("ci.yaml", "workflow_dispatch", SourceManual, ScaleExplicitBound)).RuleParameters.Bound.Justification
		if !strings.Contains(why, "4 runs dispatched") || !strings.Contains(why, "4 × ⌈10/4⌉ = 12") {
			t.Errorf("the dispatch's bound says %q", why)
		}
	})

	t.Run("the record decides a push to the default branch, a deletion and an unknown event", func(t *testing.T) {
		in := sourcesFixtureInput(t)
		r := in.Repositories[legionRepo]
		edit := func(id int64, change func(*raw.Run)) {
			i := slices.IndexFunc(r.Runs, func(run raw.Run) bool { return run.ID == id })
			change(&r.Runs[i])
		}
		// Two pushes of ci-results-push.yaml that name no pull request, made pushes to main: the
		// first a merge queue merge its activity names, the second one no activity entry names.
		edit(47636042098, func(run *raw.Run) { run.HeadBranch = "main" })
		edit(47636056670, func(run *raw.Run) { run.HeadBranch = "main" })
		i := slices.IndexFunc(r.Runs, func(run raw.Run) bool { return run.ID == 47636042098 })
		r.Activity = []raw.Activity{{ID: 1, After: r.Runs[i].HeadSHA, Before: strings.Repeat("0", 40), Ref: "refs/heads/main", At: r.Runs[i].Created, Type: activityMergeQueueMerge}}
		// The deletion after the span's start names a group's branch, and one push run is of an
		// event no rule knows.
		edit(47639287246, func(run *raw.Run) {
			run.DisplayTitle = "gh-readonly-queue/main/pr-7477-4803fa099a4d9cf439f8814daa4d8f76bdf4ff65"
		})
		edit(47635906787, func(run *raw.Run) { run.Event = "issue_comment" })
		s := f.build(t, in)
		if got := sourceOf(t, s, legionSource("ci-results-push.yaml", "push", SourceBranchPush, ScaleSimulatedQueue)).SourceEventIDs; !slices.Equal(got, []string{"47636042098"}) {
			t.Errorf("the queue's pushes are %v, want the merge queue merge alone", got)
		}
		bounded := sourceOf(t, s, legionSource("ci-results-push.yaml", "push", SourceBranchPush, ScaleExplicitBound))
		if !slices.Contains(bounded.SourceEventIDs, "47636056670") || !strings.Contains(bounded.RuleParameters.Bound.Justification, "no entry of its activity record names") {
			t.Errorf("the push to main no activity names is not bounded with its cause: %+v", bounded)
		}
		if got := sourceOf(t, s, legionSource("merge-group-removed.yaml", "delete", SourceQueue, ScaleSimulatedQueue)).SourceEventIDs; !slices.Equal(got, []string{"47639287246"}) {
			t.Errorf("the queue's deletions are %v", got)
		}
		unclassified := sourceOf(t, s, legionSource("ci-results-push.yaml", "issue_comment", "unclassified", ScaleExplicitBound))
		if unclassified.SourceKind != nil || unclassified.CoverageComplete || !slices.Equal(unclassified.SourceEventIDs, []string{"47635906787"}) ||
			unclassified.RuleParameters.Bound == nil || unclassified.RuleParameters.Bound.Value != 3 || len(unclassified.RuleParameters.Incomplete) != 1 {
			t.Errorf("the class of an event no rule knows is %+v, want no kind, a bound of 3 and incomplete", unclassified)
		}
		if s.Status() != PolicyIncomplete || !slices.ContainsFunc(s.Gaps(), func(g PolicyGap) bool { return g.Subject == unclassified.SourceID }) {
			t.Errorf("the unclassified class is not named among the gaps: %+v", s.Gaps())
		}
		if err := s.AccountsFor(f.w, f.windowDigest, in, f.inputDigest); err != nil {
			t.Error(err)
		}
	})

	t.Run("a bound of zero, below its runs or without its justification, or a manual class at its recorded time, is refused", func(t *testing.T) {
		id := legionSource("ci.yaml", "workflow_dispatch", SourceManual, ScaleExplicitBound)
		for name, change := range map[string]func(*EventSource){
			"a zero bound":           func(src *EventSource) { src.RuleParameters.Bound.Value = 0 },
			"a bound below its runs": func(src *EventSource) { src.RuleParameters.Bound.Value = 3 },
			"no justification":       func(src *EventSource) { src.RuleParameters.Bound.Justification = "" },
			"no bound":               func(src *EventSource) { src.RuleParameters.Bound = nil },
			"a dispatch at its recorded time": func(src *EventSource) {
				src.ScalingRule, src.RuleParameters.Bound = ScaleOnceAtRecordedTime, nil
				src.SourceID = legionSource("ci.yaml", "workflow_dispatch", SourceManual, ScaleOnceAtRecordedTime)
			},
		} {
			t.Run(name, func(t *testing.T) {
				changed := s
				changed.Sources = slices.Clone(s.Sources)
				i := slices.IndexFunc(changed.Sources, func(src EventSource) bool { return src.SourceID == id })
				src := changed.Sources[i]
				if src.RuleParameters.Bound != nil {
					bound := *src.RuleParameters.Bound
					src.RuleParameters.Bound = &bound
				}
				change(&src)
				changed.Sources[i] = src
				if _, _, err := WriteEventSources(filepath.Join(t.TempDir(), "event-sources.json"), changed); err == nil {
					t.Fatal("written")
				}
			})
		}
	})
}

// triggerRuleOf is a head workflow's trigger under production's classification (EventSourceRules),
// the rules BuildEventSources classifies each recorded run of the event by.
func triggerRuleOf(member triggerMember) (sourceDecision, error) {
	return decisionOf(member.Event, member.Activity)
}

// recordedRuleOf is a recorded class of the captured runs under the same classification.
func recordedRuleOf(class recordedClass) (sourceDecision, error) {
	return decisionOf(class.Event, "recorded")
}

func decisionOf(event, activity string) (sourceDecision, error) {
	rules, caller, err := EventSourceRules(event)
	if err != nil {
		return sourceDecision{}, fmt.Errorf("%s: %w", activity, err)
	}
	d := sourceDecision{Activity: activity, CallerClass: caller, StandaloneRun: !caller}
	for _, rule := range rules {
		d.Rules = append(d.Rules, sourceRule{SourceKind: rule.Kind, ScalingRule: rule.Scaling, Basis: rule.Basis})
	}
	return d, nil
}
