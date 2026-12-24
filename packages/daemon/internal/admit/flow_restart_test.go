package admit

import (
	"math/big"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestFlowGateFirstRootWaitsForRoomAndAnEvent(t *testing.T) {
	t.Parallel()
	const behindHigher, targetRemoved = "one place behind a higher-ranked start", "target removed with the ceiling full"
	for _, mode := range []string{"at the limit", "tick with room", behindHigher, targetRemoved} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			db, a, higher, continued := flowReadmittedTree(t, rmMerging, true)
			if _, err := db.Exec(t.Context(), `delete from flow_unseeded where project=$1 and issue=$2`, testProject, rmRoot); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec(t.Context(), `insert into flow_runs(project,issue,began_at,began_by,ended_at,ended_by)
				values ($1,$2,$3,'admission',$3,'park')`, testProject, rmRoot, fixedNow); err != nil {
				t.Fatal(err)
			}
			if mode == "tick with room" {
				openRootGate(t, db)
				seedFixtureRank(t, db, a)
				applyUnsettled(t, db, "controller", "tick-with-room", intake.ControllerTick{}, a.engine, a)
			} else {
				flowTargets(a, map[string]*big.Rat{flowRepoA: big.NewRat(24, 1)}, nil)
				registerApprovedSpec(t, db, a, "root-gate")
			}
			if got := openMemberFlowRun(t, db, rmRoot); got != 0 {
				t.Fatalf("gate-first root %s: got run %d, want no run", mode, got)
			}
			if got := openMemberFlowRun(t, db, rmAccepting); got != continued || len(memberStarts(t, db, rmAccepting)) == 0 {
				t.Fatalf("member with an open run while its root waits %s: got run %d and starts %v, want run %d and a worker start",
					mode, got, memberStarts(t, db, rmAccepting), continued)
			}
			if mode == behindHigher {
				flowTargets(a, map[string]*big.Rat{flowRepoA: big.NewRat(48, 1)}, nil)
				applyFact(t, db, a, "one-place-on-an-event", intake.ProjectResumed{})
				if got, root := openMemberFlowRun(t, db, higher), openMemberFlowRun(t, db, rmRoot); got == 0 || root != 0 {
					t.Fatalf("gate-first root %s: higher-ranked %s got run %d and %s got run %d, want %s to take the one place while %s waits",
						mode, higher, got, rmRoot, root, higher, rmRoot)
				}
			}
			if entry, stands := lineEntryOf(t, db, rmRoot); !stands || entry.Kind != record.LineFirstPhase || entry.Part != record.PartStarting ||
				!outstandingFlowMember(t, db, rmRoot) {
				t.Fatalf("gate-first root %s: got line entry %q in part %q (listed %t) and obligation %t, want %q among the new starts with the obligation",
					mode, entry.Kind, entry.Part, stands, outstandingFlowMember(t, db, rmRoot), record.LineFirstPhase)
			}
			if mode == targetRemoved {
				rebooted, _ := readmittedAdmission(t, len(slots(t, db)))
				applyFact(t, db, rebooted, "reboot-without-target", intake.ProjectResumed{})
				if entry, stands := lineEntryOf(t, db, rmRoot); !stands || entry.Kind != record.LineFirstPhase || entry.Part != record.PartReturned ||
					outstandingFlowMember(t, db, rmRoot) || openMemberFlowRun(t, db, rmRoot) != 0 {
					t.Fatalf("gate-first root after its target is removed with the ceiling full: got line entry %q in part %q (listed %t), obligation %t and run %d, want %q in the returned part with no obligation and no run",
						entry.Kind, entry.Part, stands, outstandingFlowMember(t, db, rmRoot), openMemberFlowRun(t, db, rmRoot), record.LineFirstPhase)
				}
				return
			}
			flowTargets(a, map[string]*big.Rat{flowRepoA: big.NewRat(96, 1)}, nil)
			applyFact(t, db, a, "room-on-an-event", intake.ProjectResumed{})
			if got := openMemberFlowRun(t, db, rmRoot); got == 0 || outstandingFlowMember(t, db, rmRoot) {
				t.Fatalf("gate-first root after an event with room: got run %d and obligation %t, want a ranked start with no obligation",
					got, outstandingFlowMember(t, db, rmRoot))
			}
		})
	}
}

func TestFlowHandedOverRootStandingMidPhaseRestartsItsPhase(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"continuation at the limit", "new run at the limit", "new run on a tick with room", "new run on an event with room"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			db, a, _, continued := flowReadmittedTree(t, rmMerging, true)
			ctx := t.Context()
			if _, err := db.Exec(ctx, `delete from flow_unseeded where project=$1 and issue=$2`, testProject, rmRoot); err != nil {
				t.Fatal(err)
			}
			ended := "$3::timestamptz"
			if mode == "continuation at the limit" {
				ended = "null::timestamptz"
			}
			var earlier int64
			if err := db.QueryRow(ctx, `insert into flow_runs(project,issue,began_at,began_by,ended_at,ended_by)
				values ($1,$2,$3,'admission',`+ended+`,case when `+ended+` is null then null else 'park' end) returning id`,
				testProject, rmRoot, fixedNow).Scan(&earlier); err != nil {
				t.Fatal(err)
			}
			root := issue(t, db, rmRoot)
			root.Phase, root.Status, root.DispatchStatus, root.HandedOverFrom = phase.Implementing, "in_progress", "in_progress", testProject+"-700"
			putIssue(t, db, root)
			project, err := claim.ProjectToken(testProject)
			if err != nil {
				t.Fatal(err)
			}
			token, err := claim.NewToken(project, rmRoot, claim.RoleImplementer)
			if err != nil {
				t.Fatal(err)
			}
			inTx(t, db, func(tx pgx.Tx) {
				if err := record.NewStore().PutPhase(ctx, tx, record.PhaseRow{Issue: rmRoot, Role: claim.RoleImplementer, Claim: token}); err != nil {
					t.Fatalf("seed the implementer's row of %s: %v", rmRoot, err)
				}
			})
			putClaimRow(t, db, rmRoot, rmRoot, token, claim.RoleImplementer, int(root.Generation), "suspended")
			if got := issue(t, db, rmRoot); record.StandsAt(got) != phase.Implementing || got.HandedOverFrom == "" || !got.MembersOwed {
				t.Fatalf("handed-over root before the pass: got %s, handed over from %q, members owed %t; want implementing, handed over, members owed",
					record.StandsAt(got), got.HandedOverFrom, got.MembersOwed)
			}
			restarted := func() bool {
				for _, start := range memberStarts(t, db, rmRoot) {
					if start.role == claim.RoleImplementer {
						return true
					}
				}
				return false
			}
			room := map[string]*big.Rat{flowRepoA: big.NewRat(96, 1)}
			switch mode {
			case "new run on a tick with room":
				flowTargets(a, room, nil)
				openRootGate(t, db)
				seedFixtureRank(t, db, a)
				applyUnsettled(t, db, "controller", "tick-with-room", intake.ControllerTick{}, a.engine, a)
			case "new run on an event with room":
				flowTargets(a, room, nil)
				registerApprovedSpec(t, db, a, "root-gate")
			default:
				flowTargets(a, map[string]*big.Rat{flowRepoA: big.NewRat(24, 1)}, nil)
				registerApprovedSpec(t, db, a, "root-gate")
			}
			if got := openMemberFlowRun(t, db, rmAccepting); got != continued || len(memberStarts(t, db, rmAccepting)) == 0 {
				t.Fatalf("member with an open run: got run %d and starts %v, want run %d and a worker start", got, memberStarts(t, db, rmAccepting), continued)
			}
			run := openMemberFlowRun(t, db, rmRoot)
			switch mode {
			case "continuation at the limit":
				if run != earlier || !restarted() {
					t.Fatalf("root continuing its open run %d at the limit: got run %d and starts %v, want the same run and its implementer restarted",
						earlier, run, memberStarts(t, db, rmRoot))
				}
				return
			case "new run on an event with room":
				if run == 0 || run == earlier || !restarted() {
					t.Fatalf("root needing a new run on an event with room: got run %d (ended run %d) and starts %v, want a new run and its implementer restarted",
						run, earlier, memberStarts(t, db, rmRoot))
				}
				return
			}
			if run != 0 || restarted() {
				t.Fatalf("root needing a new run %s: got run %d and starts %v, want neither", mode, run, memberStarts(t, db, rmRoot))
			}
			if entry, stands := lineEntryOf(t, db, rmRoot); !stands || entry.Kind != record.LineMemberRestart || !outstandingFlowMember(t, db, rmRoot) {
				t.Fatalf("root needing a new run %s: got line entry %q (listed %t) and obligation %t, want %q with the obligation",
					mode, entry.Kind, stands, outstandingFlowMember(t, db, rmRoot), record.LineMemberRestart)
			}
			flowTargets(a, room, nil)
			applyFact(t, db, a, "room-on-an-event", intake.ProjectResumed{})
			if run := openMemberFlowRun(t, db, rmRoot); run == 0 || run == earlier || !restarted() || outstandingFlowMember(t, db, rmRoot) {
				t.Fatalf("root after an event with room: got run %d (ended run %d), starts %v and obligation %t, want a new run, its implementer restarted and no obligation",
					run, earlier, memberStarts(t, db, rmRoot), outstandingFlowMember(t, db, rmRoot))
			}
		})
	}
}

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
