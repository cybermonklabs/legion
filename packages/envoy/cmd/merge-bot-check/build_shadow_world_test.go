package main

import (
	"archive/tar"
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// The build-shadow world is two stage-mode groups of acme/widgets on the build service, read on
// 2026-12-26 at 12:00 UTC. The first group (--group) is staging 01…01 at 5a5a…, members #101 and
// #102, size 2, started 2026-12-24 10:00. The planted group (--planted) is staging 01…02 at
// 6b6b…, members #103 and #104, size 2, started 11:00. Both stage on base b0b0…, whose run of
// main staging 01…00 launched after its landing. A comment on INFRA-7964 at 10:30 names the
// planted break: #104 makes //c:c_test fail. The train's full run of the first group's pull
// requests is one part at 5a5a….
//
// Each run tests //a:a_test, //b:b_test and //c:c_test (sh_test) and builds //a:lib: part 1 holds
// packages a and b, part 2 package c. A second run names its targets and runs them alone.
const (
	shadowGroupStaging   = "01a2a77e-4500-7000-8000-000000000001"
	shadowPlantedStaging = "01a2a77e-4600-7000-8000-000000000002"
	shadowLandStaging    = "01a2a77e-4400-7000-8000-000000000000"
	shadowGroupID        = "e05a272a-0909-5a1f-8bbb-000000000001"
	shadowPlantedGroupID = "e05a272a-0909-5a1f-8bbb-000000000002"
	shadowPrincipal      = "dispatch@build-project.iam.gserviceaccount.com"
	shadowCache          = "grpcs://cache.example"
	shadowTrainRun       = "gs://train-runs/out/legion/run-1/run-record.json"
	shadowTrainArchive   = "gs://train-runs/out/legion/run-1/artifacts.tar.gz"
	shadowA              = "//a:a_test"
	shadowB              = "//b:b_test"
	shadowC              = "//c:c_test"
)

var (
	shadowGroupCommit   = sha("5a5a")
	shadowPlantedCommit = sha("6b6b")
	shadowBaseCommit    = sha("b0b0")
	shadowReadAt        = shadowTime("2026-12-26T12:00:00Z")
	shadowQuery         = []queryTarget{
		{Label: shadowA, Class: "sh_test", Tags: []string{}},
		{Label: "//a:lib", Class: "sh_library", Tags: []string{}},
		{Label: shadowB, Class: "sh_test", Tags: []string{}},
		{Label: shadowC, Class: "sh_test", Tags: []string{}},
	}
)

func shadowTime(value string) time.Time {
	at, err := time.Parse(time.RFC3339, value)
	if err != nil {
		panic(err)
	}
	return at.UTC()
}

// withLiveStandIns gives run the stand-in APIs and command runner for its live read.
func withLiveStandIns(ctx context.Context, client *apiClient, command commandRunner) context.Context {
	return context.WithValue(ctx, liveStandInsKey{}, liveStandIns{client: client, command: command})
}

type shadowWorldPart struct {
	read buildPartRead
	// targets is the part's failed-targets.json; nil where the part lists none.
	targets []shadowFailedTarget
	// bepExit is the exit the BEP's finish event gives; nil gives the part's group.exit.
	bepExit *int
	// runs are the counts of runs the BEP's test summaries give; a test with none has one.
	runs map[string]int
	// spec replaces keys of the part's part.json.
	spec map[string]any
	// file edits the part's failed-targets.json.
	file func(*mergebot.FailedTargetsFile)
}

type shadowWorldTrain struct {
	url, archive, commit string
	// labels are the exact test labels the run record names, as the runner takes them.
	labels []string
	bep    *bepRead
	// logs are the final test.log files of each failed test.
	logs map[string][]shadowTrainLog
	// exit is the exit the run record gives; nil gives Bazel's exit for the BEP (trainExit).
	exit *int
	// bepExit is the exit the BEP's finish event gives; nil gives the run record's exit.
	bepExit *int
	// runs are the counts of runs the BEP's test summaries give; a test with none has one for
	// each of its logs, or one.
	runs map[string]int
	// workspace is the workspace directory the BEP's started event names.
	workspace string
}

// trainExit is the exit Bazel gives for a BEP: 1 when a target failed to build, else 3 when a
// test did not pass, else 0.
func trainExit(bep *bepRead) int {
	if len(bep.Failed) > 0 {
		return 1
	}
	for _, test := range bep.Tests {
		if test.Status != "PASSED" && test.Status != "FLAKY" {
			return 3
		}
	}
	return 0
}

type shadowWorld struct {
	stagings []shadowStaging
	groups   []shadowGroup
	// groupSizes are served as each group's size; a group with none is served without one.
	groupSizes map[string]int
	journal    []dispatchJournalEntry
	checks     map[string][]shadowCheckRun
	refRuns    map[string][]workflowRun
	window     []shadowWindowRun
	parts      map[string]shadowWorldPart
	reports    map[string][]targetReportBatch
	principals map[string]string
	train      []shadowWorldTrain
	comments   []shadowComment
	queries    map[string][]queryTarget
	// queryCounts replace the target count of a commit's <commit>.json.
	queryCounts map[string]int
	// noTester are the stagings Dispatch serves without a tester.
	noTester map[string]bool
	// baseDates are the committer dates GitHub gives each commit; a commit with none is not found.
	baseDates map[string]time.Time
	failOn    string
	answer    func(w http.ResponseWriter, r *http.Request) bool
	group     string
	planted   string
}

// newShadowWorld is passing control (a): the first group's first run passes and it has no second
// run; the planted group's first run fails //c:c_test, a failure the base does not have, and its
// second run runs //c:c_test alone and fails it again, so #104 leaves for its own failure.
func newShadowWorld(t *testing.T) *shadowWorld {
	t.Helper()
	w := &shadowWorld{
		groupSizes:  map[string]int{shadowGroupID: 2, shadowPlantedGroupID: 2},
		journal:     []dispatchJournalEntry{},
		checks:      map[string][]shadowCheckRun{},
		refRuns:     map[string][]workflowRun{},
		window:      []shadowWindowRun{},
		parts:       map[string]shadowWorldPart{},
		reports:     map[string][]targetReportBatch{},
		principals:  map[string]string{},
		queries:     map[string][]queryTarget{shadowGroupCommit: shadowQuery, shadowPlantedCommit: shadowQuery},
		queryCounts: map[string]int{},
		noTester:    map[string]bool{},
		baseDates:   map[string]time.Time{shadowBaseCommit: shadowTime("2026-12-23T09:30:00Z")},
		group:       shadowGroupCommit,
		planted:     shadowPlantedCommit,
	}
	member := func(n int, head string) goalMember { return goalMember{Number: n, Head: sha(head)} }
	staging := func(id, group, commit, started, verdict string, members ...goalMember) shadowStaging {
		ended := shadowTime(started).Add(time.Hour)
		return shadowStaging{
			buildStaging: buildStaging{ID: id, BaseSHA: shadowBaseCommit, SHA: commit, Tree: sha("8e8e"), StartedAt: shadowTime(started), EndedAt: &ended,
				Verdict: verdict, Tester: "build", Members: members},
			GroupID: group, Left: []dispatchStagingLeft{},
		}
	}
	w.stagings = []shadowStaging{
		staging(shadowGroupStaging, shadowGroupID, shadowGroupCommit, "2026-12-24T10:00:00Z", "passed", member(101, "a1a1"), member(102, "a2a2")),
		staging(shadowPlantedStaging, shadowPlantedGroupID, shadowPlantedCommit, "2026-12-24T11:00:00Z", "leaves", member(103, "a3a3"), member(104, "a4a4")),
		staging(shadowLandStaging, "e05a272a-0909-5a1f-8bbb-000000000000", sha("b0b0"), "2026-12-23T09:00:00Z", "passed", member(100, "a0a0")),
	}
	w.stagings[1].Left = []dispatchStagingLeft{{Number: 104, Head: sha("a4a4"), Reason: mergebot.LeftOwnFailure, Test: shadowC, Told: true}}
	w.stagings[2].BaseSHA = sha("9f9f")
	w.groups = []shadowGroup{
		{ID: shadowGroupID, PassAt: shadowTime("2026-12-24T09:59:00Z"), Mode: "stage", Members: []goalMember{member(101, "a1a1"), member(102, "a2a2")}, LeftOut: []goalLeftOut{}},
		{ID: shadowPlantedGroupID, PassAt: shadowTime("2026-12-24T10:59:00Z"), Mode: "stage", Members: []goalMember{member(103, "a3a3"), member(104, "a4a4")}, LeftOut: []goalLeftOut{}},
	}
	for _, s := range w.stagings[:2] {
		for _, m := range s.Members {
			w.checks[m.Head] = []shadowCheckRun{}
		}
	}
	w.push(shadowGroupStaging, 1, "first", nil, 0, nil, nil)
	w.push(shadowPlantedStaging, 1, "first", nil, 0, map[string]string{shadowC: "FAILED"}, map[string][]string{shadowC: {"planted-c"}})
	w.push(shadowPlantedStaging, 2, "second_run", []string{shadowC}, 1, map[string]string{shadowC: "FAILED"}, map[string][]string{shadowC: {"planted-c"}})
	w.mainRun(1, nil, nil)
	w.trainRun(nil, nil)
	w.comments = []shadowComment{w.comment("c-1", "2026-12-24T10:30:00Z", "Planted break for the rehearsal: #104 makes //c:c_test fail.")}
	return w
}

// newShadowWorldB is passing control (b): the base's run of main fails //b:b_test with record
// base-b. The first group's first run fails //b:b_test with that record and //a:a_test, a new
// failure, so its target set is //a:a_test alone. Its second run runs //a:a_test and fails it
// again, so the bot fails the group, and the train fails //a:a_test and //b:b_test.
func newShadowWorldB(t *testing.T) *shadowWorld {
	t.Helper()
	w := newShadowWorld(t)
	w.resetMainRuns()
	w.mainRun(1, map[string]string{shadowB: "FAILED"}, map[string][]string{shadowB: {"base-b"}})
	w.resetPushes(shadowGroupStaging)
	w.firstRunB(1)
	w.secondRunB(2, 1)
	s := w.staging(shadowGroupStaging)
	s.Verdict = "leaves"
	s.Left = []dispatchStagingLeft{{Number: 101, Head: sha("a1a1"), Reason: mergebot.LeftOwnFailure, Test: shadowA, Told: true}}
	w.trainRun(map[string]string{shadowA: "FAILED", shadowB: "FAILED"}, map[string]string{shadowA: "new-a", shadowB: "base-b"})
	return w
}

// firstRunB adds push n of the first group as world B's first run: //a:a_test fails with new-a, a
// new failure, and //b:b_test with the base's record base-b.
func (w *shadowWorld) firstRunB(n int) {
	w.push(shadowGroupStaging, n, "first", nil, 0, map[string]string{shadowA: "FAILED", shadowB: "FAILED"}, map[string][]string{shadowA: {"new-a"}, shadowB: {"base-b"}})
}

// secondRunB adds push n of the first group as world B's second run of push namedOf: it names
// //a:a_test, which fails again with new-a.
func (w *shadowWorld) secondRunB(n, namedOf int) {
	w.push(shadowGroupStaging, n, "second_run", []string{shadowA}, namedOf, map[string]string{shadowA: "FAILED"}, map[string][]string{shadowA: {"new-a"}})
}

// newShadowWorldC is passing control (c): Dispatch lists two accepted runs of main at the base,
// so, like the bot, the check takes no failure records from the base, and the first group's
// target set holds each target its first run failed: //a:a_test and //b:b_test.
func newShadowWorldC(t *testing.T) *shadowWorld {
	t.Helper()
	w := newShadowWorldB(t)
	w.mainRun(2, map[string]string{shadowB: "FAILED"}, map[string][]string{shadowB: {"base-b"}})
	w.resetPushes(shadowGroupStaging)
	w.firstRunB(1)
	w.push(shadowGroupStaging, 2, "second_run", []string{shadowA, shadowB}, 1, map[string]string{shadowA: "FAILED", shadowB: "FAILED"}, map[string][]string{shadowA: {"new-a"}, shadowB: {"base-b"}})
	return w
}

// newShadowWorldD is passing control (d): the first group's first run fails //b:b_test alone, with
// the base's record base-b, so its target set is empty, it has no second run, and the bot lands
// it. The train fails //b:b_test with base-b too, so it gives passed.
func newShadowWorldD(t *testing.T) *shadowWorld {
	t.Helper()
	w := newShadowWorldB(t)
	w.resetPushes(shadowGroupStaging)
	w.push(shadowGroupStaging, 1, "first", nil, 0, map[string]string{shadowB: "FAILED"}, map[string][]string{shadowB: {"base-b"}})
	s := w.staging(shadowGroupStaging)
	s.Verdict, s.Left = "lands", []dispatchStagingLeft{}
	w.trainRun(map[string]string{shadowB: "FAILED"}, map[string]string{shadowB: "base-b"})
	return w
}

func (w *shadowWorld) staging(id string) *shadowStaging {
	i := slices.IndexFunc(w.stagings, func(s shadowStaging) bool { return s.ID == id })
	if i < 0 {
		panic("no staging " + id)
	}
	return &w.stagings[i]
}

func (w *shadowWorld) groupOf(id string) *shadowGroup {
	i := slices.IndexFunc(w.groups, func(g shadowGroup) bool { return g.ID == id })
	if i < 0 {
		panic("no group " + id)
	}
	return &w.groups[i]
}

func (w *shadowWorld) resetPushes(id string) {
	s := w.staging(id)
	for _, p := range s.Pushes {
		for _, job := range p.Build.Jobs {
			delete(w.parts, job.Name)
		}
	}
	s.Pushes = nil
	delete(w.reports, s.SHA)
}

func (w *shadowWorld) resetMainRuns() {
	s := w.staging(shadowLandStaging)
	for _, run := range s.MainRuns {
		for _, job := range run.Build.Jobs {
			delete(w.parts, job.Name)
		}
	}
	s.MainRuns = nil
}

// shadowPartOf is the part of a run that tests label: part 1 holds packages a and b, part 2 c.
func shadowPartOf(label string) int {
	if strings.HasPrefix(label, "//c:") {
		return 2
	}
	return 1
}

var shadowTests = []string{shadowA, shadowB, shadowC}

func shadowCaseName(label string) string {
	pkg, _, _ := strings.Cut(strings.TrimPrefix(label, "//"), ":")
	return pkg + ".TestOne"
}

func shadowBaseFiles() map[string]string {
	files := map[string]string{}
	for path, text := range stubBaseFiles {
		sum := sha256.Sum256([]byte(text))
		files[path] = hex.EncodeToString(sum[:])
	}
	return files
}

// runParts makes the parts of a run at commit on base that tests labels with the status results
// gives each (PASSED where it gives none), and that builds //a:lib where it runs every test.
func (w *shadowWorld) runParts(prefix, commit, base string, labels []string, results map[string]string, records map[string][]string) (jobs []buildJob, outcome string, reports []targetReport) {
	byPart := map[int][]string{}
	for _, label := range labels {
		byPart[shadowPartOf(label)] = append(byPart[shadowPartOf(label)], label)
	}
	outcome = "passed"
	for _, part := range slices.Sorted(maps.Keys(byPart)) {
		name := fmt.Sprintf("%s-p%d", prefix, part)
		read := buildPartRead{Job: name, BaseFiles: shadowBaseFiles(), TestXML: map[string][]testCase{}, BEP: &bepRead{
			Complete: true, Command: "test", Commit: commit, Base: base, Options: map[string]string{"remote_cache": shadowCache, "remote_upload_local_results": "true"},
			Built: []string{}, Failed: map[string]string{}, Tests: map[string]bepTest{},
		}}
		exit := 0
		var failed []shadowFailedTarget
		for _, label := range byPart[part] {
			status := cmp.Or(results[label], "PASSED")
			read.BEP.Built = append(read.BEP.Built, label)
			read.BEP.Tests[label] = bepTest{Status: status, Ran: true}
			// A FLAKY test passed on a later attempt, and a TIMEOUT failed: so read their cases.
			cases := []testCase{{Name: shadowCaseName(label), Status: strings.NewReplacer("FLAKY", "PASSED", "TIMEOUT", "FAILED").Replace(status)}}
			read.TestXML[label] = cases
			reports = append(reports, targetReport{Target: label, Result: status, Cases: cases})
			if status != "PASSED" {
				exit, outcome = 3, "failed"
				failed = append(failed, shadowFailedTarget{Label: label, Status: status, Records: records[label]})
			}
		}
		if part == 1 && len(labels) == len(shadowTests) {
			read.BEP.Built = append(read.BEP.Built, "//a:lib")
		}
		slices.Sort(read.BEP.Built)
		read.Exit = &exit
		w.parts[name] = shadowWorldPart{read: read, targets: failed}
		jobs = append(jobs, buildJob{Name: name, Run: "rk-" + name, Role: "part", Part: part, ManagerUID: "uid-" + name, End: "complete", GroupExit: strconv.Itoa(exit), Objects: []buildObject{}})
	}
	return jobs, outcome, reports
}

// push adds push n of a staging, with the status of each test it ran and the failure records of
// each failed test in its part's failed-targets.json. A push that names no target runs each test.
func (w *shadowWorld) push(id string, n int, reason string, named []string, namedOf int, results map[string]string, records map[string][]string) {
	s := w.staging(id)
	labels := named
	if len(named) == 0 {
		labels = shadowTests
	}
	prefix := fmt.Sprintf("mbb-%s-%d", id[len(id)-4:], n)
	plan := buildJob{Name: prefix + "-plan", Run: "rk-" + prefix + "-plan", Role: "plan", ManagerUID: "uid-" + prefix + "-plan", End: "complete", Objects: []buildObject{}}
	parts, outcome, reports := w.runParts(prefix, s.SHA, s.BaseSHA, labels, results, records)
	intended := s.StartedAt.Add(time.Duration(n) * time.Minute)
	recorded := intended.Add(10 * time.Minute)
	s.Pushes = append(s.Pushes, buildPush{N: n, Ref: fmt.Sprintf("checks/staged-build/%s/%d", id, n), Reason: reason, IntendedAt: intended, SentAt: &intended,
		Build: &buildService{Jobs: append([]buildJob{plan}, parts...), Result: &buildResult{Outcome: outcome, RecordedAt: &recorded}}, Named: named, NamedOf: namedOf})
	members := make([]dispatchReportMember, 0, len(s.Members))
	for _, m := range s.Members {
		members = append(members, dispatchReportMember{Number: m.Number, Head: m.Head})
	}
	for i := range reports {
		reports[i].Members = members
	}
	reached := slices.Sorted(slices.Values(labels))
	w.reports[s.SHA] = append(w.reports[s.SHA], targetReportBatch{Run: fmt.Sprintf("%s/%d", id, n), Commit: s.SHA, Reports: reports,
		Selection: &dispatchTargetSelection{Commit: s.SHA, Base: s.BaseSHA, Reached: reached, Universe: reached, NotSelected: []string{}, Members: members}})
}

// buildOnlyPart moves //a:lib from part 1 of push n of a staging, which runs every test, to a
// part 3 that only builds it: a part with no test target, which Bazel ends with exit 4.
func (w *shadowWorld) buildOnlyPart(id string, n int) {
	s := w.staging(id)
	i := slices.IndexFunc(s.Pushes, func(p buildPush) bool { return p.N == n })
	prefix := fmt.Sprintf("mbb-%s-%d", id[len(id)-4:], n)
	first := w.parts[prefix+"-p1"]
	bep := *first.read.BEP
	bep.Built = slices.DeleteFunc(slices.Clone(bep.Built), func(label string) bool { return label == "//a:lib" })
	first.read.BEP = &bep
	w.parts[prefix+"-p1"] = first
	name, exit := prefix+"-p3", 4
	w.parts[name] = shadowWorldPart{read: buildPartRead{Job: name, Exit: &exit, BaseFiles: shadowBaseFiles(), TestXML: map[string][]testCase{}, BEP: &bepRead{
		Complete: true, Command: "test", Commit: s.SHA, Base: s.BaseSHA, Options: maps.Clone(bep.Options),
		Built: []string{"//a:lib"}, Failed: map[string]string{}, Tests: map[string]bepTest{},
	}}}
	s.Pushes[i].Build.Jobs = append(s.Pushes[i].Build.Jobs, buildJob{Name: name, Run: "rk-" + name, Role: "part", Part: 3, ManagerUID: "uid-" + name, End: "complete", GroupExit: "4", Objects: []buildObject{}})
}

// noResult adds push n of a staging whose run gave no result: its plan Job alone, and outcome none.
func (w *shadowWorld) noResult(id string, n int, reason string, named []string, namedOf int) {
	s := w.staging(id)
	name := fmt.Sprintf("mbb-%s-%d-plan", id[len(id)-4:], n)
	intended := s.StartedAt.Add(time.Duration(n) * time.Minute)
	recorded := intended.Add(10 * time.Minute)
	s.Pushes = append(s.Pushes, buildPush{N: n, Ref: fmt.Sprintf("checks/staged-build/%s/%d", id, n), Reason: reason, IntendedAt: intended, SentAt: &intended,
		Build: &buildService{Jobs: []buildJob{{Name: name, Run: "rk-" + name, Role: "plan", ManagerUID: "uid-" + name, End: "lost", Objects: []buildObject{}}},
			Result: &buildResult{Outcome: "none", Reason: "lost", RecordedAt: &recorded}}, Named: named, NamedOf: namedOf})
}

// mainRun adds run k of main at the base, launched by the staging that landed it.
func (w *shadowWorld) mainRun(k int, results map[string]string, records map[string][]string) {
	s := w.staging(shadowLandStaging)
	jobs, outcome, _ := w.runParts(fmt.Sprintf("mbm-0000-%d", k), shadowBaseCommit, sha("9f9f"), shadowTests, results, records)
	intended := shadowTime("2026-12-23T09:40:00Z").Add(time.Duration(k) * time.Minute)
	recorded := intended.Add(10 * time.Minute)
	s.MainRuns = append(s.MainRuns, buildMainRead{Commit: shadowBaseCommit, IntendedAt: &intended, Build: &buildService{Jobs: jobs, Result: &buildResult{Outcome: outcome, RecordedAt: &recorded}}})
}

// shadowTrainLog is one test result of a train test and the log its testActionOutput names: path
// is the log below the target's testlogs directory, such as test.log, shard_1_of_2/test.log or
// shard_1_of_2/test_attempts/attempt_1.log, and run, shard and attempt are the result's place.
type shadowTrainLog struct {
	path, text, status  string
	run, shard, attempt int
	// missing leaves the log out of the archive, where the BEP still names it.
	missing bool
}

// failedLog is the result of an unsharded test that failed on its one attempt, with its test.log.
func failedLog(text string) shadowTrainLog {
	return shadowTrainLog{path: "test.log", text: text, status: "FAILED", run: 1, shard: 1, attempt: 1}
}

// trainRun sets the train's full run at the first group's commit: two parts with disjoint exact
// test labels, run-1 with //a:a_test and //b:b_test and run-2 with //c:c_test, each test with the
// status results gives it, and the target's own test.log of each test logs names.
func (w *shadowWorld) trainRun(results map[string]string, logs map[string]string) {
	w.train = nil
	for n, labels := range [][]string{{shadowA, shadowB}, {shadowC}} {
		bep := &bepRead{Complete: true, Command: "test", Commit: shadowGroupCommit, Options: map[string]string{}, Built: []string{}, Failed: map[string]string{}, Tests: map[string]bepTest{}}
		partLogs := map[string][]shadowTrainLog{}
		for _, label := range labels {
			bep.Built = append(bep.Built, label)
			bep.Tests[label] = bepTest{Status: cmp.Or(results[label], "PASSED"), Ran: true}
			if log, ok := logs[label]; ok {
				partLogs[label] = []shadowTrainLog{failedLog(log)}
			}
		}
		run := fmt.Sprintf("gs://train-runs/out/legion/run-%d/", n+1)
		w.train = append(w.train, shadowWorldTrain{url: run + "run-record.json", archive: run + "artifacts.tar.gz", commit: shadowGroupCommit,
			labels: slices.Clone(labels), bep: bep, logs: partLogs})
	}
}

func (w *shadowWorld) comment(id, created, body string) shadowComment {
	issue := "INFRA-7964"
	return shadowComment{ID: id, IssueKey: &issue, CreatedAt: shadowTime(created), Author: shadowAuthor{Kind: "session", ID: "01a2a77e-0000-7000-8000-000000000099"}, Body: body}
}

func shadowObjects(t *testing.T, part shadowWorldPart, commit, base string) map[string][]byte {
	t.Helper()
	exit := 0
	if part.read.Exit != nil {
		exit = *part.read.Exit
	}
	if part.bepExit != nil {
		exit = *part.bepExit
	}
	files := map[string][]byte{"bep.json": bepLinesWith(t, part.read.BEP, bepShape{exit: exit, runs: part.runs, partial: !part.read.BEP.Complete})}
	if part.read.Exit != nil {
		files["group.exit"] = fmt.Appendf(nil, "%d 0\n", *part.read.Exit)
	}
	spec := map[string]any{"commit": commit, "base": base, "base_files": part.read.BaseFiles}
	maps.Copy(spec, part.spec)
	files["part.json"] = mustJSON(t, spec)
	for label, cases := range part.read.TestXML {
		files[testLogDir(label)+"test.xml"] = junitXML(cases)
	}
	if part.targets != nil {
		file := mergebot.FailedTargetsFile{Version: mergebot.FailedTargetsVersion, Complete: true, GlobalNames: []string{}, GlobalSuffixes: []string{}, GlobalDirs: []string{},
			Packages: []string{}, BazelOptions: []string{"--config=ci"}}
		for _, target := range part.targets {
			file.Targets = append(file.Targets, mergebot.FailedTarget{Label: target.Label, Status: target.Status, Inputs: []string{}, Class: "sh_test", Records: target.Records})
		}
		if part.file != nil {
			part.file(&file)
		}
		files[mergebot.FailedTargetsName] = mustJSON(t, file)
	}
	return files
}

// shadowArchive is a train part's artifacts.tar.gz, with members under ./ as the runner writes it:
// ordinary/bep.json, where a test with logs has one test result for each of them, whose
// testActionOutput names that log, and each log at the member the runner keeps it as,
// ordinary/testlogs/<the path below testlogs/>.
func shadowArchive(t *testing.T, train shadowWorldTrain) []byte {
	t.Helper()
	var buf bytes.Buffer
	zipped := gzip.NewWriter(&buf)
	archive := tar.NewWriter(zipped)
	add := func(name string, body []byte) {
		if err := archive.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := archive.Write(body); err != nil {
			t.Fatal(err)
		}
	}
	var events []byte
	exit := trainExit(train.bep)
	if train.exit != nil {
		exit = *train.exit
	}
	if train.bepExit != nil {
		exit = *train.bepExit
	}
	runs := map[string]int{}
	for label, logs := range train.logs {
		runs[label] = len(logs)
	}
	maps.Copy(runs, train.runs)
	for line := range bytes.Lines(bepLinesWith(t, train.bep, bepShape{exit: exit, runs: runs, workspace: train.workspace, partial: !train.bep.Complete})) {
		var event map[string]any
		if err := json.Unmarshal(line, &event); err != nil {
			t.Fatal(err)
		}
		if id, ok := event["id"].(map[string]any)["testResult"].(map[string]any); ok {
			label := id["label"].(string)
			if logs := train.logs[label]; logs != nil {
				for _, log := range logs {
					result := map[string]any{
						"id": map[string]any{"testResult": map[string]any{"label": label, "run": log.run, "shard": log.shard, "attempt": log.attempt, "configuration": map[string]any{"id": "k8"}}},
						"testResult": map[string]any{"status": log.status, "testActionOutput": []any{
							map[string]any{"name": "test.log", "uri": "file:///execroot/_main/bazel-out/k8-fastbuild/" + testLogDir(label) + log.path},
						}},
					}
					events = append(append(events, mustJSON(t, result)...), '\n')
				}
				continue
			}
		}
		events = append(append(events, mustJSON(t, event)...), '\n')
	}
	add("./ordinary/bep.json", events)
	for _, label := range slices.Sorted(maps.Keys(train.logs)) {
		for _, log := range train.logs[label] {
			if !log.missing {
				add("./ordinary/"+testLogDir(label)+log.path, []byte(log.text+"\n"))
			}
		}
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	if err := zipped.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func servedComment(c shadowComment) map[string]any {
	author := map[string]any{"kind": c.Author.Kind, "id": c.Author.ID}
	if c.Author.Proven {
		author["proven"] = true
	}
	return map[string]any{"id": c.ID, "issue_key": c.IssueKey, "artifact_id": nil, "author": author, "body": c.Body, "anchor": nil,
		"resolved": false, "edited_at": c.EditedAt, "deleted_at": c.DeletedAt, "created_at": c.CreatedAt, "mentions": []any{}}
}

// servedPush is a push as Dispatch's staging route serves it, written key by key so that a change
// to the checker's own types does not change what Dispatch serves.
func servedPush(p buildPush) map[string]any {
	push := map[string]any{"n": p.N, "ref": p.Ref, "intended_at": p.IntendedAt}
	if p.Reason != "" {
		push["reason"] = p.Reason
	}
	if p.SentAt != nil {
		push["sent_at"] = *p.SentAt
	}
	if len(p.Named) > 0 {
		push["named"] = p.Named
	}
	if p.NamedOf != 0 {
		push["named_of"] = p.NamedOf
	}
	if p.Build == nil {
		return push
	}
	jobs := []map[string]any{}
	for _, j := range p.Build.Jobs {
		objects := []map[string]any{}
		for _, o := range j.Objects {
			objects = append(objects, map[string]any{"name": o.Name, "generation": o.Generation, "size": o.Size, "sha256": o.SHA256})
		}
		job := map[string]any{"name": j.Name, "role": j.Role, "part": j.Part, "manager_uid": j.ManagerUID, "end": j.End, "objects": objects}
		if j.Run != "" {
			job["run"] = j.Run
		}
		if j.GroupExit != "" {
			job["group_exit"] = j.GroupExit
		}
		jobs = append(jobs, job)
	}
	var result any
	if r := p.Build.Result; r != nil {
		served := map[string]any{"outcome": r.Outcome}
		if r.Reason != "" {
			served["reason"] = r.Reason
		}
		if r.RecordedAt != nil {
			served["recorded_at"] = *r.RecordedAt
		}
		result = served
	}
	push["build"] = map[string]any{"jobs": jobs, "result": result}
	return push
}

type shadowServed struct {
	client  *apiClient
	stub    *stubRunner
	queries string
	mu      sync.Mutex
	reads   []string
}

// serve gives the world's evidence through stand-ins for Dispatch, GitHub, the audit log, the
// objects, git and the query files. Each object of a Job takes the size and digest of its bytes.
func (w *shadowWorld) serve(t *testing.T) *shadowServed {
	t.Helper()
	staged := map[string]string{"go.mod": "module legion-staged\n", "MODULE.bazel": "module(name = \"legion-staged\")\n"}
	s := &shadowServed{stub: &stubRunner{objects: map[string][]byte{}, failOn: w.failOn, blobs: map[string]map[string]string{
		shadowBaseCommit: stubBaseFiles, sha("9f9f"): stubBaseFiles, shadowGroupCommit: staged, shadowPlantedCommit: staged,
	}}, queries: filepath.Join(t.TempDir(), "queries")}
	if err := os.Mkdir(s.queries, 0o700); err != nil {
		t.Fatal(err)
	}
	for commit, query := range w.queries {
		scratch := t.TempDir()
		count := len(query)
		if n, ok := w.queryCounts[commit]; ok {
			count = n
		}
		run := writeQueryRun(t, scratch, &queryRun{Commit: commit, Exit: new(int), Targets: new(count)})
		for from, to := range map[string]string{writeQueryFile(t, scratch, query): commit + ".jsonl", run: commit + ".json"} {
			if err := os.Rename(from, filepath.Join(s.queries, to)); err != nil {
				t.Fatal(err)
			}
		}
	}
	generation := int64(1000)
	serveJobs := func(jobs []buildJob, commit, base string) {
		for i := range jobs {
			part, ok := w.parts[jobs[i].Name]
			if !ok {
				continue
			}
			files := shadowObjects(t, part, commit, base)
			jobs[i].Objects = []buildObject{}
			for _, name := range slices.Sorted(maps.Keys(files)) {
				generation++
				sum := sha256.Sum256(files[name])
				o := buildObject{Name: name, Generation: generation, Size: int64(len(files[name])), SHA256: hex.EncodeToString(sum[:])}
				jobs[i].Objects = append(jobs[i].Objects, o)
				s.stub.objects[stubObjects+jobs[i].Run+"/"+name+"#"+strconv.FormatInt(generation, 10)] = files[name]
			}
		}
	}
	var audit []buildAuditCreate
	for i := range w.stagings {
		staging := &w.stagings[i]
		for _, p := range staging.Pushes {
			if p.Build == nil {
				continue
			}
			serveJobs(p.Build.Jobs, staging.SHA, staging.BaseSHA)
			for _, job := range p.Build.Jobs {
				audit = append(audit, buildAuditCreate{Job: job.Name, UID: job.ManagerUID, Principal: cmp.Or(w.principals[job.Name], shadowPrincipal),
					Timestamp: staging.StartedAt.Add(30 * time.Second)})
			}
		}
		for _, run := range staging.MainRuns {
			serveJobs(run.Build.Jobs, run.Commit, sha("9f9f"))
		}
	}
	s.stub.audit = auditEntries(audit)
	for _, train := range w.train {
		archive := shadowArchive(t, train)
		sum := sha256.Sum256(archive)
		exit := trainExit(train.bep)
		if train.exit != nil {
			exit = *train.exit
		}
		s.stub.objects[train.archive] = archive
		s.stub.objects[train.url] = mustJSON(t, map[string]any{
			"runner": map[string]any{"version": "1"},
			"test_run": map[string]any{"commit": train.commit, "base_sha": shadowBaseCommit, "base_rule": "merge-base", "labels": train.labels,
				"flags": []string{"--build_metadata=COMMIT_SHA=" + train.commit}, "exit": exit,
				"evidence": map[string]any{"object": train.archive, "sha256": hex.EncodeToString(sum[:])}, "job": map[string]any{"name": "train-1", "namespace": "train"}},
		})
	}
	stagings := mustJSON(t, w.stagings)
	var served []map[string]json.RawMessage
	if err := json.Unmarshal(stagings, &served); err != nil {
		t.Fatal(err)
	}
	for i, staging := range w.stagings {
		if w.noTester[staging.ID] {
			delete(served[i], "tester")
		}
		if len(staging.Pushes) > 0 {
			pushes := []map[string]any{}
			for _, p := range staging.Pushes {
				pushes = append(pushes, servedPush(p))
			}
			served[i]["pushes"] = mustJSON(t, pushes)
		}
	}
	server := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		rw.Header().Set("Content-Type", "application/json")
		s.mu.Lock()
		s.reads = append(s.reads, r.URL.Path+"?"+r.URL.RawQuery)
		s.mu.Unlock()
		if w.answer != nil && w.answer(rw, r) {
			return
		}
		q := r.URL.Query()
		day := q.Get("day")
		encode := func(v any) { _ = json.NewEncoder(rw).Encode(v) }
		switch path := r.URL.Path; {
		case strings.HasPrefix(path, "/api/v2/merge-bot/") && q.Get("repo") != "acme/widgets":
			t.Errorf("read of another repository: %s", r.URL)
			http.NotFound(rw, r)
		case path == "/api/v2/merge-bot/staging":
			listed := []map[string]json.RawMessage{}
			for i, staging := range w.stagings {
				at := &staging.StartedAt
				if q.Get("by") == "ended" {
					at = staging.EndedAt
				}
				if at != nil && at.UTC().Format(time.DateOnly) == day {
					listed = append(listed, served[i])
				}
			}
			encode(map[string]any{"stagings": listed})
		case path == "/api/v2/merge-bot/groups":
			listed := []map[string]any{}
			for _, g := range w.groups {
				if g.PassAt.Format(time.DateOnly) != day {
					continue
				}
				group := map[string]any{"id": g.ID, "pass_at": g.PassAt, "judgement": 7, "base_sha": shadowBaseCommit, "members": g.Members, "left_out": g.LeftOut, "waits": nil}
				if size, ok := w.groupSizes[g.ID]; ok {
					group["size"] = size
				}
				if g.Mode != "" {
					group["mode"] = g.Mode
				}
				listed = append(listed, group)
			}
			encode(map[string]any{"groups": listed})
		case path == "/api/v2/merge-bot/journal":
			entries := []dispatchJournalEntry{}
			for _, e := range w.journal {
				if e.IntendedAt.UTC().Format(time.DateOnly) == day {
					entries = append(entries, e)
				}
			}
			encode(map[string]any{"entries": entries})
		case path == "/api/v2/merge-bot/target-reports":
			batches := w.reports[q.Get("commit")]
			if batches == nil {
				batches = []targetReportBatch{}
			}
			encode(map[string]any{"batches": batches})
		case path == "/repos/acme/widgets/actions/runs" && q.Has("branch"):
			listed := []map[string]any{}
			for _, run := range w.refRuns[q.Get("branch")] {
				listed = append(listed, map[string]any{"id": run.ID, "path": run.Path, "head_branch": q.Get("branch")})
			}
			encode(map[string]any{"total_count": len(listed), "workflow_runs": listed})
		case path == "/repos/acme/widgets/actions/runs" && q.Has("created"):
			encode(map[string]any{"total_count": len(w.window), "workflow_runs": w.window})
		case strings.HasPrefix(path, "/repos/acme/widgets/commits/") && strings.HasSuffix(path, "/check-runs") && q.Get("check_name") == "merge-bot":
			head := strings.TrimSuffix(strings.TrimPrefix(path, "/repos/acme/widgets/commits/"), "/check-runs")
			runs := w.checks[head]
			if runs == nil {
				runs = []shadowCheckRun{}
			}
			// Without filter=all, GitHub gives only the latest run of each name.
			if q.Get("filter") != "all" && len(runs) > 1 {
				latest := runs[0]
				for _, run := range runs[1:] {
					if run.StartedAt.After(latest.StartedAt) {
						latest = run
					}
				}
				runs = []shadowCheckRun{latest}
			}
			encode(map[string]any{"total_count": len(runs), "check_runs": runs})
		case strings.HasPrefix(path, "/repos/acme/widgets/commits/") && !strings.Contains(strings.TrimPrefix(path, "/repos/acme/widgets/commits/"), "/"):
			commit := strings.TrimPrefix(path, "/repos/acme/widgets/commits/")
			date, ok := w.baseDates[commit]
			if !ok {
				http.Error(rw, `{"message":"Not Found"}`, http.StatusNotFound)
				return
			}
			encode(map[string]any{"sha": commit, "commit": map[string]any{"committer": map[string]any{"date": date}}})
		case path == "/api/v2/issues/INFRA-7964/comments" && q.Get("limit") == "200":
			offset, err := strconv.Atoi(q.Get("offset"))
			if err != nil || offset < 0 {
				http.Error(rw, "bad offset", http.StatusBadRequest)
				return
			}
			items := []any{}
			for _, c := range w.comments[min(offset, len(w.comments)):min(offset+200, len(w.comments))] {
				items = append(items, servedComment(c))
			}
			encode(map[string]any{"items": items, "total": len(w.comments), "limit": 200, "offset": offset})
		default:
			t.Errorf("unexpected read %s", r.URL)
			http.NotFound(rw, r)
		}
	}))
	t.Cleanup(server.Close)
	s.client = &apiClient{http: server.Client(), clock: clocktest.New(shadowReadAt), github: server.URL, dispatch: server.URL}
	return s
}

func (w *shadowWorld) args(queries string) []string {
	args := []string{"build-shadow", "--repo", "acme/widgets", "--group", w.group, "--planted", w.planted,
		"--objects", stubObjects, "--query-dir", queries, "--cluster", "build-cluster", "--project", "build-project", "--namespace", "builds-ns", "--principal", shadowPrincipal}
	urls := []string{}
	for _, train := range w.train {
		if !slices.Contains(urls, train.url) {
			urls = append(urls, train.url)
		}
	}
	for _, url := range urls {
		args = append(args, "--train-run", url)
	}
	return args
}

// live runs build-shadow live against the world's stand-ins, recording what it read, and gives
// the exit, the output and the recording.
func (w *shadowWorld) live(t *testing.T, extra ...string) (code int, text, record string, served *shadowServed) {
	t.Helper()
	served = w.serve(t)
	record = filepath.Join(t.TempDir(), "record.json")
	var stdout, stderr bytes.Buffer
	args := append(append(w.args(served.queries), "--record", record), extra...)
	code = run(withLiveStandIns(t.Context(), served.client, served.stub.run), args, &stdout, &stderr)
	return code, stdout.String() + stderr.String(), record, served
}

// checkShadowWorld runs the world live and then from --from-file of its recording: both give the
// exit and the output tc names, and the same exit and output as each other.
func checkShadowWorld(t *testing.T, w *shadowWorld, tc fixtureCase, several severalLines) string {
	t.Helper()
	code, text, record, _ := w.live(t)
	checkResult(t, tc, code, text)
	checkVerdictLines(t, tc, text, several)
	var stdout, stderr bytes.Buffer
	replayed := run(t.Context(), []string{"build-shadow", "--from-file", record}, &stdout, &stderr)
	if replay := stdout.String() + stderr.String(); replayed != code || replay != text {
		t.Errorf("the replay of the recording exits %d with\n%s\nwhere the live run exited %d with\n%s", replayed, replay, code, text)
	}
	return text
}
