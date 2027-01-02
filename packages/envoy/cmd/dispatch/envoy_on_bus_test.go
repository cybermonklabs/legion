package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/envoy/envoytest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/presence"
)

const busMachine = "dispatch-test"

// busEnvoy is an envoytest.Envoy for Dispatch processes, which reach it over NATS. A process reads the presence
// records and stores its messages by itself, so no hook sees either, and a record is as old as its write: a
// session that is away is an envoytest.Unregistered one here.
type busEnvoy struct {
	*envoytest.Envoy
	natsURL string

	t         *testing.T
	server    *testnats.Server
	conn      *natsgo.Conn
	endpoints dispatchenvoy.SessionsClient
	lifetime  context.Context

	mu        sync.Mutex
	ended     bool
	answering sync.WaitGroup
	records   map[string]native.Presence

	taps      sync.Mutex
	questions *natsgo.Subscription
	stored    *natsgo.Subscription
	asked     []sendQuestion
}

// sendQuestion is one question of a process what the session of a send is.
type sendQuestion struct{ session, key string }

// startBusEnvoy is serveBusEnvoy on a NATS server of its own, natsURL.
func startBusEnvoy(t *testing.T, sessions ...envoytest.Session) *busEnvoy {
	t.Helper()
	server, natsURL := testnats.Start(t)
	b := serveBusEnvoy(t, natsURL, sessions...)
	b.server = server
	return b
}

// serveBusEnvoy has an Envoy that knows sessions answer on the NATS server at natsURL until t ends.
func serveBusEnvoy(t *testing.T, natsURL string, sessions ...envoytest.Session) *busEnvoy {
	t.Helper()
	lifetime, end := context.WithCancel(testnats.Context(t))
	conn := testnats.Connect(t, natsURL)
	b := &busEnvoy{Envoy: envoytest.New(t), natsURL: natsURL, t: t, conn: conn, lifetime: lifetime, records: map[string]native.Presence{}}
	b.endpoints = b.Envoy.Sessions(nil)
	t.Cleanup(func() {
		b.mu.Lock()
		b.ended = true
		b.mu.Unlock()
		end()
		b.answering.Wait()
		conn.Close()
	})
	testnats.CreateKeyValueOn(t, conn, &natsgo.KeyValueConfig{Bucket: native.PresenceBucket})
	b.questions = b.tap(b.subject(native.DispatchEndpointSendsResolve))
	b.stored = b.tap(native.DispatchAgentPrefix + "*.*")
	for _, endpoint := range native.DispatchEndpoints() {
		if _, err := conn.Subscribe(b.subject(endpoint), func(request *natsgo.Msg) { b.take(endpoint, request) }); err != nil {
			t.Fatalf("serve %s: %v", endpoint, err)
		}
	}
	b.flush()
	b.Set(sessions...)
	b.answering.Go(b.keepRecords)
	return b
}

// keepRecords writes each record again, as a session at work does, so that a long test does not see its sessions
// grow old. A write that fails leaves a record that is a minute older.
func (b *busEnvoy) keepRecords() {
	for clock.Real().Sleep(b.lifetime, time.Minute) == nil {
		b.mu.Lock()
		records := maps.Clone(b.records)
		b.mu.Unlock()
		for id, record := range records {
			_, _ = presence.Write(b.lifetime, b.conn, id, record)
		}
	}
}

// env is what a process needs to reach b. It needs the NATS server of b too (dispatchOptions.NATSURL).
func (b *busEnvoy) env() map[string]string {
	return map[string]string{"ENVOY_URL": b.URL, sessionDeliverySetting: sessionDeliveryEnvoy, machineIDSetting: busMachine}
}

// Set is envoytest's, with the presence records of sessions.
func (b *busEnvoy) Set(sessions ...envoytest.Session) {
	b.t.Helper()
	b.Envoy.Set(sessions...)
	for _, session := range sessions {
		record, recorded := session.Record()
		if !recorded {
			continue
		}
		if !session.StoredAt.IsZero() {
			b.t.Fatalf("session %s has a record from %s, and the NATS server would store it as of now", session.ID, session.StoredAt)
		}
		if _, err := presence.Write(b.lifetime, b.conn, session.ID, record); err != nil {
			b.t.Fatalf("%v", err)
		}
		b.mu.Lock()
		b.records[session.ID] = record
		b.mu.Unlock()
	}
}

// Forget is envoytest's, with the presence records of ids.
func (b *busEnvoy) Forget(ids ...string) {
	b.t.Helper()
	b.Envoy.Forget(ids...)
	for _, id := range ids {
		b.mu.Lock()
		record, recorded := b.records[id]
		delete(b.records, id)
		b.mu.Unlock()
		if !recorded {
			continue
		}
		if err := presence.End(b.lifetime, b.conn, id, record.ClientInstanceID); err != nil {
			b.t.Fatalf("%v", err)
		}
	}
}

// Sends is each message to a session that a process stored so far.
func (b *busEnvoy) Sends() []envoytest.Send {
	b.t.Helper()
	b.flush()
	b.taps.Lock()
	defer b.taps.Unlock()
	b.drain(b.stored, func(message *natsgo.Msg) {
		var item listenerwire.Envelope
		if err := json.Unmarshal(message.Data, &item); err != nil {
			b.t.Fatalf("decode the message on %s: %v: %s", message.Subject, err, message.Data)
		}
		b.Stored(item, message.Header.Get(natsgo.MsgIdHdr))
	})
	return b.Envoy.Sends()
}

// Questions is each question of AskResolve that reached the NATS server so far, also one that b has not begun
// to answer.
func (b *busEnvoy) Questions() []sendQuestion {
	b.t.Helper()
	b.flush()
	b.taps.Lock()
	defer b.taps.Unlock()
	b.drain(b.questions, func(message *natsgo.Msg) {
		form, err := listenerwire.DecodeSendsResolveForm(message.Data)
		if err != nil {
			b.t.Fatalf("decode a question of a send: %v: %s", err, message.Data)
		}
		if form.Act != nil {
			key := strings.TrimPrefix(form.Act.Envelope.DedupeKey, contracts.AgentSendDedupeKey(form.Act.SessionID, ""))
			b.asked = append(b.asked, sendQuestion{form.Act.SessionID, key})
		}
	})
	return append([]sendQuestion{}, b.asked...)
}

func (b *busEnvoy) subject(endpoint string) string {
	b.t.Helper()
	subject, err := native.DispatchEndpointSubject(endpoint, bus.ListenerSpelling(busMachine))
	if err != nil {
		b.t.Fatalf("name the subject of %s: %v", endpoint, err)
	}
	return subject
}

func (b *busEnvoy) tap(subject string) *natsgo.Subscription {
	b.t.Helper()
	tap, err := b.conn.SubscribeSync(subject)
	if err != nil {
		b.t.Fatalf("listen to %s: %v", subject, err)
	}
	return tap
}

// flush returns once the connection holds each message that the server had before.
func (b *busEnvoy) flush() {
	b.t.Helper()
	if err := b.conn.FlushWithContext(b.lifetime); err != nil {
		b.t.Fatalf("flush the connection of the stand-in of Envoy: %v", err)
	}
}

func (b *busEnvoy) drain(tap *natsgo.Subscription, take func(*natsgo.Msg)) {
	b.t.Helper()
	held, _, err := tap.Pending()
	if err != nil {
		b.t.Fatalf("count what came on %s: %v", tap.Subject, err)
	}
	for range held {
		message, err := tap.NextMsgWithContext(b.lifetime)
		if err != nil {
			b.t.Fatalf("read what came on %s: %v", tap.Subject, err)
		}
		take(message)
	}
}

func (b *busEnvoy) take(endpoint string, request *natsgo.Msg) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.ended {
		return
	}
	b.answering.Go(func() {
		answer, err := b.answer(endpoint, request.Data)
		if err != nil {
			b.t.Errorf("a request to %s: %v: %s", endpoint, err, request.Data)
		}
		if answer == nil {
			return
		}
		encoded, err := json.Marshal(answer)
		if err != nil {
			b.t.Errorf("encode the answer of %s: %v", endpoint, err)
			return
		}
		if err := request.Respond(encoded); err != nil && b.lifetime.Err() == nil {
			b.t.Errorf("answer a request to %s: %v", endpoint, err)
		}
	})
}

// answer is nil for a request that gets none.
func (b *busEnvoy) answer(endpoint string, raw []byte) (any, error) {
	ctx := b.lifetime
	switch endpoint {
	case native.DispatchEndpointInterestsList:
		request, err := listenerwire.DecodeInterestsListRequest(raw)
		if err != nil {
			return nil, err
		}
		rows, err := b.endpoints.Follows(ctx, request.Subject)
		return answerOr(request.RequestID, err, listenerwire.InterestsListAnswer{
			RequestID: request.RequestID, Outcome: listenerwire.DispatchOutcomeInterests, Interests: rows,
		}), nil
	case native.DispatchEndpointInterestsUnfollow:
		request, err := listenerwire.DecodeInterestsUnfollowRequest(raw)
		if err != nil {
			return nil, err
		}
		removed, err := b.endpoints.Unfollow(ctx, request.SessionID, request.Topics, request.Asker)
		return answerOr(request.RequestID, err, listenerwire.InterestsUnfollowAnswer{
			RequestID: request.RequestID, Outcome: listenerwire.DispatchOutcomeRemoved, Removed: removed,
		}), nil
	case native.DispatchEndpointSessionsSuccessors:
		request, err := listenerwire.DecodeSessionsSuccessorsRequest(raw)
		if err != nil {
			return nil, err
		}
		successors, err := b.endpoints.Successors(ctx, request.SessionID)
		return answerOr(request.RequestID, err, listenerwire.SessionsSuccessorsAnswer{
			RequestID: request.RequestID, Outcome: listenerwire.DispatchOutcomeSuccessors, Successors: &successors,
		}), nil
	case native.DispatchEndpointSessionsRoles:
		request, err := listenerwire.DecodeSessionsRolesRequest(raw)
		if err != nil {
			return nil, err
		}
		held, err := b.endpoints.Roles(ctx)
		held.RequestID = request.RequestID
		return answerOr(request.RequestID, err, held), nil
	case native.DispatchEndpointSendsResolve:
		form, err := listenerwire.DecodeSendsResolveForm(raw)
		if err != nil {
			return nil, err
		}
		var id string
		var answer listenerwire.SendsResolveAnswer
		switch {
		case form.Act != nil:
			id = form.Act.RequestID
			answer, err = b.endpoints.Resolve(ctx, *form.Act, nil)
		case form.Read != nil:
			id = form.Read.RequestID
			answer, err = b.endpoints.Read(ctx, *form.Read)
		default:
			id = form.Move.RequestID
			answer, err = b.endpoints.Read(ctx, listenerwire.SendsResolveReadRequest{ReadOnly: form.Move.ReadOnly, SessionID: form.Move.SessionID})
		}
		answer.RequestID = id
		return answerOr(id, err, answer), nil
	}
	return nil, fmt.Errorf("the stand-in of Envoy does not serve %s", endpoint)
}

// answerOr is answer, or the endpoint's words for err. An error that the real client makes by itself, where no
// answer comes, is no answer here.
func answerOr(id string, err error, answer any) any {
	var refused *envoybus.ErrBadRequest
	var unavailable *envoybus.ErrUnavailable
	switch {
	case err == nil:
		return answer
	case errors.As(err, &refused):
		return listenerwire.DispatchBadRequest{RequestID: id, Outcome: listenerwire.DispatchOutcomeBadRequest, Error: refused.Words}
	case errors.As(err, &unavailable):
		return listenerwire.DispatchUnavailable{
			RequestID: id, Outcome: listenerwire.DispatchOutcomeUnavailable, Reason: unavailable.Reason,
			Error: unavailable.Err.Error(), RetryAfterMs: max(1, unavailable.RetryAfter.Milliseconds()),
		}
	}
	return nil
}

// heldQuestion is a hook that holds the first question of a send to session, or to any session for "", until
// release. Each later one is answered at once.
func heldQuestion(session string) (hook func(context.Context, envoytest.Call) error, held <-chan struct{}, release func()) {
	arrived, released := make(chan struct{}), make(chan struct{})
	var first sync.Once
	return func(ctx context.Context, call envoytest.Call) error {
		if call.Ask != envoytest.AskResolve || session != "" && !call.About(session) {
			return nil
		}
		holding := false
		first.Do(func() { holding = true })
		if !holding {
			return nil
		}
		close(arrived)
		select {
		case <-released:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}, arrived, sync.OnceFunc(func() { close(released) })
}
