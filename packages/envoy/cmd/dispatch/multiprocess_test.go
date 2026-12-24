//go:build multiprocess

package main

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/horizontest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest/crafted"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/redeliver"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/startup"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/textversions"
	"github.com/sjawhar/envoy/internal/dispatch/textversions/textversionstest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/session"
	envoystore "github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
	"github.com/sjawhar/envoy/testnatsstream"
)

func (p *dispatchPair) start(t *testing.T, env map[string]string) {
	t.Helper()
	p.startSettling(t, env, 0, 0)
}

func (p *dispatchPair) startSettling(t *testing.T, env map[string]string, settleA, settleB time.Duration) {
	t.Helper()
	p.a = p.startProcessSettling(t, env, settleA)
	p.b = p.startProcessSettling(t, env, settleB)
	p.a.waitHealthy(t)
	p.b.waitHealthy(t)
}

func (p *dispatchPair) startEach(t *testing.T, envA, envB map[string]string) {
	t.Helper()
	p.a = p.startProcess(t, envA)
	p.b = p.startProcess(t, envB)
	p.a.waitHealthy(t)
	p.b.waitHealthy(t)
}

func (p *dispatchProcess) kill(t *testing.T) {
	t.Helper()
	if err := p.Cmd.Process.Kill(); err != nil {
		t.Fatalf("kill the process: %v", err)
	}
	<-p.Exited
}

func (p *dispatchPair) startProcess(t *testing.T, env map[string]string) *dispatchProcess {
	t.Helper()
	return p.startProcessSettling(t, env, 0)
}

func (p *dispatchPair) startProcessSettling(t *testing.T, env map[string]string, settle time.Duration) *dispatchProcess {
	t.Helper()
	proxy := testnats.StartProxy(t, p.nats)
	process := startDispatchProcessWith(t, p.databaseURL(t),
		dispatchOptions{NATSURL: proxy.URL(), SkipProvision: true, SigningKey: multiprocessSigningKey, Env: env, SettleDelay: settle})
	p.proxies[process] = proxy
	return process
}

func (p *dispatchPair) proxy(one *dispatchProcess) *testnats.Proxy {
	return p.proxies[one]
}

func startPair(t *testing.T, env map[string]string) *dispatchPair {
	t.Helper()
	pair := newPair(t)
	pair.start(t, env)
	return pair
}

type feedEvent struct {
	eventType string
	data      string
}

func (p *dispatchProcess) openEventFeed(t *testing.T) <-chan feedEvent {
	t.Helper()
	conn := p.openLiveEvents(t)
	events := make(chan feedEvent, 256)
	go func() {
		defer close(events)
		for {
			var frame struct {
				Type  string          `json:"type"`
				Event json.RawMessage `json:"event"`
			}
			if err := conn.ReadJSON(&frame); err != nil {
				return
			}
			if frame.Type != "event" {
				continue
			}
			var event struct {
				Type string `json:"type"`
			}
			if err := json.Unmarshal(frame.Event, &event); err != nil {
				return
			}
			events <- feedEvent{eventType: event.Type, data: string(frame.Event)}
		}
	}()
	return events
}

func servingProcess(editor *docstest.Peer) string {
	return editor.UpgradeHeader.Get("X-Dispatch-Process")
}

func authenticateEditor(t *testing.T, editor *docstest.Peer) string {
	t.Helper()
	scope, err := editor.Authenticate(strconv.Itoa(pmdoc.SchemaVersion()), 10*time.Second)
	if err != nil {
		t.Fatalf("authenticate the editor: %v", err)
	}
	return scope
}

func (p *dispatchProcess) residentRooms(t *testing.T) []string {
	t.Helper()
	answer := p.call(t, http.MethodGet, "/api/v1/artifacts/_test/rooms", "", http.StatusOK)
	var listed struct {
		Rooms []string `json:"rooms"`
	}
	if err := json.Unmarshal(answer, &listed); err != nil {
		t.Fatalf("decode the resident rooms: %v: %s", err, answer)
	}
	return listed.Rooms
}

func (p *dispatchProcess) roomCounters(t *testing.T, artifactID string) docs.RoomCounters {
	t.Helper()
	answer := p.call(t, http.MethodGet, "/api/v1/artifacts/"+artifactID+"/_test/room-counters", "", http.StatusOK)
	var counters docs.RoomCounters
	if err := json.Unmarshal(answer, &counters); err != nil {
		t.Fatalf("decode the room counters: %v: %s", err, answer)
	}
	return counters
}

func (p *dispatchProcess) holdPersistence(t *testing.T, artifactID string, duration time.Duration) {
	t.Helper()
	p.call(t, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/_test/hold-persistence",
		fmt.Sprintf(`{"duration":%q}`, duration.String()), http.StatusNoContent)
}

func (p *dispatchProcess) holdPersistenceUntilFlush(t *testing.T, artifactID string) {
	t.Helper()
	bound := time.Duration(math.MaxInt64)
	if end, bounded := testwait.GiveUpAt(t); bounded {
		bound = time.Until(end)
	}
	p.call(t, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/_test/hold-persistence",
		fmt.Sprintf(`{"duration":%q,"until_flush":true}`, bound.String()), http.StatusNoContent)
}

func liveWritePausePath(artifactID string, point docs.LiveWritePausePoint) string {
	return "/api/v1/artifacts/" + artifactID + "/_test/live-write-pauses/" + string(point)
}

func (p *dispatchProcess) armLiveWritePause(t *testing.T, artifactID string, point docs.LiveWritePausePoint) {
	t.Helper()
	p.call(t, http.MethodPut, liveWritePausePath(artifactID, point), "", http.StatusNoContent)
}

func (p *dispatchProcess) awaitLiveWriteParked(t *testing.T, artifactID string, point docs.LiveWritePausePoint) {
	t.Helper()
	answer := p.call(t, http.MethodGet, liveWritePausePath(artifactID, point)+"?wait=10s", "", http.StatusOK)
	var parked struct {
		Parked bool `json:"parked"`
	}
	if err := json.Unmarshal(answer, &parked); err != nil {
		t.Fatalf("decode the live write pause: %v: %s", err, answer)
	}
	if !parked.Parked {
		t.Fatalf("no live write of %s parked at %s within ten seconds:\n%s", artifactID, point, p.Output.String())
	}
}

func (p *dispatchProcess) releaseLiveWritePause(t *testing.T, artifactID string, point docs.LiveWritePausePoint) bool {
	t.Helper()
	answer := p.call(t, http.MethodDelete, liveWritePausePath(artifactID, point), "", http.StatusOK)
	var released struct {
		Parked bool `json:"parked"`
	}
	if err := json.Unmarshal(answer, &released); err != nil {
		t.Fatalf("decode the live write release: %v: %s", err, answer)
	}
	return released.Parked
}

func (p *dispatchProcess) pollBehindHorizon(t *testing.T, what string, condition func() bool) {
	t.Helper()
	horizontest.NewWatch(t, p.stallWarnings(), p.database, horizontest.Dialed(p.databaseURL)).
		Poll(t, what, horizontest.Poll, p.Output.String, condition)
}

// A dashboard tab is open on one process and the work happens on the other: the event of an issue
// created through B's API has to reach the event feed A's socket holds, on the subscription it
// already has. The live source of an open feed is not this process's in-memory broker, which hears
// only its own writes, but a relay over `listen dispatch_events`, so what either process commits
// every process publishes.
func TestALiveStreamOnOneProcessCarriesTheOtherProcessesEvent(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	pair := startPair(t, nil)
	project := uniqueProjectKey(t, "XPR")
	pair.a.createProject(t, project, "Cross process")

	events := pair.a.openEventFeed(t)
	key, _ := pair.b.createIssueIn(t, project, "Created on the other process", "spec")

	pair.a.pollBehindHorizon(t, "the issue B created, on the feed A holds", func() bool {
		for {
			select {
			case event, open := <-events:
				if !open {
					t.Fatalf("the feed A held closed before B's event arrived:\n%s", pair.a.Output.String())
				}
				if event.eventType == "issue.created" && strings.Contains(event.data, `"`+key+`"`) {
					return true
				}
			default:
				return false
			}
		}
	})
}

const (
	writesInFlight   = 32
	holderMachineID  = "multiprocess-sessions"
	sessionHeartbeat = 30 * time.Second
)

type sessionRig struct {
	natsURL  string
	conn     *natsgo.Conn
	roles    *envoystore.Registry
	sessions *session.SessionRegistry
	client   *http.Client
	writes   context.Context
}

func newSessionRig(t *testing.T, natsURL string) *sessionRig {
	t.Helper()
	conn := bustest.Connect(t, natsURL)
	t.Cleanup(conn.Close)
	roles := listenertest.OpenRoleRegistry(t, conn)
	sessions := listenertest.OpenSessionRegistry(t, conn)
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.MaxIdleConnsPerHost = writesInFlight
	t.Cleanup(transport.CloseIdleConnections)
	return &sessionRig{
		natsURL:  natsURL,
		conn:     conn,
		roles:    roles,
		sessions: sessions,
		client:   &http.Client{Transport: transport},
		writes:   testwait.Context(t),
	}
}

func (r *sessionRig) registerSession(t *testing.T, id string) {
	t.Helper()
	entry := session.SessionEntry{
		MachineID:      holderMachineID,
		Title:          "Multiprocess session " + id,
		UpdatedAt:      time.Now().UnixMilli(),
		SelfSubscribed: true,
	}
	if err := r.sessions.Put(id, entry); err != nil {
		t.Fatalf("register session %s: %v", id, err)
	}
	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		heartbeat := time.NewTicker(sessionHeartbeat)
		defer heartbeat.Stop()
		for {
			select {
			case <-stop:
				return
			case <-heartbeat.C:
				entry.UpdatedAt = time.Now().UnixMilli()
				_ = r.sessions.Put(id, entry)
			}
		}
	}()
	t.Cleanup(func() {
		close(stop)
		<-stopped
	})
}

func (r *sessionRig) registerHolder(t *testing.T, role, holder string) {
	t.Helper()
	r.registerSession(t, holder)
	if err := r.claimRole(role, holder); err != nil {
		t.Fatalf("claim role %s for %s: %v", role, holder, err)
	}
}

func (r *sessionRig) claimRole(role, holder string) error {
	_, _, err := r.roles.SetRole(holder, holderMachineID, role, false)
	return err
}

type commentWrite struct {
	commentID string
	err       error
}

func (r *sessionRig) postComment(p *dispatchProcess, key, body string) commentWrite {
	return r.writeComment(p, key, map[string]any{"body": body}, "")
}

func (r *sessionRig) writeComment(p *dispatchProcess, key string, fields map[string]any, as string) commentWrite {
	if as != "" {
		fields["actor"] = map[string]string{"kind": "session", "id": as}
	}
	payload, err := json.Marshal(fields)
	if err != nil {
		return commentWrite{err: err}
	}
	request, err := http.NewRequestWithContext(r.writes, http.MethodPost, p.url("/api/v1/issues/"+key+"/comments"), bytes.NewReader(payload))
	if err != nil {
		return commentWrite{err: err}
	}
	request.Header.Set("Content-Type", "application/json")
	if as != "" {
		request.Header.Set("Authorization", "Bearer "+dispatchTestAgentToken)
	} else {
		request.Header.Set("X-Dispatch-User", dispatchTestLogin)
	}
	response, err := r.client.Do(request)
	if err != nil {
		return commentWrite{err: err}
	}
	defer response.Body.Close()
	answer, _ := io.ReadAll(response.Body)
	if response.StatusCode != http.StatusCreated {
		return commentWrite{err: fmt.Errorf("comment on %s: status %d: %s", key, response.StatusCode, answer)}
	}
	var comment struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(answer, &comment); err != nil || comment.ID == "" {
		return commentWrite{err: fmt.Errorf("comment on %s: no id in %s: %v", key, answer, err)}
	}
	return commentWrite{commentID: comment.ID}
}

func written(t *testing.T, what string, writes []commentWrite) (ids []string, failures int) {
	t.Helper()
	var first error
	for _, write := range writes {
		if write.err != nil {
			failures++
			if first == nil {
				first = write.err
			}
			continue
		}
		ids = append(ids, write.commentID)
	}
	if failures > 0 {
		t.Errorf("%s: %d of %d writes failed; the first: %v", what, failures, len(writes), first)
	}
	return ids, failures
}

type testSession struct {
	id       string
	natsURL  string
	subjects []string

	mu     sync.Mutex
	conn   *natsgo.Conn
	frames []sessionFrame
	taken  map[string]bool
}

type sessionFrame struct {
	at        time.Time
	subject   string
	event     string
	kind      string
	owner     string
	seq       int
	commentID string
	repeat    bool
}

func (f sessionFrame) eventRow(t *testing.T) int64 {
	t.Helper()
	id, err := strconv.ParseInt(strings.TrimPrefix(f.event, "dispatch-"), 10, 64)
	if err != nil {
		t.Fatalf("read the event row of event id %q: %v", f.event, err)
	}
	return id
}

func newTestSession(t *testing.T, rig *sessionRig, id string, subjects ...string) *testSession {
	t.Helper()
	s := &testSession{id: id, natsURL: rig.natsURL, subjects: subjects, taken: map[string]bool{}}
	if err := s.connect(); err != nil {
		t.Fatalf("connect session %s: %v", id, err)
	}
	t.Cleanup(func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.conn.Close()
	})
	return s
}

func (s *testSession) connect() error {
	conn, err := natsgo.Connect(s.natsURL, natsgo.Timeout(time.Second))
	if err != nil {
		return err
	}
	for _, subject := range s.subjects {
		if _, err := conn.Subscribe(subject, s.receive); err != nil {
			conn.Close()
			return fmt.Errorf("subscribe to %s: %w", subject, err)
		}
	}
	if err := conn.Flush(); err != nil {
		conn.Close()
		return fmt.Errorf("flush the subscriptions: %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.conn = conn
	return nil
}

func (s *testSession) reconnect() error {
	s.mu.Lock()
	old := s.conn
	s.mu.Unlock()
	old.Close()
	return s.connect()
}

func (s *testSession) receive(msg *natsgo.Msg) {
	at := time.Now()
	var item contracts.Envelope
	if err := json.Unmarshal(msg.Data, &item); err != nil {
		return
	}
	var event struct {
		Type       string  `json:"type"`
		IssueKey   *string `json:"issue_key"`
		ArtifactID *string `json:"artifact_id"`
		Seq        int     `json:"seq"`
		Payload    struct {
			ID string `json:"id"`
		} `json:"payload"`
	}
	_ = json.Unmarshal([]byte(item.Payload), &event)
	frame := sessionFrame{
		at: at, subject: msg.Subject, event: item.EventID, kind: event.Type, seq: event.Seq,
	}
	switch {
	case event.ArtifactID != nil:
		frame.owner = "document " + *event.ArtifactID
	case event.IssueKey != nil:
		frame.owner = "issue " + *event.IssueKey
	}
	if event.Type == "comment.created" {
		frame.commentID = event.Payload.ID
	}
	names := []string{item.EventID, strings.TrimPrefix(item.DedupeKey, contracts.RoleForwardDedupePrefix)}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, name := range names {
		frame.repeat = frame.repeat || (name != "" && s.taken[name])
	}
	if !frame.repeat {
		for _, name := range names {
			if name != "" {
				s.taken[name] = true
			}
		}
	}
	s.frames = append(s.frames, frame)
}

func (s *testSession) allFrames() []sessionFrame {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.frames)
}

func (s *testSession) takenFrames() []sessionFrame {
	var taken []sessionFrame
	for _, frame := range s.allFrames() {
		if !frame.repeat {
			taken = append(taken, frame)
		}
	}
	return taken
}

func (s *testSession) takenComments() map[string]sessionFrame {
	taken := map[string]sessionFrame{}
	for _, frame := range s.takenFrames() {
		if frame.commentID != "" {
			taken[frame.commentID] = frame
		}
	}
	return taken
}

func (s *testSession) requireTakenOnce(t *testing.T, ids []string) {
	t.Helper()
	taken := s.takenComments()
	var missing []string
	for _, id := range ids {
		if _, ok := taken[id]; !ok {
			missing = append(missing, id)
		}
	}
	if len(missing) > 0 {
		t.Errorf("session %s has not taken %d of the %d comments addressed to it: %v", s.id, len(missing), len(ids), missing)
	}
}

func (s *testSession) requireInOrder(t *testing.T) {
	t.Helper()
	last := map[string]sessionFrame{}
	for _, frame := range s.takenFrames() {
		if frame.owner == "" {
			continue
		}
		if previous, ok := last[frame.owner]; ok && frame.seq <= previous.seq {
			t.Errorf("session %s took %s's event %s (seq %d, %s) after event %s (seq %d, %s)",
				s.id, frame.owner, frame.event, frame.seq, frame.kind, previous.event, previous.seq, previous.kind)
		}
		last[frame.owner] = frame
	}
}

const (
	outboxRoleLane   = "multiprocess-outbox"
	outboxRoleHolder = "ses_multiprocess_outbox"
)

// Both processes run an outbox on one events table, and one of them at a time holds the publisher
// hold and publishes, so one event is published once however many processes run: every row
// reaches published_at, the stream holds one retained message per (dedupe key, topic), and the
// role's holder - a core subscriber that is handed every forward and answers none, as a session
// does - takes exactly one forward per event. Nothing crosses the role's own topic.
func TestTheOutboxPublishesEachEventOnceAcrossBothProcesses(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	pair := startPair(t, nil)
	rig := newSessionRig(t, pair.nats)
	conn := rig.conn
	js, err := conn.JetStream()
	if err != nil {
		t.Fatalf("JetStream context: %v", err)
	}
	head := streamHead(t, js)

	forwards := make(chan contracts.Envelope, 256)
	holderSub, err := conn.Subscribe(contracts.LegacyAgentSubject(outboxRoleHolder), func(msg *natsgo.Msg) {
		var item contracts.Envelope
		if err := json.Unmarshal(msg.Data, &item); err == nil && strings.HasPrefix(item.DedupeKey, contracts.RoleForwardDedupePrefix) {
			forwards <- item
		}
	})
	if err != nil {
		t.Fatalf("subscribe the role's holder: %v", err)
	}
	t.Cleanup(func() { _ = holderSub.Unsubscribe() })
	lane := make(chan contracts.Envelope, 256)
	laneSub, err := conn.Subscribe(contracts.RoleTopicPrefix+outboxRoleLane, func(msg *natsgo.Msg) {
		var item contracts.Envelope
		if err := json.Unmarshal(msg.Data, &item); err == nil {
			lane <- item
		}
	})
	if err != nil {
		t.Fatalf("subscribe to the role's topic: %v", err)
	}
	t.Cleanup(func() { _ = laneSub.Unsubscribe() })
	if err := conn.Flush(); err != nil {
		t.Fatalf("flush the subscriptions: %v", err)
	}
	rig.registerHolder(t, outboxRoleLane, outboxRoleHolder)

	project := uniqueProjectKey(t, "OBX")
	pair.a.createProject(t, project, "Outbox")
	key, _ := pair.a.createIssueIn(t, project, "Published once", "spec")
	pair.a.call(t, http.MethodPatch, "/api/v1/issues/"+key,
		fmt.Sprintf(`{"route":"role:%s"}`, outboxRoleLane), http.StatusOK)

	const comments = 8
	for i := range comments {
		writer := pair.a
		if i%2 == 1 {
			writer = pair.b
		}
		writer.call(t, http.MethodPost, "/api/v1/issues/"+key+"/comments",
			fmt.Sprintf(`{"body":"comment %d"}`, i), http.StatusCreated)
	}

	waitForEveryEventPublished(t, pair.database)

	pair.a.Terminate(t)
	pair.b.Terminate(t)
	pair.a.WaitExit(t, "the outbox's final flush")
	pair.b.WaitExit(t, "the outbox's final flush")
	testwait.UntilPolling(t, 100*time.Millisecond, "NATS to finish both stopped publishers' connections", func() (string, bool) {
		publishers, open := 0, 0
		for _, connection := range pair.natsServer.Connections(t) {
			if connection.Name == "dispatch" {
				publishers++
				if connection.Stop == nil {
					open++
				}
			}
		}
		return fmt.Sprintf("%d publisher connections, %d still open", publishers, open), publishers >= 2 && open == 0
	})
	const marker, laneMarker = "test.outbox-producers-stopped", "test.outbox-producers-stopped-lane"
	for subject, id := range map[string]string{
		contracts.LegacyAgentSubject(outboxRoleHolder): marker,
		contracts.RoleTopicPrefix + outboxRoleLane:     laneMarker,
	} {
		data, err := json.Marshal(contracts.Envelope{DedupeKey: contracts.RoleForwardDedupePrefix + id, SourceEventID: id})
		if err != nil {
			t.Fatal(err)
		}
		if err := conn.Publish(subject, data); err != nil {
			t.Fatalf("publish the marker on %s after both outboxes stopped: %v", subject, err)
		}
	}
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the markers: %v", err)
	}
	received := collectEnvelopesThrough(t, forwards, marker)
	perEvent := map[string]int{}
	for _, item := range received {
		if item.Topic != contracts.RoleTopicPrefix+outboxRoleLane {
			t.Errorf("the holder received a forward of event %s on topic %q, want the role's", item.SourceEventID, item.Topic)
		}
		perEvent[item.SourceEventID]++
	}
	if len(perEvent) < comments {
		t.Errorf("the role's holder took %d events, want at least the %d comments:\n%v", len(perEvent), comments, perEvent)
	}
	for eventID, count := range perEvent {
		if count != 1 {
			t.Errorf("event %s reached the role's holder %d times; two processes publishing one event is what the publisher hold prevents:\n%v",
				eventID, count, perEvent)
		}
	}
	if carried := collectEnvelopesThrough(t, lane, laneMarker); len(carried) != 0 {
		t.Errorf("the role's topic carried %d envelopes, want none: the outbox forwards to the holder itself:\n%v", len(carried), carried)
	}

	perMessage := map[string]int{}
	for _, message := range readStreamMessagesFrom(t, js, head) {
		perMessage[message.item.DedupeKey+" on "+message.item.Topic]++
	}
	if len(perMessage) == 0 {
		t.Fatalf("the notification stream holds nothing this row published")
	}
	for message, count := range perMessage {
		if count != 1 {
			t.Errorf("the stream holds %d retained messages for %s; want one", count, message)
		}
	}
}

func collectEnvelopesThrough(t *testing.T, from <-chan contracts.Envelope, marker string) []contracts.Envelope {
	t.Helper()
	var items []contracts.Envelope
	for {
		item := testwait.Receive(t, "the outbox forwards and the marker after both publishers stopped", from)
		if item.SourceEventID == marker {
			return items
		}
		items = append(items, item)
	}
}

const (
	takeOverWithin       = 10 * time.Second
	outboxDeliveryWithin = 60 * time.Second
	frozenFor            = 10 * time.Second
	resumedQuiet         = 3 * time.Second
	sceneWritesAtOnce    = 8

	outboxLogPrefix = "dispatch outbox: "
	tookHold        = "took the publisher hold"
	releasedHold    = "released the publisher hold"
	lostHold        = "lost the publisher hold"
	sentBatch       = "sent batch"
)

type healthReport struct {
	NATS            *bool     `json:"nats"`
	MissingStreams  *[]string `json:"missing_streams"`
	OutboxPublisher *bool     `json:"outbox_publisher"`
}

func (r healthReport) publishing() bool { return r.OutboxPublisher != nil && *r.OutboxPublisher }

func (r healthReport) String() string {
	if r.OutboxPublisher == nil {
		return "no outbox_publisher field"
	}
	return fmt.Sprintf("outbox_publisher %v", *r.OutboxPublisher)
}

var healthClient = &http.Client{Timeout: 2 * time.Second}

func (p *dispatchProcess) readHealthReport() (healthReport, error) {
	response, err := healthClient.Get(p.url("/healthz"))
	if err != nil {
		return healthReport{}, err
	}
	defer response.Body.Close()
	var report healthReport
	if err := json.NewDecoder(response.Body).Decode(&report); err != nil {
		return healthReport{}, fmt.Errorf("decode /healthz (status %d): %w", response.StatusCode, err)
	}
	return report, nil
}

func waitForPublisher(t *testing.T, pair *dispatchPair, within time.Duration) (*dispatchProcess, time.Time) {
	t.Helper()
	deadline := time.Now().Add(within)
	var last string
	for {
		issuedA := time.Now()
		a, errA := pair.a.readHealthReport()
		issuedB := time.Now()
		b, errB := pair.b.readHealthReport()
		if errA == nil && errB == nil && a.publishing() != b.publishing() {
			if a.publishing() {
				return pair.a, issuedA
			}
			return pair.b, issuedB
		}
		last = fmt.Sprintf("A: %v %v; B: %v %v", a, errA, b, errB)
		if time.Now().After(deadline) {
			t.Fatalf("no one process of the pair reported outbox_publisher true within %v; the last reads: %s", within, last)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// Both processes use the stream, even though only one publishes the outbox. The standby
// must report a lost stream and its return without taking the publisher hold.
func TestEveryProcessOfAPairReportsALostStream(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	pair := startPair(t, nil)
	waitForPublisher(t, pair, takeOverWithin)
	_, js := streamCheckBus(t, pair.nats)

	waitForBoth := func(want []string) {
		t.Helper()
		matches := func(report healthReport, err error) bool {
			return err == nil && report.NATS != nil && *report.NATS &&
				report.MissingStreams != nil && slices.Equal(*report.MissingStreams, want)
		}
		describe := func(report healthReport, err error) string {
			if err != nil {
				return err.Error()
			}
			if report.MissingStreams == nil {
				return "missing_streams null or absent"
			}
			return fmt.Sprintf("missing_streams %q", *report.MissingStreams)
		}
		var a, b healthReport
		var errA, errB error
		if !testwait.Holds(15*time.Second, 100*time.Millisecond, func() bool {
			a, errA = pair.a.readHealthReport()
			b, errB = pair.b.readHealthReport()
			return matches(a, errA) && matches(b, errB)
		}) {
			t.Fatalf("both processes did not report nats true and missing_streams %q: A: %s; B: %s\n%s",
				want, describe(a, errA), describe(b, errB), outputs{{"A", pair.a}, {"B", pair.b}})
		}
		pair.requireRunning(t)
	}

	waitForBoth([]string{})
	bustest.RemoveStream(t, js)
	waitForBoth([]string{bus.Stream})
	testnats.AwaitStreamDeleteCleanups(t)
	bustest.ProvisionStream(t, []string{pair.nats}, testnatsstream.Settings{})
	waitForBoth([]string{})
}

func (p *dispatchProcess) signal(t *testing.T, sig syscall.Signal) time.Time {
	t.Helper()
	at := time.Now()
	if err := p.Cmd.Process.Signal(sig); err != nil {
		t.Fatalf("send %v to the process: %v", sig, err)
	}
	return at
}

type outboxLine struct {
	at        time.Time
	message   string
	instance  string
	reason    string
	started   time.Time
	stopped   time.Time
	stoppedBy time.Time
	text      string
}

func (p *dispatchProcess) outboxLines(t *testing.T) []outboxLine {
	t.Helper()
	var lines []outboxLine
	for _, logged := range p.logLines(logLineStarting(outboxLogPrefix)) {
		line := outboxLine{
			at: lineTime(t, logged), message: strings.TrimPrefix(logged.Message, outboxLogPrefix), text: logged.Raw,
		}
		line.instance, _ = logged.Field("instance")
		line.reason, _ = logged.Field("reason")
		moment := func(key string, required bool) time.Time {
			value, ok := logged.Field(key)
			if !ok {
				if required {
					t.Fatalf("the line %q carries no %s, so the publishing period it bounds cannot be read", logged.Raw, key)
				}
				return time.Time{}
			}
			at, err := time.Parse(time.RFC3339Nano, value)
			if err != nil {
				t.Fatalf("read the %s of the line %q: %v", key, logged.Raw, err)
			}
			return at
		}
		ends := line.message == releasedHold || line.message == lostHold
		line.started = moment("started", line.message == tookHold)
		line.stopped = moment("stopped", ends)
		line.stoppedBy = moment("stopped_by", ends)
		lines = append(lines, line)
	}
	return lines
}

func (p *dispatchProcess) waitForOutboxLine(t *testing.T, message string, since time.Time, within time.Duration) outboxLine {
	t.Helper()
	from := since.Truncate(time.Millisecond)
	deadline := time.Now().Add(within)
	for {
		for _, line := range p.outboxLines(t) {
			if line.message == message && !line.at.Before(from) {
				return line
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("the process logged no %q at or after %s within %v", outboxLogPrefix+message, since.Format(time.RFC3339Nano), within)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

type publishingPeriod struct {
	instance                    string
	from, to                    time.Time
	started, stopped, stoppedBy time.Time
	open                        bool
}

func publishingPeriods(lines []outboxLine) []publishingPeriod {
	var periods []publishingPeriod
	for _, line := range lines {
		switch line.message {
		case tookHold:
			periods = append(periods, publishingPeriod{
				instance: line.instance, from: line.at, started: line.started, open: true,
			})
		case releasedHold, lostHold:
			if last := len(periods) - 1; last >= 0 && periods[last].open {
				periods[last].to, periods[last].open = line.at, false
				periods[last].stopped, periods[last].stoppedBy = line.stopped, line.stoppedBy
			}
		}
	}
	return periods
}

func (p publishingPeriod) end(now time.Time) time.Time {
	if p.open {
		return now
	}
	return p.to
}

func (p publishingPeriod) holds(at, now time.Time) bool {
	return !at.Before(p.from) && !at.After(p.end(now))
}

const logResolution = time.Millisecond

func publishingAt(periods []publishingPeriod, read readBracket, openUntil time.Time) (publishing, decided bool) {
	for _, period := range periods {
		began, inside := period.started, period.from.Add(logResolution)
		to, by := period.stopped, period.stoppedBy
		if period.open {
			to, by = openUntil, openUntil
		}
		switch {
		case !read.issued.Before(inside) && !read.answered.After(to):
			return true, true
		case read.answered.Before(began) || read.issued.After(by):
		default:
			return false, false
		}
	}
	return false, true
}

type outboxScene struct {
	pair                    *dispatchPair
	rig                     *sessionRig
	role                    string
	issues                  []string
	roleIssues              map[string]bool
	roots                   map[string]string
	watcher, holder, author *testSession

	mu      sync.Mutex
	written []sceneWrite
}

type sceneWrite struct {
	commentID string
	issue     string
	started   time.Time
}

func newOutboxScene(t *testing.T, pair *dispatchPair, issues, roleIssues, replyIssues int) *outboxScene {
	t.Helper()
	rig := newSessionRig(t, pair.nats)
	project := uniqueProjectKey(t, "OBX")
	name := strings.ToLower(project)
	scene := &outboxScene{pair: pair, rig: rig, role: "outbox-" + name, roleIssues: map[string]bool{}, roots: map[string]string{}}
	pair.a.createProject(t, project, "Outbox "+project)
	var families []string
	for index := range issues {
		key, _ := pair.a.createIssueIn(t, project, fmt.Sprintf("Outbox %d", index+1), "Outbox.")
		scene.issues = append(scene.issues, key)
		families = append(families, "notifications.dispatch.issue."+key+".>")
	}
	scene.watcher = newTestSession(t, rig, "ses_"+name+"_watcher", families...)
	holder, author := "ses_"+name+"_holder", "ses_"+name+"_author"
	scene.holder = newTestSession(t, rig, holder, contracts.LegacyAgentSubject(holder))
	scene.author = newTestSession(t, rig, author, contracts.LegacyAgentSubject(author))
	rig.registerHolder(t, scene.role, holder)
	for index, key := range scene.issues {
		switch {
		case index < roleIssues:
			scene.roleIssues[key] = true
			pair.a.call(t, http.MethodPatch, "/api/v1/issues/"+key,
				fmt.Sprintf(`{"route":"role:%s"}`, scene.role), http.StatusOK)
		case index < roleIssues+replyIssues:
			root := rig.writeComment(pair.a, key, map[string]any{"body": "The thread every comment here replies to."}, author)
			if root.err != nil {
				t.Fatalf("write the root comment on %s as %s: %v", key, author, root.err)
			}
			scene.roots[key] = root.commentID
		}
	}
	waitForEveryEventPublished(t, pair.database)
	return scene
}

func (s *outboxScene) sessions() []*testSession {
	return []*testSession{s.watcher, s.holder, s.author}
}

func (s *outboxScene) write(p *dispatchProcess, issue, body string) error {
	fields := map[string]any{"body": body}
	if root, ok := s.roots[issue]; ok {
		fields["reply_to"] = root
	}
	started := time.Now()
	write := s.rig.writeComment(p, issue, fields, "")
	if write.err != nil {
		return write.err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.written = append(s.written, sceneWrite{commentID: write.commentID, issue: issue, started: started})
	return nil
}

func writerFor(index, issues int, writers []*dispatchProcess) *dispatchProcess {
	return writers[(index/issues+index%issues)%len(writers)]
}

func (s *outboxScene) writeAll(t *testing.T, count int, writers ...*dispatchProcess) {
	t.Helper()
	failures := make(chan error, count)
	slots := make(chan struct{}, sceneWritesAtOnce)
	var writes sync.WaitGroup
	for index := range count {
		slots <- struct{}{}
		writes.Go(func() {
			defer func() { <-slots }()
			issue := s.issues[index%len(s.issues)]
			if err := s.write(writerFor(index, len(s.issues), writers), issue, fmt.Sprintf("Comment %d.", index)); err != nil {
				failures <- err
			}
		})
	}
	writes.Wait()
	close(failures)
	for err := range failures {
		t.Errorf("write a comment: %v", err)
	}
}

func (s *outboxScene) writeAtRate(t *testing.T, rate int, writers ...*dispatchProcess) (stop func()) {
	t.Helper()
	done, stopped := make(chan struct{}), make(chan struct{})
	var failures []error
	go func() {
		defer close(stopped)
		ticker := time.NewTicker(time.Second / time.Duration(rate))
		defer ticker.Stop()
		for index := 0; ; index++ {
			issue := s.issues[index%len(s.issues)]
			if err := s.write(writerFor(index, len(s.issues), writers), issue, fmt.Sprintf("Comment %d at %d a second.", index, rate)); err != nil {
				failures = append(failures, err)
			}
			select {
			case <-done:
				return
			case <-ticker.C:
			}
		}
	}()
	return sync.OnceFunc(func() {
		close(done)
		<-stopped
		for _, err := range failures {
			t.Errorf("write a comment: %v", err)
		}
	})
}

func (s *outboxScene) writtenCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.written)
}

func (s *outboxScene) addressed() map[*testSession][]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	addressed := map[*testSession][]string{}
	for _, write := range s.written {
		addressed[s.watcher] = append(addressed[s.watcher], write.commentID)
		if s.roleIssues[write.issue] {
			addressed[s.holder] = append(addressed[s.holder], write.commentID)
		}
		if _, ok := s.roots[write.issue]; ok {
			addressed[s.author] = append(addressed[s.author], write.commentID)
		}
	}
	return addressed
}

func (s *outboxScene) deliveredCount() int {
	taken := s.watcher.takenComments()
	count := 0
	for _, id := range s.addressed()[s.watcher] {
		if _, ok := taken[id]; ok {
			count++
		}
	}
	return count
}

func (s *outboxScene) delivered() bool {
	for session, ids := range s.addressed() {
		taken := session.takenComments()
		for _, id := range ids {
			if _, ok := taken[id]; !ok {
				return false
			}
		}
	}
	return true
}

func (s *outboxScene) waitDelivered(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(outboxDeliveryWithin)
	for !s.delivered() {
		if time.Now().After(deadline) {
			addressed := s.addressed()
			for _, session := range s.sessions() {
				session.requireTakenOnce(t, addressed[session])
			}
			t.Fatalf("the written comments did not reach every session they are addressed to within %v", outboxDeliveryWithin)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func (s *outboxScene) requireOnceAndInOrder(t *testing.T) {
	t.Helper()
	addressed := s.addressed()
	for _, session := range s.sessions() {
		session.requireTakenOnce(t, addressed[session])
		session.requireInOrder(t)
	}
}

func (s *outboxScene) firstArrivalSince(at time.Time) (time.Time, bool) {
	s.mu.Lock()
	since := map[string]bool{}
	for _, write := range s.written {
		if !write.started.Before(at) {
			since[write.commentID] = true
		}
	}
	s.mu.Unlock()
	var first time.Time
	for _, session := range s.sessions() {
		for id, frame := range session.takenComments() {
			if since[id] && (first.IsZero() || frame.at.Before(first)) {
				first = frame.at
			}
		}
	}
	return first, !first.IsZero()
}

func (s *outboxScene) framesSince(at time.Time) map[*testSession][]sessionFrame {
	frames := map[*testSession][]sessionFrame{}
	for _, session := range s.sessions() {
		for _, frame := range session.allFrames() {
			if !frame.at.Before(at) {
				frames[session] = append(frames[session], frame)
			}
		}
	}
	return frames
}

func (s *outboxScene) requireTakeOver(t *testing.T, p *dispatchProcess, since time.Time, what string) {
	t.Helper()
	took := p.waitForOutboxLine(t, tookHold, since, 2*takeOverWithin)
	batch := p.waitForOutboxLine(t, sentBatch, took.at, 2*takeOverWithin)
	var arrived time.Time
	waitUntil(t, 2*takeOverWithin, "a session taking a comment written after "+what, func() bool {
		var ok bool
		arrived, ok = s.firstArrivalSince(since)
		return ok
	})
	t.Logf("after %s, the other process took the publisher hold in %v and logged its first batch in %v, and a session took a comment written since in %v",
		what, took.at.Sub(since).Round(time.Millisecond), batch.at.Sub(since).Round(time.Millisecond), arrived.Sub(since).Round(time.Millisecond))
	for _, step := range []struct {
		what string
		at   time.Time
	}{
		{"the other process took the publisher hold", took.at},
		{"the other process logged its first batch", batch.at},
		{"a session took a comment written since", arrived},
	} {
		if after := step.at.Sub(since); after > takeOverWithin {
			t.Errorf("%s %v after %s, past the %v bound", step.what, after.Round(time.Millisecond), what, takeOverWithin)
		}
	}
}

func (p *dispatchPair) requireRunning(t *testing.T) {
	t.Helper()
	for _, process := range []*dispatchProcess{p.a, p.b} {
		select {
		case <-process.Exited:
			t.Errorf("process %s exited:\n%s", p.name(process), process.Output.String())
		default:
		}
	}
}

type readBracket struct{ issued, answered time.Time }

type publisherRead struct {
	report  healthReport
	bracket readBracket
	err     error
}

func readPublisher(process *dispatchProcess) publisherRead {
	read := publisherRead{bracket: readBracket{issued: time.Now()}}
	read.report, read.err = process.readHealthReport()
	read.bracket.answered = time.Now()
	return read
}

type publisherSample struct {
	after time.Duration
	reads map[*dispatchProcess]publisherRead
	err   error
}

func (s publisherSample) at() time.Time {
	var earliest time.Time
	for _, read := range s.reads {
		if earliest.IsZero() || read.bracket.issued.Before(earliest) {
			earliest = read.bracket.issued
		}
	}
	return earliest
}

func sampleOutboxPublisher(pair *dispatchPair, span time.Duration) func() []publisherSample {
	started := time.Now()
	done := make(chan []publisherSample, 1)
	go func() {
		processes := []*dispatchProcess{pair.a, pair.b}
		var samples []publisherSample
		tick := time.NewTicker(100 * time.Millisecond)
		defer tick.Stop()
		for range tick.C {
			after := time.Since(started)
			if after > span {
				break
			}
			got := make([]publisherRead, len(processes))
			var reads sync.WaitGroup
			for i, process := range processes {
				reads.Go(func() { got[i] = readPublisher(process) })
			}
			reads.Wait()
			sample := publisherSample{after: after, reads: make(map[*dispatchProcess]publisherRead, len(processes))}
			for i, process := range processes {
				sample.reads[process] = got[i]
				sample.err = errors.Join(sample.err, got[i].err)
			}
			samples = append(samples, sample)
		}
		done <- samples
	}()
	return func() []publisherSample { return <-done }
}

func startOutboxPair(t *testing.T) *dispatchPair {
	t.Helper()
	pair := startPair(t, nil)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("A's output:\n%s\nB's output:\n%s", pair.a.Output.String(), pair.b.Output.String())
		}
	})
	return pair
}

// Two processes run an outbox each, and one of them at a time holds the publisher hold. What this
// row proves is dispatch://INFRA-590's promise as the product makes it, read on /healthz every
// 100 ms on both and against each process's own outbox lines:
//
//   - never two publishers, at any sample and over the periods the lines show;
//   - no stretch without a publisher longer than takeOverWithin, the bound the kill and NATS rows
//     hold a take-over to;
//   - the run ends with exactly one publisher, waited for up to takeOverWithin after the last
//     sample rather than demanded of that sample, and that wait counted into a stretch with no
//     publisher that the last sample was still inside rather than granted on top of it, which is
//     why it is waited for before the writers are stopped;
//   - /healthz agrees with the outbox log at every sample it can decide (readBracket);
//   - each process's lines name its one instance, and every batch either logged was started and
//     finished inside one of its own periods.
//
// The sessions take every comment written meanwhile once and in order.
//
// What it does not assert is that a publisher exists at every sample from some moment on. A lease
// cannot promise that: each time a renewal is late the holder must stop at its loss deadline, and
// no other process may take the name until the row lapses, which is Margin later at the earliest.
// The row asserted it until dispatch://INFRA-1568, and a 3 s stall of the runner shared by one
// process's write and its renewal took the job red with both the product and the hold behaving as
// designed (job 128324773698, 2026-11-07). The take-over bound is what the product promises, and
// it is what the first assertion holds the gap to.
func TestOneProcessPublishesTheOutboxAtATime(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	const samplingSpan = 12 * time.Second
	pair := startOutboxPair(t)
	samples := sampleOutboxPublisher(pair, samplingSpan)
	scene := newOutboxScene(t, pair, 3, 1, 1)
	stop := scene.writeAtRate(t, 4, pair.a, pair.b)
	defer stop()
	sampled := samples()
	_, sawPublisher := waitForPublisher(t, pair, takeOverWithin)
	stop()

	held := map[*dispatchProcess][]publishingPeriod{}
	logged := map[*dispatchProcess][]outboxLine{}
	for _, process := range []*dispatchProcess{pair.a, pair.b} {
		logged[process] = process.outboxLines(t)
	}
	now := time.Now()
	owners := map[string]*dispatchProcess{}
	batches := 0
	for _, process := range []*dispatchProcess{pair.a, pair.b} {
		lines := logged[process]
		instances := map[string]bool{}
		for _, line := range lines {
			switch line.message {
			case tookHold, releasedHold, lostHold, sentBatch:
			default:
				continue
			}
			if line.instance == "" {
				t.Errorf("process %s logged %q with no instance: %s", pair.name(process), line.message, line.text)
				continue
			}
			instances[line.instance] = true
			if owner, ok := owners[line.instance]; ok && owner != process {
				t.Errorf("both processes logged lines of instance %q", line.instance)
			}
			owners[line.instance] = process
		}
		if len(instances) > 1 {
			t.Errorf("process %s's outbox lines name the instances %v, want its one", pair.name(process), slices.Collect(maps.Keys(instances)))
		}
		own := publishingPeriods(lines)
		held[process] = own
		for _, line := range lines {
			if line.message != sentBatch {
				continue
			}
			batches++
			inside := slices.ContainsFunc(own, func(period publishingPeriod) bool {
				return period.instance == line.instance && period.holds(line.started, now) && period.holds(line.at, now)
			})
			if line.started.IsZero() || !inside {
				t.Errorf("process %s logged a batch outside every period it held the publisher hold: %s", pair.name(process), line.text)
			}
		}
	}
	for _, one := range held[pair.a] {
		for _, other := range held[pair.b] {
			if one.from.Before(other.end(now)) && other.from.Before(one.end(now)) {
				t.Errorf("process %s held the publisher hold from %s to %s, and process %s from %s to %s",
					pair.name(pair.a), one.from.Format(time.RFC3339Nano), one.end(now).Format(time.RFC3339Nano),
					pair.name(pair.b), other.from.Format(time.RFC3339Nano), other.end(now).Format(time.RFC3339Nano))
			}
		}
	}
	if batches == 0 {
		t.Errorf("neither process logged %q", outboxLogPrefix+sentBatch)
	}

	if len(sampled) == 0 {
		t.Fatalf("the sampler read /healthz not once in %v", samplingSpan)
	}
	if reached := sampled[len(sampled)-1].after; reached < takeOverWithin {
		t.Fatalf("the %d reads of /healthz reached only %v in, short of the %v take-over bound the row judges gaps against",
			len(sampled), reached.Round(time.Millisecond), takeOverWithin)
	}
	requireOnePublisherOverTheSamples(t, pair, logged, sampled, sawPublisher)
	requireHealthAgreesWithTheLog(t, pair, held, logged, sampled, now)

	scene.waitDelivered(t)
	scene.requireOnceAndInOrder(t)
}

func requireOnePublisherOverTheSamples(t *testing.T, pair *dispatchPair,
	logged map[*dispatchProcess][]outboxLine, sampled []publisherSample, sawPublisher time.Time) {
	t.Helper()
	var run []publisherSample
	endRun := func(end time.Time) {
		if len(run) == 0 {
			return
		}
		first := run[0]
		length := end.Sub(first.at())
		if length >= takeOverWithin {
			t.Errorf("no process reported outbox_publisher true from %v to %v in (%v, at or past the %v take-over bound):\n%s",
				first.after.Round(time.Millisecond), (first.after + length).Round(time.Millisecond),
				length.Round(time.Millisecond), takeOverWithin,
				outboxLinesAround(pair, logged, first.at().Add(-time.Second), end.Add(time.Second)))
		}
		run = nil
	}
	for _, sample := range sampled {
		if sample.err != nil {
			t.Errorf("the read of /healthz %v in failed: %v", sample.after.Round(time.Millisecond), sample.err)
			endRun(sample.at())
			continue
		}
		publishing := 0
		for _, read := range sample.reads {
			if read.report.publishing() {
				publishing++
			}
		}
		switch {
		case publishing > 1:
			t.Errorf("/healthz %v in: both processes report outbox_publisher true", sample.after.Round(time.Millisecond))
			endRun(sample.at())
		case publishing == 0:
			run = append(run, sample)
		default:
			endRun(sample.at())
		}
	}
	endRun(sawPublisher)
}

func requireHealthAgreesWithTheLog(t *testing.T, pair *dispatchPair, held map[*dispatchProcess][]publishingPeriod,
	logged map[*dispatchProcess][]outboxLine, sampled []publisherSample, openUntil time.Time) {
	t.Helper()
	undecided := map[*dispatchProcess]int{}
	for _, sample := range sampled {
		if sample.err != nil {
			continue
		}
		for _, process := range []*dispatchProcess{pair.a, pair.b} {
			read := sample.reads[process]
			want, decided := publishingAt(held[process], read.bracket, openUntil)
			if !decided {
				undecided[process]++
				continue
			}
			if got := read.report.publishing(); got != want {
				t.Errorf("process %s read %v in reports outbox_publisher %t, and its outbox lines say %t over the whole read (issued %s, answered %s):\n%s",
					pair.name(process), sample.after.Round(time.Millisecond), got, want,
					read.bracket.issued.Format(time.RFC3339Nano), read.bracket.answered.Format(time.RFC3339Nano),
					outboxLinesAround(pair, logged, read.bracket.issued.Add(-time.Second), read.bracket.answered.Add(time.Second)))
			}
		}
	}
	t.Logf("of %d reads of /healthz each, %d of A's and %d of B's straddled an edge of a publishing period and decided nothing",
		len(sampled), undecided[pair.a], undecided[pair.b])
}

func outboxLinesAround(pair *dispatchPair, logged map[*dispatchProcess][]outboxLine, from, to time.Time) string {
	var out strings.Builder
	for _, process := range []*dispatchProcess{pair.a, pair.b} {
		for _, line := range logged[process] {
			if line.at.Before(from) || line.at.After(to) {
				continue
			}
			fmt.Fprintf(&out, "%s: %s\n", pair.name(process), line.text)
		}
	}
	if out.Len() == 0 {
		return fmt.Sprintf("neither process logged an outbox line between %s and %s",
			from.Format(time.RFC3339Nano), to.Format(time.RFC3339Nano))
	}
	return out.String()
}

// 200 comments on 10 issues, written through both processes in turn and several at a time: four
// issues routed to a role, three replying to a session's thread, three neither. Whichever process
// publishes, every session takes each comment addressed to it once and each issue's events in seq
// order: the watcher on the issues' topic families, the role's holder through the outbox's forward
// with its receipt, the thread's author on its agent subject.
func TestEachSessionTakesEachEventOnceAndInOrderAcrossTwoProcesses(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	pair := startOutboxPair(t)
	scene := newOutboxScene(t, pair, 10, 4, 3)
	scene.writeAll(t, 200, pair.a, pair.b)
	scene.waitDelivered(t)
	scene.requireOnceAndInOrder(t)
	addressed := scene.addressed()
	t.Logf("the watcher took %d comments, the role's holder %d, the thread's author %d",
		len(addressed[scene.watcher]), len(addressed[scene.holder]), len(addressed[scene.author]))
}

// The publisher is killed while comments are written through the other process at 4 a second: the
// other process takes the publisher hold, logs its first batch, and a session takes a comment
// written after the kill, each within 10 s of it, and every session still takes each comment once
// and in order across the hand-over.
func TestAKilledPublisherIsReplacedWithin10Seconds(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	pair := startOutboxPair(t)
	scene := newOutboxScene(t, pair, 3, 1, 1)
	publisher, _ := waitForPublisher(t, pair, takeOverWithin)
	survivor := pair.other(publisher)
	stop := scene.writeAtRate(t, 4, survivor)
	defer stop()
	waitUntil(t, outboxDeliveryWithin, "the publisher publishing the first comments", func() bool { return scene.deliveredCount() >= 4 })

	killed := publisher.signal(t, syscall.SIGKILL)
	publisher.WaitExit(t, "SIGKILL")
	scene.requireTakeOver(t, survivor, killed, "the publisher was killed")
	written := scene.writtenCount()
	waitUntil(t, outboxDeliveryWithin, "eight more comments written", func() bool { return scene.writtenCount() >= written+8 })
	stop()
	scene.waitDelivered(t)
	scene.requireOnceAndInOrder(t)
}

const restartedPublishesWithin = 10 * time.Second

// The only process is killed while its batch carrying comment 1 of an issue is in flight - its NATS
// tap frozen at comment 1's own envelope, so the envelope has left the process and reached
// nothing - with comment 2 of the same issue written behind it. Restarted on the same database and
// NATS, the process publishes both, comment 1 first: on the issue's topic family the stream holds
// comment 1 at a lower sequence than comment 2, a session following the issue takes comment 1
// before comment 2, and both are marked published within 10 s of the restarted process becoming
// healthy. What the killed process had in flight is dropped with its connection, as a dead host's
// sends that never reached the server are, so nothing of comment 1 reaches the stream but what the
// restarted process publishes.
func TestAPublisherKilledMidBatchAndRestartedPublishesTheIssuesCommentsInOrderWithin10Seconds(t *testing.T) {
	t.Parallel()
	pair := newPair(t)
	tap := startNATSTap(t, pair.nats)
	killed := startDispatchProcessWith(t, pair.databaseURL(t),
		dispatchOptions{NATSURL: tap.url, SkipProvision: true, SigningKey: multiprocessSigningKey})
	var restarted *dispatchProcess
	t.Cleanup(func() {
		if !t.Failed() {
			return
		}
		t.Logf("the killed process's output:\n%s", killed.Output.String())
		if restarted != nil {
			t.Logf("the restarted process's output:\n%s", restarted.Output.String())
		}
	})
	killed.waitHealthy(t)

	rig := newSessionRig(t, pair.nats)
	js, err := rig.conn.JetStream()
	if err != nil {
		t.Fatalf("JetStream context: %v", err)
	}
	head := streamHead(t, js)
	project := uniqueProjectKey(t, "KMB")
	killed.createProject(t, project, "Killed mid-batch "+project)
	key, _ := killed.createIssueIn(t, project, "Killed mid-batch", "Killed mid-batch.")
	family := "notifications.dispatch.issue." + key + "."
	watcher := newTestSession(t, rig, "ses_"+strings.ToLower(project)+"_watcher", family+">")
	waitForEveryEventPublished(t, pair.database)

	tap.freezeAt(family)
	first := rig.postComment(killed, key, "Comment 1.")
	if first.err != nil {
		t.Fatalf("write comment 1: %v", first.err)
	}
	firstEvent := commentEventID(t, pair.database, first.commentID)
	firstNeedle := fmt.Sprintf(`"event_id":%q`, firstEvent)
	withheld := testwait.Until(t, "the tap withholding comment 1's envelope", func() (bool, bool) {
		if hasExited(killed) {
			t.Fatalf("the process exited before the tap withheld comment 1's envelope (%s)", firstEvent)
		}
		sent, withheld := tap.envelopeStatus(firstNeedle)
		return withheld, sent
	})
	if !withheld {
		t.Fatalf("comment 1's envelope (%s) was observed by the NATS tap without being withheld", firstEvent)
	}
	second := rig.postComment(killed, key, "Comment 2.")
	if second.err != nil {
		t.Fatalf("write comment 2: %v", second.err)
	}
	secondEvent := commentEventID(t, pair.database, second.commentID)
	killedAt := killed.signal(t, syscall.SIGKILL)
	killed.WaitExit(t, "SIGKILL")

	for _, comment := range []struct {
		name, event string
	}{{"comment 1", firstEvent}, {"comment 2", secondEvent}} {
		if at, ok := eventPublishedAt(t, pair.database, comment.event); ok {
			t.Fatalf("%s (%s) was already marked published at %v before the replacement started", comment.name, comment.event, at)
		}
	}
	for _, message := range readStreamMessagesFrom(t, js, head) {
		if strings.HasPrefix(message.item.Topic, family) &&
			(message.item.EventID == firstEvent || message.item.EventID == secondEvent) {
			t.Fatalf("the stream already holds %s on %s at sequence %d before the replacement started",
				message.item.EventID, message.item.Topic, message.seq)
		}
	}
	preTaken := watcher.takenComments()
	for _, comment := range []struct {
		name, id string
	}{{"comment 1", first.commentID}, {"comment 2", second.commentID}} {
		if frame, ok := preTaken[comment.id]; ok {
			t.Fatalf("the watching session already received %s (%s) before the replacement started", comment.name, frame.event)
		}
	}

	restarted = pair.startProcess(t, nil)
	restarted.waitHealthy(t)
	healthy := time.Now()
	t.Logf("the restarted process was healthy %v after the kill", healthy.Sub(killedAt).Round(time.Millisecond))

	published := map[string]time.Time{}
	testwait.Until(t, "both comments marked published and taken by the session following the issue", func() (string, bool) {
		if hasExited(restarted) {
			t.Fatalf("the restarted process exited before both comments were published and taken")
		}
		for _, event := range []string{firstEvent, secondEvent} {
			if at, ok := eventPublishedAt(t, pair.database, event); ok {
				published[event] = at
			}
		}
		taken := watcher.takenComments()
		_, hasFirst := taken[first.commentID]
		_, hasSecond := taken[second.commentID]
		if len(published) == 2 && hasFirst && hasSecond {
			return "", true
		}
		return fmt.Sprintf("published=%d takenFirst=%v takenSecond=%v", len(published), hasFirst, hasSecond), false
	})

	sequences := map[string]uint64{}
	for _, message := range readStreamMessagesFrom(t, js, head) {
		if _, seen := sequences[message.item.EventID]; !seen && strings.HasPrefix(message.item.Topic, family) {
			sequences[message.item.EventID] = message.seq
		}
	}
	firstSeq, secondSeq := sequences[firstEvent], sequences[secondEvent]
	t.Logf("on the issue's topic family the stream holds comment 1 (%s) at sequence %d and comment 2 (%s) at %d",
		firstEvent, firstSeq, secondEvent, secondSeq)
	switch {
	case firstSeq == 0 || secondSeq == 0:
		t.Errorf("the stream does not hold both comments on the issue's topic family: comment 1 at sequence %d, comment 2 at %d", firstSeq, secondSeq)
	case secondSeq < firstSeq:
		t.Errorf("the stream holds comment 2 at sequence %d and comment 1 at %d: the restarted process published the issue's comments out of the order they were written",
			secondSeq, firstSeq)
	}

	taken := watcher.takenComments()
	firstTaken, secondTaken := taken[first.commentID], taken[second.commentID]
	if !secondTaken.at.After(firstTaken.at) {
		t.Errorf("the session following the issue took comment 2 (%s) %v after the restarted process was healthy and comment 1 (%s) %v after: want comment 1 first",
			secondEvent, secondTaken.at.Sub(healthy).Round(time.Millisecond), firstEvent, firstTaken.at.Sub(healthy).Round(time.Millisecond))
	}
	watcher.requireInOrder(t)

	for _, comment := range []struct {
		name, event string
	}{{"comment 1", firstEvent}, {"comment 2", secondEvent}} {
		after := published[comment.event].Sub(healthy)
		t.Logf("%s (%s) was marked published %v after the restarted process was healthy", comment.name, comment.event, after.Round(time.Millisecond))
		if after > restartedPublishesWithin {
			t.Errorf("%s (%s) was marked published %v after the restarted process was healthy, past the %v bound",
				comment.name, comment.event, after.Round(time.Millisecond), restartedPublishesWithin)
		}
	}
}

func commentEventID(t *testing.T, database *store.Store, commentID string) string {
	t.Helper()
	var row int64
	if err := database.Pool.QueryRow(context.Background(),
		`select id from events where type = 'comment.created' and payload ->> 'id' = $1`, commentID).Scan(&row); err != nil {
		t.Fatalf("read the event row of comment %s: %v", commentID, err)
	}
	return fmt.Sprintf("dispatch-%d", row)
}

func eventPublishedAt(t *testing.T, database *store.Store, eventID string) (time.Time, bool) {
	t.Helper()
	row, err := strconv.ParseInt(strings.TrimPrefix(eventID, "dispatch-"), 10, 64)
	if err != nil {
		t.Fatalf("read the event row of event id %q: %v", eventID, err)
	}
	var published *time.Time
	if err := database.Pool.QueryRow(context.Background(),
		`select published_at from events where id = $1`, row).Scan(&published); err != nil {
		t.Fatalf("read event %s's published_at: %v", eventID, err)
	}
	if published == nil {
		return time.Time{}, false
	}
	return *published, true
}

type tapStream struct {
	sent     []byte
	withheld []byte
}

type natsTap struct {
	listener net.Listener
	target   string
	url      string

	mu        sync.Mutex
	streams   []*tapStream
	freezeOn  []byte
	freezeGen uint64
	frozen    bool
}

func startNATSTap(t *testing.T, target string) *natsTap {
	t.Helper()
	server, err := url.Parse(target)
	if err != nil || server.Host == "" {
		t.Fatalf("read the NATS URL %q the tap relays to: %v", target, err)
	}
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatalf("listen for the NATS tap: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	tapped := *server
	tapped.Host = listener.Addr().String()
	tap := &natsTap{listener: listener, target: server.Host, url: tapped.String()}
	go tap.serve()
	return tap
}

func (tap *natsTap) freezeAt(subject string) {
	tap.mu.Lock()
	defer tap.mu.Unlock()
	tap.freezeOn = []byte(subject)
	tap.freezeGen++
	tap.frozen = false
}

func (tap *natsTap) serve() {
	for {
		client, err := tap.listener.Accept()
		if err != nil {
			return
		}
		go tap.relay(client)
	}
}

func (tap *natsTap) relay(client net.Conn) {
	defer client.Close()
	server, err := net.Dial("tcp", tap.target)
	if err != nil {
		return
	}
	defer server.Close()
	go func() {
		_, _ = io.Copy(client, server)
		_ = client.Close()
	}()
	stream := tap.newStream()
	buf := make([]byte, 32*1024)
	var (
		seenGen  uint64
		tail     []byte
		boundary []byte
	)
	for {
		n, readErr := client.Read(buf)
		if n > 0 {
			chunk := buf[:n]
			if tap.recordAndForward(stream, chunk, &seenGen, &tail, &boundary) {
				if _, writeErr := server.Write(chunk); writeErr != nil {
					return
				}
			}
		}
		if readErr != nil {
			return
		}
	}
}

func (tap *natsTap) newStream() *tapStream {
	tap.mu.Lock()
	defer tap.mu.Unlock()
	stream := &tapStream{}
	tap.streams = append(tap.streams, stream)
	return stream
}

func (tap *natsTap) recordAndForward(stream *tapStream, chunk []byte, seenGen *uint64, tail, boundary *[]byte) bool {
	tap.mu.Lock()
	defer tap.mu.Unlock()
	stream.sent = append(stream.sent, chunk...)
	if tap.frozen {
		stream.withheld = append(stream.withheld, chunk...)
		return false
	}
	if len(tap.freezeOn) == 0 {
		return true
	}
	if *seenGen != tap.freezeGen {
		*seenGen = tap.freezeGen
		*tail = (*tail)[:0]
	}
	keep := len(tap.freezeOn) - 1
	matched := bytes.Contains(chunk, tap.freezeOn)
	if !matched && len(*tail) > 0 {
		prefix := chunk
		if len(prefix) > keep {
			prefix = prefix[:keep]
		}
		*boundary = append((*boundary)[:0], *tail...)
		*boundary = append(*boundary, prefix...)
		matched = bytes.Contains(*boundary, tap.freezeOn)
	}
	if matched {
		tap.frozen = true
		stream.withheld = append(stream.withheld, chunk...)
		*tail = (*tail)[:0]
		return false
	}
	if keep > 0 {
		if len(chunk) >= keep {
			*tail = append((*tail)[:0], chunk[len(chunk)-keep:]...)
		} else {
			if drop := len(*tail) + len(chunk) - keep; drop > 0 {
				copy(*tail, (*tail)[drop:])
				*tail = (*tail)[:len(*tail)-drop]
			}
			*tail = append(*tail, chunk...)
		}
	}
	return true
}

func (tap *natsTap) hasSent(text string) bool {
	sent, _ := tap.envelopeStatus(text)
	return sent
}

func (tap *natsTap) envelopeStatus(text string) (sent, withheld bool) {
	tap.mu.Lock()
	defer tap.mu.Unlock()
	needle := []byte(text)
	for _, stream := range tap.streams {
		if bytes.Contains(stream.sent, needle) {
			sent = true
			if tap.frozen && bytes.Contains(stream.withheld, needle) {
				return true, true
			}
		}
	}
	return sent, false
}

// TestNATSTapFindsAnEnvelopeAcrossInterleavedConnections verifies that natsTap keeps each accepted
// connection's captured stream separate: bytes on a second connection neither split an envelope on
// the first connection nor join with it to form a nonexistent envelope.
func TestNATSTapFindsAnEnvelopeAcrossInterleavedConnections(t *testing.T) {
	t.Parallel()
	startBackend := func(t *testing.T) (string, <-chan net.Conn) {
		t.Helper()
		listener, err := testport.ListenLoopback()
		if err != nil {
			t.Fatalf("listen for the tap backend: %v", err)
		}
		t.Cleanup(func() { _ = listener.Close() })
		accepted := make(chan net.Conn, 4)
		go func() {
			for {
				conn, err := listener.Accept()
				if err != nil {
					return
				}
				accepted <- conn
			}
		}()
		return "nats://" + listener.Addr().String(), accepted
	}
	dialTap := func(t *testing.T, tap *natsTap, accepted <-chan net.Conn) (client, server net.Conn) {
		t.Helper()
		addr := tap.listener.Addr().String()
		client, err := net.Dial("tcp", addr)
		if err != nil {
			t.Fatalf("dial the tap at %s: %v", addr, err)
		}
		t.Cleanup(func() { _ = client.Close() })
		server = testwait.Receive(t, "the tap dialing the backend", accepted)
		t.Cleanup(func() { _ = server.Close() })
		return client, server
	}
	sendAndDrain := func(t *testing.T, client, server net.Conn, chunk string) {
		t.Helper()
		if deadline, ok := testwait.GiveUpAt(t); ok {
			if err := client.SetWriteDeadline(deadline); err != nil {
				t.Fatalf("set client write deadline: %v", err)
			}
			if err := server.SetReadDeadline(deadline); err != nil {
				t.Fatalf("set server read deadline: %v", err)
			}
		}
		if _, err := io.WriteString(client, chunk); err != nil {
			t.Fatalf("write %q to tap: %v", chunk, err)
		}
		got := make([]byte, len(chunk))
		if _, err := io.ReadFull(server, got); err != nil {
			t.Fatalf("read %q from tap backend: %v", chunk, err)
		}
		if string(got) != chunk {
			t.Fatalf("backend read %q, want %q", string(got), chunk)
		}
	}

	t.Run("A prefix B PING A suffix finds A envelope", func(t *testing.T) {
		backendURL, accepted := startBackend(t)
		tap := startNATSTap(t, backendURL)
		clientA, serverA := dialTap(t, tap, accepted)
		clientB, serverB := dialTap(t, tap, accepted)

		const (
			prefix   = `PUB notifications.dispatch.issue.KMB-1.comment.created 26` + "\r\n" + `{"event_id":`
			suffix   = `"dispatch-1"}` + "\r\n"
			envelope = `"event_id":"dispatch-1"`
		)
		sendAndDrain(t, clientA, serverA, prefix)
		sendAndDrain(t, clientB, serverB, "PING\r\n")
		sendAndDrain(t, clientA, serverA, suffix)

		if !tap.hasSent(envelope) {
			t.Fatalf("tap.hasSent(%q) = false after A-prefix, B-PING, A-suffix; want true", envelope)
		}
	})

	t.Run("A prefix plus B suffix does not create an envelope", func(t *testing.T) {
		backendURL, accepted := startBackend(t)
		tap := startNATSTap(t, backendURL)
		clientA, serverA := dialTap(t, tap, accepted)
		clientB, serverB := dialTap(t, tap, accepted)

		const (
			prefix   = `{"event_id":`
			suffix   = `"dispatch-2"}`
			envelope = `"event_id":"dispatch-2"`
		)
		sendAndDrain(t, clientA, serverA, prefix)
		sendAndDrain(t, clientB, serverB, suffix)

		if tap.hasSent(envelope) {
			t.Fatalf("tap.hasSent(%q) = true across connection A prefix and connection B suffix; want false", envelope)
		}
	})
}

// The publisher loses NATS while comments are written through both processes at 4 a second, and
// the other process, whose NATS works, takes the publisher hold, logs its first batch and has a
// comment written since reach a session, each within 10 s. First its proxy cuts it off, which
// closes its connection; then, with the roles swapped, the new publisher's proxy freezes, which
// leaves its connection open and silent. Either way the publisher releases the hold for NATS lost,
// and every session takes each comment once and in order.
func TestAPublisherCutFromNATSHandsOverWithin10Seconds(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	pair := startOutboxPair(t)
	scene := newOutboxScene(t, pair, 3, 1, 1)
	t.Run("cut", func(t *testing.T) {
		publisher, _ := waitForPublisher(t, pair, takeOverWithin)
		proxy := pair.proxy(publisher)
		defer proxy.Restore()
		scene.handOver(t, publisher, "its NATS connection was cut", proxy.Cut)
	})
	if t.Failed() {
		return
	}
	t.Run("silent cut", func(t *testing.T) {
		publisher, _ := waitForPublisher(t, pair, takeOverWithin)
		standby := pair.other(publisher)
		waitUntil(t, 30*time.Second, "the standby reconnecting to NATS", func() bool {
			report, err := standby.readHealthReport()
			return err == nil && report.NATS != nil && *report.NATS
		})
		proxy := pair.proxy(publisher)
		defer proxy.Restore()
		scene.handOver(t, publisher, "its NATS connection went silent", proxy.Freeze)
	})
}

func (s *outboxScene) handOver(t *testing.T, publisher *dispatchProcess, what string, cut func()) {
	t.Helper()
	before := s.deliveredCount()
	stop := s.writeAtRate(t, 4, s.pair.a, s.pair.b)
	defer stop()
	waitUntil(t, outboxDeliveryWithin, "the publisher publishing comments", func() bool { return s.deliveredCount() >= before+4 })

	at := time.Now()
	cut()
	s.requireTakeOver(t, s.pair.other(publisher), at, what)
	released := publisher.waitForOutboxLine(t, releasedHold, at, 2*takeOverWithin)
	if released.reason != "NATS lost" {
		t.Errorf("the publisher released the hold for %q after %s, want NATS lost: %s", released.reason, what, released.text)
	}
	written := s.writtenCount()
	waitUntil(t, outboxDeliveryWithin, "eight more comments written", func() bool { return s.writtenCount() >= written+8 })
	stop()
	s.waitDelivered(t)
	s.requireOnceAndInOrder(t)
}

// The publisher is stopped (SIGSTOP) for 10 s while comments are written through the other
// process, which takes the publisher hold and publishes them. Once they are all delivered, the
// stopped process is continued: its hold's deadline passed while it was stopped, so it logs that it
// lost the hold and sends nothing - no session receives anything after it resumes, it logs no batch
// started after it was stopped, and it neither takes the hold again nor releases a hold that is no
// longer its own.
func TestAFrozenPublisherSendsNothingWhenItResumes(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	pair := startOutboxPair(t)
	scene := newOutboxScene(t, pair, 3, 1, 1)
	publisher, _ := waitForPublisher(t, pair, takeOverWithin)
	standby := pair.other(publisher)
	for index := range 4 {
		if err := scene.write(standby, scene.issues[index%len(scene.issues)], fmt.Sprintf("Before the stop %d.", index)); err != nil {
			t.Fatalf("write a comment: %v", err)
		}
	}
	scene.waitDelivered(t)

	stopped := publisher.signal(t, syscall.SIGSTOP)
	stop := scene.writeAtRate(t, 4, standby)
	defer stop()
	scene.requireTakeOver(t, standby, stopped, "the publisher was stopped")
	time.Sleep(time.Until(stopped.Add(frozenFor)))
	stop()
	scene.waitDelivered(t)

	resumed := publisher.signal(t, syscall.SIGCONT)
	lost := publisher.waitForOutboxLine(t, lostHold, resumed, takeOverWithin)
	t.Logf("the resumed process logged that it lost the hold %v after it resumed", lost.at.Sub(resumed).Round(time.Millisecond))
	time.Sleep(resumedQuiet)

	for session, frames := range scene.framesSince(resumed) {
		for _, frame := range frames {
			t.Errorf("session %s received %s's event %s (%s) %v after the stopped publisher resumed, with nothing left to send but what the resumed process sent",
				session.id, frame.owner, frame.event, frame.kind, frame.at.Sub(resumed).Round(time.Millisecond))
		}
	}
	for _, line := range publisher.outboxLines(t) {
		switch {
		case line.message == sentBatch && line.started.After(stopped):
			t.Errorf("the stopped publisher logged a batch started after it was stopped: %s", line.text)
		case (line.message == tookHold || line.message == releasedHold) && !line.at.Before(resumed.Truncate(time.Millisecond)):
			t.Errorf("the resumed process logged %q: %s", line.message, line.text)
		}
	}
	for process, want := range map[*dispatchProcess]bool{publisher: false, standby: true} {
		report, err := process.readHealthReport()
		if err != nil || report.publishing() != want {
			t.Errorf("process %s's /healthz reads %v (%v), want outbox_publisher %v", pair.name(process), report, err, want)
		}
	}
	scene.requireOnceAndInOrder(t)
}

// A role's events reach the role's holder once and in order, and a role that moves sends the
// event the move found undelivered, or written after it, to the session holding the role then:
// the outbox resolves the holder of each send it makes (roles.ResolveHolder) and marks each
// event published once the stream stored the copy it forwarded, which no session answers. In
// the first case the holder's connection drops between the two events and comes back; in the
// second the role moves between them, and the second event reaches the new holder, the old one
// not taking it; in the third the role moves while the forward of an event is outstanding - the
// stream has not acknowledged it - and the event reaches the holder the move made, once, with
// no copy left for the holder it left.
func TestARoleHolderWhoseConnectionMovesGetsTheEventOnceAndInOrder(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	pair := startOutboxPair(t)
	rig := newSessionRig(t, pair.nats)
	project := uniqueProjectKey(t, "RHM")
	name := strings.ToLower(project)
	pair.a.createProject(t, project, "Role holder "+project)
	routedIssue := func(t *testing.T, role string) string {
		t.Helper()
		key, _ := pair.a.createIssueIn(t, project, "Routed to "+role, "Routed.")
		pair.a.call(t, http.MethodPatch, "/api/v1/issues/"+key, fmt.Sprintf(`{"route":"role:%s"}`, role), http.StatusOK)
		waitForEveryEventPublished(t, pair.database)
		return key
	}
	writeComment := func(t *testing.T, key, body string) string {
		t.Helper()
		write := rig.postComment(pair.a, key, body)
		if write.err != nil {
			t.Fatalf("write %q: %v", body, write.err)
		}
		return write.commentID
	}
	takes := func(session *testSession, id string) func() bool {
		return func() bool {
			_, has := session.takenComments()[id]
			return has
		}
	}

	t.Run("the holder's connection drops", func(t *testing.T) {
		role := "drop-" + name
		holder := newTestSession(t, rig, "ses_"+name+"_dropping", contracts.LegacyAgentSubject("ses_"+name+"_dropping"))
		rig.registerHolder(t, role, holder.id)
		key := routedIssue(t, role)
		first := writeComment(t, key, "Event N.")
		waitUntil(t, outboxDeliveryWithin, "the holder taking event N", takes(holder, first))
		if err := holder.reconnect(); err != nil {
			t.Fatalf("reconnect the holder: %v", err)
		}
		second := writeComment(t, key, "Event N+1.")
		waitUntil(t, outboxDeliveryWithin, "the holder taking event N+1", takes(holder, second))
		holder.requireTakenOnce(t, []string{first, second})
		holder.requireInOrder(t)
		requireCommentsPublished(t, pair, holder, first, second)
	})

	t.Run("the role moves to another session", func(t *testing.T) {
		role := "move-" + name
		leaving := newTestSession(t, rig, "ses_"+name+"_leaving", contracts.LegacyAgentSubject("ses_"+name+"_leaving"))
		arriving := newTestSession(t, rig, "ses_"+name+"_arriving", contracts.LegacyAgentSubject("ses_"+name+"_arriving"))
		rig.registerHolder(t, role, leaving.id)
		rig.registerSession(t, arriving.id)
		key := routedIssue(t, role)
		first := writeComment(t, key, "Event N.")
		waitUntil(t, outboxDeliveryWithin, "the holder taking event N", takes(leaving, first))
		if err := rig.claimRole(role, arriving.id); err != nil {
			t.Fatalf("move the role: %v", err)
		}
		second := writeComment(t, key, "Event N+1.")
		waitUntil(t, outboxDeliveryWithin, "the new holder taking event N+1", takes(arriving, second))
		if _, took := leaving.takenComments()[second]; took {
			t.Errorf("the session the role moved from took comment %s, written after the move", second)
		}
		requireCommentsPublished(t, pair, leaving, first)
		requireCommentsPublished(t, pair, arriving, second)
	})

	t.Run("the role moves while a forward of it is unacknowledged", func(t *testing.T) {
		role := "unacknowledged-" + name
		leaving := newTestSession(t, rig, "ses_"+name+"_stranded", contracts.LegacyAgentSubject("ses_"+name+"_stranded"))
		arriving := newTestSession(t, rig, "ses_"+name+"_taking", contracts.LegacyAgentSubject("ses_"+name+"_taking"))
		rig.registerHolder(t, role, leaving.id)
		rig.registerSession(t, arriving.id)
		key := routedIssue(t, role)
		js, err := rig.conn.JetStream()
		if err != nil {
			t.Fatalf("JetStream context: %v", err)
		}
		head := streamHead(t, js)
		capturing := narrowAgentCapture(t, js, arriving.id)
		first := writeComment(t, key, "Event N.")
		waitUntil(t, outboxDeliveryWithin, "the holder being handed the forward", takes(leaving, first))
		forwarded := leaving.takenComments()[first]
		row, event := forwarded.eventRow(t), forwarded.event
		waitUntil(t, outboxDeliveryWithin, "the forward the stream did not acknowledge being counted against the event", func() bool {
			var attempts int
			var failure *string
			var published *time.Time
			if err := pair.database.Pool.QueryRow(context.Background(),
				`select attempt_count, publish_error, published_at from events where id = $1`, row).Scan(&attempts, &failure, &published); err != nil {
				t.Fatalf("read event %s: %v", event, err)
			}
			if published != nil {
				t.Fatalf("event %s was published though the stream stored no forward of it", event)
			}
			return attempts > 0 && failure != nil && strings.Contains(*failure, bus.ErrNotAcknowledged.Error())
		})

		if err := rig.claimRole(role, arriving.id); err != nil {
			t.Fatalf("move the role: %v", err)
		}

		waitUntil(t, outboxDeliveryWithin, "the new holder taking the event", takes(arriving, first))
		capturing()
		requireCommentsPublished(t, pair, arriving, first)
		if frames := framesOfComment(arriving, first); frames != 1 {
			t.Errorf("the session the role moved to was handed the event %d times, want the one forward that was made once it held the role", frames)
		}
		if copies := storedCopiesOf(t, js, head, contracts.LegacyAgentSubject(arriving.id), event); copies != 1 {
			t.Errorf("the stream holds %d copies of event %s on %s, want the one the new holder's consumer delivers",
				copies, event, contracts.LegacyAgentSubject(arriving.id))
		}
		if copies := storedCopiesOf(t, js, head, contracts.LegacyAgentSubject(leaving.id), event); copies != 0 {
			t.Errorf("the stream holds %d copies of event %s on %s, want none: the session the role left is delivered what its consumer holds, and nothing of this event is its to read",
				copies, event, contracts.LegacyAgentSubject(leaving.id))
		}
	})
}

func requireCommentsPublished(t *testing.T, pair *dispatchPair, holder *testSession, ids ...string) {
	t.Helper()
	taken := holder.takenComments()
	for _, id := range ids {
		frame, ok := taken[id]
		if !ok {
			t.Fatalf("the holder never took comment %s", id)
		}
		row := frame.eventRow(t)
		waitUntil(t, outboxDeliveryWithin, fmt.Sprintf("event %s being marked published", frame.event), func() bool {
			var published *time.Time
			if err := pair.database.Pool.QueryRow(context.Background(),
				`select published_at from events where id = $1`, row).Scan(&published); err != nil {
				t.Fatalf("read event %s's published_at: %v", frame.event, err)
			}
			return published != nil
		})
	}
	pair.requireRunning(t)
}

func narrowAgentCapture(t *testing.T, js natsgo.JetStreamContext, holders ...string) func() {
	t.Helper()
	info, err := js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read the notification stream: %v", err)
	}
	narrowed := slices.DeleteFunc(slices.Clone(info.Config.Subjects), func(subject string) bool {
		return subject == contracts.AgentTopicPrefix+">"
	})
	for _, holder := range holders {
		narrowed = append(narrowed, contracts.LegacyAgentSubject(holder))
	}
	before := bustest.SetStreamSubjects(t, js, narrowed)
	restore := sync.OnceFunc(func() { bustest.SetStreamSubjects(t, js, before.Subjects) })
	t.Cleanup(restore)
	return restore
}

func framesOfComment(session *testSession, id string) int {
	frames := 0
	for _, frame := range session.allFrames() {
		if frame.commentID == id {
			frames++
		}
	}
	return frames
}

func storedCopiesOf(t *testing.T, js natsgo.JetStreamContext, head uint64, subject, event string) int {
	t.Helper()
	copies := 0
	for _, message := range readStreamMessagesFrom(t, js, head) {
		if message.subject == subject && message.item.EventID == event {
			copies++
		}
	}
	return copies
}

type githubFake struct {
	server  *httptest.Server
	release chan struct{}
	once    sync.Once

	mu     sync.Mutex
	listed int
}

func startGitHubFake(t *testing.T) *githubFake {
	t.Helper()
	fake := &githubFake{release: make(chan struct{})}
	fake.server = githubtest.Serve(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/hook/deliveries") {
			fake.countDeliveryListing()
			fake.holdFirstDeliveryListing(r.Context())
		}
		status, body := githubFakeAnswer(r)
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}})
	t.Cleanup(fake.Release)
	return fake
}

const githubFakeInstallation = `{"id":1,"app_slug":"multiprocess","account":{"login":"acme"},` +
	`"permissions":{"actions":"read","pull_requests":"read","contents":"read","metadata":"read"}}`

func githubFakeAnswer(r *http.Request) (int, string) {
	path := r.URL.Path
	switch {
	case strings.HasPrefix(path, "/app/hook/deliveries"):
		return http.StatusOK, "[]"
	case path == "/app/installations":
		return http.StatusOK, "[" + githubFakeInstallation + "]"
	case r.Method == http.MethodPost && strings.HasPrefix(path, "/app/installations/") && strings.HasSuffix(path, "/access_tokens"):
		return http.StatusCreated, fmt.Sprintf(`{"token":"ghs_multiprocess","expires_at":%q}`,
			time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
	case strings.HasPrefix(path, "/repos/") && strings.HasSuffix(path, "/installation"):
		return http.StatusOK, githubFakeInstallation
	case path == "/installation/repositories":
		return http.StatusOK, `{"total_count":1,"repositories":[{"id":1,"name":"deploy","full_name":"acme/deploy","private":true,"owner":{"login":"acme"}}]}`
	case r.Method == http.MethodPost && path == "/graphql":
		return http.StatusOK, `{"data":{"search":{"issueCount":0,"pageInfo":{"hasNextPage":false,"endCursor":""},"nodes":[]}}}`
	case strings.Contains(path, "/actions/workflows/") && strings.HasSuffix(path, "/runs"):
		return http.StatusOK, `{"total_count":0,"workflow_runs":[]}`
	case strings.Contains(path, "/actions/runs/") && strings.HasSuffix(path, "/jobs"):
		return http.StatusOK, `{"total_count":0,"jobs":[]}`
	}
	return http.StatusNotFound, `{"message":"Not Found","documentation_url":"https://docs.github.com/rest"}`
}

func (f *githubFake) holdFirstDeliveryListing(ctx context.Context) {
	select {
	case <-f.release:
		return
	default:
	}
	select {
	case <-f.release:
	case <-ctx.Done():
	case <-time.After(githubHoldCap):
	}
}

func (f *githubFake) countDeliveryListing() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.listed++
}

func (f *githubFake) deliveryListings() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.listed
}

const githubHoldCap = 10 * time.Second

// Release lets every held listing answer.
func (f *githubFake) Release() { f.once.Do(func() { close(f.release) }) }

// URL is the origin DISPATCH_GITHUB_API_BASE names.
func (f *githubFake) URL() string { return f.server.URL }

// Each delivery durable is delivered from by one process: the one holding its hold. With two
// processes reading one NATS, exactly one of them binds each durable and the other stands by - an
// ordinary state, logged at INFO and never as a failure - polling every two seconds, so the work
// resumes within seconds of the holder's hold lapsing when it dies, rather than waiting for a
// deploy.
//
// What the row reads is the binding itself, from the two servers: NATS has the durable
// push-bound, exactly one client connection of the server's own connection listing subscribes to
// its deliver subject, and the durable's hold -- one name every process of every build takes
// (delivery.intakeHoldName) -- is live and records that subject. It then watches all of that
// stand still for longer than the standby's bind interval several times over
// (requireOneBinderThroughout), so the standby's own polls for the durable fall inside the
// window, and the standby binds nothing in it. A second process delivering from the durable
// would be a second subscriber, or a deliver subject that changed under the samples, since a
// take-over subscribes to a fresh deliver subject of its own (delivery.heldDurable.takeOver).
//
// The standby's standing-by line says nothing here and is not waited for. It is written on the
// standby's own poll of a durable it will not take, so it can come long after the durable is one
// process's, or not at all while the hold does its work: waiting for it failed 13 of 1,066
// dispatch-multiprocess job attempts on main (INFRA-1568). A pair holding a hold each would
// write it too -- each process reads the other's binding as a previous build's and stands by for
// it (delivery.heldDurable.boundElsewhere) -- so the line tells a shared hold from no hold at
// all no better than it tells a healthy pair from a slow one. The holds themselves do:
// requireOneHoldPerDurable reads which names the intakes hold.
//
// The delivery reconcile reads GitHub from whichever process takes its lease. Its first pass is
// jittered over its first five minutes, so without a knob it lands inside this row's window
// only now and then; DISPATCH_TEST_RECONCILE_AT_START runs it as each process starts, so every
// run of this row meets it, and neither process may log a delivery error for it. Each intake's
// try to take its durable ends at the test's own give-up (takeTriesEndAtTheGiveUp), since this row
// reads how the intakes bind and stand by, not that try's own bounds.
//
// Every failure prints both processes' whole output (pair.buffers), so the state that failed is
// in the job that failed.
func TestOneProcessBindsEachDeliveryDurableAndTheOtherStandsBy(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	pair := newPair(t)
	seedDeliverySettings(t, pair.database)
	fake := startGitHubFake(t)
	fake.Release()
	env := githubAppEnv(t, fake.URL())
	env["DISPATCH_TEST_RECONCILE_AT_START"] = "1"
	takeTriesEndAtTheGiveUp(t, env)
	pair.start(t, env)

	conn := testnats.Connect(t, pair.nats)
	js, err := conn.JetStream()
	if err != nil {
		t.Fatalf("JetStream context: %v", err)
	}

	holders := map[string]*dispatchProcess{}
	bindings := map[string]durableBinding{}
	for _, durable := range deliveryDurables {
		binding, holder := waitForDurableBinder(t, pair, js, durable, 60*time.Second)
		holders[durable], bindings[durable] = holder, binding
		t.Logf("%s delivers from %s: %s", pair.name(holder), durable, binding)

		for _, process := range []*dispatchProcess{pair.a, pair.b} {
			if errorLines := deliveryOutcomeFor(process, durable).errors; len(errorLines) > 0 {
				t.Errorf("%s logged a delivery error for %s; binding the durable and standing by for it are both ordinary:\n%s\n%s",
					pair.name(process), durable, strings.Join(errorLines, "\n"), pair.buffers())
			}
		}
	}
	requireOneBinderThroughout(t, pair, js, bindings, holders)

	waitForLease(t, pair, leaseRan, "delivery-reconcile", 60*time.Second)
	for _, process := range []*dispatchProcess{pair.a, pair.b} {
		if errorLines := process.logLines(logLineStarting("dispatch delivery:").at("ERROR")); len(errorLines) > 0 {
			t.Errorf("%s logged a delivery error while the reconcile read GitHub:\n%s",
				pair.name(process), rawLines(errorLines))
		}
	}

	dying := holders["delivery-events"]
	survivor := pair.other(dying)
	dying.kill(t)
	handedOver := time.Now()
	for _, durable := range deliveryDurables {
		if holders[durable] == dying {
			expireDeliveryFixtureHold(t, pair.database, bindings[durable].hold)
		}
	}
	for _, durable := range deliveryDurables {
		if holders[durable] != dying {
			continue
		}
		survivor.waitForLog(t, frozenHolderTakeOverWithin, logLine("dispatch delivery: NATS consumer bound", "name", durable))
		if binding := readDurableBinding(t, pair, js, durable); !binding.bound() || binding.subject == bindings[durable].subject {
			t.Errorf("%s logged a bind of %s after %s died, and NATS has it %s, want it delivering to a fresh subject of the survivor's under a live hold recording that subject, and not the dead holder's %s.\n%s",
				pair.name(survivor), durable, pair.name(dying), binding, bindings[durable].subject, pair.buffers())
		}
	}
	t.Logf("the standby bound the dead holder's durables %v after it died", time.Since(handedOver))
}

// A process starts its delivery intakes before it joins the registry of live server processes, so
// a process that waits for admission (processes.Register: a live peer refuses its signing keys)
// can already deliver from both durables. A deploy that stops it in that wait stops its intakes
// too: each hold is deleted rather than left to expire. The standby then takes over both durables.
// The peer that refuses admission has no GitHub App, so its intakes take nothing.
// The delivery package tests the standby's first poll separately, using a clock it controls.
func TestAProcessStoppedWhileWaitingForAdmissionReleasesItsDurables(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 3)
	pair := newPair(t)
	seedDeliverySettings(t, pair.database)
	fake := startGitHubFake(t)
	fake.Release()
	app := githubAppEnv(t, fake.URL())
	binary := cmdtest.Build(t, "envoy-dispatch", serverTag)
	peer := startDispatchProcessWith(t, pair.databaseURL(t), dispatchOptions{NATSURL: pair.nats, SkipProvision: true, SigningKey: multiprocessSigningKey, Binary: binary})
	peer.waitHealthy(t)

	waiting := startDispatchProcessWith(t, pair.databaseURL(t), dispatchOptions{NATSURL: pair.nats, SkipProvision: true, SigningKey: "a-key-the-peer-does-not-share", Env: app, Binary: binary})
	waiting.waitForLog(t, 30*time.Second, registryRefusalLine)
	for _, durable := range deliveryDurables {
		waiting.waitForLog(t, 10*time.Second, logLine("dispatch delivery: NATS consumer bound", "name", durable))
	}
	standby := startDispatchProcessWith(t, pair.databaseURL(t), dispatchOptions{NATSURL: pair.nats, SkipProvision: true, SigningKey: multiprocessSigningKey, Env: app, Binary: binary})
	for _, durable := range deliveryDurables {
		standby.waitForLog(t, 10*time.Second, logLine("dispatch delivery: NATS consumer held by another process; standing by", "name", durable))
	}

	standby.signal(t, syscall.SIGSTOP)
	resumed := false
	defer func() {
		if !resumed {
			_ = standby.Cmd.Process.Signal(syscall.SIGCONT)
		}
	}()
	waitFrozen(t, standby, 10*time.Second)

	conn := testnats.Connect(t, pair.nats)
	js, err := conn.JetStream()
	if err != nil {
		t.Fatalf("JetStream context: %v", err)
	}
	subjects := map[string]string{}
	for _, durable := range deliveryDurables {
		binding := readDurableBinding(t, pair, js, durable)
		if !binding.bound() {
			t.Fatalf("%s does not have a live hold and binding before the stop: %s", durable, binding)
		}
		subjects[durable] = binding.subject
	}
	if waiting.logged(logLine(listeningMessage)) {
		t.Fatalf("the process refused admission serves; the row needs it still waiting:\n%s", waiting.Output.String())
	}
	select {
	case <-waiting.Exited:
		t.Fatalf("the process refused admission %s before the row stopped it, having outlasted the %v its admission wait is given:\n%s",
			waiting.Cmd.ProcessState, processes.LiveWindow+processes.HeartbeatInterval, waiting.Output.String())
	default:
	}

	waiting.Terminate(t)
	waiting.WaitExit(t, "SIGTERM")
	stopped := time.Now()
	if code := waiting.Cmd.ProcessState.ExitCode(); code != 0 {
		t.Fatalf("a process stopped while waiting for admission exited %d, want 0:\n%s", code, waiting.Output.String())
	}
	for _, durable := range deliveryDurables {
		if hold := readDurableHold(t, pair.database, durable); hold.found {
			t.Fatalf("the stopped process left its hold of %s in place: %s", durable, hold)
		}
	}
	standby.signal(t, syscall.SIGCONT)
	resumed = true
	for _, durable := range deliveryDurables {
		standby.awaitLog(t, logLine("dispatch delivery: NATS consumer bound", "name", durable))
		if binding := readDurableBinding(t, pair, js, durable); !binding.bound() || binding.subject == subjects[durable] {
			t.Errorf("the standby logged a bind for %s, but NATS and PostgreSQL report %s; want a live binding on a fresh subject, not %s",
				durable, binding, subjects[durable])
		}
	}
	t.Logf("the standby bound both durables %v after the stop", time.Since(stopped))
}

const frozenHolderTakeOverWithin = 15*time.Second + 2*time.Second + 8*time.Second

const frozenHolderResumedWindow = 3 * delivery.ShortTestIntakeRenewal

const frozenHolderLossReportWithin = 15 * time.Second

const frozenHolderHandledWithin = 60 * time.Second

// A process frozen with its NATS connection still open -- a long garbage collection pause, a
// host that stops scheduling it, a pod whose node has stopped -- keeps every subscription it had
// and renews nothing. It is the production case the durable's hold is there for that no
// connection says anything about: the server still holds the frozen process's subscription, so
// nothing NATS knows tells the other process it may deliver, and only the hold lapsing on the
// database's clock does.
//
// The standby takes the durable over within frozenHolderTakeOverWithin, and the row reads that
// from the two servers as the one-binder row does (durableBinding.bound): the durable delivers
// to a fresh subject, exactly one client connection subscribes there, and the durable's one
// hold is live, under a holder that is not the frozen process's intake, recording that subject.
// That one subscriber is the standby's: the take-over mints the subject while the other process
// is frozen (delivery.heldDurable.takeOver), so no connection of the frozen process ever heard
// of it, and the standby is the process that logged the bind.
//
// What the freeze then shows, and a kill cannot, is the resumed process: it comes back with its
// connection, its subscription and its own hold still in hand, and must do nothing with any of
// them. GitHub-shaped messages are published in four rounds -- before the freeze, while the
// holder is frozen, once the standby has taken over, and across frozenHolderResumedWindow after
// the resume -- and the row requires that the frozen process handled the first round and
// nothing from the freeze on, that every message was handled exactly once across the two
// processes (each process calls a GitHub of its own, so every handling is recorded with the
// process that made it: mergedPullRequestFake), that the resumed process logged no bind of
// either durable after it was frozen, that the deliver subject it had bound is left with no
// subscriber, that both durables still deliver as the take-over left them, and that the events
// durable ends with nothing pending, nothing unacknowledged and its ack floor at what it
// delivered.
func TestAFrozenHolderIsTakenOverAndHandlesNothingOnceResumed(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	pair := newPair(t)
	seedMergedPullRequestSettings(t, pair.database)
	fake := newMergedPullRequestFake()
	envFor := func(process string) map[string]string {
		env := githubAppEnv(t, fake.serve(t, process))
		env["DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL"] = (10 * time.Second).String()
		env["DISPATCH_TEST_DELIVERY_SHORT_HOLDS"] = "1"
		return env
	}
	pair.startEach(t, envFor("A"), envFor("B"))

	conn := testnats.Connect(t, pair.nats)
	js, err := conn.JetStream()
	if err != nil {
		t.Fatalf("JetStream context: %v", err)
	}

	holders := map[string]*dispatchProcess{}
	bindings := map[string]durableBinding{}
	for _, durable := range deliveryDurables {
		binding, holder := waitForDurableBinder(t, pair, js, durable, 60*time.Second)
		holders[durable], bindings[durable] = holder, binding
		t.Logf("%s delivers from %s: %s", pair.name(holder), durable, binding)
	}
	requireOneHoldPerDurable(t, pair)

	frozen := holders[bus.DispatchDeliveryDurable]
	standby := pair.other(frozen)
	run := strings.ToLower(uniqueProjectKey(t, ""))
	before := publishMergedPullRequests(t, js, run, 1, 2, 0)
	waitForHandled(t, pair, fake, before, frozenHolderHandledWithin)
	requireHandledBy(t, pair, fake, before, frozen, "before the freeze")
	waitForDurableDrained(t, pair.buffers, js, bus.DispatchDeliveryDurable, "before the freeze", 30*time.Second)
	reconciledBefore := countLease(pair.a, leaseRan, "delivery-reconcile") + countLease(pair.b, leaseRan, "delivery-reconcile")

	boundBeforeFreeze, standbyBoundBeforeFreeze := map[string]int{}, map[string]int{}
	subjectsBeforeFreeze := map[string]string{}
	for _, durable := range deliveryDurables {
		boundBeforeFreeze[durable] = len(deliveryOutcomeFor(frozen, durable).bound)
		standbyBoundBeforeFreeze[durable] = len(deliveryOutcomeFor(standby, durable).bound)
		if holders[durable] == frozen {
			subjectsBeforeFreeze[durable] = bindings[durable].subject
		}
	}
	frozenAt := frozen.signal(t, syscall.SIGSTOP)
	resumed := false
	t.Cleanup(func() {
		if !resumed {
			_ = frozen.Cmd.Process.Signal(syscall.SIGCONT)
		}
	})
	waitFrozen(t, frozen, 10*time.Second)

	whileFrozen := publishMergedPullRequests(t, js, run, 3, 3, 0)
	durable := bus.DispatchDeliveryDurable
	waitUntil(t, frozenHolderTakeOverWithin-time.Since(frozenAt), "the frozen holder's deliveries to be pending", func() bool {
		info, err := js.ConsumerInfo(bus.Stream, durable, natsgo.Context(testwait.Context(t)))
		return err == nil && info.Config.DeliverSubject == bindings[durable].subject && info.NumAckPending >= len(whileFrozen)
	})
	for _, durable := range deliveryDurables {
		if holders[durable] != frozen {
			continue
		}
		bindings[durable] = waitForTakeOver(t, pair, js, durable, bindings[durable], standby,
			standbyBoundBeforeFreeze[durable], frozenHolderTakeOverWithin-time.Since(frozenAt))
		t.Logf("%s took %s over %v after %s was frozen: %s", pair.name(standby), durable,
			time.Since(frozenAt).Round(time.Millisecond), pair.name(frozen), bindings[durable])
	}
	requireOneHoldPerDurable(t, pair)
	waitForHandled(t, pair, fake, whileFrozen, frozenHolderHandledWithin)
	afterTakeOver := publishMergedPullRequests(t, js, run, 6, 3, 0)
	waitForHandled(t, pair, fake, afterTakeOver, frozenHolderHandledWithin)
	requireHandledBy(t, pair, fake, slices.Concat(whileFrozen, afterTakeOver), standby, "while the holder was frozen")

	resumedAt := frozen.signal(t, syscall.SIGCONT)
	resumed = true
	frozen.waitForLog(t, frozenHolderLossReportWithin,
		logLine("dispatch delivery: the intake's hold is lost; it stops delivering", "name", bus.DispatchDeliveryDurable))
	t.Logf("the resumed process reported its hold of %s lost %v after it resumed", bus.DispatchDeliveryDurable,
		time.Since(resumedAt).Round(time.Millisecond))
	afterResume := publishMergedPullRequests(t, js, run, 9, 6, frozenHolderResumedWindow/6)
	waitForHandled(t, pair, fake, afterResume, frozenHolderHandledWithin)
	requireHandledBy(t, pair, fake, afterResume, standby, "after the frozen process resumed")
	waitUntil(t, 30*time.Second, "a delivery reconcile pass with the row's pull requests stored", func() bool {
		return countLease(pair.a, leaseRan, "delivery-reconcile")+countLease(pair.b, leaseRan, "delivery-reconcile") > reconciledBefore
	})

	published := slices.Concat(before, whileFrozen, afterTakeOver, afterResume)
	handled := fake.handled()
	for _, number := range published {
		if handlings := handled[number]; len(handlings) != 1 {
			t.Errorf("pull request %d was handled %d times (%v), want exactly once across the two processes: every message the standby took over is one the frozen process never handled, and the standby handles each once.\n%s",
				number, len(handlings), handlings, pair.buffers())
		}
	}
	for number, handlings := range handled {
		for _, handling := range handlings {
			if handling.process == pair.name(frozen) && !handling.at.Before(frozenAt) {
				t.Errorf("the frozen process handled pull request %d at %s, %v after it was frozen and %v after it resumed, holding no hold of %s by then.\n%s",
					number, handling.at.Format("15:04:05.000"), handling.at.Sub(frozenAt).Round(time.Millisecond),
					handling.at.Sub(resumedAt).Round(time.Millisecond), bus.DispatchDeliveryDurable, pair.buffers())
			}
		}
	}
	for _, durable := range deliveryDurables {
		if bound := deliveryOutcomeFor(frozen, durable).bound; len(bound) > boundBeforeFreeze[durable] {
			t.Errorf("the resumed process logged a bind of %s it had not logged before it was frozen, when the durable is the other process's under its hold:\n%s\n%s",
				durable, strings.Join(bound[boundBeforeFreeze[durable]:], "\n"), pair.buffers())
		}
		if subject, held := subjectsBeforeFreeze[durable]; held {
			if subscribers := natsSubscribers(t, pair.natsServer, subject); len(subscribers) > 0 {
				t.Errorf("the deliver subject %s the frozen process had %s bound to is still subscribed by [%s] %v after it resumed; an intake that finds its hold lost drains its subscription (delivery.heldDurable.StopDelivering).\n%s",
					subject, durable, strings.Join(subscribers, ", "), time.Since(resumedAt).Round(time.Millisecond), pair.buffers())
			}
		}
	}
	for _, durable := range deliveryDurables {
		if binding := readDurableBinding(t, pair, js, durable); !binding.bound() || binding.String() != bindings[durable].String() {
			t.Errorf("%s was %s once the take-over had settled and is %s now the frozen process has resumed, %v after it did: a process that resumed holding nothing takes no durable over.\n%s",
				durable, bindings[durable], binding, time.Since(resumedAt).Round(time.Millisecond), pair.buffers())
		}
	}
	waitForDurableDrained(t, pair.buffers, js, bus.DispatchDeliveryDurable, "once every published pull request was handled", 30*time.Second)
	requireOneHoldPerDurable(t, pair)
	pair.requireRunning(t)
}

func waitFrozen(t *testing.T, p *dispatchProcess, within time.Duration) {
	t.Helper()
	threads := fmt.Sprintf("/proc/%d/task/*/stat", p.Cmd.Process.Pid)
	waitUntil(t, within, "every thread of the frozen process to be stopped", func() bool {
		tasks, err := filepath.Glob(threads)
		if err != nil || len(tasks) == 0 {
			return false
		}
		for _, task := range tasks {
			stat, err := os.ReadFile(task)
			if err != nil {
				return false
			}
			name := bytes.LastIndexByte(stat, ')')
			if name < 0 || name+2 >= len(stat) || stat[name+2] != 'T' {
				return false
			}
		}
		return true
	})
}

const mergedPullRequestAuthor = "octocat"

func seedMergedPullRequestSettings(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := delivery.PutSettings(context.Background(), database.Pool, delivery.DeliverySettings{
		DeployRepo:           "acme/deploy",
		DeployWorkflowPath:   ".github/workflows/deploy.yaml",
		PRChecksWorkflowPath: ".github/workflows/pr.yaml",
		ProductionJobNames:   []string{"production"},
		PopulationAuthors:    []string{mergedPullRequestAuthor},
	}, model.Actor{Kind: "user", ID: dispatchTestLogin}); err != nil {
		t.Fatalf("seed the delivery settings: %v", err)
	}
}

type mergedPullRequestFake struct {
	mu   sync.Mutex
	done map[int][]pullRequestHandling
}

type pullRequestHandling struct {
	process string
	at      time.Time
}

func (h pullRequestHandling) String() string { return h.process + " at " + h.at.Format("15:04:05.000") }

func newMergedPullRequestFake() *mergedPullRequestFake {
	return &mergedPullRequestFake{done: map[int][]pullRequestHandling{}}
}

func (f *mergedPullRequestFake) serve(t *testing.T, process string) string {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}/pulls/{number}", func(w http.ResponseWriter, r *http.Request) {
		number, err := strconv.Atoi(r.PathValue("number"))
		if err != nil {
			http.NotFound(w, r)
			return
		}
		f.mu.Lock()
		f.done[number] = append(f.done[number], pullRequestHandling{process: process, at: time.Now()})
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"number":%d,"title":"A merged pull request","html_url":"https://github.com/acme/deploy/pull/%d",`+
			`"user":{"login":%q},"labels":[{"name":"non-task"}],"state":"closed","merged":true,`+
			`"created_at":"2026-10-26T00:00:00Z","merged_at":"2026-10-27T00:00:00Z","merge_commit_sha":"%040d",`+
			`"additions":1,"deletions":1,"head":{"ref":"a-branch","sha":"%040d","repo":{"full_name":"acme/deploy"}},`+
			`"base":{"ref":"main"}}`, number, number, mergedPullRequestAuthor, number, number)
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/pulls/{number}/commits", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `[{"sha":"0000000000000000000000000000000000000001",`+
			`"commit":{"message":"A change.","author":{"date":"2026-10-26T00:00:00Z"},"committer":{"date":"2026-10-26T00:00:00Z"}}}]`)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		status, body := githubFakeAnswer(r)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server.URL
}

func (f *mergedPullRequestFake) handled() map[int][]pullRequestHandling {
	f.mu.Lock()
	defer f.mu.Unlock()
	done := make(map[int][]pullRequestHandling, len(f.done))
	for number, handlings := range f.done {
		done[number] = slices.Clone(handlings)
	}
	return done
}

func publishMergedPullRequests(t *testing.T, js natsgo.JetStreamContext, run string, first, count int, every time.Duration) []int {
	t.Helper()
	numbers := make([]int, 0, count)
	acknowledged := natsgo.Context(testwait.Context(t))
	for index := range count {
		if index > 0 && every > 0 {
			time.Sleep(every)
		}
		number := first + index
		id := fmt.Sprintf("frozen-holder-%s-%d", run, number)
		payload, err := json.Marshal(map[string]string{
			"kind": "pr", "action": "closed", "merged": "true",
			"repo": "acme/deploy", "number": strconv.Itoa(number), "author": mergedPullRequestAuthor,
			"title": "A merged pull request", "url": fmt.Sprintf("https://github.com/acme/deploy/pull/%d", number),
			"head_repo": "acme/deploy", "head_ref": "a-branch", "head_sha": fmt.Sprintf("%040d", number),
			"base_ref": "main", "merge_commit_sha": fmt.Sprintf("%040d", number),
			"updated_at": time.Now().UTC().Format(time.RFC3339),
		})
		if err != nil {
			t.Fatalf("encode the payload of pull request %d: %v", number, err)
		}
		envelope := contracts.Envelope{
			EventID:       id,
			Source:        "github",
			SourceEventID: id,
			Topic:         contracts.GithubResourceSubject("acme", "deploy", "pr", strconv.Itoa(number)),
			DedupeKey:     id,
			IssuedAt:      time.Now().Unix(),
			Payload:       string(payload),
			TraceID:       id,
		}
		data, err := json.Marshal(envelope)
		if err != nil {
			t.Fatalf("encode the envelope of pull request %d: %v", number, err)
		}
		if _, err := js.Publish(envelope.Topic, data, natsgo.MsgId(id), acknowledged); err != nil {
			t.Fatalf("publish %s: %v", envelope.Topic, err)
		}
		numbers = append(numbers, number)
	}
	return numbers
}

func waitForHandled(t *testing.T, pair *dispatchPair, fake *mergedPullRequestFake, numbers []int, within time.Duration) {
	t.Helper()
	deadline := time.Now().Add(within)
	for {
		handled := fake.handled()
		var missing []int
		for _, number := range numbers {
			if len(handled[number]) == 0 {
				missing = append(missing, number)
			}
		}
		if len(missing) == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("pull requests %v of %v were not handled within %v: the process holding %s's hold delivers them, and no other does.\n%s",
				missing, numbers, within, bus.DispatchDeliveryDurable, pair.buffers())
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func requireHandledBy(t *testing.T, pair *dispatchPair, fake *mergedPullRequestFake, numbers []int, process *dispatchProcess, when string) {
	t.Helper()
	handled := fake.handled()
	want := pair.name(process)
	for _, number := range numbers {
		handlings := handled[number]
		if len(handlings) == 0 {
			t.Errorf("pull request %d, published %s, was handled by neither process.\n%s", number, when, pair.buffers())
			continue
		}
		for _, handling := range handlings {
			if handling.process != want {
				t.Errorf("pull request %d, published %s, was handled by %s, want %s, the process delivering from %s then.\n%s",
					number, when, handling, want, bus.DispatchDeliveryDurable, pair.buffers())
			}
		}
	}
}

func waitForTakeOver(t *testing.T, pair *dispatchPair, js natsgo.JetStreamContext, durable string,
	before durableBinding, standby *dispatchProcess, bound int, within time.Duration,
) durableBinding {
	t.Helper()
	deadline := time.Now().Add(within)
	for {
		binding := readDurableBinding(t, pair, js, durable)
		took := binding.bound() && binding.subject != before.subject && binding.hold.holder != before.hold.holder
		if took && len(deliveryOutcomeFor(standby, durable).bound) > bound {
			return binding
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s did not take %s over within %v of the holder being frozen: NATS has it %s, where it was %s, and %s has logged %d binds of it against the %d it had logged by the freeze. A frozen holder renews its hold no more, so the hold lapses within delivery.intakeHoldTTL and the standby's next poll of it takes the durable over.\n%s",
				pair.name(standby), durable, within, binding, before, pair.name(standby),
				len(deliveryOutcomeFor(standby, durable).bound), bound, pair.buffers())
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// A process whose NATS connection drops while it holds delivery-events keeps it, and goes on
// delivering from it once the link is back. What says which process delivers from a durable is
// its hold, and a hold is Postgres's (delivery.intakeHoldName): a cut link takes nothing of it
// away, the holder renews it throughout the outage, and the process standing by polls for a hold
// another process holds live and takes nothing. So a process back from a NATS cut has no second
// subscriber to deliver beside, which is what INFRA-1551 is about: nats.go re-sends a
// subscription inside its own reconnect, and the client binds its registration again on a
// replacement connection, so a durable another process had taken meanwhile would be delivered to
// both, with no bind of its own in any log to say so.
//
// A holder that stops renewing is the case where the durable does move, and there the take-over
// leaves the returned process nothing to deliver from: it recreates the durable on a deliver
// subject minted while that process was away. Two rows hold that already -- in process,
// delivery.TestAHolderCutOffAndRestoredHandlesNothingTheStandbyTookOver, and over two real
// processes, TestAFrozenHolderIsTakenOverAndHandlesNothingOnceResumed.
//
// What two real processes show here, and one cannot, is the fan-out: one pull request merged
// after the link is restored is handled exactly once by the two processes' intakes. A second
// bound subscriber is handed that same envelope and handles it again, which no bind line reports
// and which ConsumerInfo.PushBound -- one bool for one subscriber and for two -- cannot say
// either.
//
// The fake answers the pull request's fetch GitHub's 404, so each handling of the envelope logs
// one WARN ("process event", naming the envelope's subject) and acknowledges the message
// (delivery.Intake.deliver): the 404 is redelivered to nobody, neither process logs a delivery
// error for the durable, which this row requires, as the one-binder row does, and the row counts
// those WARN lines across the two processes (intakeHandlings). Each intake's try to take its
// durable ends at the test's own give-up (takeTriesEndAtTheGiveUp), as in the one-binder row.
//
// It counts no GET of the fake. The delivery reconcile runs its pass as each process starts
// (DISPATCH_TEST_RECONCILE_AT_START), long before this row's envelope is published. That pass
// serves the period its start falls in, an epoch-aligned bucket of
// duty.LeasePeriod(ReconcileInterval), four and a half minutes, so the next pass needs a tick due
// past that bucket's end, and each process's first tick comes a uniform draw within
// ReconcileInterval of its own start. Such a pass reads again the pull request whose head row the
// intake has just written, and now and then it lands inside the second the handlings are counted
// in (deliverySecondHandlingWindow): a fetch of the same pull request microseconds after the
// intake's own, which is no handling of the envelope.
func TestAProcessBackFromANATSCutKeepsDeliveryEventsAndDeliversThemOnce(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	durable := bus.DispatchDeliveryDurable
	const (
		owner  = "acme"
		repo   = "widgets"
		number = "7"
		author = "octocat"
	)

	pair := newPair(t)
	seedDeliverySettings(t, pair.database)
	addPopulationAuthor(t, pair.database, author)
	fake := startGitHubFake(t)
	fake.Release()
	env := githubAppEnv(t, fake.URL())
	env["DISPATCH_TEST_RECONCILE_AT_START"] = "1"
	takeTriesEndAtTheGiveUp(t, env)
	pair.start(t, env)

	conn := testnats.Connect(t, pair.nats)
	js, err := conn.JetStream()
	if err != nil {
		t.Fatalf("JetStream context: %v", err)
	}

	binding, holder := waitForDurableBinder(t, pair, js, durable, 60*time.Second)
	standby := pair.other(holder)
	t.Logf("%s delivers from %s (%s) and %s is standing by for it", pair.name(holder), durable, binding, pair.name(standby))
	requireOneHoldPerDurable(t, pair)

	proxy := pair.proxy(holder)
	proxy.Cut()
	cutAt := time.Now()
	var disconnectedAt, lastExpiry time.Time
	renewals := 0
	waitUntil(t, deliveryRenewalWhileCutWithin, "two renewals of the original delivery hold while NATS is down", func() bool {
		hold := readDurableHold(t, pair.database, durable)
		if !hold.found || !hold.live || hold.holder != binding.hold.holder || hold.token != binding.subject {
			t.Fatalf("%s's hold is %s %v into %s's NATS outage, want the same holder and deliver subject %s:\n%s",
				durable, hold, time.Since(cutAt).Round(time.Millisecond), pair.name(holder), binding.subject, pair.buffers())
		}
		if bound := deliveryOutcomeFor(standby, durable).bound; len(bound) > 0 {
			t.Fatalf("%s bound %s %v into the other process's NATS outage, when the hold %s moves under stayed %s's throughout:\n%s\n%s",
				pair.name(standby), durable, time.Since(cutAt).Round(time.Millisecond), durable, pair.name(holder),
				strings.Join(bound, "\n"), pair.buffers())
		}
		if disconnectedAt.IsZero() {
			report, err := holder.readHealthReport()
			if err == nil && report.NATS != nil && !*report.NATS {
				disconnectedAt, lastExpiry = time.Now(), hold.expires
			}
			return false
		}
		if hold.expires.After(lastExpiry) {
			lastExpiry = hold.expires
			renewals++
		}
		return renewals >= 2 && time.Since(disconnectedAt) >= oneBinderWindow
	})
	t.Logf("the original holder renewed %d times while its NATS link was down", renewals)

	proxy.Restore()
	waitUntil(t, 30*time.Second, "the cut process's NATS connection coming back", func() bool {
		report, err := holder.readHealthReport()
		return err == nil && report.NATS != nil && *report.NATS
	})
	backBy := time.Now().Add(30 * time.Second)
	for {
		back := readDurableBinding(t, pair, js, durable)
		if back.bound() && back.subject == binding.subject && back.hold.holder == binding.hold.holder {
			break
		}
		if time.Now().After(backBy) {
			t.Fatalf("%s was %s before the cut and is %s 30s after the link came back, want the same deliver subject, one subscriber on it and the same holder: a NATS outage takes no durable from the process whose hold names it.\n%s",
				durable, binding, back, pair.buffers())
		}
		time.Sleep(oneBinderSampleEvery)
	}
	t.Logf("%s was delivering from %s again %v after the cut", pair.name(holder), durable, time.Since(cutAt).Round(time.Millisecond))
	requireOneHoldPerDurable(t, pair)

	payload, err := json.Marshal(map[string]string{
		"kind": "pr", "action": "closed", "merged": "true",
		"repo": owner + "/" + repo, "number": number, "author": author,
	})
	if err != nil {
		t.Fatalf("encode the merged pull request's payload: %v", err)
	}
	subject := contracts.GithubResourceSubject(owner, repo, "pr", number)
	eventID := "nats-cut-pr-" + number
	envelope, err := json.Marshal(contracts.Envelope{
		EventID: eventID, Source: "github", SourceEventID: eventID, TraceID: eventID,
		Topic: subject, Payload: string(payload), IssuedAt: time.Now().Unix(),
	})
	if err != nil {
		t.Fatalf("encode the merged pull request's envelope: %v", err)
	}
	publishedAt := time.Now()
	if _, err := js.Publish(subject, envelope, natsgo.Context(testwait.Context(t))); err != nil {
		t.Fatalf("publish the merged pull request on %s: %v", subject, err)
	}

	deadline := publishedAt.Add(deliveryEnvelopeHandledWithin)
	for intakeHandlings(pair, subject) == 0 {
		if time.Now().After(deadline) {
			t.Fatalf("the one envelope published on %s after the restore had no failed handling logged by either process's intake within %v: either no process delivered it, or its handling no longer fails at the fake's 404:\n%s",
				subject, deliveryEnvelopeHandledWithin, pair.buffers())
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Logf("the merged pull request's envelope was handled %v after it was published", time.Since(publishedAt).Round(time.Millisecond))
	time.Sleep(deliverySecondHandlingWindow)
	if handlings := intakeHandlings(pair, subject); handlings != 1 {
		t.Errorf("the one envelope published on %s after the restore was handled %d times by the two processes' intakes, and a process standing by for %s handles nothing:\n%s",
			subject, handlings, durable, pair.buffers())
	}

	for _, process := range []*dispatchProcess{pair.a, pair.b} {
		if errorLines := deliveryOutcomeFor(process, durable).errors; len(errorLines) > 0 {
			t.Errorf("%s logged a delivery error for %s; a NATS outage under the holder and a standby polling for a hold another process holds are both ordinary, and so is the fake's 404 for the pull request, which the intake logs at WARN and acknowledges:\n%s\n%s",
				pair.name(process), durable, strings.Join(errorLines, "\n"), pair.buffers())
		}
	}
	pair.requireRunning(t)
}

func takeTriesEndAtTheGiveUp(t *testing.T, env map[string]string) {
	t.Helper()
	env["DISPATCH_TEST_INTAKE_TAKE_DEADLINE"] = clock.DeadlineAt(testwait.GiveUpAt(t)).String()
}

const deliveryRenewalWhileCutWithin = 15*time.Second + 3*2*time.Second

const deliveryEnvelopeHandledWithin = 30 * time.Second

const deliverySecondHandlingWindow = time.Second

func intakeHandlings(pair *dispatchPair, subject string) int {
	handlings := 0
	for _, process := range []*dispatchProcess{pair.a, pair.b} {
		handlings += len(process.logLines(logLine("dispatch delivery: process event", "subject", subject)))
	}
	return handlings
}

func addPopulationAuthor(t *testing.T, database *store.Store, author string) {
	t.Helper()
	settings, err := delivery.GetSettings(context.Background(), database.Pool)
	if err != nil {
		t.Fatalf("read the delivery settings to add %s to the population: %v", author, err)
	}
	settings.PopulationAuthors = append(settings.PopulationAuthors, author)
	if _, err := delivery.PutSettings(context.Background(), database.Pool, settings,
		model.Actor{Kind: "user", ID: dispatchTestLogin}); err != nil {
		t.Fatalf("add %s to the delivery population: %v", author, err)
	}
}

type deliveryOutcome struct {
	bound  []string
	errors []string
}

const oneBinderWindow = 7 * time.Second

const oneBinderSampleEvery = 500 * time.Millisecond

type durableBinding struct {
	exists      bool
	subject     string
	pushBound   bool
	subscribers []string
	hold        durableHold
}

func (b durableBinding) bound() bool {
	return b.exists && b.pushBound && len(b.subscribers) == 1 &&
		b.hold.found && b.hold.live && b.hold.token == b.subject
}

// String is what a sample is reported and compared by: a binding that moved shows as the two
// sentences differing, whichever part of it moved.
func (b durableBinding) String() string {
	if !b.exists {
		return "no consumer of that name on the stream, held by " + b.hold.String()
	}
	return fmt.Sprintf("deliver subject %s (push-bound %t), subscribed by [%s], held by %s",
		b.subject, b.pushBound, strings.Join(b.subscribers, ", "), b.hold)
}

type durableHold struct {
	name    string
	found   bool
	holder  string
	token   string
	live    bool
	expires time.Time
}

func (h durableHold) String() string {
	if !h.found {
		return "nobody: duty_holds holds no row named " + h.name
	}
	return fmt.Sprintf("%s (live %t, token %q)", h.holder, h.live, h.token)
}

func requireOneBinderThroughout(t *testing.T, pair *dispatchPair, js natsgo.JetStreamContext,
	first map[string]durableBinding, holders map[string]*dispatchProcess,
) {
	t.Helper()
	requireOneHoldPerDurable(t, pair)
	started := time.Now()
	for time.Since(started) < oneBinderWindow {
		time.Sleep(oneBinderSampleEvery)
		for _, durable := range deliveryDurables {
			holder := holders[durable]
			binding := readDurableBinding(t, pair, js, durable)
			if !binding.bound() || binding.String() != first[durable].String() {
				t.Errorf("%s was %s and is %s %v later, within the window %s holds it: nothing takes a durable over from the process holding its hold.\n%s",
					durable, first[durable], binding, time.Since(started).Round(time.Millisecond), pair.name(holder), pair.buffers())
				return
			}
			standby := pair.other(holder)
			if bound := deliveryOutcomeFor(standby, durable).bound; len(bound) > 0 {
				t.Errorf("%s bound %s %v after %s was already delivering from it under the durable's hold:\n%s\n%s",
					pair.name(standby), durable, time.Since(started).Round(time.Millisecond), pair.name(holder),
					strings.Join(bound, "\n"), pair.buffers())
				return
			}
		}
	}
}

func requireOneHoldPerDurable(t *testing.T, pair *dispatchPair) {
	t.Helper()
	rows, err := pair.database.Pool.Query(context.Background(),
		`select name from duty_holds where name like 'delivery-intake-%' order by name`)
	if err != nil {
		t.Fatalf("read the intakes' holds: %v", err)
	}
	held, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the intakes' holds: %v", err)
	}
	want := make([]string, 0, len(deliveryDurables)+2)
	for _, durable := range deliveryDurables {
		want = append(want, "delivery-intake-"+durable)
	}
	want = append(want, "delivery-intake-"+bus.DispatchCIDurable, "delivery-intake-"+bus.DispatchLegionStateDurable)
	slices.Sort(want)
	if !slices.Equal(held, want) {
		t.Errorf("the intakes hold %v, want the one hold per durable every process takes, %v:\n%s", held, want, pair.buffers())
	}
}

func readDurableBinding(t *testing.T, pair *dispatchPair, js natsgo.JetStreamContext, durable string) durableBinding {
	t.Helper()
	var binding durableBinding
	info, err := js.ConsumerInfo(bus.Stream, durable)
	switch {
	case errors.Is(err, natsgo.ErrConsumerNotFound):
	case err != nil:
		t.Fatalf("read %s: %v", durable, err)
	default:
		binding.exists, binding.subject, binding.pushBound = true, info.Config.DeliverSubject, info.PushBound
		binding.subscribers = natsSubscribers(t, pair.natsServer, info.Config.DeliverSubject)
	}
	binding.hold = readDurableHold(t, pair.database, durable)
	return binding
}

func natsSubscribers(t *testing.T, server *testnats.Server, subject string) []string {
	t.Helper()
	endpoint := server.MonitorURL() + "/connz?subs=1&limit=4096"
	response, err := (&http.Client{Timeout: 10 * time.Second}).Get(endpoint)
	if err != nil {
		t.Fatalf("GET %s: %v", endpoint, err)
	}
	defer response.Body.Close()
	var listing struct {
		Connections []struct {
			Cid           uint64   `json:"cid"`
			Name          string   `json:"name"`
			Subscriptions []string `json:"subscriptions_list"`
		} `json:"connections"`
	}
	if err := json.NewDecoder(response.Body).Decode(&listing); err != nil {
		t.Fatalf("decode %s: %v", endpoint, err)
	}
	var subscribers []string
	for _, connection := range listing.Connections {
		if slices.Contains(connection.Subscriptions, subject) {
			subscribers = append(subscribers, fmt.Sprintf("%s (cid %d)", connection.Name, connection.Cid))
		}
	}
	return subscribers
}

func readDurableHold(t *testing.T, database *store.Store, durable string) durableHold {
	t.Helper()
	hold := durableHold{name: "delivery-intake-" + durable}
	err := database.Pool.QueryRow(context.Background(),
		`select holder::text, token, expires_at > now(), expires_at from duty_holds where name = $1`,
		hold.name).Scan(&hold.holder, &hold.token, &hold.live, &hold.expires)
	if errors.Is(err, pgx.ErrNoRows) {
		return hold
	}
	if err != nil {
		t.Fatalf("read the hold of %s: %v", durable, err)
	}
	hold.found = true
	return hold
}

func expireDeliveryFixtureHold(t *testing.T, database *store.Store, hold durableHold) {
	t.Helper()
	if _, err := database.Pool.Exec(t.Context(), `update duty_holds set expires_at = now()
		where name = $1 and holder::text = $2 and expires_at > now()`, hold.name, hold.holder); err != nil {
		t.Fatalf("expire the stopped holder's %s: %v", hold.name, err)
	}
}

func deliveryOutcomeFor(process *dispatchProcess, durable string) deliveryOutcome {
	var outcome deliveryOutcome
	for _, line := range process.logLines(logLineStarting("dispatch delivery:", "name", durable)) {
		switch {
		case line.Level == "ERROR":
			outcome.errors = append(outcome.errors, line.Raw)
		case line.Message == "dispatch delivery: NATS consumer bound":
			outcome.bound = append(outcome.bound, line.Raw)
		}
	}
	return outcome
}

func boundBy(pair *dispatchPair, durable string) []*dispatchProcess {
	var bound []*dispatchProcess
	for _, process := range []*dispatchProcess{pair.a, pair.b} {
		if len(deliveryOutcomeFor(process, durable).bound) > 0 {
			bound = append(bound, process)
		}
	}
	return bound
}

func waitForDurableBinder(t *testing.T, pair *dispatchPair, js natsgo.JetStreamContext, durable string, within time.Duration) (durableBinding, *dispatchProcess) {
	t.Helper()
	deadline := time.Now().Add(within)
	for {
		var gone []*dispatchProcess
		for _, process := range []*dispatchProcess{pair.a, pair.b} {
			if hasExited(process) {
				gone = append(gone, process)
			}
		}
		binding := readDurableBinding(t, pair, js, durable)
		bound := boundBy(pair, durable)
		if binding.bound() && len(bound) == 1 {
			return binding, bound[0]
		}
		switch {
		case len(gone) > 0:
			t.Fatalf("%s exited before %s was one process's to deliver from: NATS has it %s, and %s logged a bind of it.\n%s",
				processNames(pair, gone), durable, binding, processNames(pair, bound), pair.buffers())
		case time.Now().After(deadline):
			t.Fatalf("%s was not one process's to deliver from within %v: NATS has it %s, and %s logged a bind of it. A process polls its durables every two seconds, the delivery intake's once its settings cache's first read has answered, and the first of the two to take the durable's hold binds it.\n%s",
				durable, within, binding, processNames(pair, bound), pair.buffers())
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func hasExited(process *dispatchProcess) bool {
	select {
	case <-process.Exited:
		return true
	default:
		return false
	}
}

func processNames(pair *dispatchPair, processes []*dispatchProcess) string {
	if len(processes) == 0 {
		return "neither process"
	}
	names := make([]string, len(processes))
	for i, process := range processes {
		names[i] = pair.name(process)
	}
	return strings.Join(names, " and ")
}

func (p *dispatchPair) buffers() string {
	return fmt.Sprintf("A:\n%s\nB:\n%s", p.a.Output.String(), p.b.Output.String())
}

// A spec tab is open on one process while the other writes the document. The write announces
// itself over Postgres (dispatch_doc_head, with dispatch_doc_changed beside it for older builds)
// and A catches the room it holds up from the stored rows: the editor sees the write in its open
// socket, nobody is disconnected, A closes no room, and the reader that comes next reads the
// current document.
func TestADocumentWriteOnOneProcessReachesTheOpenEditorOnTheOther(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	pair := startPair(t, nil)
	project := uniqueProjectKey(t, "DOC")
	pair.a.createProject(t, project, "Documents")
	_, artifactID := pair.a.createIssueIn(t, project, "Open here, written there", "before")

	editor := pair.a.openEditor(t, artifactID, "before\n")
	wrote := time.Now()
	pair.b.call(t, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/edits",
		`{"ops":[{"op":"replace","find":"before","with":"after"}]}`, http.StatusOK)
	if err := editor.WaitForText(markdown, "after\n", 10*time.Second); err != nil {
		t.Fatalf("the editor on A never saw B's write: %v; %s\nA:\n%s", err, pair.roomCloses(t, artifactID), pair.a.Output.String())
	}
	t.Logf("B's write reached the editor on A %v after it began", time.Since(wrote))
	pair.requireConnected(t, artifactID, "the editor on A", editor, "after B's write")
	pair.requireNoRoomCloses(t, artifactID)
	if text := pair.a.documentText(t, artifactID); text != "after\n" {
		t.Errorf("A serves %q after B's write; want the current document, %q", text, "after\n")
	}
}

func storedHead(t *testing.T, pair *dispatchPair, artifactID string) int64 {
	t.Helper()
	var head int64
	if err := pair.database.Pool.QueryRow(context.Background(),
		`select coalesce(max(version), 0) from doc_updates where artifact_id = $1`, artifactID).Scan(&head); err != nil {
		t.Fatalf("read the stored head of %s: %v", artifactID, err)
	}
	return head
}

// Rendering is not an acknowledgement of a browser update's durable append. A tab the rig takes
// as synced has had its own update stored (markEditor), so a row that opens a tab and marks it
// and then writes on the other process is not racing that tab's own append; this row is what
// says the rig keeps that promise. A transaction of the test's own holds doc_updates, so no
// append of the document can commit: the marker's wait holds, and the append it waits for is the
// one queued on the table lock. Once the lock goes, the wait ends and the marker leaves the
// document the tab opened as it was.
//
// The tab opens on the test goroutine; a sync that changes nothing stores nothing, so the lock
// does not hold it. The marker's wait runs on a goroutine of its own and answers an error rather
// than failing the test, and the row keeps the order the promise needs: the append queued on the
// lock, then a read of the marker's own, begun after that, finding its update unstored while the
// gate stays shut and the wait going on, then the gate let go, then the wait's end. A wait that
// ended on the room's own acknowledgement of the marker, before the append that stores it
// committed, ends while the gate is shut, and fails the row by name.
func TestSyncedEditorWaitsForItsOwnAppend(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	pair := startPair(t, nil)
	project := uniqueProjectKey(t, "SYNC")
	pair.a.createProject(t, project, "Documents")
	_, artifactID := pair.a.createIssueIn(t, project, "Held browser append", "before")
	gate, err := pair.database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = gate.Rollback(context.Background()) })
	if _, err := gate.Exec(context.Background(), `lock table doc_updates in share mode`); err != nil {
		t.Fatal(err)
	}
	editor := pair.openSyncedEditor(t, pair.a, dispatchTestLogin, artifactID, "before\n")
	marked := make(chan error, 1)
	var began atomic.Int64
	go func() { marked <- pair.markEditor(t.Name(), pair.a, dispatchTestLogin, artifactID, editor, &began) }()
	testwait.Until(t, "the marker's append to be waiting on the lock", func() (string, bool) {
		select {
		case err := <-marked:
			t.Fatalf("the marker's wait returned (%v) while its append was held", err)
		default:
		}
		var appends, others int
		if err := pair.database.Pool.QueryRow(context.Background(), `
			select count(*) filter (where application_name = 'dispatch-room-appends'),
			       count(*) filter (where application_name <> 'dispatch-room-appends')
			from pg_stat_activity
			where datname = current_database() and `+lockwaittest.Waiting+` and query like '%insert into doc_updates%'
		`).Scan(&appends, &others); err != nil {
			t.Fatalf("count the waits on doc_updates' lock: %v", err)
		}
		return fmt.Sprintf("%d browser appends and %d other inserts wait on doc_updates' lock", appends, others), appends > 0
	})
	parked := began.Load()
	testwait.Until(t, "the marker to begin its second read since its append was parked", func() (string, bool) {
		select {
		case err := <-marked:
			t.Fatalf("the marker's wait returned (%v) while its append was held", err)
		default:
		}
		since := began.Load() - parked
		return fmt.Sprintf("%d reads begun since the append was parked", since), since >= 2
	})
	select {
	case err := <-marked:
		t.Fatalf("the marker's wait returned (%v) while its append was held", err)
	default:
	}
	if err := gate.Commit(context.Background()); err != nil {
		t.Fatalf("let the gate on doc_updates go: %v", err)
	}
	if err := testwait.Receive(t, "the marker's wait to end once its append was released", marked); err != nil {
		t.Fatal(err)
	}
	if markdown(editor) != "before\n" {
		t.Fatalf("sync marker changed the document to %q", markdown(editor))
	}
}

func (p *dispatchPair) markEditor(test string, process *dispatchProcess, login, artifactID string, editor *docstest.Peer, began *atomic.Int64) error {
	markers := editor.Doc.GetMap("test-sync")
	marker := strconv.FormatUint(uint64(editor.Doc.ClientID()), 10)
	update, err := editor.Send(func(txn *crdt.Transaction) { markers.Set(txn, marker, true) })
	if err != nil {
		return fmt.Errorf("send %s's sync marker: %w", login, err)
	}
	var failed error
	if err := testwait.InHelper(test, login+"'s sync marker to be stored", func() bool {
		began.Add(1)
		var stored bool
		if err := p.database.Pool.QueryRow(context.Background(),
			`select exists(select 1 from doc_updates where artifact_id = $1 and update = $2)`, artifactID, update).Scan(&stored); err != nil {
			failed = fmt.Errorf("read %s's stored sync marker: %w", login, err)
			return true
		}
		if stored {
			return true
		}
		select {
		case <-editor.Ended:
			failed = fmt.Errorf("%s's tab closed before its sync marker was stored:\n%s", login, process.Output.String())
			return true
		default:
			return false
		}
	}); err != nil {
		return err
	}
	return failed
}

const (
	leaseRan     = "dispatch duty: leased pass ran"
	leaseSkipped = "dispatch duty: leased pass skipped"
)

func countLease(p *dispatchProcess, message, lease string) int {
	return len(p.logLines(logLine(message, "lease", lease)))
}

func waitForLease(t *testing.T, pair *dispatchPair, message, lease string, within time.Duration) {
	t.Helper()
	deadline := time.Now().Add(within)
	for countLease(pair.a, message, lease)+countLease(pair.b, message, lease) == 0 {
		if time.Now().After(deadline) {
			t.Fatalf("neither process wrote %s for the %s lease within %v:\nA:\n%s\nB:\n%s",
				message, lease, within, pair.a.Output.String(), pair.b.Output.String())
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func waitForLeaseInEach(t *testing.T, pair *dispatchPair, message, lease string, within time.Duration) {
	t.Helper()
	deadline := time.Now().Add(within)
	for countLease(pair.a, message, lease) == 0 || countLease(pair.b, message, lease) == 0 {
		if time.Now().After(deadline) {
			t.Fatalf("both processes did not each write %s for the %s lease within %v:\nA:\n%s\nB:\n%s",
				message, lease, within, pair.a.Output.String(), pair.b.Output.String())
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func requireLeasedOnce(t *testing.T, pair *dispatchPair, lease string) {
	t.Helper()
	ranA, ranB := countLease(pair.a, leaseRan, lease), countLease(pair.b, leaseRan, lease)
	skippedA, skippedB := countLease(pair.a, leaseSkipped, lease), countLease(pair.b, leaseSkipped, lease)
	t.Logf("%s: A ran %d skipped %d, B ran %d skipped %d", lease, ranA, skippedA, ranB, skippedB)
	if ranA+ranB != 1 {
		t.Errorf("the %s pass ran %d times across the two processes; one process alone would have run it once",
			lease, ranA+ranB)
	}
	if ranA == 1 && skippedB == 0 {
		t.Errorf("A ran the %s pass and B never reported finding the lease held", lease)
	}
	if ranB == 1 && skippedA == 0 {
		t.Errorf("B ran the %s pass and A never reported finding the lease held", lease)
	}
}

func requireLeasedOncePerPeriod(t *testing.T, pair *dispatchPair, lease string) {
	t.Helper()
	passes := map[string][]string{}
	for name, process := range map[string]*dispatchProcess{"A": pair.a, "B": pair.b} {
		for _, line := range process.logLines(logLine(leaseRan, "lease", lease)) {
			period := leasePeriodOf(t, line)
			passes[period] = append(passes[period], name)
		}
	}
	skippedA, skippedB := countLease(pair.a, leaseSkipped, lease), countLease(pair.b, leaseSkipped, lease)
	t.Logf("%s: passes by period %v, A skipped %d, B skipped %d", lease, passes, skippedA, skippedB)
	if len(passes) == 0 {
		t.Errorf("the %s pass never ran across the two processes", lease)
	}
	for period, ran := range passes {
		if len(ran) > 1 {
			t.Errorf("the %s pass ran %d times in the period starting %s, by %v; the lease allows one pass a period",
				lease, len(ran), period, ran)
		}
	}
}

func leasePeriodOf(t *testing.T, line logtest.Line) string {
	t.Helper()
	period, ok := line.Field("period")
	if !ok {
		t.Fatalf("a leased pass line carries no period: %s", line.Raw)
	}
	return period
}

func lockTables(t *testing.T, database *store.Store, mode string, tables ...string) pgx.Tx {
	t.Helper()
	ctx := context.Background()
	gate, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("open the transaction holding %v: %v", tables, err)
	}
	t.Cleanup(func() { _ = gate.Rollback(context.Background()) })
	for _, table := range tables {
		if _, err := gate.Exec(ctx, "lock table "+table+" in "+mode+" mode"); err != nil {
			t.Fatalf("hold %s: %v", table, err)
		}
	}
	return gate
}

func waitForPassBehind(
	t *testing.T, database *store.Store, holder pgx.Tx, fragment string, within time.Duration,
) bool {
	t.Helper()
	ctx := context.Background()
	deadline := time.Now().Add(within)
	for {
		rows, err := database.Pool.Query(ctx, `
			select pid from pg_stat_activity
			where datname = current_database() and pid <> pg_backend_pid() and position($1 in query) > 0
		`, fragment)
		if err != nil {
			t.Fatalf("read the sessions running a statement carrying %q: %v", fragment, err)
		}
		pids, err := pgx.CollectRows(rows, pgx.RowTo[uint32])
		if err != nil {
			t.Fatalf("read the sessions running a statement carrying %q: %v", fragment, err)
		}
		for _, pid := range pids {
			queued, err := storetest.QueuedBehind(ctx, holder, pid)
			if err != nil {
				t.Fatal(err)
			}
			if queued {
				return true
			}
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(10 * time.Millisecond)
	}
}

const (
	referenceExcerptPassStatement = "cross join lateral (select 1 from refs r where r.from_kind = 'artifact' and r.from_id = a.id::text limit 1) mention"
	blockIndexPassStatement       = "select n.artifact_id from document_block_versions n"
)

// Every leased maintenance loop takes a named lease for the length of its pass, so the second
// process's attempt finds it held and skips instead of doing the same work beside it. Each loop
// observed here is held inside its own first statement while the other process's attempt fires -
// by a table lock this test takes, or by the GitHub listing the fake holds - which is the only way
// two processes' passes are made to overlap on purpose rather than by luck.
//
// Five of the fifteen leases are observable here inside a window a test can wait out, and they
// keep different rules once the hold lets go. webhook-redelivery, block-index and
// search-term-stats are timer loops whose first pass is immediate, and what this row holds them
// to is per period: at least one pass across the two processes, and no period served twice.
// document-compaction's first tick is at start too, and it is not held inside its pass: its
// period is the aligned hour, and the same per-period claim holds for it - at least one pass, and
// no hour served twice - provided both first ticks fall in one hour, which
// waitOutABucketBoundary sees to. reference-excerpts is a woken loop
// (docs.RunReferenceExcerptReconciliation) that runs a pass at start and again on the
// pglisten.Hub wake after its first LISTEN: the process that found the lease held retries (every
// two seconds, its MinGap) until it runs a pass of its own, because the other's pass may have
// read before whatever woke it, so after the release each process runs at least one pass and no
// count is held to one. The other ten are not observable, and this row says so rather than
// pretending: refs-forms-result is a timer loop whose passes, on a database owing nothing, are
// a read of each of its four live queues and a count of each, and one pass of its bootstrap queue,
// which it then stops reading, so whether the two processes' passes meet is luck;
// issue-ask-repair takes the lease for a full first sweep at startup, with no held work on this
// fixture to make the two startup sweeps overlap; suggestion-outcomes is held only by the keyed writes'
// maintenance sweep now (api.RunMaintenanceSweep, the suggestion outcome sweep taking no lease),
// which no longer touches write_suggestions, the table this row once held it by, and whose first
// leased pass is one MaintenanceSweepInterval (1 min) in on a phase of each process's own
// (api.TestTheMaintenanceLoopSweepsOncePerPeriodAcrossTwoRunners holds what its lease is for);
// architecture-import's and delivery-reconcile's first pass is jittered uniformly over
// SyncInterval/ReconcileInterval (5 min) and each process draws its own, so whether their passes
// ever overlap is a coin toss no test should turn into a flake, and so is whether the second's
// tick falls in the epoch-aligned bucket of 4.5 min (duty.LeasePeriod of the 5 min) the first's
// pass served, where it is refused, or in the next, where it runs; edit-notices is a woken loop
// whose passes here, with nothing due, take milliseconds, so whether the two processes' boot
// passes meet is luck too (docs.TestEditNoticeSweepRetriesAHeldLease holds its retry, and
// docs.TestEditNoticeSweepOfTwoServicesSendsEachNoticeOnce what its lease is for);
// settlement-resumption's period is SettlementResumeInterval (1 min) and each pass is over in
// milliseconds, so this window holds several of its periods, each served once;
// server-processes' prune is one delete on server_processes, the table every process's heartbeat
// writes every five seconds, so a lock that held the prune would hold the registry itself;
// text-tree-fill's first pass is at each process's start: it counts the source kinds that hold
// stored texts, walks each by keyset over its primary key, storing the tree of each row written
// before the pass began with a rest after each batch, and records its version done,
// which a later pass reads, running only a retention that finds nothing, so on this row's few
// stored texts the passes take milliseconds and whether two of them meet is luck; and hnsw-freeze's
// first pass is at each process's start, and on a database whose HNSW tables are below the freeze
// threshold it reads the catalog and runs no vacuum
// (TestHNSWFreezeRunsOneVacuumAcrossTwoServerProcesses holds its lease).
func TestALeasedLoopsPassesNeverOverlapAcrossBothProcesses(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	pair := newPair(t)
	requireProductionPools(t, serverPoolBudget(t, pair.databaseURL(t)),
		"this row holds four leased passes inside their leases at once while the other process tries for each lease")
	waitOutABucketBoundary(t, time.Hour)
	fake := startGitHubFake(t)
	if _, err := pair.database.Pool.Exec(context.Background(), `insert into projects (key, name, default_assignee) values ('LEASE', 'Lease', 'alice')`); err != nil {
		t.Fatalf("create the project the term-statistics refresh rebuilds: %v", err)
	}
	gate := lockTables(t, pair.database, "exclusive", "search_term_totals")
	excerptGate := lockTables(t, pair.database, "access exclusive", "reference_excerpt_freshness")
	blockGate := lockTables(t, pair.database, "access exclusive", "document_block_versions", "block_grammar_owed")
	pair.start(t, githubAppEnv(t, fake.URL()))

	if !waitForPassBehind(t, pair.database, excerptGate, referenceExcerptPassStatement, 60*time.Second) {
		t.Fatalf("no reference-excerpt pass reached the reference_excerpt_freshness lock, so neither process took the lease:\nA:\n%s\nB:\n%s",
			pair.a.Output.String(), pair.b.Output.String())
	}
	waitForLease(t, pair, leaseSkipped, "reference-excerpts", 60*time.Second)
	if ran := countLease(pair.a, leaseRan, "reference-excerpts") + countLease(pair.b, leaseRan, "reference-excerpts"); ran != 0 {
		t.Errorf("a reference-excerpt pass reported running %d times while the one holding the lease is still inside the reference_excerpt_freshness lock", ran)
	}
	waitForLease(t, pair, leaseSkipped, "search-term-stats", 60*time.Second)
	if ran := countLease(pair.a, leaseRan, "search-term-stats") + countLease(pair.b, leaseRan, "search-term-stats"); ran != 0 {
		t.Errorf("a term-statistics pass reported running %d times while the one holding the lease is still inside the search_term_totals lock", ran)
	}

	if !waitForPassBehind(t, pair.database, blockGate, blockIndexPassStatement, 60*time.Second) {
		t.Fatalf("no block-index pass reached the document_block_versions lock, so neither process took the lease:\nA:\n%s\nB:\n%s",
			pair.a.Output.String(), pair.b.Output.String())
	}
	waitForLease(t, pair, leaseSkipped, "block-index", 60*time.Second)
	if ran := countLease(pair.a, leaseRan, "block-index") + countLease(pair.b, leaseRan, "block-index"); ran != 0 {
		t.Errorf("a block-index pass reported running %d times while the one holding the lease is still inside the document_block_versions lock", ran)
	}
	if err := blockGate.Rollback(context.Background()); err != nil {
		t.Fatalf("release the tables the block-index pass is waiting on: %v", err)
	}
	waitForLease(t, pair, leaseRan, "block-index", 60*time.Second)
	requireLeasedOncePerPeriod(t, pair, "block-index")

	for deadline := time.Now().Add(60 * time.Second); fake.deliveryListings() == 0; time.Sleep(100 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("no webhook delivery listing reached the fake within %v, so no redelivery pass is inside its GitHub call:\nA:\n%s\nB:\n%s",
				60*time.Second, pair.a.Output.String(), pair.b.Output.String())
		}
	}
	fake.Release()
	waitForLease(t, pair, leaseRan, "webhook-redelivery", 60*time.Second)
	requireLeasedOncePerPeriod(t, pair, "webhook-redelivery")

	if err := excerptGate.Rollback(context.Background()); err != nil {
		t.Fatalf("release reference_excerpt_freshness that the reference-excerpt pass is waiting on: %v", err)
	}
	if err := gate.Rollback(context.Background()); err != nil {
		t.Fatalf("release search_term_totals that the term-statistics pass is waiting on: %v", err)
	}
	waitForLeaseInEach(t, pair, leaseRan, "reference-excerpts", 60*time.Second)
	waitForLease(t, pair, leaseRan, "search-term-stats", 60*time.Second)
	waitForLease(t, pair, leaseRan, "document-compaction", 60*time.Second)
	requireLeasedOncePerPeriod(t, pair, "document-compaction")
	requireLeasedOncePerPeriod(t, pair, "search-term-stats")
	for _, unobserved := range []struct{ lease, why string }{
		{"refs-forms-result", "a timer loop whose passes, on a database owing nothing, are one read of each of refs_forms_owed, refs_decisions_forms_owed, refs_store_forms_owed and refs_result_forms_owed and one count of each, with one such pass of the bootstrap queue refs_decisions_forms_seed_owed, which the duty then stops reading, so whether the two processes' passes meet is luck"},
		{"issue-ask-repair", "each process takes the lease for a full startup sweep, but this fixture holds no repair work to make the sweeps overlap"},
		{"suggestion-outcomes", "only the keyed writes' maintenance sweep holds it, which no longer touches write_suggestions; api.TestTheMaintenanceLoopSweepsOncePerPeriodAcrossTwoRunners holds its lease"},
		{"architecture-import", "its first pass is jittered over SyncInterval (5 min) and each process draws its own"},
		{"delivery-reconcile", "its first pass is jittered over ReconcileInterval (5 min) and each process draws its own"},
		{"edit-notices", "a woken loop whose passes take milliseconds here, so its boot passes meet by luck"},
		{"settlement-resumption", "its period is SettlementResumeInterval (1 min), so the window holds several periods, each served once"},
		{"server-processes", "its pass is one delete on server_processes, which every process's heartbeat writes, so holding it would hold the heartbeats too"},
		{"text-tree-fill", "its first pass is at each process's start; it counts the source kinds that hold stored texts, walks each by keyset over its primary key with a rest after each batch, and records its version done, which a later pass reads, running only a retention that finds nothing, so on this row's few stored texts whether two passes meet is luck"},
		{"hnsw-freeze", "its first pass is at each process's start, and on a database whose HNSW tables are below the freeze threshold it reads the catalog and runs no vacuum; TestHNSWFreezeRunsOneVacuumAcrossTwoServerProcesses holds its lease"},
	} {
		if ran := countLease(pair.a, leaseRan, unobserved.lease) + countLease(pair.b, leaseRan, unobserved.lease); ran > 0 {
			t.Logf("%s ran %d times in the window, which this row does not hold to a count: %s",
				unobserved.lease, ran, unobserved.why)
			continue
		}
		t.Logf("%s was not observed: %s", unobserved.lease, unobserved.why)
	}
}

// The suggestion-outcome sweep (api.RunSuggestionOutcomeSweep) is a woken loop that takes no
// lease: each of its pages runs in a transaction holding the suggestion_outcome_cursor row `for
// update`, which is what keeps two processes from judging one page twice. Each process runs a
// pass at start, and the two start together, so their boot passes meet. Both reach that row - a
// lease would have left one of them outside it, which is the change this row is about - and this
// test holds the row with a lock of its own to see both arrive. Once the lock lets go, one pass
// judges the page and advances the cursor and the other, which was waiting on the row, reads the
// cursor that pass advanced: no wake is lost to another process's pass, and neither process
// judges what the other judged.
func TestTheSuggestionOutcomeSweepSerialisesOnTheCursorAcrossBothProcesses(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	pair := newPair(t)
	gate := lockTables(t, pair.database, "exclusive", "suggestion_outcome_cursor")
	pair.start(t, nil)

	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("A's output:\n%s\nB's output:\n%s", pair.a.Output.String(), pair.b.Output.String())
		}
	})
	storetest.WaitForLockWaiters(t, gate, 2)
	if err := gate.Rollback(context.Background()); err != nil {
		t.Fatalf("release the cursor the passes are waiting on: %v", err)
	}
	waitUntil(t, 60*time.Second, "the cursor the first pass out of the lock advanced", func() bool {
		var cursor *int64
		if err := pair.database.Pool.QueryRow(context.Background(), `select event_id from suggestion_outcome_cursor`).Scan(&cursor); err != nil {
			t.Fatalf("read the cursor: %v", err)
		}
		return cursor != nil
	})
	for name, process := range map[string]*dispatchProcess{"A": pair.a, "B": pair.b} {
		if failed := strings.Count(process.Output.String(), "suggestion outcome sweep failed"); failed != 0 {
			t.Errorf("process %s logged %d failed suggestion-outcome passes:\n%s", name, failed, process.Output.String())
		}
	}
}

// A rolling update starts the second process minutes after the first, and at a steady two
// replicas each process keeps a timer of its own: two ticks of one leased loop almost never
// overlap, because a pass is seconds and its interval is minutes. This row is that shape - the
// second process is started only after the first has finished a pass and given the lease back -
// and it is where "runs once overall" has to hold, not only while a pass is in flight.
//
// The webhook redelivery sweep is the loop driven here because its cost is countable from
// outside: every pass lists the App webhook's failed deliveries from GitHub before it writes
// anything, and its lease exists for exactly that reason ("N processes sweeping is N times those
// list calls for one result", redeliver/sweep.go). So the GitHub fake's count of those listings
// is what one sweep window cost the installation's rate limit, whichever process paid it.
//
// A period is a bucket of the tick's due time (duty.Exclusive, migration 0115), so both
// processes are started inside one bucket on purpose: a second process whose first tick lands
// past a bucket boundary is entitled to sweep, and this row is about the one that lands inside
// the bucket its peer has already served. waitOutABucketBoundary is what keeps which of the two
// this run gets from being luck. The sweep's period is 108 s, duty.LeasePeriod(redeliver.Interval),
// and not the 120 s interval: the boundaries of epoch-aligned buckets of 108 s and of 120 s meet
// only every 18 minutes, so waiting out a boundary of the interval's would leave one of the
// period's inside the row in some runs, and the second process would then sweep a period of its
// own.
func TestALeasedLoopRunsOnceAcrossAStaggeredStart(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	pair := newPair(t)
	waitOutABucketBoundary(t, duty.LeasePeriod(redeliver.Interval))
	fake := startGitHubFake(t)
	fake.Release()
	env := githubAppEnv(t, fake.URL())

	pair.a = startDispatchProcessWith(t, pair.databaseURL(t), dispatchOptions{
		NATSURL: pair.nats, SkipProvision: true, SigningKey: multiprocessSigningKey, Env: env,
	})
	pair.a.waitHealthy(t)
	pair.a.waitForLog(t, 60*time.Second, logLine(leaseRan, "lease", "webhook-redelivery"))
	listedByA := fake.deliveryListings()
	if listedByA == 0 {
		t.Fatalf("the first process's sweep listed no webhook deliveries, so this row would measure nothing:\n%s",
			pair.a.Output.String())
	}

	pair.b = startDispatchProcessWith(t, pair.databaseURL(t), dispatchOptions{
		NATSURL: pair.nats, SkipProvision: true, SigningKey: multiprocessSigningKey, Env: env,
	})
	pair.b.waitHealthy(t)
	deadline := time.Now().Add(60 * time.Second)
	for countLease(pair.b, leaseRan, "webhook-redelivery")+countLease(pair.b, leaseSkipped, "webhook-redelivery") == 0 {
		if time.Now().After(deadline) {
			t.Fatalf("the second process reported no webhook-redelivery pass within a minute:\n%s",
				pair.b.Output.String())
		}
		time.Sleep(50 * time.Millisecond)
	}

	requireLeasedOnce(t, pair, "webhook-redelivery")
	if listed := fake.deliveryListings(); listed != listedByA {
		t.Errorf("the two processes listed the webhook's deliveries %d times for one sweep window; the first alone listed them %d times, and the lease is what keeps N processes from being N times those list calls",
			listed, listedByA)
	}
}

func waitOutABucketBoundary(t *testing.T, period time.Duration) {
	t.Helper()
	const margin = 45 * time.Second
	left := period - time.Duration(time.Now().UnixNano()%period.Nanoseconds())
	if left >= margin {
		return
	}
	t.Logf("waiting %v for the next bucket of the %v period, so both processes tick inside one", left, period)
	time.Sleep(left + time.Second)
}

func cookieSignIn(issuer *oidctest.Issuer) map[string]string {
	return map[string]string{
		"DISPATCH_IDENTITY":             "cookie",
		"DISPATCH_SIGNIN_ISSUER":        issuer.URL(),
		"DISPATCH_SIGNIN_CLIENT_ID":     cookieClientID,
		"DISPATCH_SIGNIN_CLIENT_SECRET": cookieClientSecret,
		"DISPATCH_SIGNIN_GROUP":         cookieGroup,
		"DISPATCH_INSECURE_COOKIE":      "1",
	}
}

const multiprocessServerURL = "http://dispatch.multiprocess.test"

// A person starts signing in on A and the issuer's redirect back lands on B, which is what a load
// balancer does when it sends the browser's two requests to different tasks. The sign-in in
// flight rides the browser's state cookie, signed under the pair's key, so B completes it: the
// callback answers 302 to the page the sign-in started from, with a session cookie, and both
// processes name the person on that cookie. Before INFRA-555 the state was held by the process
// that started the sign-in, and B answered 400 "invalid or expired state".
func TestASignInStartedOnOneProcessCompletesOnTheOther(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	issuer := oidctest.New(t)
	issuer.EnableCodeFlow(issuer.PublishKey(t, "signing-key"), cookieClientID, cookieClientSecret, multiprocessServerURL+"/auth/callback")
	env := cookieSignIn(issuer)
	env["DISPATCH_SERVER_URL"] = multiprocessServerURL
	pair := startPair(t, env)
	issuer.SignInAs(map[string]any{
		"sub":              "alice-subject",
		"cognito:username": "ExampleIdP_" + cookiePerson,
		"cognito:groups":   []string{cookieGroup},
		"identities":       []map[string]any{{"providerName": "ExampleIdP"}},
	})

	const next = "/issues/XPS-1?tab=spec"
	started := browserGet(t, pair.a.url("/auth/start?next="+url.QueryEscape(next)), nil)
	_ = started.Body.Close()
	if started.StatusCode != http.StatusFound {
		t.Fatalf("/auth/start on A answered %d, want a redirect to the issuer:\n%s", started.StatusCode, pair.a.Output.String())
	}
	var state *http.Cookie
	for _, cookie := range started.Cookies() {
		if cookie.Name == "dispatch_oauth_state" && cookie.Value != "" {
			state = cookie
		}
	}
	if state == nil {
		t.Fatalf("/auth/start on A set no sign-in state cookie: %v", started.Cookies())
	}
	authorize, err := url.Parse(started.Header.Get("Location"))
	if err != nil {
		t.Fatalf("parse the authorization URL A answered: %v", err)
	}
	if got, want := authorize.Query().Get("redirect_uri"), multiprocessServerURL+"/auth/callback"; got != want {
		t.Fatalf("A sent the issuer redirect_uri %q, want %q, the pair's public origin", got, want)
	}
	code, returned := issuer.Authorize(t, authorize.String())

	callback := browserGet(t, pair.b.url("/auth/callback?code="+url.QueryEscape(code)+"&state="+url.QueryEscape(returned)), state)
	body, _ := io.ReadAll(callback.Body)
	_ = callback.Body.Close()
	if callback.StatusCode != http.StatusFound {
		t.Fatalf("/auth/callback on B answered %d, want 302: %s\nB:\n%s", callback.StatusCode, body, pair.b.Output.String())
	}
	if location := callback.Header.Get("Location"); location != next {
		t.Errorf("/auth/callback on B redirected to %q, want the page the sign-in started from, %q", location, next)
	}
	var session *http.Cookie
	for _, cookie := range callback.Cookies() {
		if cookie.Name == "dsession" && cookie.Value != "" {
			session = cookie
		}
	}
	if session == nil {
		t.Fatalf("/auth/callback on B set no session cookie: %v", callback.Cookies())
	}
	for _, process := range []*dispatchProcess{pair.a, pair.b} {
		if answer, status := whoami(t, process, session); status != http.StatusOK || !strings.Contains(answer, cookiePerson) {
			t.Errorf("%s answered whoami %d %s, want 200 naming %s", pair.name(process), status, answer, cookiePerson)
		}
	}
}

// A person signs in on one process and their next request lands on the other, which is what a
// load balancer in front of two tasks does on every page load. The session itself is in Postgres,
// which both read; what each process needs of its own is DISPATCH_SIGNING_KEY. A process carrying
// a key no live peer shares refuses to start (TestAProcessWhoseKeySetALivePeerDoesNotShareRefusesToStart),
// so no third process with a key of its own serves beside these two.
func TestASessionMintedOnOneProcessAuthenticatesOnTheOtherUnderOneSigningKey(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	issuer := oidctest.New(t)
	issuer.EnableCodeFlow(issuer.PublishKey(t, "signing-key"), cookieClientID, cookieClientSecret, loopbackCallback)
	pair := newPair(t)
	pair.start(t, cookieSignIn(issuer))

	session := signInThrough(t, pair.a, issuer)
	for _, target := range []struct {
		name    string
		process *dispatchProcess
		status  int
	}{
		{"the process it was minted on", pair.a, http.StatusOK},
		{"the other process of the pair", pair.b, http.StatusOK},
	} {
		answer, status := whoami(t, target.process, session)
		if status != target.status {
			t.Errorf("%s answered whoami %d, want %d: %s", target.name, status, target.status, answer)
			continue
		}
		if status == http.StatusOK && !strings.Contains(answer, cookiePerson) {
			t.Errorf("%s answered whoami %s, want the person the session names (%s)", target.name, answer, cookiePerson)
		}
	}
}

// The registry of live server processes refuses a process whose signing key set a live peer does
// not share both ways (processes.Register): with a pair live under one key, a process carrying a
// key of its own - a task rolled with a changed secret - and one with no DISPATCH_SIGNING_KEY,
// which signs with a key it minted in its own data dir, are each refused, logging the refusal and
// never answering /healthz, since each would sign people out of the pair or be signed out by it.
// A process given the pair's key first and another second, the first step of a rotation, starts
// beside them.
//
// A refused process judges the pair live by its own live window, production's here, against the
// pair's rows. The pair's liveness is what the row stages: the pair beats at stagedPastTheRun
// (DISPATCH_TEST_PROCESS_HEARTBEAT), so it stamps its rows once, as it registers, and the row then
// dates both rows a stagedPastTheRun ahead on the database's clock (stagePairLive), which no
// refused process's window outlasts however a loaded machine paces its boot. Each refused process
// is stopped once it has logged its refusal (requireRefusedToStart).
func TestAProcessWhoseKeySetALivePeerDoesNotShareRefusesToStart(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 3)
	pair := startPair(t, map[string]string{"DISPATCH_TEST_PROCESS_HEARTBEAT": stagedPastTheRun.String()})
	stagePairLive(t, pair)
	for _, refused := range []struct{ name, key string }{
		{"a process carrying a key of its own", "a-key-of-its-own"},
		{"a process with no key, which minted one in its data dir", ""},
	} {
		process := startDispatchProcessWith(t, pair.databaseURL(t),
			dispatchOptions{NATSURL: pair.nats, SkipProvision: true, SigningKey: refused.key})
		requireRefusedToStart(t, process, refused.name)
	}

	rotating := startDispatchProcessWith(t, pair.databaseURL(t), dispatchOptions{
		NATSURL: pair.nats, SkipProvision: true, SigningKey: multiprocessSigningKey + " a-key-of-its-own",
	})
	rotating.waitHealthy(t)
	var registered int
	if err := pair.database.Pool.QueryRow(context.Background(), `select count(*) from server_processes`).Scan(&registered); err != nil {
		t.Fatalf("count the registered server processes: %v", err)
	}
	if registered != 3 {
		t.Errorf("%d server processes registered, want the pair and the process given the pair's key first", registered)
	}
}

func stagePairLive(t *testing.T, pair *dispatchPair) {
	t.Helper()
	staged, err := pair.database.Pool.Exec(context.Background(),
		`update server_processes set heartbeat_at = now() + make_interval(secs => $1)`, stagedPastTheRun.Seconds())
	if err != nil {
		t.Fatalf("date the pair's registry rows ahead: %v", err)
	}
	if staged.RowsAffected() != 2 {
		t.Fatalf("the registry holds %d rows, want the pair's two", staged.RowsAffected())
	}
}

// A process whose heartbeat stops for longer than the registry's live window drops out of Live
// while it still runs: a pod frozen by its node, or one cut from the database for that long. A
// process started meanwhile with a key set the first does not share is not refused, since no live
// row disagrees with it. Once the first process resumes, the two must not both serve: each refuses
// the cookies the other mints, which signs people out of whichever one their next request reaches,
// the very thing the boot refusal is there to prevent. Whichever of the two stops - exits, or stops
// answering /healthz 200 so the Service takes it out - the pair must not stay serving side by side.
func TestAProcessThatResumesBesideAPeerWhoseKeySetItDoesNotShareDoesNotServeBesideIt(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	pair := newPair(t)
	frozen := startDispatchProcessWith(t, pair.databaseURL(t), dispatchOptions{NATSURL: pair.nats, SkipProvision: true, SigningKey: multiprocessSigningKey, OwnProcessGroup: true})
	frozen.waitHealthy(t)
	frozen.awaitLog(t, logLine(deferredIndexBuildDoneLine))
	if err := frozen.Cmd.Process.Signal(syscall.SIGSTOP); err != nil {
		t.Fatalf("freeze the first process: %v", err)
	}
	resumed := false
	t.Cleanup(func() {
		if !resumed {
			_ = frozen.Cmd.Process.Signal(syscall.SIGCONT)
		}
	})
	testwait.Until(t, "the frozen process's registry row to leave the live window", func() ([]processes.Process, bool) {
		live, err := processes.Live(context.Background(), pair.database.Pool)
		if err != nil {
			t.Fatalf("read the live server processes: %v", err)
		}
		return live, len(live) == 0
	})

	other := startDispatchProcessWith(t, pair.databaseURL(t), dispatchOptions{NATSURL: pair.nats, SkipProvision: true, SigningKey: "a-key-of-its-own"})
	other.waitHealthy(t)
	if err := frozen.Cmd.Process.Signal(syscall.SIGCONT); err != nil {
		t.Fatalf("resume the first process: %v", err)
	}
	resumed = true

	reading := testwait.Context(t)
	serving := func(p *dispatchProcess) bool {
		select {
		case <-p.Exited:
			return false
		default:
		}
		request, err := http.NewRequestWithContext(reading, http.MethodGet, p.url("/healthz"), nil)
		if err != nil {
			t.Fatalf("build the /healthz read: %v", err)
		}
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			return reading.Err() != nil
		}
		_ = response.Body.Close()
		return response.StatusCode == http.StatusOK
	}
	both := outputs{{"the resumed process", frozen}, {"its peer", other}}
	testwait.Until(t, "one of the two processes to stop serving, since neither may serve beside a peer whose key set it does not share",
		func() (fmt.Stringer, bool) { return both, !serving(frozen) || !serving(other) })
}

func requireRefusedToStart(t *testing.T, p *dispatchProcess, name string) {
	t.Helper()
	client := &http.Client{Timeout: time.Second}
	answered := 0
	refusal := registryRefusalLine.holding("refusal", "signing key set does not match a live server process").holding("refusal", "DISPATCH_SIGNING_KEY")
	testwait.Until(t, name+" to log the registry's refusal", func() (fmt.Stringer, bool) {
		if p.logged(refusal) {
			return p.Output, true
		}
		select {
		case <-p.Exited:
			if p.logged(refusal) {
				return p.Output, true
			}
			t.Fatalf("%s exited %s without the registry's refusal:\n%s", name, p.Cmd.ProcessState, p.Output.String())
		default:
		}
		if response, err := client.Get(p.url("/healthz")); err == nil {
			_ = response.Body.Close()
			answered++
		}
		return p.Output, false
	})
	stopped := p.Cmd.Process.Signal(syscall.SIGTERM)
	if stopped != nil && !errors.Is(stopped, os.ErrProcessDone) {
		t.Fatalf("SIGTERM %s: %v", name, stopped)
	}
	testwait.Until(t, name+" to exit after SIGTERM, once it logged the registry's refusal", func() (fmt.Stringer, bool) {
		select {
		case <-p.Exited:
			return p.Output, true
		default:
			return p.Output, false
		}
	})
	output := p.Output.String()
	if code := p.Cmd.ProcessState.ExitCode(); stopped != nil && code != 1 {
		t.Errorf("%s ended its wait for admission on its own and exited %d, want 1:\n%s", name, code, output)
	}
	if answered > 0 {
		t.Errorf("%s answered /healthz %d times before it was stopped", name, answered)
	}
	if p.logged(logLine(listeningMessage)) {
		t.Errorf("%s logged that it serves:\n%s", name, output)
	}
}

const (
	rotationK0 = "multiprocess-rotation-k0"
	rotationK1 = "multiprocess-rotation-k1"
)

// A rotation halfway rolled: A carries the new key first ("K1 K0") while B still signs with the
// old one ("K0 K1"), each holding both, which the registry admits. Nobody is signed out on either
// process. A person signed in on B holds a cookie signed and a refresh token sealed under K0, and
// A answers that cookie. Once the confirmation lapses, A's request refreshes it, opening the K0
// seal and sealing the token again under K1; once it lapses again, B's request refreshes it,
// which opens that K1 seal. A cookie minted on A, under K1, is answered on B. Before INFRA-555 a
// DISPATCH_SIGNING_KEY of two keys was one key, so each process refused the other's cookie.
func TestAKeyRotationKeepsPeopleSignedInAcrossTwoProcesses(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	issuer := oidctest.New(t)
	issuer.EnableCodeFlow(issuer.PublishKey(t, "signing-key"), cookieClientID, cookieClientSecret, loopbackCallback)
	pair := newPair(t)
	pair.a = startDispatchProcessWith(t, pair.databaseURL(t), dispatchOptions{
		NATSURL: pair.nats, SkipProvision: true, SigningKey: rotationK1 + " " + rotationK0, Env: cookieSignIn(issuer),
	})
	pair.b = startDispatchProcessWith(t, pair.databaseURL(t), dispatchOptions{
		NATSURL: pair.nats, SkipProvision: true, SigningKey: rotationK0 + " " + rotationK1, Env: cookieSignIn(issuer),
	})
	pair.a.waitHealthy(t)
	pair.b.waitHealthy(t)

	signedInOnB := signInThrough(t, pair.b, issuer)
	requireWhoami(t, pair, pair.a, signedInOnB, "the cookie B minted under K0")
	requireSealedUnder(t, pair.database, rotationK0, "the refresh token B's sign-in stored")

	lapseConfirmation(t, pair.database)
	refreshes := issuer.Refreshes()
	requireWhoamiOnceTheEntryEnds(t, pair, pair.a, signedInOnB, "the cookie B minted, once the confirmation lapsed", func() bool { return issuer.Refreshes() != refreshes })
	if got := issuer.Refreshes(); got != refreshes+1 {
		t.Fatalf("A answered a lapsed confirmation with %d refreshes at the issuer, want 1", got-refreshes)
	}
	requireSealedUnder(t, pair.database, rotationK1, "the refresh token after A's refresh")

	lapseConfirmation(t, pair.database)
	refreshes = issuer.Refreshes()
	requireWhoamiOnceTheEntryEnds(t, pair, pair.b, signedInOnB, "its own cookie, once the confirmation A renewed lapsed", func() bool { return issuer.Refreshes() != refreshes })
	if got := issuer.Refreshes(); got != refreshes+1 {
		t.Fatalf("B answered a lapsed confirmation with %d refreshes at the issuer, want 1: it did not refresh with the token A sealed", got-refreshes)
	}
	requireSealedUnder(t, pair.database, rotationK0, "the refresh token after B's refresh")

	signedInOnA := signInThrough(t, pair.a, issuer)
	requireWhoami(t, pair, pair.b, signedInOnA, "the cookie A minted under K1")
}

func requireWhoami(t *testing.T, pair *dispatchPair, p *dispatchProcess, session *http.Cookie, what string) {
	t.Helper()
	if answer, status := whoami(t, p, session); status != http.StatusOK || !strings.Contains(answer, cookiePerson) {
		t.Fatalf("%s answered whoami on %s with %d %s, want 200 naming %s:\n%s",
			pair.name(p), what, status, answer, cookiePerson, p.Output.String())
	}
}

func requireWhoamiOnceTheEntryEnds(t *testing.T, pair *dispatchPair, p *dispatchProcess, session *http.Cookie, what string, refreshed func() bool) {
	t.Helper()
	answer, status := whoamiOnceTheEntryEnds(t, p, session, pair.name(p)+" to read "+what, func(status int) bool {
		return status != http.StatusOK || refreshed()
	})
	if status != http.StatusOK || !strings.Contains(answer, cookiePerson) {
		t.Fatalf("%s answered whoami on %s with %d %s, want 200 naming %s:\n%s",
			pair.name(p), what, status, answer, cookiePerson, p.Output.String())
	}
}

func lapseConfirmation(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(),
		`update people set confirmed_at = now() - interval '2 hours' where email = $1`, cookiePerson); err != nil {
		t.Fatalf("date the confirmation two hours back: %v", err)
	}
}

func requireSealedUnder(t *testing.T, database *store.Store, signingKey, what string) {
	t.Helper()
	var sealed string
	if err := database.Pool.QueryRow(context.Background(),
		`select refresh_token from people where email = $1`, cookiePerson).Scan(&sealed); err != nil {
		t.Fatalf("read %s: %v", what, err)
	}
	encoded, ok := strings.CutPrefix(sealed, "v1:")
	if !ok {
		t.Fatalf("%s is not in the v1 sealed format", what)
	}
	ciphertext, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		t.Fatalf("%s does not decode: %v", what, err)
	}
	key, err := hkdf.Key(sha256.New, []byte(signingKey), nil, "dispatch people.refresh_token v1", 32)
	if err != nil {
		t.Fatalf("derive the refresh-token key: %v", err)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		t.Fatalf("refresh-token cipher: %v", err)
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		t.Fatalf("refresh-token AEAD: %v", err)
	}
	if _, err := aead.Open(nil, nil, ciphertext, []byte(cookiePerson)); err != nil {
		t.Fatalf("%s does not open under %s alone", what, signingKey)
	}
}

const (
	stagedK0 = "multiprocess-staged-rotation-k0"
	stagedK1 = "multiprocess-staged-rotation-k1"
)

const (
	stagedGeneration0   = stagedK0
	stagedGenerations01 = stagedK0 + " " + stagedK1
	stagedGenerations10 = stagedK1 + " " + stagedK0
	stagedGeneration1   = stagedK1
)

// The whole rotation signingKeyGenerations is built for, three applies against two real
// processes: [0], the deployment before it starts, then [0, 1], which adds generation 1's key
// second, then [1, 0], which promotes it, then [1], which drops generation 0's. Each apply is a
// rolling update, one process replaced at a time with a live peer beside it, which is the pairing
// processes.keySetsShared judges at every boot: no step of the rotation is refused, and nobody
// holding a cookie is signed out at any of them. Every cookie is read on both processes and never
// only on the one that minted it, because a fleet halfway through a roll answers whichever
// request the load balancer sends to either task.
//
// The last apply is the one step that does sign someone out, and by design: a cookie signed under
// generation 0's key is refused once that key is gone, which is what dropping a generation means.
// Only the cookies signed under generation 1 survive it, which is why the component's README
// makes "no sooner than 30 days after the promote" - a session cookie's whole life - the
// precondition of that apply: run it then, and every cookie signed under generation 0 has already
// expired on its own, so the drop refuses nobody who is still signed in.
func TestAStagedKeyRotationAcrossThreeAppliesKeepsPeopleSignedIn(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	issuer := oidctest.New(t)
	issuer.EnableCodeFlow(issuer.PublishKey(t, "signing-key"), cookieClientID, cookieClientSecret, loopbackCallback)
	pair := newPair(t)
	binary := cmdtest.Build(t, "envoy-dispatch", serverTag)
	start := func(setting string) *dispatchProcess {
		t.Helper()
		process := startDispatchProcessWith(t, pair.databaseURL(t), dispatchOptions{
			NATSURL: pair.nats, SkipProvision: true, SigningKey: setting, Env: cookieSignIn(issuer), Binary: binary,
		})
		process.waitHealthy(t)
		return process
	}
	apply := func(setting string) {
		t.Helper()
		pair.a.Terminate(t)
		pair.a.WaitExit(t, "SIGTERM to A")
		pair.a = start(setting)
		pair.b.Terminate(t)
		pair.b.WaitExit(t, "SIGTERM to B")
		pair.b = start(setting)
	}
	readOnBoth := func(session *http.Cookie, what string) {
		t.Helper()
		requireWhoami(t, pair, pair.a, session, what)
		requireWhoami(t, pair, pair.b, session, what)
	}

	pair.a, pair.b = start(stagedGeneration0), start(stagedGeneration0)
	underK0 := signInThrough(t, pair.b, issuer)
	readOnBoth(underK0, "the cookie B minted under generation 0")
	requireSealedUnder(t, pair.database, stagedK0, "the refresh token B's sign-in stored")

	apply(stagedGenerations01)
	readOnBoth(underK0, "the cookie minted at [0], once both processes held both keys")
	alsoUnderK0 := signInThrough(t, pair.a, issuer)
	readOnBoth(alsoUnderK0, "the cookie A minted at [0, 1], which generation 0 still signs")
	requireSealedUnder(t, pair.database, stagedK0, "the refresh token after the add")

	apply(stagedGenerations10)
	readOnBoth(underK0, "the cookie minted at [0], after the promote")
	readOnBoth(alsoUnderK0, "the cookie minted at [0, 1], after the promote")

	lapseConfirmation(t, pair.database)
	refreshes := issuer.Refreshes()
	requireWhoamiOnceTheEntryEnds(t, pair, pair.a, underK0, "the cookie minted at [0], once the confirmation lapsed", func() bool { return issuer.Refreshes() != refreshes })
	if got := issuer.Refreshes(); got != refreshes+1 {
		t.Fatalf("A answered a lapsed confirmation with %d refreshes at the issuer, want 1", got-refreshes)
	}
	requireSealedUnder(t, pair.database, stagedK1, "the refresh token after the refresh that followed the promote")

	underK1 := signInThrough(t, pair.b, issuer)
	readOnBoth(underK1, "the cookie B minted at [1, 0], which generation 1 signs")

	apply(stagedGeneration1)
	readOnBoth(underK1, "the cookie minted at [1, 0], after the drop")
	afterTheDrop := signInThrough(t, pair.a, issuer)
	readOnBoth(afterTheDrop, "the cookie A minted at [1], the rotation's last setting")
	requireSealedUnder(t, pair.database, stagedK1, "the refresh token after the drop")

	for _, signedOut := range []struct {
		what    string
		session *http.Cookie
	}{
		{"the cookie minted at [0]", underK0},
		{"the cookie minted at [0, 1]", alsoUnderK0},
	} {
		for _, process := range []*dispatchProcess{pair.a, pair.b} {
			answer, status := whoami(t, process, signedOut.session)
			if status != http.StatusUnauthorized {
				t.Errorf("%s answered whoami on %s with %d %s, want 401: generation 0's key, which signed it, is gone\n%s",
					pair.name(process), signedOut.what, status, answer, process.Output.String())
			}
		}
	}
}

const (
	fleetBuildC1 = "c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1"
	fleetBuildC2 = "c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2"
)

// server.started goes out once each time every live process comes to serve one build, never per
// process start: two processes stamped C1 put one envelope on the stream; B restarted on C1 puts
// none; B replaced by a C2 binary while A still runs C1 is a roll halfway through and puts none;
// A replaced by C2 completes it and puts one for C2. Each process's /healthz fleet_commit follows
// the announcements, whichever build that process itself runs. Each announcement row stores the
// tuple kinds and the event kinds and fields that the server passes to its announcer.
//
// Each process announces at the change of the registry's members that makes the fleet agree, and
// each step is read after the pass it caused that would have announced: the new process's first
// pass, after its registration, which sets its fleet_commit from null (waitForFleetCommit). The
// announcements are then read once every one is published (requireFleetAnnounced).
func TestTwoProcessesAnnounceTheirBuildOnce(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	pair := newPair(t)
	c1 := cmdtest.BuildStamped(t, "envoy-dispatch-c1", fleetBuildC1, serverTag)
	c2 := cmdtest.BuildStamped(t, "envoy-dispatch-c2", fleetBuildC2, serverTag)
	start := func(binary string) *dispatchProcess {
		t.Helper()
		process := startDispatchProcessWith(t, pair.databaseURL(t), dispatchOptions{
			NATSURL: pair.nats, SkipProvision: true, SigningKey: multiprocessSigningKey, Binary: binary,
		})
		process.waitHealthy(t)
		return process
	}
	replace := func(process *dispatchProcess, name, binary string) *dispatchProcess {
		t.Helper()
		process.Terminate(t)
		process.WaitExit(t, "SIGTERM to "+name)
		return start(binary)
	}
	conn := testnats.Connect(t, pair.nats)
	js, err := conn.JetStream()
	if err != nil {
		t.Fatalf("JetStream context: %v", err)
	}
	head := streamHead(t, js)
	announced := func() []contracts.Envelope {
		var starts []contracts.Envelope
		for _, item := range readStreamFrom(t, js, head) {
			if item.Topic == startup.Subject {
				starts = append(starts, item)
			}
		}
		return starts
	}

	a, b := start(c1), start(c1)
	waitForFleetCommit(t, fleetBuildC1, a, b)
	requireFleetAnnounced(t, pair.database, announced, fleetBuildC1)

	b = replace(b, "B", c1)
	waitForFleetCommit(t, fleetBuildC1, a, b)
	requireFleetAnnounced(t, pair.database, announced, fleetBuildC1)

	b = replace(b, "B", c2)
	waitForFleetCommit(t, fleetBuildC1, a, b)
	requireFleetAnnounced(t, pair.database, announced, fleetBuildC1)

	a = replace(a, "A", c2)
	waitForFleetCommit(t, fleetBuildC2, a, b)
	requireFleetAnnounced(t, pair.database, announced, fleetBuildC1, fleetBuildC2)
}

func requireAnnouncedBuildLists(t *testing.T, database *store.Store, commits ...string) {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `select commit, tuple_kinds, emits, emits_fields from server_build_announcements order by seq`)
	if err != nil {
		t.Fatalf("read the announcements: %v", err)
	}
	type announcement struct {
		commit string
		kinds  []string
		emits  []string
		fields []string
	}
	read, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (announcement, error) {
		var a announcement
		err := row.Scan(&a.commit, &a.kinds, &a.emits, &a.fields)
		return a, err
	})
	if err != nil {
		t.Fatalf("scan the announcements: %v", err)
	}
	if len(read) != len(commits) {
		t.Fatalf("server_build_announcements holds %d rows, want %d naming %v: %+v", len(read), len(commits), commits, read)
	}
	want := refs.TupleKinds()
	emits := []string{"step.recorded", "plan.recorded"}
	fields := []string{"handoff.recorded:waits_for"}
	for i, row := range read {
		if row.commit != commits[i] {
			t.Errorf("announcement %d names the commit %s, want %s", i, row.commit, commits[i])
		}
		if !slices.Equal(row.kinds, want) {
			t.Errorf("announcement %d, of %s, lists the tuple kinds %v; want %v, refs.TupleKinds, the list main wires into its announcer",
				i, row.commit, row.kinds, want)
		}
		if !slices.Equal(row.emits, emits) {
			t.Errorf("announcement %d, of %s, lists the emits %v; want %v, the events this build publishes for step and plan writes",
				i, row.commit, row.emits, emits)
		}
		if !slices.Equal(row.fields, fields) {
			t.Errorf("announcement %d, of %s, lists the emits_fields %#v; want %v, the field this build adds to an existing event",
				i, row.commit, row.fields, fields)
		}
	}
}

func requireFleetAnnounced(t *testing.T, database *store.Store, announced func() []contracts.Envelope, commits ...string) {
	t.Helper()
	testwait.Until(t, "every row of server_build_announcements to be published", func() (int, bool) {
		var unpublished int
		if err := database.Pool.QueryRow(context.Background(),
			`select count(*) from server_build_announcements where published_at is null`).Scan(&unpublished); err != nil {
			t.Fatalf("count the unpublished announcements: %v", err)
		}
		return unpublished, unpublished == 0
	})
	requireAnnouncedBuildLists(t, database, commits...)
	requireAnnouncements(t, announced(), commits...)
}

func requireAnnouncements(t *testing.T, got []contracts.Envelope, commits ...string) {
	t.Helper()
	if len(got) != len(commits) {
		t.Fatalf("the stream holds %d server.started envelopes, want %d naming %v: %+v", len(got), len(commits), commits, got)
	}
	for i, item := range got {
		var payload startup.Payload
		if err := json.Unmarshal([]byte(item.Payload), &payload); err != nil {
			t.Fatalf("decode server.started payload %q: %v", item.Payload, err)
		}
		if item.Source != startup.Source || payload.Commit != commits[i] ||
			!strings.HasPrefix(item.EventID, "dispatch-server-started-"+commits[i]+"-") {
			t.Fatalf("server.started envelope %d = %+v, want one from dispatch announcing %s", i, item, commits[i])
		}
	}
}

func waitForFleetCommit(t *testing.T, want string, processes ...*dispatchProcess) {
	t.Helper()
	for _, process := range processes {
		testwait.Until(t, fmt.Sprintf("%s to answer fleet_commit %s", process.url("/healthz"), want), func() (string, bool) {
			response, err := http.Get(process.url("/healthz"))
			if err != nil {
				t.Fatalf("GET /healthz: %v", err)
			}
			var health struct {
				FleetCommit *string `json:"fleet_commit"`
			}
			err = json.NewDecoder(response.Body).Decode(&health)
			_ = response.Body.Close()
			if err != nil {
				t.Fatalf("decode /healthz: %v", err)
			}
			fleet := "null"
			if health.FleetCommit != nil {
				fleet = *health.FleetCommit
			}
			return fleet, fleet == want
		})
	}
}

const liveWithin = time.Second

const multiprocessAgentSession = "multiprocess-agent"

func asAgent() http.Header {
	return http.Header{"Authorization": {"Bearer " + dispatchTestAgentToken}}
}

func editPath(artifactID string) string {
	return "/api/v1/artifacts/" + artifactID + "/edits"
}

func editBody(t *testing.T, find, with, token string, agent bool) string {
	t.Helper()
	body := struct {
		Ops          []model.EditOp          `json:"ops"`
		Precondition *model.EditPrecondition `json:"precondition,omitempty"`
		Actor        *model.Actor            `json:"actor,omitempty"`
	}{Ops: []model.EditOp{{Op: "replace", Find: find, With: with}}}
	if token != "" {
		body.Precondition = &model.EditPrecondition{Document: token}
	}
	if agent {
		body.Actor = &model.Actor{Kind: "session", ID: multiprocessAgentSession}
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode the edit: %v", err)
	}
	return string(encoded)
}

func (p *dispatchProcess) textAndToken(t *testing.T, artifactID string) (string, string) {
	t.Helper()
	answer := p.call(t, http.MethodGet, "/api/v1/artifacts/"+artifactID+"/text", "", http.StatusOK)
	var document struct {
		Markdown string `json:"markdown"`
		Token    string `json:"token"`
	}
	if err := json.Unmarshal(answer, &document); err != nil || document.Token == "" {
		t.Fatalf("decode the document's text and token: %v: %s", err, answer)
	}
	return document.Markdown, document.Token
}

func (p *dispatchProcess) holdsRoom(t *testing.T, artifactID string) bool {
	t.Helper()
	return slices.Contains(p.residentRooms(t), artifactID)
}

func (p *dispatchPair) roomCloses(t *testing.T, artifactID string) string {
	t.Helper()
	countersA, countersB := p.a.roomCounters(t, artifactID), p.b.roomCounters(t, artifactID)
	return fmt.Sprintf("the service closed rooms of the document %d times on A and %d on B; rooms of it failed %d times on A and %d on B",
		countersA.RoomCloses, countersB.RoomCloses, countersA.RoomFailures, countersB.RoomFailures)
}

func (p *dispatchPair) requireNoRoomCloses(t *testing.T, artifactID string) {
	t.Helper()
	countersA, countersB := p.a.roomCounters(t, artifactID), p.b.roomCounters(t, artifactID)
	if countersA.RoomCloses+countersB.RoomCloses > 0 {
		t.Errorf("the service closed a room of the document %d times on A and %d on B, want none on either: a process closed a room it should have kept live (rooms of the document failed %d times on A and %d on B)",
			countersA.RoomCloses, countersB.RoomCloses, countersA.RoomFailures, countersB.RoomFailures)
	}
}

func peerEnded(editor *docstest.Peer) bool {
	select {
	case <-editor.Ended:
		return true
	default:
		return false
	}
}

func (p *dispatchPair) requireConnected(t *testing.T, artifactID, who string, editor *docstest.Peer, when string) {
	t.Helper()
	if peerEnded(editor) {
		t.Fatalf("%s was disconnected %s (close code %d): the process closed the room it held rather than keeping it live; %s",
			who, when, editor.CloseCode(), p.roomCloses(t, artifactID))
	}
}

type lenientT struct{ *testing.T }

type dialRefused struct{ err error }

func (t lenientT) Fatalf(format string, args ...any) {
	panic(dialRefused{fmt.Errorf(format, args...)})
}

func dialEditor(t *testing.T, url, login, artifactID string) (editor *docstest.Peer, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			refused, ok := recovered.(dialRefused)
			if !ok {
				panic(recovered)
			}
			err = refused.err
		}
	}()
	return docstest.Dial(lenientT{t}, url, asUser(login), artifactID, crdt.New()), nil
}

func awaitDocument(editor *docstest.Peer, within time.Duration) error {
	deadline := time.NewTimer(within)
	defer deadline.Stop()
	for markdown(editor) == "" {
		if err := editor.AskForDocument(); err != nil {
			return fmt.Errorf("ask the room for the document: %w", err)
		}
		select {
		case <-editor.Answers:
		case <-editor.Ended:
			return fmt.Errorf("the connection closed (code %d) before the room sent the document", editor.CloseCode())
		case <-deadline.C:
			return fmt.Errorf("the room sent no document within %v", within)
		}
	}
	return nil
}

func (p *dispatchProcess) reconnectEditor(t *testing.T, login, artifactID string) (*docstest.Peer, error) {
	t.Helper()
	version := strconv.Itoa(pmdoc.SchemaVersion())
	var last error
	for range 20 {
		editor, err := dialEditor(t, p.documentURL(artifactID), login, artifactID)
		if err == nil {
			if _, err = editor.Authenticate(version, 10*time.Second); err == nil {
				if err = awaitDocument(editor, 10*time.Second); err == nil {
					return editor, nil
				}
			}
			editor.Close()
		}
		last = err
		time.Sleep(100 * time.Millisecond)
	}
	return nil, fmt.Errorf("reconnect %s's tab: %w", login, last)
}

func (p *dispatchPair) openSyncedEditor(t *testing.T, process *dispatchProcess, login, artifactID, want string) *docstest.Peer {
	t.Helper()
	before := storedHead(t, p, artifactID)
	editor := process.openEditorAs(t, login, artifactID, want)
	if head := storedHead(t, p, artifactID); head != before {
		t.Fatalf("the document moved from update %d to %d while %s's tab connected on %s: a sync that changes nothing stores nothing, so something else wrote the document",
			before, head, login, p.name(process))
	}
	return editor
}

func (p *dispatchPair) waitStoredPast(t *testing.T, artifactID string, head int64, within time.Duration, what string) {
	t.Helper()
	deadline := time.Now().Add(within)
	for storedHead(t, p, artifactID) <= head {
		if time.Now().After(deadline) {
			t.Fatalf("%s was not stored within %v: the document still stands at update %d", what, within, head)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func storedText(t *testing.T, pair *dispatchPair, artifactID string) string {
	t.Helper()
	rows, err := pair.database.Pool.Query(context.Background(),
		`select update from doc_updates where artifact_id = $1 order by version`, artifactID)
	if err != nil {
		t.Fatalf("read the stored history of %s: %v", artifactID, err)
	}
	defer rows.Close()
	document := crdt.New()
	for rows.Next() {
		var update []byte
		if err := rows.Scan(&update); err != nil {
			t.Fatalf("scan a stored update of %s: %v", artifactID, err)
		}
		if err := crdt.ApplyUpdateV1(document, update, nil); err != nil {
			t.Fatalf("apply a stored update of %s: %v", artifactID, err)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the stored history of %s: %v", artifactID, err)
	}
	return renderDocument(document)
}

func (p *dispatchPair) storedCaughtUpWith(t *testing.T, artifactID string, editor *docstest.Peer, within time.Duration, whose string) error {
	t.Helper()
	deadline := time.Now().Add(within)
	for {
		held, stored := markdown(editor), storedText(t, p, artifactID)
		if held == stored {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("the store did not hold within %v what %s holds: that copy reads %q, the store reads %q", within, whose, held, stored)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func (p *dispatchPair) waitStoredHolds(t *testing.T, artifactID, want string, within time.Duration, what string) {
	t.Helper()
	deadline := time.Now().Add(within)
	for {
		stored := storedText(t, p, artifactID)
		if strings.Contains(stored, want) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s was not stored within %v: the stored document holds no %q, it reads:\n%s", what, within, want, stored)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func typeAtEnd(editor *docstest.Peer, text string) error {
	fragment := editor.Doc.GetXmlFragment("prosemirror")
	missing := false
	if _, err := editor.Send(func(txn *crdt.Transaction) {
		paragraph := crafted.FirstText(fragment)
		if paragraph == nil {
			missing = true
			return
		}
		paragraph.Insert(txn, paragraph.Len(), text, nil)
	}); err != nil {
		return err
	}
	if missing {
		return errors.New("the editor's copy holds no paragraph text to type into")
	}
	return nil
}

func rewriteDocument(editor *docstest.Peer, change func(*pmdoc.Node) error) error {
	fragment := editor.Doc.GetXmlFragment("prosemirror")
	var changeErr error
	if _, err := editor.Send(func(txn *crdt.Transaction) {
		tree, err := pmdoc.ReadInTransaction(txn, fragment)
		if err != nil {
			changeErr = err
			return
		}
		if changeErr = change(tree); changeErr != nil {
			return
		}
		changeErr = pmdoc.Update(txn, fragment, tree)
	}); err != nil {
		return err
	}
	return changeErr
}

func deleteParagraph(t *testing.T, editor *docstest.Peer, word string) {
	t.Helper()
	if err := rewriteDocument(editor, func(tree *pmdoc.Node) error {
		for index, block := range tree.Children {
			if strings.Contains(pmdoc.TextContent(block), word) {
				tree.Children = slices.Delete(tree.Children, index, index+1)
				return nil
			}
		}
		return fmt.Errorf("no paragraph holds %q", word)
	}); err != nil {
		t.Fatalf("delete the paragraph holding %q: %v", word, err)
	}
}

func appendMarkdown(t *testing.T, editor *docstest.Peer, markdown string) {
	t.Helper()
	parsed, err := pmdoc.Parse(markdown)
	if err != nil {
		t.Fatalf("parse %q: %v", markdown, err)
	}
	if err := rewriteDocument(editor, func(tree *pmdoc.Node) error {
		tree.Children = append(tree.Children, parsed.Children...)
		return nil
	}); err != nil {
		t.Fatalf("append %q: %v", markdown, err)
	}
}

func placeMark(t *testing.T, editor *docstest.Peer, login, quote, id string) {
	t.Helper()
	fragment := editor.Doc.GetXmlFragment("prosemirror")
	var markErr error
	if _, err := editor.Send(func(txn *crdt.Transaction) {
		tree, err := pmdoc.ReadInTransaction(txn, fragment)
		if err != nil {
			markErr = err
			return
		}
		quoted, err := pmdoc.FindQuote(tree, quote, nil, nil)
		if err != nil {
			markErr = err
			return
		}
		markErr = pmdoc.MarkRange(txn, fragment, quoted, pmdoc.Mark{
			Type: string(docs.MarkComment),
			Attrs: pmdoc.MarkAttrs{Core: pmdoc.RecordMarkAttrs{
				ID: pmdoc.Some(id), By: pmdoc.Some("user:" + login),
			}},
		})
	}); err != nil || markErr != nil {
		t.Fatalf("mark %q in the editor: %v %v", quote, err, markErr)
	}
}

func roomRendering(t *testing.T, editor *docstest.Peer) (string, error) {
	t.Helper()
	for drained := false; !drained; {
		select {
		case <-editor.Answers:
		default:
			drained = true
		}
	}
	if err := editor.AskForDocument(); err != nil {
		return "", fmt.Errorf("ask the room for its document: %w", err)
	}
	select {
	case answer := <-editor.Answers:
		doc, err := docspeer.AnswerDoc(answer)
		if err != nil {
			return "", fmt.Errorf("apply the room's document: %w", err)
		}
		return renderDocument(doc), nil
	case <-editor.Ended:
		return "", fmt.Errorf("the connection closed (code %d) before the room sent its document", editor.CloseCode())
	case <-testwait.Context(t).Done():
		return "", fmt.Errorf("the room sent no document before the test binary's deadline")
	}
}

type typist struct {
	who         string
	login       string
	process     *dispatchProcess
	editor      *docstest.Peer
	text        string
	disconnects []int
}

func (typing *typist) disconnected() string {
	if len(typing.disconnects) == 0 {
		return ""
	}
	codes := map[int]int{}
	for _, code := range typing.disconnects {
		codes[code]++
	}
	return fmt.Sprintf("%s was disconnected %d times (close code: times %v)", typing.who, len(typing.disconnects), codes)
}

func (p *dispatchPair) keystroke(t *testing.T, artifactID string, typing *typist) error {
	t.Helper()
	for attempt := 1; ; attempt++ {
		if peerEnded(typing.editor) {
			typing.disconnects = append(typing.disconnects, typing.editor.CloseCode())
			editor, err := typing.process.reconnectEditor(t, typing.login, artifactID)
			if err != nil {
				return fmt.Errorf("%s: %w", typing.who, err)
			}
			typing.editor = editor
			if err := p.storedCaughtUpWith(t, artifactID, editor, 10*time.Second, typing.who+"'s reconnected tab"); err != nil {
				return err
			}
		}
		before := storedHead(t, p, artifactID)
		if err := typeAtEnd(typing.editor, typing.text); err != nil {
			if peerEnded(typing.editor) && attempt < 5 {
				continue
			}
			return fmt.Errorf("%s's keystroke: %w", typing.who, err)
		}
		testwait.Until(t, typing.who+"'s keystroke to be stored or to end with its socket", func() (int64, bool) {
			stored := storedHead(t, p, artifactID)
			return stored, stored > before || peerEnded(typing.editor)
		})
		return nil
	}
}

func latestSeq(t *testing.T, pair *dispatchPair, issueKey string) int {
	t.Helper()
	var seq int
	if err := pair.database.Pool.QueryRow(context.Background(),
		`select coalesce(max(seq), 0) from events where issue_key = $1`, issueKey).Scan(&seq); err != nil {
		t.Fatalf("read the latest event of %s: %v", issueKey, err)
	}
	return seq
}

func versionActorsSince(t *testing.T, pair *dispatchPair, issueKey string, seq int) []model.Actor {
	t.Helper()
	rows, err := pair.database.Pool.Query(context.Background(), `
		select actor::text from events
		where issue_key = $1 and type = 'artifact.version' and seq > $2
		order by seq
	`, issueKey, seq)
	if err != nil {
		t.Fatalf("read the versions of %s: %v", issueKey, err)
	}
	defer rows.Close()
	var actors []model.Actor
	for rows.Next() {
		var encoded string
		var actor model.Actor
		if err := rows.Scan(&encoded); err != nil {
			t.Fatalf("scan a version's actor: %v", err)
		}
		if err := json.Unmarshal([]byte(encoded), &actor); err != nil {
			t.Fatalf("decode a version's actor %s: %v", encoded, err)
		}
		actors = append(actors, actor)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the versions of %s: %v", issueKey, err)
	}
	return actors
}

func (p *dispatchPair) typeAndSee(t *testing.T, artifactID, typistName string, typist *docstest.Peer, text, readerName string, reader *docstest.Peer, keystroke int) {
	t.Helper()
	p.requireConnected(t, artifactID, typistName, typist, fmt.Sprintf("before keystroke %d", keystroke))
	if err := typeAtEnd(typist, text); err != nil {
		t.Fatalf("%s's keystroke %d: %v", typistName, keystroke, err)
	}
	typed := time.Now()
	want := markdown(typist)
	if err := reader.WaitForText(markdown, want, liveWithin); err != nil {
		t.Fatalf("%s's keystroke %d did not reach %s live within %v: %v; %s",
			typistName, keystroke, readerName, liveWithin, err, p.roomCloses(t, artifactID))
	}
	t.Logf("%s's keystroke %d reached %s %v after it was typed", typistName, keystroke, readerName, time.Since(typed))
}

func cursorState(login string, at int) map[string]any {
	return map[string]any{"user": map[string]any{"name": login}, "cursor": map[string]any{"anchor": at, "head": at}}
}

func holdsState(client uint64, want any) func(map[uint64]json.RawMessage) bool {
	encoded, _ := json.Marshal(want)
	var wanted any
	_ = json.Unmarshal(encoded, &wanted)
	return func(states map[uint64]json.RawMessage) bool {
		raw, present := states[client]
		if !present {
			return false
		}
		var got any
		return json.Unmarshal(raw, &got) == nil && reflect.DeepEqual(got, wanted)
	}
}

const (
	aliceAwarenessClient uint64 = 1001
	bobAwarenessClient   uint64 = 2002
)

func dialTabSocket(t *testing.T, process *dispatchProcess, artifactID, user string) *gws.Conn {
	t.Helper()
	socket, response, err := gws.DefaultDialer.Dial(process.documentURL(artifactID), asUser(user))
	if err != nil {
		t.Fatalf("connect %s's document socket to the document: response=%#v err=%v", user, response, err)
	}
	t.Cleanup(func() { _ = socket.Close() })
	auth := encoding.EncodeBytes(func(e *encoding.Encoder) {
		e.WriteVarString(artifactID)
		e.WriteVarUint(2)
		e.WriteVarUint(0)
		e.WriteVarString(strconv.Itoa(pmdoc.SchemaVersion()))
	})
	if err := socket.WriteMessage(gws.BinaryMessage, auth); err != nil {
		t.Fatalf("authenticate %s's document socket: %v", user, err)
	}
	type authAnswer struct {
		granted bool
		text    string
	}
	answered := make(chan authAnswer, 1)
	go func() {
		defer close(answered)
		gotAnswer := false
		for {
			_, message, err := socket.ReadMessage()
			if err != nil {
				return
			}
			if gotAnswer {
				continue
			}
			decoder := encoding.NewDecoder(message)
			if _, err := decoder.ReadVarString(); err != nil {
				continue
			}
			if kind, err := decoder.ReadVarUint(); err != nil || kind != 2 {
				continue
			}
			sub, err := decoder.ReadVarUint()
			if err != nil {
				continue
			}
			text, _ := decoder.ReadVarString()
			switch sub {
			case 2:
				answered <- authAnswer{granted: true, text: text}
				gotAnswer = true
			case 1:
				answered <- authAnswer{granted: false, text: text}
				gotAnswer = true
			}
		}
	}()
	select {
	case reply, ok := <-answered:
		if !ok {
			t.Fatalf("%s's document socket closed before the room answered its auth token", user)
		}
		if !reply.granted {
			t.Fatalf("the room refused %s's document socket auth token: %s", user, reply.text)
		}
	case <-testwait.Context(t).Done():
		t.Fatalf("%s's document socket got no auth answer before the test binary's deadline", user)
	}
	return socket
}

func announceAwarenessClients(socket *gws.Conn, artifactID string, first, count, clock uint64, state func(client uint64) string) error {
	update := encoding.EncodeBytes(func(e *encoding.Encoder) {
		e.WriteVarUint(count)
		for client := first; client < first+count; client++ {
			e.WriteVarUint(client)
			e.WriteVarUint(clock)
			e.WriteVarString(state(client))
		}
	})
	frame := encoding.EncodeBytes(func(e *encoding.Encoder) {
		e.WriteVarString(artifactID)
		e.WriteVarUint(1)
		e.WriteVarBytes(update)
	})
	return socket.WriteMessage(gws.BinaryMessage, frame)
}

// Spec item 1: two people on one document, each connected to a different process, see each
// other's typing and cursors within a second, and nobody is disconnected. Each subtest has a
// document of its own, so one behaviour failing does not decide another's.
func TestTwoEditorsOnTwoProcessesSeeEachOthersEditsAndCursorsLive(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	pair := startPair(t, nil)
	project := uniqueProjectKey(t, "LIVE")
	pair.a.createProject(t, project, "Live across processes")

	t.Run("each keystroke reaches the editor on the other process within a second", func(t *testing.T) {
		_, artifactID := pair.a.createIssueIn(t, project, "Typed on both", "x")
		alice := pair.a.openEditorAs(t, "alice", artifactID, "x\n")
		bob := pair.b.openEditorAs(t, "bob", artifactID, "x\n")
		for keystroke := 1; keystroke <= 3; keystroke++ {
			pair.typeAndSee(t, artifactID, "alice on A", alice, "a", "bob on B", bob, keystroke)
			pair.typeAndSee(t, artifactID, "bob on B", bob, "b", "alice on A", alice, keystroke)
		}
		pair.requireConnected(t, artifactID, "alice on A", alice, "after the keystrokes")
		pair.requireConnected(t, artifactID, "bob on B", bob, "after the keystrokes")
		pair.requireNoRoomCloses(t, artifactID)
	})

	t.Run("cursors and presence cross processes within a second", func(t *testing.T) {
		_, artifactID := pair.a.createIssueIn(t, project, "Cursors on both", "x")
		alice := pair.a.openEditorAs(t, "alice", artifactID, "x\n")
		if err := alice.SetAwareness(aliceAwarenessClient, cursorState("alice", 0)); err != nil {
			t.Fatalf("announce alice's cursor: %v", err)
		}
		bob := pair.b.openEditorAs(t, "bob", artifactID, "x\n")
		if err := bob.WaitForAwareness(liveWithin, holdsState(aliceAwarenessClient, cursorState("alice", 0))); err != nil {
			t.Fatalf("bob, who opened the document second and on B, did not see the cursor alice set on A within %v: %v",
				liveWithin, err)
		}
		if err := bob.SetAwareness(bobAwarenessClient, cursorState("bob", 1)); err != nil {
			t.Fatalf("announce bob's cursor: %v", err)
		}
		if err := alice.WaitForAwareness(liveWithin, holdsState(bobAwarenessClient, cursorState("bob", 1))); err != nil {
			t.Fatalf("the cursor bob set on B did not reach alice on A within %v: %v", liveWithin, err)
		}
		if err := alice.SetAwareness(aliceAwarenessClient, cursorState("alice", 1)); err != nil {
			t.Fatalf("move alice's cursor: %v", err)
		}
		if err := bob.WaitForAwareness(liveWithin, holdsState(aliceAwarenessClient, cursorState("alice", 1))); err != nil {
			t.Fatalf("alice's cursor moving on A did not reach bob on B within %v: %v", liveWithin, err)
		}
		pair.requireConnected(t, artifactID, "alice on A", alice, "while the cursors moved")
		pair.requireConnected(t, artifactID, "bob on B", bob, "while the cursors moved")
		alice.Close()
		if err := bob.WaitForAwareness(liveWithin, func(states map[uint64]json.RawMessage) bool {
			_, present := states[aliceAwarenessClient]
			return !present
		}); err != nil {
			t.Fatalf("alice's tab closing on A did not remove her presence from bob's tab on B within %v: %v", liveWithin, err)
		}
		pair.requireConnected(t, artifactID, "bob on B", bob, "after alice left")
		pair.requireNoRoomCloses(t, artifactID)
	})

	t.Run("an edit through B's API reaches an editor on A within a second", func(t *testing.T) {
		_, artifactID := pair.a.createIssueIn(t, project, "Written through the other API", "x")
		alice := pair.a.openEditorAs(t, "alice", artifactID, "x\n")
		if answer := pair.b.send(t, http.MethodPost, editPath(artifactID), editBody(t, "x", "y", "", false), asUser("bob")); answer.status != http.StatusOK {
			t.Fatalf("bob's edit through B: %v", answer)
		}
		if err := alice.WaitForText(markdown, "y\n", liveWithin); err != nil {
			t.Fatalf("bob's edit through B's API did not reach alice's editor on A live within %v: %v; %s",
				liveWithin, err, pair.roomCloses(t, artifactID))
		}
		pair.requireConnected(t, artifactID, "alice on A", alice, "after bob's edit")
		pair.requireNoRoomCloses(t, artifactID)
	})

	t.Run("two hundred alternating keystrokes fail no room and run no lock-waiting compaction", func(t *testing.T) {
		_, artifactID := pair.a.createIssueIn(t, project, "Taking turns", "x")
		typists := []*typist{
			{who: "alice on A", login: "alice", process: pair.a, text: "a"},
			{who: "bob on B", login: "bob", process: pair.b, text: "b"},
		}
		typists[0].editor = pair.openSyncedEditor(t, pair.a, "alice", artifactID, "x\n")
		typists[1].editor = pair.openSyncedEditor(t, pair.b, "bob", artifactID, "x\n")
		const keystrokes = 200
		var stopped error
		typed := 0
		for ; typed < keystrokes && stopped == nil; typed++ {
			stopped = pair.keystroke(t, artifactID, typists[typed%2])
		}
		countersA, countersB := pair.a.roomCounters(t, artifactID), pair.b.roomCounters(t, artifactID)
		t.Logf("after %d keystrokes: A %+v, B %+v", typed, countersA, countersB)
		if countersA.RoomFailures+countersA.LockWaitingCompactions+countersB.RoomFailures+countersB.LockWaitingCompactions != 0 {
			t.Errorf("finding 7: %d alternating keystrokes failed rooms of the document and ran lock-waiting compactions: on A %d room failures and %d lock-waiting compactions, on B %d and %d; want none on either",
				typed, countersA.RoomFailures, countersA.LockWaitingCompactions, countersB.RoomFailures, countersB.LockWaitingCompactions)
		}
		for _, typing := range typists {
			if disconnected := typing.disconnected(); disconnected != "" {
				t.Errorf("%s during the session and had to reconnect", disconnected)
			}
		}
		if stopped != nil {
			t.Errorf("the session stopped after %d keystrokes: %v", typed, stopped)
		}
		pair.requireNoRoomCloses(t, artifactID)
		if t.Failed() {
			return
		}
		alice, bob := typists[0].editor, typists[1].editor
		testwait.Until(t, fmt.Sprintf("both editors to hold %d keystrokes of each", keystrokes/2), func() (string, bool) {
			seenByAlice, seenByBob := markdown(alice), markdown(bob)
			if seenByAlice == seenByBob && strings.Count(seenByAlice, "a") == keystrokes/2 && strings.Count(seenByAlice, "b") == keystrokes/2 {
				return "", true
			}
			if err := alice.AskForDocument(); err != nil {
				t.Fatalf("ask A's room for the document: %v", err)
			}
			if err := bob.AskForDocument(); err != nil {
				t.Fatalf("ask B's room for the document: %v", err)
			}
			return fmt.Sprintf("alice on A has %q, bob on B has %q", seenByAlice, seenByBob), false
		})
	})

	t.Run("alternating typists within the debounce make one version credited to the last typist", func(t *testing.T) {
		issueKey, artifactID := pair.a.createIssueIn(t, project, "One burst", "x")
		waitForSettlementOwed(t, pair.database, artifactID, false)
		baseline := latestSeq(t, pair, issueKey)
		typists := []*typist{
			{who: "alice on A", login: "alice", process: pair.a, text: "a"},
			{who: "bob on B", login: "bob", process: pair.b, text: "b"},
		}
		typists[0].editor = pair.openSyncedEditor(t, pair.a, "alice", artifactID, "x\n")
		typists[1].editor = pair.openSyncedEditor(t, pair.b, "bob", artifactID, "x\n")
		for keystroke := range 6 {
			if err := pair.keystroke(t, artifactID, typists[keystroke%2]); err != nil {
				t.Fatalf("keystroke %d: %v", keystroke+1, err)
			}
		}
		lastTypist := typists[1]
		burst := time.Now()
		deadline := burst.Add(15 * time.Second)
		for (settlementOwed(t, pair.database, artifactID) || len(versionActorsSince(t, pair, issueKey, baseline)) == 0) && time.Now().Before(deadline) {
			time.Sleep(50 * time.Millisecond)
		}
		actors := versionActorsSince(t, pair, issueKey, baseline)
		t.Logf("%v after the burst: versions credited to %+v; settlement owed: %t", time.Since(burst), actors, settlementOwed(t, pair.database, artifactID))
		if len(actors) != 1 || actors[0].Kind != "user" || actors[0].ID != lastTypist.login {
			t.Errorf("six alternating keystrokes within the settle delay made %d versions, credited to %+v; want one version, credited to %s, the last typist",
				len(actors), actors, lastTypist.login)
		}
		for _, typing := range typists {
			if disconnected := typing.disconnected(); disconnected != "" {
				t.Errorf("%s during the burst", disconnected)
			}
		}
	})
}

func (p *dispatchProcess) patchIssueStatus(t *testing.T, issueKey, status string) {
	t.Helper()
	p.call(t, http.MethodPatch, "/api/v1/issues/"+issueKey, fmt.Sprintf(`{"status":%q}`, status), http.StatusOK)
}

func requireEnded(t *testing.T, editor *docstest.Peer, what string, process *dispatchProcess) {
	t.Helper()
	select {
	case <-editor.Ended:
	case <-testwait.Context(t).Done():
		t.Fatalf("%s: the socket stayed open.\nThat process's output:\n%s", what, process.Output.String())
	}
}

func reconnectWithScope(t *testing.T, process *dispatchProcess, login, artifactID, scope, what string) *docstest.Peer {
	t.Helper()
	editor, err := process.reconnectEditor(t, login, artifactID)
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	if granted := authenticateEditor(t, editor); granted != scope {
		t.Fatalf("%s: the room granted %q, want %q", what, granted, scope)
	}
	return editor
}

// Spec item 2: closing or reopening an issue changes every process's copy of its documents at
// once. A tab on the process that did not take the request is closed with the others and comes
// back with the scope the issue now allows; an update sent on the closed issue is not stored.
//
// Neither tab's connect stores anything - its sync changes nothing in the room it joins, and a
// transaction that changes nothing commits no update - so both rooms stand at the stored head
// when the issue closes: what closes their sockets, if anything does, is the close.
func TestClosingAndReopeningAnIssueChangesEveryProcessesRooms(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	pair := startPair(t, nil)
	project := uniqueProjectKey(t, "SHUT")
	pair.a.createProject(t, project, "Closed across processes")
	issueKey, artifactID := pair.b.createIssueIn(t, project, "Closed on the other process", "before")

	bob := pair.openSyncedEditor(t, pair.b, "bob", artifactID, "before\n")
	alice := pair.openSyncedEditor(t, pair.a, "alice", artifactID, "before\n")
	if scope := authenticateEditor(t, alice); scope != "read-write" {
		t.Fatalf("alice's tab on A on an open issue was granted %q, want read-write", scope)
	}
	bobEndedBeforeClose := peerEnded(bob)

	pair.b.patchIssueStatus(t, issueKey, "done")
	requireEnded(t, alice,
		"closing the issue through B left alice's tab on A connected to a room that still takes edits on the closed issue", pair.a)
	if bobEndedBeforeClose {
		t.Fatalf("bob's tab on B was disconnected before the close (close code %d), so the close cannot be shown closing it; %s",
			bob.CloseCode(), pair.roomCloses(t, artifactID))
	}
	requireEnded(t, bob, "closing the issue through B left bob's tab on B connected", pair.b)

	alice = reconnectWithScope(t, pair.a, "alice", artifactID, "readonly", "alice's tab on A, reconnected after the close")
	bob = reconnectWithScope(t, pair.b, "bob", artifactID, "readonly", "bob's tab on B, reconnected after the close")
	closedHead := storedHead(t, pair, artifactID)
	if err := typeAtEnd(alice, "zzz"); err != nil {
		t.Fatalf("alice's keystroke on the closed issue: %v", err)
	}
	held, err := roomRendering(t, alice)
	if err != nil {
		t.Fatalf("read A's room after alice's keystroke on the closed issue: %v", err)
	}
	if strings.Contains(held, "zzz") {
		t.Errorf("A's room took alice's keystroke on the closed issue: it holds %q", held)
	}
	if head := storedHead(t, pair, artifactID); head != closedHead {
		t.Errorf("the document moved from update %d to %d after the close: an update on a closed issue was stored", closedHead, head)
	}

	pair.a.patchIssueStatus(t, issueKey, "todo")
	requireEnded(t, alice, "reopening the issue through A left alice's read-only tab on A connected", pair.a)
	requireEnded(t, bob,
		"reopening the issue through A left bob's read-only tab on B connected, so it cannot edit the reopened issue", pair.b)
	alice = reconnectWithScope(t, pair.a, "alice", artifactID, "read-write", "alice's tab on A, reconnected after the reopen")
	bob = reconnectWithScope(t, pair.b, "bob", artifactID, "read-write", "bob's tab on B, reconnected after the reopen")
	for _, edit := range []struct {
		who    string
		editor *docstest.Peer
		text   string
	}{{"alice on A", alice, "typed-a"}, {"bob on B", bob, "typed-b"}} {
		if err := typeAtEnd(edit.editor, edit.text); err != nil {
			t.Fatalf("%s's keystroke on the reopened issue: %v", edit.who, err)
		}
		pair.waitStoredHolds(t, artifactID, edit.text, 5*time.Second, edit.who+"'s keystroke on the reopened issue")
	}
}

type documentAsk struct {
	ID      string      `json:"id"`
	BlockID *string     `json:"block_id"`
	Author  model.Actor `json:"author"`
}

func (p *dispatchProcess) askOfBlock(t *testing.T, issueKey, blockID string) (documentAsk, bool) {
	t.Helper()
	answer := p.call(t, http.MethodGet, "/api/v1/issues/"+issueKey+"/asks", "", http.StatusOK)
	var asks []documentAsk
	if err := json.Unmarshal(answer, &asks); err != nil {
		t.Fatalf("decode the document's asks: %v: %s", err, answer)
	}
	for _, ask := range asks {
		if ask.BlockID != nil && *ask.BlockID == blockID {
			return ask, true
		}
	}
	return documentAsk{}, false
}

func (p *dispatchProcess) readAsk(t *testing.T, askID string) model.Ask {
	t.Helper()
	answer := p.call(t, http.MethodGet, "/api/v1/asks/"+askID, "", http.StatusOK)
	var read struct {
		Ask model.Ask `json:"ask"`
	}
	if err := json.Unmarshal(answer, &read); err != nil {
		t.Fatalf("decode the ask: %v: %s", err, answer)
	}
	return read.Ask
}

func requireAskWithdrawn(t *testing.T, p *dispatchProcess, issueKey, askID, when string) {
	t.Helper()
	ask := p.readAsk(t, askID)
	if ask.State != "resolved" || ask.Resolution == nil || ask.Resolution.Kind != "withdrawn" ||
		ask.Resolution.Reason != "Withdrawn by the close of "+issueKey+"." {
		t.Fatalf("%s: the ask reads %s with resolution %+v, want it withdrawn by the close of %s", when, ask.State, ask.Resolution, issueKey)
	}
}

func (p *dispatchProcess) newestVersionNumber(t *testing.T, artifactID string) int {
	t.Helper()
	answer := p.call(t, http.MethodGet, "/api/v1/artifacts/"+artifactID, "", http.StatusOK)
	var artifact struct {
		Versions []struct {
			Number int `json:"number"`
		} `json:"versions"`
	}
	if err := json.Unmarshal(answer, &artifact); err != nil {
		t.Fatalf("decode the document: %v: %s", err, answer)
	}
	newest := 0
	for _, version := range artifact.Versions {
		newest = max(newest, version.Number)
	}
	return newest
}

func (p *dispatchProcess) readVersionMarkdown(t *testing.T, artifactID string, number int) string {
	t.Helper()
	answer := p.call(t, http.MethodGet, "/api/v1/artifacts/"+artifactID+"/versions/"+strconv.Itoa(number), "", http.StatusOK)
	var version struct {
		Markdown string `json:"markdown"`
	}
	if err := json.Unmarshal(answer, &version); err != nil {
		t.Fatalf("decode version %d of the document: %v: %s", number, err, answer)
	}
	return version.Markdown
}

const closingAskSpec = "Context\n\n:::ask{#ship-it urgency=\"med\" multiple=\"false\"}\nShip it?\n\n- Yes: Now.\n- No: Later.\n:::\n"

const closingAskResolved = `#ship-it urgency="med" multiple="false" state="resolved"`

const closedSettlementWithin = 4 * time.Minute

const multiprocessResumptionPeriod = 5 * time.Second

func fastSettlementResumption() map[string]string {
	return map[string]string{"DISPATCH_TEST_SETTLEMENT_RESUME_PERIOD": multiprocessResumptionPeriod.String()}
}

func agePendingSettlement(t *testing.T, pair *dispatchPair, artifactID string) bool {
	t.Helper()
	aged, err := pair.database.Pool.Exec(t.Context(), `
		update doc_settlements_pending set marked_at = now() - interval '2 minutes' where artifact_id = $1
	`, artifactID)
	if err != nil {
		t.Fatalf("age the document's pending settlement: %v", err)
	}
	return aged.RowsAffected() == 1
}

type closingAskIssue struct {
	key, artifactID, askID string
	bob                    *docstest.Peer
}

func openClosingAskIssue(t *testing.T, pair *dispatchPair, project, title string) closingAskIssue {
	t.Helper()
	registerOtherBuild(t, context.Background(), pair.databaseURL(t), earlierBuildStamp, "")
	issueKey, artifactID := pair.a.createIssueIn(t, project, title, closingAskSpec)
	var askID string
	for deadline := time.Now().Add(10 * time.Second); askID == ""; time.Sleep(50 * time.Millisecond) {
		if ask, found := pair.a.askOfBlock(t, issueKey, "ship-it"); found {
			askID = ask.ID
		} else if time.Now().After(deadline) {
			t.Fatalf("A's settlement never made an ask of the spec's ask block:\nA:\n%s", pair.a.Output.String())
		}
	}
	waitForSettlementOwed(t, pair.database, artifactID, false)
	if ask := pair.b.readAsk(t, askID); ask.State != "open" {
		t.Fatalf("the decision's ask reads %s before the close, want open", ask.State)
	}

	pair.waitStoredHolds(t, artifactID, `#ship-it urgency="med" multiple="false" state="open"`, 5*time.Second,
		"A's settlement's write of the ask block open")
	bob := pair.openSyncedEditor(t, pair.b, "bob", artifactID, storedText(t, pair, artifactID))
	if scope := authenticateEditor(t, bob); scope != "read-write" {
		t.Fatalf("bob's tab on B on an open issue was granted %q, want read-write", scope)
	}
	if err := typeAtEnd(bob, " late"); err != nil {
		t.Fatalf("bob's keystroke before the close: %v", err)
	}
	pair.waitStoredHolds(t, artifactID, "Context late", 5*time.Second, "bob's keystroke before the close")
	if peerEnded(bob) {
		t.Fatalf("bob's tab on B was disconnected before the close (close code %d), so the close cannot be shown closing it; %s",
			bob.CloseCode(), pair.roomCloses(t, artifactID))
	}
	return closingAskIssue{key: issueKey, artifactID: artifactID, askID: askID, bob: bob}
}

func (p *dispatchPair) waitForNoSettlementOwedWithin(t *testing.T, artifactID string, within time.Duration, what string) {
	t.Helper()
	deadline := time.Now().Add(within)
	for settlementOwed(t, p.database, artifactID) {
		if time.Now().After(deadline) {
			t.Fatalf("%s still owes a settlement %v later; the resumptions armed it at %v on A and at %v on B:\n%s",
				what, within, p.a.roomCounters(t, artifactID).SettlementResumptions, p.b.roomCounters(t, artifactID).SettlementResumptions, p.buffers())
		}
		time.Sleep(500 * time.Millisecond)
	}
}

func decodeAuthors(t *testing.T, version int, authors string) []model.Actor {
	t.Helper()
	var credited []model.Actor
	if err := json.Unmarshal([]byte(authors), &credited); err != nil {
		t.Fatalf("decode the authors of version %d: %v: %s", version, err, authors)
	}
	return credited
}

// The issue's close withdraws its open ask and freezes every process's room of its spec, and
// neither undoes the other; its reopen brings both back.
//
// A process of another build is registered beside the pair (openClosingAskIssue), so the ask's
// state is kept in its block as the release before keeps it. Bob's
// tab on B holds the spec, whose ask block is an open ask, and his keystroke there is
// stored, which arms B's settlement of it. The issue closes through A, which settles the issue's
// documents before it closes the issue (settleIssueBeforeClose, in the api package), so the
// keystroke is saved before the close, by that settlement or by B's own, in a version that
// credits bob. B's room closes and bob reconnects read-only; the ask reads withdrawn and the
// block resolved. The close's write of the block resolved leaves the spec owing a settlement, and
// the spec settles while the issue is closed, as an open issue's document does: the version it
// writes is past the one the close left and holds bob's keystroke and the block resolved. That
// version credits no one, because its one change is the close's write, and an ask-state write
// credits no one (WriteIssueAskStates, docs/ask_lifecycle.go). The ask still reads withdrawn on
// both processes. The reopen goes through B: the ask reads open again, bob's read-only tab is
// closed and reconnects writable, his keystroke is stored, and the settlement the reopened
// document owes leaves the ask open.
func TestClosingAnIssueOnOneProcessWithdrawsItsAskAndFreezesTheOtherProcessesRoomUntilItsReopen(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	const settleDelay = 2 * time.Second
	pair := newPair(t)
	pair.startSettling(t, fastSettlementResumption(), settleDelay, settleDelay)
	project := uniqueProjectKey(t, "WDRN")
	pair.a.createProject(t, project, "Asks of a closed issue across processes")
	issue := openClosingAskIssue(t, pair, project, "Closed with an open ask")
	issueKey, artifactID, askID, bob := issue.key, issue.artifactID, issue.askID, issue.bob

	pair.a.patchIssueStatus(t, issueKey, "done")
	versionBefore, markdownBefore, authorsBefore := latestVersion(t, pair.database, artifactID)
	if !strings.Contains(markdownBefore, "Context late") ||
		!slices.ContainsFunc(decodeAuthors(t, versionBefore, authorsBefore), model.Actor{Kind: "user", ID: "bob"}.SameAs) {
		t.Fatalf("version %d, the one the close left, does not hold bob's keystroke credited to him: it credits %s and reads:\n%s",
			versionBefore, authorsBefore, markdownBefore)
	}
	requireEnded(t, bob, "closing the issue through A left bob's tab on B connected", pair.b)
	bob = reconnectWithScope(t, pair.b, "bob", artifactID, "readonly", "bob's tab on B, reconnected after the close")
	requireAskWithdrawn(t, pair.b, issueKey, askID, "after the close")
	requireClosedText := func(what, text string) {
		t.Helper()
		if !strings.Contains(text, "Context late") || !strings.Contains(text, closingAskResolved) {
			t.Fatalf("%s of the closed issue does not hold bob's keystroke and the ask block resolved:\n%s", what, text)
		}
	}
	room, err := roomRendering(t, bob)
	if err != nil {
		t.Fatalf("read B's room after the close: %v", err)
	}
	requireClosedText("B's room", room)
	agePendingSettlement(t, pair, artifactID)
	pair.waitForNoSettlementOwedWithin(t, artifactID, closedSettlementWithin, "the closed issue's spec")
	version, markdown, authors := latestVersion(t, pair.database, artifactID)
	if version <= versionBefore {
		t.Fatalf("the closed issue's spec owes no settlement, yet its latest version is %d, the one the close left", version)
	}
	requireClosedText(fmt.Sprintf("version %d", version), markdown)
	if credited := decodeAuthors(t, version, authors); len(credited) != 0 {
		t.Fatalf("version %d, which the closed issue's settlement wrote of the close's write alone, credits %s, want no one", version, authors)
	}
	requireAskWithdrawn(t, pair.a, issueKey, askID, "once the closed issue's spec settled")
	requireAskWithdrawn(t, pair.b, issueKey, askID, "once the closed issue's spec settled")
	requireClosedText("the stored document", storedText(t, pair, artifactID))

	pair.b.patchIssueStatus(t, issueKey, "todo")
	if ask := pair.a.readAsk(t, askID); ask.State != "open" || ask.Resolution != nil {
		t.Fatalf("the reopen left the ask %s with resolution %+v, want it open again with none", ask.State, ask.Resolution)
	}
	requireEnded(t, bob, "reopening the issue through B left bob's read-only tab on B connected", pair.b)
	bob = reconnectWithScope(t, pair.b, "bob", artifactID, "read-write", "bob's tab on B, reconnected after the reopen")
	if reopened, err := roomRendering(t, bob); err != nil || !strings.Contains(reopened, `#ship-it urgency="med" multiple="false" state="open"`) {
		t.Fatalf("B's room of the reopened issue does not hold the ask block open (%v):\n%s", err, reopened)
	}
	if err := typeAtEnd(bob, " again"); err != nil {
		t.Fatalf("bob's keystroke on the reopened issue: %v", err)
	}
	pair.waitStoredHolds(t, artifactID, "Context late again", 5*time.Second, "bob's keystroke on the reopened issue")
	waitForSettlementOwed(t, pair.database, artifactID, false)
	if ask := pair.b.readAsk(t, askID); ask.State != "open" {
		t.Fatalf("the reopened document's settlement left the ask %s, want open", ask.State)
	}
}

// A closed issue's document settles on the running servers as an open issue's does, with nobody
// opening it again.
//
// A process of another build is registered beside the pair (openClosingAskIssue), whose pages the
// close writes the withdrawn ask's attributes into the spec for; on a fleet of one build the close
// writes the ones a version keeps, one version that changes only the server-owned attributes of the
// ask's block (R3). Bob's keystroke in his tab on
// B is stored, and the issue closes through A. The close settles the spec first, so the keystroke
// is in the version the close leaves; the close's withdrawal of the decision's ask then writes the
// block resolved, which leaves the spec owing a settlement, and the close closes B's room. Nothing
// opens the spec after that. The close's own write arms the settlement on A a settle delay later,
// unless A's close of its room stops that timer first; then a resumption pass arms it, on
// whichever process holds that period's lease. Which of the two arms it is a race this test does
// not decide, so it does not prove the resumption on its own: the docs package's tests drive that
// path (TestAClosedIssuesOwedSettlementCompletes and the bound's tests). Within
// closedSettlementWithin the pending row in the database is gone. The settlement that deletes it
// writes its version in the same transaction, so the newest version, read once through A's own
// API, is past the one the close left and holds bob's keystroke and the block resolved, and the
// ask still reads withdrawn on both processes.
func TestTheRunningServersSettleAClosedIssuesDocument(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	const settleDelay = 2 * time.Second
	pair := newPair(t)
	pair.startSettling(t, fastSettlementResumption(), settleDelay, settleDelay)
	project := uniqueProjectKey(t, "STLD")
	pair.a.createProject(t, project, "Closed issues' documents settle")
	issue := openClosingAskIssue(t, pair, project, "Settled while closed")

	closed := time.Now()
	pair.a.patchIssueStatus(t, issue.key, "done")
	before := pair.a.newestVersionNumber(t, issue.artifactID)
	if before == 0 {
		t.Fatalf("A reads no version of the spec after the close, so no version after it can be told from one before it")
	}
	if !settlementOwed(t, pair.database, issue.artifactID) {
		t.Fatalf("the close left the spec owing no settlement, so no settlement on the closed issue has anything to write")
	}
	requireAskWithdrawn(t, pair.a, issue.key, issue.askID, "after the close")
	agePendingSettlement(t, pair, issue.artifactID)

	pair.waitForNoSettlementOwedWithin(t, issue.artifactID, closedSettlementWithin, "the closed issue's spec")
	newest := pair.a.newestVersionNumber(t, issue.artifactID)
	if newest <= before {
		t.Fatalf("the closed issue's spec owes no settlement, yet A reads version %d as its newest, the close having left %d", newest, before)
	}
	if markdown := pair.a.readVersionMarkdown(t, issue.artifactID, newest); !strings.Contains(markdown, "Context late") || !strings.Contains(markdown, closingAskResolved) {
		t.Fatalf("version %d of the closed issue's spec, as A reads it, does not hold bob's keystroke and the ask block resolved:\n%s",
			newest, markdown)
	}
	requireAskWithdrawn(t, pair.a, issue.key, issue.askID, "once the closed issue's spec settled")
	requireAskWithdrawn(t, pair.b, issue.key, issue.askID, "once the closed issue's spec settled")
	t.Logf("the spec settled %v after the close; the resumptions armed it at %v on A and at %v on B", time.Since(closed),
		pair.a.roomCounters(t, issue.artifactID).SettlementResumptions, pair.b.roomCounters(t, issue.artifactID).SettlementResumptions)
}

// Spec item 3: an ask block keeps the author who wrote it, whichever process settles it.
//
// Bob writes an ask block in his tab on B, and B is killed (SIGKILL) before it settles - B's
// settle delay is ten minutes - so the settlement the document owes is left to the resumption on
// A. The pending row is made older than the resumption age (one minute) by SQL rather than by
// waiting it out, so A's next pass arms it.
//
// Alice edits the document through B after bob's block and before the kill. Without her, the
// latest edit source the pending row names is bob's, and at this row's first commit a settlement
// that does not know who introduced a block credits the block to that latest source (the
// fallback in askBlockSources.author), so the row would pass by coincidence with the author
// living only in B's memory. With her, that fallback names alice, and only an author recorded
// where A can read it names bob.
func TestAnAskBlockKeepsItsAuthorWhenAnotherProcessSettlesIt(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	pair := newPair(t)
	pair.startSettling(t, fastSettlementResumption(), 0, 10*time.Minute)
	project := uniqueProjectKey(t, "ASKA")
	pair.b.createProject(t, project, "Ask authors across processes")
	issueKey, artifactID := pair.b.createIssueIn(t, project, "Bob asks on B", "Intro.")

	bob := pair.openSyncedEditor(t, pair.b, "bob", artifactID, "Intro.\n")
	const blockID = "ask-bob-region"
	head := storedHead(t, pair, artifactID)
	appendMarkdown(t, bob, ":::ask{#"+blockID+` urgency="med" multiple="false"}`+"\nWhich region goes first?\n:::\n")
	pair.waitStoredPast(t, artifactID, head, 10*time.Second, "bob's ask block")
	if answer := pair.b.send(t, http.MethodPost, editPath(artifactID), editBody(t, "Intro.", "Intro, edited.", "", false), asUser("alice")); answer.status != http.StatusOK {
		t.Fatalf("alice's edit through B after bob's ask block: %v", answer)
	}
	if _, found := pair.b.askOfBlock(t, issueKey, blockID); found {
		t.Fatalf("B already settled bob's ask block, so no other process is left to settle it")
	}
	pair.b.kill(t)

	if !agePendingSettlement(t, pair, artifactID) {
		t.Fatalf("B left no pending settlement for the document, so there is nothing for A to resume")
	}
	const within = 150 * time.Second
	deadline := time.Now().Add(within)
	for {
		ask, found := pair.a.askOfBlock(t, issueKey, blockID)
		if found {
			if ask.Author.Kind != "user" || ask.Author.ID != "bob" {
				t.Fatalf("A's resumed settlement made the ask of bob's block with author %+v, want bob (user), who wrote it on B; A's resumptions armed the document's settlement at %v",
					ask.Author, pair.a.roomCounters(t, artifactID).SettlementResumptions)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("A made no ask of bob's block within %v of the settlement becoming due for resumption:\n%s", within, pair.a.Output.String())
		}
		time.Sleep(500 * time.Millisecond)
	}
}

type backgroundRequest struct {
	answered chan httpAnswer
	failed   chan error
}

func (p *dispatchProcess) requestInBackground(method, path, body string, header http.Header) backgroundRequest {
	pending := backgroundRequest{answered: make(chan httpAnswer, 1), failed: make(chan error, 1)}
	go func() {
		answer, err := p.trySend(method, path, body, header)
		if err != nil {
			pending.failed <- err
			return
		}
		pending.answered <- answer
	}()
	return pending
}

func (pending backgroundRequest) await(t *testing.T, within time.Duration, what string, process *dispatchProcess) httpAnswer {
	t.Helper()
	select {
	case answer := <-pending.answered:
		return answer
	case err := <-pending.failed:
		t.Fatalf("%s: %v", what, err)
	case <-time.After(within):
		t.Fatalf("%s: no answer within %v:\n%s", what, within, process.Output.String())
	}
	return httpAnswer{}
}

const (
	agentRowSpec     = "Intro.\n\nThe pear is ripe.\n\nOutro."
	agentRowWithoutP = "Intro.\n\nOutro.\n"
)

type lostEditAnswer struct {
	Code         string        `json:"code"`
	Participants []model.Actor `json:"participants"`
	LostOps      *[]int        `json:"lost_ops"`
}

func decodeLostEdit(t *testing.T, answer httpAnswer) lostEditAnswer {
	t.Helper()
	var decoded lostEditAnswer
	if err := json.Unmarshal(answer.body, &decoded); err != nil {
		t.Fatalf("decode the edit's answer: %v: %v", err, answer)
	}
	return decoded
}

// Spec item 4: an agent's write through one process sees what a person on the other process
// typed before it, and its lost-edit check judges against every process. Bob's tab is on B, with a
// second tab of his there that shows when B's room has applied his delete; A holds no room of
// the document, so the agent's write forks it from the store. Each case has its own document.
func TestAnAgentWriteSeesEditsInFlightOnTheOtherProcess(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	pair := startPair(t, map[string]string{"DISPATCH_TEST_ROOM_QUERY_DEADLINE": clock.DeadlineAt(testwait.GiveUpAt(t)).String()})
	project := uniqueProjectKey(t, "AGNT")
	pair.b.createProject(t, project, "Agent writes across processes")

	open := func(t *testing.T, title string) (artifactID string, bob, bobsOtherTab *docstest.Peer) {
		t.Helper()
		_, artifactID = pair.b.createIssueIn(t, project, title, agentRowSpec)
		waitForSettlementOwed(t, pair.database, artifactID, false)
		want := pair.b.documentText(t, artifactID)
		bob = pair.openSyncedEditor(t, pair.b, "bob", artifactID, want)
		bobsOtherTab = pair.openSyncedEditor(t, pair.b, "bob", artifactID, want)
		if pair.a.holdsRoom(t, artifactID) {
			t.Fatalf("A holds a room of the document before the agent writes, so its write would not be the cold fork this case is about")
		}
		return artifactID, bob, bobsOtherTab
	}
	deleteP := func(t *testing.T, artifactID string, bob, bobsOtherTab *docstest.Peer, want string) {
		t.Helper()
		deleteParagraph(t, bob, "pear")
		if err := bobsOtherTab.WaitForText(markdown, want, liveWithin); err != nil {
			t.Fatalf("B's room never showed bob's delete of P to his other tab: %v; %s", err, pair.roomCloses(t, artifactID))
		}
	}

	t.Run("before the fork: an edit into a paragraph deleted on the other process is refused", func(t *testing.T) {
		artifactID, bob, bobsOtherTab := open(t, "Deleted before the agent forks")
		pair.b.holdPersistenceUntilFlush(t, artifactID)
		deleted := time.Now()
		deleteP(t, artifactID, bob, bobsOtherTab, agentRowWithoutP)
		answer := pair.a.send(t, http.MethodPost, editPath(artifactID), editBody(t, "pear", "plum", "", true), asAgent())
		t.Logf("the agent's edit through A answered %v after bob's delete", time.Since(deleted))
		if released := pair.b.roomCounters(t, artifactID).FlushReleasedHolds; released != 1 {
			t.Errorf("A's flush ended B's hold of bob's delete %d times, want once: the delete was not still unstored when A asked B for its updates, so this case checked no edit in flight", released)
		}
		if answer.status == http.StatusOK {
			t.Fatalf("the agent's edit through A of a paragraph bob had already deleted on B answered 200: A forked the document from a store that did not hold the delete B's room had applied (its append was held until A's flush asked for it), so the write landed in a deleted paragraph; want 404 TARGET_NOT_FOUND. Answer: %v", answer)
		}
		if answer.status != http.StatusNotFound || answer.code() != "TARGET_NOT_FOUND" {
			t.Fatalf("the agent's edit of a paragraph bob had deleted on B answered %v, want 404 TARGET_NOT_FOUND", answer)
		}
	})

	t.Run("while the write is open: a delete on the other process refuses it with its participants", func(t *testing.T) {
		artifactID, bob, bobsOtherTab := open(t, "Deleted while the agent writes")
		head := storedHead(t, pair, artifactID)
		pair.a.armLiveWritePause(t, artifactID, docs.PauseAfterFirstAppend)
		write := pair.a.requestInBackground(http.MethodPost, editPath(artifactID), editBody(t, "pear", "pear tart", "", true), asAgent())
		pair.a.awaitLiveWriteParked(t, artifactID, docs.PauseAfterFirstAppend)
		deleteP(t, artifactID, bob, bobsOtherTab, agentRowWithoutP)
		if moved := storedHead(t, pair, artifactID); moved != head {
			t.Fatalf("the document moved from update %d to %d while the agent's write held its lock, so bob's delete is not the update in flight this case is about", head, moved)
		}
		if !pair.a.releaseLiveWritePause(t, artifactID, docs.PauseAfterFirstAppend) {
			t.Fatalf("the release found no write parked")
		}
		answer := write.await(t, 30*time.Second, "the agent's edit through A, after its release", pair.a)
		decoded := decodeLostEdit(t, answer)
		if answer.status != http.StatusConflict || decoded.Code != "EDIT_LOST_TO_CONCURRENT_CHANGE" {
			t.Fatalf("the agent's write into P through A, which bob deleted on B while the write was open, answered %v; want 409 EDIT_LOST_TO_CONCURRENT_CHANGE naming bob: the write's check judged a fork that never saw B's room, so the paragraph it wrote into reads as alive", answer)
		}
		if !slices.ContainsFunc(decoded.Participants, func(actor model.Actor) bool { return actor.Kind == "user" && actor.ID == "bob" }) {
			t.Errorf("the lost-edit refusal names participants %+v; want bob, connected on B, among them", decoded.Participants)
		}
		deadline := time.Now().Add(5 * time.Second)
		for strings.Contains(pair.a.documentText(t, artifactID), "pear") {
			if time.Now().After(deadline) {
				t.Fatalf("bob's delete was not stored within 5 s of the refused write rolling back: the document reads %q", pair.a.documentText(t, artifactID))
			}
			time.Sleep(20 * time.Millisecond)
		}
	})

	t.Run("after the commit: a delete on the other process is reported in lost_ops", func(t *testing.T) {
		artifactID, bob, bobsOtherTab := open(t, "Deleted before the agent publishes")
		const earlier = "Intro, first.\n\nThe pear is ripe.\n\nOutro.\n"
		if answer := pair.a.send(t, http.MethodPost, editPath(artifactID), editBody(t, "Intro.", "Intro, first.", "", true), asAgent()); answer.status != http.StatusOK {
			t.Fatalf("the agent's earlier write through A: %v", answer)
		}
		var evicted time.Time
		if err := bobsOtherTab.WaitForText(markdown, earlier, liveWithin); err != nil {
			if !peerEnded(bobsOtherTab) {
				t.Fatalf("the agent's earlier write through A reached neither bob's tab on B nor closed it within %v: %v", liveWithin, err)
			}
			evicted = time.Now()
			t.Logf("the earlier write closed B's room (bob's tab: close code %d); bob's tabs reconnect", bobsOtherTab.CloseCode())
			bob = pair.reconnectSynced(t, pair.b, "bob", artifactID)
			bobsOtherTab = pair.reconnectSynced(t, pair.b, "bob", artifactID)
			deadline := time.Now().Add(5 * time.Second)
			for pair.a.holdsRoom(t, artifactID) {
				if time.Now().After(deadline) {
					t.Fatalf("A still holds the room the earlier write's publish loaded, so the judged write would not fork cold")
				}
				time.Sleep(10 * time.Millisecond)
			}
		}
		pair.a.armLiveWritePause(t, artifactID, docs.PauseAfterCommit)
		write := pair.a.requestInBackground(http.MethodPost, editPath(artifactID), editBody(t, "pear", "pear tart", "", true), asAgent())
		pair.a.awaitLiveWriteParked(t, artifactID, docs.PauseAfterCommit)
		pair.b.holdPersistence(t, artifactID, 300*time.Millisecond)
		deleteP(t, artifactID, bob, bobsOtherTab, "Intro, first.\n\nOutro.\n")
		if !evicted.IsZero() {
			if spent := time.Since(evicted); spent >= 1500*time.Millisecond {
				t.Fatalf("the judged write and bob's delete took %v of B's two-second eviction window, so B's room may close before the write is judged; this case measured nothing", spent)
			}
		}
		if !pair.a.releaseLiveWritePause(t, artifactID, docs.PauseAfterCommit) {
			t.Fatalf("the release found no write parked")
		}
		answer := write.await(t, 30*time.Second, "the agent's edit through A, after its release", pair.a)
		if answer.status != http.StatusOK {
			t.Fatalf("the agent's committed write answered %v, want 200 with lost_ops", answer)
		}
		decoded := decodeLostEdit(t, answer)
		if decoded.LostOps == nil || !slices.Equal(*decoded.LostOps, []int{0}) {
			got := "null"
			if decoded.LostOps != nil {
				got = fmt.Sprint(*decoded.LostOps)
			}
			t.Fatalf("the agent's write into P, which bob deleted on B after it committed and before it published, answered 200 with lost_ops %s; want [0], its one operation: the loss was judged on A's room alone, which never receives B's delete. Answer: %v", got, answer)
		}
	})
}

func (p *dispatchPair) reconnectSynced(t *testing.T, process *dispatchProcess, login, artifactID string) *docstest.Peer {
	t.Helper()
	before := storedHead(t, p, artifactID)
	editor, err := process.reconnectEditor(t, login, artifactID)
	if err != nil {
		t.Fatalf("%v:\n%s", err, process.Output.String())
	}
	if head := storedHead(t, p, artifactID); head != before {
		t.Fatalf("the document moved from update %d to %d while %s's tab reconnected on %s: a sync that changes nothing stores nothing, so something else wrote the document",
			before, head, login, p.name(process))
	}
	return editor
}

// Spec item 5: a read never returns text older than the store holds, whichever process serves it.
func TestAReadOnTheOtherProcessIsNeverOlderThanTheStore(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	pair := startPair(t, nil)
	project := uniqueProjectKey(t, "READ")
	pair.a.createProject(t, project, "Reads across processes")

	t.Run("a read on B right after each write on A shows it and its token passes the next conditional write", func(t *testing.T) {
		_, artifactID := pair.a.createIssueIn(t, project, "Written on A, read on B", "v0")
		bob := pair.openSyncedEditor(t, pair.b, "bob", artifactID, "v0\n")
		_, token := pair.a.textAndToken(t, artifactID)
		reconnects := 0
		for write := 1; write <= 50; write++ {
			before, after := fmt.Sprintf("v%d", write-1), fmt.Sprintf("v%d", write)
			if peerEnded(bob) {
				reconnects++
				bob = pair.reconnectSynced(t, pair.b, "bob", artifactID)
			}
			answer := pair.a.send(t, http.MethodPost, editPath(artifactID), editBody(t, before, after, token, false), asUser("alice"))
			if answer.status != http.StatusOK {
				t.Fatalf("write %d through A, conditional on the token of the read B served after write %d, answered %v: that read's token was not the stored document's",
					write, write-1, answer)
			}
			read, readToken := pair.b.textAndToken(t, artifactID)
			if read != after+"\n" {
				t.Fatalf("read %d on B, sent the moment write %d through A answered 200, answered %q: older than the store, which holds %q. Bob's tab on B, which keeps B's room resident, reconnected %d times by then, as a browser whose room was closed does; %s",
					write, write, read, after+"\n", reconnects, pair.roomCloses(t, artifactID))
			}
			token = readToken
		}
	})

	t.Run("a mark placed by an editor on A is verified by a comment anchored through B", func(t *testing.T) {
		issueKey, artifactID := pair.b.createIssueIn(t, project, "Marked on A, anchored through B", "The quick brown fox")
		bob := pair.openSyncedEditor(t, pair.b, "bob", artifactID, "The quick brown fox\n")
		pair.b.armLiveWritePause(t, artifactID, docs.PauseAfterCommit)
		write := pair.b.requestInBackground(http.MethodPost, editPath(artifactID), editBody(t, "brown", "red", "", false), asUser("carol"))
		pair.b.awaitLiveWriteParked(t, artifactID, docs.PauseAfterCommit)
		alice := pair.openSyncedEditor(t, pair.a, "alice", artifactID, "The quick red fox\n")
		markID := "mark-" + uniqueProjectKey(t, "M")
		head := storedHead(t, pair, artifactID)
		placeMark(t, alice, "alice", "quick", markID)
		pair.waitStoredPast(t, artifactID, head, 5*time.Second, "alice's mark")
		if !pair.b.releaseLiveWritePause(t, artifactID, docs.PauseAfterCommit) {
			t.Fatalf("the release found no write parked")
		}
		if answer := write.await(t, 30*time.Second, "carol's write through B, after its release", pair.b); answer.status != http.StatusOK {
			t.Fatalf("carol's write through B: %v", answer)
		}
		pair.requireConnected(t, artifactID, "bob on B", bob, "before the comment")
		body := fmt.Sprintf(`{"body":"why","anchor":{"artifact":%q,"mark_id":%q}}`, artifactID, markID)
		answer := pair.b.send(t, http.MethodPost, "/api/v1/issues/"+issueKey+"/comments", body, asUser("bob"))
		if answer.status != http.StatusCreated {
			t.Fatalf("bob's comment through B, anchored on the mark alice placed on A and the store holds, answered %v; want 201: B verified the mark against a room older than the store", answer)
		}
		var comment struct {
			Anchor struct {
				Quote string `json:"quote"`
			} `json:"anchor"`
		}
		if err := json.Unmarshal(answer.body, &comment); err != nil || comment.Anchor.Quote != "quick" {
			t.Fatalf("the comment's anchor quotes %q (%v), want %q: %v", comment.Anchor.Quote, err, "quick", answer)
		}
	})
}

func corruptHistory(t *testing.T, pair *dispatchPair, artifactID string) {
	t.Helper()
	ctx := context.Background()
	tx, err := pair.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the corruption: %v", err)
	}
	defer tx.Rollback(ctx)
	for _, statement := range []string{
		`delete from doc_checkpoints where artifact_id = $1`,
		`delete from doc_updates where artifact_id = $1 and version < (select max(version) from doc_updates where artifact_id = $1)`,
		`update doc_updates set update = decode('deadbeef', 'hex') where artifact_id = $1`,
	} {
		if _, err := tx.Exec(ctx, statement, artifactID); err != nil {
			t.Fatalf("corrupt the document's history: %s: %v", statement, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the corruption: %v", err)
	}
}

func rebuildPath(artifactID string) string {
	return "/api/v1/artifacts/" + artifactID + "/rebuild"
}

func (p *dispatchPair) resumedBetween(t *testing.T, artifactID string, from, to time.Time) []string {
	t.Helper()
	var resumed []string
	for _, process := range []*dispatchProcess{p.a, p.b} {
		for _, at := range process.roomCounters(t, artifactID).SettlementResumptions {
			if !at.Before(from) && at.Before(to) {
				resumed = append(resumed, p.name(process)+" at "+at.Format(time.RFC3339Nano))
			}
		}
	}
	return resumed
}

// Spec item 6: a rebuild, the settlement resumption, the conditional-edit queue and a write to a
// document no room holds behave across processes as on one. Every process here has a ten-minute
// settle delay, so no settlement runs inside the row: an owed settlement stays owed for the
// resumption to find, and no settlement loads a room.
func TestRebuildResumptionQueueAndColdWritesHoldAcrossProcesses(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	pair := newPair(t)
	pair.startSettling(t, fastSettlementResumption(), 10*time.Minute, 10*time.Minute)
	project := uniqueProjectKey(t, "MAIN")
	pair.a.createProject(t, project, "Maintenance across processes")

	t.Run("a rebuild through A refuses a document live on B", func(t *testing.T) {
		_, artifactID := pair.b.createIssueIn(t, project, "Live on B, rebuilt through A", "before")
		pair.openSyncedEditor(t, pair.b, "bob", artifactID, "before\n")
		corruptHistory(t, pair, artifactID)
		answer := pair.a.send(t, http.MethodPost, rebuildPath(artifactID), `{}`, asUser("alice"))
		if answer.status != http.StatusConflict || answer.code() != "DOCUMENT_LIVE" {
			t.Fatalf("a rebuild through A while bob's tab holds a room of the document on B answered %v; want 409 DOCUMENT_LIVE: A asked only its own rooms whether the document is live", answer)
		}
	})

	t.Run("two rebuilds at once through A and B: one runs and the other is refused", func(t *testing.T) {
		issueKey, artifactID := pair.a.createIssueIn(t, project, "Rebuilt twice", "before")
		if pair.a.holdsRoom(t, artifactID) || pair.b.holdsRoom(t, artifactID) {
			t.Fatalf("a process holds a room of the document, so a rebuild would be refused as live rather than meet the other rebuild")
		}
		corruptHistory(t, pair, artifactID)
		gate := lockIssue(t, pair.database, issueKey)
		throughA := pair.a.requestInBackground(http.MethodPost, rebuildPath(artifactID), `{}`, asUser("alice"))
		throughB := pair.b.requestInBackground(http.MethodPost, rebuildPath(artifactID), `{}`, asUser("alice"))
		t.Cleanup(func() {
			if t.Failed() {
				t.Logf("A's output:\n%s\nB's output:\n%s", pair.a.Output.String(), pair.b.Output.String())
			}
		})
		storetest.WaitForLockWaiters(t, gate, 2)
		if err := gate.Rollback(context.Background()); err != nil {
			t.Fatalf("release the issue's row: %v", err)
		}
		answers := []httpAnswer{
			throughA.await(t, 60*time.Second, "the rebuild through A", pair.a),
			throughB.await(t, 60*time.Second, "the rebuild through B", pair.b),
		}
		succeeded := 0
		for _, answer := range answers {
			if answer.status == http.StatusOK {
				succeeded++
			}
		}
		if succeeded != 1 || (answers[0].status != http.StatusConflict && answers[1].status != http.StatusConflict) {
			t.Fatalf("two rebuilds of one document at once answered %v through A and %v through B; want one 200 and one 409: the second replaced the history the first had just rebuilt, judged on a load from before it", answers[0], answers[1])
		}
	})

	t.Run("an owed settlement is resumed by one process per period", func(t *testing.T) {
		_, artifactID := pair.a.createIssueIn(t, project, "Owed and resumed", "before")
		pair.a.call(t, http.MethodPost, editPath(artifactID), editBody(t, "before", "after", "", false), http.StatusOK)
		waitForSettlementOwed(t, pair.database, artifactID, true)
		if !agePendingSettlement(t, pair, artifactID) {
			t.Fatal("the document left no pending settlement for the resumer")
		}
		period := multiprocessResumptionPeriod
		start := time.Now().Truncate(period).Add(period)
		end := start.Add(period)
		t.Logf("counting the resumptions of the document in the period from %s to %s", start.Format(time.TimeOnly), end.Format(time.TimeOnly))
		time.Sleep(time.Until(end) + 2*time.Second)
		resumed := pair.resumedBetween(t, artifactID, start, end)
		if len(resumed) != 1 {
			t.Fatalf("the processes' settlement resumptions armed the document's owed settlement %d times in one %v period, want once across both processes:\n%s",
				len(resumed), period, strings.Join(resumed, "\n"))
		}
	})

	t.Run("33 conditional edits across A and B: 32 queue and one answers 429 EDIT_QUEUE_FULL", func(t *testing.T) {
		_, artifactID := pair.a.createIssueIn(t, project, "Queued on both", "alpha")
		_, token := pair.a.textAndToken(t, artifactID)
		pair.a.armLiveWritePause(t, artifactID, docs.PauseAfterFirstAppend)
		first := pair.a.requestInBackground(http.MethodPost, editPath(artifactID), editBody(t, "alpha", "beta", token, false), asUser("alice"))
		pair.a.awaitLiveWriteParked(t, artifactID, docs.PauseAfterFirstAppend)
		const queued = 32
		later := make([]backgroundRequest, queued)
		for index := range later {
			process := pair.a
			if index%2 == 1 {
				process = pair.b
			}
			later[index] = process.requestInBackground(http.MethodPost, editPath(artifactID), editBody(t, "alpha", "gamma", token, false), asUser("alice"))
		}
		answered := make([]*httpAnswer, queued)
		refused := 0
		deadline := time.Now().Add(15 * time.Second)
		for refused == 0 && time.Now().Before(deadline) {
			for index, request := range later {
				if answered[index] != nil {
					continue
				}
				select {
				case answer := <-request.answered:
					answered[index] = &answer
					if answer.status == http.StatusTooManyRequests {
						refused++
					}
				case err := <-request.failed:
					t.Fatalf("conditional edit %d: %v", index+2, err)
				default:
				}
			}
			time.Sleep(20 * time.Millisecond)
		}
		if refused == 0 {
			t.Errorf("33 conditional edits of one document were in flight at once - the first parked holding it, 16 queued behind it on A and 16 on B - and none answered 429 EDIT_QUEUE_FULL within 15 s: each process held its own queue to 32, so the two together queued 33")
		}
		if !pair.a.releaseLiveWritePause(t, artifactID, docs.PauseAfterFirstAppend) {
			t.Fatalf("the release found no edit parked")
		}
		first.await(t, 60*time.Second, "the first conditional edit", pair.a)
		refused = 0
		for index, request := range later {
			answer := answered[index]
			if answer == nil {
				awaited := request.await(t, 60*time.Second, fmt.Sprintf("conditional edit %d", index+2), pair.a)
				answer = &awaited
			}
			if answer.status == http.StatusTooManyRequests {
				if answer.code() != "EDIT_QUEUE_FULL" {
					t.Errorf("conditional edit %d answered %v, want the 429 to be EDIT_QUEUE_FULL", index+2, answer)
				}
				refused++
			}
		}
		if refused != 1 {
			t.Errorf("%d of the 33 conditional edits answered 429 EDIT_QUEUE_FULL, want exactly one: 32 may queue across both processes", refused)
		}
	})

	t.Run("an agent write through A, which holds no room, leaves none resident there", func(t *testing.T) {
		_, artifactID := pair.b.createIssueIn(t, project, "Written cold", "before")
		if pair.a.holdsRoom(t, artifactID) {
			t.Fatalf("A holds a room of the document before the write, so the write would not be cold")
		}
		if answer := pair.a.send(t, http.MethodPost, editPath(artifactID), editBody(t, "before", "after", "", true), asAgent()); answer.status != http.StatusOK {
			t.Fatalf("the agent's write through A: %v", answer)
		}
		if pair.a.holdsRoom(t, artifactID) {
			t.Fatalf("an agent's write through A, which held no room of the document, left a room of it resident on A with no reader in it: the write's publish loaded the room from the store (audit finding 11); A's rooms: %q", pair.a.residentRooms(t))
		}
	})
}

// Plan D10: the answer to a document socket's upgrade names the process that serves it
// (X-Dispatch-Process, the pod name in production), which is how a two-pod production check
// records where each of its sockets landed. Both processes run on this host, and the binary
// reads its name from the host (no setting names it otherwise), so each must answer this host's
// name.
func TestEachDocumentSocketNamesItsServingProcess(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	pair := startPair(t, nil)
	hostname, err := os.Hostname()
	if err != nil || hostname == "" {
		t.Fatalf("read this host's name: %q %v", hostname, err)
	}
	project := uniqueProjectKey(t, "HOST")
	pair.a.createProject(t, project, "Serving processes")
	_, artifactID := pair.a.createIssueIn(t, project, "Served by both", "x")
	for _, process := range []*dispatchProcess{pair.a, pair.b} {
		editor := process.openEditorAs(t, "alice", artifactID, "x\n")
		switch served := servingProcess(editor); served {
		case hostname:
		case "":
			t.Errorf("the document socket's upgrade on %s carries no X-Dispatch-Process header; want the serving process's host name, %q. Upgrade header: %v",
				pair.name(process), hostname, editor.UpgradeHeader)
		default:
			t.Errorf("the document socket's upgrade on %s names %q as its serving process, want %q", pair.name(process), served, hostname)
		}
	}
}

type listenerRoute string

const (
	listenerRegistry listenerRoute = "GET /v1/registry/{session_id}"
	listenerSessions listenerRoute = "GET /v1/sessions"
	listenerSend     listenerRoute = "POST /v1/messages/send"
)

type listenerSession struct {
	SessionID    string   `json:"session_id"`
	Title        string   `json:"title"`
	Roles        []string `json:"roles"`
	Capabilities []string `json:"capabilities"`
}

type listenerSendRecord struct {
	Key, Recipient, Urgency string
	Duplicate               bool
}

type heldRequest struct {
	route   listenerRoute
	subject string
	gone    <-chan struct{}
}

type listenerHold struct {
	arrived chan heldRequest
	release chan struct{}
	once    sync.Once
}

// Release answers every request the hold keeps and lets every later one through.
func (h *listenerHold) Release() { h.once.Do(func() { close(h.release) }) }

func (h *listenerHold) released() bool {
	select {
	case <-h.release:
		return true
	default:
		return false
	}
}

func (h *listenerHold) next(t *testing.T, what string) heldRequest {
	t.Helper()
	return testwait.Receive(t, what+" to reach the listener", h.arrived)
}

func requireAbandoned(t *testing.T, held ...heldRequest) {
	t.Helper()
	for _, request := range held {
		testwait.Receive(t, fmt.Sprintf("the caller of %s %s to go away", request.route, request.subject), request.gone)
	}
}

type fakeListener struct {
	server *httptest.Server

	mu             sync.Mutex
	sessions       []listenerSession
	sessionLists   int
	answered       []listenerSendRecord
	holds          map[listenerRoute]*listenerHold
	takeOverFrom   time.Time
	takeOverPhases [4]time.Duration
	takeOverReads  map[string]int
	gatedSends     map[string]int
	gateArmed      bool
	gateKeys       []string
	gateOpened     time.Time
}

func startFakeListener(t *testing.T, sessions ...listenerSession) *fakeListener {
	t.Helper()
	f := &fakeListener{
		sessions: sessions, holds: map[listenerRoute]*listenerHold{},
		takeOverReads: map[string]int{}, gatedSends: map[string]int{},
	}
	f.server = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(func() {
		f.mu.Lock()
		for _, hold := range f.holds {
			hold.Release()
		}
		f.mu.Unlock()
		f.server.Close()
	})
	return f
}

func (f *fakeListener) processEnv() map[string]string {
	return map[string]string{"ENVOY_URL": f.server.URL}
}

const quickMaintenanceSweep = 2 * time.Second

func (f *fakeListener) quickSweepEnv() map[string]string {
	env := f.processEnv()
	env["DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL"] = quickMaintenanceSweep.String()
	return env
}

func (f *fakeListener) setSessions(sessions ...listenerSession) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sessions = sessions
}

func (f *fakeListener) sessionListings() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.sessionLists
}

func (f *fakeListener) hold(route listenerRoute) *listenerHold {
	hold := &listenerHold{arrived: make(chan heldRequest, 64), release: make(chan struct{})}
	f.mu.Lock()
	defer f.mu.Unlock()
	if previous := f.holds[route]; previous != nil {
		previous.Release()
	}
	f.holds[route] = hold
	return hold
}

func (f *fakeListener) sendsUnder(key string) []listenerSendRecord {
	f.mu.Lock()
	defer f.mu.Unlock()
	var sends []listenerSendRecord
	for _, send := range f.answered {
		if send.Key == key {
			sends = append(sends, send)
		}
	}
	return sends
}

type listenerTakeOverPhase int

const (
	takeOverOver listenerTakeOverPhase = iota
	takeOverRefusing
	takeOverStarting
	takeOverHandingOver
	takeOverUnknown
)

func (f *fakeListener) takeOver(refuse, starting, handingOver, unknown time.Duration) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.takeOverFrom = time.Now()
	f.takeOverPhases = [4]time.Duration{refuse, starting, handingOver, unknown}
}

func (f *fakeListener) endTakeOver() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.takeOverFrom = time.Time{}
}

func (f *fakeListener) holdStartingGate() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.gateArmed = true
}

func (f *fakeListener) openGateOnceAnswered(keys ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.gateKeys = keys
	f.openGateLocked()
}

func (f *fakeListener) openGateLocked() {
	if !f.gateArmed || !f.gateOpened.IsZero() || len(f.gateKeys) == 0 {
		return
	}
	for _, key := range f.gateKeys {
		if f.gatedSends[key] == 0 {
			return
		}
	}
	f.gateOpened = time.Now()
}

func (f *fakeListener) takeOverPhase() listenerTakeOverPhase {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.takeOverFrom.IsZero() {
		return takeOverOver
	}
	elapsed := time.Since(f.takeOverFrom)
	for index, phase := range []listenerTakeOverPhase{takeOverRefusing, takeOverStarting, takeOverHandingOver, takeOverUnknown} {
		if elapsed -= f.takeOverPhases[index]; elapsed < 0 {
			return phase
		}
		if phase == takeOverHandingOver && f.gateArmed {
			if f.gateOpened.IsZero() {
				return takeOverHandingOver
			}
			elapsed = min(elapsed, time.Since(f.gateOpened))
		}
	}
	return takeOverOver
}

func (f *fakeListener) readsDuringTakeOver(sessionID string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.takeOverReads[sessionID]
}

func (f *fakeListener) sendsGatedUnder(key string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.gatedSends[key]
}

func answerStarting(w http.ResponseWriter) {
	w.WriteHeader(http.StatusServiceUnavailable)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": "service starting"})
}

func (f *fakeListener) serve(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	phase := f.takeOverPhase()
	if phase != takeOverOver && phase != takeOverHandingOver &&
		r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/registry/") {
		f.mu.Lock()
		f.takeOverReads[strings.TrimPrefix(r.URL.Path, "/v1/registry/")]++
		f.mu.Unlock()
	}
	switch phase {
	case takeOverRefusing:
		if connection, _, err := http.NewResponseController(w).Hijack(); err == nil {
			_ = connection.Close()
		}
		return
	case takeOverStarting:
		answerStarting(w)
		return
	case takeOverHandingOver:
		if r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send" {
			var send struct {
				IdempotencyKey string `json:"idempotency_key"`
			}
			_ = json.Unmarshal(body, &send)
			f.mu.Lock()
			f.gatedSends[send.IdempotencyKey]++
			f.openGateLocked()
			f.mu.Unlock()
			answerStarting(w)
			return
		}
	}
	switch {
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/registry/"):
		sessionID := strings.TrimPrefix(r.URL.Path, "/v1/registry/")
		if !f.await(listenerRegistry, sessionID, r) {
			return
		}
		session, ok := f.session(sessionID)
		if !ok || phase == takeOverUnknown {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "no live session " + sessionID})
			return
		}
		_ = json.NewEncoder(w).Encode(session)
	case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
		if !f.await(listenerSessions, "", r) {
			return
		}
		f.mu.Lock()
		f.sessionLists++
		sessions := f.sessions
		f.mu.Unlock()
		if phase == takeOverUnknown || sessions == nil {
			sessions = []listenerSession{}
		}
		_ = json.NewEncoder(w).Encode(sessions)
	case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
		var send struct {
			TargetSession  string `json:"target_session"`
			IdempotencyKey string `json:"idempotency_key"`
			Urgency        string `json:"urgency"`
		}
		if err := json.Unmarshal(body, &send); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if !f.await(listenerSend, send.IdempotencyKey, r) {
			return
		}
		if _, ok := f.session(send.TargetSession); !ok || phase == takeOverUnknown {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": "no live session " + send.TargetSession})
			return
		}
		f.mu.Lock()
		duplicate := false
		for _, prior := range f.answered {
			duplicate = duplicate || (prior.Key == send.IdempotencyKey && prior.Recipient == send.TargetSession)
		}
		f.answered = append(f.answered, listenerSendRecord{
			Key: send.IdempotencyKey, Recipient: send.TargetSession, Urgency: send.Urgency, Duplicate: duplicate,
		})
		envelope := fmt.Sprintf("envelope-%d", len(f.answered))
		f.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{
			"event_id": envelope, "recipient": send.TargetSession, "duplicate": duplicate,
		})
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (f *fakeListener) await(route listenerRoute, subject string, r *http.Request) bool {
	f.mu.Lock()
	hold := f.holds[route]
	f.mu.Unlock()
	if hold == nil || hold.released() {
		return true
	}
	hold.arrived <- heldRequest{route: route, subject: subject, gone: r.Context().Done()}
	select {
	case <-hold.release:
		return r.Context().Err() == nil
	case <-r.Context().Done():
		return false
	}
}

func (f *fakeListener) session(sessionID string) (listenerSession, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, session := range f.sessions {
		if session.SessionID == sessionID {
			return session, true
		}
	}
	return listenerSession{}, false
}

var resumeSession = listenerSession{
	SessionID: "resume-session", Title: "resume", Roles: []string{}, Capabilities: []string{"btw", "aside", "steer"},
}

type deliveryUnderTest struct {
	what, table, key string
}

func messageDelivery(what, key string) deliveryUnderTest {
	return deliveryUnderTest{what: what, table: "message_deliveries", key: key}
}

func mentionDelivery(what, key string) deliveryUnderTest {
	return deliveryUnderTest{what: what, table: "comment_deliveries", key: key}
}

func (d deliveryUnderTest) owner() (column, receipt, field, id string) {
	id, _, _ = strings.Cut(d.key, ":")
	if d.table == "message_deliveries" {
		return "message_id", "message.delivery", "message_id", id
	}
	return "comment_id", "comment.delivery", "comment_id", id
}

func (d deliveryUnderTest) attempts(t *testing.T, database *store.Store) []string {
	t.Helper()
	column, _, _, id := d.owner()
	rows, err := database.Pool.Query(context.Background(),
		`select attempt::text || ':' || state from `+d.table+` where `+column+` = $1 order by attempt`, id)
	if err != nil {
		t.Fatalf("read the attempts of %s: %v", d.what, err)
	}
	states, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the attempts of %s: %v", d.what, err)
	}
	return states
}

func (d deliveryUnderTest) receipts(t *testing.T, database *store.Store) int {
	t.Helper()
	_, receipt, field, id := d.owner()
	var count int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from events
		where type = $1 and payload ->> $2 = $3 and (payload ->> 'attempt')::int = 1
	`, receipt, field, id).Scan(&count); err != nil {
		t.Fatalf("count the receipts of %s: %v", d.what, err)
	}
	return count
}

func requireDeliveredOnce(t *testing.T, pair *dispatchPair, listener *fakeListener, within time.Duration, deliveries ...deliveryUnderTest) {
	t.Helper()
	began := time.Now()
	deadline := began.Add(within)
	unsettled := false
	for _, delivery := range deliveries {
		states := delivery.attempts(t, pair.database)
		for len(states) == 0 || slices.ContainsFunc(states, func(state string) bool {
			return strings.HasSuffix(state, ":pending")
		}) {
			if time.Now().After(deadline) {
				break
			}
			time.Sleep(100 * time.Millisecond)
			states = delivery.attempts(t, pair.database)
		}
		waited := time.Since(began)
		if !slices.Equal(states, []string{"1:sent"}) {
			t.Errorf("%s reads %v %v after the row began waiting; want attempt 1 alone, sent", delivery.what, states, within)
			unsettled = true
			continue
		}
		t.Logf("%s read sent %v after the row began waiting, %v inside its %v bound",
			delivery.what, waited.Round(time.Millisecond), (within - waited).Round(time.Millisecond), within)
		if sends := listener.sendsUnder(delivery.key); len(sends) != 1 || sends[0].Duplicate || sends[0].Recipient != resumeSession.SessionID {
			t.Errorf("%s: the listener answered %+v under %s; want one new send to %s",
				delivery.what, sends, delivery.key, resumeSession.SessionID)
		}
		if receipts := delivery.receipts(t, pair.database); receipts != 1 {
			t.Errorf("%s: attempt 1 has %d delivery receipts, want one", delivery.what, receipts)
		}
	}
	if unsettled {
		t.Fatalf("the processes' output:\nA:\n%s\nB:\n%s", pair.a.Output.String(), pair.b.Output.String())
	}
}

func (p *dispatchProcess) sendInBackground(method, path, body string) {
	go func() { _, _ = p.trySend(method, path, body, asUser(dispatchTestLogin)) }()
}

const relayWait = 30 * time.Second

// A process killed while it relays leaves its attempts pending, each with its delivery intent
// pending under the claim the write wrote: a direct message, a comment mention and a broadcast
// recipient, which the relay of the process that holds the publisher hold sends whichever process
// served the write (dispatch://INFRA-7343). The other process takes the hold once the killed one's
// lapses and relays each one under the attempt and the idempotency key the killed process used,
// so the session gets each once. The second subtest kills the holder earlier, while its relay
// resolves the message's session and before any send: the attempt and intent the storing
// transaction wrote are what the survivor sends.
func TestADeliveryAKilledProcessLeftPendingIsSentByTheOther(t *testing.T) {
	t.Parallel()
	t.Run("killed while sending", func(t *testing.T) {
		t.Parallel()
		dispatchSlots.reserve(t, 2)
		listener := startFakeListener(t, resumeSession)
		sends := listener.hold(listenerSend)
		pair := startPair(t, listener.quickSweepEnv())
		holder, _ := waitForPublisher(t, pair, takeOverWithin)
		project := uniqueProjectKey(t, "RSM")
		pair.a.createProject(t, project, "Resumed deliveries")
		issue, _ := pair.a.createIssueIn(t, project, "Mentioned while sending", "spec")

		pair.a.sendInBackground(http.MethodPost, "/api/v1/agents/"+resumeSession.SessionID+"/messages",
			`{"body":"A direct message","delivery":"steer"}`)
		direct := sends.next(t, "the direct message's send")
		pair.a.sendInBackground(http.MethodPost, "/api/v1/issues/"+issue+"/comments",
			fmt.Sprintf(`{"body":"A mention","mentions":[{"target":"session:%s"}]}`, resumeSession.SessionID))
		mention := sends.next(t, "the mention's send")
		pair.a.call(t, http.MethodPost, "/api/v1/broadcasts", fmt.Sprintf(
			`{"body":"A broadcast","delivery":"steer","session_ids":[%q]}`,
			resumeSession.SessionID), http.StatusCreated)
		broadcast := sends.next(t, "the broadcast recipient's send")

		holder.kill(t)
		requireAbandoned(t, direct, mention, broadcast)
		sends.Release()
		requireDeliveredOnce(t, pair, listener, relayWait,
			messageDelivery("the direct message", direct.subject),
			mentionDelivery("the mention", mention.subject),
			messageDelivery("the broadcast recipient's message", broadcast.subject),
		)
	})

	t.Run("killed before the send", func(t *testing.T) {
		t.Parallel()
		dispatchSlots.reserve(t, 2)
		listener := startFakeListener(t, resumeSession)
		lookups := listener.hold(listenerRegistry)
		pair := startPair(t, listener.quickSweepEnv())
		holder, _ := waitForPublisher(t, pair, takeOverWithin)
		pair.a.sendInBackground(http.MethodPost, "/api/v1/agents/"+resumeSession.SessionID+"/messages",
			`{"body":"Stored, then killed","delivery":"steer"}`)
		lookup := lookups.next(t, "the direct message's registry read")
		holder.kill(t)
		requireAbandoned(t, lookup)
		lookups.Release()
		var messageID string
		if err := pair.database.Pool.QueryRow(context.Background(),
			`select id::text from messages where target = $1`, "session:"+resumeSession.SessionID,
		).Scan(&messageID); err != nil {
			t.Fatalf("read the stored message: %v", err)
		}
		requireDeliveredOnce(t, pair, listener, relayWait,
			messageDelivery("the message stored before the kill", messageID+":steer"))
	})
}

func cancelOnceHeld(t *testing.T, p *dispatchProcess, listener *fakeListener, path, body string) string {
	t.Helper()
	sends := listener.hold(listenerSend)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	local := make(chan string, 1)
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{GotConn: func(got httptrace.GotConnInfo) {
		select {
		case local <- got.Conn.LocalAddr().String():
		default:
		}
	}})
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, p.url(path), strings.NewReader(body))
	if err != nil {
		t.Fatalf("build POST %s: %v", path, err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Dispatch-User", dispatchTestLogin)
	served := logLine(accesslog.Message, "method", http.MethodPost, "path", path)
	servedBefore := len(p.logLines(served))
	answered := make(chan bool, 1)
	go func() {
		response, err := http.DefaultClient.Do(request)
		if err == nil {
			_, err = io.Copy(io.Discard, response.Body)
			_ = response.Body.Close()
		}
		answered <- err == nil
	}()
	remote := testwait.Receive(t, "the connection of POST "+path, local)
	held := sends.next(t, "the send of POST "+path)
	cancel()
	ended := contextEndedFor(path, remote)
	if !testwait.Receive(t, "POST "+path+" to return after its cancellation", answered) {
		testwait.Until(t, fmt.Sprintf("Dispatch to end the context of POST %s from %s", path, remote), func() (bool, bool) {
			logged := p.logged(ended) || len(p.logLines(served)) > servedBefore
			return logged, logged
		})
	}
	sends.Release()
	return held.subject
}

func sweepPastGiveUp(t *testing.T) time.Duration {
	end, bounded := testwait.GiveUpAt(t)
	if !bounded {
		return math.MaxInt64
	}
	return time.Until(end)
}

// A request cut off after its commit - a closed tab, a front door's pod roll - must not take the
// send its write committed with it: the direct message and the mention each reach their session
// once and read sent, with no Retry. Neither request sends anything itself: each write commits a
// delivery intent, and the outbox's relay sends it after the commit, on a context of its own in
// whichever process holds the publisher hold, so no cut request can end that send. Only that send
// can deliver them: the relay renews its claim on the attempt while it holds the hold
// (outbox/intents_claims.go), so no adoption pass takes the held attempt, and the delivery sweep
// sends no delivery (api/delivery_sweep.go).
func TestASendWhoseRequestIsCancelledAfterItsCommitReachesItsRecipient(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	listener := startFakeListener(t, resumeSession)
	env := listener.processEnv()
	env["DISPATCH_TEST_ENVOY_CALL_DEADLINE"] = clock.DeadlineAt(testwait.GiveUpAt(t)).String()
	env["DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL"] = sweepPastGiveUp(t).String()
	pair := startPair(t, env)
	project := uniqueProjectKey(t, "CNL")
	pair.a.createProject(t, project, "Cancelled requests")
	issue, _ := pair.a.createIssueIn(t, project, "Mentioned, then cut off", "spec")

	direct := cancelOnceHeld(t, pair.a, listener, "/api/v1/agents/"+resumeSession.SessionID+"/messages",
		`{"body":"Cut off after its commit","delivery":"steer"}`)
	mention := cancelOnceHeld(t, pair.a, listener, "/api/v1/issues/"+issue+"/comments",
		fmt.Sprintf(`{"body":"A mention cut off after its commit","mentions":[{"target":"session:%s"}]}`, resumeSession.SessionID))
	requireDeliveredOnce(t, pair, listener, 15*time.Second,
		messageDelivery("the direct message", direct),
		mentionDelivery("the mention", mention),
	)
}

func takeOverDeliveries(t *testing.T, database *store.Store, messageBody, commentBody string) (direct, mention deliveryUnderTest) {
	t.Helper()
	storedID := func(table, body string) string {
		deadline := time.Now().Add(10 * time.Second)
		for {
			var id string
			err := database.Pool.QueryRow(context.Background(),
				`select id::text from `+table+` where body = $1`, body).Scan(&id)
			if err == nil {
				return id
			}
			if !errors.Is(err, pgx.ErrNoRows) {
				t.Fatalf("read the stored %s %q: %v", table, body, err)
			}
			if time.Now().After(deadline) {
				t.Fatalf("%q was not stored in %s within 10s", body, table)
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	direct = messageDelivery("the direct message", storedID("messages", messageBody)+":steer")
	mention = mentionDelivery("the mention",
		storedID("comments", commentBody)+":session:"+resumeSession.SessionID+":steer")
	return direct, mention
}

func sendDuringTakeOver(t *testing.T, p *dispatchProcess, database *store.Store, issue, what string) (direct, mention deliveryUnderTest) {
	t.Helper()
	messageBody, commentBody := "A direct message "+what, "A mention "+what
	p.sendInBackground(http.MethodPost, "/api/v1/agents/"+resumeSession.SessionID+"/messages",
		fmt.Sprintf(`{"body":%q,"delivery":"steer"}`, messageBody))
	p.sendInBackground(http.MethodPost, "/api/v1/issues/"+issue+"/comments",
		fmt.Sprintf(`{"body":%q,"mentions":[{"target":"session:%s"}]}`, commentBody, resumeSession.SessionID))
	return takeOverDeliveries(t, database, messageBody, commentBody)
}

func requireWaitingOutTheTakeOver(t *testing.T, database *store.Store, listener *fakeListener, deliveries ...deliveryUnderTest) {
	t.Helper()
	claimed := func(delivery deliveryUnderTest) bool {
		column, _, _, id := delivery.owner()
		var held bool
		if err := database.Pool.QueryRow(context.Background(), `
			select count(*) = 1 and bool_and(state = 'pending' and claimed_at is not null)
			from `+delivery.table+` where `+column+` = $1
		`, id).Scan(&held); err != nil {
			t.Fatalf("read the attempts of %s: %v", delivery.what, err)
		}
		return held
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		waiting := listener.readsDuringTakeOver(resumeSession.SessionID) >= 5
		for _, delivery := range deliveries {
			waiting = waiting && claimed(delivery)
		}
		if waiting {
			return
		}
		if time.Now().After(deadline) {
			for _, delivery := range deliveries {
				t.Errorf("%s reads %v", delivery.what, delivery.attempts(t, database))
			}
			t.Fatalf("the relay was not waiting out the take-over within 10s: %d reads of the session during it, "+
				"want at least 5 with every attempt pending under its claim", listener.readsDuringTakeOver(resumeSession.SessionID))
		}
		time.Sleep(50 * time.Millisecond)
	}
}

const quickTakeoverWindow = time.Second

// While the active listener is replaced, its successor refuses connections, then answers 503
// "service starting" - on every route, then on the send alone while the outgoing listener still
// answers the registry read - then does not yet hold the session, for a few seconds. A direct
// message and a mention sent then wait it out under the attempt each holds and reach the session
// once it answers: attempt 1 sent, one receipt, one send. A message to a session the listener
// never knows waits the take-over window out as well, and is then queued rather than failed "no
// live session": since R5 (dispatch://INFRA-3740), Dispatch queues it on that session's own
// subject, so a released Legion role that comes back under the id reads it from its consumer.
// Its create answers the relay's outcome where the relay has one within a second and `pending`
// otherwise (dispatch://INFRA-7343, R5), so the queued state is read off the attempt row.
// And the publisher hold's holder killed while its relay waits leaves its attempts pending under
// the claim it renewed last, which the other process's relay sends once it has taken the hold.
func TestASendDuringAListenerTakeOverReachesItsSession(t *testing.T) {
	t.Parallel()
	t.Run("sent during the take-over", func(t *testing.T) {
		t.Parallel()
		dispatchSlots.reserve(t, 2)
		listener := startFakeListener(t, resumeSession)
		pair := startPair(t, listener.processEnv())
		project := uniqueProjectKey(t, "TKO")
		pair.a.createProject(t, project, "Listener take-over")
		issue, _ := pair.a.createIssueIn(t, project, "Mentioned during a take-over", "spec")

		listener.holdStartingGate()
		listener.takeOver(time.Second, time.Second, 2500*time.Millisecond, 1500*time.Millisecond)
		direct, mention := sendDuringTakeOver(t, pair.a, pair.database, issue, "sent during a take-over")
		listener.openGateOnceAnswered(direct.key, mention.key)
		requireDeliveredOnce(t, pair, listener, 10*time.Second, direct, mention)
		for _, delivery := range []deliveryUnderTest{direct, mention} {
			if gated := listener.sendsGatedUnder(delivery.key); gated == 0 {
				t.Errorf("%s: no send under %s met the starting gate; the row must cover a send answered 503 "+
					"\"service starting\"", delivery.what, delivery.key)
			}
		}
	})

	t.Run("sent to a session the listener never knows", func(t *testing.T) {
		t.Parallel()
		dispatchSlots.reserve(t, 2)
		listener := startFakeListener(t, resumeSession)
		env := listener.processEnv()
		env["DISPATCH_TEST_LISTENER_TAKEOVER_WINDOW"] = quickTakeoverWindow.String()
		pair := startPair(t, env)
		conn := testnats.Connect(t, pair.nats)
		t.Cleanup(conn.Close)
		js, err := conn.JetStream()
		if err != nil {
			t.Fatalf("JetStream context: %v", err)
		}
		head := streamHead(t, js)
		started := time.Now()
		var message model.Message
		if err := json.Unmarshal(pair.a.call(t, http.MethodPost, "/api/v1/agents/never-known/messages",
			`{"body":"To nobody","delivery":"steer"}`, http.StatusCreated), &message); err != nil {
			t.Fatalf("decode the message: %v", err)
		}
		if len(message.Deliveries) != 1 || message.Deliveries[0].Attempt != 1 ||
			(message.Deliveries[0].State != "queued" && message.Deliveries[0].State != "pending") ||
			message.Deliveries[0].Error != nil || message.Deliveries[0].SessionID != "never-known" {
			t.Fatalf("deliveries = %#v, want attempt 1 for never-known queued or still pending, with no error",
				message.Deliveries)
		}
		gone := messageDelivery("the message to nobody", message.ID+":steer")
		type attemptRead struct{ state, envelope string }
		var read attemptRead
		testwait.WithinPolling(t, 15*time.Second, 100*time.Millisecond, "attempt 1 of "+gone.what+" to leave pending", func() bool {
			if err := pair.database.Pool.QueryRow(context.Background(), `
				select state, coalesce(envelope_id, '') from message_deliveries where message_id = $1 and attempt = 1
			`, message.ID).Scan(&read.state, &read.envelope); err != nil {
				t.Fatalf("read attempt 1 of %s: %v", gone.what, err)
			}
			return read.state != "pending"
		})
		if took := time.Since(started); read.state != "queued" || read.envelope == "" || took > 15*time.Second {
			t.Fatalf("%s reads attempt 1 %s naming the envelope %q %v after the send was made, want it queued "+
				"naming its envelope within 15s: the relay waits the %v take-over window out and settles it queued",
				gone.what, read.state, read.envelope, took, quickTakeoverWindow)
		}
		if states := gone.attempts(t, pair.database); !slices.Equal(states, []string{"1:queued"}) {
			t.Fatalf("%s reads %v, want attempt 1 alone, queued", gone.what, states)
		}
		if receipts := gone.receipts(t, pair.database); receipts != 1 {
			t.Fatalf("%s: attempt 1 has %d delivery receipts, want one", gone.what, receipts)
		}
		subject := contracts.LegacyAgentSubject("never-known")
		var held []string
		for _, stored := range readStreamMessagesFrom(t, js, head) {
			if stored.subject == subject {
				held = append(held, stored.item.EventID+" under "+stored.item.DedupeKey)
			}
		}
		want := read.envelope + " under " +
			contracts.AgentSendDedupeKey("never-known", message.ID+":steer")
		if !slices.Equal(held, []string{want}) {
			t.Fatalf("the stream holds %q on %s, want the one envelope attempt 1 names, %q", held, subject, want)
		}
	})

	t.Run("killed during the wait", func(t *testing.T) {
		t.Parallel()
		dispatchSlots.reserve(t, 2)
		listener := startFakeListener(t, resumeSession)
		pair := startPair(t, listener.quickSweepEnv())
		holder, _ := waitForPublisher(t, pair, takeOverWithin)
		project := uniqueProjectKey(t, "TKK")
		pair.a.createProject(t, project, "Killed during a take-over")
		issue, _ := pair.a.createIssueIn(t, project, "Mentioned, then killed", "spec")

		listener.takeOver(time.Hour, 0, 0, 0)
		direct, mention := sendDuringTakeOver(t, pair.a, pair.database, issue, "killed during a take-over")
		requireWaitingOutTheTakeOver(t, pair.database, listener, direct, mention)
		holder.kill(t)
		listener.endTakeOver()
		requireDeliveredOnce(t, pair, listener, relayWait, direct, mention)
	})
}

type heldRedeliveryProxy struct {
	server *httptest.Server
	held   chan struct{}
	once   sync.Once
}

func startHeldRedeliveryProxy(t *testing.T, upstream string) *heldRedeliveryProxy {
	t.Helper()
	target, err := url.Parse(upstream)
	if err != nil {
		t.Fatalf("parse the GitHub fake's URL: %v", err)
	}
	forward := httputil.NewSingleHostReverseProxy(target)
	proxy := &heldRedeliveryProxy{held: make(chan struct{})}
	giveUp := testwait.Context(t)
	proxy.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/attempts") {
			first := false
			proxy.once.Do(func() {
				first = true
				close(proxy.held)
			})
			if first {
				select {
				case <-r.Context().Done():
				case <-giveUp.Done():
					http.Error(w, `{"message":"held by the test"}`, http.StatusBadGateway)
				}
				return
			}
		}
		forward.ServeHTTP(w, r)
	}))
	t.Cleanup(proxy.server.Close)
	return proxy
}

func startRedeliverWebhooks(t *testing.T, binary string, env map[string]string) *cmdtest.Process {
	t.Helper()
	home := t.TempDir()
	cmd := exec.Command(binary, "redeliver-webhooks", "--since", "1h")
	cmd.Dir = home
	environment := map[string]string{"HOME": home, "XDG_CONFIG_HOME": home, "XDG_DATA_HOME": home}
	maps.Copy(environment, env)
	for name, value := range environment {
		cmd.Env = append(cmd.Env, name+"="+value)
	}
	slices.Sort(cmd.Env)
	return cmdtest.Start(t, "redeliver-webhooks", cmd)
}

func backDateRedeliveryClaim(t *testing.T, natsURL, guid string, by time.Duration) {
	t.Helper()
	nc, err := natsgo.Connect(natsURL)
	if err != nil {
		t.Fatalf("connect NATS: %v", err)
	}
	defer nc.Close()
	js, err := nc.JetStream()
	if err != nil {
		t.Fatalf("JetStream: %v", err)
	}
	state, err := redeliver.OpenState(t.Context(), nc, js, 1)
	if err != nil {
		t.Fatalf("open the redelivery bucket: %v", err)
	}
	key := "guid." + guid
	entry, err := state.Get(key)
	if err != nil {
		t.Fatalf("read the redelivery record of %s: %v", guid, err)
	}
	var stored map[string]any
	if err := json.Unmarshal(entry.Value(), &stored); err != nil {
		t.Fatalf("decode the redelivery record of %s: %v", guid, err)
	}
	stored["claimed_at"] = time.Now().Add(-by).UTC().Format(time.RFC3339Nano)
	data, err := json.Marshal(stored)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := state.Update(key, data, entry.Revision()); err != nil {
		t.Fatalf("back-date the redelivery claim of %s: %v", guid, err)
	}
}

// A webhook redelivery whose process was killed between claiming the delivery and recording
// GitHub's answer is requested again by the next sweep once the claim's deadline (three GitHub
// request timeouts, a minute) has passed. Two `envoy-dispatch redeliver-webhooks --since 1h` runs
// share one NATS, one database (the GitHub rate limits every process obeys) and one GitHub; the
// first is SIGKILLed while its redelivery request is held on the way to GitHub, the test moves the
// claim's time back past the deadline rather than waiting it out, and the second run asks GitHub
// for the delivery, once.
func TestAWebhookRedeliveryWhoseProcessDiedAfterItsClaimIsRequestedAgain(t *testing.T) {
	t.Parallel()
	_, natsURL := multiprocessNATS(t)
	key, pemText := githubtest.Key(t)
	const clientID = "Iv1.multiprocess"
	webhook := githubtest.NewWebhook(t, &key.PublicKey, clientID, nil)
	failed := webhook.Record(githubtest.Attempt{GUID: "guid-orphaned-claim", Event: "push", Payload: []byte(`{}`)},
		"", 7, http.StatusServiceUnavailable, time.Now().Add(-time.Minute))
	proxy := startHeldRedeliveryProxy(t, webhook.URL())
	env := githubAppEnv(t, proxy.server.URL)
	env["DISPATCH_APP_CLIENT_ID"] = clientID
	env["DISPATCH_APP_PEM_B64"] = base64.StdEncoding.EncodeToString([]byte(pemText))
	env["NATS_URLS"] = natsURL
	env["DATABASE_URL"] = databaseURLOf(t, storetest.Open(t))
	binary := cmdtest.Build(t, "envoy-dispatch", serverTag)

	first := startRedeliverWebhooks(t, binary, env)
	select {
	case <-proxy.held:
	case <-first.Exited:
		t.Fatalf("the first run exited before it asked GitHub for the delivery:\n%s", first.Output.String())
	case <-testwait.Context(t).Done():
		t.Fatalf("the first run asked GitHub for no delivery before the test binary's deadline:\n%s", first.Output.String())
	}
	if err := first.Cmd.Process.Kill(); err != nil {
		t.Fatalf("kill the first run: %v", err)
	}
	<-first.Exited
	if got := webhook.Requests(); len(got) != 0 {
		t.Fatalf("the killed run's held request reached GitHub: %v", got)
	}

	backDateRedeliveryClaim(t, natsURL, failed.GUID, 2*3*githubapp.RequestTimeout)
	second := startRedeliverWebhooks(t, binary, env)
	second.WaitExit(t, "it started")
	if code := second.Cmd.ProcessState.ExitCode(); code != 0 {
		t.Fatalf("the second run exited %d:\n%s", code, second.Output.String())
	}
	if got, want := webhook.Requests(), []int64{failed.ID}; !slices.Equal(got, want) {
		t.Fatalf("GitHub got redelivery requests %v, want %v once:\n%s", got, want, second.Output.String())
	}
	if !strings.Contains(second.Output.String(), " redelivered=1") {
		t.Fatalf("the second run does not report the delivery redelivered:\n%s", second.Output.String())
	}
}

type rateLimitGitHub struct {
	server *httptest.Server

	mu         sync.Mutex
	tokenReads []string
}

const (
	rateLimitToken  = "ghs_rate_limit_77"
	rateLimitedRead = "/repos/acme/web/pulls/1"
)

func startRateLimitGitHub(t *testing.T) *rateLimitGitHub {
	t.Helper()
	fake := &rateLimitGitHub{}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}/installation", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"id":77,"app_slug":"multiprocess","permissions":{"pull_requests":"read"}}`)
	})
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = fmt.Fprintf(w, `{"token":%q,"expires_at":%q}`, rateLimitToken, time.Now().Add(stagedPastTheRun).Format(time.RFC3339))
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Header.Get("Authorization") != "Bearer "+rateLimitToken {
			_, _ = io.WriteString(w, "[]")
			return
		}
		fake.mu.Lock()
		fake.tokenReads = append(fake.tokenReads, r.Method+" "+r.URL.RequestURI())
		fake.mu.Unlock()
		if r.URL.Path == rateLimitedRead {
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("Retry-After", strconv.Itoa(rateLimitRetryAfterSeconds))
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `{"message":"API rate limit exceeded for installation ID 77."}`)
			return
		}
		_, _ = io.WriteString(w, `{"state":"open","title":"Ship it"}`)
	})
	fake.server = githubtest.Serve(t, githubtest.Spec{Handle: mux.ServeHTTP})
	return fake
}

func (f *rateLimitGitHub) reads() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.tokenReads)
}

func (p *dispatchProcess) proxyRead(t *testing.T, path string) (status int, retryAfter, code string) {
	t.Helper()
	answered, err := p.trySend(http.MethodGet, path, "", asUser(dispatchTestLogin))
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	var body struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(answered.body, &body)
	return answered.status, answered.header.Get("Retry-After"), body.Code
}

// GitHub budgets an installation, not a process, so a rate limit one process meets holds every
// process. A meets an exhausted limit reading acme/web as its installation; B's read of another
// path under the same installation answers 503 GITHUB_RATE_LIMITED with a Retry-After, and GitHub
// is sent nothing more under the installation's token. B's installation lookup and token mint are
// the App's calls, under the App's own limit, and may still reach GitHub.
func TestARateLimitOneProcessMetStopsTheOtherFromCallingGitHub(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	github := startRateLimitGitHub(t)
	pair := startPair(t, githubAppEnv(t, github.server.URL))

	statusA, retryA, codeA := pair.a.proxyRead(t, "/api/github/rest"+rateLimitedRead)
	if reads := github.reads(); len(reads) != 1 {
		t.Fatalf("GitHub got %v under the installation's token, want A's one read", reads)
	}
	statusB, retryB, codeB := pair.b.proxyRead(t, "/api/github/rest/repos/acme/web/issues/2")
	if reads := github.reads(); len(reads) != 1 {
		t.Errorf("GitHub got %v under the installation's token: B asked it inside the limit A met", reads)
	}
	if statusB != http.StatusServiceUnavailable || codeB != "GITHUB_RATE_LIMITED" {
		t.Errorf("B's read inside the limit: status %d code %q, want 503 GITHUB_RATE_LIMITED", statusB, codeB)
	}
	if seconds, err := strconv.Atoi(retryB); err != nil || seconds < 1 || seconds > rateLimitRetryAfterSeconds {
		t.Errorf("B's Retry-After %q, want the seconds left of GitHub's %d", retryB, rateLimitRetryAfterSeconds)
	}
	if statusA != http.StatusServiceUnavailable || codeA != "GITHUB_RATE_LIMITED" || retryA != strconv.Itoa(rateLimitRetryAfterSeconds) {
		t.Errorf("A's limited read: status %d code %q Retry-After %q, want 503 GITHUB_RATE_LIMITED after %d", statusA, codeA, retryA, rateLimitRetryAfterSeconds)
	}
}

const rateLimitRetryAfterSeconds = 3600

// Each process's host keeps a clock of its own, so a time Dispatch stores is the database's: the
// writing transaction's now(), which every column that transaction stamps shares to the
// microsecond. A claim made on A answers a claim.at equal to the updated_at its own update
// stamped, and its issue.claimed event was created at that time; an answer given on B to an ask
// opened on A carries the `at` its ask.answered event was created at. No process's clock can
// produce either equality.
func TestClaimAndAnswerTimesComeFromTheDatabaseOnEitherProcess(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	pair := startPair(t, nil)
	ctx := context.Background()
	project := uniqueProjectKey(t, "CLK")
	pair.a.createProject(t, project, "Database clock")
	key, _ := pair.a.createIssueIn(t, project, "Claimed on A, answered on B", "spec")

	claimed := pair.a.call(t, http.MethodPost, "/api/v1/issues/"+key+"/claim", `{}`, http.StatusOK)
	var issue struct {
		UpdatedAt time.Time `json:"updated_at"`
		Claim     *struct {
			At time.Time `json:"at"`
		} `json:"claim"`
	}
	if err := json.Unmarshal(claimed, &issue); err != nil || issue.Claim == nil {
		t.Fatalf("decode the claim on A: %v: %s", err, claimed)
	}
	if !issue.Claim.At.Equal(issue.UpdatedAt) {
		t.Errorf("A's claim: claim.at %s, updated_at %s, want the one transaction time",
			issue.Claim.At.Format(time.RFC3339Nano), issue.UpdatedAt.Format(time.RFC3339Nano))
	}
	var claimedEvent time.Time
	if err := pair.database.Pool.QueryRow(ctx, `select created_at from events where issue_key = $1 and type = 'issue.claimed'`, key).Scan(&claimedEvent); err != nil {
		t.Fatalf("read the issue.claimed event: %v", err)
	}
	if !claimedEvent.Equal(issue.Claim.At) {
		t.Errorf("A's claim: claim.at %s, issue.claimed created at %s, want the one transaction time",
			issue.Claim.At.Format(time.RFC3339Nano), claimedEvent.Format(time.RFC3339Nano))
	}

	opened := pair.a.call(t, http.MethodPost, "/api/v1/issues/"+key+"/asks",
		`{"question":"Ship it?","options":[{"label":"Ship"},{"label":"Hold"}]}`, http.StatusCreated)
	var ask struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(opened, &ask); err != nil || ask.ID == "" {
		t.Fatalf("decode the ask opened on A: %v: %s", err, opened)
	}
	answered := pair.b.call(t, http.MethodPost, "/api/v1/asks/"+ask.ID+"/answer",
		`{"selected":["Ship"],"expected_edited_at":null}`, http.StatusOK)
	var answer struct {
		Answer *struct {
			At time.Time `json:"at"`
		} `json:"answer"`
	}
	if err := json.Unmarshal(answered, &answer); err != nil || answer.Answer == nil {
		t.Fatalf("decode the answer given on B: %v: %s", err, answered)
	}
	var answeredEvent time.Time
	if err := pair.database.Pool.QueryRow(ctx, `
		select created_at from events where issue_key = $1 and type = 'ask.answered' and payload->>'id' = $2
	`, key, ask.ID).Scan(&answeredEvent); err != nil {
		t.Fatalf("read the ask.answered event: %v", err)
	}
	if !answeredEvent.Equal(answer.Answer.At) {
		t.Errorf("B's answer: at %s, ask.answered created at %s, want the one transaction time",
			answer.Answer.At.Format(time.RFC3339Nano), answeredEvent.Format(time.RFC3339Nano))
	}
}

const misconfiguredRun = int64(38041790209)

// A misconfigured production job name is named in the log once, not once per process: the Delivery
// page judges every deploy run on each read, on whichever process the read reached. The settings
// name a production job no job of the seeded run holds; the Delivery page is read on A, then on B,
// and the two processes' logs hold exactly one warning for that run between them. Each process's
// access line for its read is written after the read's warning, so once both are in, a warning
// either process wrote is in too.
func TestAConfigurationWarningIsLoggedOnceAcrossTheProcesses(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	pair := newPair(t)
	seedDeliverySettings(t, pair.database)
	ctx := context.Background()
	start := time.Date(2026, 10, 10, 9, 47, 17, 0, time.UTC)
	success := delivery.DeliveryRunConclusionSuccess
	run := strconv.FormatInt(misconfiguredRun, 10)
	if err := delivery.UpsertRun(ctx, pair.database.Pool, delivery.DeliveryRun{
		Repo: "acme/deploy", RunID: misconfiguredRun, Kind: delivery.DeliveryRunKindDeploy, HeadSHA: "sha" + run,
		HeadCommitAt: start.Add(-time.Hour), StartedAt: start, CompletedAt: new(start.Add(15 * time.Minute)), Conclusion: &success,
		URL: "https://github.com/acme/deploy/actions/runs/" + run, HeadBranch: new("main"), Event: new("workflow_dispatch"),
	}); err != nil {
		t.Fatalf("seed the run: %v", err)
	}
	if err := delivery.UpsertRunJobs(ctx, pair.database.Pool, "acme/deploy", misconfiguredRun, nil, []delivery.DeliveryRunJob{{
		Repo: "acme/deploy", RunID: misconfiguredRun, Name: "prod-apply / prod-apply",
		Conclusion: new(delivery.DeliveryJobConclusionSuccess), CompletedAt: new(start.Add(10 * time.Minute)),
	}}, true); err != nil {
		t.Fatalf("seed the run's job: %v", err)
	}
	pair.start(t, nil)

	const timeline = "/api/v1/delivery/timeline?from=2026-10-10T00:00:00Z&to=2026-10-11T00:00:00Z"
	read := logLine("dispatch: request", "route", "/api/v1/delivery/timeline", "status", "200")
	pair.a.call(t, http.MethodGet, timeline, "", http.StatusOK)
	pair.a.waitForLog(t, 10*time.Second, read)
	pair.b.call(t, http.MethodGet, timeline, "", http.StatusOK)
	pair.b.waitForLog(t, 10*time.Second, read)

	warning := logLine("dispatch delivery: a successfully concluded run has no job matching the configured production_job_names -- it will never count as a deploy", "run_id", run)
	onA, onB := pair.a.logLines(warning), pair.b.logLines(warning)
	if len(onA)+len(onB) != 1 {
		t.Fatalf("warnings for run %s: %d on A, %d on B, want one between them:\nA:\n%s\nB:\n%s",
			run, len(onA), len(onB), rawLines(onA), rawLines(onB))
	}
}

type architectureGitHub struct {
	server      *httptest.Server
	held        chan struct{}
	release     chan struct{}
	heldOnce    sync.Once
	releaseOnce sync.Once

	mu          sync.Mutex
	head        string
	commits     map[string]map[string]string
	holdBlobsOf string
}

func startArchitectureGitHub(t *testing.T, head string, commits map[string]map[string]string) *architectureGitHub {
	t.Helper()
	fake := &architectureGitHub{held: make(chan struct{}), release: make(chan struct{}), head: head, commits: commits}
	giveUp := testwait.Context(t)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}/installation", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"id":77,"app_slug":"multiprocess","permissions":{"contents":"read"}}`)
	})
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = fmt.Fprintf(w, `{"token":"ghs_multiprocess","expires_at":%q}`, time.Now().Add(time.Hour).Format(time.RFC3339))
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{branch}", func(w http.ResponseWriter, r *http.Request) {
		fake.mu.Lock()
		head := fake.head
		fake.mu.Unlock()
		if r.Header.Get("Accept") == "application/vnd.github.sha" {
			_, _ = io.WriteString(w, head)
			return
		}
		_, _ = fmt.Fprintf(w, `{"sha":%q}`, head)
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/git/trees/{ref}", func(w http.ResponseWriter, r *http.Request) {
		commit, _, _ := strings.Cut(r.PathValue("ref"), ":")
		fake.mu.Lock()
		files := fake.commits[commit]
		fake.mu.Unlock()
		entries := []map[string]any{}
		for _, name := range slices.Sorted(maps.Keys(files)) {
			entries = append(entries, map[string]any{
				"path": name, "mode": "100644", "type": "blob", "sha": commit + "." + name, "size": len(files[name]),
			})
		}
		if err := json.NewEncoder(w).Encode(map[string]any{"sha": "tree-" + commit, "truncated": false, "tree": entries}); err != nil {
			t.Errorf("encode tree: %v", err)
		}
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/git/blobs/{sha}", func(w http.ResponseWriter, r *http.Request) {
		commit, name, _ := strings.Cut(r.PathValue("sha"), ".")
		fake.mu.Lock()
		content, ok := fake.commits[commit][name]
		hold := commit == fake.holdBlobsOf
		fake.mu.Unlock()
		if hold {
			fake.heldOnce.Do(func() { close(fake.held) })
			select {
			case <-fake.release:
			case <-r.Context().Done():
			case <-giveUp.Done():
			}
		}
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if err := json.NewEncoder(w).Encode(map[string]any{
			"content": base64.StdEncoding.EncodeToString([]byte(content)), "encoding": "base64",
		}); err != nil {
			t.Errorf("encode blob: %v", err)
		}
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, "[]")
	})
	fake.server = githubtest.Serve(t, githubtest.Spec{Handle: mux.ServeHTTP})
	t.Cleanup(fake.releaseHeld)
	return fake
}

func (f *architectureGitHub) holdBlobs(commit string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.holdBlobsOf = commit
}

func (f *architectureGitHub) moveHead(commit string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.head = commit
}

func (f *architectureGitHub) releaseHeld() { f.releaseOnce.Do(func() { close(f.release) }) }

// Two processes sync one project's architecture source through the Refresh route: A is held
// fetching the files of head X, the branch moves to Y, and B imports Y. Once A is released it
// must not record X over Y: the source stays at Y with Y's components, the only synced event is
// Y's, and A answers the row at Y. The source is disabled so the import ticker adds no sync of
// its own.
func TestTwoProcessesSyncingOneProjectNeverWriteTheOlderCommit(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	const older, newer = "1111111111111111111111111111111111111111", "2222222222222222222222222222222222222222"
	github := startArchitectureGitHub(t, older, map[string]map[string]string{
		older: {"api.md": "---\ntitle: API\n---\nThe API.\n"},
		newer: {"queue.md": "---\ntitle: Queue\n---\nThe queue.\n", "store.md": "---\ntitle: Store\n---\nThe store.\n"},
	})
	github.holdBlobs(older)
	pair := startPair(t, githubAppEnv(t, github.server.URL))
	project := uniqueProjectKey(t, "ARC")
	pair.a.createProject(t, project, "Architecture")
	if _, err := pair.database.Pool.Exec(context.Background(), `
		insert into architecture_sources (project_key, repo, branch, enabled, installation_id, created_by)
		values ($1, 'acme/arch', 'main', false, 77, '{"kind":"user","id":"alice"}')
	`, project); err != nil {
		t.Fatalf("seed the architecture source: %v", err)
	}
	path := "/api/v1/projects/" + project + "/architecture-sources/acme/arch/sync"

	type answer struct {
		status int
		body   []byte
		err    error
	}
	held := make(chan answer, 1)
	go func() {
		answered, err := pair.a.trySend(http.MethodPost, path, "", asUser(dispatchTestLogin))
		if err != nil {
			held <- answer{err: err}
			return
		}
		held <- answer{status: answered.status, body: answered.body}
	}()
	select {
	case <-github.held:
	case <-testwait.Context(t).Done():
		t.Fatalf("A's sync never fetched the files of %s:\n%s", older, pair.a.Output.String())
	}
	github.moveHead(newer)
	pair.b.call(t, http.MethodPost, path, "", http.StatusOK)
	github.releaseHeld()

	var fromA answer
	select {
	case fromA = <-held:
	case <-testwait.Context(t).Done():
		t.Fatalf("A's sync never answered:\n%s", pair.a.Output.String())
	}
	if fromA.err != nil || fromA.status != http.StatusOK {
		t.Fatalf("A's sync: status %d, err %v: %s", fromA.status, fromA.err, fromA.body)
	}
	var row struct {
		LastCommit *string `json:"last_commit"`
		LastError  *string `json:"last_error"`
	}
	if err := json.Unmarshal(fromA.body, &row); err != nil {
		t.Fatalf("decode A's answer: %v: %s", err, fromA.body)
	}
	if row.LastCommit == nil || *row.LastCommit != newer || row.LastError != nil {
		t.Errorf("A answered %s, want the row at %s with no error", fromA.body, newer)
	}

	var lastCommit string
	var components, synced []string
	if err := pair.database.Pool.QueryRow(context.Background(), `
		select last_commit,
		       array(select id from components where project_key = $1 order by id),
		       array(select payload->>'commit' from events where project_key = $1 and type = 'architecture.synced' order by id)
		from architecture_sources where project_key = $1
	`, project).Scan(&lastCommit, &components, &synced); err != nil {
		t.Fatalf("read the source: %v", err)
	}
	if lastCommit != newer {
		t.Errorf("last_commit = %s, want %s", lastCommit, newer)
	}
	if want := []string{"queue", "store"}; !slices.Equal(components, want) {
		t.Errorf("components = %v, want %s's %v", components, newer, want)
	}
	if want := []string{newer}; !slices.Equal(synced, want) {
		t.Errorf("architecture.synced events name %v, want %v once", synced, want)
	}
}

func rosterEnv(listener *fakeListener) map[string]string {
	env := listener.processEnv()
	env["DISPATCH_TEST_ROUTE_ROSTER_TTL"] = stagedPastTheRun.String()
	return env
}

func (p *dispatchProcess) routeIssue(t *testing.T, project, title, route string) string {
	t.Helper()
	created := p.call(t, http.MethodPost, "/api/v1/issues",
		fmt.Sprintf(`{"project":%q,"title":%q,"force":true}`, project, title), http.StatusCreated)
	var issue struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal(created, &issue); err != nil || issue.Key == "" {
		t.Fatalf("create issue: %v: %s", err, created)
	}
	p.call(t, http.MethodPatch, "/api/v1/issues/"+issue.Key, fmt.Sprintf(`{"route":%q}`, route), http.StatusOK)
	return issue.Key
}

func (p *dispatchProcess) issueReach(t *testing.T, key string) string {
	t.Helper()
	var issue struct {
		RouteStatus *string `json:"route_status"`
		RouteHolder *string `json:"route_holder"`
	}
	answer := p.call(t, http.MethodGet, "/api/v1/issues/"+key, "", http.StatusOK)
	if err := json.Unmarshal(answer, &issue); err != nil {
		t.Fatalf("decode %s: %v: %s", key, err, answer)
	}
	orNull := func(value *string) string {
		if value == nil {
			return "null"
		}
		return *value
	}
	return orNull(issue.RouteStatus) + " " + orNull(issue.RouteHolder)
}

func (p *dispatchProcess) liveRoutesPage(t *testing.T, project string, limit, offset int) (keys []string, total int) {
	t.Helper()
	var page struct {
		Issues []struct {
			Key string `json:"key"`
		} `json:"issues"`
		Total int `json:"total"`
	}
	answer := p.call(t, http.MethodGet,
		fmt.Sprintf("/api/v1/issues?project=%s&route_status=live&limit=%d&offset=%d", project, limit, offset), "", http.StatusOK)
	if err := json.Unmarshal(answer, &page); err != nil {
		t.Fatalf("decode the page at offset %d: %v: %s", offset, err, answer)
	}
	for _, issue := range page.Issues {
		keys = append(keys, issue.Key)
	}
	return keys, page.Total
}

// Both processes judge a route against one stored listener answer. A route A reads live reads the
// same on B, and again on A, after the listener stops listing its holder, inside the answer's life:
// B does not ask the listener for a copy of its own, so the listener answers one live-list read
// in all. A filtered listing paged across the two processes is cut from that one answer too: a
// page read on B after the listener's list has flipped holds the rest of the issues A's page was
// cut from, never issues judged against B's own later copy.
func TestBothProcessesJudgeARouteAgainstOneRoster(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	sre := listenerSession{SessionID: "sre-holder", Title: "sre", Roles: []string{"sre"}, Capabilities: []string{}}
	reviewer := listenerSession{SessionID: "reviewer-holder", Title: "reviewer", Roles: []string{"reviewer"}, Capabilities: []string{}}

	t.Run("an issue's route", func(t *testing.T) {
		listener := startFakeListener(t, sre)
		pair := startPair(t, rosterEnv(listener))
		project := uniqueProjectKey(t, "RST")
		pair.a.createProject(t, project, "One roster")
		key := pair.a.routeIssue(t, project, "Routed to sre", "role:sre")

		if got := pair.a.issueReach(t, key); got != "live sre-holder" {
			t.Fatalf("A reads %s while the listener lists the holder, want live sre-holder", got)
		}
		listener.setSessions()
		for _, reader := range []*dispatchProcess{pair.b, pair.a} {
			if got := reader.issueReach(t, key); got != "live sre-holder" {
				t.Fatalf("%s reads %s after the listener stopped listing the holder, want the stored live sre-holder",
					pair.name(reader), got)
			}
		}
		if calls := listener.sessionListings(); calls != 1 {
			t.Fatalf("the listener answered %d live-list reads, want 1: both processes judge against one stored answer", calls)
		}
	})

	t.Run("a filtered page", func(t *testing.T) {
		listener := startFakeListener(t, sre)
		pair := startPair(t, rosterEnv(listener))
		project := uniqueProjectKey(t, "RSP")
		pair.a.createProject(t, project, "One roster, paged")
		routedToSRE := make([]string, 0, 6)
		for index := range 6 {
			routedToSRE = append(routedToSRE, pair.a.routeIssue(t, project, fmt.Sprintf("SRE work %d", index), "role:sre"))
			pair.a.routeIssue(t, project, fmt.Sprintf("Review work %d", index), "role:reviewer")
		}

		first, firstTotal := pair.a.liveRoutesPage(t, project, 3, 0)
		listener.setSessions(reviewer)
		second, secondTotal := pair.b.liveRoutesPage(t, project, 3, 3)
		if firstTotal != 6 || secondTotal != 6 {
			t.Errorf("total reads %d on A and %d on B, want 6 on both", firstTotal, secondTotal)
		}
		paged := slices.Concat(first, second)
		slices.Sort(paged)
		want := slices.Clone(routedToSRE)
		slices.Sort(want)
		if !slices.Equal(paged, want) {
			t.Fatalf("page 1 on A holds %v and page 2 on B holds %v, want together exactly the issues routed to sre %v",
				first, second, routedToSRE)
		}
	})
}

type dashboardBuild struct {
	dir    string
	assets map[string][]byte
}

func writeDashboardBuild(t *testing.T, name string) dashboardBuild {
	t.Helper()
	build := dashboardBuild{dir: t.TempDir(), assets: map[string][]byte{}}
	entry := "/assets/index-" + name + ".js"
	build.assets[entry] = []byte("import './chunk-" + name + "-0.js'; console.log('" + name + "')")
	for i, size := range []int{1_747_955, 420_000, 96_000, 12_000, 2_000, 300, 1} {
		build.assets[fmt.Sprintf("/assets/chunk-%s-%d.js", name, i)] = bytes.Repeat([]byte(name), size)
	}
	build.assets["/assets/fonts/inter-"+name+".woff2"] = []byte{0x77, 0x4f, 0x46, 0x32, 0x00, byte(len(name))}
	build.assets["/assets/yjs-shared.js"] = []byte("export const yjs = 'the same in every build'")
	files := map[string][]byte{"index.html": []byte(`<!doctype html><html><head><script type="module" crossorigin src="` + entry + `"></script></head><body><div id="root"></div></body></html>`)}
	for path, content := range build.assets {
		files[strings.TrimPrefix(path, "/")] = content
	}
	for name, content := range files {
		file := filepath.Join(build.dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, content, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return build
}

func startOnBuild(t *testing.T, database string, build dashboardBuild) *dispatchProcess {
	t.Helper()
	process := startDispatchProcessWith(t, database, dispatchOptions{SigningKey: multiprocessSigningKey, Env: map[string]string{"DISPATCH_WEB_DIST": build.dir}})
	process.waitHealthy(t)
	return process
}

func getAsset(client *http.Client, p *dispatchProcess, path string, want []byte) error {
	response, err := client.Get(p.url(path))
	if err != nil {
		return fmt.Errorf("GET %s: %w", path, err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		return fmt.Errorf("GET %s: read: %w", path, err)
	}
	if response.StatusCode != http.StatusOK || !bytes.Equal(body, want) {
		return fmt.Errorf("GET %s: status %d with %d bytes, want 200 with the %d bytes on disk", path, response.StatusCode, len(body), len(want))
	}
	if got := response.Header.Get("Cache-Control"); got != "public, max-age=31536000, immutable" {
		return fmt.Errorf("GET %s: Cache-Control %q, want the immutable year", path, got)
	}
	return nil
}

// A rolling update runs two builds on one database, each process holding its own build's files
// alone: a page one process served asks the other for its chunks. Every file of either build
// answers 200 with its bytes from both processes.
func TestDashboardServesEveryFileOfEitherBuildFromBothProcesses(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	database := (&dispatchPair{database: storetest.Open(t)}).databaseURL(t)
	builds := []dashboardBuild{writeDashboardBuild(t, "a"), writeDashboardBuild(t, "b")}
	processes := []*dispatchProcess{startOnBuild(t, database, builds[0]), startOnBuild(t, database, builds[1])}

	for i, process := range processes {
		for j, build := range builds {
			for path, content := range build.assets {
				if err := getAsset(http.DefaultClient, process, path, content); err != nil {
					t.Errorf("process %s, build %s's file: %v", "AB"[i:i+1], "ab"[j:j+1], err)
				}
			}
		}
	}
}

// Every chunk a stale tab's route imports is asked for at once, by every such tab: a burst of 200
// concurrent requests for build A's files, every one but the shared chunk missing from B's disk, is
// answered 200 with each file's bytes by B.
func TestDashboardServesABurstOfTheOtherBuildsFiles(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	database := (&dispatchPair{database: storetest.Open(t)}).databaseURL(t)
	a := writeDashboardBuild(t, "a")
	startOnBuild(t, database, a)
	b := startOnBuild(t, database, writeDashboardBuild(t, "b"))
	paths := slices.Sorted(maps.Keys(a.assets))

	const burst = 200
	client := &http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: burst}}
	failures := make([]error, burst)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range burst {
		wg.Go(func() {
			<-start
			path := paths[i%len(paths)]
			failures[i] = getAsset(client, b, path, a.assets[path])
		})
	}
	close(start)
	wg.Wait()

	failed := 0
	for _, err := range failures {
		if err != nil {
			failed++
			t.Error(err)
		}
	}
	if failed > 0 {
		t.Fatalf("%d of %d concurrent requests for A's files to B failed:\n%s", failed, burst, b.Output.String())
	}
}

// A pod restarted on the build it ran writes no asset: the restart's publish writes no file's
// bytes and leaves every stored asset row as it was, renewing only the build's last start, and the
// restarted process still serves every file.
func TestDashboardRestartOnTheSameBuildWritesNoAssetBytes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pair := &dispatchPair{database: storetest.Open(t)}
	database := pair.databaseURL(t)
	build := writeDashboardBuild(t, "a")
	first := startOnBuild(t, database, build)
	if !first.logged(logLine("dispatch: published dashboard assets", "assets", strconv.Itoa(len(build.assets)), "written", strconv.Itoa(len(build.assets)))) {
		t.Fatalf("the first boot did not write every one of the build's %d files:\n%s", len(build.assets), first.Output.String())
	}
	assetRows := func() string {
		var rows string
		if err := pair.database.Pool.QueryRow(ctx, `select string_agg(path || ':' || xmin::text || ':' || created_at::text, ',' order by path) from dashboard_assets`).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		return rows
	}
	lastStarted := func() time.Time {
		var at time.Time
		if err := pair.database.Pool.QueryRow(ctx, `select last_started_at from dashboard_builds`).Scan(&at); err != nil {
			t.Fatal(err)
		}
		return at
	}
	rowsBefore, startedBefore := assetRows(), lastStarted()
	first.Terminate(t)
	first.WaitExit(t, "SIGTERM")

	restarted := startOnBuild(t, database, build)

	if !restarted.logged(logLine("dispatch: published dashboard assets", "assets", strconv.Itoa(len(build.assets)), "written", "0")) {
		t.Errorf("the restart wrote asset bytes, want none:\n%s", restarted.Output.String())
	}
	if rowsAfter := assetRows(); rowsAfter != rowsBefore {
		t.Errorf("the restart changed asset rows: before %s, after %s", rowsBefore, rowsAfter)
	}
	if startedAfter := lastStarted(); !startedAfter.After(startedBefore) {
		t.Errorf("the build's last start is %s after the restart, want later than %s", startedAfter, startedBefore)
	}
	for path, content := range build.assets {
		if err := getAsset(http.DefaultClient, restarted, path, content); err != nil {
			t.Error(err)
		}
	}
}

func dashboardBuildsOf(t *testing.T, p *dispatchProcess) (serving string, live []string) {
	t.Helper()
	var answer struct {
		Serving string   `json:"serving"`
		Live    []string `json:"live"`
	}
	if err := json.Unmarshal(p.call(t, http.MethodGet, "/api/v1/dashboard/builds", "", http.StatusOK), &answer); err != nil {
		t.Fatal(err)
	}
	return answer.Serving, answer.Live
}

// A tab offers "A new version is available" only when one build is live and it is not the tab's,
// so the builds route is what a rolling update shows it. While A and B run both builds are live,
// whichever process answers; once B shuts down gracefully it has deregistered and only A's build
// is; and a process that stopped beating without deregistering drops out once its heartbeat is
// older than the live window, aged here in the database rather than waited for.
func TestDashboardBuildsAnswersTheBuildsTheLiveProcessesServe(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	ctx := context.Background()
	pair := &dispatchPair{database: storetest.Open(t)}
	database := pair.databaseURL(t)
	const entryA, entryB = "/assets/index-a.js", "/assets/index-b.js"
	buildB := writeDashboardBuild(t, "b")
	a := startOnBuild(t, database, writeDashboardBuild(t, "a"))
	b := startOnBuild(t, database, buildB)

	for _, process := range []struct {
		name    string
		p       *dispatchProcess
		serving string
	}{{"A", a, entryA}, {"B", b, entryB}} {
		if serving, live := dashboardBuildsOf(t, process.p); serving != process.serving || !slices.Equal(live, []string{entryA, entryB}) {
			t.Errorf("process %s with both live: serving %q, live %q; want %q and both builds", process.name, serving, live, process.serving)
		}
	}

	b.Terminate(t)
	b.WaitExit(t, "SIGTERM")
	if serving, live := dashboardBuildsOf(t, a); serving != entryA || !slices.Equal(live, []string{entryA}) {
		t.Fatalf("after B shut down: serving %q, live %q; want %q alone", serving, live, entryA)
	}

	var instance string
	if err := pair.database.Pool.QueryRow(ctx, `
		insert into server_processes (instance, dashboard_build, signing_keys, schema_version, schema_creatable, owner_lock_protocol)
		values (gen_random_uuid(), $1, '{fingerprint}', $2, $3, $4)
		returning instance::text`, routes.DashboardBuild(buildB.dir), pmdoc.SchemaVersion(), pmdoc.SchemaCreatable(), store.OwnerLockProtocol).Scan(&instance); err != nil {
		t.Fatal(err)
	}
	if _, live := dashboardBuildsOf(t, a); !slices.Equal(live, []string{entryA, entryB}) {
		t.Fatalf("with a beating process on B's build: live %q, want both builds", live)
	}
	if _, err := pair.database.Pool.Exec(ctx, `
		update server_processes set heartbeat_at = now() - make_interval(secs => $2) where instance = $1::uuid`,
		instance, processes.LiveWindow.Seconds()+1); err != nil {
		t.Fatal(err)
	}
	if _, live := dashboardBuildsOf(t, a); !slices.Equal(live, []string{entryA}) {
		t.Fatalf("after its heartbeat aged past the live window: live %q, want %q alone", live, entryA)
	}
}

var keywordFillLostHoldLine = logLine("dispatch: the keyword fill's hold is lost; it writes nothing more and stands by")

const keywordFillTakeOverWithin = 30 * time.Second

func keywordFillFailoverOptions() dispatchOptions {
	return dispatchOptions{
		SigningKey: multiprocessSigningKey,
		Env: map[string]string{
			"DISPATCH_TEST_SEARCH_FILL_SHORT_HOLD":    "1",
			"DISPATCH_TEST_SEARCH_FILL_STANDBY_RETRY": "1s",
		},
	}
}

// A killed holder does not release its hold, so its hold lapses and the process that stood by takes
// it within keywordFillTakeOverWithin of the kill and writes the events written since, whose rows
// wait on the event horizon, which waits on the database's open event writes, bounded by the test
// binary's deadline (textversionstest.AwaitRowsUntil). Every batch before the kill is the first
// process's and every batch after is the second's, and every event has exactly its row.
func TestTheKeywordFillMovesToTheOtherProcessWhenItsHolderIsKilled(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	database := storetest.Open(t)
	textversionstest.SeedIssue(t, database)
	writes := recordKeywordFillWrites(t, database)
	url := databaseURLOf(t, database)
	options := keywordFillFailoverOptions()
	first := startDispatchProcessWith(t, url, options)
	first.waitHealthy(t)
	firstHolder := keywordFillHolder(t, first, 30*time.Second)
	second := startDispatchProcessWith(t, url, options)
	second.waitHealthy(t)
	second.waitForLog(t, 30*time.Second, keywordFillStandbyLine)

	before := writeKeywordFillComments(t, database, 50)
	textversionstest.AwaitRowsUntil(t, database, before, nil)
	first.kill(t)
	killed := time.Now()
	after := writeKeywordFillComments(t, database, 50)
	secondHolder := keywordFillHolder(t, second, keywordFillTakeOverWithin-time.Since(killed))
	textversionstest.AwaitRowsUntil(t, database, after, nil)
	t.Logf("the second process wrote the events written after the kill %v after it", time.Since(killed).Round(time.Millisecond))

	requireKeywordFillWritersInTurn(t, writes(), firstHolder, secondHolder)
	textversionstest.RequireOnlyRowsOf(t, database, textversionstest.OneEach(slices.Concat(before, after)...))
}

// A process killed while it catches up a backlog leaves its cursor where its last
// batch committed, and the process that starts after it continues from that cursor: its first batch
// starts past it, the rows the killed process wrote are left as they are, and at the end every
// event has exactly its row, none written twice and none missed.
//
// The row lets the first process's batches through one at a time on an exclusive lock of the
// cursor's table (keywordFillStepper) and kills the process, the lock held, once the cursor has
// reached the 2,000th event: no batch of it can commit after the cursor read under the lock, so
// that cursor is the one it left, however fast the database writes the backlog and however long
// the test waits between its reads. Every wait of the row is bounded by the test binary's deadline
// alone.
func TestTheKeywordFillContinuesFromItsCursorInANewProcess(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	textversionstest.SeedIssue(t, database)
	writes := recordKeywordFillWrites(t, database)
	ids := writeKeywordFillComments(t, database, 3501)
	last := ids[len(ids)-1]
	url := databaseURLOf(t, database)
	patience := func() time.Duration { return testwait.Bounded(t, 24*time.Hour, 30*time.Second) }

	step := keywordFillStepper(t, database)
	options := keywordFillFailoverOptions()
	first := startDispatchProcessWith(t, url, options)
	firstHolder := keywordFillHolder(t, first, patience())
	left := step.through(t, ids[1999])
	first.kill(t)
	step.release(t)
	if left >= last {
		t.Fatalf("the first process was killed at cursor %d, past the last event %d: it had caught up already", left, last)
	}
	kept := keywordRowsThrough(t, database, left)

	second := startDispatchProcessWith(t, url, options)
	secondHolder := keywordFillHolder(t, second, patience())
	testwait.UntilPolling(t, 200*time.Millisecond, "the new process to write every event's rows", func() (int64, bool) {
		cursor := textversionstest.Cursor(t, database)
		return cursor, cursor == last
	})

	recorded := writes()
	requireKeywordFillWritersInTurn(t, recorded, firstHolder, secondHolder)
	for i, write := range recorded {
		if write.holder != secondHolder {
			continue
		}
		if i == 0 || recorded[i-1].eventID != left || write.eventID <= left {
			t.Errorf("the new process's first batch moved the cursor to %d after %v; want a batch past the cursor %d the killed process left",
				write.eventID, recorded[max(i-1, 0)], left)
		}
		break
	}
	if got := keywordRowsThrough(t, database, left); got != kept {
		t.Errorf("the rows of the events through the cursor %d were %s when the first process was killed and are %s now: the new process wrote them again",
			left, kept, got)
	}
	textversionstest.RequireOnlyRowsOf(t, database, textversionstest.OneEach(ids...))
}

// A holder frozen with its connections open - a long garbage collection pause, a host that stops
// scheduling it - renews nothing, so its hold lapses on the database's clock and the standby takes
// it within keywordFillTakeOverWithin and writes the events written meanwhile. Once the frozen
// process resumes it finds its hold lost, says so and stands by, and writes nothing: every batch
// from the standby's first on is the standby's, across a window of events written after the
// resume, and every event has exactly its row. A batch the freeze caught in its transaction is
// ended by the batch's own idle_in_transaction_session_timeout, and any batch the resumed process
// begins finds in duty_holds that the hold is not its own (filler.batch).
func TestAFrozenKeywordFillHolderIsTakenOverAndWritesNothingOnceResumed(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	database := storetest.Open(t)
	textversionstest.SeedIssue(t, database)
	writes := recordKeywordFillWrites(t, database)
	url := databaseURLOf(t, database)
	options := keywordFillFailoverOptions()
	frozenOptions := options
	frozenOptions.OwnProcessGroup = true
	frozen := startDispatchProcessWith(t, url, frozenOptions)
	frozen.waitHealthy(t)
	frozenHolder := keywordFillHolder(t, frozen, 30*time.Second)
	standby := startDispatchProcessWith(t, url, options)
	standby.waitHealthy(t)
	standby.waitForLog(t, 30*time.Second, keywordFillStandbyLine)

	before := writeKeywordFillComments(t, database, 20)
	textversionstest.AwaitRowsUntil(t, database, before, nil)
	frozenAt := frozen.signal(t, syscall.SIGSTOP)
	resumed := false
	t.Cleanup(func() {
		if !resumed {
			_ = frozen.Cmd.Process.Signal(syscall.SIGCONT)
		}
	})
	waitFrozen(t, frozen, 10*time.Second)

	whileFrozen := writeKeywordFillComments(t, database, 20)
	standbyHolder := keywordFillHolder(t, standby, keywordFillTakeOverWithin-time.Since(frozenAt))
	textversionstest.AwaitRowsUntil(t, database, whileFrozen, nil)
	t.Logf("the standby took the hold and wrote the events written meanwhile %v after the holder was frozen",
		time.Since(frozenAt).Round(time.Millisecond))

	resumedAt := frozen.signal(t, syscall.SIGCONT)
	resumed = true
	frozen.waitForLog(t, 30*time.Second, keywordFillLostHoldLine)
	frozen.waitForLog(t, 30*time.Second, keywordFillStandbyLine)
	t.Logf("the resumed process reported its hold lost and stood by %v after it resumed", time.Since(resumedAt).Round(time.Millisecond))
	var afterResume []int64
	for range 6 {
		afterResume = append(afterResume, writeKeywordFillComments(t, database, 5)...)
		time.Sleep(textversions.ShortTestHoldRenewal / 2)
	}
	textversionstest.AwaitRowsUntil(t, database, afterResume, nil)

	requireKeywordFillWritersInTurn(t, writes(), frozenHolder, standbyHolder)
	textversionstest.RequireOnlyRowsOf(t, database, textversionstest.OneEach(slices.Concat(before, whileFrozen, afterResume)...))
	select {
	case <-frozen.Exited:
		t.Fatalf("the resumed process exited; it should stand by for the hold:\n%s", frozen.Output.String())
	default:
	}
}

type keywordFillWrite struct {
	holder  string
	eventID int64
}

func recordKeywordFillWrites(t *testing.T, database *store.Store) func() []keywordFillWrite {
	t.Helper()
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `
		create table keyword_fill_writes (n bigserial primary key, holder text not null, event_id bigint not null);
		create function keyword_fill_write() returns trigger language plpgsql as $$
		begin
			insert into keyword_fill_writes (holder, event_id) values (coalesce(new.holder::text, ''), new.event_id);
			return new;
		end $$;
		create trigger keyword_fill_write after insert or update on search_text_versions_fill
			for each row execute function keyword_fill_write();
	`); err != nil {
		t.Fatalf("record the keyword fill's writes: %v", err)
	}
	return func() []keywordFillWrite {
		t.Helper()
		rows, err := database.Pool.Query(ctx, `select holder, event_id from keyword_fill_writes order by n`)
		if err != nil {
			t.Fatalf("read the keyword fill's writes: %v", err)
		}
		recorded, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (keywordFillWrite, error) {
			var write keywordFillWrite
			err := row.Scan(&write.holder, &write.eventID)
			return write, err
		})
		if err != nil {
			t.Fatalf("read the keyword fill's writes: %v", err)
		}
		return recorded
	}
}

func keywordFillHolder(t *testing.T, p *dispatchProcess, within time.Duration) string {
	t.Helper()
	p.waitForLog(t, within, keywordFillTookLine)
	line := p.logLines(keywordFillTookLine)[0]
	holder, found := line.Field("holder")
	if !found {
		t.Fatalf("the line that took the keyword fill's hold names no holder: %s", line.Raw)
	}
	return holder
}

func requireKeywordFillWritersInTurn(t *testing.T, recorded []keywordFillWrite, first, second string) {
	t.Helper()
	turn := first
	for i, write := range recorded {
		if write.holder == second {
			turn = second
		}
		if write.holder != turn {
			t.Fatalf("write %d of the cursor row is %+v, in %s's turn; want every write %s's until %s's first, and %s's from then on: %+v",
				i, write, turn, first, second, second, recorded)
		}
	}
	if turn != second {
		t.Fatalf("the cursor row was never written by %s, which took the hold: %+v", second, recorded)
	}
}

type keywordFillSteps struct {
	database *store.Store
	held     pgx.Tx
}

func keywordFillStepper(t *testing.T, database *store.Store) *keywordFillSteps {
	t.Helper()
	return &keywordFillSteps{database: database, held: keywordFillLockCursorTable(t, database)}
}

func keywordFillLockCursorTable(t *testing.T, database *store.Store) pgx.Tx {
	t.Helper()
	tx, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin a lock of the keyword fill's cursor: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	if _, err := tx.Exec(context.Background(), `lock table search_text_versions_fill in exclusive mode`); err != nil {
		t.Fatalf("lock the keyword fill's cursor: %v", err)
	}
	return tx
}

func (s *keywordFillSteps) through(t *testing.T, target int64) int64 {
	t.Helper()
	ctx := context.Background()
	for {
		var cursor int64
		if err := s.held.QueryRow(ctx,
			`select coalesce((select event_id from search_text_versions_fill where id = 1), 0)`).Scan(&cursor); err != nil {
			t.Fatalf("read the keyword fill's cursor under its lock: %v", err)
		}
		if cursor >= target {
			return cursor
		}
		testwait.Until(t, "a batch of the keyword fill to wait on its cursor", func() (int, bool) {
			waiting, err := storetest.LockWaiters(ctx, s.held)
			if err != nil {
				t.Fatal(err)
			}
			return waiting, waiting >= 1
		})
		next, err := s.database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the next lock of the keyword fill's cursor: %v", err)
		}
		prev, locked, asked := s.held, make(chan error, 1), false
		t.Cleanup(func() {
			if asked {
				_ = prev.Rollback(context.Background())
				<-locked
			}
			_ = next.Rollback(context.Background())
		})
		var pid uint32
		if err := next.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
			t.Fatalf("read the next lock's backend: %v", err)
		}
		asked = true
		go func() {
			_, err := next.Exec(ctx, `lock table search_text_versions_fill in exclusive mode`)
			locked <- err
		}()
		testwait.Until(t, "the next lock of the keyword fill's cursor to queue behind the batch", func() (bool, bool) {
			queued, err := storetest.QueuedBehind(ctx, s.held, pid)
			if err != nil {
				t.Fatalf("read the lock queue of the keyword fill's cursor: %v", err)
			}
			return queued, queued
		})
		if err := s.held.Rollback(ctx); err != nil {
			t.Fatalf("let a batch of the keyword fill through: %v", err)
		}
		err = testwait.Receive(t, "the next lock of the keyword fill's cursor once the batch ended", locked)
		asked = false
		if err != nil {
			t.Fatalf("lock the keyword fill's cursor after the batch: %v", err)
		}
		s.held = next
	}
}

func (s *keywordFillSteps) release(t *testing.T) {
	t.Helper()
	if err := s.held.Rollback(context.Background()); err != nil {
		t.Fatalf("release the keyword fill's cursor: %v", err)
	}
}

func keywordRowsThrough(t *testing.T, database *store.Store, cursor int64) string {
	t.Helper()
	var count int
	var writers string
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*), coalesce(string_agg(distinct xmin::text, ',' order by xmin::text), '')
		  from search_text_versions where event_id <= $1
	`, cursor).Scan(&count, &writers); err != nil {
		t.Fatalf("read the keyword rows through event %d: %v", cursor, err)
	}
	return fmt.Sprintf("%d rows written by transactions [%s]", count, writers)
}
