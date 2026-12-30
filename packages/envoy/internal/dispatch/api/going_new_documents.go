package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"

	"github.com/sjawhar/envoy/internal/dispatch/model"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

const (
	goingDocumentChanged = "kept; someone changed the document after the run"
	goingDocumentEditing = "kept; someone is changing the document"

	goingDocumentCommented = "kept; someone commented on the document"
	goingDocumentAsked     = "kept; someone asked a question on the document"
	goingDocumentReviewed  = "kept; someone reviewed or checked the document"
	goingDocumentCited     = "kept; something in Dispatch links to the document"
	goingDocumentOfProject = "kept; Dispatch deletes no document of a project"
	goingDocumentRenamed   = "kept; someone renamed the document"

	goingDocumentRead      = "kept; someone else has read the document"
	goingDocumentPlanTaken = "kept; Legion took the document as the issue's plan"
	goingDocumentChecks    = "kept; Dispatch read the issue's checks from the document"
	goingDocumentRole      = "kept; the document's role in the issue changed"
)

func goingSuggestionOf(comment model.Comment, effect *goingplan.Effect) bool {
	if core.GoingOnProject(effect) {
		return comment.IssueKey == nil && comment.Anchor != nil && comment.Anchor.ArtifactID == effect.Artifact
	}
	return comment.IssueKey != nil && *comment.IssueKey == effect.Item
}

func (s *server) prepareGoingDocumentUndo(ctx context.Context, reader *core.PlanBackend, effect *goingplan.Effect, line *goingplan.UndoLine) (goingplan.Call, *core.GoingRouteMutation, error) {
	if effect.Artifact == "" || len(effect.Fields) != 1 || effect.Fields[0] != "document" {
		return goingplan.Call{}, nil, core.ErrGoingMutation
	}
	m := &core.GoingRouteMutation{Item: effect.Item, Fields: effect.Fields, MadeDocument: effect}
	artifact, err := core.LoadArtifactRowByID(ctx, reader.Q, effect.Artifact)
	var missing *apicode.Refused
	switch {
	case errors.Is(err, pgx.ErrNoRows) || errors.As(err, &missing) && missing.Code == apicode.ArtifactNotFound:
		line.Fields = append(line.Fields, goingplan.UndoField{Field: "document", Message: core.GoingDocumentGone})
		return goingplan.Call{}, m, nil
	case err != nil:
		return goingplan.Call{}, nil, err
	case artifact.DeletedAt != nil:
		line.Fields = append(line.Fields, goingplan.UndoField{Field: "document", Message: core.GoingDocumentGone})
		return goingplan.Call{}, m, nil
	case artifact.IssueKey == nil:
		line.Fields = append(line.Fields, goingplan.UndoField{Field: "document", Message: goingDocumentOfProject})
		return goingplan.Call{}, m, nil
	}
	m.KeptRejection = func(reason string) { line.Fields = []goingplan.UndoField{{Field: "document", Message: reason}} }
	line.Fields = append(line.Fields, undoneGoingField("document"))
	return goingplan.Call{Method: http.MethodDelete, Path: "/api/v2/artifacts/" + url.PathEscape(effect.Artifact)}, m, nil
}

func (s *server) goingDocumentRemoval(ctx context.Context, tx pgx.Tx, m *core.GoingRouteMutation, artifact model.Artifact, open bool,
	login string,
) (string, error) {
	effect := m.MadeDocument
	if effect == nil || effect.Artifact != artifact.ID || artifact.IssueKey == nil || *artifact.IssueKey != effect.Item ||
		artifact.Kind != "doc" || artifact.Primary || artifact.SessionID != nil {
		return "", core.ErrGoingMutation
	}
	if err := m.PrepareIssueWrite(ctx, tx); err != nil {
		return "", err
	}
	var name, role string
	if err := json.Unmarshal(effect.After["name"], &name); err != nil {
		return "", core.ErrGoingMutation
	}
	if made := effect.After["role"]; made != nil && json.Unmarshal(made, &role) != nil {
		return "", core.ErrGoingMutation
	}
	switch {
	case artifact.DeletedAt != nil:
		return core.GoingDocumentGone, nil
	case !open:
		return core.GoingDocumentClosed, nil
	case artifact.Retired:
		return core.GoingDocumentRetired, nil
	case artifact.Name != name:
		return goingDocumentRenamed, nil
	case artifact.Role != role:
		return goingDocumentRole, nil
	}
	return s.goingDocumentUntouched(ctx, tx, artifact, login)
}

func (s *server) goingDocumentUntouched(ctx context.Context, tx pgx.Tx, artifact model.Artifact, login string) (string, error) {
	var versions int
	var settled int64
	if err := tx.QueryRow(ctx, `
		select count(*)::int,
		       coalesce((select latest.doc_update_version from artifact_versions latest
		                 where latest.artifact_id = $1 order by latest.number desc limit 1), 0)
		from artifact_versions v where v.artifact_id = $1
	`, artifact.ID).Scan(&versions, &settled); err != nil {
		return "", fmt.Errorf("read the versions of %s: %w", artifact.ID, err)
	}
	if versions != 1 {
		return goingDocumentChanged, nil
	}
	var comment, ask, reviewed, read, planned, checked bool
	if err := tx.QueryRow(ctx, `
		select exists(select 1 from comments c where c.artifact_id = $1 or c.anchor->>'artifact_id' = $2),
		       exists(select 1 from asks k where k.artifact_id = $1 or k.block_artifact_id = $1 or k.anchor->>'artifact_id' = $2
		              or jsonb_path_query_array(k.approval, '$."documents"[*]."artifact_id"') @> to_jsonb($2::text)),
		       exists(select 1 from artifact_reviews w where w.artifact_id = $1)
		       or exists(select 1 from check_results c where c.check_artifact_id = $1),
		       exists(select 1 from user_document_reads u where u.artifact_id = $1 and u.login <> $3),
		       exists(select 1 from workflow_tuples part
		              join workflow_tuples named on named.from_kind = part.from_kind and named.from_id = part.from_id
		                and named.kind = $5 and named.to_kind = $6 and named.to_id = $2
		              where part.to_kind = $7 and part.to_id = $4 and part.kind = $8 and part.from_kind = $9),
		       exists(select 1 from check_states c where c.issue_key = $4 and c.check_artifact_id = $1)
		       or exists(select 1 from check_state_sets c where c.issue_key = $4 and c.check_artifact_id = $1)
	`, artifact.ID, artifact.ID, login, *artifact.IssueKey, workflowstore.AttributeArtifactID, workflowstore.KindValue,
		workflowstore.KindIssue, workflowstore.RelationPartOf, workflowstore.KindPlan,
	).Scan(&comment, &ask, &reviewed, &read, &planned, &checked); err != nil {
		return "", fmt.Errorf("read what points at %s: %w", artifact.ID, err)
	}
	switch {
	case comment:
		return goingDocumentCommented, nil
	case ask:
		return goingDocumentAsked, nil
	case reviewed:
		return goingDocumentReviewed, nil
	case read:
		return goingDocumentRead, nil
	case planned:
		return goingDocumentPlanTaken, nil
	case checked:
		return goingDocumentChecks, nil
	}
	cited, err := refs.DocumentIsCited(ctx, tx, artifact.ID, artifact.RefKey)
	if err != nil {
		return "", err
	}
	if cited {
		return goingDocumentCited, nil
	}
	var editing bool
	if err := tx.QueryRow(ctx, `select exists(select 1 from doc_updates where artifact_id = $1 and version > $2)`,
		artifact.ID, settled).Scan(&editing); err != nil {
		return "", fmt.Errorf("read the unsettled edits of %s: %w", artifact.ID, err)
	}
	if editing {
		return goingDocumentEditing, nil
	}
	return "", nil
}

func (s *server) keepGoingDocument(w http.ResponseWriter, r *http.Request, tx pgx.Tx, m *core.GoingRouteMutation, artifact model.Artifact, open bool,
	login string,
) bool {
	ctx := r.Context()
	if m.MadeDocument == nil {
		s.WriteHandlerError(w, r, core.ErrGoingMutation)
		return true
	}
	if artifact.DeletedAt == nil && open {
		if err := docs.LockDocumentRoom(ctx, tx, artifact.ID); err != nil {
			s.WriteHandlerError(w, r, err)
			return true
		}
	}
	reason, err := s.goingDocumentRemoval(ctx, tx, m, artifact, open, login)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return true
	}
	if reason == "" {
		return false
	}
	m.KeptRejection(reason)
	if err := m.Keep(ctx, tx, nil, http.StatusNoContent); err != nil {
		s.WriteHandlerError(w, r, err)
		return true
	}
	if err := commitUnderBound(ctx, tx); err != nil {
		s.WriteHandlerError(w, r, err)
		return true
	}
	w.WriteHeader(http.StatusNoContent)
	return true
}
