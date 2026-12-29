package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

const (
	goingDocumentGone      = "the document no longer exists"
	goingDocumentChanged   = "kept; someone changed the document after the run"
	goingDocumentEditing   = "kept; someone is changing the document"
	goingDocumentClosed    = "kept; its issue is closed"
	goingDocumentCommented = "kept; someone commented on the document"
	goingDocumentAsked     = "kept; someone asked a question on the document"
	goingDocumentReviewed  = "kept; someone reviewed or checked the document"
	goingDocumentCited     = "kept; something in Dispatch links to the document"
	goingDocumentOfProject = "kept; Dispatch deletes no document of a project"
	goingDocumentRenamed   = "kept; someone renamed the document"
	goingDocumentRetired   = "kept; the document was retired"
	goingDocumentRead      = "kept; someone else has read the document"
	goingDocumentPlanTaken = "kept; Legion took the document as the issue's plan"
	goingDocumentChecks    = "kept; Dispatch read the issue's checks from the document"
	goingDocumentRole      = "kept; the document's role in the issue changed"
)

func (b *planBackend) newDocumentWords(ctx context.Context, args goingPostArguments) (goingplan.Words, error) {
	if err := args.only("issue", "project", "name", "content", "summary"); err != nil {
		return goingplan.Words{}, err
	}
	name, content := strings.TrimSpace(args.text("name")), args.text("content")
	if name == "" || strings.TrimSpace(content) == "" {
		return goingplan.Words{}, goingplan.Refusal{Reason: "a new document has a name and some text"}
	}
	if itemblocks.CheckDecisionBlocks("content", content) != nil {
		return goingplan.Words{}, goingplan.Refusal{Reason: "the command bar writes no ask block into a new document, because an ask block there opens an ask to people",
			Plain: "I write no ask block into a document, because an ask block there opens an ask to people."}
	}
	kept, err := docs.SeedRendering(content)
	if err != nil {
		return goingplan.Words{}, goingplan.Refusal{Reason: "Dispatch does not keep the new document's text: " + err.Error(),
			Plain: "Dispatch cannot keep the text I wrote for " + name + ": " + err.Error() + "."}
	}
	content = kept
	var words goingplan.Words
	switch {
	case args.text("issue") != "" && args.text("project") == "":
		issue, err := b.issue(ctx, args.text("issue"))
		if err != nil {
			return goingplan.Words{}, err
		}
		words.Item, words.Issue = issue.Key, issue.Key
		words.Call.Path = "/api/v2/issues/" + url.PathEscape(issue.Key) + "/artifacts"
	case args.text("project") != "" && args.text("issue") == "":
		project, err := b.project(ctx, args.text("project"))
		if err != nil {
			return goingplan.Words{}, err
		}
		words.Item = project
		words.Call.Path = "/api/v2/projects/" + url.PathEscape(project) + "/artifacts"
	default:
		return goingplan.Words{}, goingplan.Refusal{Reason: "a new document goes on one issue or on one project"}
	}
	body := map[string]string{"name": name, "content": content}
	if summary := strings.TrimSpace(args.text("summary")); summary != "" {
		body["summary"] = summary
	}
	words.Fields = []string{"document"}
	after := map[string]any{"title": "Write " + name, "name": name, "body": content}
	if summary := strings.TrimSpace(args.text("summary")); summary != "" {
		after["summary"] = summary
	}
	if words.Issue == "" {
		after["project"], after["stays_after_undo"] = words.Item, true
	}
	words.After = after
	words.Call.Method, words.Call.Body = http.MethodPost, goingValue(body)
	return words, nil
}

func (b *planBackend) newDocumentPermitted(ctx context.Context, words goingplan.Words, raw map[string]any) error {
	target := artifactTarget{Project: words.Item}
	if words.Issue != "" {
		issue, err := b.issue(ctx, words.Issue)
		if err != nil {
			return err
		}
		if issue.ClosedAt != nil {
			return goingplan.Refusal{Reason: "a closed issue takes no new document", Plain: issue.Key + " is closed, so I put no new document on it."}
		}
		target = artifactTarget{IssueKey: &words.Issue}
	}
	name := strings.TrimSpace(goingPostArguments(raw).text("name"))
	switch _, err := lookupArtifactByNameOrSlug(ctx, b.q, target, name); {
	case err == nil:
		return goingplan.Refusal{Reason: fmt.Sprintf(
			"%s already has a document named %s; the command bar writes no new version of a document", words.Item, name),
			Plain: fmt.Sprintf("%s already has a document named %s. Give the new document another name.", words.Item, name)}
	case !errors.Is(err, pgx.ErrNoRows):
		return err
	}
	return nil
}

type goingDocumentMade func(ctx context.Context, tx pgx.Tx, artifact model.Artifact, markdown string, tree *pmdoc.Node) error

func goingMadeDocument(ctx context.Context, tx pgx.Tx, created bool, kind string, target artifactTarget, existing model.Artifact,
	precondition *model.EditPrecondition,
) (goingDocumentMade, error) {
	m := goingMutation(ctx)
	switch {
	case m == nil:
		return nil, nil
	case m.rewrite != nil:
		return goingRewroteDocument(ctx, tx, m, created, kind, existing, precondition)
	case m.restores != nil:
		return goingRestoredDocument(m, created, kind, existing)
	}
	owner, project := target.Project, target.Project != ""
	if target.IssueKey != nil {
		owner = *target.IssueKey
	}
	if m.post != "dispatch_artifact" || !created || kind != "doc" || target.Session != "" || owner == "" || m.item != owner {
		return nil, errGoingMutation
	}
	return func(ctx context.Context, tx pgx.Tx, artifact model.Artifact, markdown string, _ *pmdoc.Node) error {
		effect := &goingplan.Effect{Kind: "document", Item: owner, Artifact: artifact.ID, Fields: []string{"document"},
			After: map[string]json.RawMessage{"name": goingValue(artifact.Name)}}
		if project {
			effect.Owner = goingplan.OwnerProject
		}
		if artifact.Role != "" {
			effect.After["role"] = goingValue(artifact.Role)
		}
		m.answerBody = goingValue(struct {
			ID string `json:"id"`
		}{artifact.ID})
		return m.keep(ctx, tx, effect, http.StatusCreated)
	}, nil
}

func goingOnProject(effect *goingplan.Effect) bool {
	return effect.Owner == goingplan.OwnerProject
}

func (b *planBackend) projectDocument(ctx context.Context, artifact model.Artifact) error {
	if artifact.Project == "" || artifact.SessionID != nil || artifact.Kind != "doc" || artifact.Retired {
		return planTargetRefusal()
	}
	_, err := b.project(ctx, artifact.Project)
	return err
}

func goingSuggestionOwner(ctx context.Context, tx pgx.Tx, comment model.Comment) (string, bool, error) {
	if comment.IssueKey != nil {
		return *comment.IssueKey, false, nil
	}
	var project *string
	if err := tx.QueryRow(ctx, `select project_key from artifacts where id = $1 and issue_key is null and session_id is null`,
		comment.Anchor.ArtifactID).Scan(&project); err != nil || project == nil {
		return "", false, errGoingMutation
	}
	return *project, true, nil
}

func goingSuggestionOf(comment model.Comment, effect *goingplan.Effect) bool {
	if goingOnProject(effect) {
		return comment.IssueKey == nil && comment.Anchor != nil && comment.Anchor.ArtifactID == effect.Artifact
	}
	return comment.IssueKey != nil && *comment.IssueKey == effect.Item
}

func (s *server) prepareGoingDocumentUndo(ctx context.Context, reader *planBackend, effect *goingplan.Effect, line *goingplan.UndoLine) (goingplan.Call, *goingRouteMutation, error) {
	if effect.Artifact == "" || len(effect.Fields) != 1 || effect.Fields[0] != "document" {
		return goingplan.Call{}, nil, errGoingMutation
	}
	m := &goingRouteMutation{item: effect.Item, fields: effect.Fields, madeDocument: effect}
	artifact, err := loadArtifactRowByID(ctx, reader.q, effect.Artifact)
	var missing *apiError
	switch {
	case errors.Is(err, pgx.ErrNoRows) || errors.As(err, &missing) && missing.code == apicode.ArtifactNotFound:
		line.Fields = append(line.Fields, goingplan.UndoField{Field: "document", Message: goingDocumentGone})
		return goingplan.Call{}, m, nil
	case err != nil:
		return goingplan.Call{}, nil, err
	case artifact.DeletedAt != nil:
		line.Fields = append(line.Fields, goingplan.UndoField{Field: "document", Message: goingDocumentGone})
		return goingplan.Call{}, m, nil
	case artifact.IssueKey == nil:
		line.Fields = append(line.Fields, goingplan.UndoField{Field: "document", Message: goingDocumentOfProject})
		return goingplan.Call{}, m, nil
	}
	m.keptRejection = func(reason string) { line.Fields = []goingplan.UndoField{{Field: "document", Message: reason}} }
	line.Fields = append(line.Fields, undoneGoingField("document"))
	return goingplan.Call{Method: http.MethodDelete, Path: "/api/v2/artifacts/" + url.PathEscape(effect.Artifact)}, m, nil
}

func (s *server) goingDocumentRemoval(ctx context.Context, tx pgx.Tx, m *goingRouteMutation, artifact model.Artifact, open bool,
	login string,
) (string, error) {
	effect := m.madeDocument
	if effect == nil || effect.Artifact != artifact.ID || artifact.IssueKey == nil || *artifact.IssueKey != effect.Item ||
		artifact.Kind != "doc" || artifact.Primary || artifact.SessionID != nil {
		return "", errGoingMutation
	}
	if err := m.prepareIssueWrite(ctx, tx); err != nil {
		return "", err
	}
	var name, role string
	if err := json.Unmarshal(effect.After["name"], &name); err != nil {
		return "", errGoingMutation
	}
	if made := effect.After["role"]; made != nil && json.Unmarshal(made, &role) != nil {
		return "", errGoingMutation
	}
	switch {
	case artifact.DeletedAt != nil:
		return goingDocumentGone, nil
	case !open:
		return goingDocumentClosed, nil
	case artifact.Retired:
		return goingDocumentRetired, nil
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

func (s *server) keepGoingDocument(w http.ResponseWriter, r *http.Request, tx pgx.Tx, m *goingRouteMutation, artifact model.Artifact, open bool,
	login string,
) bool {
	ctx := r.Context()
	if m.madeDocument == nil {
		s.writeHandlerError(w, r, errGoingMutation)
		return true
	}
	if artifact.DeletedAt == nil && open {
		if err := docs.LockDocumentRoom(ctx, tx, artifact.ID); err != nil {
			s.writeHandlerError(w, r, err)
			return true
		}
	}
	reason, err := s.goingDocumentRemoval(ctx, tx, m, artifact, open, login)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return true
	}
	if reason == "" {
		return false
	}
	m.keptRejection(reason)
	if err := m.keep(ctx, tx, nil, http.StatusNoContent); err != nil {
		s.writeHandlerError(w, r, err)
		return true
	}
	if err := commitUnderBound(ctx, tx); err != nil {
		s.writeHandlerError(w, r, err)
		return true
	}
	w.WriteHeader(http.StatusNoContent)
	return true
}
