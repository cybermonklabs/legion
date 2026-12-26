//go:build natslive

package bus

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type confirmedReplyAnswer struct {
	msg *nats.Msg
	err error
}

func askConfirmedReply(ctx context.Context, client *Client, subject, body string) <-chan confirmedReplyAnswer {
	answered := make(chan confirmedReplyAnswer, 1)
	go func() {
		msg, err := client.APIRequester().RequestWithContext(ctx, subject, []byte(body))
		answered <- confirmedReplyAnswer{msg: msg, err: err}
	}()
	return answered
}

func confirmedReplyResponder(t *testing.T, uri, subject string) (*nats.Conn, <-chan *nats.Msg) {
	t.Helper()
	conn := testnats.Connect(t, uri)
	requests := make(chan *nats.Msg, 16)
	if _, err := conn.ChanSubscribe(subject, requests); err != nil {
		t.Fatalf("subscribe the confirmed-request responder: %v", err)
	}
	flushConn(t, "the confirmed-request responder", conn)
	return conn, requests
}

func answerConfirmedReply(t *testing.T, request *nats.Msg) {
	t.Helper()
	if err := request.Respond(request.Data); err != nil {
		t.Fatalf("answer the confirmed request: %v", err)
	}
}

func requireConfirmedReply(t *testing.T, body string, answered <-chan confirmedReplyAnswer) {
	t.Helper()
	got := testwait.Receive(t, "the confirmed request's answer", answered)
	if got.err != nil || got.msg == nil || string(got.msg.Data) != body {
		t.Fatalf("confirmed request = %v, %v; want %q", got.msg, got.err, body)
	}
}

func TestAPinnedConfirmedRequesterReusesOneWireSubscription(t *testing.T) {
	t.Parallel()
	const subject, prefix = "confirmed.reuse", "_INBOX_confirmed_reuse"
	server, uri := testnats.StartConfig(t, "", []string{"-DV", "-js"}, true)
	responder, requests := confirmedReplyResponder(t, uri, subject)
	hold := testnats.StartHandshakeHold(t, uri)
	client := serverClient(t, hold.URL(), WithEnvironment(testnats.SeedOnly("")), WithoutStreamSubjects(), WithoutReconnect(), WithInboxPrefix(prefix))
	conn := client.Connection()
	if _, err := conn.RequestWithContext(testwait.Context(t), "$JS.API.INFO", nil); err != nil {
		t.Fatalf("warm the ordinary nats.go response subscription: %v", err)
	}
	from := len(server.Log())
	for _, body := range []string{"first", "second"} {
		answered := askConfirmedReply(testwait.Context(t), client, subject, body)
		answerConfirmedReply(t, testwait.Receive(t, "the sequential confirmed request", requests))
		requireConfirmedReply(t, body, answered)
	}
	first := askConfirmedReply(testwait.Context(t), client, subject, "left")
	second := askConfirmedReply(testwait.Context(t), client, subject, "right")
	one := testwait.Receive(t, "the first concurrent request", requests)
	two := testwait.Receive(t, "the second concurrent request", requests)
	if one.Reply == two.Reply {
		t.Fatal("concurrent confirmed requests shared a literal reply subject")
	}
	answerConfirmedReply(t, two)
	answerConfirmedReply(t, one)
	requireConfirmedReply(t, "left", first)
	requireConfirmedReply(t, "right", second)

	waiting := make(chan struct{}, 2)
	begins := func() { waiting <- struct{}{} }
	client.replyWaitBegins.Store(&begins)
	defer client.replyWaitBegins.Store(nil)
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	cancelled := askConfirmedReply(ctx, client, subject, "cancelled")
	kept := askConfirmedReply(testwait.Context(t), client, subject, "kept")
	pending := map[string]*nats.Msg{}
	for range 2 {
		request := testwait.Receive(t, "the cancel or kept request", requests)
		pending[string(request.Data)] = request
	}
	for range 2 {
		testwait.Receive(t, "both cancellable requests to enter their reply wait", waiting)
	}
	client.replyWaitBegins.Store(nil)
	flushConn(t, "both confirmed publishes", conn)
	unlock := hold.HoldWriteLockUnfrozen(t, conn)
	cancel()
	got := testwait.Receive(t, "cancellation while nats.go's connection lock is held", cancelled)
	if !errors.Is(got.err, context.Canceled) {
		t.Fatalf("cancelled confirmed request = %v; want context.Canceled", got.err)
	}
	unlock()
	answerConfirmedReply(t, pending["cancelled"])
	answerConfirmedReply(t, pending["kept"])
	flushConn(t, "the late and live replies", responder)
	requireConfirmedReply(t, "kept", kept)
	afterLate := askConfirmedReply(testwait.Context(t), client, subject, "after late")
	answerConfirmedReply(t, testwait.Receive(t, "the request after the late reply", requests))
	requireConfirmedReply(t, "after late", afterLate)
	flushConn(t, "all confirmed replies", conn)

	trace := server.Log()[from:]
	subs := strings.Count(trace, "<<- [SUB "+prefix+".")
	unsubs := strings.Count(trace, "<<- [UNSUB ")
	if subs != 1 || unsubs != 0 {
		t.Fatalf("seven confirmed RPCs sent %d reply SUBs and %d UNSUBs; want one SUB and no per-request UNSUB", subs, unsubs)
	}
	if sent := strings.Count(trace, "<<- [PUB "+subject+" "); sent != 7 {
		t.Fatalf("confirmed requests published %d times; want exactly seven", sent)
	}
	if _, err := client.APIRequester().RequestWithContext(testwait.Context(t), subject+".absent", nil); !errors.Is(err, nats.ErrNoResponders) {
		t.Fatalf("confirmed request without a responder = %v; want nats.ErrNoResponders", err)
	}
	mux := client.confirmedReplies.Load()
	client.Close()
	testwait.Receive(t, "the closed connection's reply dispatcher to end", mux.done)
	mux.mu.Lock()
	left := len(mux.waiters)
	mux.mu.Unlock()
	if left != 0 || conn.NumSubscriptions() != 0 {
		t.Fatalf("closed confirmed reply state retains %d waiters and %d subscriptions", left, conn.NumSubscriptions())
	}
}

func TestAPinnedConfirmedRequesterRetainsSubscriptionRefusalAfterAnotherError(t *testing.T) {
	t.Parallel()
	const subject, prefix = "confirmed.refusal", "_INBOX_confirmed_refusal"
	seed, public := testnats.User(t)
	grant := testnats.Grant{
		Publish:   testnats.GrantRules{Allow: []string{subject}},
		Subscribe: testnats.GrantRules{Allow: []string{"_INBOX.>"}},
	}
	server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: grant})
	_, requests := confirmedReplyResponder(t, server.AdminURL, subject)
	client := serverClient(t, server.URL(), WithEnvironment(testnats.SeedOnly(seed)), WithoutStreamSubjects(), WithoutReconnect(), WithInboxPrefix(prefix))
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	waiting := make(chan struct{}, 1)
	gate := make(chan struct{})
	letGo := sync.OnceFunc(func() { close(gate) })
	t.Cleanup(letGo)
	registered := make(chan struct{}, 1)
	before := func(context.Context) {
		registered <- struct{}{}
		<-gate
	}
	client.beforeConfirmedPublish.Store(&before)
	defer client.beforeConfirmedPublish.Store(nil)
	begins := func() { waiting <- struct{}{} }
	client.replyWaitBegins.Store(&begins)
	defer client.replyWaitBegins.Store(nil)
	first := askConfirmedReply(ctx, client, subject, "denied inbox")
	testwait.Receive(t, "the registered request before its publish", registered)
	flushConn(t, "the denied reply subscription before publishing", client.Connection())
	testwait.Until(t, "the subscription denial to precede the publish", func() (bool, bool) {
		mux := client.confirmedReplies.Load()
		refused := mux != nil && mux.refusal.Load() != nil
		return refused, refused
	})
	client.beforeConfirmedPublish.Store(nil)
	letGo()
	testwait.Receive(t, "the request with a refused reply subscription", requests)
	testwait.Receive(t, "the refused request's confirmed flush to finish", waiting)
	if err := client.Connection().Publish(subject+".denied", nil); err != nil {
		t.Fatalf("send the separately denied publish: %v", err)
	}
	flushConn(t, "the separately denied publish", client.Connection())
	if last := client.Connection().LastError(); last == nil || !strings.Contains(last.Error(), `Publish to "`+subject+`.denied"`) {
		t.Fatalf("LastError = %v; want the unrelated publish denial to replace the subscription refusal", last)
	}
	cancel()
	requireRefusedConfirmedReply(t, first)
	nextCtx, nextCancel := context.WithCancel(testwait.Context(t))
	defer nextCancel()
	next := askConfirmedReply(nextCtx, client, subject, "another refused inbox")
	testwait.Receive(t, "the next request with a refused inbox", requests)
	testwait.Receive(t, "the next request's confirmed flush to finish", waiting)
	nextCancel()
	requireRefusedConfirmedReply(t, next)
	client.replyWaitBegins.Store(nil)
}

func TestAPinnedConfirmedRequesterReplacesARevokedSubscriptionOnlyForNewCalls(t *testing.T) {
	t.Parallel()
	const subject, prefix = "confirmed.regrant", "_INBOX_confirmed_regrant"
	seed, public := testnats.User(t)
	grant := testnats.Grant{
		Publish:   testnats.GrantRules{Allow: []string{subject}},
		Subscribe: testnats.GrantRules{Allow: []string{prefix + ".>"}},
	}
	server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: grant})
	_, requests := confirmedReplyResponder(t, server.AdminURL, subject)
	client := serverClient(t, server.URL(), WithEnvironment(testnats.SeedOnly(seed)), WithoutStreamSubjects(), WithoutReconnect(), WithInboxPrefix(prefix))
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	waiting := make(chan struct{}, 2)
	begins := func() { waiting <- struct{}{} }
	client.replyWaitBegins.Store(&begins)
	old := askConfirmedReply(ctx, client, subject, "old waiter")
	defer client.replyWaitBegins.Store(nil)
	oldRequest := testwait.Receive(t, "the permitted in-flight request", requests)
	testwait.Receive(t, "the in-flight request's confirmation", waiting)
	oldMux := client.confirmedReplies.Load()
	grant.Subscribe.Allow = []string{"_INBOX.>"}
	server.Regrant(t, testnats.GrantedUser{Public: public, Grant: grant})
	testwait.Until(t, "the in-flight request's prefix-wide subscription revocation", func() (bool, bool) {
		refused := oldMux.refusal.Load() != nil
		return refused, refused
	})
	if err := client.Connection().Publish(subject+".denied", nil); err != nil {
		t.Fatalf("send the unrelated denied publish after revocation: %v", err)
	}
	flushConn(t, "the unrelated denial after revocation", client.Connection())
	if last := client.Connection().LastError(); last == nil || !strings.Contains(last.Error(), `Publish to "`+subject+`.denied"`) {
		t.Fatalf("LastError after revocation = %v; want the unrelated publish denial", last)
	}
	client.replyWaitBegins.Store(nil)
	grant.Subscribe.Allow = []string{prefix + ".>"}
	server.Regrant(t, testnats.GrantedUser{Public: public, Grant: grant})
	first := askConfirmedReply(testwait.Context(t), client, subject, "new first")
	second := askConfirmedReply(testwait.Context(t), client, subject, "new second")
	one := testwait.Receive(t, "the first new request after regrant", requests)
	two := testwait.Receive(t, "the second new request after regrant", requests)
	replacement := client.confirmedReplies.Load()
	if replacement == nil || replacement == oldMux || !strings.HasPrefix(one.Reply, replacement.prefix) || !strings.HasPrefix(two.Reply, replacement.prefix) {
		t.Fatalf("concurrent new requests did not share one replacement: %q, %q", one.Reply, two.Reply)
	}
	answerConfirmedReply(t, two)
	answerConfirmedReply(t, one)
	requireConfirmedReply(t, "new first", first)
	requireConfirmedReply(t, "new second", second)
	testwait.Receive(t, "the retired reply dispatcher to end", oldMux.done)
	if err := client.Connection().FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush the retired subscription's removal: %v", err)
	}
	answerConfirmedReply(t, oldRequest)
	cancel()
	got := testwait.Receive(t, "the revoked in-flight waiter to retain its own cancellation", old)
	if !errors.Is(got.err, context.Canceled) || errors.Is(got.err, ErrPublishUnconfirmed) {
		t.Fatalf("request revoked after confirmation = %v; want its cancellation without a retroactive unconfirmed publish", got.err)
	}
}

func requireRefusedConfirmedReply(t *testing.T, answered <-chan confirmedReplyAnswer) {
	t.Helper()
	got := testwait.Receive(t, "the refused confirmed request's answer", answered)
	if !errors.Is(got.err, ErrPublishUnconfirmed) || !errors.Is(got.err, nats.ErrPermissionViolation) || !strings.Contains(got.err.Error(), "Subscription to") || errors.Is(got.err, ErrPublishDenied) {
		t.Fatalf("request with a refused reply subscription = %v; want unconfirmed with its subscription permission cause, not a publish denial", got.err)
	}
}

func TestAPinnedConfirmedRequesterNamesPublishDenial(t *testing.T) {
	t.Parallel()
	seed, public := testnats.User(t)
	server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: testnats.Grant{
		Publish:   testnats.GrantRules{Allow: []string{"confirmed.allowed"}},
		Subscribe: testnats.GrantRules{Allow: []string{"_INBOX.>"}},
	}})
	client := serverClient(t, server.URL(), WithEnvironment(testnats.SeedOnly(seed)), WithoutStreamSubjects(), WithoutReconnect())
	for _, subject := range []string{"confirmed.denied.one", "confirmed.denied.two"} {
		_, err := client.APIRequester().RequestWithContext(testwait.Context(t), subject, nil)
		if !errors.Is(err, ErrPublishDenied) || !errors.Is(err, nats.ErrPermissionViolation) || !strings.Contains(err.Error(), fmt.Sprintf("Publish to %q", subject)) {
			t.Fatalf("denied confirmed publish to %s = %v; want its publish permission refusal", subject, err)
		}
	}
}

func TestAPinnedConfirmedRequesterSettlesQueuedRepliesBeforeLoss(t *testing.T) {
	t.Parallel()
	for _, ready := range []bool{false, true} {
		t.Run(fmt.Sprintf("reply queued %t", ready), func(t *testing.T) {
			const subject = "confirmed.queued.before.drop"
			_, uri := testnats.Start(t)
			responder, requests := confirmedReplyResponder(t, uri, subject)
			proxy := testnats.StartProxy(t, uri, testnats.ProxyRecordSubjects())
			gate := &pausedFlushClock{Clock: clock.Real(), entered: make(chan struct{}), release: make(chan struct{})}
			t.Cleanup(gate.unblock)
			client := serverClient(t, proxy.URL(), WithEnvironment(testnats.SeedOnly("")), WithoutStreamSubjects(), WithoutReconnect(), WithWindowClock(gate))
			proxy.TakeSubjects(t)
			bounded := make(chan context.Context, 2)
			begins := func(ctx context.Context) { bounded <- ctx }
			client.beforeConfirmedPublish.Store(&begins)
			defer client.beforeConfirmedPublish.Store(nil)
			gate.armed.Store(true)
			first := askConfirmedReply(testwait.Context(t), client, subject, "first")
			second := askConfirmedReply(testwait.Context(t), client, subject, "second")
			one := testwait.Receive(t, "the first request before the drop", requests)
			two := testwait.Receive(t, "the second request before the drop", requests)
			firstBound := testwait.Receive(t, "the first physical-life request context", bounded)
			secondBound := testwait.Receive(t, "the second physical-life request context", bounded)
			testwait.Receive(t, "one request's paused flush", gate.entered)
			mux := client.confirmedReplies.Load()
			if mux == nil {
				t.Fatal("confirmed request did not initialize the shared reply subscription")
			}
			var unlock func()
			if ready {
				mux.mu.Lock()
				unlock = sync.OnceFunc(mux.mu.Unlock)
				t.Cleanup(unlock)
				answerConfirmedReply(t, two)
				answerConfirmedReply(t, one)
				flushConn(t, "both replies before the drop", responder)
				flushConn(t, "the pinned subscription to receive both replies", client.Connection())
				testwait.Until(t, "a reply queued at the subscription while dispatch is held", func() (int, bool) {
					queued := len(mux.incoming)
					return queued, queued > 0
				})
			}
			proxy.Cut()
			testwait.Receive(t, "the first request to observe its physical loss", firstBound.Done())
			testwait.Receive(t, "the second request to observe its physical loss", secondBound.Done())
			if ready {
				if len(mux.incoming) == 0 {
					t.Fatal("no reply remains queued before dispatch resumes; the queue-before-loss control proves nothing")
				}
				unlock()
			}
			gate.unblock()
			if ready {
				requireConfirmedReply(t, "first", first)
				requireConfirmedReply(t, "second", second)
			} else {
				for _, answered := range []<-chan confirmedReplyAnswer{first, second} {
					got := testwait.Receive(t, "the unanswered confirmed request at the drop", answered)
					if !errors.Is(got.err, ErrConnectionEnded) || errors.Is(got.err, ErrRequestLostWithConnection) {
						t.Fatalf("confirmed request lost during flush = %v; want ErrConnectionEnded, never a retriable loss", got.err)
					}
				}
			}
			testwait.Receive(t, "the lost physical connection's reply dispatcher to end", mux.done)
			if subjects := proxy.TakeSubjects(t); len(subjects) != 2 || subjects[0] != subject || subjects[1] != subject {
				t.Fatalf("wire publishes = %v; want exactly two original requests, with no resend", subjects)
			}
		})
	}
}

func TestAPinnedConfirmedRequesterSendsNothingAfterItsPhysicalLifeEnds(t *testing.T) {
	t.Parallel()
	const subject = "confirmed.ended.before.publish"
	_, uri := testnats.Start(t)
	_, requests := confirmedReplyResponder(t, uri, subject)
	proxy := testnats.StartProxy(t, uri, testnats.ProxyRecordSubjects())
	client := serverClient(t, proxy.URL(), WithEnvironment(testnats.SeedOnly("")), WithoutStreamSubjects(), WithoutReconnect())
	proxy.TakeSubjects(t)
	entered := make(chan context.Context, 1)
	release := make(chan struct{})
	letGo := sync.OnceFunc(func() { close(release) })
	t.Cleanup(letGo)
	begins := func(ctx context.Context) {
		entered <- ctx
		<-release
	}
	client.beforeConfirmedPublish.Store(&begins)
	defer client.beforeConfirmedPublish.Store(nil)
	answered := askConfirmedReply(testwait.Context(t), client, subject, "old pin")
	bounded := testwait.Receive(t, "the request registered before publishing", entered)
	proxy.Cut()
	testwait.Receive(t, "the request's original physical life to end", bounded.Done())
	letGo()
	got := testwait.Receive(t, "the request refused before its publish", answered)
	if !errors.Is(got.err, ErrConnectionEnded) {
		t.Fatalf("request whose physical life ended before publishing = %v; want ErrConnectionEnded", got.err)
	}
	if subjects := proxy.TakeSubjects(t); len(subjects) != 0 {
		t.Fatalf("request whose physical life ended sent %v; want no publish", subjects)
	}
	proxy.Restore()
	replacement := serverClient(t, proxy.URL(), WithEnvironment(testnats.SeedOnly("")), WithoutStreamSubjects(), WithoutReconnect())
	next := askConfirmedReply(testwait.Context(t), replacement, subject, "new pin")
	answerConfirmedReply(t, testwait.Receive(t, "only the new pin's request", requests))
	requireConfirmedReply(t, "new pin", next)
	if _, err := client.APIRequester().RequestWithContext(testwait.Context(t), subject, nil); !errors.Is(err, ErrConnectionEnded) {
		t.Fatalf("old client beside its replacement = %v; want ErrConnectionEnded", err)
	}
	if subjects := proxy.TakeSubjects(t); len(subjects) != 1 || subjects[0] != subject {
		t.Fatalf("publishes beside the replacement = %v; want only the new pin's one request", subjects)
	}
}
