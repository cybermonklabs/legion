package daemon

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
)

func (f *secondDeathRepair) markRecovery(notice string) {
	f.t.Helper()
	tag, err := f.st.Pool().Exec(f.ctx, `update task_agent_launches set recovery_notice = $4
		where issue = $1 and task_key = $2 and launch = $3`, custodyTestIssue, secondDeathTask, 3, notice)
	if err != nil || tag.RowsAffected() != 1 {
		f.t.Fatalf("mark the third reservation with %q: %d rows, %v", notice, tag.RowsAffected(), err)
	}
}

// Calibration of the authority the claim's advanced generation no longer carries: the same claim,
// the same advanced generation, the same unbound reservation and the same standalone notice, with
// only the reservation's recorded notice changed. An advance this reservation did not own leaves
// that record empty or naming something else, and neither starts anything.
func TestANativeTaskRecoveryReplacementStartsOnlyForItsOwnRecordedNotice(t *testing.T) {
	t.Parallel()
	f := newSecondDeathRepair(t)
	starts := f.starts()
	f.writes.arm(f.dead.Generation)
	if err := f.w.launchSelectedTask(f.ctx, f.snapshot, f.slot); !errors.Is(err, errTaskLaunchHeld) || errors.Is(err, runtime.ErrProjectReleased) {
		t.Fatalf("advance the claim's generation through a stopped launch write: %v, want the issue stop's own error, not %v", err, runtime.ErrProjectReleased)
	}
	f.stop("")
	reserved, advanced := f.latest(), f.persisted()
	if reserved.Launch != 3 || reserved.RecoveryNotice != f.notice || reserved.ProcessGeneration != 0 ||
		advanced.Generation <= f.dead.Generation || advanced.Locator != nil || !advanced.ProcessEndedAt().IsZero() {
		t.Fatalf("the third reservation records %q and stands %+v at claim generation %d (locator %v), "+
			"want the notice %q on an unbound reservation and a claim past generation %d with no process and no end",
			reserved.RecoveryNotice, reserved, advanced.Generation, advanced.Locator, f.notice, f.dead.Generation)
	}

	for _, mark := range []string{"", f.notice + "-other"} {
		f.markRecovery(mark)
		if err := f.w.launchSelectedTask(f.ctx, f.snapshot, f.slot); err != nil {
			t.Fatalf("a third reservation recording %q: %v, want a silent refusal", mark, err)
		}
		held, c := f.latest(), f.persisted()
		if held.ProcessGeneration != 0 || held.ProcessLocator != nil || held.EndedAt != nil ||
			f.starts() != starts || c.Generation != advanced.Generation || c.Locator != nil ||
			c.Pending == nil || c.Pending.ID != f.notice {
			t.Fatalf("a third reservation recording %q started launch=%+v at claim generation %d (locator %v, pending %+v) "+
				"with %d starts, want nothing: the claim's advanced generation carries no authority of its own",
				mark, held, c.Generation, c.Locator, c.Pending, f.starts()-starts)
		}
	}

	f.markRecovery(f.notice)
	f.reconcile("start launch three for the notice this reservation records")
	third, after := f.latest(), f.persisted()
	if third.Launch != 3 || third.BindingID != reserved.BindingID || third.ProcessGeneration != after.Generation ||
		third.ProcessLocator == nil || f.starts() != starts+1 || after.Locator == nil ||
		after.Pending == nil || after.Pending.ID != f.notice || !slices.Equal(f.client.retired, []uint64{1, 2}) {
		t.Fatalf("with its own notice recorded again launch=%+v claim generation=%d locator=%v pending=%+v starts=%d retired=%v, "+
			"want launch three started once under the same reservation",
			third, after.Generation, after.Locator, after.Pending, f.starts()-starts, f.client.retired)
	}
}

func TestANativeTaskRecoversItsNoticeAfterAnUnstartedCheckout(t *testing.T) {
	t.Parallel()
	f := newSecondDeathRepair(t)
	starts := f.starts()
	f.rig.rt.ScriptResume(fake.SpawnResult{Err: missingCheckoutRevision(secondDeathHead)})
	f.reconcile("retry the actual ended process while its checkout is obstructed")
	failed, c := f.latest(), f.persisted()
	if failed.Launch != 3 || failed.RecoveryNotice != f.notice || failed.EndedAt == nil ||
		failed.ProcessGeneration != 0 || failed.ProcessLocator != nil || failed.Session != "" ||
		c.Pending == nil || c.Pending.ID != f.notice || c.Locator != nil || f.starts() != starts+1 ||
		!slices.Equal(f.client.retired, []uint64{1, 2, 3}) {
		t.Fatalf("the obstructed reservation did not end with no process and preserve the same notice: launch=%+v claim=%+v retirements=%v",
			failed, c, f.client.retired)
	}
	ended, err := f.st.ReadTaskLaunch(f.ctx, f.second.TaskLaunch, f.team)
	if err != nil || ended.EndedAt == nil || !ended.EndedAt.Equal(f.dead.ProcessEnded.At) ||
		ended.ProcessGeneration != f.dead.Generation || ended.ProcessLocator == nil ||
		ended.ProcessLocator.Incarnation != f.dead.ProcessEnded.Incarnation {
		t.Fatalf("the failed reservation changed the original process end: %+v (%v)", ended, err)
	}

	f.markRecovery(f.notice + "-other")
	f.reconcile("leave a reservation whose prior end names a different notice unstarted")
	held := f.latest()
	if held.Launch != 4 || held.ProcessGeneration != 0 || held.ProcessLocator != nil || f.starts() != starts+1 {
		t.Fatalf("a foreign notice started process %+v (%d calls)", held, f.starts()-starts)
	}

	f.markRecovery(f.notice)
	f.reconcile("recover the exact notice once the checkout can reopen")
	replacement, current := f.latest(), f.persisted()
	if replacement.Launch != 4 || replacement.BindingID != held.BindingID || replacement.RecoveryNotice != f.notice ||
		replacement.ProcessGeneration <= c.Generation || replacement.ProcessLocator == nil || f.starts() != starts+2 ||
		current.Pending == nil || current.Pending.ID != f.notice {
		t.Fatalf("launch four failed to use the original recovery notice: launch=%+v generation=%d pending=%+v starts=%d",
			replacement, current.Generation, current.Pending, f.starts()-starts)
	}
}

func (d *repairDispatch) EndTaskCheckoutMismatch(ctx context.Context, key claim.TaskLaunch, proof claim.TaskLaunchProof) (report.Retirement, error) {
	saved, err := d.store.ReadTaskLaunch(ctx, key, proof.TeamRun)
	if err != nil {
		return report.Retirement{}, err
	}
	if saved.TaskLaunchProof != proof || saved.EndedAt == nil || saved.ProcessGeneration != 0 ||
		saved.ProcessLocator != nil || saved.Session != "" {
		return report.Retirement{}, errors.New("the reported checkout mismatch has no matching no-process end")
	}
	if !slices.Contains(d.retired, key.Launch) {
		d.retired = append(d.retired, key.Launch)
	}
	return report.Retirement{Result: report.CheckoutMismatch}, nil
}
