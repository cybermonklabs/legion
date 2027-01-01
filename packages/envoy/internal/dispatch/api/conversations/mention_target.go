package conversations

import (
	"context"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type ResolvedMention struct {
	Target       string
	Delivery     string
	SessionID    *string
	ResolveError string

	title            string
	attemptSessionID string
	holderEpoch      uint64
	redirect         *handoffRedirect[ResolvedMention]
	nobodyHolds      bool
	// reachHeld carries deliveryTarget.reachHeld: Dispatch's own checks of a Legion role gave this
	// ResolveError, so no path sends this post to the role.
	reachHeld bool
	// namesExactly has the attempt name this session, or none, in place of the one it named before.
	// Without it an attempt keeps the first session it named.
	namesExactly bool
	// namesNobody says that no login of the session that the read found for a role gets the post (judgedHolder), so the
	// attempt names no session, and its failure says what it says for a role that no session holds.
	namesNobody bool
}

func (s *Server) resolveMentionTarget(ctx context.Context, writer PostWriter, target, delivery string) ResolvedMention {
	route, err := model.ParseRoute(target)
	if err != nil {
		return ResolvedMention{Target: target, Delivery: delivery, ResolveError: err.Error()}
	}
	return resolvedMention(target, delivery, s.ResolveDeliveryTarget(ctx, writer, route, delivery))
}

func resolvedMention(target, delivery string, found DeliveryTarget) ResolvedMention {
	item := ResolvedMention{
		Target: target, Delivery: delivery, ResolveError: found.resolveError,
		title: found.title, attemptSessionID: found.sessionID, holderEpoch: found.holderEpoch,
		nobodyHolds: found.nobodyHolds, reachHeld: found.reachHeld,
	}
	if found.redirect != nil {
		item.redirect = &handoffRedirect[ResolvedMention]{
			keepForRole:    found.redirect.keepForRole,
			listenerAnswer: resolvedMention(target, delivery, found.redirect.listenerAnswer),
		}
	}
	if found.sessionID != "" && !strings.HasPrefix(found.resolveError, contracts.NoLiveSession+" ") {
		item.SessionID = new(found.sessionID)
	}
	return item
}

func refusedMentionAnswer(mention ResolvedMention, pending *model.CommentDelivery, refused *ResolvedMention) *ResolvedMention {
	switch {
	case refused == nil:
		return nil
	case pending == nil || pending.SessionID == nil:
		return refused
	case mention.redirect != nil && mention.SessionID != nil && *mention.SessionID == *pending.SessionID:
		return &mention.redirect.listenerAnswer
	default:
		return nil
	}
}
