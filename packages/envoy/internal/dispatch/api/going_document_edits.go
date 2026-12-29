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
)

const goingEditChanged = "kept; someone changed the edited text after the run"

type goingEditRun struct {
	Before        string   `json:"before"`
	After         string   `json:"after"`
	Previous      string   `json:"previous"`
	Next          string   `json:"next"`
	Blocks        []string `json:"blocks"`
	PreviousBlock string   `json:"previous_block"`
	NextBlock     string   `json:"next_block"`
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
		Before: found.Before, After: found.After, Previous: found.Previous, Next: found.Next, First: found.First, Kept: found.Kept}
	if held.IssueKey != nil {
		rewrite.Issue, rewrite.Project = *held.IssueKey, ""
	}
	return rewrite, nil
}

func goingRewroteDocument(ctx context.Context, tx pgx.Tx, m *goingRouteMutation, created bool, kind string, existing model.Artifact,
	precondition *model.EditPrecondition,
) (goingDocumentMade, error) {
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
	return func(ctx context.Context, tx pgx.Tx, artifact model.Artifact, _ string, tree *pmdoc.Node) error {
		run, err := writtenRun(tree, *rewrite)
		if err != nil {
			return err
		}
		after := map[string]json.RawMessage{"before": goingValue(run.Before), "after": goingValue(run.After),
			"previous": goingValue(run.Previous), "next": goingValue(run.Next), "blocks": goingValue(run.Blocks),
			"previous_block": goingValue(run.PreviousBlock), "next_block": goingValue(run.NextBlock)}
		effect := &goingplan.Effect{Kind: "document_edit", Item: rewrite.Issue, Artifact: artifact.ID, Fields: []string{"document"}, After: after}
		if effect.Item == "" {
			effect.Item, effect.Owner = rewrite.Project, goingplan.OwnerProject
		}
		return m.keep(ctx, tx, effect, http.StatusCreated)
	}, nil
}

func writtenRun(tree *pmdoc.Node, rewrite goingplan.Rewrite) (goingEditRun, error) {
	run := goingEditRun{Before: rewrite.Before, After: rewrite.After, Previous: rewrite.Previous, Next: rewrite.Next, Blocks: []string{}}
	if tree == nil {
		return run, errors.New("the direct edit stored no document tree")
	}
	end := len(tree.Children) - rewrite.Kept + rewrite.First
	if rewrite.First < 0 || end < rewrite.First || end > len(tree.Children) {
		return run, fmt.Errorf("the direct edit left %d blocks, not the %d it kept and its run", len(tree.Children), rewrite.Kept)
	}
	for _, block := range tree.Children[rewrite.First:end] {
		run.Blocks = append(run.Blocks, block.ID())
	}
	if rewrite.First > 0 {
		run.PreviousBlock = tree.Children[rewrite.First-1].ID()
	}
	if end < len(tree.Children) {
		run.NextBlock = tree.Children[end].ID()
	}
	return run, nil
}

func sameApproval(a, b *goingplan.VoidedApproval) bool {
	return a == nil && b == nil || a != nil && b != nil && *a == *b
}

func goingRestoredDocument(m *goingRouteMutation, created bool, kind string, existing model.Artifact) (goingDocumentMade, error) {
	if created || kind != "doc" || existing.ID != m.restores.Artifact {
		return nil, errGoingMutation
	}
	return func(ctx context.Context, tx pgx.Tx, _ model.Artifact, _ string, _ *pmdoc.Node) error {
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
	restored, token, found, err := s.restoredEdit(ctx, artifact.ID, run)
	if err != nil {
		return goingplan.Call{}, nil, err
	}
	if !found {
		return kept(goingEditChanged)
	}
	line.Fields = append(line.Fields, undoneGoingField("document"))
	return goingplan.Call{Method: http.MethodPost, Path: path, Body: goingValue(map[string]any{
		"name": artifact.Name, "content": restored, "precondition": map[string]string{"document": token},
		"summary": "Undo of an edit the command bar made.",
	})}, m, nil
}

func (s *server) restoredEdit(ctx context.Context, artifactID string, run goingEditRun) (markdown, token string, found bool, err error) {
	if len(run.Blocks) == 0 && run.PreviousBlock == "" && run.NextBlock == "" {
		markdown, token, err := s.deps.Docs.TextWithToken(ctx, artifactID)
		if err != nil || strings.TrimSpace(markdown) != "" {
			return "", "", false, err
		}
		return run.Before + "\n", token, true, nil
	}
	edits, stood := make([]docs.BlockEdit, 0, len(run.Blocks)), run.After
	switch {
	case len(run.Blocks) != 0:
		for at, block := range run.Blocks {
			edit := docs.BlockEdit{Block: block}
			if at == 0 {
				edit.After = run.Before
			}
			edits = append(edits, edit)
		}
	case run.PreviousBlock != "":
		edits, stood = append(edits, docs.BlockEdit{Block: run.PreviousBlock, After: run.Previous + "\n\n" + run.Before}), run.Previous
	default:
		edits, stood = append(edits, docs.BlockEdit{Block: run.NextBlock, After: run.Before + "\n\n" + run.Next}), run.Next
	}
	rewrite, err := s.deps.Docs.RewriteBlocks(ctx, artifactID, edits)
	switch {
	case docs.IsProposalRefusal(err):
		return "", "", false, nil
	case err != nil:
		return "", "", false, err
	}
	stands := strings.Join(rewrite.Now, "\n\n") == stood
	switch {
	case len(run.Blocks) != 0:
	case run.PreviousBlock != "":
		stands = stands && rewrite.NextID == run.NextBlock
	default:
		stands = stands && rewrite.First == 0
	}
	if !stands {
		return "", "", false, nil
	}
	return rewrite.Markdown, rewrite.Token, true, nil
}
