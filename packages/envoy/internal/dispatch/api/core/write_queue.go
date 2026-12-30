package core

import (
	"context"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/writequeue"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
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

func (s *Server) QueueEvent(queue WriteQueue, event model.Event) (*model.Event, error) {
	return s.QueueStampedEvent(queue, event, "", "")
}

func (s *Server) QueueStampedEvent(queue WriteQueue, event model.Event, fromKind, fromID string) (*model.Event, error) {
	return s.QueueLoggedEvent(queue, event, nil, fromKind, fromID)
}

func (s *Server) QueueLoggedEvent(queue WriteQueue, event model.Event, logins *events.Logins, fromKind, fromID string) (*model.Event, error) {
	appended := new(model.Event)
	return appended, queue.Queue(func(b *store.WriteBatch) error {
		return s.queueLoggedEventOn(b, event, logins, fromKind, fromID, func(written model.Event) { *appended = written })
	})
}

func (s *Server) queueLoggedEventOn(
	b *store.WriteBatch, event model.Event, logins *events.Logins, fromKind, fromID string, appended func(model.Event),
) error {
	if err := s.Deps.Events.QueueAppendWithLogins(b, event, logins, appended); err != nil {
		return err
	}
	if fromKind != "" {
		refs.QueueStamp(b, fromKind, fromID)
	}
	return nil
}

func (s *Server) QueueNewAskReferences(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, ask model.Ask) (model.ReferenceChanges, error) {
	ctx = ledger.ReadContext(ctx)
	held, err := refs.AskBlockHeld(ctx, tx, ask)
	if err != nil {
		return model.ReferenceChanges{}, err
	}
	document := refs.PendingAskDocument(ask)
	reader := refs.NewReaderInScope(ctx, tx, ask.Author, "ask", ask.ID, s.Deps.Origins, document)
	indexed := refs.AskIndexedText(ask, held)
	located := reader.Mentions(indexed.Question)
	replacement, changes, err := PlanFoundReferences(ctx, tx, "ask", ask.ID, text.Refs(located), nil)
	if err != nil {
		return model.ReferenceChanges{}, err
	}
	if err := QueueReplacement(ledger, replacement); err != nil {
		return model.ReferenceChanges{}, err
	}
	return s.QueueAskParts(ctx, ledger, ask, indexed, document, ask.CreatedAt, true, changes)
}

func (s *Server) queueItemReferences(ctx context.Context, tx pgx.Tx, queue WriteQueue, writer model.Actor, kind refs.ItemKind, itemID, body string, source refs.PendingSource, at time.Time, cites bool, read *itemReads) (model.ReferenceChanges, error) {
	ctx = queue.ReadContext(ctx)
	changes, write, err := s.PlanPendingItem(ctx, tx, writer, kind, itemID, body, source, at, cites, read)
	if err != nil {
		return model.ReferenceChanges{}, err
	}
	return changes, queue.Queue(write)
}

func (s *Server) PlanPendingItem(
	ctx context.Context, tx pgx.Tx, writer model.Actor, kind refs.ItemKind, itemID, body string,
	source refs.PendingSource, at time.Time, cites bool, read *itemReads,
) (model.ReferenceChanges, writequeue.Step, error) {
	return s.PlanItemWrite(ctx, tx, writer, kind, itemID, body, refs.NewPendingDocument(string(kind), source), at, cites, nil, nil, read)
}

func (s *Server) PlanItemWrite(
	ctx context.Context,
	tx pgx.Tx,
	writer model.Actor,
	kind refs.ItemKind,
	itemID, body string,
	document *refs.PendingDocument,
	at time.Time,
	cites bool,
	carried *refs.CarriedEdit,
	edited func(found []text.Ref) []refs.Target,
	read *itemReads,
) (model.ReferenceChanges, writequeue.Step, error) {
	index, err := read.itemIndex(ctx, tx, kind, itemID)
	if err != nil {
		return model.ReferenceChanges{}, nil, err
	}
	if edited != nil {
		index = index.Edited()
	}
	var located []text.Located
	if cites {
		located = refs.NewReaderInScope(ctx, tx, writer, string(kind), itemID, s.Deps.Origins, document).Mentions(body)
	}
	indexing, err := refs.PlanItemIndex(index, kind, itemID, body, s.Deps.Origins, at, located, carried)
	if err != nil {
		return model.ReferenceChanges{}, nil, err
	}
	var replacement refs.Replacement
	var changes model.ReferenceChanges
	if cites {
		found := text.Refs(located)
		moved := indexing.Moved()
		if edited != nil {
			moved = slices.Concat(moved, edited(found))
		}
		held, err := read.heldTargets(ctx, tx, string(kind), itemID)
		if err != nil {
			return model.ReferenceChanges{}, nil, err
		}
		if replacement, changes, err = planHeldReferences(ctx, tx, held, string(kind), itemID, found, moved); err != nil {
			return model.ReferenceChanges{}, nil, err
		}
		replacement = replacement.SettlingForms()
	}
	return changes, func(b *store.WriteBatch) error {
		indexing.Queue(b)
		if cites {
			replacement.Queue(b)
		}
		return nil
	}, nil
}

type itemReads struct {
	Index refs.ItemIndex `json:"-" dispatch:"private"`
	held  []refs.Target
}

func (r *itemReads) itemIndex(ctx context.Context, tx pgx.Tx, kind refs.ItemKind, itemID string) (refs.ItemIndex, error) {
	if r != nil {
		return r.Index, nil
	}
	return refs.ReadItemIndex(ctx, tx, kind, itemID)
}

func (r *itemReads) heldTargets(ctx context.Context, tx pgx.Tx, fromKind, fromID string) ([]refs.Target, error) {
	if r != nil {
		return r.held, nil
	}
	return refs.HeldTargets(ctx, tx, fromKind, fromID)
}

func QueueReplacement(queue WriteQueue, replacement refs.Replacement) error {
	return queue.Queue(func(b *store.WriteBatch) error {
		replacement.Queue(b)
		return nil
	})
}

func PlanFoundReferences(ctx context.Context, tx pgx.Tx, fromKind, fromID string, found []text.Ref, moved []refs.Target) (refs.Replacement, model.ReferenceChanges, error) {
	held, err := refs.HeldTargets(ctx, tx, fromKind, fromID)
	if err != nil {
		return refs.Replacement{}, model.ReferenceChanges{}, err
	}
	return planHeldReferences(ctx, tx, held, fromKind, fromID, found, moved)
}

func planHeldReferences(ctx context.Context, tx pgx.Tx, held []refs.Target, fromKind, fromID string, found []text.Ref, moved []refs.Target) (refs.Replacement, model.ReferenceChanges, error) {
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
