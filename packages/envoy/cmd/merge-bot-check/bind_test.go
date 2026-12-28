package main

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

func auditCreateRow(t *testing.T, name, uid, principal string, labelled bool) json.RawMessage {
	t.Helper()
	row := map[string]any{
		"insertId":  "ins-" + name,
		"timestamp": "2026-12-24T10:01:30Z",
		"protoPayload": map[string]any{
			"methodName":         auditJobCreate,
			"resourceName":       "batch/v1/namespaces/builds/jobs/" + name,
			"authenticationInfo": map[string]any{"principalEmail": principal},
			"status":             map[string]any{"code": 0},
		},
	}
	if labelled {
		row["labels"] = map[string]string{auditJobNameLabel: name, auditJobUIDLabel: uid}
	}
	raw, err := json.Marshal(row)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// legion#13977, Claude 8070888509: the manager's log holds about 37 unlabelled truncated creates a
// minute, from several principals. A read that takes them all makes every Job unknown, so the
// reader takes only creates BuildDeploy's labels bind, and an unattributed row makes UNKNOWN only
// a Job that has no create of its own.
func TestReadAuditCreatesTakesOnlyTheLabelBoundCreates(t *testing.T) {
	t.Parallel()
	rows := []json.RawMessage{auditCreateRow(t, "mbb-aaaa-1-k9x0qa-p1-m4z1w", "uid-p1", "build-manager@theorem-agent-infra.iam.gserviceaccount.com", true)}
	for i := range 37 {
		rows = append(rows, auditCreateRow(t, fmt.Sprintf("other-%d", i), "", fmt.Sprintf("principal-%d@example.invalid", i%4), false))
	}
	read, g := readAuditCreates("the audit read", rows, "builds")
	if len(g) > 0 {
		t.Fatalf("an unattributed row is not a gap of the read itself: %v", g)
	}
	if len(read.Creates) != 1 || read.Creates[0].Name != "mbb-aaaa-1-k9x0qa-p1-m4z1w" {
		t.Fatalf("creates %+v", read.Creates)
	}
	if read.Unattributed != 37 {
		t.Fatalf("counted %d unattributed rows, want 37", read.Unattributed)
	}
	jobs := []dispatchBuildJob{
		{Run: "mbb-aaaa-1-k9x0qa-p1", Name: "mbb-aaaa-1-k9x0qa-p1-m4z1w", ManagerUID: "uid-p1"},
		{Run: "mbb-aaaa-1-k9x0qa-p2", Name: "mbb-aaaa-1-k9x0qa-p2-m4z1x", ManagerUID: "uid-p2"},
	}
	bound, binding := bindAudit("creates", jobs, read)
	if len(bound) != 1 {
		t.Fatalf("bound %d jobs", len(bound))
	}
	if binding.whole() {
		t.Fatalf("an unattributed row leaves the bound Jobs read: %v", binding)
	}
	if len(binding.reaching("mbb-aaaa-1-k9x0qa-p1")) != 0 {
		t.Fatalf("the Job with a create of its own is read: %v", binding)
	}
	if len(binding.reaching("mbb-aaaa-1-k9x0qa-p2")) != 1 {
		t.Fatalf("the Job with no create is the one left unread: %v", binding)
	}
}

func TestBindAuditRefusesAJobWithNoCreateAtAll(t *testing.T) {
	t.Parallel()
	jobs := []dispatchBuildJob{{Run: "r1", Name: "mbb-r1-plan-q7x2k", ManagerUID: "uid-1"}}
	_, g := bindAudit("creates", jobs, auditReads{})
	if len(g) != 1 || g[0].scope != "r1" || g[0].reason != "has no create in the audit read" {
		t.Fatalf("gaps %v", g)
	}
}

func TestBindAuditRefusesTwoCreatesOfOneJob(t *testing.T) {
	t.Parallel()
	create := auditCreate{Name: "mbb-r1-plan-q7x2k", UID: "uid-1", Succeeded: true}
	_, g := bindAudit("creates", []dispatchBuildJob{{Run: "r1", Name: create.Name, ManagerUID: create.UID}}, auditReads{Creates: []auditCreate{create, create}})
	if len(g) != 1 || g[0].scope != "r1" {
		t.Fatalf("gaps %v", g)
	}
}

func TestBindAuditRequiresTheRecordedUID(t *testing.T) {
	t.Parallel()
	create := auditCreate{Name: "mbb-r1-plan-q7x2k", UID: "uid-1", Succeeded: true}
	jobs := []dispatchBuildJob{{Run: "r1", Name: create.Name}}
	read := auditReads{Creates: []auditCreate{create}}
	bound, g := bindAudit("creates", jobs, read)
	if len(bound) != 0 || len(g) != 1 || g[0].scope != "r1" || !strings.Contains(g[0].reason, "UID") {
		t.Fatalf("bound %v, gaps %v; want an unread Job without a recorded UID", bound, g)
	}
	jobs[0].ManagerUID = create.UID
	if bound, g := bindAudit("creates", jobs, read); len(g) != 0 || bound["r1"] != create {
		t.Fatalf("bound %v, gaps %v; want the matching Job instance", bound, g)
	}
}

// legion#13983, Claude 8070751533: a failed part whose Job is not complete passed, and duplicate
// Jobs passed. A Job that is not complete recorded no evidence, and two complete Jobs for one part
// means neither of them is the part's evidence.
func TestAcceptedPartsTakesOneCompleteJobAPart(t *testing.T) {
	t.Parallel()
	part := func(number int, run, end string) dispatchBuildJob {
		return dispatchBuildJob{Run: run, Role: "part", Part: number, End: end}
	}
	for _, tc := range []struct {
		name     string
		jobs     []dispatchBuildJob
		parts    int
		accepted int
		gapAt    string
		scope    string
	}{
		{"one complete Job a part", []dispatchBuildJob{part(1, "r1", "complete"), part(2, "r2", "complete")}, 2, 2, "", ""},
		{"a part whose Job is running", []dispatchBuildJob{part(1, "r1", "complete"), part(2, "r2", "running")}, 2, 1, "parts[2]", "2"},
		{"a part whose Job is lost", []dispatchBuildJob{part(1, "r1", "complete"), part(2, "r2", "lost")}, 2, 1, "parts[2]", "2"},
		{"two complete Jobs for one part", []dispatchBuildJob{part(1, "r1", "complete"), part(1, "r1b", "complete")}, 1, 0, "parts[1]", "1"},
		{"a part with no Job", []dispatchBuildJob{part(1, "r1", "complete")}, 2, 1, "parts[2]", "2"},
		{"a plan Job is no part", []dispatchBuildJob{{Run: "plan", Role: "plan", End: "complete"}}, 1, 0, "parts[1]", "1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			accepted, g := acceptedParts("parts", tc.jobs, tc.parts)
			if len(accepted) != tc.accepted {
				t.Fatalf("accepted %d parts, want %d", len(accepted), tc.accepted)
			}
			if tc.gapAt == "" {
				if len(g) > 0 {
					t.Fatalf("gaps %v", g)
				}
				return
			}
			if !slices.Contains(g.paths(), tc.gapAt) {
				t.Fatalf("want a gap at %s, got %v", tc.gapAt, g)
			}
			if g.whole() {
				t.Fatalf("a part's gap is scoped to that part: %v", g)
			}
			if len(g.reaching(tc.scope)) == 0 {
				t.Fatalf("gap %v is not scoped to part %s", g, tc.scope)
			}
		})
	}
}

func TestAcceptedPartsRefusesAnUnreadPartCount(t *testing.T) {
	t.Parallel()
	_, g := acceptedParts("parts", []dispatchBuildJob{{Run: "r1", Role: "part", Part: 1, End: "complete"}}, 0)
	if len(g) != 1 || !g.whole() {
		t.Fatalf("a part count that was not read leaves the run unread: %v", g)
	}
}

func TestBindEvidenceNeedsTheStagingsCommit(t *testing.T) {
	t.Parallel()
	accepted := map[int]dispatchBuildJob{1: {Run: "r1", Role: "part", Part: 1, End: "complete"}}
	if g := bindEvidence("bep", accepted, 1, "r1", "sha-staging", "sha-staging"); len(g) > 0 {
		t.Fatalf("gaps %v", g)
	}
	for _, tc := range []struct {
		name, runKey, bep, staging string
	}{
		{"another run", "r2", "sha-staging", "sha-staging"},
		{"another commit", "r1", "sha-other", "sha-staging"},
		{"no commit", "r1", "", "sha-staging"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := bindEvidence("bep", accepted, 1, tc.runKey, tc.bep, tc.staging)
			if len(g) != 1 || g[0].scope != "1" {
				t.Fatalf("gaps %v", g)
			}
		})
	}
	if g := bindEvidence("bep", accepted, 2, "r1", "sha-staging", "sha-staging"); len(g) != 1 {
		t.Fatalf("evidence that names an unaccepted part proves nothing: %v", g)
	}
}

func TestBindPushActivityTakesOneEventAPush(t *testing.T) {
	t.Parallel()
	pushes := []dispatchStagingPush{{N: 1}, {N: 2}}
	events := []string{"1", "2"}
	bound, g := bindPushActivity("pushes", pushes, events, func(e string) string { return e })
	if len(bound) != 2 || len(g) > 0 {
		t.Fatalf("bound %d, gaps %v", len(bound), g)
	}
	_, none := bindPushActivity("pushes", pushes, []string{"1"}, func(e string) string { return e })
	if len(none) != 1 || none[0].scope != "2" {
		t.Fatalf("gaps %v", none)
	}
	_, two := bindPushActivity("pushes", pushes, []string{"1", "1", "2"}, func(e string) string { return e })
	if len(two) != 1 || two[0].scope != "1" {
		t.Fatalf("gaps %v", two)
	}
}

// legion#13979, Claude 8070897796: the newest run that STARTED no later than the update of main
// decides, and it passes only where it completed no later than the update and is a success. A
// newer run still in progress, or one that completed after, means no success stood.
func TestStandingRunTakesTheNewestRunThatStartedByTheUpdate(t *testing.T) {
	t.Parallel()
	update := time.Date(2026, 12, 24, 10, 30, 0, 0, time.UTC)
	at := func(minutes int) time.Time { return update.Add(time.Duration(minutes) * time.Minute) }
	completed := func(id int64, conclusion string, started, done int) judgedRun {
		end := at(done)
		return judgedRun{ID: id, Conclusion: conclusion, StartedAt: at(started), CompletedAt: &end}
	}
	for _, tc := range []struct {
		name   string
		runs   []judgedRun
		stood  bool
		newest int64
		gaps   int
	}{
		{"a success that completed before the update", []judgedRun{completed(1, "success", -20, -5)}, true, 1, 0},
		{"a newer run still in progress", []judgedRun{completed(1, "success", -20, -5), {ID: 2, StartedAt: at(-2)}}, false, 2, 0},
		{"a newer run that completed after the update", []judgedRun{completed(1, "success", -20, -5), completed(2, "success", -2, 5)}, false, 2, 0},
		{"a newer failure", []judgedRun{completed(1, "success", -20, -5), completed(2, "failure", -2, -1)}, false, 2, 0},
		{"same start time with IDs more than 32 bits apart", []judgedRun{completed(1+(1<<32), "failure", -20, -1), completed(1, "success", -20, -5)}, false, 1 + (1 << 32), 0},
		{"a run that started after the update does not decide", []judgedRun{completed(1, "success", -20, -5), completed(2, "failure", 1, 2)}, true, 1, 0},
		{"no run started by the update", []judgedRun{completed(2, "success", 1, 2)}, false, 0, 1},
		{"a conclusion with no completion time", []judgedRun{{ID: 3, Conclusion: "success", StartedAt: at(-3)}}, false, 3, 1},
		{"a run with no start time", []judgedRun{{ID: 4, Conclusion: "success"}}, false, 0, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			newest, stood, g := standingRun("checks", "head", tc.runs, update)
			if stood != tc.stood {
				t.Fatalf("stood=%v, want %v (gaps %v)", stood, tc.stood, g)
			}
			if newest.ID != tc.newest {
				t.Fatalf("newest run %d, want %d", newest.ID, tc.newest)
			}
			if len(g) != tc.gaps {
				t.Fatalf("gaps %v, want %d", g, tc.gaps)
			}
			for _, x := range g {
				if x.scope != "head" {
					t.Fatalf("gap %v is not scoped to the head", x)
				}
			}
		})
	}
}

func TestRunRowSettledNeedsAConclusionAndATime(t *testing.T) {
	t.Parallel()
	done := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	if g := (runRow{ID: 1, Status: "completed", Conclusion: "success", CompletedAt: &done}).settled(); len(g) > 0 {
		t.Fatalf("gaps %v", g)
	}
	if g := (runRow{ID: 1, Status: "in_progress"}).settled(); len(g) > 0 {
		t.Fatalf("a run still in progress is not a settled run with gaps: %v", g)
	}
	if g := (runRow{ID: 1, Status: "completed", CompletedAt: &done}).settled(); len(g) != 1 || g[0].path != "conclusion" {
		t.Fatalf("gaps %v", g)
	}
	if g := (runRow{ID: 1, Status: "completed", Conclusion: "success"}).settled(); len(g) != 1 || g[0].path != "completed_at" {
		t.Fatalf("gaps %v", g)
	}
}

func TestRulesetVersionNeedsTheStateThatDecidesThePhase(t *testing.T) {
	t.Parallel()
	whole := rulesetVersionRow{VersionID: 9, State: &rulesetStateRow{Target: "branch", Enforcement: "active", Conditions: json.RawMessage(`{}`), Rules: []json.RawMessage{}}}
	if g := whole.phaseKnown(); len(g) > 0 {
		t.Fatalf("gaps %v", g)
	}
	if g := (rulesetVersionRow{VersionID: 9}).phaseKnown(); len(g) != 1 || g[0].path != "state" {
		t.Fatalf("a version with no state decides no phase: %v", g)
	}
	noRules := whole
	noRules.State = &rulesetStateRow{Target: "branch", Enforcement: "active", Conditions: json.RawMessage(`{}`)}
	if g := noRules.phaseKnown(); len(g) != 1 || g[0].path != "state.rules" {
		t.Fatalf("gaps %v", g)
	}
}

func TestListPagesRefusesAPartialList(t *testing.T) {
	t.Parallel()
	total := func(n int) *int { return &n }
	yes := true
	for _, tc := range []struct {
		name  string
		page  listPages
		gapAt string
	}{
		{"whole", listPages{Source: "s", Key: "jobs", Rows: []json.RawMessage{[]byte(`{}`)}, Total: total(1)}, ""},
		{"no total_count", listPages{Source: "s", Key: "jobs", Rows: []json.RawMessage{[]byte(`{}`)}}, "total_count"},
		{"a short list", listPages{Source: "s", Key: "jobs", Rows: []json.RawMessage{[]byte(`{}`)}, Total: total(2)}, "total_count"},
		{"incomplete results", listPages{Source: "s", Key: "items", Rows: []json.RawMessage{[]byte(`{}`)}, Total: total(1), Incomplete: &yes}, "incomplete_results"},
		{"at the result limit", listPages{Source: "s", Key: "items", Rows: []json.RawMessage{[]byte(`{}`)}, Total: total(githubResultLimit), Limit: githubResultLimit}, "total_count"},
		{"a bare array needs no total", listPages{Source: "s", Rows: []json.RawMessage{[]byte(`{}`)}}, ""},
		{"an enumeration of nothing", listPages{Source: "s"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := tc.page.complete()
			if tc.gapAt == "" {
				if tc.page.Rows == nil {
					if len(g) != 1 || g[0].reason != "enumerated nothing" {
						t.Fatalf("an instrument that enumerated nothing says so: %v", g)
					}
					return
				}
				if len(g) > 0 {
					t.Fatalf("gaps %v", g)
				}
				return
			}
			if !slices.Contains(g.paths(), tc.gapAt) {
				t.Fatalf("want a gap at %s, got %v", tc.gapAt, g)
			}
		})
	}
}
