package conversationkit

import (
	"context"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/threads"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/listenerwire"
)

// CheckMentionRoute is the refusal of a mention target that a caller writes, or nil for one that a post may store.
func CheckMentionRoute(target string) error {
	if login, person := strings.CutPrefix(target, "person:"); person && text.IsPersonLogin(login) {
		return nil
	}
	_, err := core.WrittenRoute(target, apicode.MentionInput, "mention target must be role:<name>, session:<id>, or person:<login>")
	return err
}

func commentPartiesOf(input core.CommentInput, body []text.Located) (threads.Parties, error) {
	parties := threads.Parties{Targets: make([]string, 0, len(input.Mentions)+len(body))}
	seen := make(map[string]struct{}, len(input.Mentions)+len(body))
	for _, mention := range input.Mentions {
		if err := CheckMentionRoute(mention.Target); err != nil {
			return threads.Parties{}, err
		}
		if _, duplicate := seen[mention.Target]; duplicate {
			return threads.Parties{}, core.Errorf(apicode.MentionInput, "mentions must not repeat a target")
		}
		seen[mention.Target] = struct{}{}
		if login, person := strings.CutPrefix(mention.Target, "person:"); person {
			parties.People = append(parties.People, login)
			parties.Explicit = append(parties.Explicit, login)
		} else {
			parties.Targets = append(parties.Targets, mention.Target)
		}
	}
	parties.Named = len(input.Mentions) > 0
	listed := len(parties.Targets)
	if firstUnroutable, unroutable := threads.ReadParties(&parties, seen, body); unroutable {
		return threads.Parties{}, CheckMentionRoute(firstUnroutable)
	}
	for _, target := range parties.Targets[listed:] {
		if err := CheckMentionRoute(target); err != nil {
			return threads.Parties{}, err
		}
	}
	return parties, nil
}

func MentionedInBody(ctx context.Context, body []text.Located) []text.Located {
	if !OnMessageRoute(ctx) {
		return body
	}
	return slices.DeleteFunc(body, func(located text.Located) bool { return located.Kind != "person" })
}

func ValidateCommentMentions(input core.CommentInput, body []text.Located) (string, threads.Parties, error) {
	parties, err := commentPartiesOf(input, body)
	if err != nil {
		return "", threads.Parties{}, err
	}
	if !parties.Named {
		if input.Delivery != nil {
			return "", threads.Parties{}, core.Errorf(apicode.MentionInput, "delivery requires mentions")
		}
		return "", threads.Parties{}, nil
	}
	if len(parties.Targets) > contracts.MaxCommentMentions {
		return "", threads.Parties{}, core.Errorf(apicode.MentionInput, "mentions allow at most %d targets", contracts.MaxCommentMentions)
	}
	delivery := "steer"
	if input.Delivery != nil {
		delivery = *input.Delivery
		if !listenerwire.IsDeliveryMode(delivery) {
			return "", threads.Parties{}, core.Errorf(apicode.MentionInput, "delivery must be one of btw, aside, steer")
		}
	}
	return delivery, parties, nil
}

func commentTurnRefusal(input core.CommentInput, askThread bool) error {
	if input.Turn == nil {
		return nil
	}
	if !askThread {
		refusal := core.Errorf(apicode.TurnRequiresAsk, "turn is only valid on a reply to an ask")
		if input.ReplyTo == nil && input.Anchor == nil && input.Suggestion == nil {
			refusal.Input = "ask_id"
		}
		return refusal
	}
	if *input.Turn != "human" && *input.Turn != "agent" {
		return core.Errorf(apicode.InvalidComment, "turn must be human or agent")
	}
	return nil
}

func commentNoteRefusal(owner core.Owner, actor model.Actor, input core.CommentInput, parties threads.Parties) error {
	if !input.Note {
		return nil
	}
	var why string
	switch {
	case owner.IssueKey == nil:
		why = "note marks a comment for everyone on its issue, and a comment on a project document is on no issue"
	case actor.Kind != "session":
		why = "note marks an agent's comment, and a person's comment stands under All in the issue's Threads already"
	case input.ReplyTo != nil || input.AskID != nil:
		why = "note marks the first comment of a thread, and a reply stands in the thread that it answers"
	case input.Anchor != nil || input.Suggestion != nil:
		why = "note marks a comment on the issue itself, and one on a document's text stands under All in the issue's Threads already"
	case len(parties.People) > 0:
		why = "note marks a comment that names nobody, and one that names a person stands under All in the issue's Threads already"
	case len(parties.Targets) > 0:
		why = "note marks a comment for everyone on the issue, and this one goes to the agents that it names"
	default:
		return nil
	}
	return core.Errorf(apicode.InvalidComment, "%s: send it without note", why)
}

func commentBodyRefusal(input core.CommentInput) error {
	if input.Suggestion == nil && strings.TrimSpace(input.Body) == "" {
		return core.Errorf(apicode.InvalidComment, "comment body is required")
	}
	return nil
}

func commentClosedWrite(input core.CommentInput) core.ClosedWrite {
	// A suggestion is the one comment write a closed issue refuses (refuseClosed).
	if input.Suggestion != nil {
		return core.RefusedWhenClosed
	}
	return core.TakenWhenClosed
}
