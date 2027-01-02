package conversations

import (
	"context"

	"github.com/sjawhar/envoy/dispatchops/comments"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type postTarget struct{ member, value string }

// postPlace is where a comment goes: what holds it, and the comment or the question that it answers.
type postPlace struct {
	owner        core.Owner
	replyTo, ask *string
}

func (place postPlace) direct() bool { return place.owner.SessionID != nil }

func (place postPlace) answers() bool { return place.replyTo != nil || place.ask != nil }

func targetOf(sent CommentSent) (postTarget, error) {
	if sent.Attempt {
		return postTarget{}, core.InputErrorf("attempt", apicode.InvalidInput,
			"this address takes no attempt: POST /api/v2/deliveries/{id}/replies answers a delivery")
	}
	var named []postTarget
	for _, target := range []struct {
		member string
		value  *string
	}{
		{"issue", sent.Issue}, {"artifact", sent.Artifact}, {"agent", sent.Agent}, {"reply_to", sent.ReplyTo}, {"ask", sent.Ask},
	} {
		if target.value != nil {
			named = append(named, postTarget{target.member, *target.value})
		}
	}
	switch len(named) {
	case 0:
		return postTarget{}, core.InputErrorf("issue", apicode.InvalidInput,
			"the comment names nothing that it goes to: send exactly one of issue, artifact and agent for a new comment, or of reply_to and ask for a reply")
	case 1:
		return named[0], nil
	}
	return postTarget{}, core.InputErrorf(named[1].member, apicode.InvalidInput,
		"%s and %s both say where the comment goes: send exactly one of issue, artifact, agent, reply_to and ask", named[0].member, named[1].member)
}

func (s *Server) placeOf(ctx context.Context, target postTarget) (postPlace, error) {
	pool := s.Deps.Store.Pool
	switch target.member {
	case "agent":
		session, err := core.RequestSessionID(core.StepPath{"session_id": target.value})
		return postPlace{owner: core.SessionOwner(session)}, err
	case "issue":
		return postPlace{owner: core.IssueOwner(target.value)}, s.namedRowRefusal(ctx, routing.ProjectPathIssue, target.value)
	case "artifact":
		if err := s.namedRowRefusal(ctx, routing.ProjectPathArtifact, target.value); err != nil {
			return postPlace{}, err
		}
		_, owner, err := s.DocumentOwnerOf(ctx, pool, target.value, core.ApiV2, core.RefusesDeleted)
		return postPlace{owner: owner}, err
	case "ask":
		if err := s.namedRowRefusal(ctx, routing.ProjectPathAsk, target.value); err != nil {
			return postPlace{}, err
		}
		id, _ := asks.IDOf(target.value)
		facts, err := asks.FactsUnchecked(ctx, pool, id)
		if err != nil {
			return postPlace{}, err
		}
		return postPlace{owner: ownerOfPost(facts.IssueKey, facts.ArtifactID, nil), ask: &facts.ID}, nil
	}
	if err := s.readRefusal(ctx, routing.ProjectPathComment, target.value); err != nil {
		return postPlace{}, err
	}
	answered, err := conversationkit.Of(s.Server).LoadComment(ctx, pool, target.value)
	if err != nil {
		return postPlace{}, err
	}
	place := postPlace{owner: ownerOfPost(answered.IssueKey, answered.ArtifactID, answered.DirectSessionID), replyTo: &answered.ID}
	if place.direct() {
		return place, nil
	}
	return place, s.projectRefusal(ctx, routing.ProjectPathComment, answered.ID)
}

func ownerOfPost(issue, artifact, session *string) core.Owner {
	return core.Owner{IssueKey: issue, ArtifactID: artifact, SessionID: session}
}

// namedRowRefusal is why the caller may not write to the row that a member of the body names: as for a row that does not exist
// where the caller may not see it, and the refusal of its scope where its credential does not cover the row's project.
func (s *Server) namedRowRefusal(ctx context.Context, of routing.ProjectPath, named string) error {
	if err := s.readRefusal(ctx, of, named); err != nil {
		return err
	}
	return s.projectRefusal(ctx, of, named)
}

func (s *Server) readRefusal(ctx context.Context, of routing.ProjectPath, named string) error {
	switch of {
	case routing.ProjectPathIssue:
		return s.IssueReadRefusal(ctx, named)
	case routing.ProjectPathArtifact:
		return s.RowReadRefusal(ctx, named, core.ArtifactNotFound(), of)
	case routing.ProjectPathAsk:
		return s.RowReadRefusal(ctx, named, askroutes.NoAsk(named), of)
	}
	return s.RowReadRefusal(ctx, named, missingCommentV2(named), of)
}

func (s *Server) projectRefusal(ctx context.Context, of routing.ProjectPath, named string) error {
	kit, resolve := requestkit.Of(s.Server), core.ProjectResolver(s.ProjectOfComment)
	switch of {
	case routing.ProjectPathIssue:
		resolve = kit.ProjectOfIssue
	case routing.ProjectPathArtifact:
		resolve = kit.ProjectOfArtifact
	case routing.ProjectPathAsk:
		resolve = kit.ProjectOfAsk
	}
	return s.ProjectWriteRefusal(ctx, resolve, core.StepPath{"id": named, "key": named})
}

// memberRefusal is the refusal of a member that says nothing at the place the comment goes to.
func memberRefusal(sent comments.CommentPost, place postPlace) error {
	direct, answers, onIssue := place.direct(), place.answers(), place.owner.IssueKey != nil
	for _, member := range []struct {
		name       string
		sent, fits bool
		of         string
	}{
		{"reply_to_block", sent.ReplyToBlock != nil, answers, "a reply"},
		{"anchor", sent.Anchor != nil, !direct && !answers, "a new comment on an issue or a document"},
		{"suggestion", sent.Suggestion != nil, !direct && !answers, "a new comment on an issue or a document"},
		{"under", sent.Under != nil, onIssue && !answers, "a new comment on an issue"},
		{"after", sent.After != nil, onIssue && !answers, "a new comment on an issue"},
		{"responds_to", sent.RespondsTo != nil, onIssue && !answers, "a new comment on an issue"},
		{"turn", sent.Turn != nil, !direct && answers, "a comment under a question"},
		{"visibility", sent.Visibility != "", !direct, "a comment on an issue or a document"},
		{"connected_only", sent.ConnectedOnly, direct, "a text to an agent"},
	} {
		if member.sent && !member.fits {
			return core.InputErrorf(member.name, apicode.InvalidInput, "%s is for %s, which this comment is not: leave it out", member.name, member.of)
		}
	}
	return nil
}
