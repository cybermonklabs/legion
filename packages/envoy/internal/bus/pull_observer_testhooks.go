//go:build testhooks || envoy_observation_test

package bus

import "context"

// PullOrigin names the relay run whose pull sends a session consumer's pull requests: the session,
// the relay and its run, and the binding the run's relay started under, "" where the caller knows
// none. The caller puts it on the context it calls SessionConsumers.Pull with (WithPullOrigin).
type PullOrigin struct {
	SessionID string
	RelayID   string
	RunID     string
	BindID    string
}

type pullOriginKey struct{}

// WithPullOrigin is ctx carrying origin, which SessionConsumers.Pull reads from its context, once,
// for every request the pull sends; a context derived from the one returned, a call's timeout
// among them, carries it too. Only a pull with an observer reads it (SetPullObserver).
func WithPullOrigin(ctx context.Context, origin PullOrigin) context.Context {
	return context.WithValue(ctx, pullOriginKey{}, origin)
}

// PullOriginOf is the origin ctx carries (WithPullOrigin), and whether it carries one.
func PullOriginOf(ctx context.Context) (PullOrigin, bool) {
	origin, ok := ctx.Value(pullOriginKey{}).(PullOrigin)
	return origin, ok
}

// PullRequestKind says which of a pull's requests one is: the first, which Pull sends, or a
// renewal, which Next sends once the request before it was delivered in full or ended.
type PullRequestKind uint8

const (
	PullRequestFirst PullRequestKind = iota + 1
	PullRequestRenewal
)

// String is the kind's name: "first" or "renewal".
func (k PullRequestKind) String() string {
	switch k {
	case PullRequestFirst:
		return "first"
	case PullRequestRenewal:
		return "renewal"
	}
	return "unknown"
}

// PullRequest is one pull request ($JS.API.CONSUMER.MSG.NEXT) a pull sends, as its observer is
// told of it: the origin its Pull's context carried, the consumer it asks, the inbox the server
// answers it on, and its ordinal among the pull's requests, counting from 1 for the first, with
// its kind. A request the pull did not publish because its call's context ended first takes no
// ordinal, so the request sent after it takes the same one.
type PullRequest struct {
	Origin   PullOrigin
	Consumer string
	Inbox    string
	Ordinal  uint64
	Kind     PullRequestKind
}

// PullObserver hears each pull request a pull sends (SessionConsumers.SetPullObserver).
type PullObserver interface {
	BeforeRequest(ctx context.Context, request PullRequest)
	RequestSent(request PullRequest, err error)
}

type consumersPullObserver struct{ pullObserver PullObserver }

// SetPullObserver sets the observer for pulls started after this call. Those pulls report
// the origin supplied by WithPullOrigin; a pull with no observer does not read the origin.
func (s *SessionConsumers) SetPullObserver(observer PullObserver) {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	s.pullObserver = observer
}

type pullObserved struct {
	observer PullObserver
	origin   PullOrigin
	asked    PullRequest
}

func (s *SessionConsumers) pullObservedForTest(ctx context.Context) pullObserved {
	s.pendingMu.Lock()
	defer s.pendingMu.Unlock()
	if s.pullObserver == nil {
		return pullObserved{}
	}
	origin, _ := PullOriginOf(ctx)
	return pullObserved{observer: s.pullObserver, origin: origin}
}

func (o *pullObserved) beforeRequestForTest(ctx context.Context, consumer, inbox string, ordinal uint64) {
	if o.observer == nil {
		return
	}
	kind := PullRequestRenewal
	if ordinal == 1 {
		kind = PullRequestFirst
	}
	o.asked = PullRequest{Origin: o.origin, Consumer: consumer, Inbox: inbox, Ordinal: ordinal, Kind: kind}
	o.observer.BeforeRequest(ctx, o.asked)
}

func (o *pullObserved) afterRequestForTest(err error) {
	if o.observer != nil {
		o.observer.RequestSent(o.asked, err)
	}
}
