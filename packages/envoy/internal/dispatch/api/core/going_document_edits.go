package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type GoingEditRun struct {
	Before        string   `json:"before"`
	After         string   `json:"after"`
	Previous      string   `json:"previous"`
	Next          string   `json:"next"`
	Blocks        []string `json:"blocks"`
	PreviousBlock string   `json:"previous_block"`
	NextBlock     string   `json:"next_block"`
}

func (b *PlanBackend) observeRewrite(ctx context.Context, issue model.Issue, artifact model.Artifact, base goingDocumentBase,
	edits []goingplan.BlockEdit, summary string,
) (goingplan.Observation, error) {
	for _, edit := range edits {
		if itemblocks.CheckDecisionBlocks("edits", edit.After) != nil {
			return goingplan.Observation{}, goingplan.Refusal{Reason: "the command bar writes no ask block into a document, because an ask block there opens an ask to people",
				Plain: "I write no ask block into a document, because an ask block there opens an ask to people."}
		}
	}
	found, err := b.server.Deps.Docs.RewriteBlocks(ctx, artifact.ID, docsBlockEdits(edits))
	if err != nil {
		if docs.IsProposalRefusal(err) {
			return goingplan.Observation{}, goingplan.Refusal{Reason: err.Error()}
		}
		return goingplan.Observation{}, err
	}
	empty, err := holdsNoText(found.Markdown)
	if err != nil {
		return goingplan.Observation{}, err
	}
	if empty {
		return goingplan.Observation{}, noTextRefusal(artifact.Name, found.Runs)
	}
	base.Token = found.Token
	if base.Approved, err = b.approvalVoided(ctx, artifact); err != nil {
		return goingplan.Observation{}, err
	}
	title := "Edit " + artifact.Name
	if IsSpecDocument(artifact) {
		title = "Edit the spec"
	}
	after := goingplan.BlockEditsAfter{Title: title, Summary: summary, VoidsApproval: base.Approved, Project: artifact.Project}
	return blockEditsShown(issue, artifact, base, edits, found.Now, after), nil
}

func noTextRefusal(name string, runs []docs.RewrittenRun) error {
	took := ""
	for _, run := range runs {
		empty, err := holdsNoText(run.Before)
		if err != nil {
			return err
		}
		if !empty {
			took = ", because the edit takes all its text out"
			break
		}
	}
	return goingplan.Refusal{Reason: "a direct edit cannot leave a document with no text",
		Plain: "After that edit, " + name + " would have no text" + took + ". A direct edit leaves some text in a document. Say what it should hold instead."}
}

func holdsNoText(markdown string) (bool, error) {
	if strings.TrimSpace(markdown) == "" {
		return true, nil
	}
	tree, err := pmdoc.Parse(markdown)
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(pmdoc.TextContent(tree)) == "", nil
}

func (b *PlanBackend) approvalVoided(ctx context.Context, artifact model.Artifact) (*goingplan.VoidedApproval, error) {
	return documentApproval(ctx, b.Q, artifact)
}

func documentApproval(ctx context.Context, q Queryer, artifact model.Artifact) (*goingplan.VoidedApproval, error) {
	held := artifact
	if _, err := LoadArtifactHeads(ctx, q, []*model.Artifact{&held}); err != nil {
		return nil, err
	}
	approval := held.Approval
	if approval == nil || approval.State != "approved" || approval.By == nil || approval.Version == nil {
		return nil, nil
	}
	return &goingplan.VoidedApproval{By: approval.By.ID, Version: *approval.Version}, nil
}

func (b *PlanBackend) rewrite(ctx context.Context, artifact string, edits []goingplan.BlockEdit) (goingplan.Rewrite, error) {
	held, err := LoadLiveArtifactRowByID(ctx, b.Q, artifact)
	if err != nil {
		return goingplan.Rewrite{}, err
	}
	found, err := b.server.Deps.Docs.RewriteBlocks(ctx, artifact, docsBlockEdits(edits))
	if err != nil {
		if docs.IsProposalRefusal(err) {
			return goingplan.Rewrite{}, goingplan.Refusal{Reason: err.Error()}
		}
		return goingplan.Rewrite{}, err
	}
	rewrite := goingplan.Rewrite{Name: held.Name, Project: held.Project, Markdown: found.Markdown, Token: found.Token, Kept: found.Kept}
	for _, run := range found.Runs {
		rewrite.Runs = append(rewrite.Runs, goingplan.RewriteRun(run))
	}
	if held.IssueKey != nil {
		rewrite.Issue, rewrite.Project = *held.IssueKey, ""
	}
	return rewrite, nil
}

func goingRewroteDocument(ctx context.Context, tx pgx.Tx, m *GoingRouteMutation, created bool, kind string, existing model.Artifact,
	precondition *model.EditPrecondition,
) (goingDocumentMade, error) {
	if created || kind != "doc" || existing.ID != m.Item || artifactIssueKey(existing) != m.documentIssue || m.document == nil ||
		precondition == nil || precondition.Document != m.document.Token {
		return nil, ErrGoingMutation
	}
	approved, err := documentApproval(ctx, tx, existing)
	if err != nil {
		return nil, err
	}
	if !sameApproval(approved, m.document.Approved) {
		return nil, Errorf(apicode.PreconditionFailed, "the document's approval changed after the plan was shown")
	}
	rewrite := m.rewrite
	return func(ctx context.Context, tx pgx.Tx, artifact model.Artifact, _ string, tree *pmdoc.Node) error {
		runs, err := writtenRuns(tree, *rewrite)
		if err != nil {
			return err
		}
		after := map[string]json.RawMessage{"runs": GoingValue(runs)}
		effect := &goingplan.Effect{Kind: "document_edit", Item: rewrite.Issue, Artifact: artifact.ID, Fields: []string{"document"}, After: after}
		if effect.Item == "" {
			effect.Item, effect.Owner = rewrite.Project, goingplan.OwnerProject
		}
		return m.Keep(ctx, tx, effect, http.StatusCreated)
	}, nil
}

func writtenRuns(tree *pmdoc.Node, rewrite goingplan.Rewrite) ([]GoingEditRun, error) {
	runs := make([]GoingEditRun, 0, len(rewrite.Runs))
	total := rewrite.Kept
	for _, written := range rewrite.Runs {
		total += written.Blocks
		runs = append(runs, GoingEditRun{Before: written.Before, After: written.After, Previous: written.Previous, Next: written.Next, Blocks: []string{}})
	}
	if tree == nil {
		return nil, errors.New("the direct edit stored no document tree")
	}
	if len(tree.Children) != total {
		return nil, fmt.Errorf("the direct edit left %d blocks, not the %d it kept and wrote", len(tree.Children), total)
	}
	for at, written := range rewrite.Runs {
		end := written.Written + written.Blocks
		if written.Written < 0 || end > len(tree.Children) {
			return nil, fmt.Errorf("the direct edit wrote blocks %d to %d of %d", written.Written, end, len(tree.Children))
		}
		for _, block := range tree.Children[written.Written:end] {
			runs[at].Blocks = append(runs[at].Blocks, block.ID())
		}
		if written.Written > 0 {
			runs[at].PreviousBlock = tree.Children[written.Written-1].ID()
		}
		if end < len(tree.Children) {
			runs[at].NextBlock = tree.Children[end].ID()
		}
	}
	return runs, nil
}

func sameApproval(a, b *goingplan.VoidedApproval) bool {
	return a == nil && b == nil || a != nil && b != nil && *a == *b
}

func goingRestoredDocument(m *GoingRouteMutation, created bool, kind string, existing model.Artifact) (goingDocumentMade, error) {
	if created || kind != "doc" || existing.ID != m.Restores.Artifact {
		return nil, ErrGoingMutation
	}
	return func(ctx context.Context, tx pgx.Tx, _ model.Artifact, _ string, _ *pmdoc.Node) error {
		return m.Keep(ctx, tx, nil, http.StatusCreated)
	}, nil
}
