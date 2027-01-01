package conversationkit

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
)

// fanoutAnswer is what Envoy's fan-out says of who follows one subject: the topics of each session that it
// names. silent is the refusal where a part of fan-out gave no answer. What the other parts named stands
// beside it, since a press on one of those sessions needs no more.
type fanoutAnswer struct {
	topics     map[string][]string
	silent     error
	incomplete bool
}

func (a fanoutAnswer) gap() error {
	if a.silent == nil && a.incomplete {
		return errFollowersIncomplete()
	}
	return a.silent
}

func errFollowersIncomplete() error {
	return core.Errorf(apicode.EnvoyUnavailable, "Envoy could not read what every agent follows, so one that follows this may be missing.")
}

// besideFanout asks fan-out about each subject while listener asks the listener, so that a person waits for
// the slower of the two alone. A listener that fails ends the questions, since its error is then the answer.
func (s *Server) besideFanout(ctx context.Context, subjects []EventSubject, listener func() error) ([]fanoutAnswer, error) {
	if s.Deps.NativeFollowers == nil {
		return nil, listener()
	}
	answers := make([]fanoutAnswer, len(subjects))
	group, asking := duty.NewGroup(ctx, 0)
	for index, subject := range subjects {
		group.Go(func() error {
			answers[index] = s.askFanout(asking, subject.anyEvent())
			return nil
		})
	}
	group.Go(listener)
	return answers, group.Wait()
}

func (s *Server) askFanout(ctx context.Context, topic string) fanoutAnswer {
	known, err := s.Deps.NativeFollowers.Followers(ctx, topic)
	answer := fanoutAnswer{topics: make(map[string][]string, len(known.Followers)), incomplete: known.Incomplete}
	for _, follower := range known.Followers {
		answer.topics[follower.Session] = follower.Topics
	}
	if err != nil {
		answer.silent = core.DependencyRefusal(ctx, err, core.Errorf(apicode.EnvoyUnavailable, "Envoy did not say which agents follow this. Try again in a moment."), func() {
			if ctx.Err() == nil {
				s.Log().WarnContext(ctx, "dispatch: Envoy's fan-out did not say who follows a topic",
					"operation", core.RouteName(ctx), "code", apicode.EnvoyUnavailable.Name(), "topic", topic, "error", err)
			}
		})
	}
	return answer
}
