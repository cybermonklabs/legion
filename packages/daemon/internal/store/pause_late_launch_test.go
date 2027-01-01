package store

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// A stop whose launch obligation comes after the resume queues that launch itself (QueueLatePauseLaunchTx), and it
// queues none for a claim that is over: the pause owes an over claim no launch. The daemon asks the task roster for
// a new read whenever it queues none (projectPause.launchOwed), so this is the one place that judges the claim over.
// A claim of an issue still in the workflow gets its launch, which shows the rig can queue one.
func TestALatePauseLaunchOfAnOverClaimQueuesNothing(t *testing.T) {
	t.Parallel()
	for name, over := range map[string]bool{"a claim of an issue in the workflow": false, "an over claim": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			st := migratedStore(t)
			const issue = "LEGION-209"
			token := claim.Token("legion-legion-legion-209-implementer")
			if _, err := st.Pool().Exec(ctx, `insert into issues (key, project, tree, title, phase, generation, status, rank, last_dispatch_seq)
				values ($1, 'LEGION', 'LEGION-208', 'Late launch', 'implementing', 1, 'in_progress', 'A', 1)`, issue); err != nil {
				t.Fatalf("seed %s: %v", issue, err)
			}
			if _, err := st.PutClaim(ctx, supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-208", Issue: issue,
				Role: claim.RoleImplementer, Generation: 1, State: supervise.StateQueued}); err != nil {
				t.Fatalf("seed claim %s: %v", token, err)
			}
			pause, _ := pauseLegion(t, st, pausedAt)
			if _, err := st.Resume(ctx, ResumeRequest{Project: "LEGION", By: PauseActor{Kind: PauseByOperator}, At: pausedAt.Add(time.Minute)}); err != nil {
				t.Fatalf("resume pause %d: %v", pause.ID, err)
			}
			if over {
				if _, err := st.Pool().Exec(ctx, `update issues set status = 'done' where key = $1`, issue); err != nil {
					t.Fatalf("close %s: %v", issue, err)
				}
			}
			if got := pauseCount(t, st, `select count(*) from claims where token = $1 and over`, string(token)); got != map[bool]int{false: 0, true: 1}[over] {
				t.Fatalf("the claim %s is over in %d rows, want over: %t", token, got, over)
			}
			before := pauseCount(t, st, `select count(*) from outbox where issue = $1`, issue)
			var late *PauseLaunch
			inTx(t, st, func(tx pgx.Tx) error {
				ended, err := LockPauseTx(ctx, tx, pause.ID)
				if err != nil {
					return err
				}
				stop := PauseStopClaim{Claim: token, Tree: "LEGION-208", Issue: issue, Role: claim.RoleImplementer, Generation: 1}
				if _, err := OwePauseLaunchTx(ctx, tx, ended, stop, pausedAt.Add(2*time.Minute)); err != nil {
					return err
				}
				late, err = QueueLatePauseLaunchTx(ctx, tx, ended, token, func(p Pause, owed PauseLaunch) (PauseRow, error) {
					return pauseStopRow(p, PauseStopClaim{Claim: owed.Claim, Tree: owed.Tree, Issue: owed.Issue, Role: owed.Role, Generation: owed.Generation})
				}, pausedAt.Add(2*time.Minute))
				return err
			})
			queued := pauseCount(t, st, `select count(*) from outbox where issue = $1`, issue) - before
			if over && (late != nil || queued != 0) {
				t.Fatalf("the late launch of the over claim %s = %+v with %d rows queued, want none: the pause owes an over claim no launch", token, late, queued)
			}
			if !over && (late == nil || !late.Recorded || queued != 1) {
				t.Fatalf("the late launch of %s = %+v with %d rows queued, want its recorded start queued", token, late, queued)
			}
		})
	}
}
