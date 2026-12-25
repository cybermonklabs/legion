package admit

import (
	"context"
	"math/big"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/signals"
)

func TestFlowReadmittedMemberCompetesInRankOrder(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, member string
		usesFlow     bool
	}{
		{"implementing member", rmImplementing, true},
		{"slotless merging member", rmMerging, true},
		{"flow target unset", rmMerging, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			db, a, higher, continuing := flowReadmittedTree(t, row.member, row.usesFlow)
			registerApprovedSpec(t, db, a, "root-gate")
			if len(memberStarts(t, db, rmAccepting)) == 0 || openMemberFlowRun(t, db, rmAccepting) != continuing {
				t.Fatalf("continuing member: got starts %v, run %d; want a direct return with run %d", memberStarts(t, db, rmAccepting), openMemberFlowRun(t, db, rmAccepting), continuing)
			}
			if !row.usesFlow {
				if got := openMemberFlowRun(t, db, row.member); got == 0 || len(memberStarts(t, db, row.member)) == 0 {
					t.Fatalf("unset target: got run %d and starts %v, want the existing direct restart", got, memberStarts(t, db, row.member))
				}
				if got := outstandingFlowMember(t, db, row.member); got {
					t.Fatal("unset target: got a deferred member, want no obligation")
				}
				return
			}
			if got := openMemberFlowRun(t, db, higher); got == 0 {
				t.Fatalf("one place in flight: higher ranked %s got no run, want it to start ahead of %s", higher, row.member)
			}
			if got := openMemberFlowRun(t, db, row.member); got != 0 || len(memberStarts(t, db, row.member)) != 0 {
				t.Fatalf("lower ranked %s got run %d and starts %v, want neither while the flow limit holds it", row.member, got, memberStarts(t, db, row.member))
			}
			line := waitingLine(t, db, testProject, nil)
			if !outstandingFlowMember(t, db, row.member) || !slices.Contains(line, row.member) {
				t.Fatalf("lower ranked %s: got line %v, want it listed with an outstanding restart", row.member, line)
			}
			restarted, logs := readmittedAdmission(t, 8)
			a = restarted
			flowTargets(a, map[string]*big.Rat{flowRepoA: big.NewRat(48, 1)}, nil)
			applyFact(t, db, a, "after-restart", intake.ProjectResumed{})
			if got := openMemberFlowRun(t, db, row.member); got != 0 {
				t.Fatalf("still at the limit after admission restarts: got run %d, want no run", got)
			}
			apply(t, db, a, "higher-leaves", intake.DispatchIssue{Key: higher, ResolvedRepo: flowRepoA, Seq: 2, Type: "issue.updated", Status: "backlog", Title: higher, Rank: "0"}, a.engine)
			if got := openMemberFlowRun(t, db, higher); got != 0 {
				t.Fatalf("closing the rank winner: got open run %d and issue status %s, want the run ended", got, issue(t, db, higher).Status)
			}
			if got := openMemberFlowRun(t, db, row.member); got == 0 || outstandingFlowMember(t, db, row.member) {
				t.Fatalf("member after a place opens: got run %d and pending=%t, want a run and no obligation\nline=%v slots=%v starts=%v\n%s",
					got, outstandingFlowMember(t, db, row.member), waitingLine(t, db, testProject, nil), slots(t, db), memberStarts(t, db, row.member), logs)
			}
		})
	}
}

func TestFlowSlotlessRestartChecksCeilingAndSignals(t *testing.T) {
	t.Parallel()
	for _, hold := range []string{"ceiling", "signal"} {
		t.Run(hold, func(t *testing.T) {
			t.Parallel()
			db, a, _, continuing := flowReadmittedTree(t, rmMerging, true)
			if hold == "ceiling" {
				a.cap = 1
			} else {
				a = owAdmission(t, signalsRule())
				a.cap = 8
				flowTargets(a, map[string]*big.Rat{flowRepoA: big.NewRat(48, 1)}, nil)
				a.UseSignals(func(context.Context, pgx.Tx, time.Time) (signals.Snapshot, bool, error) {
					return killsSnapshot(2, 2), true, nil
				})
			}
			registerApprovedSpec(t, db, a, "root-gate")
			if got := openMemberFlowRun(t, db, rmAccepting); got != continuing || len(memberStarts(t, db, rmAccepting)) == 0 {
				t.Fatalf("already-open slotless member: got run %d and starts %v, want existing run %d resumed", got, memberStarts(t, db, rmAccepting), continuing)
			}
			if got := openMemberFlowRun(t, db, rmMerging); got != 0 || len(memberStarts(t, db, rmMerging)) != 0 {
				t.Fatalf("slotless restart held by %s: got run %d and starts %v, want neither", hold, got, memberStarts(t, db, rmMerging))
			}
		})
	}
}

func TestFlowReadmittedMemberClearsItsObligation(t *testing.T) {
	t.Parallel()
	for _, departing := range []string{rmImplementing, rmRoot} {
		t.Run(departing, func(t *testing.T) {
			t.Parallel()
			db, a, _, _ := flowReadmittedTree(t, rmImplementing, true)
			registerApprovedSpec(t, db, a, "root-gate")
			if !outstandingFlowMember(t, db, rmImplementing) {
				t.Fatal("before leave: got no member obligation, want one")
			}
			apply(t, db, a, "park", intake.DispatchIssue{Key: departing, ResolvedRepo: flowRepoA, Seq: 4, Type: "issue.updated", Status: "backlog", Title: departing, Rank: "B"}, a.engine)
			if outstandingFlowMember(t, db, rmImplementing) {
				t.Fatalf("%s leaves: got a pending restart for %s, want none", departing, rmImplementing)
			}
		})
	}
}

func TestFlowReenteredMemberDoesNotStartAtLimit(t *testing.T) {
	t.Parallel()
	db, a, _, _ := flowReadmittedTree(t, rmMerging, true)
	flowTargets(a, map[string]*big.Rat{flowRepoA: big.NewRat(24, 1)}, nil)
	before := issue(t, db, rmReopened)
	openRootGate(t, db)
	inTx(t, db, func(tx pgx.Tx) {
		if err := a.store.PutRankState(t.Context(), tx, testProject,
			record.RankState{Unread: &record.RankUnread{Reason: record.RankReasonNoRoute, Since: fixedNow}}); err != nil {
			t.Fatal(err)
		}
	})
	applyUnsettled(t, db, "flow-proof", "readmitted-tree", intake.ProjectResumed{}, a.engine, a)
	if got := openMemberFlowRun(t, db, rmReopened); got != 0 {
		t.Fatalf("reentered member at the repository limit: got run %d, want no run", got)
	}
	if got := issue(t, db, rmReopened); got.Generation <= before.Generation || got.Phase != phase.Admitted {
		t.Fatalf("reentered member: got generation %d in %s, want newer than %d in admitted", got.Generation, got.Phase, before.Generation)
	}
}

func TestFlowReenteredDeferredMemberStartsItsFirstPhase(t *testing.T) {
	t.Parallel()
	db, a, higher, _ := flowReadmittedTree(t, rmImplementing, true)
	registerApprovedSpec(t, db, a, "root-gate")
	before := issue(t, db, rmImplementing)
	if !before.FlowRestartOwed {
		t.Fatalf("deferred member %s before its todo: got no restart obligation, want one", rmImplementing)
	}
	apply(t, db, a, "member-todo", intake.DispatchIssue{Key: rmImplementing, ResolvedRepo: flowRepoA, Seq: 4, Type: "issue.updated",
		Status: "todo", Title: rmImplementing, Parent: rmRoot, Rank: "1"}, a.engine)
	if got := issue(t, db, rmImplementing); got.Generation <= before.Generation || got.Phase != phase.Admitted || got.FlowRestartOwed {
		t.Fatalf("member set back to todo: got generation %d in %s with obligation %t, want newer than %d in admitted with no obligation",
			got.Generation, got.Phase, got.FlowRestartOwed, before.Generation)
	}
	if entry, stands := lineEntryOf(t, db, rmImplementing); !stands || entry.Kind != record.LineFirstPhase {
		t.Errorf("re-entered member at the flow limit: got line entry %q (listed %t), want %q", entry.Kind, stands, record.LineFirstPhase)
	} else {
		inTx(t, db, func(tx pgx.Tx) {
			gate, err := a.gateFor(t.Context(), tx, signals.PassEvent)
			if err != nil {
				t.Fatal(err)
			}
			if got := a.capHold(entry, record.SlotHolders{}, record.LineFacts{}, gate); got != record.PassedFlow {
				t.Errorf("re-entered member's first phase at the flow limit: got hold %q, want %q", got, record.PassedFlow)
			}
		})
	}
	if got := openMemberFlowRun(t, db, rmImplementing); got != 0 || holdsSlot(t, db, rmImplementing) {
		t.Fatalf("re-entered member at the flow limit: got run %d and slot %t, want neither", got, holdsSlot(t, db, rmImplementing))
	}
	apply(t, db, a, "higher-leaves", intake.DispatchIssue{Key: higher, ResolvedRepo: flowRepoA, Seq: 2, Type: "issue.updated", Status: "backlog", Title: higher, Rank: "0"}, a.engine)
	if got, run := issue(t, db, rmImplementing), openMemberFlowRun(t, db, rmImplementing); run == 0 || got.Phase == phase.Admitted {
		t.Fatalf("re-entered member after a place opens: got run %d in %s with slot %t, want a new run and its first phase started",
			run, got.Phase, holdsSlot(t, db, rmImplementing))
	}
}

func TestFlowTargetRemovedReturnsADeferredMemberDirectly(t *testing.T) {
	t.Parallel()
	control, c, _, _ := flowReadmittedTree(t, rmImplementing, false)
	c.cap = len(slots(t, control))
	registerApprovedSpec(t, control, c, "root-gate")
	want := memberStarts(t, control, rmImplementing)
	if len(want) == 0 {
		t.Fatalf("control without a target: got no start of %s, want its direct return", rmImplementing)
	}
	db, a, _, _ := flowReadmittedTree(t, rmImplementing, true)
	registerApprovedSpec(t, db, a, "root-gate")
	if !outstandingFlowMember(t, db, rmImplementing) || len(memberStarts(t, db, rmImplementing)) != 0 {
		t.Fatalf("before the target is removed: got obligation %t and starts %v, want a deferred member",
			outstandingFlowMember(t, db, rmImplementing), memberStarts(t, db, rmImplementing))
	}
	rebooted, _ := readmittedAdmission(t, len(slots(t, db)))
	rebooted.HoldForCatchUp(rmRoot)
	applyFact(t, db, rebooted, "reboot-without-target", intake.ProjectResumed{})
	if got := memberStarts(t, db, rmImplementing); len(got) != 0 || !outstandingFlowMember(t, db, rmImplementing) {
		t.Fatalf("deferred member after its target is removed while its root catches up: got starts %+v and obligation %t, want no start and the obligation kept",
			got, outstandingFlowMember(t, db, rmImplementing))
	}
	rebooted.ReleaseCatchUp(rmRoot)
	applyFact(t, db, rebooted, "root-caught-up", intake.ProjectResumed{})
	if got := memberStarts(t, db, rmImplementing); !reflect.DeepEqual(got, want) || outstandingFlowMember(t, db, rmImplementing) {
		t.Fatalf("deferred member after its target is removed with the ceiling full: got starts %+v and obligation %t, want the direct return %+v with no obligation",
			got, outstandingFlowMember(t, db, rmImplementing), want)
	}
}

func TestFlowTargetRemovedStartsADeferredMemberWhoseRootAwaitsAPersonAtAClosedGate(t *testing.T) {
	t.Parallel()
	db, a, _, _ := flowReadmittedTree(t, rmImplementing, true)
	registerApprovedSpec(t, db, a, "root-gate")
	if !outstandingFlowMember(t, db, rmImplementing) || len(memberStarts(t, db, rmImplementing)) != 0 {
		t.Fatalf("before the root awaits a person: got obligation %t and starts %v, want a deferred member",
			outstandingFlowMember(t, db, rmImplementing), memberStarts(t, db, rmImplementing))
	}
	seedGate(t, db, record.DesignGate{Issue: rmRoot, ArtifactID: "artifact-300", LatestVersion: 4, ApprovedVersion: new(3), EverOpened: true})
	root := issue(t, db, rmRoot)
	root.Phase, root.Awaiting = phase.AwaitingPerson, &record.Awaiting{GateVersion: 4, Artifact: "artifact-300", Since: record.EventMark{Seq: 5}}
	putIssue(t, db, root)
	if got := issue(t, db, rmRoot); !got.AwaitingPerson() {
		t.Fatalf("the root %s = %#v, want it awaiting a person", rmRoot, got)
	}
	rebootWithoutTarget(t, db)
	if got, run := memberStarts(t, db, rmImplementing), openMemberFlowRun(t, db, rmImplementing); outstandingFlowMember(t, db, rmImplementing) || len(got) == 0 || run == 0 {
		t.Fatalf("deferred member after its target is removed while its root awaits a person at a closed gate: got obligation %t, starts %+v and run %d, want no obligation, a start and a run\nline=%v",
			outstandingFlowMember(t, db, rmImplementing), got, run, waitingLine(t, db, testProject, nil))
	}
	if got := issue(t, db, rmRoot); !got.AwaitingPerson() {
		t.Fatalf("the root %s after the restart = %#v, want it still awaiting a person", rmRoot, got)
	}
}

func TestFlowTargetRemovedClearsTheObligationOfALingeringTreeWithoutAStart(t *testing.T) {
	t.Parallel()
	db, a, _, _ := flowReadmittedTree(t, rmImplementing, true)
	registerApprovedSpec(t, db, a, "root-gate")
	apply(t, db, a, "root-done", intake.DispatchIssue{Key: rmRoot, ResolvedRepo: flowRepoA, Seq: 4, Type: "issue.updated",
		Status: "done", Title: "root", Rank: "B", HandedOver: handed}, a.engine)
	if got := issue(t, db, rmRoot); !got.Lingers() || !outstandingFlowMember(t, db, rmImplementing) || len(memberStarts(t, db, rmImplementing)) != 0 {
		t.Fatalf("after the root's done: got root lingering %t, obligation %t and starts %v, want a lingering root and a deferred member",
			got.Lingers(), outstandingFlowMember(t, db, rmImplementing), memberStarts(t, db, rmImplementing))
	}
	rebootWithoutTarget(t, db)
	if got, run := memberStarts(t, db, rmImplementing), openMemberFlowRun(t, db, rmImplementing); outstandingFlowMember(t, db, rmImplementing) || len(got) != 0 || run != 0 {
		t.Fatalf("deferred member of a lingering tree after its target is removed: got obligation %t, starts %+v and run %d, want no obligation, no start and no run",
			outstandingFlowMember(t, db, rmImplementing), got, run)
	}
}

func TestFlowTargetRemovedClearsTheObligationOfATreeTheOperatorHoldsWithoutAStart(t *testing.T) {
	t.Parallel()
	db, a, _, _ := flowReadmittedTree(t, rmImplementing, true)
	registerApprovedSpec(t, db, a, "root-gate")
	tag, err := db.Exec(t.Context(), `update tree_lifecycles set authority = 'operator' where project = 'legion' and tree = $1`, rmRoot)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("hand the tree of %s to the operator: got %d rows (%v), want one", rmRoot, tag.RowsAffected(), err)
	}
	if !outstandingFlowMember(t, db, rmImplementing) || len(memberStarts(t, db, rmImplementing)) != 0 {
		t.Fatalf("before the target is removed: got obligation %t and starts %v, want a deferred member",
			outstandingFlowMember(t, db, rmImplementing), memberStarts(t, db, rmImplementing))
	}
	rebootWithoutTarget(t, db)
	if got, run := memberStarts(t, db, rmImplementing), openMemberFlowRun(t, db, rmImplementing); outstandingFlowMember(t, db, rmImplementing) || len(got) != 0 || run != 0 {
		t.Fatalf("deferred member of a tree the operator holds after its target is removed: got obligation %t, starts %+v and run %d, want no obligation and no start",
			outstandingFlowMember(t, db, rmImplementing), got, run)
	}
}

func rebootWithoutTarget(t *testing.T, db *pgxpool.Pool) {
	t.Helper()
	rebooted, _ := readmittedAdmission(t, len(slots(t, db)))
	rebooted.HoldForCatchUp(rmRoot)
	applyFact(t, db, rebooted, "reboot-without-target", intake.ProjectResumed{})
	rebooted.ReleaseCatchUp(rmRoot)
	applyFact(t, db, rebooted, "root-caught-up", intake.ProjectResumed{})
}

func TestFlowTargetRemovedClearsADeferredRootsObligationAfterItsGateCloses(t *testing.T) {
	t.Parallel()
	db, a, _, _ := flowReadmittedTree(t, rmMerging, true)
	if _, err := db.Exec(t.Context(), `delete from flow_unseeded where project=$1 and issue=$2`, testProject, rmRoot); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(t.Context(), `insert into flow_runs(project,issue,began_at,began_by,ended_at,ended_by)
		values ($1,$2,$3,'admission',$3,'park')`, testProject, rmRoot, fixedNow); err != nil {
		t.Fatal(err)
	}
	flowTargets(a, map[string]*big.Rat{flowRepoA: big.NewRat(24, 1)}, nil)
	registerApprovedSpec(t, db, a, "root-gate")
	if entry, stands := lineEntryOf(t, db, rmRoot); !stands || entry.Kind != record.LineFirstPhase || entry.Part != record.PartStarting || !outstandingFlowMember(t, db, rmRoot) {
		t.Fatalf("deferred gate-first root: got line entry %q in part %q (listed %t) and obligation %t, want %q among the new starts with the obligation",
			entry.Kind, entry.Part, stands, outstandingFlowMember(t, db, rmRoot), record.LineFirstPhase)
	}
	seedGate(t, db, record.DesignGate{Issue: rmRoot, ArtifactID: "artifact-300", LatestVersion: 4, ApprovedVersion: new(3), EverOpened: true})
	rebooted, _ := readmittedAdmission(t, len(slots(t, db)))
	applyFact(t, db, rebooted, "reboot-without-target", intake.ProjectResumed{})
	_, stands := lineEntryOf(t, db, rmRoot)
	if got := issue(t, db, rmRoot); stands || outstandingFlowMember(t, db, rmRoot) || openMemberFlowRun(t, db, rmRoot) != 0 || got.Phase != phase.Admitted {
		t.Fatalf("deferred gate-first root after its gate closed and its target is removed: got listed %t, obligation %t, run %d and phase %s, want it out of the line at admitted with no obligation and no run",
			stands, outstandingFlowMember(t, db, rmRoot), openMemberFlowRun(t, db, rmRoot), got.Phase)
	}
	seedGate(t, db, record.DesignGate{Issue: rmRoot, ArtifactID: "artifact-300", LatestVersion: 4, ApprovedVersion: new(4), EverOpened: true})
	applyFact(t, db, rebooted, "gate-reopens", intake.ProjectResumed{})
	if entry, stands := lineEntryOf(t, db, rmRoot); !stands || entry.Kind != record.LineFirstPhase || entry.Part != record.PartReturned ||
		outstandingFlowMember(t, db, rmRoot) || openMemberFlowRun(t, db, rmRoot) != 0 {
		t.Fatalf("root after its gate reopens with the ceiling full: got line entry %q in part %q (listed %t), obligation %t and run %d, want an ordinary %q in the returned part with no obligation and no run",
			entry.Kind, entry.Part, stands, outstandingFlowMember(t, db, rmRoot), openMemberFlowRun(t, db, rmRoot), record.LineFirstPhase)
	}
}

func TestFlowMemberRestartWaitsWhileItsRootIsHeld(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		event func(t *testing.T, db *pgxpool.Pool, a *Admission, higher string) *Admission
	}{
		{"target removed", func(t *testing.T, db *pgxpool.Pool, a *Admission, _ string) *Admission {
			rebooted, _ := readmittedAdmission(t, a.cap)
			rebooted.HoldForCatchUp(rmRoot)
			applyFact(t, db, rebooted, "reboot-without-target", intake.ProjectResumed{})
			return rebooted
		}},
		{"a place opens under the target", func(t *testing.T, db *pgxpool.Pool, a *Admission, higher string) *Admission {
			a.HoldForCatchUp(rmRoot)
			apply(t, db, a, "higher-leaves", intake.DispatchIssue{Key: higher, ResolvedRepo: flowRepoA, Seq: 2, Type: "issue.updated", Status: "backlog", Title: higher, Rank: "0"}, a.engine)
			if got := openMemberFlowRun(t, db, higher); got != 0 {
				t.Fatalf("closing the rank winner %s: got open run %d, want the run ended and a place open", higher, got)
			}
			return a
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			db, a, higher, _ := flowReadmittedTree(t, rmImplementing, true)
			registerApprovedSpec(t, db, a, "root-gate")
			if !outstandingFlowMember(t, db, rmImplementing) || len(memberStarts(t, db, rmImplementing)) != 0 {
				t.Fatalf("before the root is held: got obligation %t and starts %v, want a deferred member",
					outstandingFlowMember(t, db, rmImplementing), memberStarts(t, db, rmImplementing))
			}
			held := row.event(t, db, a, higher)
			if got := len(slots(t, db)); got >= held.cap {
				t.Fatalf("pass while the root %s catches up: got %d slots under a ceiling of %d, want room under the ceiling", rmRoot, got, held.cap)
			}
			if got, run := memberStarts(t, db, rmImplementing), openMemberFlowRun(t, db, rmImplementing); len(got) != 0 || run != 0 || !outstandingFlowMember(t, db, rmImplementing) {
				t.Fatalf("member restart while its root %s catches up: got starts %+v, run %d and obligation %t, want no start and the obligation kept",
					rmRoot, got, run, outstandingFlowMember(t, db, rmImplementing))
			}
			held.ReleaseCatchUp(rmRoot)
			applyFact(t, db, held, "root-caught-up", intake.ProjectResumed{})
			if got, run := memberStarts(t, db, rmImplementing), openMemberFlowRun(t, db, rmImplementing); len(got) == 0 || run == 0 || outstandingFlowMember(t, db, rmImplementing) {
				t.Fatalf("member restart after its root caught up: got starts %+v, run %d and obligation %t, want a start, a run and no obligation",
					got, run, outstandingFlowMember(t, db, rmImplementing))
			}
		})
	}
}

func flowReadmittedTree(t *testing.T, dbMember string, usesFlow bool) (*pgxpool.Pool, *Admission, string, int64) {
	t.Helper()
	const higher = "LEGION-752"
	db := migratedPool(t)
	a, _ := readmittedAdmission(t, 1)
	readmittedTree(t, db, a, false)
	var continued int64
	if err := db.QueryRow(t.Context(), `insert into flow_runs(project,issue,began_at,began_by,delivered_at,delivery_repo,delivery_pr_repo,delivery_pr_number)
		values ($1,$2,$3,'admission',$3,$4,$4,303) returning id`, testProject, rmAccepting, fixedNow.Add(-time.Hour), flowRepoA).Scan(&continued); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(t.Context(), `insert into flow_runs(project,issue,began_at,began_by,ended_at,ended_by) values ($1,$2,$3,'admission',$4,'park')`,
		testProject, dbMember, fixedNow.Add(-time.Hour), fixedNow); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(t.Context(), `insert into flow_boots(project,first_boot_at) values ($1,$2)`, testProject, fixedNow.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(t.Context(), `insert into flow_unseeded(project,issue) values ($1,$2),($1,$3)`, testProject, rmRoot, rmActive); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(t.Context(), `update flow_runs set ended_at=$3, ended_by='park' where project=$1 and issue=$2`,
		testProject, rmActive, fixedNow); err != nil {
		t.Fatal(err)
	}
	flowQueue(t, db, testProject, higher, flowRepoA, "0")
	if _, err := db.Exec(t.Context(), `update issues set rank='1' where key=$1`, dbMember); err != nil {
		t.Fatal(err)
	}
	a.cap = 8
	if usesFlow {
		flowTargets(a, map[string]*big.Rat{flowRepoA: big.NewRat(48, 1)}, nil)
	}
	seedFixtureRank(t, db, a)
	return db, a, higher, continued
}

func openMemberFlowRun(t *testing.T, db *pgxpool.Pool, key string) int64 {
	t.Helper()
	var id int64
	if err := db.QueryRow(t.Context(), `select coalesce((select id from flow_runs where project=$1 and issue=$2 and ended_at is null),0)`, testProject, key).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func outstandingFlowMember(t *testing.T, db *pgxpool.Pool, key string) bool {
	t.Helper()
	var owed bool
	if err := db.QueryRow(t.Context(), `select flow_restart_owed from issues where project=$1 and key=$2`, testProject, key).Scan(&owed); err != nil {
		t.Fatalf("read the durable restart obligation of %s: %v", key, err)
	}
	return owed
}
