package main

import (
	"cmp"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// A legacy move that a lost known-session store interrupts finishes across an upgrade of the listener to
// the next release over the same NATS server (cmdtest.NextRelease). The store goes while the destination's
// registration of each of two sessions holds after the record opened the move and before the session's
// entry is written, so the entry names the destination's key and the record's move stays open. While the
// store is down, on either release, another Sandbox of the same person is answered 503 and leaves the entry
// as it was; once the store is back with what it held, it is refused the open move. The destination
// finishes the first move on this release and the second on the next, and the legacy account's key
// registers neither session again.
func TestALegacyMoveThatAStoreLossInterruptsFinishesAcrossAnUpgrade(t *testing.T) {
	t.Parallel()
	m := newReleaseMoves(t)
	build := listenertest.Build{Tags: []string{listenertest.ObservationTag}, X: []string{"main.storeRequestWaitBuild=150s"}}
	current, next := listenertest.Binary(t, build), listenertest.NextBinary(t, build)
	first, second := m.session(t, "019a0000-1234-7000-8000-0000000000c1"), m.session(t, "019a0000-1234-7000-8000-0000000000c2")
	m.start(t, current)

	t.Log("the legacy account registers both sessions, and the store goes while the destination's registration of each holds")
	for _, s := range []movingSession{first, second} {
		status, body := m.register(t, s.legacy, s.legacyClaims(), "epoch-legacy")
		requireAnswer(t, "the legacy registration of "+s.id, status, body, http.StatusOK, s.id)
	}
	held := m.interrupt(t, first, second)

	t.Log("with the store down, another Sandbox of the same person takes over neither session")
	m.requireNoTakeover(t, first, second)

	t.Log("the store comes back with what it held, and the destination finishes the first move on this release")
	m.stop(t)
	m.restore(t, held)
	m.start(t, current)
	m.requireFinished(t, first)

	t.Logf("the listener is upgraded to %s (%s=%q) over the same NATS server", next, cmdtest.NextReleaseVariable, os.Getenv(cmdtest.NextReleaseVariable))
	m.start(t, next)
	m.requireOpen(t, second)
	held = m.lose(t)
	m.requireNoTakeover(t, first, second)

	t.Log("the store comes back with what it held, and the destination finishes the second move on the next release")
	m.stop(t)
	m.restore(t, held)
	m.start(t, next)
	m.requireFinished(t, second)
	m.requireMoved(t, first)
}

// releaseMoves is one NATS server, a stub broker, and the listener that serves them now, which a test
// replaces with another build over the same server.
type releaseMoves struct {
	uri      string
	env      []string
	broker   *ciphertokentest.StubBroker
	conn     *natsgo.Conn
	js       natsgo.JetStreamContext
	listener *listenertest.Listener
	tokens   atomic.Int64
}

// movingSession is a session that the legacy account registers under its key legacy, and whose move two
// attested Sandboxes of one person state: destination, the Sandbox the session moves to, and other.
type movingSession struct {
	id                         string
	legacy, destination, other *ciphertokentest.Caller
}

const (
	releaseMovesMachine = "legacy-move-release"
	legacyPrincipal     = "service:" + legacyMoveAccount
	movedPrincipal      = "person:sami@theorem.dev"
	destinationSandbox  = "019a0000-1234-7000-8000-000000000009"
	otherSandbox        = "019a0000-1234-7000-8000-00000000000a"
)

func newReleaseMoves(t *testing.T) *releaseMoves {
	t.Helper()
	m := &releaseMoves{uri: testnats.URL(t), broker: ciphertokentest.NewStubBroker(t)}
	account := filepath.Join(t.TempDir(), "account-token")
	if err := os.WriteFile(account, []byte(edgeAccountToken), 0o600); err != nil {
		t.Fatal(err)
	}
	m.env = []string{EnvBrokerURL + "=" + m.broker.Server.URL, EnvBrokerAccountTokenFile + "=" + account, EnvPublicURL + "=" + listenerBrokerOrigin}
	conn, err := natsgo.Connect(m.uri)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	if m.js, err = conn.JetStream(); err != nil {
		t.Fatal(err)
	}
	m.conn = conn
	return m
}

func (m *releaseMoves) session(t *testing.T, id string) movingSession {
	t.Helper()
	return movingSession{id: id, legacy: ciphertokentest.NewCaller(t), destination: ciphertokentest.NewCaller(t), other: ciphertokentest.NewCaller(t)}
}

func (s movingSession) legacyClaims() ciphertoken.Introspection {
	return serviceAnswer(s.id, legacyMoveAccount, s.legacy.JKT())
}

func (s movingSession) moveClaims(t *testing.T, pod *ciphertokentest.Caller, sandbox string) ciphertoken.Introspection {
	t.Helper()
	claims := legacyMoveClaims(t, pod, s.legacy)
	claims.Session, claims.SandboxUID = s.id, sandbox
	return claims
}

// start stops the listener that runs, and starts binary over the same server.
func (m *releaseMoves) start(t *testing.T, binary string) {
	t.Helper()
	if m.listener != nil {
		m.stop(t)
	}
	m.listener = launchMoveListenerOf(t, binary, m.uri, releaseMovesMachine, false, m.env...)
	(&listenerProcess{Process: m.listener.Process, port: m.listener.Port}).waitHealthy(t)
}

func (m *releaseMoves) stop(t *testing.T) {
	t.Helper()
	m.listener.Terminate(t)
	m.listener.WaitExit(t, "SIGTERM")
	m.listener = nil
}

// registration is the proof of a registration by caller whose token the broker answers with claims, signed
// before it is sent.
func (m *releaseMoves) registration(t *testing.T, caller *ciphertokentest.Caller, claims ciphertoken.Introspection) func(*http.Request) {
	t.Helper()
	token := fmt.Sprintf("access-token-%d-of-%s", m.tokens.Add(1), claims.Session)
	claims.ExpiresAt = time.Now().Add(time.Hour).Unix()
	m.broker.Says(token, claims)
	signed := caller.Signed(t, http.MethodPost, listenerBrokerOrigin+subscribeRoute, token)
	return func(r *http.Request) {
		r.Header.Set("Authorization", signed.Header.Get("Authorization"))
		r.Header.Set("DPoP", signed.Header.Get("DPoP"))
	}
}

func (m *releaseMoves) register(t *testing.T, caller *ciphertokentest.Caller, claims ciphertoken.Introspection, epoch string) (int, string) {
	t.Helper()
	return postRegistration(t, listenerOrigin(m.listener.Port), http.MethodPost, consumerRegistration(claims.Session, epoch), m.registration(t, caller, claims))
}

// interrupt holds the destination's registration of each session after its record opened the move and
// before its entry is written, and takes the store away before it lets them go on. It returns what the store
// held.
func (m *releaseMoves) interrupt(t *testing.T, sessions ...movingSession) heldStore {
	t.Helper()
	type answer struct {
		id     string
		status int
		body   string
		err    error
	}
	answers := make(chan answer, len(sessions))
	var holds []listenertest.Hold
	for _, s := range sessions {
		hold := m.listener.Control.Arm(t, listenertest.BarrierRegistrationAfterMarkBeforeEntryWrite, listenertest.Selector{SessionID: s.id})
		proof, origin := m.registration(t, s.destination, s.moveClaims(t, s.destination, destinationSandbox)), listenerOrigin(m.listener.Port)
		go func() {
			status, body, err := sendRegistration(t, origin, http.MethodPost, consumerRegistration(s.id, "epoch-destination"), proof)
			answers <- answer{s.id, status, body, err}
		}()
		m.listener.Control.AwaitReached(t, 0, hold)
		holds = append(holds, hold)
		m.requireOpen(t, s)
	}
	held := m.lose(t)
	for _, hold := range holds {
		m.listener.Control.Release(t, hold.ID)
	}
	for range sessions {
		got := testwait.Receive(t, "the answers to the destinations' registrations", answers)
		if got.err != nil {
			t.Fatal(got.err)
		}
		requireAnswer(t, "the destination's registration of "+got.id+" once the store went", got.status, got.body, http.StatusServiceUnavailable, listenerwire.CodeBusUnanswered)
	}
	for _, s := range sessions {
		if _, entry := m.entry(t, s.id); !entry.NamesKey(s.destination.JKT()) || entry.NamesKey(s.legacy.JKT()) {
			t.Fatalf("the entry of %s names the admission %q once its move was interrupted, want the destination's key", s.id, entry.AdmissionToken)
		}
	}
	return held
}

// requireNoTakeover has the other Sandbox of each session state its move while the store is down: each is
// answered 503 for the record it cannot read, and the session's entry stays as it was.
func (m *releaseMoves) requireNoTakeover(t *testing.T, sessions ...movingSession) {
	t.Helper()
	for _, s := range sessions {
		revision, _ := m.entry(t, s.id)
		status, body := m.register(t, s.other, s.moveClaims(t, s.other, otherSandbox), "epoch-other")
		requireAnswer(t, "the other Sandbox's registration of "+s.id+" with the store down", status, body, http.StatusServiceUnavailable, listenerwire.CodeKnownRecordUnreadable)
		if !strings.Contains(body, session.ErrKnownSessionsUnavailable.Error()) {
			t.Fatalf("the other Sandbox's registration of %s was answered 503 for another reason than the store outage: %s", s.id, body)
		}
		if now, entry := m.entry(t, s.id); now != revision || entry.NamesKey(s.other.JKT()) {
			t.Fatalf("the entry of %s is at revision %d naming %q after the other Sandbox's registration, want revision %d as before", s.id, now, entry.AdmissionToken, revision)
		}
	}
}

// requireFinished has the other Sandbox and then the destination state the move of s, whose record holds it
// open: the other Sandbox is refused the move, and the destination finishes it.
func (m *releaseMoves) requireFinished(t *testing.T, s movingSession) {
	t.Helper()
	m.requireOpen(t, s)
	status, body := m.register(t, s.other, s.moveClaims(t, s.other, otherSandbox), "epoch-other")
	requireAnswer(t, "the other Sandbox's registration of "+s.id+" with the move open", status, body, http.StatusForbidden, session.ErrRegistrationMoveMismatch.Error())
	m.requireOpen(t, s)
	status, body = m.register(t, s.destination, s.moveClaims(t, s.destination, destinationSandbox), "epoch-destination")
	requireAnswer(t, "the destination's registration of "+s.id+" with the move open", status, body, http.StatusOK, s.id)
	m.requireMoved(t, s)
}

// requireMoved is the end of the move of s: its record names the destination's person and key with no move
// open, and the legacy account's key is refused the session.
func (m *releaseMoves) requireMoved(t *testing.T, s movingSession) {
	t.Helper()
	if record := m.record(t, s.id); record.Principal != movedPrincipal || record.KeyThumbprint != s.destination.JKT() || !record.PrincipalRecorded || record.PendingMove != nil {
		t.Fatalf("the record of %s is %+v, want it to name %s and the destination's key with no move open", s.id, record, movedPrincipal)
	}
	status, body := m.register(t, s.legacy, s.legacyClaims(), "epoch-legacy")
	requireAnswer(t, "the legacy account's registration of "+s.id+" after its move", status, body, http.StatusForbidden, "")
	if _, entry := m.entry(t, s.id); !entry.NamesKey(s.destination.JKT()) {
		t.Fatalf("the entry of %s names the admission %q after the legacy account's refused registration, want the destination's key", s.id, entry.AdmissionToken)
	}
}

// requireOpen is the record of s with its move open: it records no principal, keeps the legacy account's key,
// and holds the move from the legacy account to the person in the destination's Sandbox.
func (m *releaseMoves) requireOpen(t *testing.T, s movingSession) {
	t.Helper()
	record := m.record(t, s.id)
	if record.Principal != "" || record.PrincipalRecorded || record.KeyPrincipal != legacyPrincipal || record.KeyThumbprint != s.legacy.JKT() || record.PendingMove == nil ||
		record.PendingMove.PriorPrincipal != legacyPrincipal || record.PendingMove.Principal != movedPrincipal || record.PendingMove.SandboxUID != destinationSandbox {
		t.Fatalf("the record of %s is %+v (move %+v), want the legacy account's key and the move to the destination open", s.id, record, record.PendingMove)
	}
}

func (m *releaseMoves) entry(t *testing.T, id string) (uint64, session.SessionEntry) {
	t.Helper()
	entries, err := m.js.KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := entries.Get(id)
	if err != nil {
		t.Fatalf("read the entry of %s: %v", id, err)
	}
	entry, err := session.DecodeEntry(id, stored.Value())
	if err != nil {
		t.Fatalf("decode the entry of %s: %v", id, err)
	}
	return stored.Revision(), entry
}

func (m *releaseMoves) record(t *testing.T, id string) session.KnownSession {
	t.Helper()
	known, err := bus.OpenKeyValue(t.Context(), m.conn, m.js, bus.KnownSessionBucket)
	if err != nil {
		t.Fatalf("open the known-session bucket: %v", err)
	}
	record, err := session.ReadKnownSession(t.Context(), known, id)
	if err != nil {
		t.Fatalf("read the known-session record of %s: %v", id, err)
	}
	return record
}

// heldStore is what the known-session store held when it went: its stream's settings, and the last message of
// each subject with its headers, in the order the stream held them.
type heldStore struct {
	config   natsgo.StreamConfig
	messages []*natsgo.RawStreamMsg
}

const knownStream = "KV_" + bus.KnownSessionBucket

// lose takes the known-session store away, as an outage of its stream does, and returns what it held.
func (m *releaseMoves) lose(t *testing.T) heldStore {
	t.Helper()
	info, err := m.js.StreamInfo(knownStream, &natsgo.StreamInfoRequest{SubjectsFilter: ">"})
	if err != nil {
		t.Fatalf("read the known-session stream: %v", err)
	}
	held := heldStore{config: info.Config}
	for subject := range info.State.Subjects {
		message, err := m.js.GetLastMsg(knownStream, subject)
		if err != nil {
			t.Fatalf("read the last message of %s: %v", subject, err)
		}
		held.messages = append(held.messages, message)
	}
	slices.SortFunc(held.messages, func(a, b *natsgo.RawStreamMsg) int { return cmp.Compare(a.Sequence, b.Sequence) })
	if err := m.js.DeleteKeyValue(bus.KnownSessionBucket); err != nil {
		t.Fatalf("delete the known-session bucket: %v", err)
	}
	if _, err := m.js.StreamInfo(knownStream); !errors.Is(err, natsgo.ErrStreamNotFound) {
		t.Fatalf("the known-session stream answers %v once deleted, want %v", err, natsgo.ErrStreamNotFound)
	}
	return held
}

// restore brings the known-session store back with what it held.
func (m *releaseMoves) restore(t *testing.T, held heldStore) {
	t.Helper()
	if _, err := m.js.AddStream(&held.config); err != nil {
		t.Fatalf("create the known-session stream again: %v", err)
	}
	for _, message := range held.messages {
		header := natsgo.Header{}
		for name, values := range message.Header {
			if !strings.HasPrefix(name, "Nats-Expected") && name != natsgo.MsgIdHdr {
				header[name] = values
			}
		}
		if _, err := m.js.PublishMsg(&natsgo.Msg{Subject: message.Subject, Header: header, Data: message.Data}); err != nil {
			t.Fatalf("put %s back: %v", message.Subject, err)
		}
	}
}
