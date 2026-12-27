package daemon

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/lockwaittest"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func (r *podUpdateRig) holdRecordWrites() (letGo func()) {
	r.t.Helper()
	tx, err := r.pool.BeginTx(context.Background(), pgx.TxOptions{})
	if err != nil {
		r.t.Fatalf("begin the transaction that holds the record writes: %v", err)
	}
	var once sync.Once
	letGo = func() { once.Do(func() { _ = tx.Rollback(context.Background()) }) }
	r.t.Cleanup(letGo)
	if _, err := tx.Exec(context.Background(), `lock table pod_replacements in share mode`); err != nil {
		r.t.Fatalf("lock the records of pod replacements: %v", err)
	}
	return letGo
}

func (r *podUpdateRig) awaitRecordWriteHeld() {
	r.t.Helper()
	testwait.Eventually(r.t, "a write of the replacement's record to wait for the lock", func() bool {
		var waiting int
		err := r.pool.QueryRow(context.Background(), `select count(*) from pg_stat_activity
			where datname = current_database() and `+lockwaittest.Waiting+` and query ilike '%insert into pod_replacements%'`).Scan(&waiting)
		return err == nil && waiting > 0
	})
}

func (r *podUpdateRig) replaceAsks() int {
	return len(r.rt.CallsOf("ReplacePod")) + len(r.rt.CallsOf("ReplacePodNotDue"))
}

func TestATurnThatStartsWhileTheRecordIsWrittenRefusesTheReplacement(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		turn bool
	}{
		{name: "the_implementer_starts_a_turn_while_the_record_is_written", turn: true},
		{name: "control:_no_turn_starts_while_the_record_is_written"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
			rig.rt.ScriptWorkspaceWork(podUpdateIssue, roundClean)
			rig.answerRound(podUpdateDrift, claim.RoleImplementer, claim.RoleTester)

			letGo := rig.holdRecordWrites()
			sweepCtx := pg.Worker(context.Background(), pg.ClassSupervise)
			swept := make(chan struct{})
			go func() {
				defer close(swept)
				for deadline := time.Now().Add(time.Minute); rig.replaceAsks() == 0 && time.Now().Before(deadline); {
					claims, err := rig.sup.EveryClaimOfProject(sweepCtx)
					if err != nil {
						return
					}
					rig.s.reconcilePodUpdates(sweepCtx, claims)
				}
			}()
			t.Cleanup(func() { letGo(); testwait.Receive(t, "the sweep to end", swept) })
			rig.awaitRecordWriteHeld()
			if tc.turn {
				rig.handle(claim.RoleImplementer, supervise.StreamTurnStart{Claim: rig.tokens[claim.RoleImplementer]})
			}
			letGo()
			testwait.Receive(t, "the sweep to end", swept)

			if !tc.turn {
				if made := rig.replacements(); len(made) != 1 {
					t.Fatalf("the pod was replaced %d times with no turn while its record was written, want once", len(made))
				}
				rig.awaitClaim(claim.RoleTester, "its round to end with the replacement", func(c supervise.Claim) bool { return c.UpdateRound == "" })
				return
			}
			if made := rig.replacements(); len(made) != 0 {
				t.Fatalf("the pod was replaced %d times although the implementer started a turn while the record was written, want none: the last word comes after the record", len(made))
			}
			if refused := rig.rt.CallsOf("ReplacePodNotDue"); len(refused) != 1 {
				t.Fatalf("the last word refused %d replacements, want the one asked after the implementer's turn started", len(refused))
			}
			if records := rig.replacementRecords(); records != 0 {
				t.Fatalf("the store holds %d records of a replacement the last word refused, want none", records)
			}
			for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester} {
				if c := rig.claimOf(role); c.UpdateRound != podUpdateRound {
					t.Fatalf("the %s records round %q, want the round still open", role, c.UpdateRound)
				}
			}
		})
	}
}

func TestAPodTheRuntimeFindsGoneAtTheReplacementIsTold(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	rig.rt.ScriptWorkspaceWork(podUpdateIssue, roundUnpushed)
	rig.rt.FindNoPodToReplace(true)
	rig.answerRound(roundBreakingDrift, claim.RoleImplementer, claim.RoleTester)
	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester} {
		rig.awaitSwept(role, "its round to end as the replacement it made", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	}
	rig.wantToldOnce("once the runtime found no pod to replace")
	if asked := rig.rt.CallsOf("ReplacePodNoPod"); len(asked) != 1 {
		t.Fatalf("the runtime was asked %d times for a replacement it found no pod for, want once", len(asked))
	}
	if records := rig.replacementRecords(); records != 0 {
		t.Fatalf("the store holds %d records of the replacement once its notice is queued, want none", records)
	}
}

// TestTheRoundEndsOverAPodTheRuntimeFoundAlreadyMarkedAsOverOneGone holds the ordinary round to its
// behaviour before the runtime said which branch ran: an answer of AlreadyMarked or PodGone runs no
// last word and is no error, and the round ends as it does over a pod the runtime finds gone.
func TestTheRoundEndsOverAPodTheRuntimeFoundAlreadyMarkedAsOverOneGone(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		answer func(rig *podUpdateRig)
		method string
	}{
		"already marked": {answer: func(rig *podUpdateRig) { rig.rt.FindPodAlreadyMarked(true) }, method: "ReplacePodAlreadyMarked"},
		"gone":           {answer: func(rig *podUpdateRig) { rig.rt.FindNoPodToReplace(true) }, method: "ReplacePodNoPod"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
			rig.rt.ScriptWorkspaceWork(podUpdateIssue, roundUnpushed)
			tc.answer(rig)
			rig.answerRound(roundBreakingDrift, claim.RoleImplementer, claim.RoleTester)
			for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester} {
				rig.awaitSwept(role, "its round to end as over a pod the runtime finds gone", func(c supervise.Claim) bool { return c.UpdateRound == "" })
			}
			rig.wantToldOnce("once the runtime found no pod to replace")
			if asked := rig.rt.CallsOf(tc.method); len(asked) != 1 {
				t.Fatalf("the runtime answered %s %d times, want once", tc.method, len(asked))
			}
			if refused := rig.rt.CallsOf("ReplacePodNotDue"); len(refused) != 0 {
				t.Fatalf("the runtime ran the last word %d times, want none", len(refused))
			}
			if records := rig.replacementRecords(); records != 0 {
				t.Fatalf("the store holds %d records of the replacement once its notice is queued, want none", records)
			}
		})
	}
}
