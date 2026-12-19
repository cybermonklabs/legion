package workflow

// Tester-written tests for INFRA-3570's v-start-once, by the independent tester of PR #9523
// (round 4). They drive the two parts of the check's run text that the plan task p-tree owns and
// that no test drove at 200ef3c7: the managing architect's todo on a triage child that waits on an
// unfinished dependency, and the single start of a child the architect set to todo. The check's
// capacity parts (a todo while capacity is full, its visible wait, and the restart after
// assignment) belong to p-admission, whose tests drive them.

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The managing architect's todo on a triage child that names an unfinished dependency records the
// child and holds it at admitted. The hold is visible: the state's `blocked` names the child and
// the issue it waits on. The waiting line's pass starts nothing while that issue is unfinished,
// however often it runs. The dependency's close starts the child, with one child-status notice
// naming the issue it waited on.
//
// Negative control (v-start-once's "bypass a dependency"): with blockers.Holds answering nothing,
// the line starts the child while its dependency is unfinished, and this test fails at its first
// pass.
func TestTesterTheArchitectsTodoOnAChildWithAnUnfinishedDependencyWaitsVisiblyThenStarts(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedHeldTree(t, pool, record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact-208", LatestVersion: 3, ApprovedVersion: new(3)})
	seedArchitectClaim(t, pool, "LEGION-208")
	seedMirror(t, pool, "LEGION-209", "triage", "LEGION-300")
	seedMirror(t, pool, "LEGION-300", "in_progress")
	engine := testEngine(config.DesignGateRootIssues, nil)

	applyMirrored(t, pool, engine, "architect-todo", intake.DispatchIssue{
		Key: "LEGION-209", ResolvedRepo: "sjawhar/legion", Seq: 2, Type: "issue.updated", Status: "todo", StatusChanged: true,
		Title: "a child that waits on LEGION-300", Parent: "LEGION-208", Rank: "V", Blockers: []string{"LEGION-300"},
		ActorSession: "session-architect", StatusBefore: "triage"})
	if got := issueRecord(t, pool, "LEGION-209"); got == nil || got.Tree != "LEGION-208" {
		t.Fatalf("LEGION-209 after its managing architect's todo = %+v, want it recorded in LEGION-208's tree", got)
	}
	for pass := 1; pass <= 2; pass++ {
		startUnblockedChildren(t, pool, engine)
		if got := phaseOf(t, pool, "LEGION-209"); got != phase.Admitted {
			t.Fatalf("pass %d: the child = %s while LEGION-300, the issue it waits on, is unfinished, want admitted", pass, got)
		}
	}
	if got := testerOutboxCount(t, pool, "supervise"); got != 0 {
		t.Fatalf("supervise rows = %d while the child waits on LEGION-300, want none", got)
	}
	if !testerBlockedOn(blockedNow(t, pool), "LEGION-209", "LEGION-300") {
		t.Fatalf("blocked = %#v, want LEGION-209 named, waiting on LEGION-300", blockedNow(t, pool))
	}

	applyMirrored(t, pool, engine, "dependency-done", intake.DispatchIssue{
		Key: "LEGION-300", ResolvedRepo: "sjawhar/legion", Seq: 2, Type: "issue.updated", Status: "done", Title: "the dependency"})
	startUnblockedChildren(t, pool, engine)
	if got := phaseOf(t, pool, "LEGION-209"); got != phase.Planning {
		t.Fatalf("the child = %s once LEGION-300 is done, want planning", got)
	}
	if testerBlockedOn(blockedNow(t, pool), "LEGION-209", "LEGION-300") {
		t.Fatalf("blocked = %#v once LEGION-300 is done, want LEGION-209 no longer named", blockedNow(t, pool))
	}
	assertPlannerStart(t, pool, "LEGION-209")
	want := "LEGION-209 starts planning under LEGION-208: every issue it waited on (LEGION-300) is done" + childStartedOwnership
	if got := childStatusNotices(t, pool); len(got) != 1 || got[0] != want {
		t.Fatalf("child-status notices = %#v, want one reading %q", got, want)
	}
}

// The managing architect's todo on a triage child with nothing to wait on starts the child once.
// The line's pass starts its branch, its own architect and its planner. A second delivery of the
// same event and two more passes of the line start none of them again.
//
// Negative control (v-start-once's "start a second worker"): with record.firstPhaseStartsNow
// offering a started child in planning as well as one at admitted, the next pass starts the
// child's branch and architect again, and this test fails at its repeat.
func TestTesterTheArchitectsTodoStartsAChildOnceHoweverOftenItIsSeen(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedHeldTree(t, pool, record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact-208", LatestVersion: 3, ApprovedVersion: new(3)})
	seedArchitectClaim(t, pool, "LEGION-208")
	seedMirror(t, pool, "LEGION-209", "triage")
	engine := testEngine(config.DesignGateRootIssues, nil)
	todo := intake.DispatchIssue{
		Key: "LEGION-209", ResolvedRepo: "sjawhar/legion", Seq: 2, Type: "issue.updated", Status: "todo", StatusChanged: true,
		Title: "a child that waits on nothing", Parent: "LEGION-208", Rank: "V", ActorSession: "session-architect", StatusBefore: "triage"}

	applyMirrored(t, pool, engine, "architect-todo", todo)
	startUnblockedChildren(t, pool, engine)
	if got := phaseOf(t, pool, "LEGION-209"); got != phase.Planning {
		t.Fatalf("the child = %s after the line's pass, want planning", got)
	}
	if got := testerOutboxCount(t, pool, "supervise"); got != 2 {
		t.Fatalf("supervise rows = %d after the start, want 2: the child's own architect and its planner", got)
	}
	if got := testerOutboxCount(t, pool, "issue_branch"); got != 1 {
		t.Fatalf("issue_branch rows = %d after the start, want 1", got)
	}
	assertPlannerStart(t, pool, "LEGION-209")
	started := testerOutboxKinds(t, pool)

	applyMirrored(t, pool, engine, "architect-todo", todo)
	startUnblockedChildren(t, pool, engine)
	startUnblockedChildren(t, pool, engine)
	if got := phaseOf(t, pool, "LEGION-209"); got != phase.Planning {
		t.Fatalf("the child = %s after a second delivery and two more passes, want planning", got)
	}
	if got := testerOutboxKinds(t, pool); !slices.Equal(got, started) {
		t.Fatalf("outbox after a second delivery of the todo and two more passes = %v, want it unchanged from the one start %v", got, started)
	}
}

// testerBlockedOn says whether blocked names issue as waiting on exactly the one key blocker.
func testerBlockedOn(blocked []record.BlockedIssue, issue, blocker string) bool {
	return slices.ContainsFunc(blocked, func(b record.BlockedIssue) bool {
		return b.Issue == issue && slices.Equal(b.BlockedBy, []string{blocker})
	})
}

// testerOutboxCount is how many outbox rows of kind the store holds.
func testerOutboxCount(t *testing.T, pool *pgxpool.Pool, kind string) int {
	t.Helper()
	var count int
	if err := pool.QueryRow(t.Context(), `select count(*) from outbox where kind = $1`, kind).Scan(&count); err != nil {
		t.Fatalf("count the %s outbox rows: %v", kind, err)
	}
	return count
}

// testerOutboxKinds is every outbox row's kind, in the order the rows were queued.
func testerOutboxKinds(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select kind from outbox order by id`)
	if err != nil {
		t.Fatalf("read the outbox kinds: %v", err)
	}
	kinds, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("collect the outbox kinds: %v", err)
	}
	return kinds
}
