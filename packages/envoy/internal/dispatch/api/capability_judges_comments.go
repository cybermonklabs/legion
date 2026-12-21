package api

// capability_judges_comments.go holds the judges of the comment routes a capability check judges:
// a comment on an issue and on a project document, its edit, its delete and its state, each
// running its route's handler rules in the handler's order on the check's read-only transaction,
// with the predicates the handler calls. None asks the Envoy listener, which a comment that
// mentions a party asks before its transaction opens and which no transaction may wrap: what it
// answers decides who the comment reaches, and no refusal.

import (
	"context"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

var (
	_ = declareCapabilityJudge("POST /api/v2/issues/{key}/comments", (*server).judgeIssueComment)
	_ = declareCapabilityJudge("POST /api/v2/artifacts/{id}/comments", (*server).judgeDocumentComment)
	_ = declareCapabilityJudge("PATCH /api/v2/comments/{id}", (*server).judgeCommentEdit)
	_ = declareCapabilityJudge("DELETE /api/v2/comments/{id}", (*server).judgeCommentDelete)
	_ = declareCapabilityJudge("PUT /api/v2/comments/{id}/state", (*server).judgeCommentState)
)

// judgeIssueComment judges a step of POST /api/v2/issues/{key}/comments as createIssueCommentV2
// answers it: the comment writeComment writes on the issue (judgeComment).
func (s *server) judgeIssueComment(ctx context.Context, q queryer, caller ruleCaller, step ruleStep) (*ruleAtCall, error) {
	return s.judgeComment(ctx, q, caller, step, issueOwner(step.path.PathValue("key")))
}

// judgeDocumentComment judges a step of POST /api/v2/artifacts/{id}/comments as
// createArtifactCommentV2 answers it: the project document, a deleted one refused (documentOwnerOf),
// then the comment writeComment writes on it (judgeComment).
func (s *server) judgeDocumentComment(ctx context.Context, q queryer, caller ruleCaller, step ruleStep) (*ruleAtCall, error) {
	_, owner, err := s.documentOwnerOf(ctx, q, step.path.PathValue("id"), apiV2, refusesDeleted)
	if err != nil {
		return nil, err
	}
	return s.judgeComment(ctx, q, caller, step, owner)
}

// judgeComment judges the comment a step asks on owner as writeComment writes it, in its order: its
// writer, the visibility it asks for, its own body where the step carries one (a client sends no
// prose to a check), the reply's quote and its parties, the owner as the write's lock reads it
// (openOwnerRefusal, with no lock), the thread check's read part (normalizeCommentThreadTarget,
// whose owed repair only the write queues), and its turn. An anchor is judged up to its document,
// and its mark is at-call, a suggestion's as its write reads it (anchorAtCall). A reply that
// reopens its root reads the document the root's anchor names (commentAnchorDocument), and a reply
// to an anchored root is at-call, since its margin record is written into the live document. Past
// those, the index of the body the step carries.
func (s *server) judgeComment(ctx context.Context, q queryer, caller ruleCaller, step ruleStep, owner owner) (*ruleAtCall, error) {
	input := step.decoded.body.(commentInput)
	input.Body = pmdoc.LineFeeds(input.Body)
	writer, err := issueWriterOf(caller, input.Actor)
	if err != nil {
		return nil, err
	}
	if input.Visibility != "" {
		if _, err := graphstore.VisibilityFor(input.Visibility, caller.actor); err != nil {
			return nil, err
		}
	}
	prose := step.memberSent("body")
	if prose {
		if err := commentBodyRefusal(input); err != nil {
			return nil, err
		}
		if err := blockBoundError(itemblocks.Check("body", input.Body)); err != nil {
			return nil, err
		}
	}
	if err := replyQuoteRefusal(apicode.InvalidComment, "reply_to_block", input.ReplyToBlock, input.Quote, input.Occurrence); err != nil {
		return nil, err
	}
	if _, _, err := validateCommentMentions(input, text.ExtractAt(input.Body, s.deps.Origins)); err != nil {
		return nil, err
	}
	write := takenWhenClosed
	if input.Suggestion != nil {
		write = refusedWhenClosed
	}
	if err := openOwnerRefusal(ctx, q, owner, write); err != nil {
		return nil, err
	}
	thread, _, err := s.normalizeCommentThreadTarget(ctx, q, writer.actor, owner, input)
	if err != nil {
		return nil, err
	}
	if err := commentTurnRefusal(input.Turn, thread.AskID != nil); err != nil {
		return nil, err
	}
	if input.Anchor != nil {
		return s.anchorAtCall(ctx, q, owner, input.Anchor, input.Suggestion != nil)
	}
	if root := thread.ReplyRoot; root != nil {
		if replyReopensRoot(*root) {
			if _, _, _, err := commentAnchorDocument(ctx, q, *root); err != nil {
				return missingRowAtCall(err, anchorDocumentAtCall())
			}
		}
		if root.Anchor != nil {
			return projectMarkAtCall(), nil
		}
	}
	if !prose {
		return nil, nil
	}
	// The index a new comment's write plans, against the index of a row it has only queued, which
	// holds no block.
	index, err := refs.ReadItemIndex(ctx, q, refs.ItemComment, commentRowID())
	if err != nil {
		return nil, err
	}
	_, err = refs.PlanItemIndex(index, refs.ItemComment, "", input.Body, s.deps.Origins, time.Now(), nil, nil)
	return nil, err
}

// judgeCommentEdit judges a step of PATCH /api/v2/comments/{id} as editCommentV2 answers it: its
// writer (correctionActorOf), the body's own refusals where the step carries the body
// (editCommentRefusal), then the comment as the correction's prologue reads it with no lock: its
// owner (ownerStatus, readsDeleted), its author and whether it is deleted
// (commentCorrectionRefusal). The PATCH holds the edit to no If-Match, so no precondition applies.
// The document the comment's anchor names (commentAnchorDocument) comes next, then the index of the
// body the step carries, with the block ids it carries, and the margin record the edit projects
// (threadMarkAtCall).
func (s *server) judgeCommentEdit(ctx context.Context, q queryer, caller ruleCaller, step ruleStep) (*ruleAtCall, error) {
	input := step.decoded.body.(editCommentInput)
	writer, err := correctionActorOf(caller.actor, caller.human, input.Actor, "")
	if err != nil {
		return nil, err
	}
	input.Body = pmdoc.LineFeeds(input.Body)
	prose := step.memberSent("body")
	if prose {
		if err := editCommentRefusal(input, false); err != nil {
			return nil, err
		}
	}
	comment, err := s.correctedComment(ctx, q, step.path.PathValue("id"), writer, "edit")
	if err != nil {
		return nil, err
	}
	if _, _, _, err := commentAnchorDocument(ctx, q, comment); err != nil {
		return missingRowAtCall(err, anchorDocumentAtCall())
	}
	if prose {
		var carried *refs.CarriedEdit
		if input.Blocks != nil {
			carried = &refs.CarriedEdit{BaseRevision: *input.BaseRevision, Blocks: input.Blocks}
		}
		index, err := refs.ReadItemIndex(ctx, q, refs.ItemComment, comment.ID)
		if err != nil {
			return nil, err
		}
		if _, err := refs.PlanItemIndex(index.Edited(), refs.ItemComment, comment.ID, input.Body, s.deps.Origins, time.Now(), nil, carried); err != nil {
			return nil, carriedBlocksRefusal(err)
		}
	}
	return s.threadMarkAtCall(ctx, q, comment)
}

// judgeCommentDelete judges a step of DELETE /api/v2/comments/{id} as deleteCommentV2 answers it:
// its writer (correctionActorOf), the comment as the correction's prologue reads it with no lock
// (correctedComment), the document its anchor names (commentAnchorDocument), then the reject of a
// pending anchored suggestion, which the live document makes, and the margin record the delete
// projects (threadMarkAtCall).
func (s *server) judgeCommentDelete(ctx context.Context, q queryer, caller ruleCaller, step ruleStep) (*ruleAtCall, error) {
	input, _ := step.decoded.body.(actorInput)
	writer, err := correctionActorOf(caller.actor, caller.human, input.Actor, "")
	if err != nil {
		return nil, err
	}
	comment, err := s.correctedComment(ctx, q, step.path.PathValue("id"), writer, "delete")
	if err != nil {
		return nil, err
	}
	if _, _, _, err := commentAnchorDocument(ctx, q, comment); err != nil {
		return missingRowAtCall(err, anchorDocumentAtCall())
	}
	if comment.Suggestion != nil && comment.Anchor != nil && comment.Suggestion.Accepted == nil {
		return ruleAtCallOf(apicode.InvalidOp,
			"the pending suggestion is rejected out of the live document, which only the call itself writes", (*docs.Service).RejectDeletedCommentSuggestion), nil
	}
	return s.threadMarkAtCall(ctx, q, comment)
}

// correctedComment is the comment id a correction by writer reads, as lockedCommentForCorrection
// reads it but with no lock: its owner (ownerStatus, readsDeleted), then its author and whether it
// is deleted (commentCorrectionRefusal), verb naming the correction.
func (s *server) correctedComment(ctx context.Context, q queryer, id string, writer model.Actor, verb string) (model.Comment, error) {
	comment, err := s.loadComment(ctx, q, id)
	if err != nil {
		return model.Comment{}, err
	}
	if _, _, err := ownerStatus(ctx, ownerOf(comment.IssueKey, comment.ArtifactID), pooledOwnerRead(q), readsDeleted); err != nil {
		return model.Comment{}, err
	}
	return comment, commentCorrectionRefusal(comment, writer, verb)
}

// judgeCommentState judges a step of PUT /api/v2/comments/{id}/state as putCommentStateV2 answers
// it: the arm's writer (requireActor's for a resolve, correctionActorOf's for the other states),
// then the whole no-op and a resolve of a decided suggestion (commentStateChange), before any rule
// after them, the closed issue's among them. Then the owner as the comment's lock reads it, with no
// lock, a closed issue refused (refuseClosed), a reopen of a reply (reopenRefusal), the document
// the comment's anchor names (commentAnchorDocument), and the arm's own rules: an accept's or a
// reject's refusals of the suggestion (suggestionActionRefusal). What the live document does is
// at-call, keyed by what the stored comment holds: an anchored suggestion's accept or reject, and
// the margin record of an anchored thread's resolve or reopen. The event of an orphaned mark that
// an accept or a reject finds (queueOrphanedAnchorEvent) reads the anchor's document by the same
// read with the same key, which this step has read already.
func (s *server) judgeCommentState(ctx context.Context, q queryer, caller ruleCaller, step ruleStep) (*ruleAtCall, error) {
	var sent commentStateInput
	var actor model.Actor
	switch body := step.decoded.body.(type) {
	case resolveCommentStateInput:
		sent = commentStateInput(body)
		writer, err := issueWriterOf(caller, body.Actor)
		if err != nil {
			return nil, err
		}
		actor = writer.actor
	case commentStateInput:
		sent = body
		var err error
		if actor, err = correctionActorOf(caller.actor, caller.human, body.Actor, ""); err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("PUT /api/v2/comments/{id}/state: the state body was decoded as %T, which no state of a comment is", body)
	}
	comment, err := s.loadComment(ctx, q, step.path.PathValue("id"))
	if err != nil {
		return nil, err
	}
	unchanged, err := commentStateChange(comment, sent, actor)
	if err != nil || unchanged {
		return nil, err
	}
	_, open, err := ownerStatus(ctx, ownerOf(comment.IssueKey, comment.ArtifactID), pooledOwnerRead(q), readsDeleted)
	if err != nil {
		return nil, err
	}
	if err := refuseClosed(open, refusedWhenClosed); err != nil {
		return nil, err
	}
	if sent.State == "open" {
		if err := reopenRefusal(comment); err != nil {
			return nil, err
		}
	}
	if _, _, _, err := commentAnchorDocument(ctx, q, comment); err != nil {
		return missingRowAtCall(err, anchorDocumentAtCall())
	}
	switch sent.State {
	case "open":
		return s.threadMarkAtCall(ctx, q, comment)
	case "resolved":
		if comment.Anchor != nil {
			return projectMarkAtCall(), nil
		}
		return nil, nil
	case "accepted", "rejected":
		action := "reject"
		if sent.State == "accepted" {
			action = "accept"
		}
		if err := suggestionActionRefusal(ctx, q, comment, action); err != nil {
			return nil, err
		}
		switch {
		case comment.Anchor == nil:
			return nil, nil
		case action == "accept":
			return ruleAtCallOf(apicode.AnchorOrphaned,
				"the suggestion's replacement is applied to the live document, which only the call itself writes", (*docs.Service).AcceptSuggestion), nil
		}
		return ruleAtCallOf(apicode.AnchorOrphaned,
			"the suggestion's mark is taken out of the live document, which only the call itself writes", (*docs.Service).RejectSuggestion), nil
	}
	return nil, fmt.Errorf("PUT /api/v2/comments/{id}/state: the decoder took the state %q, which no arm of a comment's state is", sent.State)
}

// threadMarkAtCall is the margin record a write to comment projects (projectThreadMark): at-call
// where comment, or the root its reply joins, is anchored, since only the live document takes the
// record, and nothing where neither is.
func (s *server) threadMarkAtCall(ctx context.Context, q queryer, comment model.Comment) (*ruleAtCall, error) {
	if comment.Anchor == nil {
		if comment.ReplyTo == nil {
			return nil, nil
		}
		root, err := s.loadComment(ctx, q, *comment.ReplyTo)
		if err != nil || root.Anchor == nil {
			return nil, err
		}
	}
	return projectMarkAtCall(), nil
}

// projectMarkAtCall is the margin record of an anchored thread, which the write projects into the
// live document (docs.Service.ProjectMark), held to the record's size bound there.
func projectMarkAtCall() *ruleAtCall {
	return ruleAtCallOf(apicode.CapExceededTooLarge,
		"the thread's margin record is projected into the live document, which only the call itself writes", (*docs.Service).ProjectMark)
}

// anchorDocumentAtCall is the read of the document a comment's anchor names
// (commentAnchorDocument), whose key is the anchor's text, which no foreign key holds: a row the
// check does not find, the call may yet find when it reads it.
func anchorDocumentAtCall() *ruleAtCall {
	return ruleAtCallOf(apicode.NotFound,
		"the document the comment's anchor names has no row the check finds, and only the call's own read says whether it stands", commentAnchorDocument)
}

// anchorAtCall judges anchor, which a write puts on owner's document, as the write does up to that
// document (anchorDocument), then names at-call its mark, which only the live document holds: the
// mark of its quote (docs.Service.MarkQuote) or the mark it names (docs.Service.VerifyMark). A
// suggestion's write reads that mark again for its kind (suggestionMarkRefusal), which refuses a
// missing mark as VerifyMark does, so a suggestion's at-call names that read with VerifyMark's code
// and words.
func (s *server) anchorAtCall(ctx context.Context, q queryer, owner owner, anchor *model.AnchorInput, suggestion bool) (*ruleAtCall, error) {
	if _, err := s.anchorDocument(ctx, q, owner, anchor); err != nil {
		return nil, err
	}
	const markFound = "the anchor's mark is found in the live document, which only the call itself reads"
	switch {
	case anchor.Quote != nil:
		return ruleAtCallOf(apicode.TargetNotFound,
			"the anchor's quote is marked in the live document, which only the call itself writes", (*docs.Service).MarkQuote), nil
	case suggestion:
		return ruleAtCallOf(apicode.AnchorMissing, markFound, suggestionMarkRefusal), nil
	}
	return ruleAtCallOf(apicode.AnchorMissing, markFound, (*docs.Service).VerifyMark), nil
}
