package core

import (
	"context"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/writequeue"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func (s *Server) QueueEvent(queue WriteQueue, event model.Event) (*model.Event, error) {
	return s.QueueStampedEvent(queue, event, "", "")
}

func (s *Server) QueueStampedEvent(queue WriteQueue, event model.Event, fromKind, fromID string) (*model.Event, error) {
	return s.QueueLoggedEvent(queue, event, nil, fromKind, fromID)
}

func (s *Server) QueueLoggedEvent(queue WriteQueue, event model.Event, logins *events.Logins, fromKind, fromID string) (*model.Event, error) {
	appended := new(model.Event)
	return appended, queue.Queue(func(b *store.WriteBatch) error {
		return s.QueueLoggedEventOn(b, event, logins, fromKind, fromID, func(written model.Event) { *appended = written })
	})
}

func (s *Server) QueueLoggedEventOn(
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

func (s *Server) PlanPendingItem(
	ctx context.Context, tx pgx.Tx, writer model.Actor, kind refs.ItemKind, itemID, body string,
	source refs.PendingSource, at time.Time, cites bool, read *ItemReads,
) (model.ReferenceChanges, writequeue.Step, error) {
	return s.PlanItemWrite(ctx, tx, writer, kind, itemID, body, refs.NewPendingDocument(string(kind), source), at, cites, nil, nil, read)
}

// ItemEdit is what an edit or a delete by Actor replaces.
type ItemEdit struct {
	Previous string
	Actor    model.Actor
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
	edited *ItemEdit,
	read *ItemReads,
) (model.ReferenceChanges, writequeue.Step, error) {
	index, err := read.ItemIndex(ctx, tx, kind, itemID)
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
	if edited != nil && kind == refs.ItemComment {
		if indexing, err = indexing.Replacing(edited.Previous, edited.Actor); err != nil {
			return model.ReferenceChanges{}, nil, err
		}
	}
	var replacement refs.Replacement
	var changes model.ReferenceChanges
	if cites {
		found := text.Refs(located)
		moved := indexing.Moved()
		if edited != nil {
			moved = slices.Concat(moved, refs.EditedTargets(edited.Previous, body, s.Deps.Origins, found))
		}
		held, err := read.HeldTargets(ctx, tx, string(kind), itemID)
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
