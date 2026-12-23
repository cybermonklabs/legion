package api

import (
	"context"
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func provedFollowerSelf(actor model.Actor, sessionID string) bool {
	return actor.Proven && actor.SameAs(model.Actor{Kind: "session", ID: sessionID})
}

func (s *server) checkFollowerReach(actor model.Actor, sessionID string) bool {
	return s.deps.Envoy != nil && !provedFollowerSelf(actor, sessionID)
}

func (s *server) followerReached(r *http.Request, own owner, sessionID string) (bool, error) {
	viewer, err := s.callerViewer(r)
	if err != nil {
		return false, err
	}
	return s.followerSessionReachAtWrite(r.Context(), viewer, own, sessionID)
}

func writeInaccessibleFollower(w http.ResponseWriter, r *http.Request, sessionID string) {
	writeError(w, r, apicode.TargetNotFound, contracts.NoLiveSession+" "+sessionID)
}

// Filter the rendered lists, not the stored rows: an authorized writer can still reach a
// follower omitted from another reader's answer.
func (s *server) filterAskFollowers(ctx context.Context, viewer func(context.Context) (model.Viewer, error), lists ...*[]model.AskFollower) error {
	if s.deps.Envoy == nil {
		return nil
	}
	var sessions []string
	for _, list := range lists {
		for _, follower := range *list {
			sessions = append(sessions, follower.SessionID)
		}
	}
	hidden, err := s.hiddenSessionsOf(ctx, sessions, viewer)
	if err != nil || len(hidden) == 0 {
		return err
	}
	for _, list := range lists {
		*list = slices.DeleteFunc(*list, func(follower model.AskFollower) bool { return hidden[follower.SessionID] })
	}
	return nil
}
