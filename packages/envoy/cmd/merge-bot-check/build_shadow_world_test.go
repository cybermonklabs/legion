package main

import (
	"archive/tar"
	"bytes"
	"cmp"
	"compress/gzip"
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

// shadowWorldPart is one part's objects. share is the share its part.json names (nil names none,
// as an older part.json); an empty part ran no Bazel and stores a bep.json of 0 bytes.
type shadowWorldPart struct {
	read    buildPartRead
	targets []shadowFailedTarget
	bepExit *int
	runs    map[string]int
	extra   []string
	spec    map[string]any
	file    func(*mergebot.FailedTargetsFile)
	share   []string
	empty   bool
}

type shadowWorldTrain struct {
	url, archive, commit string
	labels               []string
	bep                  *bepRead
	logs                 map[string][]shadowTrainLog
	exit                 *int
	bepExit              *int
	runs                 map[string]int
	workspace            string
	extra                []string
	noEvidence           bool
}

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
	stagings    []shadowStaging
	groups      []shadowGroup
	groupSizes  map[string]int
	journal     []dispatchJournalEntry
	checks      map[string][]shadowCheckRun
	refRuns     map[string][]workflowRun
	window      []shadowWindowRun
	parts       map[string]shadowWorldPart
	reports     map[string][]targetReportBatch
	principals  map[string]string
	train       []shadowWorldTrain
	comments    []shadowComment
	queries     map[string][]queryTarget
	queryCounts map[string]int
	noTester    map[string]bool
	baseDates   map[string]time.Time
	failOn      string
	answer      func(w http.ResponseWriter, r *http.Request) bool
	group       string
	planted     string
	// moreTests are tests beside shadowTests at the group staging's commit (addTests).
	moreTests []string
	// extra holds flags the live run takes after the world's own, such as the staging ids.
	extra []string
}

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

func (w *shadowWorld) firstRunB(n int) {
	w.push(shadowGroupStaging, n, "first", nil, 0, map[string]string{shadowA: "FAILED", shadowB: "FAILED"}, map[string][]string{shadowA: {"new-a"}, shadowB: {"base-b"}})
}

func (w *shadowWorld) secondRunB(n, namedOf int) {
	w.push(shadowGroupStaging, n, "second_run", []string{shadowA}, namedOf, map[string]string{shadowA: "FAILED"}, map[string][]string{shadowA: {"new-a"}})
}

func newShadowWorldC(t *testing.T) *shadowWorld {
	t.Helper()
	w := newShadowWorldB(t)
	w.resetMainRuns()
	w.mainRun(1, nil, nil)
	w.resetPushes(shadowGroupStaging)
	w.firstRunB(1)
	w.push(shadowGroupStaging, 2, "second_run", []string{shadowA, shadowB}, 1, map[string]string{shadowA: "FAILED", shadowB: "FAILED"}, map[string][]string{shadowA: {"new-a"}, shadowB: {"base-b"}})
	return w
}

func newShadowWorldF4(t *testing.T) *shadowWorld {
	t.Helper()
	w := newShadowWorldB(t)
	w.resetPushes(shadowGroupStaging)
	both := map[string]string{shadowA: "FAILED", shadowB: "FAILED"}
	records := map[string][]string{shadowA: {"new-a"}, shadowB: {"new-b"}}
	w.push(shadowGroupStaging, 1, "first", nil, 0, both, records)
	w.push(shadowGroupStaging, 2, "second_run", []string{shadowA, shadowB}, 1, both, records)
	return w
}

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

// shadowNativeParts is the number of native parts the bot starts for each push, a second run too,
// whatever the number of targets: a part whose share holds no target runs no Bazel.
const shadowNativeParts = 4

// runParts gives each part the tests of its package (//a and //b in part 1, //c in part 2). With
// every, the run holds each of the bot's native parts, and a part with no test is empty; without
// it, the run holds only the parts that test something.
func (w *shadowWorld) runParts(prefix, commit, base string, labels []string, results map[string]string, records map[string][]string, every bool) (jobs []buildJob, outcome string, reports []targetReport) {
	byPart := map[int][]string{}
	for _, label := range labels {
		byPart[shadowPartOf(label)] = append(byPart[shadowPartOf(label)], label)
	}
	numbers := slices.Sorted(maps.Keys(byPart))
	if every {
		numbers = nil
		for part := range shadowNativeParts {
			numbers = append(numbers, part+1)
		}
	}
	outcome = "passed"
	for _, part := range numbers {
		if len(byPart[part]) == 0 {
			jobs = append(jobs, w.idlePart(prefix, part))
			continue
		}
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
			cases := []testCase{{Name: shadowCaseName(label), Status: strings.NewReplacer("FLAKY", "PASSED", "TIMEOUT", "FAILED").Replace(status)}}
			read.TestXML[label] = cases
			reports = append(reports, targetReport{Target: label, Result: status, Cases: cases})
			if status != "PASSED" {
				exit, outcome = 3, "failed"
				failed = append(failed, shadowFailedTarget{Label: label, Status: status, Records: records[label]})
			}
		}
		share := slices.Clone(byPart[part])
		if part == 1 && len(labels) >= len(shadowTests) && slices.Equal(labels[:len(shadowTests)], shadowTests) {
			read.BEP.Built = append(read.BEP.Built, "//a:lib")
			share = append(share, "//a:lib")
		}
		slices.Sort(read.BEP.Built)
		slices.Sort(share)
		read.Exit = &exit
		w.parts[name] = shadowWorldPart{read: read, targets: failed, share: share}
		jobs = append(jobs, buildJob{Name: name, Run: "rk-" + name, Role: "part", Part: part, ManagerUID: "uid-" + name, End: "complete", GroupExit: strconv.Itoa(exit), Objects: []buildObject{}})
	}
	return jobs, outcome, reports
}

// idlePart is a part whose share holds no target, as part.sh runs it: no Bazel, exit 4 and a
// bep.json of 0 bytes.
func (w *shadowWorld) idlePart(prefix string, part int) buildJob {
	name := fmt.Sprintf("%s-p%d", prefix, part)
	w.parts[name] = shadowWorldPart{read: buildPartRead{Job: name, Exit: new(4), BaseFiles: shadowBaseFiles(), BEP: &bepRead{}}, share: []string{}, empty: true}
	return buildJob{Name: name, Run: "rk-" + name, Role: "part", Part: part, ManagerUID: "uid-" + name, End: "complete", GroupExit: "4", Objects: []buildObject{}}
}

func (w *shadowWorld) push(id string, n int, reason string, named []string, namedOf int, results map[string]string, records map[string][]string) {
	s := w.staging(id)
	labels := named
	if len(named) == 0 {
		labels = shadowTests
		if id == shadowGroupStaging {
			labels = append(slices.Clone(shadowTests), w.moreTests...)
		}
	}
	prefix := fmt.Sprintf("mbb-%s-%d", id[len(id)-4:], n)
	plan := buildJob{Name: prefix + "-plan", Run: "rk-" + prefix + "-plan", Role: "plan", ManagerUID: "uid-" + prefix + "-plan", End: "complete", Objects: []buildObject{}}
	parts, outcome, reports := w.runParts(prefix, s.SHA, s.BaseSHA, labels, results, records, true)
	intended := s.StartedAt.Add(time.Duration(n) * time.Minute)
	recorded := intended.Add(10 * time.Minute)
	s.Pushes = append(s.Pushes, buildPush{N: n, Ref: fmt.Sprintf("checks/staged-build/%s/%d", id, n), Reason: reason, IntendedAt: intended, SentAt: &intended,
		Build: &buildService{Jobs: append([]buildJob{plan}, parts...), Result: &buildResult{Outcome: outcome, RecordedAt: &recorded}}, Named: named, NamedOf: pushNamedOf(namedOf)})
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

func pushNamedOf(n int) *int {
	if n == 0 {
		return nil
	}
	return &n
}

// withFile sets the edit of a part's failed-targets.json.
func (w *shadowWorld) withFile(job string, file func(*mergebot.FailedTargetsFile)) {
	part, ok := w.parts[job]
	if !ok {
		panic("no part " + job)
	}
	part.file = file
	w.parts[job] = part
}

// leaveOut is a failed-targets.json edit that drops the entry of label.
func leaveOut(label string) func(*mergebot.FailedTargetsFile) {
	return func(f *mergebot.FailedTargetsFile) {
		f.Targets = slices.DeleteFunc(f.Targets, func(t mergebot.FailedTarget) bool { return t.Label == label })
	}
}

// buildFailedEvent is the BEP event of a target whose build failed: Bazel completes it without
// success and without an aborted field.
func buildFailedEvent(label string) string {
	return fmt.Sprintf(`{"id":{"targetCompleted":{"label":%q,"configuration":{"id":"k8"}}},"completed":{"success":false,"failureDetail":{"message":"%s failed to build"}}}`,
		label, label)
}

// buildOnlyPart moves //a:lib out of part 1 into part 3, which then builds it and tests nothing.
func (w *shadowWorld) buildOnlyPart(id string, n int) {
	s := w.staging(id)
	prefix := fmt.Sprintf("mbb-%s-%d", id[len(id)-4:], n)
	first := w.parts[prefix+"-p1"]
	bep := *first.read.BEP
	bep.Built = slices.DeleteFunc(slices.Clone(bep.Built), func(label string) bool { return label == "//a:lib" })
	first.read.BEP = &bep
	first.share = slices.DeleteFunc(slices.Clone(first.share), func(label string) bool { return label == "//a:lib" })
	w.parts[prefix+"-p1"] = first
	name, exit := prefix+"-p3", 4
	w.parts[name] = shadowWorldPart{read: buildPartRead{Job: name, Exit: &exit, BaseFiles: shadowBaseFiles(), TestXML: map[string][]testCase{}, BEP: &bepRead{
		Complete: true, Command: "test", Commit: s.SHA, Base: s.BaseSHA, Options: maps.Clone(bep.Options),
		Built: []string{"//a:lib"}, Failed: map[string]string{}, Tests: map[string]bepTest{},
	}}, share: []string{"//a:lib"}}
}

// shadowRetryStaging is a second staging at the planted commit: one commit can have more than one
// staging.
const shadowRetryStaging = "01a2a77e-4300-7000-8000-00000000000f"

// plantedRetry adds shadowRetryStaging, which staged the planted group's pull requests at the
// planted commit before the planted group and passed, with target reports of its own there.
func (w *shadowWorld) plantedRetry() {
	s := *w.staging(shadowPlantedStaging)
	ended := shadowTime("2026-12-24T09:00:00Z")
	s.ID, s.GroupID, s.StartedAt, s.EndedAt = shadowRetryStaging, "e05a272a-0909-5a1f-8bbb-000000000003", shadowTime("2026-12-24T08:00:00Z"), &ended
	s.Verdict, s.Left, s.Pushes = "passed", []dispatchStagingLeft{}, nil
	w.stagings = append(w.stagings, s)
	w.push(shadowRetryStaging, 1, "first", nil, 0, nil, nil)
}

func (w *shadowWorld) noResult(id string, n int, reason string, named []string, namedOf int) {
	s := w.staging(id)
	name := fmt.Sprintf("mbb-%s-%d-plan", id[len(id)-4:], n)
	intended := s.StartedAt.Add(time.Duration(n) * time.Minute)
	recorded := intended.Add(10 * time.Minute)
	s.Pushes = append(s.Pushes, buildPush{N: n, Ref: fmt.Sprintf("checks/staged-build/%s/%d", id, n), Reason: reason, IntendedAt: intended, SentAt: &intended,
		Build: &buildService{Jobs: []buildJob{{Name: name, Run: "rk-" + name, Role: "plan", ManagerUID: "uid-" + name, End: "lost", Objects: []buildObject{}}},
			Result: &buildResult{Outcome: "none", Reason: "lost", RecordedAt: &recorded}}, Named: named, NamedOf: pushNamedOf(namedOf)})
}

func (w *shadowWorld) mainRun(k int, results map[string]string, records map[string][]string) {
	s := w.staging(shadowLandStaging)
	jobs, outcome, _ := w.runParts(fmt.Sprintf("mbm-0000-%d", k), shadowBaseCommit, sha("9f9f"), shadowTests, results, records, false)
	intended := shadowTime("2026-12-23T09:40:00Z").Add(time.Duration(k) * time.Minute)
	recorded := intended.Add(10 * time.Minute)
	s.MainRuns = append(s.MainRuns, buildMainRead{Commit: shadowBaseCommit, IntendedAt: &intended, Build: &buildService{Jobs: jobs, Result: &buildResult{Outcome: outcome, RecordedAt: &recorded}}})
}

type shadowTrainLog struct {
	path, text, status  string
	run, shard, attempt int
	missing             bool
}

func failedLog(text string) shadowTrainLog {
	return shadowTrainLog{path: "test.log", text: text, status: "FAILED", run: 1, shard: 1, attempt: 1}
}

func (w *shadowWorld) trainRun(results map[string]string, logs map[string]string) {
	w.train = nil
	for n, labels := range [][]string{append([]string{shadowA, shadowB}, w.moreTests...), {shadowC}} {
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

// addTests adds tests to the group staging's commit: its list of //... holds them, and its pushes
// that name no target and the train's first part test them.
func (w *shadowWorld) addTests(labels []string) {
	w.moreTests = slices.Clone(labels)
	query := slices.Clone(shadowQuery)
	for _, label := range labels {
		query = append(query, queryTarget{Label: label, Class: "sh_test", Tags: []string{}})
	}
	w.queries[shadowGroupCommit] = query
}

// longTestLabels gives n test labels of 197 characters, drawn from a hash so that gzip shrinks
// them little: their names fill the bot's command as the names of a large target set would.
func longTestLabels(n int) []string {
	const alphabet = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
	labels := make([]string, n)
	for i := range labels {
		var name []byte
		for k := 0; len(name) < 180; k++ {
			sum := sha256.Sum256(fmt.Appendf(nil, "%d/%d", i, k))
			for _, b := range sum {
				name = append(name, alphabet[int(b)%len(alphabet)])
			}
		}
		labels[i] = fmt.Sprintf("//big:t%04d_%s_test", i, name[:180])
	}
	return labels
}

// newShadowWorldLong is world B with n more tests of long names at the group staging's commit,
// each of which fails in the first run and passes in the train: the target set holds //a:a_test
// and them. Each case adds its own second run.
func newShadowWorldLong(t *testing.T, n int) *shadowWorld {
	t.Helper()
	w := newShadowWorldB(t)
	long := longTestLabels(n)
	w.addTests(long)
	w.resetPushes(shadowGroupStaging)
	results := map[string]string{shadowA: "FAILED", shadowB: "FAILED"}
	records := map[string][]string{shadowA: {"new-a"}, shadowB: {"base-b"}}
	for _, label := range long {
		results[label], records[label] = "FAILED", []string{"new-" + label[len("//big:"):len("//big:t0000")]}
	}
	w.push(shadowGroupStaging, 1, "first", nil, 0, results, records)
	w.trainRun(map[string]string{shadowA: "FAILED", shadowB: "FAILED"}, map[string]string{shadowA: "new-a", shadowB: "base-b"})
	return w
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
	files := map[string][]byte{"bep.json": {}}
	if !part.empty {
		files["bep.json"] = bepLinesWith(t, part.read.BEP, bepShape{exit: exit, runs: part.runs, partial: !part.read.BEP.Complete, extra: part.extra})
	}
	if part.read.Exit != nil {
		files["group.exit"] = fmt.Appendf(nil, "%d 0\n", *part.read.Exit)
	}
	spec := map[string]any{"commit": commit, "base": base, "base_files": part.read.BaseFiles}
	if part.share != nil {
		spec["share"] = part.share
	}
	maps.Copy(spec, part.spec)
	files["part.json"] = mustJSON(t, spec)
	for label, cases := range part.read.TestXML {
		files[testLogDir(label)+"test.xml"] = junitXML(cases)
	}
	if part.targets != nil {
		file := mergebot.FailedTargetsFile{Version: mergebot.FailedTargetsVersion, Complete: true, GlobalNames: []string{"MODULE.bazel"}, GlobalSuffixes: []string{},
			GlobalDirs: []string{}, Packages: []string{"a", "b", "c"}, BazelOptions: []string{"--config=ci"}}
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
	for line := range bytes.Lines(bepLinesWith(t, train.bep, bepShape{exit: exit, runs: runs, workspace: train.workspace, partial: !train.bep.Complete, extra: train.extra})) {
		var event map[string]any
		if err := json.Unmarshal(line, &event); err != nil {
			t.Fatal(err)
		}
		if id, ok := event["id"].(map[string]any)["testResult"].(map[string]any); ok && id["configuration"].(map[string]any)["id"] == "k8" {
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
	if p.NamedOf != nil {
		push["named_of"] = *p.NamedOf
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
	// Each complete plan Job stores the planner's plan.json, whose dropped targets the check reads
	// (checkCoverage): the world's plans drop none.
	plan := []byte(`{"targets_sha256":"` + strings.Repeat("0", 64) + `","dropped":[]}`)
	serveJobs := func(jobs []buildJob, commit, base string) {
		for i := range jobs {
			var files map[string][]byte
			if part, ok := w.parts[jobs[i].Name]; ok {
				files = shadowObjects(t, part, commit, base)
			} else if jobs[i].Role == "plan" && jobs[i].End == "complete" {
				files = map[string][]byte{"plan.json": plan}
			} else {
				continue
			}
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
		evidence := map[string]any{"object": train.archive, "sha256": hex.EncodeToString(sum[:])}
		if train.noEvidence {
			evidence = nil
		}
		s.stub.objects[train.url] = mustJSON(t, map[string]any{
			"runner": map[string]any{"version": "1"},
			"test_run": map[string]any{"commit": train.commit, "base_sha": shadowBaseCommit, "base_rule": "merge-base", "labels": train.labels,
				"flags": []string{"--build_metadata=COMMIT_SHA=" + train.commit}, "exit": exit,
				"evidence": evidence, "job": map[string]any{"name": "train-1", "namespace": "train"}},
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
	return append(args, w.extra...)
}

func (w *shadowWorld) live(t *testing.T, extra ...string) (code int, text, record string, served *shadowServed) {
	t.Helper()
	served = w.serve(t)
	record = filepath.Join(t.TempDir(), "record.json")
	var stdout, stderr bytes.Buffer
	args := append(append(w.args(served.queries), "--record", record), extra...)
	code = runWith(t.Context(), args, &stdout, &stderr, served.client, served.stub.run)
	return code, stdout.String() + stderr.String(), record, served
}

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
