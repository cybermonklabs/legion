package evaladapter

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/evals/ports"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type documents struct {
	service docs.API
	broker  *events.Broker
}

func Documents(service docs.API, broker *events.Broker) ports.Documents {
	return &documents{service: service, broker: broker}
}

func (d *documents) Join(ctx context.Context, tx pgx.Tx) (context.Context, ports.Ledger) {
	return d.service.Join(ctx, tx)
}

func (d *documents) LockProjectArtifacts(ctx context.Context, tx pgx.Tx, project string) error {
	return docs.LockProjectArtifacts(ctx, tx, project)
}

func (d *documents) Blocks(ctx context.Context, id string) (ports.Blocks, error) {
	blocks, err := d.service.Blocks(ctx, id)
	return blockView(blocks), err
}

func (d *documents) TextWithBlocks(ctx context.Context, id string) (string, ports.Blocks, error) {
	markdown, blocks, err := d.service.TextWithBlocks(ctx, id)
	return markdown, blockView(blocks), err
}

type blockView []model.ArtifactBlock

func (b blockView) Len() int { return len(b) }

func (b blockView) Has(id string) bool {
	return slices.ContainsFunc(b, func(block model.ArtifactBlock) bool {
		return block.ID == id || slices.Contains(block.DescendantIDs, id)
	})
}

func (b blockView) Range(id string) (int, int, bool) {
	index := slices.IndexFunc(b, func(block model.ArtifactBlock) bool { return block.ID == id })
	if index < 0 {
		return 0, 0, false
	}
	return b[index].From, b[index].To, true
}

type documentEdits struct {
	service docs.API
	ops     []model.EditOp
	inline  [3]model.EditOp
}

func (d *documents) NewEdits() ports.Edits {
	edits := &documentEdits{service: d.service}
	edits.ops = edits.inline[:0]
	return edits
}

func (e *documentEdits) Insert(after, markdown string) {
	e.ops = append(e.ops, model.EditOp{Op: "insert", After: after, Markdown: markdown})
}

func (e *documentEdits) Delete(block string) {
	e.ops = append(e.ops, model.EditOp{Op: "delete", Block: block})
}

func (e *documentEdits) Apply(ctx context.Context, id string, actor dispatchwire.ActorRecord) (int, bool, error) {
	outcome, err := e.service.ApplyOps(ctx, id, e.ops, model.Actor{ActorRecord: actor}, nil)
	return outcome.Applied, outcome.Changed, err
}

type documentWrite struct {
	*documents
	ledger ports.Ledger
	events []*model.Event
	settle []string
}

func (d *documents) NewWrite(ledger ports.Ledger) ports.DocumentWrite {
	return &documentWrite{documents: d, ledger: ledger}
}

func (w *documentWrite) Create(ctx context.Context, project *string, slug, name, markdown string, actor dispatchwire.ActorRecord) error {
	requestActor := model.Actor{ActorRecord: actor}
	artifact, written, err := docs.CreateDocument(ctx, w.documents.service, docs.NewArtifact{
		Project: project, RefPrefix: *project, Slug: slug, Name: name, CreatedBy: requestActor,
	}, markdown)
	if err != nil {
		return &ports.DocumentError{Stage: ports.DocumentCreate, Err: err}
	}
	if err := w.queueEvent(artifact.ID, model.Event{
		ArtifactID: &artifact.ID, Type: "artifact.created", Actor: requestActor,
		Payload: docs.ArtifactCreatedEventPayload(artifact, written.Changes),
	}, written.Blocks, written.Node); err != nil {
		return err
	}
	if written.OwesSettlement {
		w.owesSettlement(artifact.ID)
	}
	return nil
}

func (w *documentWrite) Edit(ctx context.Context, id, name string, edits ports.Edits, actor dispatchwire.ActorRecord) error {
	applied, changed, err := edits.Apply(ctx, id, actor)
	if err != nil {
		return &ports.DocumentError{Stage: ports.DocumentEdit, Err: err}
	}
	if applied > 0 {
		w.owesSettlement(id)
	}
	if !changed {
		return nil
	}
	requestActor := model.Actor{ActorRecord: actor}
	written, err := w.documents.service.SnapshotVersion(ctx, id, requestActor)
	if err != nil {
		return &ports.DocumentError{Stage: ports.DocumentVersion, Err: err}
	}
	if !written.Wrote {
		return nil
	}
	return w.queueEvent(id, model.Event{
		ArtifactID: &id, Type: "artifact.version", Actor: requestActor,
		Payload: docs.ArtifactVersionEventPayload(id, name, written.Version, nil, written.Changes),
	}, written.Blocks)
}

func (w *documentWrite) queueEvent(id string, event model.Event, caused ...graphstore.Uncaused) error {
	appended := new(model.Event)
	if err := w.ledger.Queue(func(b *store.WriteBatch) error {
		if err := w.documents.broker.QueueAppend(b, event, func(written model.Event) { *appended = written }); err != nil {
			return err
		}
		refs.QueueStamp(b, "artifact", id)
		for _, stated := range caused {
			graphstore.QueueCaused(b, stated, graphstore.LatestEvent)
		}
		return nil
	}); err != nil {
		return err
	}
	w.events = append(w.events, appended)
	return nil
}

func (w *documentWrite) owesSettlement(id string) {
	if !slices.Contains(w.settle, id) {
		w.settle = append(w.settle, id)
	}
}

func (w *documentWrite) Committed() {
	for _, id := range w.settle {
		w.documents.service.ScheduleSettlement(id)
	}
	for _, event := range w.events {
		w.documents.broker.Publish(*event)
	}
}
