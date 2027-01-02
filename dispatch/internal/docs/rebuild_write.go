package docs

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/persistence"

	"github.com/cybermonklabs/legion/dispatch/internal/docs/roomowner"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
)

func (p *PgVersioned) RebuildTx(ctx context.Context, tx pgx.Tx, room string, loaded persistence.Version, generation int64, seed []byte, claim roomowner.Claim) (RebuildReport, error) {
	if err := validateUpdate(seed, p.maxPendingItems); err != nil {
		return RebuildReport{}, wrapUnlessTooLarge(itemCapError(seed, p.maxPendingItems, err), "validate rebuilt document seed")
	}
	if err := lockDocumentRoom(ctx, tx, room); err != nil {
		return RebuildReport{}, err
	}
	current, err := readHistoryHead(ctx, tx, room)
	if err != nil {
		return RebuildReport{}, err
	}
	if current.head != int64(loaded) || current.generation != generation {
		cause := fmt.Sprintf("changed while it was being rebuilt (the rebuild read the history at head %d, generation %d, and the stored history stands at head %d, generation %d), by another rebuild, a prune, a delete or an edit",
			loaded, generation, current.head, current.generation)
		return RebuildReport{}, liveRebuildRefusal(ctx, tx, room, cause, readAgainFirst)
	}
	held, err := p.owners.Take(ctx, tx, claim)
	if errors.Is(err, roomowner.ErrFenced) && (p.roomBus.Connected() || p.roomBus.Alone()) {
		held, err = p.owners.TakeAgain(ctx, tx, claim)
	}
	ledgerFrom(ctx).tookOwnership(tx, held)
	if errors.Is(err, roomowner.ErrFenced) {
		return RebuildReport{}, liveRebuildRefusal(ctx, tx, room, "could not be taken for rebuild because its ownership changed or another transaction locked its ownership row, or because this process was still giving it up", readAgainFirst)
	} else if err != nil {
		return RebuildReport{}, err
	}
	if p.openElsewhere != nil && p.openElsewhere(room) {
		return RebuildReport{}, liveRebuildRefusal(ctx, tx, room, roomOpenElsewhere, askAfterTwoMinutes)
	}
	head, pending, err := p.headAfterPrune(ctx, tx, room)
	if err != nil {
		return RebuildReport{}, err
	}
	report, err := rebuildRemoves(ctx, tx, room, pending)
	if err != nil {
		return RebuildReport{}, err
	}
	report.Head = head + 1
	if err := write(ctx, tx, func(b *store.WriteBatch) error {
		for _, deletion := range documentDataDeletes {
			b.Queue("delete rebuilt document data", deletion, room)
		}
		b.Queue("seed rebuilt document", `
			insert into doc_updates (artifact_id, version, update, content_changed)
			values ($1, $2, $3, true)
		`, room, report.Head, seed)
		queueAnnounceDocumentReplacement(b, room, report.Head)
		return nil
	}); err != nil {
		return RebuildReport{}, err
	}
	handRoomSignals(ctx, tx, headSignal(room, current.generation+1, report.Head))
	ledgerFrom(ctx).replacedHistory(tx, room)
	if pending != nil {
		*pending = pendingRoom{head: report.Head, generation: current.generation + 1, deletes: pending.deletes, rebuilt: true, appended: 1, changed: true}
	}
	return report, nil
}

func rebuildRemoves(ctx context.Context, tx pgx.Tx, room string, pending *pendingRoom) (RebuildReport, error) {
	var report RebuildReport
	var ceiling *int64
	if pending != nil {
		ceiling = pending.recovered
	}
	if err := tx.QueryRow(ctx, `
		select
			(select count(*) from doc_updates where artifact_id = $1 and ($2::bigint is null or version <= $2)),
			(select count(*) from doc_snapshots where artifact_id = $1)
	`, room, ceiling).Scan(&report.RemovedUpdates, &report.RemovedSnapshots); err != nil {
		return RebuildReport{}, fmt.Errorf("count rebuilt document data: %w", err)
	}
	if pending != nil {
		if pending.rebuilt {
			report.RemovedUpdates, report.RemovedSnapshots = 0, 0
		}
		report.RemovedUpdates += pending.appended
	}
	return report, nil
}
