package workflow

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestAnUnreadableQueuedStartCountsAsAStartAndNoStop(t *testing.T) {
	t.Parallel()
	t.Run("look start", unreadableLookStartDoesNotGiveAnotherID)
	silent := aSilentImplementer()
	if !silent.answer() { t.Error("control: a silent worker without a queued start must be named") }
	silent.run.Queued = []record.QueuedSupervise{{ID: 5, Unreadable: &record.Unreadable{Why: record.UnreadableCrit}}}
	if silent.answer() { t.Error("an unreadable queued start must prevent a second silence-repair start") }
	if queuedMergerStart(silent.run) == nil { t.Error("the cutover must treat an unreadable row as a queued merger start") }
	if queuedMergerStart(record.RoleRun{}) != nil { t.Error("control: an empty merger queue must not contain a start") }
	queued := record.QueuedSupervise{ID: 5, Unreadable: &record.Unreadable{Why: record.UnreadableCrit}}
	run := record.RoleRun{Queued: []record.QueuedSupervise{queued}}
	root := record.Issue{}
	if StopActs(queued.ID, queued.Request, 0, &root) {
		t.Error("unreadable row must not act as a stop")
	}
	if !startActs(queued, 0, phase.Merging) || !queuedStartActs(run, 0, phase.Merging) {
		t.Error("unreadable row above stop must count as a start for any phase")
	}
	if startActs(queued, 5, phase.Merging) {
		t.Error("a stop at the unreadable row must fence it")
	}
	if StartFor(run, root, 1, phase.Merging) {
		t.Error("an unreadable queued start must prevent another start")
	}
	if OwedEntry(run, root, 1) {
		t.Error("an unreadable queued start must prevent another entry")
	}
	if !queuedStart(run) || !record.NewsStartQueued(run) || !retroWakeQueued(run) {
		t.Error("unreadable row must count as a queued work, news, and retro wake start")
	}
	if !architectStartQueued(run, phase.Merging) || !queuedRowCovers(run, root, phase.Merging) {
		t.Error("unreadable row must cover the architect and worker starts")
	}
	if _, pending := ArchitectStartPending(root, 1, run); !pending {
		t.Error("unreadable row must keep the architect start pending")
	}
	now := time.Now()
	if ArchitectRelaunchOf(run, root, now, now) != RelaunchNext {
		t.Error("unreadable row must count as the architect's next relaunch")
	}
}

func unreadableLookStartDoesNotGiveAnotherID(t *testing.T) {
	t.Parallel()
	rig := newCheckRig(t)
	issue := lookBootChild()
	check := lookBootCheck()
	err := store.Transact(context.Background(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		row := record.OutboxRow{Issue: issue.Key, Kind: record.OutboxKindSupervise, NextAt: time.Now(),
			Payload: json.RawMessage(`{"op":"start","role":"tester","checkLook":1,"crit":["future"]}`)}
		if err := record.NewStore().Enqueue(ctx, tx, row); err != nil { return err }
		other, err := rig.engine.lookTaskGivesAnotherID(ctx, tx, &issue, &check)
		if err != nil { return err }
		if other { t.Error("an unreadable queued start must not cause the boot to issue another ID") }
		return nil
	})
	if err != nil { t.Fatal(err) }
}
