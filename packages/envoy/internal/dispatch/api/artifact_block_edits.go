package api

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type blockEditsInput struct {
	Version int              `json:"version" required:"true" minimum:"1" description:"The version of the document the caller read: the version GET /api/v2/artifacts/{id}?include=text answers. A document that stands at another version is refused 409 DOCUMENT_VERSION_MOVED."`
	Edits   []blockEditInput `json:"edits" required:"true" nullable:"false" minItems:"1" description:"The top-level blocks to replace, each named once, in any order."`
	Actor   *model.Actor     `json:"actor"`
}

type blockEditInput struct {
	Block    string `json:"block" required:"true" description:"The id of a top-level block of the document."`
	Markdown string `json:"markdown" required:"true" description:"The markdown that replaces the block; empty takes the block out."`
}

type blockEditsResponse struct {
	Version model.Version      `json:"version" required:"true"`
	Edits   []editedBlock      `json:"edits" required:"true" nullable:"false"`
	Undo    blockEditsUndoBody `json:"undo" required:"true" description:"The body that, sent to this route, puts each edited block back as it was."`
}

type editedBlock struct {
	Block  string `json:"block" required:"true"`
	Before string `json:"before" required:"true"`
	After  string `json:"after" required:"true"`
}

type blockEditsUndoBody struct {
	Version int              `json:"version" required:"true"`
	Edits   []blockEditInput `json:"edits" required:"true" nullable:"false"`
}

type writtenBlockRun struct {
	docs.RewrittenRun
	blocks        []string
	previousBlock string
	nextBlock     string
}

func (s *server) editBlocks(w http.ResponseWriter, r *http.Request) {
	input := v2Body[blockEditsInput](r)
	r, ok := s.withDocumentWriter(w, r)
	if !ok {
		return
	}
	actor, ok := s.requireActor(w, r, input.Actor)
	if !ok {
		return
	}
	personScoped := s.personScoped(r, actor)
	artifact, err := s.loadArtifactForRequest(r.Context(), s.deps.Store.Pool, r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	successorValue(r, "id", artifact.ID)
	if err := editedDocumentRefusal(r.Context(), s.deps.Store.Pool, artifact); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	for _, edit := range input.Edits {
		if itemblocks.CheckDecisionBlocks("edits", edit.Markdown) != nil {
			writeError(w, r, apicode.InvalidAskBlock, fmt.Sprintf(
				"the edit of block %q holds an ask block: a block edit writes no ask block into a document, because an ask block there opens an ask to people; ask with POST /api/v2/issues/{key}/asks instead", edit.Block))
			return
		}
	}
	text, err := s.deps.Docs.TextWithAsks(r.Context(), artifact.ID, false)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	stands, unsettled, err := versionOfText(r.Context(), s.deps.Store.Pool, artifact.ID, text.Kept)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if stands == nil || unsettled || *stands != input.Version {
		writeError(w, r, apicode.DocumentVersionMoved, versionMovedWords(artifact.Name, input.Version, stands, unsettled))
		return
	}
	edits := make([]docs.BlockEdit, len(input.Edits))
	for index, edit := range input.Edits {
		edits[index] = docs.BlockEdit{Block: edit.Block, After: edit.Markdown}
	}
	rewrite, err := s.deps.Docs.RewriteBlocks(r.Context(), artifact.ID, edits)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if rewrite.Token != text.Token {
		writeError(w, r, apicode.DocumentVersionMoved, versionMovedWords(artifact.Name, input.Version, nil, true))
		return
	}
	empty, err := holdsNoText(rewrite.Markdown)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if empty {
		words, err := noTextWords(artifact.Name, rewrite.Runs)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		writeError(w, r, apicode.InvalidOp, words)
		return
	}
	s.pauseContentWrite(r.Context(), artifact.ID)
	tx, err := s.begin(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	eventOwner := ownerForArtifact(artifact)
	status, err := s.requireOpenOwnerStatus(r.Context(), tx, eventOwner)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := refuseRetiredUnderOwnerLock(r.Context(), tx, artifact, artifact.Name); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := refuseDeletedUnderOwnerLock(r.Context(), tx, artifact.ID); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := s.requirePlanDocumentWrite(r, tx, artifact, actor); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	documentCtx, ledger := s.deps.Docs.Join(r.Context(), tx)
	defer ledger.Discard()
	if personScoped {
		documentCtx = docs.WithPersonScope(documentCtx)
	}
	written, err := docs.WriteDocumentText(documentCtx, s.deps.Docs, artifact.ID, rewrite.Markdown, actor, nil, false,
		&model.EditPrecondition{Document: rewrite.Token})
	var stale *docs.ErrPreconditionFailed
	if errors.As(err, &stale) {
		writeError(w, r, apicode.DocumentVersionMoved, versionMovedWords(artifact.Name, input.Version, nil, true))
		return
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	undo, err := blockEditsUndo(written.Tree, rewrite)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := docs.MoveApprovalAsk(documentCtx, tx, s.deps.Events, artifact.ID, written.Version, written.Markdown, actor, false, s.deps.Origins); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := docs.CarryUploadedApproval(documentCtx, tx, s.deps.Events, s.deps.SpecForm.carryBreaksForm, artifact.ID, written.Version.Number,
		written.Markdown, written.ReadBack, s.deps.Origins); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	event, err := s.commitArtifactVersionEvent(ledger, eventOwner, actor, artifact.ID, artifact.Name,
		docs.VersionResult{Version: written.Version, Wrote: true, Changes: written.Changes, Blocks: written.Blocks}, nil)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	route := routeName(r.Context())
	superseded := s.supersededApprovalAdvice(r.Context(), tx, ledger, route, artifactIssueKey(artifact), artifact.ID, written.Version.Number)
	moved := s.movedApprovalRequestAdvice(r.Context(), tx, ledger, route, artifactIssueKey(artifact), artifact.ID)
	var advice *writeAdvice
	if artifact.IssueKey != nil && status != nil {
		advice = s.writeAdvice(r.Context(), tx, route, *artifact.IssueKey, actor, adviceAsks{}, *status, "", false)
	}
	if err := ledger.CommitReading(r.Context(), nil); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.deps.Docs.ScheduleSettlement(artifact.ID)
	s.publish(r.Context(), appendedEvents(event)...)
	response := blockEditsResponse{Version: written.Version, Edits: make([]editedBlock, len(rewrite.Edits)),
		Undo: blockEditsUndoBody{Version: written.Version.Number, Edits: undo}}
	for index, edit := range rewrite.Edits {
		response.Edits[index] = editedBlock(edit)
	}
	if advice == nil {
		WriteJSON(w, http.StatusOK, withRawAdvice(response, documentWriteAdvice{SupersededApproval: superseded, MovedApprovalRequest: moved}))
		return
	}
	advice.SupersededApproval, advice.MovedApprovalRequest = superseded, moved
	WriteJSON(w, http.StatusOK, withAdvice(response, advice))
}

func versionMovedWords(name string, read int, stands *int, unsettled bool) string {
	now := "has edits that are not yet a version"
	if !unsettled && stands != nil {
		now = "stands at version " + strconv.Itoa(*stands)
	}
	return fmt.Sprintf("%s %s, and the edit was read at version %d: read the document again with GET /api/v2/artifacts/{id}?include=text, and make the edit on what it holds now", name, now, read)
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

func noTextWords(name string, runs []docs.RewrittenRun) (string, error) {
	took := ""
	for _, run := range runs {
		empty, err := holdsNoText(run.Before)
		if err != nil {
			return "", err
		}
		if !empty {
			took = ", because the edit takes all its text out"
			break
		}
	}
	return "After that edit, " + name + " would have no text" + took + ". A block edit leaves some text in a document. Say what it should hold instead.", nil
}

func blockEditsUndo(tree *pmdoc.Node, rewrite docs.BlockRewrite) ([]blockEditInput, error) {
	runs, err := writtenBlockRuns(tree, rewrite)
	if err != nil {
		return nil, err
	}
	var edits []blockEditInput
	for _, run := range runs {
		last := len(edits) - 1
		switch {
		case len(run.blocks) != 0:
			for at, block := range run.blocks {
				edit := blockEditInput{Block: block}
				if at == 0 {
					edit.Markdown = run.Before
				}
				edits = append(edits, edit)
			}
		case run.previousBlock != "" && last >= 0 && edits[last].Block == run.previousBlock:
			edits[last].Markdown += "\n\n" + run.Before
		case run.previousBlock != "":
			edits = append(edits, blockEditInput{Block: run.previousBlock, Markdown: run.Previous + "\n\n" + run.Before})
		case run.nextBlock != "" && last < 0:
			edits = append(edits, blockEditInput{Block: run.nextBlock, Markdown: run.Before + "\n\n" + run.Next})
		default:
			return nil, errors.New("the block edit left no block to put its text back beside")
		}
	}
	return edits, nil
}

func writtenBlockRuns(tree *pmdoc.Node, rewrite docs.BlockRewrite) ([]writtenBlockRun, error) {
	if tree == nil {
		return nil, errors.New("the block edit stored no document tree")
	}
	total := rewrite.Kept
	for _, run := range rewrite.Runs {
		total += run.Blocks
	}
	if len(tree.Children) != total {
		return nil, fmt.Errorf("the block edit left %d blocks, not the %d it kept and wrote", len(tree.Children), total)
	}
	runs := make([]writtenBlockRun, len(rewrite.Runs))
	for at, run := range rewrite.Runs {
		end := run.Written + run.Blocks
		if run.Written < 0 || end > len(tree.Children) {
			return nil, fmt.Errorf("the block edit wrote blocks %d to %d of %d", run.Written, end, len(tree.Children))
		}
		runs[at].RewrittenRun = run
		for _, block := range tree.Children[run.Written:end] {
			runs[at].blocks = append(runs[at].blocks, block.ID())
		}
		if run.Written > 0 {
			runs[at].previousBlock = tree.Children[run.Written-1].ID()
		}
		if end < len(tree.Children) {
			runs[at].nextBlock = tree.Children[end].ID()
		}
	}
	return runs, nil
}
