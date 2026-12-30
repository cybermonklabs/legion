package core

import (
	"context"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type AskFollowerList struct {
	Ask       string
	Followers *[]model.AskFollower
}

func (s *Server) ProjectAskThreads(ctx context.Context, viewer model.Viewer, threaded []model.Ask, threads []*displaymodel.AskThread) error {
	if access.SeesEveryRow(viewer) {
		return nil
	}
	lists := make([]AskFollowerList, len(threads))
	for index, thread := range threads {
		lists[index] = AskFollowerList{Ask: threaded[index].ID, Followers: &thread.Followers}
	}
	return s.ProjectAskFollowers(ctx, viewer, lists)
}

// ProjectAskFollowers leaves in each list the followers that viewer finds there.
func (s *Server) ProjectAskFollowers(ctx context.Context, viewer model.Viewer, lists []AskFollowerList) error {
	if access.SeesEveryRow(viewer) {
		return nil
	}
	var sessions []string
	for _, list := range lists {
		for _, follower := range *list.Followers {
			sessions = append(sessions, follower.SessionID)
		}
	}
	if len(sessions) == 0 {
		return nil
	}
	seen, err := s.SessionsInList(ctx, sessions, viewer)
	if err != nil {
		return err
	}
	for _, list := range lists {
		*list.Followers = slices.DeleteFunc(slices.Clone(*list.Followers), func(follower model.AskFollower) bool {
			return !seen[follower.SessionID]
		})
	}
	return ShownAskFollowers(WithHeldViewer(ctx, viewer), s.Deps.Store.Pool, lists)
}

// ShownAskFollowers leaves in each list, of sessions that ctx's reader sees, those that the reader finds there by what they
// follow the ask for (ShownReasons). Such a follow starts, for that reader, with the first entry that shows it.
func ShownAskFollowers(ctx context.Context, q store.Queryer, lists []AskFollowerList) error {
	viewer := ViewerFrom(ctx)
	var askIDs []string
	for _, list := range lists {
		if len(*list.Followers) != 0 {
			askIDs = append(askIDs, list.Ask)
		}
	}
	if len(askIDs) == 0 {
		return nil
	}
	if every, err := SeesEveryWriter(ctx, q); err != nil || every {
		return err
	}
	reasons, err := AskFollowReasons(ctx, q, askIDs)
	if err != nil {
		return err
	}
	var namings []AgentNaming
	for _, list := range lists {
		for _, follower := range *list.Followers {
			namings = append(namings, AgentNaming{Agent: follower.SessionID, Reasons: reasons[list.Ask][follower.SessionID]})
		}
	}
	shown, err := ShownReasons(ctx, q, namings)
	if err != nil {
		return err
	}
	at := 0
	for _, list := range lists {
		found, moved := make([]model.AskFollower, 0, len(*list.Followers)), false
		for _, follower := range *list.Followers {
			all, shows := namings[at].Reasons, shown[at]
			at++
			switch {
			case len(shows) == 0 && follower.SessionID != viewer.Session:
				continue
			case len(shows) != 0 && !shows[0].At.Equal(all[0].At):
				follower.Since, moved = shows[0].At, true
			}
			found = append(found, follower)
		}
		if moved {
			slices.SortStableFunc(found, func(a, b model.AskFollower) int { return a.Since.Compare(b.Since) })
		}
		*list.Followers = found
	}
	return nil
}
