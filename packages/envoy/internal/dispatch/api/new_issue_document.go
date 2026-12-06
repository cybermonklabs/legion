package api

import (
	"context"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// IssueDocumentUploadHooks keeps the upload request's checks, recovery point and answer in the
// route, at their original positions among the writer's queued operations. A seed leaves every
// hook nil. All hooks run before the commit; an error rolls every queued write back.
type IssueDocumentUploadHooks struct {
	// BeforeText checks the new row's spec writer and the request's precondition.
	BeforeText func(model.Artifact) error
	// BeforeEvent queues Idempotency-Key recovery after the first version and before its event.
	BeforeEvent func(model.Artifact, model.Version) error
	// BeforeCommit reads issue advice after the event and caused statements have been queued.
	BeforeCommit func()
	// ReadAnswer builds the answer after the write phase, inside the transaction, so a failed
	// answer read cannot leave a committed upload behind.
	ReadAnswer func(context.Context, pgx.Tx, model.Artifact, model.Version) error
}

// CreateIssueDocument is the new issue-document writer shared by api.storeArtifact's upload and
// cmd/dispatch-seed's createLiveDocument, including a large document's create before it grows.
// The caller holds the issue's owner lock, has selected a free slug and joined the document
// service's ledger; ctx is that join's context. The route keeps all request checks and answers
// in its hooks. This function queues the artifact and node, text and version, the stamped
// artifact.created and the block and document statements caused by it, and commits. It arms no
// settlement of the document: the upload route schedules one once this returns
// (storeNewIssueDocument), and the seed settles the document itself once every update it plans
// for it is stored (cmd/dispatch-seed's settleShapeDocuments), so no settlement reads a document
// the seed is still growing. It returns the event for the route's normal publish path (the seed's
// publication step publishes its events). The caller rolls the transaction back on any error.
func CreateIssueDocument(
	ctx context.Context, documents docs.API, broker *events.Broker, ledger *docs.Ledger,
	row docs.NewArtifact, markdown string, summary *string, hooks IssueDocumentUploadHooks,
) (model.Artifact, docs.WrittenText, model.Event, error) {
	row.Kind = "doc"
	artifact, node, err := docs.QueueNewArtifact(ctx, ledger, row)
	if err != nil {
		return artifact, docs.WrittenText{}, model.Event{}, err
	}
	if hooks.BeforeText != nil {
		if err := hooks.BeforeText(artifact); err != nil {
			return artifact, docs.WrittenText{}, model.Event{}, err
		}
	}
	written, err := docs.WriteDocumentText(ctx, documents, artifact.ID, markdown, row.CreatedBy, summary, true, nil)
	if err != nil {
		return artifact, written, model.Event{}, err
	}
	if hooks.BeforeEvent != nil {
		if err := hooks.BeforeEvent(artifact, written.Version); err != nil {
			return artifact, written, model.Event{}, err
		}
	}
	artifact.Versions = []model.Version{written.Version}
	event, err := queueLoggedEvent(ledger, broker, ownerForArtifact(artifact).event(
		"artifact.created", row.CreatedBy, docs.ArtifactCreatedEventPayload(artifact, written.Changes),
	), nil, "artifact", artifact.ID)
	if err != nil {
		return artifact, written, model.Event{}, err
	}
	// What the block index stated, then what the node write stated, under that event.
	if err := ledger.Queue(func(b *store.WriteBatch) error {
		graphstore.QueueCaused(b, written.Blocks, graphstore.LatestEvent)
		graphstore.QueueCaused(b, node, graphstore.LatestEvent)
		return nil
	}); err != nil {
		return artifact, written, model.Event{}, err
	}
	if hooks.BeforeCommit != nil {
		hooks.BeforeCommit()
	}
	if err := ledger.CommitReading(ctx, func(ctx context.Context, tx pgx.Tx) error {
		if hooks.ReadAnswer != nil {
			return hooks.ReadAnswer(ctx, tx, artifact, written.Version)
		}
		return nil
	}); err != nil {
		return artifact, written, model.Event{}, err
	}
	return artifact, written, *event, nil
}

// storeNewIssueDocument is storeArtifact's create of an issue's new document through
// CreateIssueDocument, its checks, recovery point, advice and answer in the writer's hooks. Once
// the write has committed it schedules the document's settlement and then publishes the event, as
// storeArtifact does for every other document it writes.
func (s *server) storeNewIssueDocument(
	w http.ResponseWriter, r *http.Request, input artifactUploadInput, writer specWriter,
	tx pgx.Tx, documentCtx context.Context, ledger *docs.Ledger, row docs.NewArtifact,
	issueStatus *string, answer uploadAnswer,
) {
	var summary *string
	if input.summary != "" {
		summary = &input.summary
	}
	var advice *writeAdvice
	var response any
	artifact, written, event, err := CreateIssueDocument(documentCtx, s.deps.Docs, s.deps.Events, ledger,
		row, string(input.content), summary, IssueDocumentUploadHooks{
			BeforeText: func(artifact model.Artifact) error {
				if err := refuseSpecWriterOfDocument(r.Context(), tx, writer, artifact); err != nil {
					return err
				}
				if input.precondition != nil {
					return uploadNoTokenRefusal(input.name)
				}
				return nil
			},
			BeforeEvent: func(artifact model.Artifact, version model.Version) error {
				return ledger.Queue(func(b *store.WriteBatch) error {
					return queueRequestKeyRecovery(r.Context(), b, uploadRecovery{ArtifactID: artifact.ID, Version: version.Number})
				})
			},
			BeforeCommit: func() {
				if issueStatus != nil {
					advice = s.writeAdvice(r.Context(), tx, routeName(r.Context()), *row.IssueKey, writer.actor, adviceAsks{}, *issueStatus, "", false)
				}
			},
			ReadAnswer: func(ctx context.Context, tx pgx.Tx, artifact model.Artifact, version model.Version) (err error) {
				response, err = answer(ctx, tx, artifact, version)
				return err
			},
		})
	if err != nil {
		s.writeUploadDocumentError(w, r, tx, err, input.name, artifact.ID)
		return
	}
	// The seeded text was written inside this transaction, which suppresses the live settlement
	// the edits path relies on; queue the closer now so the document's ask blocks are indexed and
	// its block ids repaired.
	s.deps.Docs.ScheduleSettlement(artifact.ID)
	s.publish(r.Context(), event)
	blocks := documentBlocksFor(written.ReadBack, written.Markdown)
	if advice != nil {
		advice.documentBlocks = blocks
		WriteJSON(w, http.StatusCreated, withAdvice(response, advice))
	} else if blocks != nil {
		WriteJSON(w, http.StatusCreated, withRawAdvice(response, documentWriteAdvice{documentBlocks: blocks}))
	} else {
		WriteJSON(w, http.StatusCreated, response)
	}
}
