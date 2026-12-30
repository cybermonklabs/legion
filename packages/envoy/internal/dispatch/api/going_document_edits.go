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
			return goingplan.Observation{}, goingplan.Refusal{Reason: "the command bar writes no ask block into a document, because an ask block there opens an ask to people",
				Plain: "I write no ask block into a document, because an ask block there opens an ask to people."}
		}
	}
	found, err := b.server.deps.Docs.RewriteBlocks(ctx, artifact.ID, docsBlockEdits(edits))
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
	if isSpecDocument(artifact) {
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
	rewrite := goingplan.Rewrite{Name: held.Name, Project: held.Project, Markdown: found.Markdown, Token: found.Token, Kept: found.Kept}
	for _, run := range found.Runs {
		rewrite.Runs = append(rewrite.Runs, goingplan.RewriteRun(run))
	}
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
		runs, err := writtenRuns(tree, *rewrite)
		if err != nil {
			return err
		}
		after := map[string]json.RawMessage{"runs": goingValue(runs)}
		effect := &goingplan.Effect{Kind: "document_edit", Item: rewrite.Issue, Artifact: artifact.ID, Fields: []string{"document"}, After: after}
		if effect.Item == "" {
			effect.Item, effect.Owner = rewrite.Project, goingplan.OwnerProject
		}
		return m.keep(ctx, tx, effect, http.StatusCreated)
	}, nil
}

func writtenRuns(tree *pmdoc.Node, rewrite goingplan.Rewrite) ([]goingEditRun, error) {
	runs := make([]goingEditRun, 0, len(rewrite.Runs))
	total := rewrite.Kept
	for _, written := range rewrite.Runs {
		total += written.Blocks
		runs = append(runs, goingEditRun{Before: written.Before, After: written.After, Previous: written.Previous, Next: written.Next, Blocks: []string{}})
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

func goingRestoredDocument(m *goingRouteMutation, created bool, kind string, existing model.Artifact) (goingDocumentMade, error) {
	if created || kind != "doc" || existing.ID != m.restores.Artifact {
		return nil, errGoingMutation
	}
	return func(ctx context.Context, tx pgx.Tx, _ model.Artifact, _ string, _ *pmdoc.Node) error {
		return m.keep(ctx, tx, nil, http.StatusCreated)
	}, nil
}

func (s *server) prepareGoingEditUndo(ctx context.Context, reader *planBackend, effect *goingplan.Effect, line *goingplan.UndoLine) (goingplan.Call, *goingRouteMutation, error) {
	var edit struct {
		Runs []goingEditRun `json:"runs"`
	}
	raw, _ := json.Marshal(effect.After)
	if effect.Artifact == "" || len(effect.Fields) != 1 || effect.Fields[0] != "document" || json.Unmarshal(raw, &edit) != nil || len(edit.Runs) == 0 {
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
	restored, token, found, err := s.restoredEdit(ctx, artifact.ID, edit.Runs)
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

type restoredPlace struct {
	edits int
	stood string
}

func (s *server) restoredEdit(ctx context.Context, artifactID string, runs []goingEditRun) (markdown, token string, found bool, err error) {
	edits, places, named := restoredEdits(runs)
	if !named {
		return "", "", false, nil
	}
	rewrite, err := s.deps.Docs.RewriteBlocks(ctx, artifactID, edits)
	switch {
	case docs.IsProposalRefusal(err):
		return "", "", false, nil
	case err != nil:
		return "", "", false, err
	}
	at := 0
	for _, place := range places {
		if strings.Join(rewrite.Now[at:at+place.edits], "\n\n") != place.stood {
			return "", "", false, nil
		}
		at += place.edits
	}
	if !editedRunsStand(runs, rewrite.Order) {
		return "", "", false, nil
	}
	return rewrite.Markdown, rewrite.Token, true, nil
}

func restoredEdits(runs []goingEditRun) ([]docs.BlockEdit, []restoredPlace, bool) {
	var edits []docs.BlockEdit
	var places []restoredPlace
	for _, run := range runs {
		last := len(edits) - 1
		switch {
		case len(run.Blocks) != 0:
			for at, block := range run.Blocks {
				edit := docs.BlockEdit{Block: block}
				if at == 0 {
					edit.After = run.Before
				}
				edits = append(edits, edit)
			}
			places = append(places, restoredPlace{edits: len(run.Blocks), stood: run.After})
		case run.PreviousBlock != "" && last >= 0 && edits[last].Block == run.PreviousBlock:
			edits[last].After += "\n\n" + run.Before
		case run.PreviousBlock != "":
			edits = append(edits, docs.BlockEdit{Block: run.PreviousBlock, After: run.Previous + "\n\n" + run.Before})
			places = append(places, restoredPlace{edits: 1, stood: run.Previous})
		case run.NextBlock != "" && last < 0:
			edits = append(edits, docs.BlockEdit{Block: run.NextBlock, After: run.Before + "\n\n" + run.Next})
			places = append(places, restoredPlace{edits: 1, stood: run.Next})
		default:
			return nil, nil, false
		}
	}
	return edits, places, true
}

func editedRunsStand(runs []goingEditRun, order []string) bool {
	at := make(map[string]int, len(order))
	for index, id := range order {
		at[id] = index
	}
	follows := func(before, after string) bool {
		index, found := at[before]
		if after == "" {
			return found && index == len(order)-1
		}
		next, named := at[after]
		return found && named && next == index+1
	}
	for _, run := range runs {
		switch {
		case len(run.Blocks) != 0:
			for index := 1; index < len(run.Blocks); index++ {
				if !follows(run.Blocks[index-1], run.Blocks[index]) {
					return false
				}
			}
		case run.PreviousBlock != "":
			if !follows(run.PreviousBlock, run.NextBlock) {
				return false
			}
		case len(order) == 0 || order[0] != run.NextBlock:
			return false
		}
	}
	return true
}
