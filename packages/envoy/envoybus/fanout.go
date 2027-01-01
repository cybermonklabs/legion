package envoybus

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
)

const fanoutWindow = 500 * time.Millisecond

// DispatchFanout asks fan-out who follows a topic. It has a connection of its own, since fan-out answers
// Dispatch under natsgrant.FanoutDispatchAnswers alone and a connection has one reply prefix.
type DispatchFanout struct {
	requester *bus.EndpointRequester
}

// TopicFollowers is what the slices of fan-out that answered know about one topic. Followers is in no
// order. Incomplete says that a slice which answered may have left a follower out.
type TopicFollowers struct {
	Followers  []native.FanoutFollower
	Incomplete bool
}

// ConnectDispatchFanout connects in the background.
func ConnectDispatchFanout(name string, urls []string, environment func(string) (string, bool), options ...bus.DialOption) (*DispatchFanout, error) {
	requester, err := bus.ConnectEndpointRequester(name, urls, environment, natsgrant.FanoutDispatchAnswers, options...)
	if err != nil {
		return nil, err
	}
	return &DispatchFanout{requester: requester}, nil
}

// ReplyState, AwaitReplies, WasConfirmed and Close mean what they mean for RoleService.
func (f *DispatchFanout) ReplyState() (ReplyState, string) {
	state, words := f.requester.ReplyState()
	return ReplyState(state), words
}

func (f *DispatchFanout) AwaitReplies(ctx context.Context) error {
	return f.requester.AwaitReplies(ctx)
}

func (f *DispatchFanout) WasConfirmed() bool { return f.requester.WasConfirmed() }

func (f *DispatchFanout) Close() { f.requester.Close() }

// Followers asks who follows topic. The result also holds sessions that a person may not see, and the
// caller leaves those out. The question ends with an answer of each slice, with ctx or after 500 ms,
// whichever comes first, and the wait for the connection counts. It ends at once where no answer can come:
// nobody listens, or the connection is lost.
//
// Where a slice gave no answer, the error is an ErrUnavailable that names the slice, and the result holds
// what the others gave. A refusal and an answer that cannot be read are no answer, and one ERROR line for
// the question says why. A topic that fan-out takes no question about, such as one with a wildcard, is an
// ErrBadRequest, and nothing goes out.
func (f *DispatchFanout) Followers(ctx context.Context, topic string) (TopicFollowers, error) {
	question, err := native.FanoutQuestion{
		V: native.FanoutQuestionVersion, Requester: native.FanoutRequester{Sees: native.FanoutSeesAll}, Topic: topic,
	}.Encode()
	if err != nil {
		return TopicFollowers{}, &ErrBadRequest{Words: err.Error()}
	}
	var answers []native.FanoutAnswer
	var useless []error
	missing := native.MissingFanoutSlices(nil)
	ended := f.requester.RequestEach(ctx, fanoutWindow, natsgrant.FanoutAsk, question, func(body []byte) bool {
		answer, err := native.DecodeFanoutAnswer(body)
		switch {
		case err != nil:
			useless = append(useless, err)
		case answer.Refusal != nil:
			useless = append(useless, fmt.Errorf("refused as %s: %s", answer.Refusal.Code, answer.Refusal.Reason))
		case slices.Contains(missing, int(answer.Slice)):
			answers = append(answers, answer)
			missing = native.MissingFanoutSlices(answers)
		}
		return len(missing) == 0
	})
	if len(useless) > 0 {
		f.requester.Logger().Error("envoy fan-out gave an answer that does not count",
			slog.String("subject", natsgrant.FanoutAsk), slog.String("error", errors.Join(useless...).Error()))
	}
	var known TopicFollowers
	for _, answer := range answers {
		known.Followers = append(known.Followers, answer.Followers...)
		known.Incomplete = known.Incomplete || len(answer.Incomplete) > 0
	}
	if len(missing) > 0 {
		return known, unavailable(fmt.Errorf("fan-out gave no answer for its slices %v: %w", missing, ended))
	}
	return known, nil
}
