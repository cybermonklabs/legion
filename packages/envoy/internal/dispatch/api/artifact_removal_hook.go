package api

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// removeTestArtifact is POST /api/v1/artifacts/{id}/_test/remove. A browser act that uploads in
// every run removes its upload once the act is read, so later runs measure the page the first run
// measured; DELETE removes only a document that holds nothing and refuses a file or a picture.
// It takes the issue's owner lock and then the document's room lock, the order docs/persistence.go
// states. The row's delete cascades document_blocks and block_refs and states nothing, so the
// block nodes and the links and copied_from tuples out of them are stated gone under the
// removal's event; a later document at the same address must not read them as current. Lenses on
// the artifact turn stale only once the row has gone, so they are stated gone after the delete;
// a lens on a block is left to the block-index tick's stale-lens sweep (graphcensus's
// StateStaleLensesGone).
func (s *server) removeTestArtifact(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	tx, artifact, _, ok := s.beginArtifactWrite(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	defer func() { _ = tx.Rollback(ctx) }()
	if refusal := testArtifactRemovalRefusal(artifact); refusal != nil {
		s.writeHandlerError(w, r, refusal)
		return
	}
	if _, err := tx.Exec(ctx, artifactRemovalLockTimeout); err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("bound the lock waits of the removal of %s: %w", artifact.ID, err))
		return
	}
	if err := docs.LockDocumentRoom(ctx, tx, artifact.ID); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}

	fits := graphstore.AddressFits(artifact.RefKey)
	var held, lensed bool
	var removedAt time.Time
	var marks []graphstore.Tuple
	var goneNodes []graphstore.Node
	var retracted []graphstore.UncausedTuple
	if fits {
		var err error
		if _, held, err = graphstore.ReadNode[graphstore.NoAttributes](ctx, tx, graphstore.KindArtifact, artifact.RefKey); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if removedAt, err = graphstore.StatementTime(ctx, tx, graphstore.KindArtifact, artifact.RefKey); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if !held && !removedAt.After(artifact.CreatedAt) {
			removedAt = artifact.CreatedAt.Add(time.Microsecond)
		}
		if held {
			if marks, err = graphstore.CurrentOut(ctx, tx, graphstore.KindArtifact, artifact.RefKey, []string{graphstore.TupleChangedByRun}); err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
		}
		placed, err := graphstore.CurrentIn(ctx, tx, graphstore.KindArtifact, artifact.RefKey, []string{graphstore.TuplePartOf})
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		lensed = slices.ContainsFunc(placed, func(tuple graphstore.Tuple) bool { return tuple.FromKind == graphstore.KindLens })
		if artifact.Kind == "doc" {
			project, parties := graphstore.SessionScope(artifact.Project, deref(artifact.SessionID))
			record := refs.IndexedVersion{RefKey: artifact.RefKey, Writer: actor, Project: project, Parties: parties}
			if goneNodes, retracted, err = refs.RemovedDocumentBlocks(ctx, tx, record, removedAt); err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
		}
	}
	for _, rows := range testArtifactRemovalClears {
		if _, err := tx.Exec(ctx, rows.statement, artifact.ID); err != nil {
			s.writeHandlerError(w, r, fmt.Errorf("clear the %s of the removed artifact: %w", rows.what, err))
			return
		}
	}
	if err := refs.ForgetDocument(ctx, tx, artifact.ID); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var goneNode graphstore.Uncaused
	if fits {
		// An older build may have created the row without a node. Preserve that node's creation
		// before stating it gone, so a later upload at this address keeps the original maker.
		if !held {
			made := graphstore.ArtifactNode(artifact.RefKey, artifact.Project, deref(artifact.SessionID), artifact.CreatedBy, artifact.CreatedAt)
			if err := graphstore.Write(ctx, tx, []graphstore.Node{made}, nil); err != nil {
				s.writeHandlerError(w, r, fmt.Errorf("write the node of the removed artifact %s: %w", artifact.ID, err))
				return
			}
		}
		gone := graphstore.ArtifactNode(artifact.RefKey, artifact.Project, deref(artifact.SessionID), actor, removedAt)
		gone.State = graphstore.StateGone
		retractions := make([]graphstore.Tuple, len(marks))
		for index, mark := range marks {
			retractions[index] = graphstore.Tuple{
				FromKind: mark.FromKind, FromID: mark.FromID, Kind: mark.Kind, ToKind: mark.ToKind, ToID: mark.ToID,
				At: removedAt, Who: actor, Asserted: false,
			}
		}
		goneNodes = append(goneNodes, gone)
		goneNode = graphstore.PlanUncaused(goneNodes, retractions)
		goneNode.Tuples = append(goneNode.Tuples, retracted...)
		if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
			graphstore.QueueNodes(b, goneNode)
			return nil
		}); err != nil {
			s.writeHandlerError(w, r, fmt.Errorf("state the nodes of the removed artifact %s gone: %w", artifact.ID, err))
			return
		}
	}
	if _, err := tx.Exec(ctx, `delete from artifacts where id = $1`, artifact.ID); err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("remove the artifact %s: %w", artifact.ID, err))
		return
	}
	if lensed {
		lenses, err := refs.StaleLensesOn(ctx, tx, artifact.RefKey)
		if err == nil {
			_, err = graphstore.WriteState(ctx, tx, lenses, graphstore.StateGone, removedAt.UTC(), actor)
		}
		if err != nil {
			s.writeHandlerError(w, r, fmt.Errorf("state the lenses on the removed artifact %s gone: %w", artifact.ID, err))
			return
		}
	}
	if err := docs.AnnounceDocumentRemoved(ctx, tx, artifact.ID); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	event, err := s.appendCausingEvent(ctx, tx, ownerForArtifact(artifact).event(
		"artifact.removed", actor, map[string]any{"artifact": artifact},
	), goneNode)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := tx.Commit(ctx); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.publish(ctx, event)
	// Close after commit and despite a disconnected caller: no room may keep the deleted row's
	// pending writes. A failure to close cannot undo the committed removal.
	if err := s.deps.Docs.Evict(context.WithoutCancel(ctx), artifact.ID); err != nil {
		slog.Error("dispatch: close the editor room of a removed artifact", "artifact", artifact.ID, "error", err)
	}
	w.WriteHeader(http.StatusNoContent)
}

// testArtifactRemovalRefusal answers the refusal of the artifacts the test hook does not remove,
// under the codes the removal of an untouched document answers them with (artifactRowIsUntouched):
// a document that plays a role and the issue's spec, a project's document, whose events are its
// own so its artifact.removed would name the row this removal deletes, and an artifact of an
// agent's conversation. A written document and a file or a picture of an issue it removes.
func testArtifactRemovalRefusal(artifact model.Artifact) error {
	switch {
	case artifact.SessionID != nil:
		return errorf(apicode.ArtifactAgentOwned,
			"artifact %s (%s) belongs to agent %s's conversation; an artifact of a conversation is not removed",
			artifact.Slug, artifact.Name, *artifact.SessionID)
	case artifact.Role != "":
		return errorf(apicode.ArtifactNotUntouched, "artifact %s (%s) is not removed: it plays the %s role",
			artifact.Slug, artifact.Name, artifact.Role)
	case isSpecDocument(artifact):
		return errorf(apicode.ArtifactNotUntouched, "artifact %s (%s) is not removed: it is the issue's spec",
			artifact.Slug, artifact.Name)
	case artifact.IssueKey == nil:
		return projectDocumentRemovalRefusal(artifact)
	}
	return nil
}

// testArtifactRemovalClears are the rows keyed by the artifact that its row's delete does not
// cascade: the first four carry foreign keys without a cascade, which would refuse the delete, and
// the rest carry no foreign key, so they would outlive it. document_search_backfill's artifact_id
// is the search fill's cursor, not a record of the document, so it stays. Asks, comments, events
// and reviews are left out on purpose: their foreign keys refuse the removal rather than let a
// test's cleanup take another object's work.
var testArtifactRemovalClears = [...]struct {
	what      string
	statement string
}{
	{what: "versions", statement: `delete from artifact_versions where artifact_id = $1`},
	{what: "stored updates", statement: `delete from doc_updates where artifact_id = $1`},
	{what: "snapshots", statement: `delete from doc_snapshots where artifact_id = $1`},
	{what: "checkpoints", statement: `delete from doc_checkpoints where artifact_id = $1`},
	{what: "search rows", statement: `delete from document_search where artifact_id = $1`},
	{what: "compaction owed", statement: `delete from doc_compaction_owed where artifact_id = $1`},
	{what: "search terms owed", statement: `delete from search_term_queue where artifact_id = $1`},
	{what: "inbox threads", statement: `delete from user_threads where artifact_id = $1`},
}
