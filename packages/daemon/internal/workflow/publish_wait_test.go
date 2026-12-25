package workflow

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestEachChangeOfTheWaitIsDueAtOnce(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	rig.seedRoot(phase.Merging, "retro")
	rig.mergeRoot()

	rows := issueOutboxOf(t, rig.pool, waitRoot, string(record.OutboxKindCloseWaitPublish))
	if len(rows) != 1 {
		t.Fatalf("the close_wait_publish rows after the merge = %+v, want the entry's one", rows)
	}
	backoff := rig.now.Add(2 * time.Minute)
	if _, err := rig.pool.Exec(t.Context(), "update outbox set next_at = $2 where id = $1", rows[0].id, backoff); err != nil {
		t.Fatalf("stand the publish row on its backoff: %v", err)
	}

	rig.read(waitRoot, answerOf(waitRoot, nil, failing("c-after", waitRootMerge)))

	after := issueOutboxOf(t, rig.pool, waitRoot, string(record.OutboxKindCloseWaitPublish))
	if len(after) != 1 {
		t.Fatalf("the close_wait_publish rows after the read = %+v, want one: a waiting row stands for every change", after)
	}
	if after[0].nextAt.After(rig.now) {
		t.Fatalf("the publish row is due at %s, after the change at %s; want it due at once, or the version Dispatch holds is one the record no longer does",
			after[0].nextAt, rig.now)
	}
}

func TestAWithdrawalsVersionIsDueAtOnce(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	rig.seedRoot(phase.Merging, "retro")
	owedMerger(t, rig)
	rig.mergeRoot()
	defect := rig.seedDefect(waitRoot, "The page is blank after a save.")
	rig.read(waitRoot, answerOf(waitRoot, nil, noResult("c-after", waitRootMerge)))
	rows := issueOutboxOf(t, rig.pool, waitRoot, string(record.OutboxKindCloseWaitPublish))
	if len(rows) != 1 {
		t.Fatalf("the close_wait_publish rows = %+v, want one", rows)
	}
	rig.dueAt(rows[0].id, rig.now.Add(2*time.Minute))

	rig.withdraw(waitRoot, defect, "same as the merged fix")

	rig.stands(waitRoot, phase.Verifying, "testing")
	if withdrawn := rig.stored(waitRoot).Withdrawn; len(withdrawn) != 1 || withdrawn[0].ID != defect {
		t.Fatalf("the stored wait's withdrawals after the withdrawal = %+v, want defect %d's alone", withdrawn, defect)
	}
	after := issueOutboxOf(t, rig.pool, waitRoot, string(record.OutboxKindCloseWaitPublish))
	if len(after) != 1 {
		t.Fatalf("the close_wait_publish rows after the withdrawal = %+v, want one: a waiting row stands for every change", after)
	}
	if after[0].nextAt.After(rig.now) {
		t.Fatalf("the publish row is due at %s, after the withdrawal at %s; want it due at once, or Dispatch shows the withdrawal only when the backoff runs out",
			after[0].nextAt, rig.now)
	}
}

func TestACloseMakesTheWaitingRowDueAndQueuesNoSecond(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	rig.seedRoot(phase.Merging, "retro")
	owedMerger(t, rig)
	rig.mergeRoot()
	defect := rig.seedDefect(waitRoot, "The page is blank after a save.")
	rig.read(waitRoot, answerOf(waitRoot, nil, passing("c-after", waitRootMerge)))
	rows := issueOutboxOf(t, rig.pool, waitRoot, string(record.OutboxKindCloseWaitPublish))
	if len(rows) != 1 {
		t.Fatalf("the close_wait_publish rows = %+v, want one", rows)
	}
	rig.dueAt(rows[0].id, rig.now.Add(2*time.Minute))

	rig.withdraw(waitRoot, defect, "same as the merged fix")

	rig.stands(waitRoot, phase.Done, "done")
	after := issueOutboxOf(t, rig.pool, waitRoot, string(record.OutboxKindCloseWaitPublish))
	if len(after) != 1 {
		t.Fatalf("the close_wait_publish rows after the close = %+v, want the one that waited: a second row leaves the older one's backoff holding the done write", after)
	}
	if after[0].nextAt.After(rig.now) {
		t.Fatalf("the publish row is due at %s, after the close at %s; want it due at once, or the done write waits behind it for the backoff",
			after[0].nextAt, rig.now)
	}
	if done := rig.firstID(waitRoot, "dispatch_status", "status", "done"); done == 0 || after[0].id > done {
		t.Fatalf("the done write is row %d and the publish row %d; want the publish row older, so the closed version is written while the issue is open", done, after[0].id)
	}
}

// A change of the wait while a run has claimed the publish row queues a second row, due at once,
// and leaves the claimed row to its run (publishWait, record.Store.OutboxWaiting): that run may have
// rendered the wait before the change, and its finish would leave the change no row. That holds
// whether the run's lease is live or lapsed while the run goes on, since only a settle clears the
// claim.
func TestAChangeOfTheWaitWhileARunHoldsThePublishRowQueuesASecond(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, lease string }{{"live lease", "5 minutes"}, {"lease lapsed", "-1 second"}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newWaitRig(t, "")
			rig.seedRoot(phase.Merging, "retro")
			rig.mergeRoot()
			rows := issueOutboxOf(t, rig.pool, waitRoot, string(record.OutboxKindCloseWaitPublish))
			if len(rows) != 1 {
				t.Fatalf("the close_wait_publish rows after the merge = %+v, want the entry's one", rows)
			}
			claimedAt := rig.now.Add(2 * time.Minute).UTC().Truncate(time.Microsecond)
			if _, err := rig.pool.Exec(t.Context(), `update outbox set lease_token = 'publish-run', lease_until = now() + $2::interval, next_at = $3
				where id = $1`, rows[0].id, tc.lease, claimedAt); err != nil {
				t.Fatalf("claim the publish row: %v", err)
			}

			rig.read(waitRoot, answerOf(waitRoot, nil, failing("c-after", waitRootMerge)))

			after := issueOutboxOf(t, rig.pool, waitRoot, string(record.OutboxKindCloseWaitPublish))
			if len(after) != 2 || after[0].id != rows[0].id {
				t.Fatalf("the close_wait_publish rows after the read = %+v, want row %d, which the run holds, and a second: the run may have rendered the wait before the change",
					after, rows[0].id)
			}
			if !after[0].nextAt.Equal(claimedAt) {
				t.Fatalf("the claimed row %d is due at %s after the change, want %s as the run left it: the change leaves it to its run", after[0].id, after[0].nextAt, claimedAt)
			}
			if after[1].nextAt.After(rig.now) {
				t.Fatalf("the second publish row is due at %s, after the change at %s; want it due at once", after[1].nextAt, rig.now)
			}
		})
	}
}
