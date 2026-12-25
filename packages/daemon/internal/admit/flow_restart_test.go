package admit

import (
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

func assertMembersStayStopped(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	for _, key := range rmMembers {
		if got := issue(t, pool, key); got.Phase != phase.Done || got.Generation != 1 {
			t.Fatalf("%s after its root's resume stands at %s, generation %d; want it stopped at done, generation 1: a parent resume does not resume its descendants",
				key, got.Phase, got.Generation)
		}
		if starts := memberStarts(t, pool, key); len(starts) != 0 {
			t.Fatalf("the starts of %s after its root's resume = %+v, want none: a parent resume does not resume its descendants", key, starts)
		}
		var open bool
		if err := pool.QueryRow(t.Context(), `select exists (select 1 from flow_runs where project = $1 and issue = $2 and ended_at is null)`,
			testProject, key).Scan(&open); err != nil || open {
			t.Fatalf("%s holds an open run after its root's resume (open %t, %v), want none", key, open, err)
		}
	}
}

func TestAGateFirstResumeOfAStoppedRootOpensNoMemberRun(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission, _ := readmittedAdmission(t, 1)
	runningTree(t, pool, false)
	ctx := t.Context()
	var old int64
	if err := pool.QueryRow(ctx, `insert into flow_runs (project, issue, began_at, began_by)
		values ($1, $2, now() - interval '1 hour', 'admission') returning id`, testProject, rmImplementing).Scan(&old); err != nil {
		t.Fatalf("seed the previously started member run: %v", err)
	}
	apply(t, pool, admission, "root-backlog", intake.DispatchIssue{Key: rmRoot, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated",
		Status: "backlog", Title: "root", Rank: "B", HandedOver: handed}, admission.engine)
	var ended bool
	if err := pool.QueryRow(ctx, `select ended_at is not null from flow_runs where id=$1`, old).Scan(&ended); err != nil || !ended {
		t.Fatalf("backlog parks the member's run: got ended=%v (%v), want ended=true", ended, err)
	}
	apply(t, pool, admission, "root-todo", intake.DispatchIssue{Key: rmRoot, ResolvedRepo: "acme/widgets", Seq: 3, Type: "issue.updated",
		Status: "todo", Title: "root", Rank: "B", HandedOver: handed}, admission.engine)
	registerApprovedSpec(t, pool, admission, "root-gate")
	if holdsSlot(t, pool, rmRoot) {
		t.Fatal("the gate-first path promoted the root; want its registration to promote nothing")
	}
	assertMembersStayStopped(t, pool)
}

func TestAGateFirstResumeOfAStoppedRootLeavesAPreRecordMemberSeededAndStopped(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission, _ := readmittedAdmission(t, 1)
	runningTree(t, pool, false)
	ctx := t.Context()
	if _, err := pool.Exec(ctx, `insert into flow_boots (project, first_boot_at) values ($1, now())`, testProject); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into flow_unseeded (project, issue) values ($1, $2)`, testProject, rmImplementing); err != nil {
		t.Fatal(err)
	}
	apply(t, pool, admission, "root-backlog", intake.DispatchIssue{Key: rmRoot, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated",
		Status: "backlog", Title: "root", Rank: "B", HandedOver: handed}, admission.engine)
	var unseeded bool
	if err := pool.QueryRow(ctx, `select exists (select 1 from flow_unseeded where project=$1 and issue=$2)`,
		testProject, rmImplementing).Scan(&unseeded); err != nil || unseeded {
		t.Fatalf("pre-record member still unseeded after park: got %t (%v), want false", unseeded, err)
	}
	apply(t, pool, admission, "root-todo", intake.DispatchIssue{Key: rmRoot, ResolvedRepo: "acme/widgets", Seq: 3, Type: "issue.updated",
		Status: "todo", Title: "root", Rank: "B", HandedOver: handed}, admission.engine)
	registerApprovedSpec(t, pool, admission, "root-gate")
	if holdsSlot(t, pool, rmRoot) {
		t.Fatal("the gate-first path promoted the root, want its registration to promote nothing")
	}
	assertMembersStayStopped(t, pool)
}

func TestAPromotedResumeOfAStoppedRootStartsNoMember(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission, _ := readmittedAdmission(t, 1)
	runningTree(t, pool, false)
	apply(t, pool, admission, "root-backlog", intake.DispatchIssue{Key: rmRoot, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated",
		Status: "backlog", Title: "root", Rank: "B", HandedOver: handed}, admission.engine)
	apply(t, pool, admission, "root-todo", intake.DispatchIssue{Key: rmRoot, ResolvedRepo: "acme/widgets", Seq: 3, Type: "issue.updated",
		Status: "todo", Title: "root", Rank: "B", HandedOver: handed}, admission.engine)
	apply(t, pool, admission, "active-done", intake.DispatchIssue{Key: rmActive, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated",
		Status: "done", Title: rmActive, Rank: "A"}, admission.engine)
	if !holdsSlot(t, pool, rmRoot) {
		t.Fatalf("premise: the slots after %s's done = %#v, want %s promoted onto one, so its owed members return in this pass", rmActive, slots(t, pool), rmRoot)
	}
	for _, key := range rmMembers {
		if starts := memberStarts(t, pool, key); len(starts) != 0 {
			t.Errorf("the promotion of %s's resume started %+v of %s, which its stop left: a parent resume does not resume its descendants", rmRoot, starts, key)
		}
	}
	assertMembersStayStopped(t, pool)
}

func TestFlowUnseededRunStaysUnseededOnNextChange(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 4)
	putIssue(t, pool, mnwIssue(mnwRoot, mnwRoot, nil, phase.Verifying, "testing", 1))
	mnwSnapshot(t, pool, mnwRoot)
	mnwGate(t, pool, mnwRoot)
	seedLifecycle(t, pool, mnwRoot)
	ctx := t.Context()
	if _, err := applyRankedFact(t, ctx, pool, "daemon", "first-flow-boot", intake.DaemonBooted{Boot: 1}, admission.engine, admission); err != nil {
		t.Fatal(err)
	}
	assertUnseeded := func(when string) {
		t.Helper()
		var marked bool
		var runs int
		err := pool.QueryRow(ctx, `select
			exists (select 1 from flow_unseeded where project=$1 and issue=$2),
			(select count(*) from flow_runs where project=$1 and issue=$2)`, testProject, mnwRoot).Scan(&marked, &runs)
		if err != nil || !marked || runs != 0 {
			t.Fatalf("%s: got unseeded=%t and %d flow rows (%v), want an unseeded run and no flow row", when, marked, runs, err)
		}
	}
	assertUnseeded("first boot")
	mnwMoves(t, pool, admission, mnwMove(mnwRoot, "", "todo", mnwSeq+1, "controller"))
	mnwStarted(t, pool, mnwRoot, 2, mnwRoot, nil, claim.RoleController)
	tick(t, pool, admission, "promote-next-change")
	if got := issue(t, pool, mnwRoot); got.Phase != phase.Planning || !holdsSlot(t, pool, mnwRoot) {
		t.Fatalf("next change did not promote into planning with a slot: %+v", got)
	}
	assertUnseeded("after promoting generation two")
}
