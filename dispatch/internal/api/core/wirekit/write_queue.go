package wirekit

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/platform/writequeue"
	"github.com/cybermonklabs/legion/dispatch/internal/refs"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/text"
)

type WriteQueue interface {
	Queue(step writequeue.Step) error
	ReadContext(ctx context.Context) context.Context
}

func QueueExec(queue WriteQueue, sql string, args ...any) error {
	return queue.Queue(func(b *store.WriteBatch) error {
		b.Queue("", sql, args...)
		return nil
	})
}

type ItemReads struct {
	Index refs.ItemIndex `json:"-" dispatch:"private"`
	Held  []refs.Target  `json:"-" dispatch:"private"`
}

func (r *ItemReads) ItemIndex(ctx context.Context, tx pgx.Tx, kind refs.ItemKind, itemID string) (refs.ItemIndex, error) {
	if r != nil {
		return r.Index, nil
	}
	return refs.ReadItemIndex(ctx, tx, kind, itemID)
}

func (r *ItemReads) HeldTargets(ctx context.Context, tx pgx.Tx, fromKind, fromID string) ([]refs.Target, error) {
	if r != nil {
		return r.Held, nil
	}
	return refs.HeldTargets(ctx, tx, fromKind, fromID)
}

func PlanHeldReferences(ctx context.Context, tx pgx.Tx, held []refs.Target, fromKind, fromID string, found []text.Ref, moved []refs.Target) (refs.Replacement, model.ReferenceChanges, error) {
	replacement := refs.PlanReplaceFrom(held, fromKind, fromID, found, nil)
	changes, err := refs.CountedChanges(ctx, tx, slices.Concat(replacement.Changed(), moved))
	if err != nil {
		return refs.Replacement{}, model.ReferenceChanges{}, err
	}
	return replacement, changes, nil
}

func AppendedEvents(events ...*model.Event) []model.Event {
	appended := make([]model.Event, len(events))
	for index, event := range events {
		appended[index] = *event
	}
	return appended
}
