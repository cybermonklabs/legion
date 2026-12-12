package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// observedRequest is one call a recordingObserver heard: before or after a request's publish, with
// the context the request was sent under (before) or its publish's result (sent).
type observedRequest struct {
	request PullRequest
	before  bool
	ctx     context.Context
	err     error
}

// recordingObserver is a PullObserver that hands every call it hears to calls, in the order it
// heard them, and runs before, when set, inside each BeforeRequest: where a row cancels the
// request's context, as a barrier's hold that ends with its run does.
type recordingObserver struct {
	calls  chan observedRequest
	before func(ctx context.Context, request PullRequest)
}

func newRecordingObserver() *recordingObserver {
	return &recordingObserver{calls: make(chan observedRequest, 64)}
}

func (o *recordingObserver) BeforeRequest(ctx context.Context, request PullRequest) {
	o.calls <- observedRequest{request: request, before: true, ctx: ctx}
	if o.before != nil {
		o.before(ctx, request)
	}
}

func (o *recordingObserver) RequestSent(request PullRequest, err error) {
	o.calls <- observedRequest{request: request, err: err}
}

// next is the next call the observer heard, waited for through the shared wait.
func (o *recordingObserver) next(t *testing.T, what string) observedRequest {
	t.Helper()
	return testwait.Receive(t, what, o.calls)
}

// requestTap is an ordinary core subscription of the test's own to the pull requests of the
// consumers it names ($JS.API.CONSUMER.MSG.NEXT.<stream>.<consumer>), on a connection of its own:
// the server's own JetStream API takes each request, and the tap is handed a copy, so it sees each
// request that reached the server, in the order the one connection that sent them published them.
type requestTap struct {
	sub *nats.Subscription
}

func tapRequests(t *testing.T, subject string) *requestTap {
	t.Helper()
	conn := testnats.Connect(t, testnats.URL(t))
	sub, err := conn.SubscribeSync(subject)
	if err != nil {
		t.Fatalf("subscribe to the pull requests on %s: %v", subject, err)
	}
	if err := conn.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush the subscription to %s: %v", subject, err)
	}
	return &requestTap{sub: sub}
}

// next is the next request the tap saw, waited for through the shared wait.
func (tap *requestTap) next(t *testing.T, what string) *nats.Msg {
	t.Helper()
	msg, err := tap.sub.NextMsgWithContext(testwait.Context(t))
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	return msg
}

// requireRequest requires msg, a request the tap saw, to be request as its observer named it: sent
// to request's consumer's pull subject, answered on its inbox, asking for a batch that expires.
func requireRequest(t *testing.T, msg *nats.Msg, request PullRequest) {
	t.Helper()
	var body struct {
		Batch   int           `json:"batch"`
		Expires time.Duration `json:"expires"`
	}
	if err := json.Unmarshal(msg.Data, &body); err != nil {
		t.Fatalf("decode the pull request on %s: %v", msg.Subject, err)
	}
	if msg.Subject != consumerAPI("MSG.NEXT", request.Consumer) || msg.Reply != request.Inbox || body.Batch != sessionPullBatch || body.Expires <= 0 {
		t.Fatalf("the server was sent a request on %s answered on %s asking %+v, want request %d of consumer %s answered on %s",
			msg.Subject, msg.Reply, body, request.Ordinal, request.Consumer, request.Inbox)
	}
}

// A pull tells its observer of each request it publishes, the first that Pull sends and the
// renewal Next sends once the first expired with nothing delivered, and the server is sent exactly
// those requests: each told request matches, by consumer, reply inbox and ordinal, the request a
// tap of the consumer's pull subject saw next. Each request carries the origin the caller's context
// named at Pull, through the timeout Pull was called under; each is told before its publish under
// the context of the call that sends it, Pull's for the first and Next's for the renewal; each
// publish's result is nil. The first request expires at the server after a second
// (pullExpires) with nothing stored, so the renewal is the empty expiry's, and the pull's stall
// runs on a fake clock nothing moves, so only the expiry can end the first request.
func TestThePullObserverSeesInitialAndEmptyRenewedRequests(t *testing.T) {
	t.Parallel()
	owner, consumers := sessionConsumersOnStream(t)
	const session = "ses_pull_observed"
	agent := contracts.LegacyAgentSubject(session)
	if _, err := consumers.Ensure(context.Background(), session, []string{agent}, 0); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	name, _ := SessionConsumerName(session)
	tap := tapRequests(t, consumerAPI("MSG.NEXT", name))
	consumers.pullExpires, consumers.pullHeartbeat = time.Second, 400*time.Millisecond
	consumers.pullClock = clocktest.New(time.Now())
	observer := newRecordingObserver()
	consumers.SetPullObserver(observer)

	origin := PullOrigin{SessionID: session, RelayID: "relay-observed", RunID: "run-observed", BindID: "bind-observed"}
	call, cancel := context.WithTimeout(WithPullOrigin(context.Background(), origin), time.Hour)
	defer cancel()
	pull, err := consumers.Pull(call, session, fixedName(t, session))
	if err != nil {
		t.Fatalf("pull %s: %v", session, err)
	}
	t.Cleanup(pull.Stop)

	nextCtx, cancelNext := context.WithCancel(context.Background())
	defer cancelNext()
	answered := make(chan nextAnswer, 1)
	for _, want := range []struct {
		ordinal uint64
		kind    PullRequestKind
		ctx     context.Context
		what    string
	}{
		{1, PullRequestFirst, call, "the first request, which Pull sends"},
		{2, PullRequestRenewal, nextCtx, "the renewal Next sends once the first expired empty"},
	} {
		if want.ordinal == 2 {
			go func() {
				msg, err := pull.Next(nextCtx)
				answered <- nextAnswer{msg, err}
			}()
		}
		wantRequest := PullRequest{Origin: origin, Consumer: name, Inbox: pull.inbox, Ordinal: want.ordinal, Kind: want.kind}
		before := observer.next(t, "the observer to be told before "+want.what)
		if !before.before || before.request != wantRequest || before.ctx != want.ctx {
			t.Fatalf("before %s the observer was told %+v (before %t, its call's context the one sent under: %t), want %+v before its publish under that call's context",
				want.what, before.request, before.before, before.ctx == want.ctx, wantRequest)
		}
		sent := observer.next(t, "the observer to be told of the publish of "+want.what)
		if sent.before || sent.request != wantRequest || sent.err != nil {
			t.Fatalf("after %s the observer was told %+v (before %t), %v; want %+v published", want.what, sent.request, sent.before, sent.err, wantRequest)
		}
		requireRequest(t, tap.next(t, "the server to be sent "+want.what), wantRequest)
	}

	stored := publishStored(t, owner, agent, "after the renewal")
	got := testwait.Receive(t, "the Next that sent the renewal to hand over the message stored after it", answered)
	if got.err != nil || got.msg.StreamSeq != stored {
		t.Fatalf("the Next that sent the renewal answered sequence %d, %v; want %d", got.msg.StreamSeq, got.err, stored)
	}
}

// A pull renews its request only once it has handed on every delivery that request brought, and
// the status that ended it, if any: never while a delivery the server sent before the request ended
// is still queued, so what the consumer delivered before a renewal reaches the caller before
// anything the renewal brings. The messages are stored before the pull starts, so its first
// request takes them at once. In one row that request asks for more than they are and expires at
// the server after a second (pullExpires), and the row waits until the pull holds them and then the
// server's 408; in the other the messages fill its whole batch (sessionPullBatch, the consumer's
// MaxAckPending), and the request, which expires only after an hour, ends with its last delivery.
// A renewal's publish tells the observer before the Next that sends it returns, so an observer that
// heard nothing after each Next that handed on a queued message proves no renewal went out while
// those were queued. The Next after them sends the renewal, which the observer is told of and the
// tap of the consumer's pull subject sees next. The pull's stall runs on a fake clock nothing
// moves, so only the server can end the first request.
func TestAPullRenewsOnlyAfterTheDeliveriesQueuedBeforeItsRequestEnded(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		stored  int
		expires time.Duration
		ended   []string
	}{
		{name: "the request expired", stored: 2, expires: time.Second, ended: []string{pullStatusExpired}},
		{name: "the request's batch was delivered", stored: sessionPullBatch, expires: time.Hour},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			owner, consumers := sessionConsumersOnStream(t)
			const session = "ses_pull_renewal_order"
			agent := contracts.LegacyAgentSubject(session)
			if _, err := consumers.Ensure(context.Background(), session, []string{agent}, 0); err != nil {
				t.Fatalf("ensure: %v", err)
			}
			name, _ := SessionConsumerName(session)
			tap := tapRequests(t, consumerAPI("MSG.NEXT", name))
			consumers.pullExpires, consumers.pullHeartbeat = row.expires, 400*time.Millisecond
			consumers.pullClock = clocktest.New(time.Now())
			observer := newRecordingObserver()
			consumers.SetPullObserver(observer)
			stored := make([]uint64, row.stored)
			for i := range stored {
				stored[i] = publishStored(t, owner, agent, fmt.Sprintf("queued %d", i))
			}

			pull, err := consumers.Pull(context.Background(), session, fixedName(t, session))
			if err != nil {
				t.Fatalf("pull %s: %v", session, err)
			}
			t.Cleanup(pull.Stop)
			first := PullRequest{Consumer: name, Inbox: pull.inbox, Ordinal: 1, Kind: PullRequestFirst}
			for _, before := range []bool{true, false} {
				if call := observer.next(t, "the observer to hear the first request"); call.request != first || call.before != before || call.err != nil {
					t.Fatalf("the observer heard %+v (before %t), %v; want %+v (before %t) published", call.request, call.before, call.err, first, before)
				}
			}
			requireRequest(t, tap.next(t, "the server to be sent the first request"), first)
			want := append(slices.Repeat([]string{"message"}, row.stored), row.ended...)
			testwait.Until(t, fmt.Sprintf("the pull to hold the %d messages, then %v", row.stored, row.ended), func() (string, bool) {
				pull.mu.Lock()
				defer pull.mu.Unlock()
				held := make([]string, len(pull.queue))
				for i, msg := range pull.queue {
					held[i] = "message"
					if status, _ := pullStatus(msg); status != "" {
						held[i] = status
					}
				}
				return fmt.Sprintf("%d answers, the last %s", len(held), strings.Join(held[max(0, len(held)-3):], ", ")), slices.Equal(held, want)
			})

			for i, seq := range stored {
				if msg := next(t, pull); msg.StreamSeq != seq {
					t.Fatalf("Next %d handed on sequence %d, want %d", i+1, msg.StreamSeq, seq)
				}
				select {
				case call := <-observer.calls:
					t.Fatalf("once Next had handed on %d of the %d messages queued before the first request ended, the observer heard %+v (before %t): a request went out while the rest were queued",
						i+1, len(stored), call.request, call.before)
				default:
				}
			}

			// The batch stays unacked: the consumers' ack wait outlasts the test binary's deadline
			// (sessionConsumersOnStream, pastTheDeadline), so the renewal cannot be handed it again.
			renewalCtx, cancelRenewal := context.WithCancel(context.Background())
			defer cancelRenewal()
			answered := make(chan nextAnswer, 1)
			go func() {
				msg, err := pull.Next(renewalCtx)
				answered <- nextAnswer{msg, err}
			}()
			renewal := PullRequest{Consumer: name, Inbox: pull.inbox, Ordinal: 2, Kind: PullRequestRenewal}
			for _, before := range []bool{true, false} {
				if call := observer.next(t, "the observer to hear the renewal"); call.request != renewal || call.before != before || call.err != nil {
					t.Fatalf("the observer heard %+v (before %t), %v; want %+v (before %t) published", call.request, call.before, call.err, renewal, before)
				}
			}
			requireRequest(t, tap.next(t, "the server to be sent the renewal"), renewal)
			cancelRenewal()
			if got := testwait.Receive(t, "the Next that sent the renewal to end with its context", answered); !errors.Is(got.err, context.Canceled) {
				t.Fatalf("the Next that sent the renewal answered sequence %d, %v; want %v, nothing stored after the renewal", got.msg.StreamSeq, got.err, context.Canceled)
			}
		})
	}
}

// A pull whose call's context ends before a request's publish sends no request: neither the first,
// which Pull sends, nor a renewal, which Next sends once the first expired. The observer cancels
// the call's context as it is told of the request, where a barrier's hold ends when its run is
// cancelled, and the call answers the cancellation, the observer hears of no publish, and the tap of
// both consumers' pull subjects, on the server the pulls send to, sees the next request each
// absence is proved by: a request a later live pull sends on the same connection, which the server
// would have been sent after the cancelled one. The pull whose renewal was cancelled then sends
// that renewal under a live context, as the same ordinal, since the cancelled one was never sent.
func TestACanceledSessionPullSendsNoRequest(t *testing.T) {
	t.Parallel()
	owner, consumers := sessionConsumersOnStream(t)
	const cancelled, marker = "ses_pull_cancelled", "ses_pull_marker"
	for _, session := range []string{cancelled, marker} {
		if _, err := consumers.Ensure(context.Background(), session, []string{contracts.LegacyAgentSubject(session)}, 0); err != nil {
			t.Fatalf("ensure %s: %v", session, err)
		}
	}
	cancelledName, _ := SessionConsumerName(cancelled)
	markerName, _ := SessionConsumerName(marker)
	tap := tapRequests(t, consumerAPI("MSG.NEXT", "*"))
	nextFor := func(what string, consumers ...string) *nats.Msg {
		t.Helper()
		for {
			msg := tap.next(t, what)
			for _, name := range consumers {
				if msg.Subject == consumerAPI("MSG.NEXT", name) {
					return msg
				}
			}
		}
	}
	consumers.pullExpires, consumers.pullHeartbeat = time.Second, 400*time.Millisecond
	consumers.pullClock = clocktest.New(time.Now())
	observer := newRecordingObserver()
	var cancelMu sync.Mutex
	cancels := map[uint64]context.CancelFunc{}
	observer.before = func(_ context.Context, request PullRequest) {
		cancelMu.Lock()
		defer cancelMu.Unlock()
		if request.Consumer == cancelledName {
			if cancel := cancels[request.Ordinal]; cancel != nil {
				cancel()
			}
		}
	}
	consumers.SetPullObserver(observer)
	cancelAt := func(ordinal uint64, cancel context.CancelFunc) {
		cancelMu.Lock()
		defer cancelMu.Unlock()
		cancels[ordinal] = cancel
	}
	requireMarker := func(what string) {
		t.Helper()
		pull, err := consumers.Pull(context.Background(), marker, fixedName(t, marker))
		if err != nil {
			t.Fatalf("pull %s as the marker %s: %v", marker, what, err)
		}
		defer pull.Stop()
		if msg := nextFor("the marker request "+what, cancelledName, markerName); msg.Reply != pull.inbox {
			t.Fatalf("the server was sent %s answered on %s ahead of the marker request %s, want the marker on %s first: the cancelled request was sent",
				msg.Subject, msg.Reply, what, pull.inbox)
		}
		for range 2 {
			if call := observer.next(t, "the observer to hear the marker request "+what); call.request.Consumer != markerName {
				t.Fatalf("the observer heard %+v (before %t) %s, want only the marker's request", call.request, call.before, what)
			}
		}
	}

	// The first request, cancelled before Pull publishes it.
	first, cancelFirst := context.WithCancel(context.Background())
	defer cancelFirst()
	cancelAt(1, cancelFirst)
	if pull, err := consumers.Pull(first, cancelled, fixedName(t, cancelled)); !errors.Is(err, context.Canceled) {
		if pull != nil {
			pull.Stop()
		}
		t.Fatalf("a Pull whose context was cancelled before its first request answered %v, want %v", err, context.Canceled)
	}
	if call := observer.next(t, "the observer to be told before the cancelled first request"); !call.before || call.request.Ordinal != 1 || call.request.Kind != PullRequestFirst {
		t.Fatalf("the observer was told %+v (before %t), want the first request before its publish", call.request, call.before)
	}
	requireMarker("after the cancelled first request")

	// A renewal, cancelled before Next publishes it.
	cancelAt(1, nil)
	pull, err := consumers.Pull(context.Background(), cancelled, fixedName(t, cancelled))
	if err != nil {
		t.Fatalf("pull %s: %v", cancelled, err)
	}
	t.Cleanup(pull.Stop)
	for range 2 {
		if call := observer.next(t, "the observer to hear the first request of the live pull"); call.request.Ordinal != 1 || call.err != nil {
			t.Fatalf("the observer heard %+v (before %t), %v; want the first request published", call.request, call.before, call.err)
		}
	}
	if msg := nextFor("the first request of the live pull", cancelledName); msg.Reply != pull.inbox {
		t.Fatalf("the server was sent a first request answered on %s, want the live pull's %s", msg.Reply, pull.inbox)
	}
	renewal, cancelRenewal := context.WithCancel(context.Background())
	defer cancelRenewal()
	cancelAt(2, cancelRenewal)
	if _, err := pull.Next(renewal); !errors.Is(err, context.Canceled) {
		t.Fatalf("a Next whose context was cancelled before its renewal answered %v, want %v", err, context.Canceled)
	}
	if call := observer.next(t, "the observer to be told before the cancelled renewal"); !call.before || call.request.Ordinal != 2 || call.request.Kind != PullRequestRenewal {
		t.Fatalf("the observer was told %+v (before %t), want the renewal before its publish", call.request, call.before)
	}
	requireMarker("after the cancelled renewal")

	cancelAt(2, nil)
	live, cancelLive := context.WithCancel(context.Background())
	defer cancelLive()
	answered := make(chan nextAnswer, 1)
	go func() {
		msg, err := pull.Next(live)
		answered <- nextAnswer{msg, err}
	}()
	want := PullRequest{Consumer: cancelledName, Inbox: pull.inbox, Ordinal: 2, Kind: PullRequestRenewal}
	for _, before := range []bool{true, false} {
		if call := observer.next(t, "the observer to hear the renewal sent under a live context"); call.request != want || call.before != before || call.err != nil {
			t.Fatalf("the observer heard %+v (before %t), %v; want %+v (before %t) published", call.request, call.before, call.err, want, before)
		}
	}
	requireRequest(t, nextFor("the renewal sent under a live context", cancelledName, markerName), want)
	stored := publishStored(t, owner, contracts.LegacyAgentSubject(cancelled), "after the live renewal")
	if got := testwait.Receive(t, "the live Next to hand over the message stored after its renewal", answered); got.err != nil || got.msg.StreamSeq != stored {
		t.Fatalf("the live Next answered sequence %d, %v; want %d", got.msg.StreamSeq, got.err, stored)
	}
}
