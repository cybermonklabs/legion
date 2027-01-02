package conversations

import (
	"cmp"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// postRefusal is err, which the work that the older addresses share gives, as POST /comments refuses it.
func postRefusal(err error) error {
	missing, blockMissing := errors.AsType[*conversationkit.AnsweredBlockMissing](err)
	switch {
	case blockMissing:
		return core.InputErrorf("reply_to_block", apicode.BlockNotFound, "%s", missing.Error())
	case errors.Is(err, core.ErrReplyOutsideOwner):
		return core.InputErrorf("reply_to", apicode.CommentNotFound, "reply_to names no comment of this conversation")
	case errors.Is(err, conversationkit.ErrTooManyMentions):
		return core.InputErrorf("mentions", apicode.CapExceeded, "%s", err.Error())
	case errors.Is(err, graphstore.ErrVisibilityNotAdmitted), errors.Is(err, graphstore.ErrInvalidAttributeValue):
		return core.InputErrorf("visibility", apicode.InvalidInput, "%s", err.Error())
	case errors.Is(err, docs.ErrInvalidMarkdown), errors.Is(err, pmdoc.ErrBlockPointer):
		return core.Errorf(apicode.DocSchema, "the document that anchor names cannot be read: %s", err.Error())
	case errors.Is(err, pgx.ErrNoRows):
		return core.Errorf(apicode.ArtifactNotFound, "the document that the comment stands on is missing")
	}
	refused, coded := errors.AsType[*apicode.Refused](err)
	if !coded {
		return err
	}
	switch refused.Code {
	case apicode.InvalidComment, apicode.MentionInput, apicode.UnderInput:
		return core.InputErrorf(refused.Input, apicode.InvalidInput, "%s", refused.Message)
	case apicode.TurnRequiresAsk:
		return core.InputErrorf("turn", apicode.InvalidInput, "turn is for a comment under a question, which this comment is not: leave it out")
	case apicode.DecisionBlockInBody:
		return core.InputErrorf("body", apicode.InvalidInput, "%s", refused.Message)
	case apicode.InvalidAnchor, apicode.NotDocument:
		return core.InputErrorf(cmp.Or(refused.Input, "anchor"), apicode.InvalidInput, "%s", refused.Message)
	case apicode.InvalidSessionID:
		return core.InputErrorf("agent", apicode.InvalidInput, "agent names no session: %s", refused.Message)
	case apicode.PostDeleted:
		return core.InputErrorf("reply_to", apicode.CommentDeleted, "the comment that reply_to names is deleted")
	}
	return err
}
