package conversationkit

import (
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/inbox/threads"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

func checkMentionRoute(target string) error {
	if login, person := strings.CutPrefix(target, "person:"); person && text.IsPersonLogin(login) {
		return nil
	}
	if _, err := model.ParseRoute(target); err != nil {
		return core.Errorf(apicode.MentionInput, "mention target must be role:<name>, session:<id>, or person:<login>")
	}
	return nil
}

func commentPartiesOf(input core.CommentInput, body []text.Located) (threads.Parties, error) {
	parties := threads.Parties{Targets: make([]string, 0, len(input.Mentions)+len(body))}
	seen := make(map[string]struct{}, len(input.Mentions)+len(body))
	for _, mention := range input.Mentions {
		if err := checkMentionRoute(mention.Target); err != nil {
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
	if firstUnroutable, unroutable := threads.ReadParties(&parties, seen, body); unroutable {
		return threads.Parties{}, checkMentionRoute(firstUnroutable)
	}
	return parties, nil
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

func CommentTurnRefusal(input core.CommentInput, askThread bool) error {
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

func CommentBodyRefusal(input core.CommentInput) error {
	if input.Suggestion == nil && strings.TrimSpace(input.Body) == "" {
		return core.Errorf(apicode.InvalidComment, "comment body is required")
	}
	return nil
}

func CommentClosedWrite(input core.CommentInput) core.ClosedWrite {
	// A suggestion is the one comment write a closed issue refuses (refuseClosed).
	if input.Suggestion != nil {
		return core.RefusedWhenClosed
	}
	return core.TakenWhenClosed
}
