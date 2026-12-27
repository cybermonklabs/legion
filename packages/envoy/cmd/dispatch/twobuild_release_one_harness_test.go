// What the rows of release 1 of the comment-backed posts start their processes with: the Envoy
// listener stand-in both builds deliver through (releaseOneListener), the reads of which process
// holds the outbox's publisher, and the person's, the session's and the agent's writes both builds
// take. The two-build rows (twobuild_release_one_test.go, tag twobuild_release_one) and
// dropped_schema_test.go share it. The two-build inner is compiled with its own tag alone
// (bazel/go/defs.bzl's go_tagged_inner), so this file carries no tag, as twobuild_harness_test.go
// carries none, and every other build of the package's tests compiles it with no caller.

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/roleholder"
)

const releaseOneBaseBuildVariable = "DISPATCH_RELEASE_ONE_BASE_BUILD"

// releaseOneBrokerOrigin is the DISPATCH_SERVER_URL a process that checks broker tokens is given:
// the origin each broker token's proof names in its htu, which the process checks against it,
// whatever loopback port the request reaches it on.
const releaseOneBrokerOrigin = "https://dispatch-under-test.example"

// releaseOneBrokerEnv is what a process checks broker tokens with: broker as the secrets broker
// whose introspection it asks, an account token of its own to ask with, and releaseOneBrokerOrigin.
func releaseOneBrokerEnv(t *testing.T, broker *ciphertokentest.StubBroker) map[string]string {
	t.Helper()
	return map[string]string{
		"DISPATCH_AGENT_SECRETS_URL":                broker.Server.URL,
		"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": writeFile(t, "agent-secrets-account-token", "dispatch-account-token\n"),
		"DISPATCH_SERVER_URL":                       releaseOneBrokerOrigin,
	}
}

// releaseOneMaintenanceLease is the lease each pass of a process's maintenance sweep runs under
// (internal/dispatch/api's maintenanceLease), the pass that settles owed deliveries, in both builds.
const releaseOneMaintenanceLease = "suggestion-outcomes"

// releaseOneAwaitPasses waits until lease's leased duty, on whichever process serving database ran
// it, has served a period that began passes-1 of its periods after the call, as duty_passes records
// each pass when it ends: so the duty ran whole after the call, over what the row wrote before it,
// and through passes periods. A pass records its period under the lease's name and under
// <name>/<period_ns> (internal/dispatch/duty's recordPass), and both are read.
func releaseOneAwaitPasses(t *testing.T, database *store.Store, lease string, passes int, what string) {
	t.Helper()
	var since time.Time
	if err := database.Pool.QueryRow(context.Background(), `select now()`).Scan(&since); err != nil {
		t.Fatalf("%s: read the database's clock: %v", what, err)
	}
	testwait.Until(t, fmt.Sprintf("%s: %d periods of %s's passes after %s", what, passes, lease, since.Format(time.RFC3339Nano)), func() (string, bool) {
		var boundary *time.Time
		var period *int64
		if err := database.Pool.QueryRow(context.Background(), `
			select max(boundary), min(period_ns) from duty_passes where lease = $1 or lease like $1 || '/%'`, lease).Scan(&boundary, &period); err != nil {
			t.Fatalf("%s: read %s's passes: %v", what, lease, err)
		}
		if boundary == nil || period == nil {
			return "no pass recorded", false
		}
		return "the last period served began at " + boundary.Format(time.RFC3339Nano),
			!boundary.Before(since.Add(time.Duration(passes-1) * time.Duration(*period)))
	})
}

// The senders the listener stand-in tells apart: each build's processes deliver through a front
// of their own (releaseOneListener.env), so every send is counted under the build that made it.
// The seed's boot has a stand-in of its own (releaseOneLane).
const (
	releaseOneBaseSender = "base"
	releaseOneHeadSender = "head"
	releaseOneSeedSender = "seed"
)

// releaseOneRelayWait is how long a row waits for a delivery the build holding the outbox owes:
// a standby takes a released hold within a second or two (outbox/lease.go), the relay's next pass
// follows, and a sweep pass runs every releaseOneSweep.
const releaseOneRelayWait = 120 * time.Second

// releaseOneSweep is the maintenance loop's period (DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL) of
// every process a release-one row starts, in place of a deployment's minute, so a row sees several
// sweep passes over the other build's attempts inside its own window.
const releaseOneSweep = 2 * time.Second

// releaseOneSend is one send that reached the listener stand-in and was answered: which build's
// front it came through, its idempotency key, the session it named (or the role it was published
// to), whether the stand-in answered it as a repeat of a message id it had answered for that
// recipient, whether it kept it for a role's later holder, the frame it carried, and the message id
// it was published to the stream under.
type releaseOneSend struct {
	sender    string
	key       string
	target    string
	role      string
	duplicate bool
	kept      bool
	frame     json.RawMessage
	msgID     string
	at        time.Time
}

// post is the id of the post the send delivers: its key begins with it
// (model.CommentMentionIdempotencyKey, "<message id>:<delivery>", "definition:<id>").
func (s releaseOneSend) post() string {
	key := strings.TrimPrefix(s.key, "definition:")
	id, _, _ := strings.Cut(key, ":")
	return id
}

// releaseOneArrival is one send that reached the stand-in, answered or held: its key, its front,
// and the channel its caller's going away closes.
type releaseOneArrival struct {
	sender, key string
	gone        <-chan struct{}
}

// releaseOneListener is the Envoy listener both builds deliver through (ENVOY_URL), one front per
// build (env), on one record. It knows every session it is asked about as live, but those a row
// marks gone (setGone) or stopped (setStopped), holds each role a row names for the holder it names
// (setRole; a role with no holder is unclaimed), answers the registry read, the live list, the role
// lookup, the successor lookup (nobody replaced anybody), the send and the role publish, and records
// every send it answers. A send whose message id and recipient it has answered before is answered
// and recorded as a duplicate, as the real listener answers a repeat inside
// contracts.DeliveryDuplicateWindow: the id is one for each key, or for each identity that a
// comment's send takes from its marks (releaseOneSendIdentity). A send for a role with no live
// holder, and a role publish with none, is kept for the role's next holder (202). Every answered
// send is also published onto the session's subject of the NATS stream where the stand-in was given
// a connection, under the listener's keyed-send message id, so a row reads the frames there as a
// session's host does; a row counts publishes from the record, since the stream's duplicate window
// hides a repeat from the host. Every role publish it answers is also published on the topic it
// names over that connection's core NATS, as the envelope the listener's publish route mints, so a
// row's core subscriber to a role's topic counts each publish, a repeat under one key included.
// While a hold stands (hold) no matching send is answered, and a held send whose caller goes away is
// never answered and never recorded: a send a killed process made is one no session took.
type releaseOneListener struct {
	js     natsgo.JetStreamContext
	core   *natsgo.Conn
	fronts map[string]string

	mu       sync.Mutex
	gone     map[string]bool
	stopped  map[string]bool
	roles    map[string]string
	answered []releaseOneSend
	holds    []*releaseOneHold
	failing  []*releaseOneHold
	refusing []*releaseOneHold
	// arrivals is every send that reached the stand-in, in order, and arrival is closed and
	// replaced at each one, so a wait for one send never takes another off the record.
	arrivals []releaseOneArrival
	arrival  chan struct{}
}

// releaseOneHold keeps every send whose key matches unanswered until it is released.
type releaseOneHold struct {
	matches func(sender, key string) bool
	release chan struct{}
	once    sync.Once
}

// Release lets every send the hold keeps be answered, and ends the hold.
func (h *releaseOneHold) Release() { h.once.Do(func() { close(h.release) }) }

func startReleaseOneListener(t *testing.T, conn *natsgo.Conn, senders ...string) *releaseOneListener {
	t.Helper()
	l := &releaseOneListener{
		core: conn, fronts: map[string]string{}, arrival: make(chan struct{}),
		gone: map[string]bool{}, stopped: map[string]bool{}, roles: map[string]string{},
	}
	if conn != nil {
		js, err := conn.JetStream()
		if err != nil {
			t.Fatalf("open JetStream for the listener stand-in: %v", err)
		}
		l.js = js
	}
	for _, sender := range senders {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { l.serve(sender, w, r) }))
		t.Cleanup(server.Close)
		l.fronts[sender] = server.URL
	}
	t.Cleanup(func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		for _, hold := range l.holds {
			hold.Release()
		}
	})
	return l
}

// env is what a process of sender's build is started with: its front, and the sweep's period.
func (l *releaseOneListener) env(sender string) map[string]string {
	return map[string]string{
		"ENVOY_URL":           l.fronts[sender],
		"DISPATCH_TEST_HOOKS": "1",
		"DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL": releaseOneSweep.String(),
	}
}

// setRole has holder hold role from now on; "" leaves the role unclaimed.
func (l *releaseOneListener) setRole(role, holder string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.roles[role] = holder
}

// setGone has the stand-in know session as gone (true) or live (false) from now on.
func (l *releaseOneListener) setGone(session string, gone bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.gone[session] = gone
}

// setStopped has the stand-in know session as stopped (true), whose sends the stream keeps until its
// host comes back, or as live (false) from now on.
func (l *releaseOneListener) setStopped(session string, stopped bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.stopped[session] = stopped
}

// failSends has every send matches takes answered 503 "service starting" from now on, as a
// listener behind its starting gate answers, which the sender takes as a try to make again later,
// until the returned function is called.
func (l *releaseOneListener) failSends(matches func(sender, key string) bool) (stop func()) {
	failing := &releaseOneHold{matches: matches, release: make(chan struct{})}
	l.mu.Lock()
	l.failing = append(l.failing, failing)
	l.mu.Unlock()
	return failing.Release
}

// refuseSends has every send matches takes answered 400 from now on, before it is stored or
// recorded, which the sender takes as final and settles failed, until the returned function is
// called.
func (l *releaseOneListener) refuseSends(matches func(sender, key string) bool) (stop func()) {
	refusing := &releaseOneHold{matches: matches, release: make(chan struct{})}
	l.mu.Lock()
	l.refusing = append(l.refusing, refusing)
	l.mu.Unlock()
	return refusing.Release
}

// hold keeps every send matches takes unanswered from now on until the hold is released.
func (l *releaseOneListener) hold(matches func(sender, key string) bool) *releaseOneHold {
	hold := &releaseOneHold{matches: matches, release: make(chan struct{})}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.holds = append(l.holds, hold)
	return hold
}

// awaitArrival waits for a send matches takes to reach the stand-in, held or not, at any time
// since the stand-in started.
func (l *releaseOneListener) awaitArrival(t *testing.T, within time.Duration, what string, matches func(releaseOneArrival) bool) releaseOneArrival {
	t.Helper()
	deadline := time.After(within)
	for {
		l.mu.Lock()
		at := slices.IndexFunc(l.arrivals, matches)
		var arrived releaseOneArrival
		if at >= 0 {
			arrived = l.arrivals[at]
		}
		next, seen := l.arrival, len(l.arrivals)
		l.mu.Unlock()
		if at >= 0 {
			return arrived
		}
		select {
		case <-next:
		case <-deadline:
			t.Fatalf("%s: no such send reached the listener within %v (%d sends reached it)", what, within, seen)
		}
	}
}

// sends is every send the stand-in answered, in that order.
func (l *releaseOneListener) sends() []releaseOneSend {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.answered)
}

// sendsOf is every send the stand-in answered of post, from any sender where sender is "".
func (l *releaseOneListener) sendsOf(post, sender string) []releaseOneSend {
	var of []releaseOneSend
	for _, send := range l.sends() {
		if send.post() == post && (sender == "" || send.sender == sender) {
			of = append(of, send)
		}
	}
	return of
}

// keysOf is how many sends of post the stand-in answered under each key, duplicates included:
// the publishes the session's subject took under each key.
func (l *releaseOneListener) keysOf(post string) map[string]int {
	keys := map[string]int{}
	for _, send := range l.sendsOf(post, "") {
		keys[send.key]++
	}
	return keys
}

// awaitSends waits until the stand-in has answered at least count sends of post, and fails the
// test where that took longer than within.
func (l *releaseOneListener) awaitSends(t *testing.T, post string, count int, within time.Duration, what string) []releaseOneSend {
	t.Helper()
	began := time.Now()
	sends := testwait.Until(t, fmt.Sprintf("%s: the listener to answer %d sends of %s", what, count, post), func() ([]releaseOneSend, bool) {
		sends := l.sendsOf(post, "")
		return sends, len(sends) >= count
	})
	if took := time.Since(began); took > within {
		t.Fatalf("%s: the listener answered %d sends of %s after %v, want within %v: %+v", what, count, post, took, within, sends)
	}
	return sends
}

// requireNoSend fails the test when the stand-in answered a send of any of posts by the end of the
// next span.
func (l *releaseOneListener) requireNoSend(t *testing.T, span time.Duration, what string, posts ...string) {
	t.Helper()
	testwait.Span(t, span, "a send that is never made leaves no state to wait on, and the builds' relays and sweeps run on their own timers in other processes, which synctest does not reach; so only a span of their passes shows that none of them sent "+strings.Join(posts, " or "))
	for _, post := range posts {
		if sends := l.sendsOf(post, ""); len(sends) > 0 {
			t.Fatalf("%s: the listener answered a send of %s: %+v", what, post, sends)
		}
	}
}

func (l *releaseOneListener) serve(sender string, w http.ResponseWriter, r *http.Request) {
	// The whole body is read before anything waits, so the server sees the request end and
	// notices its caller going away while a send is held.
	body, err := io.ReadAll(r.Body)
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	switch {
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/registry/"):
		session := strings.TrimPrefix(r.URL.Path, "/v1/registry/")
		if l.isGone(session) {
			l.noLiveSession(w, session)
			return
		}
		_ = json.NewEncoder(w).Encode(l.record(session))
	case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
		_ = json.NewEncoder(w).Encode([]map[string]any{})
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/roles/"):
		role := strings.TrimPrefix(r.URL.Path, "/v1/roles/")
		holder := l.holder(role)
		if holder == "" {
			// Answering is the listener's word that the role's project answers
			// (listenerwire.RoleRefusal.Answering): both builds then publish a send for the role,
			// which the stand-in keeps for the role's next holder, where with no word they fail it.
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(listenerwire.RoleRefusal{Error: "no session holds role " + role, Reason: roleholder.Unclaimed, Answering: true})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"holder": holder, "holder_state": "live", "title": holder, "dir": "/work", "host": "m1", "machine_id": "m1",
			"capabilities": []string{"btw", "aside", "steer"}, "claim_revision": 1,
		})
	case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/successors"):
		session := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v1/sessions/"), "/successors")
		_ = json.NewEncoder(w).Encode(listenerwire.SessionSuccessors{SessionID: session, Principal: "session:" + session, Successors: []string{}})
	case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
		var send listenerwire.SendRequest
		if err := json.Unmarshal(body, &send); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if !l.await(sender, send.IdempotencyKey, r) {
			return
		}
		if l.stands(&l.failing, sender, send.IdempotencyKey) {
			w.WriteHeader(http.StatusServiceUnavailable)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "service starting"})
			return
		}
		if l.stands(&l.refusing, sender, send.IdempotencyKey) {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": releaseOneRefusal})
			return
		}
		if l.isGone(send.TargetSession) {
			l.noLiveSession(w, send.TargetSession)
			return
		}
		if send.Role != "" && l.holder(send.Role) != send.TargetSession {
			l.answerKept(w, sender, send.MessageBody, send.TargetSession, send.Role, "")
			return
		}
		l.answerSend(w, sender, send.MessageBody, send.TargetSession, "")
	case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/publish":
		var publish listenerwire.PublishRequest
		if err := json.Unmarshal(body, &publish); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if !l.await(sender, publish.IdempotencyKey, r) {
			return
		}
		envelope, err := l.publishOnTopic(publish)
		if err != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
			return
		}
		role := strings.TrimPrefix(publish.Topic, contracts.RoleTopicPrefix)
		if holder := l.holder(role); holder != "" {
			l.answerSend(w, sender, publish.MessageBody, holder, role)
			return
		}
		l.answerKept(w, sender, publish.MessageBody, "", role, envelope)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

// record is the registry's record of a session, live unless a row stopped it, that takes every mode.
func (l *releaseOneListener) record(session string) map[string]any {
	l.mu.Lock()
	defer l.mu.Unlock()
	var roles []string
	for role, holder := range l.roles {
		if holder == session {
			roles = append(roles, role)
		}
	}
	slices.Sort(roles)
	state := "live"
	if l.stopped[session] {
		state = "stopped"
	}
	return map[string]any{
		"session_id": session, "title": session, "state": state, "machine_id": "m1", "host": "m1",
		"roles": append([]string{}, roles...), "capabilities": []string{"btw", "aside", "steer"},
	}
}

func (l *releaseOneListener) isGone(session string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.gone[session]
}

// releaseOneRefusal is the error a refused send is answered with (refuseSends).
const releaseOneRefusal = "the listener stand-in refused the send"

// stands reports whether one of holds that still stands takes sender's send under key.
func (l *releaseOneListener) stands(holds *[]*releaseOneHold, sender, key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.ContainsFunc(*holds, func(hold *releaseOneHold) bool {
		select {
		case <-hold.release:
			return false
		default:
			return hold.matches(sender, key)
		}
	})
}

// releaseOneSendIdentity is what the stream tells a send under dedupeKey carrying payload apart by:
// the key, or for a comment's send that carries the marks of its event, the identity they give it
// (bus.CommentSendMsgID), which refuses marks that do not agree.
func releaseOneSendIdentity(dedupeKey string, payload *string) (string, error) {
	if payload == nil {
		return dedupeKey, nil
	}
	var frame struct {
		Delivery contracts.DispatchCommentDelivery `json:"delivery"`
	}
	if err := json.Unmarshal([]byte(*payload), &frame); err != nil {
		return "", fmt.Errorf("decode the delivery part of the send under %s: %w", dedupeKey, err)
	}
	return bus.CommentSendMsgID(dedupeKey, frame.Delivery)
}

func (l *releaseOneListener) holder(role string) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.roles[role]
}

// noLiveSession answers as the listener answers a session it holds no record of
// (listenerwire.NoLiveSessionRefusal).
func (l *releaseOneListener) noLiveSession(w http.ResponseWriter, session string) {
	w.WriteHeader(http.StatusNotFound)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": contracts.NoLiveSession + " " + session, "state": "gone"})
}

// await keeps a send unanswered while a hold that takes it stands, and reports whether it is still
// to be answered: false when its caller went away first.
func (l *releaseOneListener) await(sender, key string, r *http.Request) bool {
	l.mu.Lock()
	l.arrivals = append(l.arrivals, releaseOneArrival{sender: sender, key: key, gone: r.Context().Done()})
	close(l.arrival)
	l.arrival = make(chan struct{})
	var holding []*releaseOneHold
	for _, hold := range l.holds {
		if hold.matches(sender, key) {
			holding = append(holding, hold)
		}
	}
	l.mu.Unlock()
	for _, hold := range holding {
		select {
		case <-hold.release:
		case <-r.Context().Done():
			return false
		}
	}
	return r.Context().Err() == nil
}

// answerSend records and answers a send of body to session (for role, where it was published to
// one), publishing it on the session's subject where the stand-in has a stream.
func (l *releaseOneListener) answerSend(w http.ResponseWriter, sender string, body listenerwire.MessageBody, session, role string) {
	item := contracts.AgentSendEnvelope(session, body.IdempotencyKey, contracts.Message{
		Source: body.Source, SourceSession: body.SourceSession, Text: body.Message, Payload: body.Payload,
	})
	identity, err := releaseOneSendIdentity(item.DedupeKey, body.Payload)
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
		return
	}
	msgID := bus.ForwardMsgID(identity, item.Topic)
	l.mu.Lock()
	duplicate := slices.ContainsFunc(l.answered, func(prior releaseOneSend) bool {
		return prior.msgID == msgID && prior.target == session && !prior.kept
	})
	send := releaseOneSend{sender: sender, key: body.IdempotencyKey, target: session, role: role, duplicate: duplicate, msgID: msgID, at: time.Now()}
	if body.Payload != nil {
		send.frame = json.RawMessage(*body.Payload)
	}
	l.answered = append(l.answered, send)
	envelope := fmt.Sprintf("release-one-envelope-%d", len(l.answered))
	state := "connected"
	if l.stopped[session] {
		state = "stopped"
	}
	l.mu.Unlock()
	if l.js != nil {
		if data, err := json.Marshal(item); err == nil {
			if _, err := l.js.Publish(item.Topic, data, natsgo.MsgId(msgID)); err == nil {
				envelope = item.EventID
			}
		}
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"event_id": envelope, "recipient": session, "state": state, "duplicate": duplicate,
	})
}

// The core subscriber must see every publish, including one a capturing stream drops as a
// duplicate. The post stamp and message id match the listener's publish route.
func (l *releaseOneListener) publishOnTopic(publish listenerwire.PublishRequest) (string, error) {
	if l.core == nil {
		return "", nil
	}
	item := contracts.MessageEnvelope(contracts.Message{
		Source: publish.Source, SourceSession: publish.SourceSession, Text: publish.Message, Payload: publish.Payload,
	}, publish.Topic, bus.PublishDedupePrefix+publish.IdempotencyKey)
	if publish.DispatchPost != nil {
		item.SourceEventID = bus.DispatchPostEventID(*publish.DispatchPost)
	}
	data, err := json.Marshal(item)
	if err != nil {
		return "", err
	}
	msg := natsgo.NewMsg(item.Topic)
	msg.Data = data
	msg.Header.Set(natsgo.MsgIdHdr, bus.ForwardMsgID(item.DedupeKey, item.Topic))
	if err := l.core.PublishMsg(msg); err != nil {
		return "", err
	}
	if err := l.core.Flush(); err != nil {
		return "", err
	}
	return item.EventID, nil
}

func (l *releaseOneListener) answerKept(w http.ResponseWriter, sender string, body listenerwire.MessageBody, session, role, envelope string) {
	l.mu.Lock()
	send := releaseOneSend{sender: sender, key: body.IdempotencyKey, target: session, role: role, kept: true, at: time.Now()}
	if body.Payload != nil {
		send.frame = json.RawMessage(*body.Payload)
	}
	l.answered = append(l.answered, send)
	if envelope == "" {
		envelope = fmt.Sprintf("release-one-kept-%d", len(l.answered))
	}
	l.mu.Unlock()
	w.WriteHeader(http.StatusAccepted)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"event_id": envelope, "recipient": session, "kept": true, "kept_reason": roleholder.Unclaimed,
		"kept_until": time.Now().Add(roleholder.KeptRoleWindow).UnixMilli(),
	})
}

// releaseOneFrame is a targeted frame {event, delivery} as a send carries it, with the members a
// row reads.
type releaseOneFrame struct {
	Event struct {
		ID        int64           `json:"id"`
		Seq       int64           `json:"seq"`
		Type      string          `json:"type"`
		IssueKey  *string         `json:"issue_key"`
		Project   *string         `json:"project"`
		Payload   json.RawMessage `json:"payload"`
		ProjectIn bool            `json:"-"`
	} `json:"event"`
	Delivery map[string]json.RawMessage `json:"delivery"`
}

// decodeReleaseOneFrame decodes a send's frame, failing the test on one that does not decode.
func decodeReleaseOneFrame(t *testing.T, send releaseOneSend) (releaseOneFrame, map[string]json.RawMessage) {
	t.Helper()
	var frame releaseOneFrame
	if err := json.Unmarshal(send.frame, &frame); err != nil {
		t.Fatalf("the send under %s carries a frame that does not decode: %v: %s", send.key, err, send.frame)
	}
	var event map[string]json.RawMessage
	if err := json.Unmarshal(send.frame, &struct {
		Event *map[string]json.RawMessage `json:"event"`
	}{&event}); err != nil {
		t.Fatalf("the send under %s carries an event that does not decode: %v", send.key, err)
	}
	var payload map[string]json.RawMessage
	if err := json.Unmarshal(frame.Event.Payload, &payload); err != nil {
		t.Fatalf("the send under %s carries a payload that does not decode: %v", send.key, err)
	}
	_, frame.Event.ProjectIn = event["project"]
	return frame, payload
}

// ───── which process holds the outbox ──────────────────────────────────────

// releaseOnePublishing reads whether p reports it holds the outbox's publisher hold, from its
// /healthz, whose body a 503 carries too.
func releaseOnePublishing(p *dispatchProcess) (bool, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, p.url("/healthz"), nil)
	if err != nil {
		return false, err
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return false, err
	}
	defer response.Body.Close()
	var health struct {
		Publisher *bool `json:"outbox_publisher"`
	}
	if err := json.NewDecoder(response.Body).Decode(&health); err != nil {
		return false, err
	}
	return health.Publisher != nil && *health.Publisher, nil
}

// awaitReleaseOnePublisher waits until p reports it holds the outbox's publisher hold.
func awaitReleaseOnePublisher(t *testing.T, p *dispatchProcess, name string) {
	t.Helper()
	testwait.Until(t, name+" to hold the outbox's publisher hold", func() (withOutput[string], bool) {
		holds, err := releaseOnePublishing(p)
		return readWith(fmt.Sprintf("outbox_publisher=%v err=%v", holds, err), p.Output), err == nil && holds
	})
}

// killReleaseOneProcess SIGKILLs p and returns once it has exited: a process that ends for memory
// does so, with no chance to finish anything.
func killReleaseOneProcess(t *testing.T, p *dispatchProcess) {
	t.Helper()
	if err := p.Cmd.Process.Kill(); err != nil {
		t.Fatalf("kill the process: %v", err)
	}
	<-p.Exited
}

// ───── the writes both builds take ──────────────────────────────────────────

// releaseOneWriter is the session whose ask a Rewrite and a Define ask about: its host takes btw.
const releaseOneWriter = "release-one-writer"

// releaseOneModelEnv is the environment that gives a process the stand-in model Rewrite and Define
// call (standInGroup), which answers every call with one definition of "store".
func releaseOneModelEnv(t *testing.T) map[string]string {
	t.Helper()
	stand := modeltest.New(t, modeltest.Rule{Reply: modeltest.Reply{
		Text: `{"definitions":[{"words":"store","meaning":"The table that keeps the drafts.","links":[]}]}`,
	}})
	return standInGroup(rewriteDefineModel, "anthropic", map[string]string{"DISPATCH_TEST_MODEL_URL": stand.URL})
}

// releaseOneEnv is base with each of more added, a later one winning.
func releaseOneEnv(base map[string]string, more ...map[string]string) map[string]string {
	env := map[string]string{}
	for _, one := range append([]map[string]string{base}, more...) {
		for name, value := range one {
			env[name] = value
		}
	}
	return env
}

// releaseOneCall sends body (JSON-encoded unless it is a string or nil) to p under header and
// answers what p answered, failing the test only when p cannot be reached.
func releaseOneCall(t *testing.T, p *dispatchProcess, method, path string, body any, header http.Header) httpAnswer {
	t.Helper()
	text := ""
	switch value := body.(type) {
	case nil:
	case string:
		text = value
	default:
		text = jsonBody(t, value)
	}
	if text != "" && header.Get("Content-Type") == "" {
		header = header.Clone()
		header.Set("Content-Type", "application/json")
	}
	return p.send(t, method, path, text, header)
}

// releaseOneCallClosing is releaseOneCall that also answers whether the server asked to close the
// connection: net/http's client takes a Connection: close out of the answer's header and reports
// it as response.Close (shouldClose in net/http/transfer.go).
func releaseOneCallClosing(t *testing.T, p *dispatchProcess, method, path string, body any, header http.Header) (httpAnswer, bool) {
	t.Helper()
	request, err := http.NewRequest(method, p.url(path), strings.NewReader(jsonBody(t, body)))
	if err != nil {
		t.Fatalf("make the request %s %s: %v", method, path, err)
	}
	request.Header.Set("Content-Type", "application/json")
	for name, values := range header {
		request.Header[name] = values
	}
	response, err := dispatchTestClient.Do(request)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer response.Body.Close()
	read, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read the answer to %s %s: %v", method, path, err)
	}
	return httpAnswer{status: response.StatusCode, header: response.Header, body: read}, response.Close
}

// asReleaseOnePerson is the test's person, alice, under header identity: the person scope.
func asReleaseOnePerson() http.Header { return asUser(dispatchTestLogin) }

// asReleaseOneKeyed is the test's person under an Idempotency-Key of key.
func asReleaseOneKeyed(key string) http.Header {
	header := asUser(dispatchTestLogin)
	header.Set("Idempotency-Key", key)
	return header
}

// releaseOneSessionActor is session as a body's actor.
func releaseOneSessionActor(session string) map[string]string {
	return map[string]string{"kind": "session", "id": session}
}

// releaseOneAs is path read as session, under the shared agent bearer, which names the session in
// the query: a credential without the person scope that names a session.
func releaseOneAs(path, session string) string {
	separator := "?"
	if strings.Contains(path, "?") {
		separator = "&"
	}
	return path + separator + "session=" + session
}

// requireReleaseOneStatus fails the test unless answer has status, naming what.
func requireReleaseOneStatus(t *testing.T, what string, answer httpAnswer, status int) httpAnswer {
	t.Helper()
	if answer.status != status {
		t.Fatalf("%s: %s, want %d", what, answer, status)
	}
	return answer
}

// releaseOneID is the id member of answer, which must have status.
func releaseOneID(t *testing.T, what string, answer httpAnswer, status int) string {
	t.Helper()
	requireReleaseOneStatus(t, what, answer, status)
	var read struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(answer.body, &read); err != nil || read.ID == "" {
		t.Fatalf("%s: the answer names no id: %v: %s", what, err, answer)
	}
	return read.ID
}

// releaseOneDirectPost writes alice's direct post of body to session on a release-1 process, in
// mode, a reply in its conversation where replyTo is set, and answers its id.
func releaseOneDirectPost(t *testing.T, p *dispatchProcess, session, body, mode string, replyTo *string) string {
	t.Helper()
	input := map[string]any{"body": body, "delivery": mode}
	if replyTo != nil {
		input["reply_to"] = *replyTo
	}
	return releaseOneID(t, "alice's direct post to "+session,
		releaseOneCall(t, p, http.MethodPost, "/api/v1/agents/"+session+"/comments", input, asReleaseOneKeyed(uuid.NewString())), http.StatusCreated)
}

// releaseOneDirectMessage writes alice's direct message of body to session on the message route,
// which a base process stores as a message and a release-1 process as a direct post, and answers
// its id.
func releaseOneDirectMessage(t *testing.T, p *dispatchProcess, session, body, mode string, inReplyTo *string) string {
	t.Helper()
	input := map[string]any{"body": body, "delivery": mode}
	if inReplyTo != nil {
		input["in_reply_to"] = *inReplyTo
	}
	return releaseOneID(t, "alice's direct message to "+session,
		releaseOneCall(t, p, http.MethodPost, "/api/v1/agents/"+session+"/messages", input, asReleaseOneKeyed(uuid.NewString())), http.StatusCreated)
}

// releaseOneIssueMessage writes alice's message of body on the issue key, to target where it is
// set, and answers its id.
func releaseOneIssueMessage(t *testing.T, p *dispatchProcess, key, body, target string, inReplyTo *string) string {
	t.Helper()
	input := map[string]any{"body": body}
	if target != "" {
		input["target"], input["delivery"] = target, "steer"
	}
	if inReplyTo != nil {
		input["in_reply_to"] = *inReplyTo
	}
	return releaseOneID(t, "alice's message on "+key,
		releaseOneCall(t, p, http.MethodPost, "/api/v1/issues/"+key+"/messages", input, asReleaseOneKeyed(uuid.NewString())), http.StatusCreated)
}

// releaseOneMention writes alice's comment of body on the issue key mentioning each of targets,
// and answers its id.
func releaseOneMention(t *testing.T, p *dispatchProcess, key, body string, targets ...string) string {
	t.Helper()
	mentions := make([]map[string]string, 0, len(targets))
	for _, target := range targets {
		mentions = append(mentions, map[string]string{"target": target})
	}
	return releaseOneID(t, "alice's comment on "+key,
		releaseOneCall(t, p, http.MethodPost, "/api/v1/issues/"+key+"/comments", map[string]any{"body": body, "mentions": mentions}, asReleaseOnePerson()),
		http.StatusCreated)
}

// releaseOneBroadcast sends alice's broadcast of body to sessions, under a key of its own as the
// dashboard sends one, and answers the broadcast's id and its copies' ids by session.
func releaseOneBroadcast(t *testing.T, p *dispatchProcess, body string, sessions ...string) (string, map[string]string) {
	t.Helper()
	answer := requireReleaseOneStatus(t, "alice's broadcast", releaseOneCall(t, p, http.MethodPost, "/api/v1/broadcasts",
		map[string]any{"body": body, "delivery": "steer", "session_ids": sessions}, asReleaseOneKeyed(uuid.NewString())), http.StatusCreated)
	var read struct {
		ID         string `json:"id"`
		Recipients []struct {
			SessionID string `json:"session_id"`
			Message   struct {
				ID string `json:"id"`
			} `json:"message"`
		} `json:"recipients"`
	}
	if err := json.Unmarshal(answer.body, &read); err != nil {
		t.Fatalf("decode the broadcast's answer: %v: %s", err, answer)
	}
	copies := map[string]string{}
	for _, recipient := range read.Recipients {
		copies[recipient.SessionID] = recipient.Message.ID
	}
	if len(copies) != len(sessions) {
		t.Fatalf("the broadcast answered copies %v, want one for each of %v: %s", copies, sessions, answer)
	}
	return read.ID, copies
}

// releaseOneWriterAsk opens an ask of the writer session on the issue key, and answers its id.
func releaseOneWriterAsk(t *testing.T, p *dispatchProcess, key, question string) string {
	t.Helper()
	return releaseOneID(t, "the writer's ask", releaseOneCall(t, p, http.MethodPost, "/api/v1/issues/"+key+"/asks", map[string]any{
		"question": question,
		"options": []map[string]string{
			{"label": "Keep them", "description": "A week."}, {"label": "Drop them", "description": "At once."},
		},
		"actor": releaseOneSessionActor(releaseOneWriter),
	}, agentBearer()), http.StatusCreated)
}

// releaseOneRewrite has alice ask for a Rewrite of the writer's ask, which sends the writer its side
// question, and answers once p has answered.
func releaseOneRewrite(t *testing.T, p *dispatchProcess, ask string) {
	t.Helper()
	answer := releaseOneCall(t, p, http.MethodPost, "/api/v1/asks/"+ask+"/rewrites", nil, asReleaseOnePerson())
	if answer.status < 200 || answer.status > 299 {
		t.Fatalf("alice's Rewrite of %s: %s, want a 2xx", ask, answer)
	}
}

// releaseOneDefine has alice ask what a word of the writer's ask means, which sends the writer the
// Define side question, and answers the definition's id.
func releaseOneDefine(t *testing.T, p *dispatchProcess, ask string) string {
	t.Helper()
	answer := releaseOneCall(t, p, http.MethodPost, "/api/v1/definitions", map[string]any{"ask_id": ask, "words": []string{"store"}}, asReleaseOnePerson())
	if answer.status < 200 || answer.status > 299 {
		t.Fatalf("alice's Define of %s: %s, want a 2xx", ask, answer)
	}
	var read struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(answer.body, &read); err != nil || read.ID == "" {
		t.Fatalf("alice's Define of %s names no definition: %v: %s", ask, err, answer)
	}
	return read.ID
}

// releaseOneSessionAnswer is session's answer of body to attempt of a post.
func releaseOneSessionAnswer(session, body string, attempt int) map[string]any {
	return map[string]any{"actor": releaseOneSessionActor(session), "attempt": attempt, "body": body}
}

// releaseOneErrorLines is every line p logged at ERROR, and every failed sweep pass, that names
// one of ids or names none.
func releaseOneErrorLines(p *dispatchProcess, ids ...string) []string {
	var lines []string
	for line := range strings.Lines(p.Output.String()) {
		failed := strings.Contains(line, `msg="dispatch: delivery sweep failed"`)
		if !failed && !strings.Contains(line, "level=ERROR") {
			continue
		}
		if failed || len(ids) == 0 || slices.ContainsFunc(ids, func(id string) bool { return strings.Contains(line, id) }) {
			lines = append(lines, strings.TrimSpace(line))
		}
	}
	return lines
}
