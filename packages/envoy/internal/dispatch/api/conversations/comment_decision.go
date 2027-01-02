package conversations

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// SuggestionDecision is a decision on the suggestion that the comment Comment holds. Read is what its caller read of the
// document that the suggestion stands in. Actor gives whom the decision is recorded for, or why the caller may not write as
// the one that it names.
type SuggestionDecision struct {
	Comment  string
	Decision string
	Read     *model.EditPrecondition
	Actor    func() (model.Actor, error)
	Trees    bool
}

const (
	Accepted = "accepted"
	Rejected = "rejected"
)

// DecideSuggestion accepts or rejects a suggestion, and answers its comment. A suggestion that is
// decided already is looked at before anything is written: the same decision from whoever made it
// answers the comment and writes nothing.
func (s *Server) DecideSuggestion(ctx context.Context, sent SuggestionDecision) (displaymodel.DecidedComment, error) {
	if err := s.RowReadRefusal(ctx, sent.Comment, missingCommentV2(sent.Comment), routing.ProjectPathComment); err != nil {
		return displaymodel.DecidedComment{}, err
	}
	if sent.Decision != Accepted && sent.Decision != Rejected {
		return displaymodel.DecidedComment{}, core.InputErrorf("decision", apicode.InvalidInput, "decision is accepted or rejected")
	}
	actor, err := sent.Actor()
	if err != nil {
		return displaymodel.DecidedComment{}, err
	}
	if standing, stands, err := s.standingDecision(ctx, sent, actor); stands || err != nil {
		return standing, err
	}
	if err := s.settleBeforeDecision(ctx, sent.Comment); err != nil {
		return displaymodel.DecidedComment{}, err
	}
	decided, err := core.UnderWriteSchema(ctx, s.Server, func(ctx context.Context) (displaymodel.DecidedComment, error) {
		return s.writeDecision(ctx, sent, actor)
	})
	if decidedMeanwhile(err) {
		if standing, stands, err := s.standingDecision(ctx, sent, actor); stands || err != nil {
			return standing, err
		}
	}
	return decided, decisionRefusal(err)
}

// RepeatedDecision is what the repeat of a decided request answers: the comment as it is now, with
// what the kept answer alone can tell.
func (s *Server) RepeatedDecision(ctx context.Context, id string, trees bool, kept []byte) ([]byte, error) {
	var first struct {
		Lost       bool            `json:"lost"`
		Recipients json.RawMessage `json:"write_recipients"`
	}
	if err := json.Unmarshal(kept, &first); err != nil {
		return nil, fmt.Errorf("read the kept answer of a decision: %w", err)
	}
	comment, err := s.standingCommentItem(ctx, id, trees)
	if err != nil {
		return nil, err
	}
	return json.Marshal(struct {
		displaymodel.DecidedComment
		Recipients json.RawMessage `json:"write_recipients,omitempty"`
	}{displaymodel.DecidedComment{CommentItem: comment, Lost: first.Lost}, first.Recipients})
}

func (s *Server) writeDecision(ctx context.Context, sent SuggestionDecision, actor model.Actor) (displaymodel.DecidedComment, error) {
	action := "reject"
	if sent.Decision == Accepted {
		action = "accept"
		var err error
		if ctx, err = documentkit.Of(s.Server).DocumentWriterIn(ctx); err != nil {
			return displaymodel.DecidedComment{}, err
		}
	}
	var revision string
	comment, lost, err := s.actOnThread(docs.WithDecisionRead(ctx, sent.Read), sent.Comment, actor, action, &revision)
	if err != nil {
		return displaymodel.DecidedComment{}, err
	}
	return displaymodel.DecidedComment{CommentItem: commentItemOf(comment, revision, sent.Trees), Lost: lost != nil && *lost}, nil
}

func (s *Server) standingDecision(ctx context.Context, sent SuggestionDecision, actor model.Actor) (answer displaymodel.DecidedComment, stands bool, err error) {
	comment, err := conversationkit.Of(s.Server).LoadComment(ctx, s.Deps.Store.Pool, sent.Comment)
	if err != nil {
		return answer, false, err
	}
	if stands, err = decisionStands(ctx, s.Deps.Store.Pool, comment, sent.Decision, actor); err != nil || !stands {
		return answer, false, err
	}
	answer.CommentItem, err = s.standingCommentItem(ctx, sent.Comment, sent.Trees)
	return answer, true, err
}

func decisionStands(ctx context.Context, q core.Queryer, comment model.Comment, sent string, actor model.Actor) (bool, error) {
	switch {
	case comment.DeletedAt != nil:
		return false, core.Errorf(apicode.CommentDeleted, "the comment is deleted")
	case comment.Suggestion == nil:
		return false, core.InputErrorf("decision", apicode.InvalidInput, "the comment holds no suggestion, so there is nothing to decide")
	case comment.Suggestion.Accepted == nil && comment.Anchor == nil && sent == Accepted:
		return false, core.InputErrorf("decision", apicode.InvalidInput, "the suggestion is tied to no place in a document, so there is no text that it can replace: reject it, or make it again on the text")
	case comment.Suggestion.Accepted == nil:
		return false, nil
	}
	standing := Rejected
	if *comment.Suggestion.Accepted {
		standing = Accepted
	}
	decided := core.Errorf(apicode.AlreadyActioned, "the suggestion was %s before this request", standing)
	if sent != standing {
		return false, decided
	}
	recorded, err := readSuggestionDecision(ctx, q, comment)
	if err != nil {
		return false, err
	}
	if recorded.At != "" && apiform.IdentityOf(recorded.Actor) != apiform.IdentityOf(actor) {
		return false, decided
	}
	return true, nil
}

func decidedMeanwhile(err error) bool {
	refused, ok := errors.AsType[*apicode.Refused](err)
	return ok && refused.Code == apicode.AlreadyActioned
}

func decisionRefusal(err error) error {
	if errors.Is(err, docs.ErrDecisionReadRequired) {
		return core.InputErrorf("precondition", apicode.PreconditionRequired,
			"an accept, and the reject of an insertion, name in precondition what was read of the document, and nothing is written without it: "+
				"send document, which is token in GET /api/v2/artifacts/{id}?include=text, or blocks, which are the id and the token of each block "+
				"that the suggestion stands in, from GET /api/v2/artifacts/{id}?include=blocks; the id of the document is anchor.artifact_id of the comment")
	}
	if malformed, ok := errors.AsType[*docs.ErrInvalidPrecondition](err); ok {
		return core.InputErrorf("precondition", apicode.InvalidInput, "%s", malformed.Error())
	}
	if refused, ok := errors.AsType[*apicode.Refused](err); ok && refused.Code == apicode.PostDeleted {
		return core.Errorf(apicode.CommentDeleted, "the comment is deleted")
	}
	if errors.Is(err, conversationkit.ErrAnchorDocumentMissing) {
		return core.Errorf(apicode.ArtifactNotFound, "%s", conversationkit.ErrAnchorDocumentMissing)
	}
	return err
}
