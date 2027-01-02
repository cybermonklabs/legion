package core

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
)

// FanoutAnswer is what Envoy's fan-out says of who follows one topic: the topics of each session that it
// names. Silent is the refusal where a part of fan-out gave no answer, and what the other parts named stands
// beside it. At Incomplete, fan-out could not read what one session follows.
type FanoutAnswer struct {
	Topics     map[string][]string
	Silent     error
	Incomplete bool
}

// Gap is the refusal for a reader that needs every follower, and nil where the answer lacks none.
func (a FanoutAnswer) Gap() error {
	if a.Silent == nil && a.Incomplete {
		return ErrFollowersIncomplete()
	}
	return a.Silent
}

func ErrFollowersIncomplete() error {
	return Errorf(apicode.EnvoyUnavailable, "Envoy could not read what every agent follows, so one that follows this may be missing.")
}

// BesideFanout asks fan-out about each topic while listener asks the listener, so that the caller waits for
// the slower of the two alone. An error of listener ends the questions: a caller that has a use for fan-out's
// answers without the listener's keeps that error to itself.
func (s *Server) BesideFanout(ctx context.Context, topics []string, listener func() error) ([]FanoutAnswer, error) {
	if s.Deps.NativeFollowers == nil {
		return nil, listener()
	}
	answers := make([]FanoutAnswer, len(topics))
	group, asking := duty.NewGroup(ctx, 0)
	for index, topic := range topics {
		group.Go(func() error {
			answers[index] = s.askFanout(asking, topic)
			return nil
		})
	}
	group.Go(listener)
	return answers, group.Wait()
}

func (s *Server) askFanout(ctx context.Context, topic string) FanoutAnswer {
	known, err := s.Deps.NativeFollowers.Followers(ctx, topic)
	answer := FanoutAnswer{Topics: make(map[string][]string, len(known.Followers)), Incomplete: known.Incomplete}
	for _, follower := range known.Followers {
		answer.Topics[follower.Session] = follower.Topics
	}
	if err != nil {
		answer.Silent = DependencyRefusal(ctx, err, Errorf(apicode.EnvoyUnavailable, "Envoy did not say which agents follow this. Try again in a moment."), func() {
			if ctx.Err() == nil {
				s.Log().WarnContext(ctx, "dispatch: Envoy's fan-out did not say who follows a topic",
					"operation", RouteName(ctx), "code", apicode.EnvoyUnavailable.Name(), "topic", topic, "error", err)
			}
		})
	}
	return answer
}
