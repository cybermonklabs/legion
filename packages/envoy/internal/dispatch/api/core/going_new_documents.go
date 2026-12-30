package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

const (
	GoingDocumentGone = "the document no longer exists"

	GoingDocumentClosed = "kept; its issue is closed"

	GoingDocumentRetired = "kept; the document was retired"
)

func (b *PlanBackend) newDocumentWords(ctx context.Context, args goingPostArguments) (goingplan.Words, error) {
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
		issue, err := b.IssueForAPI(ctx, args.text("issue"))
		if err != nil {
			return goingplan.Words{}, err
		}
		words.Item, words.Issue = issue.Key, issue.Key
		words.Call.Path = "/api/v2/issues/" + url.PathEscape(issue.Key) + "/artifacts"
	case args.text("project") != "" && args.text("issue") == "":
		project, err := b.ProjectForAPI(ctx, args.text("project"))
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
	words.Call.Method, words.Call.Body = http.MethodPost, GoingValue(body)
	return words, nil
}

func (b *PlanBackend) newDocumentPermitted(ctx context.Context, words goingplan.Words, raw map[string]any) error {
	target := ArtifactTarget{Project: words.Item}
	if words.Issue != "" {
		issue, err := b.IssueForAPI(ctx, words.Issue)
		if err != nil {
			return err
		}
		if issue.ClosedAt != nil {
			return goingplan.Refusal{Reason: "a closed issue takes no new document", Plain: issue.Key + " is closed, so I put no new document on it."}
		}
		target = ArtifactTarget{IssueKey: &words.Issue}
	}
	name := strings.TrimSpace(goingPostArguments(raw).text("name"))
	switch _, err := LookupArtifactByNameOrSlug(ctx, b.Q, target, name); {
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

func goingMadeDocument(ctx context.Context, tx pgx.Tx, created bool, kind string, target ArtifactTarget, existing model.Artifact,
	precondition *model.EditPrecondition,
) (goingDocumentMade, error) {
	m := GoingMutation(ctx)
	switch {
	case m == nil:
		return nil, nil
	case m.rewrite != nil:
		return goingRewroteDocument(ctx, tx, m, created, kind, existing, precondition)
	case m.Restores != nil:
		return goingRestoredDocument(m, created, kind, existing)
	}
	owner, project := target.Project, target.Project != ""
	if target.IssueKey != nil {
		owner = *target.IssueKey
	}
	if m.post != "dispatch_artifact" || !created || kind != "doc" || target.Session != "" || owner == "" || m.Item != owner {
		return nil, ErrGoingMutation
	}
	return func(ctx context.Context, tx pgx.Tx, artifact model.Artifact, markdown string, _ *pmdoc.Node) error {
		effect := &goingplan.Effect{Kind: "document", Item: owner, Artifact: artifact.ID, Fields: []string{"document"},
			After: map[string]json.RawMessage{"name": GoingValue(artifact.Name)}}
		if project {
			effect.Owner = goingplan.OwnerProject
		}
		if artifact.Role != "" {
			effect.After["role"] = GoingValue(artifact.Role)
		}
		m.answerBody = GoingValue(struct {
			ID string `json:"id"`
		}{artifact.ID})
		return m.Keep(ctx, tx, effect, http.StatusCreated)
	}, nil
}

func GoingOnProject(effect *goingplan.Effect) bool {
	return effect.Owner == goingplan.OwnerProject
}

func (b *PlanBackend) projectDocument(ctx context.Context, artifact model.Artifact) error {
	if artifact.Project == "" || artifact.SessionID != nil || artifact.Kind != "doc" || artifact.Retired {
		return PlanTargetRefusal()
	}
	_, err := b.ProjectForAPI(ctx, artifact.Project)
	return err
}

func goingSuggestionOwner(ctx context.Context, tx pgx.Tx, comment model.Comment) (string, bool, error) {
	if comment.IssueKey != nil {
		return *comment.IssueKey, false, nil
	}
	var project *string
	if err := tx.QueryRow(ctx, `select project_key from artifacts where id = $1 and issue_key is null and session_id is null`,
		comment.Anchor.ArtifactID).Scan(&project); err != nil || project == nil {
		return "", false, ErrGoingMutation
	}
	return *project, true, nil
}
