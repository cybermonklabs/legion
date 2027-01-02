package conversations

import (
	"context"
	"errors"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// CommentEdit is a new text for the comment Comment. NamesRevision says that the request names the revision that it was made
// over, where a nil WordsRevision and a nil BaseRevision mean whatever the comment holds. Actor gives who writes, or why the
// caller may not write as the one that it names.
type CommentEdit struct {
	Comment       string
	Text          *string
	WordsRevision *string
	BaseRevision  *int
	NamesRevision bool
	Blocks        []itemblocks.Carried
	Actor         func() (model.Actor, error)
	Trees         bool
}

// CommentRemoval is the deletion of the comment Comment. Actor is as in CommentEdit.
type CommentRemoval struct {
	Comment string
	Actor   func() (model.Actor, error)
	Trees   bool
}

// EditComment writes a new text over the one that its author read, and answers the comment.
func (s *Server) EditComment(ctx context.Context, sent CommentEdit) (displaymodel.CommentItem, error) {
	if err := s.RowReadRefusal(ctx, sent.Comment, missingCommentV2(sent.Comment), routing.ProjectPathComment); err != nil {
		return displaymodel.CommentItem{}, err
	}
	input, err := sent.input()
	if err != nil {
		return displaymodel.CommentItem{}, err
	}
	actor, err := sent.Actor()
	if err != nil {
		return displaymodel.CommentItem{}, err
	}
	edited, err := core.UnderWriteSchema(ctx, s.Server, func(ctx context.Context) (editedText, error) {
		return s.editText(ctx, sent.Comment, actor, input, nil, true)
	})
	if err != nil {
		return displaymodel.CommentItem{}, commentChangeRefusal(err)
	}
	if edited.stands {
		return s.standingCommentItem(ctx, sent.Comment, sent.Trees)
	}
	return commentItemOf(edited.comment, edited.wordsRevision, sent.Trees), nil
}

// DeleteComment deletes a comment for its author and answers what is left of it. A comment that its author deleted before is
// answered as it stands.
func (s *Server) DeleteComment(ctx context.Context, sent CommentRemoval) (displaymodel.CommentItem, error) {
	if err := s.RowReadRefusal(ctx, sent.Comment, missingCommentV2(sent.Comment), routing.ProjectPathComment); err != nil {
		return displaymodel.CommentItem{}, err
	}
	actor, err := sent.Actor()
	if err != nil {
		return displaymodel.CommentItem{}, err
	}
	var revision string
	deleted, err := s.deleteStoredComment(ctx, sent.Comment, actor, &revision)
	if refused, ok := errors.AsType[*apicode.Refused](err); ok && refused.Code == apicode.PostDeleted {
		return s.standingCommentItem(ctx, sent.Comment, sent.Trees)
	}
	if err != nil {
		return displaymodel.CommentItem{}, commentChangeRefusal(err)
	}
	return commentItemOf(deleted, revision, sent.Trees), nil
}

func (sent CommentEdit) input() (EditCommentInput, error) {
	input := EditCommentInput{BaseRevision: sent.BaseRevision, Blocks: sent.Blocks, WordsRevision: sent.WordsRevision}
	switch {
	case sent.Text == nil || strings.TrimSpace(*sent.Text) == "":
		return input, core.InputErrorf("body", apicode.InvalidInput, "body is the comment's new text, and this request gives none")
	case !sent.NamesRevision:
		return input, core.InputErrorf("words_revision", apicode.PreconditionRequired,
			"a new text names the one that it replaces, and nothing is written without it: send base_revision, which is revision in the blocks of "+
				"GET /api/v2/comments/{id}?include=blocks, or words_revision, which is the same number as a text; null in either one writes over whatever the comment holds")
	case sent.Blocks != nil && sent.BaseRevision == nil:
		return input, core.InputErrorf("base_revision", apicode.PreconditionRequired,
			"blocks stand in the text of one revision: send in base_revision the blocks.revision of the read that gave them")
	case sent.BaseRevision != nil && sent.WordsRevision != nil && *sent.WordsRevision != strconv.Itoa(*sent.BaseRevision):
		return input, core.InputErrorf("base_revision", apicode.InvalidInput, "base_revision and words_revision name two revisions of one text")
	}
	if input.WordsRevision == nil && input.BaseRevision != nil {
		input.WordsRevision = new(strconv.Itoa(*input.BaseRevision))
	}
	input.Body = pmdoc.LineFeeds(*sent.Text)
	err := itemblocks.Check("body", input.Body)
	if question, ok := errors.AsType[*itemblocks.DecisionBlock](err); ok {
		return input, core.InputErrorf("body", apicode.InvalidInput, "%s", question)
	}
	if refused := core.BlockBoundError(err); refused != nil {
		return input, refused
	}
	return input, nil
}

func commentChangeRefusal(err error) error {
	if moved, ok := errors.AsType[*refs.WordsChanged](err); ok {
		return &core.CommentMoved{WordsRevision: moved.Current}
	}
	if carried, ok := errors.AsType[*itemblocks.CarriedError](err); ok {
		return core.InputErrorf("blocks", apicode.InvalidInput, "%s", carried)
	}
	return decisionRefusal(err)
}
