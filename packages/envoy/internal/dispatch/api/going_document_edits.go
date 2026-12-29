package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const goingEditChanged = "kept; someone changed the edited text after the run"

type goingEditRun struct {
	Before   string `json:"before"`
	After    string `json:"after"`
	Previous string `json:"previous"`
	Next     string `json:"next"`
}

func (b *planBackend) observeRewrite(ctx context.Context, issue model.Issue, artifact model.Artifact, base goingDocumentBase,
	edits []goingplan.BlockEdit, summary string,
) (goingplan.Observation, error) {
	for _, edit := range edits {
		if itemblocks.CheckDecisionBlocks("edits", edit.After) != nil {
			return goingplan.Observation{}, goingplan.Refusal{Reason: "the command bar writes no ask block into a document, because an ask block there opens an ask to people"}
		}
	}
	found, err := b.server.deps.Docs.RewriteBlocks(ctx, artifact.ID, docsBlockEdits(edits))
	if err != nil {
		if docs.IsProposalRefusal(err) {
			return goingplan.Observation{}, goingplan.Refusal{Reason: err.Error()}
		}
		return goingplan.Observation{}, err
	}
	base.Token = found.Token
	if base.Approved, err = b.approvalVoided(ctx, artifact); err != nil {
		return goingplan.Observation{}, err
	}
	title := "Edit " + artifact.Name
	if isSpecDocument(artifact) {
		title = "Edit the spec"
	}
	after := goingplan.BlockEditsAfter{Title: title, Summary: summary, VoidsApproval: base.Approved, Project: artifact.Project}
	return blockEditsShown(issue, artifact, base, edits, found.Now, after), nil
}

func (b *planBackend) approvalVoided(ctx context.Context, artifact model.Artifact) (*goingplan.VoidedApproval, error) {
	return documentApproval(ctx, b.q, artifact)
}

func documentApproval(ctx context.Context, q queryer, artifact model.Artifact) (*goingplan.VoidedApproval, error) {
	held := artifact
	if _, err := loadArtifactHeads(ctx, q, []*model.Artifact{&held}); err != nil {
		return nil, err
	}
	approval := held.Approval
	if approval == nil || approval.State != "approved" || approval.By == nil || approval.Version == nil {
		return nil, nil
	}
	return &goingplan.VoidedApproval{By: approval.By.ID, Version: *approval.Version}, nil
}

func (b *planBackend) rewrite(ctx context.Context, artifact string, edits []goingplan.BlockEdit) (goingplan.Rewrite, error) {
	held, err := loadLiveArtifactRowByID(ctx, b.q, artifact)
	if err != nil {
		return goingplan.Rewrite{}, err
	}
	found, err := b.server.deps.Docs.RewriteBlocks(ctx, artifact, docsBlockEdits(edits))
	if err != nil {
		if docs.IsProposalRefusal(err) {
			return goingplan.Rewrite{}, goingplan.Refusal{Reason: err.Error()}
		}
		return goingplan.Rewrite{}, err
	}
	rewrite := goingplan.Rewrite{Name: held.Name, Project: held.Project, Markdown: found.Markdown, Token: found.Token,
		Before: found.Before, After: found.After, Previous: found.Previous, Next: found.Next}
	if held.IssueKey != nil {
		rewrite.Issue, rewrite.Project = *held.IssueKey, ""
	}
	return rewrite, nil
}

func goingRewroteDocument(ctx context.Context, tx pgx.Tx, m *goingRouteMutation, created bool, kind string, existing model.Artifact,
	precondition *model.EditPrecondition,
) (func(context.Context, pgx.Tx, model.Artifact, string) error, error) {
	if created || kind != "doc" || existing.ID != m.item || artifactIssueKey(existing) != m.documentIssue || m.document == nil ||
		precondition == nil || precondition.Document != m.document.Token {
		return nil, errGoingMutation
	}
	approved, err := documentApproval(ctx, tx, existing)
	if err != nil {
		return nil, err
	}
	if !sameApproval(approved, m.document.Approved) {
		return nil, errorf(apicode.PreconditionFailed, "the document's approval changed after the plan was shown")
	}
	rewrite := m.rewrite
	return func(ctx context.Context, tx pgx.Tx, artifact model.Artifact, _ string) error {
		after := map[string]json.RawMessage{"before": goingValue(rewrite.Before), "after": goingValue(rewrite.After),
			"previous": goingValue(rewrite.Previous), "next": goingValue(rewrite.Next)}
		effect := &goingplan.Effect{Kind: "document_edit", Item: rewrite.Issue, Artifact: artifact.ID, Fields: []string{"document"}, After: after}
		if effect.Item == "" {
			effect.Item, effect.Owner = rewrite.Project, goingplan.OwnerProject
		}
		return m.keep(ctx, tx, effect, http.StatusCreated)
	}, nil
}

func sameApproval(a, b *goingplan.VoidedApproval) bool {
	return a == nil && b == nil || a != nil && b != nil && *a == *b
}

func goingRestoredDocument(m *goingRouteMutation, created bool, kind string, existing model.Artifact) (func(context.Context, pgx.Tx, model.Artifact, string) error, error) {
	if created || kind != "doc" || existing.ID != m.restores.Artifact {
		return nil, errGoingMutation
	}
	return func(ctx context.Context, tx pgx.Tx, _ model.Artifact, _ string) error {
		return m.keep(ctx, tx, nil, http.StatusCreated)
	}, nil
}

func (s *server) prepareGoingEditUndo(ctx context.Context, reader *planBackend, effect *goingplan.Effect, line *goingplan.UndoLine) (goingplan.Call, *goingRouteMutation, error) {
	var run goingEditRun
	raw, _ := json.Marshal(effect.After)
	if effect.Artifact == "" || len(effect.Fields) != 1 || effect.Fields[0] != "document" || json.Unmarshal(raw, &run) != nil {
		return goingplan.Call{}, nil, errGoingMutation
	}
	m := &goingRouteMutation{item: effect.Item, fields: effect.Fields, restores: effect}
	kept := func(message string) (goingplan.Call, *goingRouteMutation, error) {
		line.Fields = append(line.Fields, goingplan.UndoField{Field: "document", Message: message})
		return goingplan.Call{}, m, nil
	}
	artifact, err := loadArtifactRowByID(ctx, reader.q, effect.Artifact)
	var missing *apiError
	switch {
	case errors.Is(err, pgx.ErrNoRows) || errors.As(err, &missing) && missing.code == apicode.ArtifactNotFound:
		return kept(goingDocumentGone)
	case err != nil:
		return goingplan.Call{}, nil, err
	case artifact.DeletedAt != nil:
		return kept(goingDocumentGone)
	case artifact.Retired:
		return kept(goingDocumentRetired)
	}
	path := "/api/v2/projects/" + url.PathEscape(artifact.Project) + "/artifacts"
	if artifact.IssueKey != nil {
		issue, err := reader.issue(ctx, *artifact.IssueKey)
		if err != nil {
			return goingplan.Call{}, nil, err
		}
		if issue.ClosedAt != nil {
			return kept(goingDocumentClosed)
		}
		path = "/api/v2/issues/" + url.PathEscape(issue.Key) + "/artifacts"
	}
	markdown, token, err := s.deps.Docs.TextWithToken(ctx, artifact.ID)
	if err != nil {
		return goingplan.Call{}, nil, err
	}
	restored, found := restoredText(markdown, run)
	if !found {
		return kept(goingEditChanged)
	}
	line.Fields = append(line.Fields, undoneGoingField("document"))
	return goingplan.Call{Method: http.MethodPost, Path: path, Body: goingValue(map[string]any{
		"name": artifact.Name, "content": restored, "precondition": map[string]string{"document": token},
		"summary": "Undo of an edit the command bar made.",
	})}, m, nil
}

func restoredText(current string, run goingEditRun) (string, bool) {
	if run.After == "" {
		junction := run.Previous + "\n\n" + run.Next
		switch {
		case run.Previous == "" && run.Next == "":
			return run.Before + "\n", strings.TrimSpace(current) == ""
		case run.Previous == "":
			if !strings.HasPrefix(current, run.Next) {
				return "", false
			}
			return run.Before + "\n\n" + current, true
		case run.Next == "":
			if !strings.HasSuffix(strings.TrimRight(current, "\n"), "\n\n"+run.Previous) && strings.TrimRight(current, "\n") != run.Previous {
				return "", false
			}
			return strings.TrimRight(current, "\n") + "\n\n" + run.Before + "\n", true
		}
		at := blockMatches(current, junction)
		if len(at) != 1 {
			return "", false
		}
		cut := at[0] + len(run.Previous) + 2
		return current[:cut] + run.Before + "\n\n" + current[cut:], true
	}
	at := blockMatches(current, run.After)
	if len(at) > 1 {
		at = slicesFilter(at, func(start int) bool {
			before, after := current[:start], current[start+len(run.After):]
			fits := run.Previous == "" && before == "" || run.Previous != "" && strings.HasSuffix(before, run.Previous+"\n\n")
			return fits && (run.Next == "" && strings.TrimRight(after, "\n") == "" || run.Next != "" && strings.HasPrefix(after, "\n\n"+run.Next))
		})
	}
	if len(at) != 1 {
		return "", false
	}
	return current[:at[0]] + run.Before + current[at[0]+len(run.After):], true
}

func blockMatches(text, run string) []int {
	var found []int
	for from := 0; from <= len(text); {
		at := strings.Index(text[from:], run)
		if at < 0 {
			break
		}
		start := from + at
		end := start + len(run)
		if (start == 0 || strings.HasSuffix(text[:start], "\n\n")) && (end == len(text) || strings.HasPrefix(text[end:], "\n")) {
			found = append(found, start)
		}
		from = start + 1
	}
	return found
}

func slicesFilter(values []int, keep func(int) bool) []int {
	var kept []int
	for _, value := range values {
		if keep(value) {
			kept = append(kept, value)
		}
	}
	return kept
}
