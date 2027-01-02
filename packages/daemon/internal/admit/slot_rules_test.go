package admit

import (
	"context"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record/recordtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
)

func slotTree(t *testing.T, pool *pgxpool.Pool, approved bool) {
	t.Helper()
	stands, status := phase.Admitted, "in_progress"
	gate := record.DesignGate{Issue: "LEGION-1", ArtifactID: "7d1e3a5c-9b2f-4c6e-8a40-3f5d7b9e1c26", LatestVersion: 1}
	if approved {
		stands, status = phase.Accepting, "needs_review"
		gate.ApprovedVersion = new(1)
		gate.ApprovedMark = record.EventMark{Seq: 4, At: fixedNow.Add(-time.Hour)}
	}
	putIssue(t, pool, record.Issue{Key: "LEGION-1", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject,
		Title: "LEGION-1", Tree: "LEGION-1", Phase: stands, Generation: 1, Status: status, DispatchStatus: status, Rank: "A", HandedOver: true})
	seedLifecycle(t, pool, "LEGION-1")
	inTx(t, pool, func(tx pgx.Tx) {
		if err := record.NewStore().PutGate(context.Background(), tx, gate); err != nil {
			t.Fatalf("seed gate: %v", err)
		}
	})
}

func slotMember(t *testing.T, pool *pgxpool.Pool, key string, stands phase.Phase, status string) {
	t.Helper()
	parent := "LEGION-1"
	putIssue(t, pool, record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject,
		Title: key, Tree: "LEGION-1", Parent: &parent, Phase: stands, Generation: 1, Status: status, DispatchStatus: status, Rank: "B",
		LastDispatchSeq: 3})
	role := recordtest.LineRole(stands)
	if role == "" || role == claim.RoleArchitect {
		role = claim.RoleImplementer
	}
	token, err := claim.NewToken("legion", key, role)
	if err != nil {
		t.Fatalf("claim token: %v", err)
	}
	inTx(t, pool, func(tx pgx.Tx) {
		if _, err := tx.Exec(context.Background(), `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
			launch_failures, prompt_failures, prompt_retires, uncertain_streak)
			values ($1, 'legion', 'LEGION-1', $2, $3, 1, 'ses-worker', '/tmp/worker.jsonl', 'working', 0, 0, 0, 0)`, string(token), key, string(role)); err != nil {
			t.Fatalf("put claim: %v", err)
		}
	})
}

func takeSlot(t *testing.T, pool *pgxpool.Pool, key string) {
	t.Helper()
	takeSlotAt(t, pool, key, fixedNow)
}

func oweStart(t *testing.T, pool *pgxpool.Pool, tree, key string, stands phase.Phase) {
	t.Helper()
	role := recordtest.LineRole(stands)
	inTx(t, pool, func(tx pgx.Tx) {
		if err := workflow.StartOrOwe(context.Background(), tx, record.NewStore(), key, record.SuperviseRequest{Op: "start", Tree: tree,
			Role: role, Generation: 1, Phase: stands, Task: "Continue " + key + ".", Entry: 1}, fixedNow); err != nil {
			t.Fatalf("owe %s a start: %v", key, err)
		}
	})
}

func holdsSlot(t *testing.T, pool *pgxpool.Pool, key string) bool {
	t.Helper()
	for _, slot := range slots(t, pool) {
		if slot.Issue == key {
			return true
		}
	}
	return false
}

func claimStates(t *testing.T, pool *pgxpool.Pool) map[string]string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select token, state from claims`)
	if err != nil {
		t.Fatalf("list claims: %v", err)
	}
	defer rows.Close()
	states := map[string]string{}
	for rows.Next() {
		var token, state string
		if err := rows.Scan(&token, &state); err != nil {
			t.Fatalf("scan claim: %v", err)
		}
		states[token] = state
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate claims: %v", err)
	}
	return states
}

func dispatchStatuses(t *testing.T, pool *pgxpool.Pool) map[string]string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select key, status from dispatch_issues`)
	if err != nil {
		t.Fatalf("list the mirror: %v", err)
	}
	defer rows.Close()
	statuses := map[string]string{}
	for rows.Next() {
		var key, status string
		if err := rows.Scan(&key, &status); err != nil {
			t.Fatalf("scan mirror row: %v", err)
		}
		statuses[key] = status
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate the mirror: %v", err)
	}
	return statuses
}

func issuePhases(t *testing.T, pool *pgxpool.Pool) map[string]phase.Phase {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select key, phase from issues`)
	if err != nil {
		t.Fatalf("list issues: %v", err)
	}
	defer rows.Close()
	phases := map[string]phase.Phase{}
	for rows.Next() {
		var key string
		var stands phase.Phase
		if err := rows.Scan(&key, &stands); err != nil {
			t.Fatalf("scan issue: %v", err)
		}
		phases[key] = stands
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate issues: %v", err)
	}
	return phases
}

func assertRowHolders(t *testing.T, pool *pgxpool.Pool, want ...string) {
	t.Helper()
	var got []string
	for _, slot := range slots(t, pool) {
		got = append(got, slot.Issue)
	}
	slices.Sort(got)
	slices.Sort(want)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("the issues holding a row = %#v, want %#v", got, want)
	}
}

func TestSlotPerPhase(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 16)

	slotTree(t, pool, true)
	root := issue(t, pool, "LEGION-1")
	root.Phase, root.Status, root.DispatchStatus = phase.Admitted, "in_progress", "in_progress"
	putIssue(t, pool, root)
	takeSlot(t, pool, "LEGION-1")
	seedMirror(t, pool, "LEGION-1", "in_progress")
	seedMirrorChild(t, pool, "LEGION-99", "backlog", "LEGION-1")

	for _, member := range []struct {
		key    string
		stands phase.Phase
		status string
	}{
		{key: "LEGION-2", stands: phase.Planning, status: "in_progress"},
		{key: "LEGION-3", stands: phase.Implementing, status: "in_progress"},
		{key: "LEGION-4", stands: phase.Testing, status: "testing"},
		{key: "LEGION-5", stands: phase.Reviewing, status: "needs_review"},
		{key: "LEGION-6", stands: phase.Accepting, status: "needs_review"},
		{key: "LEGION-7", stands: phase.Retro, status: "retro"},
		{key: "LEGION-8", stands: phase.Merging, status: "retro"},
		{key: "LEGION-9", stands: phase.Implementing, status: "in_progress"},
	} {
		slotMember(t, pool, member.key, member.stands, member.status)
		takeSlot(t, pool, member.key)
	}
	held := issue(t, pool, "LEGION-9")
	held.Phase, held.Hold = phase.Held, &record.Hold{From: phase.Implementing}
	putIssue(t, pool, held)

	putIssue(t, pool, record.Issue{Key: "LEGION-20", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: testProject, Title: "LEGION-20", Tree: "LEGION-20", Phase: phase.Implementing, Generation: 1,
		Status: "in_progress", DispatchStatus: "in_progress", Rank: "C", HandedOver: true})
	seedLifecycle(t, pool, "LEGION-20")
	takeSlot(t, pool, "LEGION-20")

	putIssue(t, pool, record.Issue{Key: "LEGION-30", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: testProject, Title: "LEGION-30", Tree: "LEGION-30", Phase: phase.AwaitingPerson, Generation: 1,
		Status: "in_progress", DispatchStatus: "in_progress", Rank: "D", HandedOver: true,
		Awaiting: &record.Awaiting{Ask: "ask-30", Since: record.EventMark{Seq: 9}}})
	seedLifecycle(t, pool, "LEGION-30")
	takeSlot(t, pool, "LEGION-30")
	unstarted := "LEGION-30"
	putIssue(t, pool, record.Issue{Key: "LEGION-31", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: testProject, Title: "LEGION-31", Tree: "LEGION-30", Parent: &unstarted, Phase: phase.Admitted, Generation: 1,
		Status: "todo", DispatchStatus: "todo", Rank: "D1", LastDispatchSeq: 2})
	putIssue(t, pool, record.Issue{Key: "LEGION-32", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: testProject, Title: "LEGION-32", Tree: "LEGION-30", Parent: &unstarted, Phase: phase.Admitted, Generation: 2,
		Status: "todo", DispatchStatus: "todo", Rank: "D2", LastDispatchSeq: 4})
	takeSlot(t, pool, "LEGION-32")

	pass := func(stage, eventID string) {
		t.Helper()
		phases, claims, statuses := issuePhases(t, pool), claimStates(t, pool), dispatchStatuses(t, pool)

		applyFact(t, pool, admission, eventID, intake.ControllerTick{})

		for key, stood := range issuePhases(t, pool) {
			if stood != phases[key] {
				t.Fatalf("%s moved from %s to %s at %s, want the row rule to move no phase", key, phases[key], stood, stage)
			}
		}
		for token, state := range claimStates(t, pool) {
			if state != claims[token] {
				t.Fatalf("claim %s = %s at %s, was %s; want the row rule to suspend nothing", token, state, stage, claims[token])
			}
		}
		for key, status := range dispatchStatuses(t, pool) {
			if status != statuses[key] {
				t.Fatalf("the mirror row of %s = %s at %s, was %s; want the row rule to write no Dispatch status",
					key, status, stage, statuses[key])
			}
		}
	}

	pass("the first reading", "rows-per-phase")

	assertRowHolders(t, pool, "LEGION-2", "LEGION-3", "LEGION-4", "LEGION-5", "LEGION-9", "LEGION-20",
		"LEGION-30", "LEGION-32")
	if want := []record.BlockedIssue{{Issue: "LEGION-1", BlockedBy: []string{"LEGION-99"}}}; !reflect.DeepEqual(blockedNow(t, pool, admission), want) {
		t.Fatalf("blocked = %#v, want %#v: the root waits at admitted for an open Dispatch child, which is why it holds no row",
			blockedNow(t, pool, admission), want)
	}

	finished := issue(t, pool, "LEGION-5")
	finished.Phase = phase.Done
	putIssue(t, pool, finished)
	parked := issue(t, pool, "LEGION-4")
	parked.Status, parked.DispatchStatus = "backlog", "backlog"
	putIssue(t, pool, parked)
	closed := issue(t, pool, "LEGION-20")
	lingers := fixedNow.Add(time.Hour)
	closed.Phase, closed.Status, closed.DispatchStatus, closed.LingerUntil = phase.Done, "done", "done", &lingers
	putIssue(t, pool, closed)

	pass("the second reading", "rows-after-the-three-deletions")

	assertRowHolders(t, pool, "LEGION-2", "LEGION-3", "LEGION-9", "LEGION-30", "LEGION-32")

	t.Run("a re-entered child keeps its row and an unstarted child at admitted holds none", func(t *testing.T) {
		reentered, never := holdsSlot(t, pool, "LEGION-32"), holdsSlot(t, pool, "LEGION-31")
		if !reentered || never {
			t.Fatalf("after both readings LEGION-32 holds a row = %t and LEGION-31 holds one = %t, want true and false: both children stand at admitted in todo under the same root's wait, and the row says which of them the daemon has started",
				reentered, never)
		}
	})
}

func TestATreeHoldsOneRowForEachIssueTheDaemonHasStarted(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 4)
	slotTree(t, pool, true)
	root := issue(t, pool, "LEGION-1")
	root.Phase, root.Status = phase.Accepting, "needs_review"
	putIssue(t, pool, root)
	takeSlot(t, pool, "LEGION-1")
	children := []string{"LEGION-2", "LEGION-3", "LEGION-4"}
	var grants []childAdmissionFixture
	for i, child := range children {
		grants = append(grants, childAdmissionFixture{child, "LEGION-1", 2})
		parent := "LEGION-1"
		putIssue(t, pool, record.Issue{Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject,
			Title: child, Tree: "LEGION-1", Parent: &parent, Phase: phase.Admitted, Generation: 1, Status: "todo", DispatchStatus: "todo",
			Rank: string(rune('B' + i)), LastDispatchSeq: 2})
	}

	tickWithChildAdmissions(t, pool, admission, "released", grants...)

	for _, child := range children {
		if got := issue(t, pool, child); got.Status != "in_progress" || architectStarts(t, pool, child) != 1 {
			t.Fatalf("%s = %#v, want it active with one architect and a slot of its own", child, got)
		}
	}
	assertRowHolders(t, pool, "LEGION-2", "LEGION-3", "LEGION-4")
	root = issue(t, pool, "LEGION-1")
	root.Phase, root.Status = phase.Implementing, "in_progress"
	putIssue(t, pool, root)
	oweStart(t, pool, "LEGION-1", "LEGION-1", phase.Implementing)

	assertWaitingForSlot(t, pool, []string{"LEGION-1"})

	applyFact(t, pool, admission, "root-implementing", intake.ControllerTick{})

	assertRowHolders(t, pool, "LEGION-1", "LEGION-2", "LEGION-3", "LEGION-4")
	delivered := false
	for _, start := range startsOf(t, pool, "LEGION-1") {
		if start.task != "" && start.claimable {
			delivered = true
		}
	}
	if !delivered {
		t.Fatalf("the root's starts = %#v, want its implementer's task claimable on the row the line gave it back",
			startsOf(t, pool, "LEGION-1"))
	}
}
