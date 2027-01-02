package documents

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

type blockEditsInput struct {
	Version     int              `json:"version" required:"true" minimum:"1" description:"The version of the document the caller read: the version GET /api/v2/artifacts/{id}?include=text answers. A document that stands at another version is refused 409 PRECONDITION_FAILED."`
	Edits       []blockEditInput `json:"edits" required:"true" nullable:"false" minItems:"1" description:"The top-level blocks to replace, each named once, in any order."`
	DeleteCount *int64           `json:"delete_count" minimum:"0" description:"The document's count of deletes (the delete_count its text read answers) the edits were made at; absent is 0. Edits made at another count are refused 409 and store nothing."`
	Actor       *model.Actor     `json:"actor"`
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
	Version     int              `json:"version" required:"true"`
	Edits       []blockEditInput `json:"edits" required:"true" nullable:"false"`
	DeleteCount *int64           `json:"delete_count,omitempty"`
}

type writtenBlockRun struct {
	docs.RewrittenRun
	blocks        []string
	previousBlock string
	nextBlock     string
}

func (s *Server) editBlocks(w http.ResponseWriter, r *http.Request) {
	input := core.V2Body[blockEditsInput](r)
	r, ok := documentkit.Of(s.Server).WithDocumentWriter(w, r)
	if !ok {
		return
	}
	actor, ok := s.RequireActor(w, r, input.Actor)
	if !ok {
		return
	}
	personScoped := s.personScoped(r, actor)
	artifact, err := documentkit.Of(s.Server).LoadArtifactForRequest(r.Context(), s.Deps.Store.Pool, r)
	if err != nil {
		s.WriteHandlerError(w, r, blockEditRefusal(err))
		return
	}
	core.SuccessorValue(r, "id", artifact.ID)
	if err := editedDocumentRefusal(r.Context(), s.Deps.Store.Pool, artifact); err != nil {
		s.WriteHandlerError(w, r, blockEditRefusal(err))
		return
	}
	for _, edit := range input.Edits {
		if holdsAskBlock(edit.Markdown) {
			core.WriteError(w, r, apicode.InvalidInput, fmt.Sprintf(
				"the edit of block %q holds an ask block: a block edit writes no ask block into a document, because an ask block there opens an ask to people; ask with POST /api/v2/issues/{key}/asks instead", edit.Block))
			return
		}
	}
	text, err := s.Deps.Docs.TextWithAsks(r.Context(), artifact.ID, false)
	if err != nil {
		s.WriteHandlerError(w, r, blockEditRefusal(err))
		return
	}
	stands, unsettled, err := documentkit.VersionOfText(r.Context(), s.Deps.Store.Pool, artifact.ID, text.Kept)
	if err != nil {
		s.WriteHandlerError(w, r, blockEditRefusal(err))
		return
	}
	if stands == nil || unsettled || *stands != input.Version {
		core.WriteError(w, r, apicode.PreconditionFailed, versionMovedWords(artifact.Name, input.Version, stands, unsettled))
		return
	}
	edits := make([]docs.BlockEdit, len(input.Edits))
	for index, edit := range input.Edits {
		edits[index] = docs.BlockEdit{Block: edit.Block, After: edit.Markdown}
	}
	rewrite, err := s.Deps.Docs.RewriteBlocks(r.Context(), artifact.ID, edits)
	if err != nil {
		s.WriteHandlerError(w, r, blockEditRefusal(err))
		return
	}
	if rewrite.Token != text.Token {
		core.WriteError(w, r, apicode.PreconditionFailed, versionMovedWords(artifact.Name, input.Version, nil, true))
		return
	}
	empty, err := holdsNoText(rewrite.Markdown)
	if err != nil {
		s.WriteHandlerError(w, r, blockEditRefusal(err))
		return
	}
	if empty {
		words, err := noTextWords(artifact.Name, rewrite.Runs)
		if err != nil {
			s.WriteHandlerError(w, r, blockEditRefusal(err))
			return
		}
		core.WriteError(w, r, apicode.InvalidInput, words)
		return
	}
	documentkit.Of(s.Server).PauseContentWrite(r.Context(), artifact.ID)
	eventOwner := core.OwnerForArtifact(artifact)
	var status *string
	tx, err := s.BeginInTurn(r.Context(), func(ctx context.Context, tx pgx.Tx) (err error) {
		if status, err = s.RequireOpenOwnerStatus(ctx, tx, eventOwner); err != nil {
			return err
		}
		if err := documentkit.RefuseRetiredUnderOwnerLock(ctx, tx, artifact, artifact.Name); err != nil {
			return err
		}
		if err := RefuseDeletedUnderOwnerLock(ctx, tx, artifact.ID); err != nil {
			return err
		}
		return core.ClaimDocument(tx, artifact)
	})
	if err != nil {
		s.WriteHandlerError(w, r, blockEditRefusal(err))
		return
	}
	defer tx.Rollback(r.Context())
	if err := documentkit.Of(s.Server).RequirePlanDocumentWrite(r, tx, artifact, actor); err != nil {
		s.WriteHandlerError(w, r, blockEditRefusal(err))
		return
	}
	documentCtx, ledger := s.Deps.Docs.Join(r.Context(), tx)
	defer ledger.Discard()
	if personScoped {
		documentCtx = docs.WithPersonScope(documentCtx)
	}
	written, err := docs.WriteBlockRewrite(documentCtx, s.Deps.Docs, artifact.ID, rewrite, actor,
		DocumentPrecondition(&model.EditPrecondition{Document: rewrite.Token}, input.DeleteCount))
	var stale *docs.ErrPreconditionFailed
	if errors.As(err, &stale) {
		core.WriteError(w, r, apicode.PreconditionFailed, versionMovedWords(artifact.Name, input.Version, nil, true))
		return
	}
	if err != nil {
		s.WriteHandlerError(w, r, blockEditRefusal(err))
		return
	}
	undo, err := blockEditsUndo(written.Tree, rewrite)
	if err != nil {
		s.WriteHandlerError(w, r, blockEditRefusal(err))
		return
	}
	if err := docs.MoveApprovalAsk(documentCtx, tx, s.Deps.Events, artifact.ID, written.Version, written.Markdown, actor, false); err != nil {
		s.WriteHandlerError(w, r, blockEditRefusal(err))
		return
	}
	if err := docs.CarryUploadedApproval(documentCtx, tx, s.Deps.Events, s.Deps.SpecForm.CarryBreaksForm, artifact.ID, written.Version,
		written.Markdown, written.ReadBack); err != nil {
		s.WriteHandlerError(w, r, blockEditRefusal(err))
		return
	}
	event, err := documentkit.Of(s.Server).CommitArtifactVersionEvent(ledger, eventOwner, actor, artifact.ID, artifact.Name,
		docs.VersionResult{Version: written.Version, Wrote: true, Changes: written.Changes, Blocks: written.Blocks}, nil)
	if err != nil {
		s.WriteHandlerError(w, r, blockEditRefusal(err))
		return
	}
	route := core.RouteName(r.Context())
	superseded := s.supersededApprovalAdvice(r.Context(), tx, ledger, route, core.ArtifactIssueKey(artifact), artifact.ID, written.Version.Number)
	moved := s.movedApprovalRequestAdvice(r.Context(), tx, ledger, route, core.ArtifactIssueKey(artifact), artifact.ID)
	var advice *displaymodel.WriteAdvice
	if artifact.IssueKey != nil && status != nil {
		advice = documentkit.Of(s.Server).WriteAdvice(r.Context(), tx, route, *artifact.IssueKey, actor, documentkit.AdviceAsks{}, *status, "", false)
	}
	s.PublishFirst(r.Context(), ledger, event)
	if err := ledger.CommitReading(r.Context(), nil); err != nil {
		s.WriteHandlerError(w, r, blockEditRefusal(err))
		return
	}
	s.Deps.Docs.ScheduleSettlement(artifact.ID)
	response := blockEditsResponse{Version: written.Version, Edits: make([]editedBlock, len(rewrite.Edits)),
		Undo: blockEditsUndoBody{Version: written.Version.Number, Edits: undo, DeleteCount: input.DeleteCount}}
	for index, edit := range rewrite.Edits {
		response.Edits[index] = editedBlock(edit)
	}
	if advice == nil {
		core.WriteJSON(w, http.StatusOK, displaymodel.WithRawAdvice(response, DocumentWriteAdvice{SupersededApproval: superseded, MovedApprovalRequest: moved}))
		return
	}
	advice.SupersededApproval, advice.MovedApprovalRequest = superseded, moved
	core.WriteJSON(w, http.StatusOK, displaymodel.WithAdvice(response, advice))
}

func versionMovedWords(name string, read int, stands *int, unsettled bool) string {
	now := "has edits that are not yet a version"
	if !unsettled && stands != nil {
		now = "stands at version " + strconv.Itoa(*stands)
	}
	return fmt.Sprintf("%s %s, and the edit was read at version %d: read the document again with GET /api/v2/artifacts/{id}?include=text, and make the edit on what it holds now", name, now, read)
}

// blockEditRefusal answers a refusal of the document's writes with the one code of its case, where
// the other writes of a document answer codes of their own: a value the document does not take,
// a delete_count above the document's among them, is INVALID_INPUT, and a document deleted since
// the caller read it is PRECONDITION_FAILED, as one that moved on to another version is.
func blockEditRefusal(err error) error {
	if refused := (*apicode.Refused)(nil); errors.As(err, &refused) {
		answered := *refused
		switch refused.Code {
		case apicode.InvalidMarkdown, apicode.InvalidAskBlock, apicode.InvalidCICheck, apicode.InvalidCheckBranches, apicode.InvalidOp, apicode.DeleteCountNotRead:
			answered.Code = apicode.InvalidInput
		case apicode.DocumentDeletedSinceRead:
			answered.Code = apicode.PreconditionFailed
		default:
			return err
		}
		return &answered
	}
	var askBlock *docs.ErrInvalidAskBlock
	var ciCheck *docs.ErrInvalidCICheck
	var branches *docs.ErrInvalidCheckBranches
	var op *docs.ErrInvalidOp
	var notRead *docs.DeleteCountNotReadError
	switch {
	case errors.Is(err, docs.ErrDocumentDeletedSinceRead):
		return core.Errorf(apicode.PreconditionFailed, "%s", docs.DocumentDeletedSinceReadMessage)
	case errors.As(err, &notRead):
		return core.Errorf(apicode.InvalidInput, "%s", notRead.Message())
	case errors.As(err, &askBlock):
		return core.Errorf(apicode.InvalidInput, "%s", askBlock.Error())
	case errors.As(err, &ciCheck):
		return core.Errorf(apicode.InvalidInput, "%s", ciCheck.Error())
	case errors.As(err, &branches):
		return core.Errorf(apicode.InvalidInput, "%s", branches.Error())
	case errors.As(err, &op):
		return core.Errorf(apicode.InvalidInput, "%s", op.Error())
	case errors.Is(err, docs.ErrInvalidMarkdown), errors.Is(err, pmdoc.ErrBlockPointer):
		return core.Errorf(apicode.InvalidInput, "%s", err.Error())
	}
	return err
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
		case run.previousBlock != "" && !holdsAskBlock(run.Previous):
			edits = append(edits, blockEditInput{Block: run.previousBlock, Markdown: run.Previous + "\n\n" + run.Before})
		case run.nextBlock != "" && !holdsAskBlock(run.Next):
			edits = append(edits, blockEditInput{Block: run.nextBlock, Markdown: run.Before + "\n\n" + run.Next})
		case run.previousBlock != "" || run.nextBlock != "":
			return nil, &docs.ErrInvalidOp{Field: "edits", Reason: "the edit takes out blocks beside which stands only an ask block: its Undo would " +
				"have to write them back into the ask block, and a block edit writes no ask block; write other words into them instead"}
		default:
			return nil, errors.New("the block edit left no block to put its text back beside")
		}
	}
	return edits, nil
}

func holdsAskBlock(markdown string) bool {
	return itemblocks.CheckDecisionBlocks("edits", docs.BlockEditText(markdown)) != nil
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
