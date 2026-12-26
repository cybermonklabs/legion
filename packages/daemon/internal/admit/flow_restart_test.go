package admit

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestFlowGateFirstRestartOpensNewMemberRun(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission, lines := readmittedAdmission(t, 1)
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
		t.Fatal("the gate-first path promoted the root; want its registration to restart the member without promotion")
	}
	assertMembersBack(t, pool, admission, lines)
	grantReturningMemberFlow(t, pool)
	var restarted int64
	if err := pool.QueryRow(ctx, `select id from flow_runs where project=$1 and issue=$2 and ended_at is null`,
		testProject, rmImplementing).Scan(&restarted); err != nil || restarted == old {
		t.Fatalf("restarted member's in-flight run: got %d (%v), want a new identity distinct from %d", restarted, err, old)
	}
}

func TestFlowGateFirstRestartOpensRunForPreRecordMember(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission, lines := readmittedAdmission(t, 1)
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
		t.Fatal("the gate-first path promoted the root, want the restart to run without promotion")
	}
	assertMembersBack(t, pool, admission, lines)
	grantReturningMemberFlow(t, pool)
	var restarted int64
	if err := pool.QueryRow(ctx, `select id from flow_runs where project=$1 and issue=$2 and ended_at is null`,
		testProject, rmImplementing).Scan(&restarted); err != nil {
		t.Fatalf("restarted pre-record member: got no in-flight identity (%v), want a new run", err)
	}
}

func TestFlowGateFirstRestartOpensRunForMemberParkedBeforeBoot(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission, lines := readmittedAdmission(t, 1)
	runningTree(t, pool, false)
	ctx := t.Context()
	apply(t, pool, admission, "old-daemon-park", intake.DispatchIssue{Key: rmRoot, ResolvedRepo: "acme/widgets", Seq: 2,
		Type: "issue.updated", Status: "backlog", Title: "root", Rank: "B", HandedOver: handed}, admission.engine)
	if _, err := applyRankedFact(t, ctx, pool, "daemon", "first-flow-boot", intake.DaemonBooted{Boot: 1}, admission.engine, admission); err != nil {
		t.Fatal(err)
	}
	apply(t, pool, admission, "root-todo", intake.DispatchIssue{Key: rmRoot, ResolvedRepo: "acme/widgets", Seq: 3,
		Type: "issue.updated", Status: "todo", Title: "root", Rank: "B", HandedOver: handed}, admission.engine)
	registerApprovedSpec(t, pool, admission, "root-gate")
	if holdsSlot(t, pool, rmRoot) {
		t.Fatal("the gate-first path promoted the root, want the restart to run without promotion")
	}
	assertMembersBack(t, pool, admission, lines)
	grantReturningMemberFlow(t, pool)
	var restarted int64
	if err := pool.QueryRow(ctx, `select id from flow_runs where project=$1 and issue=$2 and ended_at is null`,
		testProject, rmImplementing).Scan(&restarted); err != nil {
		t.Fatalf("member parked before boot: got no in-flight identity (%v), want a new run", err)
	}
	var endedAtBoot bool
	if err := pool.QueryRow(ctx, `select e.ended_at=b.first_boot_at
		from flow_pre_record_ended e join flow_boots b using (project) where e.project=$1 and e.issue=$2`,
		testProject, rmImplementing).Scan(&endedAtBoot); err != nil || !endedAtBoot {
		t.Fatalf("pre-record end observed at first boot: got %t (%v), want true", endedAtBoot, err)
	}
}

func TestFlowUnseededRunStaysUnseededOnNextChange(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 4)
	var reads []string
	admission.UseTaskReader(func(key string) { reads = append(reads, key) })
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
	if !holdsSlot(t, pool, mnwRoot) || !slices.Contains(reads, mnwRoot) {
		t.Fatalf("the next change did not get a slot and refresh its selected work: slots = %v, Dispatch reads = %v",
			slots(t, pool), reads)
	}
	assertUnseeded("after promoting generation two")
}

func grantReturningMemberFlow(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := t.Context()
	var alreadyOpen bool
	if err := pool.QueryRow(ctx, `select exists (
		select 1 from flow_runs where project = $1 and issue = $2 and ended_at is null
	)`, testProject, rmImplementing).Scan(&alreadyOpen); err != nil || alreadyOpen {
		t.Fatalf("before capacity returned, the member had an open flow row = %t (%v), want none", alreadyOpen, err)
	}
	seedNoRankRoute(t, pool)
	reader := returningMemberAdmission(t, pool, 3)
	ctx = reader.ReadTaskAdmission(ctx, append([]string{rmRoot, rmActive}, rmMembers...))
	if err := store.TransactAdmission(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := reader.Apply(ctx, tx, intake.ControllerTick{})
		return err
	}); err != nil {
		t.Fatalf("grant the returning member's slot: %v", err)
	}
	if !holdsSlot(t, pool, rmImplementing) {
		apply(t, pool, reader, "flow-other-parked", intake.DispatchIssue{
			Key: rmActive, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated",
			Status: "backlog", Title: rmActive, Rank: "A", HandedOver: handed,
		}, reader.engine)
		seedNoRankRoute(t, pool)
		ctx = reader.ReadTaskAdmission(t.Context(), append([]string{rmRoot, rmActive}, rmMembers...))
		if err := store.TransactAdmission(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			_, err := reader.Apply(ctx, tx, intake.ControllerTick{})
			return err
		}); err != nil {
			t.Fatalf("grant the returning member's slot after the competing issue parked: %v", err)
		}
	}
	if !holdsSlot(t, pool, rmImplementing) {
		t.Fatalf("the returning member did not take a slot once capacity opened; slot holders: %+v", slots(t, pool))
	}
}
