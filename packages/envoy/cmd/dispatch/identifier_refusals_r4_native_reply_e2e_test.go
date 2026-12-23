//go:build e2e

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/testnatsstream"
)

func init() {
	registerR4Case(r4Case{
		Name:  "target-read/reply-role-holder",
		PRow:  "P03",
		DRows: []string{"D05"},
		Run:   r4NativeCaseTargetReadReplyRoleHolder,
	})
	registerR4Case(r4Case{
		Name:  "native/slot-d/role-publish-attempt",
		PRow:  "P03",
		DRows: []string{"D05", "D33"},
		Run:   r4NativeCaseSlotDRolePublishAttempt,
	})
}

// r4NativePostKind is one of the two posts Dispatch delivers to a role through publishForRole: a
// comment's mention and a targeted message, with the attempt table, receipt and reply route of each.
type r4NativePostKind struct {
	name, path, table, idColumn, receipt, reply, source string
}

var r4NativePostKinds = []r4NativePostKind{
	{name: "comment", path: "comments", table: "comment_deliveries", idColumn: "comment_id", receipt: "comment.delivery", reply: "/api/v1/comments/%s/reply", source: "comments.id"},
	{name: "message", path: "messages", table: "message_deliveries", idColumn: "message_id", receipt: "message.delivery", reply: "/api/v1/messages/%s/reply", source: "messages.id"},
}

// r4NativeRoleClaimRead matches the listener's bus read of role's claim record
// (store.Registry.RoleClaim): a direct get of its key, or a stream message get of the key's last
// value. Every resolution of the role's holder makes it before it reads the holder's session.
func r4NativeRoleClaimRead(role string) func(subject string, payload []byte) bool {
	key := "$KV.envoy_roles." + role
	return func(subject string, payload []byte) bool {
		if subject == "$JS.API.DIRECT.GET.KV_envoy_roles."+key {
			return true
		}
		if subject != "$JS.API.STREAM.MSG.GET.KV_envoy_roles" {
			return false
		}
		var req struct {
			LastBySubj string `json:"last_by_subj"`
		}
		return json.Unmarshal(payload, &req) == nil && req.LastBySubj == key
	}
}

// r4NativeReadRefreshFailed reports whether text carries the listener's failed session read of a
// role's holder (session.SessionRegistry.Refresh, under roles.ReadError) on a bus that was already
// reconnecting, rather than a read the cut overtook, which ends on a bare deadline.
func r4NativeReadRefreshFailed(text string) bool {
	return strings.Contains(text, "read role holder session: read session ") &&
		strings.Contains(text, " from the bucket: bus: NATS is reconnecting:")
}

// r4NativeRoleRig is one build's stack for a role case, with role's claim naming holder, and what
// its fault proxy does with the listener calls Dispatch makes for that role.
type r4NativeRoleRig struct {
	// t is the test the rig was started in, which a forward of a role read to the listener that
	// times out fails (identifierListenerCallFailure).
	t      *testing.T
	eph    *r4NativeEphemeralStack
	role   string
	holder string
	issue  string
	// busMark is the offset of the listener's output from which the next restore of its bus reads
	// its clients' disconnects and reconnects (r4NativeRestoreListenerBus); the test's goroutine
	// alone reads and writes it.
	busMark int

	mu sync.Mutex
	// answering adds answering to the listener's 404 of a role read, which sends Dispatch's
	// delivery to publishForRole (unheldRoleTarget): no Legion project answers for the role on
	// these stacks, so this is staged as native/slot-d/publish's Dispatch subcase stages it.
	answering bool
	// The listener's bus is cut after the claim read of the next publish when cutOnPublish is set,
	// once its listener has decided every copy it was given (armCutOnceDecided).
	cutOnPublish bool
	// native404, when set, answers each publish in place of the listener.
	native404 []byte
	// replay, when set, answers the replayOn-th role read since arm in place of the listener
	// (replayLocked); replayed records that it did, and mismatch what that read named instead.
	replay    *r4NativeRoleCapture
	replayOn  int
	replayed  bool
	mismatch  string
	reads     int
	publishes int
	fired     <-chan struct{}
}

// r4NativeStartRoleRig starts build input's stack for a role case under name: its own NATS, its
// listener's bus behind the proxy a case cuts (Probes.ListenerNATS), role's claim naming holder,
// and an issue. The delivery sweep is held off so that no sweep send claims an attempt the case
// compares, and the take-over window is shorter than the first retry's wait, so Dispatch tries a
// failed publish once (retryableDeliveryFailure).
func r4NativeStartRoleRig(t *testing.T, h *identifierRefusalsHarness, name string, input identifierRoleInput, role, holder string) *r4NativeRoleRig {
	t.Helper()
	_, directNATS := testnats.Start(t)
	bustest.ProvisionStream(t, []string{directNATS}, testnatsstream.Settings{})
	bustest.ProvisionURL(t, directNATS, 1)
	eph := r4NativeStartEphemeralStack(t, r4NativeEphemeralOpts{
		Role:    name,
		Input:   input,
		Rig:     h.Rig,
		NATSURL: directNATS,
		ExtraEnv: map[string]string{
			"DISPATCH_TEST_LISTENER_TAKEOVER_WINDOW":   "200ms",
			"DISPATCH_TEST_MAINTENANCE_SWEEP_INTERVAL": "1h",
		},
	})
	rr := &r4NativeRoleRig{t: t, eph: eph, role: role, holder: holder, busMark: eph.Stack.Listener.Output.Len()}
	rr.putClaim(t)
	rr.issue = r4NativeCreateIssue(t, eph.Stack, "R4 role case")
	eph.ListenerProxy.SetIntercept(rr.intercept)
	return rr
}

func (rr *r4NativeRoleRig) putClaim(t *testing.T) {
	t.Helper()
	r4NativePutKVJSON(t, rr.eph.Stack.Probes.NATSJetStream, "envoy_roles", rr.role, map[string]any{
		"holder_session_id":   rr.holder,
		"claimed_at":          time.Now().UnixMilli(),
		"previous_session_id": "",
	})
}

func (rr *r4NativeRoleRig) setAnswering(answering bool) {
	rr.mu.Lock()
	rr.answering = answering
	rr.mu.Unlock()
}

func (rr *r4NativeRoleRig) setNative404(body []byte) {
	rr.mu.Lock()
	rr.native404 = body
	rr.mu.Unlock()
}

// arm starts a count of the role reads and publishes Dispatch makes, with no read replayed,
// cutting the listener's bus after the claim read of the next publish when cutOnPublish is set
// (armCutOnceDecided).
func (rr *r4NativeRoleRig) arm(cutOnPublish bool) {
	rr.mu.Lock()
	defer rr.mu.Unlock()
	rr.reads, rr.publishes, rr.fired = 0, 0, nil
	rr.cutOnPublish = cutOnPublish
	rr.replay, rr.replayOn, rr.replayed, rr.mismatch = nil, 0, false, ""
}

// replayRead has the read-th role read since arm answered with capture's answer in place of the
// listener (replayLocked).
func (rr *r4NativeRoleRig) replayRead(read int, capture *r4NativeRoleCapture) {
	rr.mu.Lock()
	defer rr.mu.Unlock()
	rr.replay, rr.replayOn = capture, read
}

// replayState is whether the replay answered its read since arm, and what that read named in
// place of the capture's path and query where it did not.
func (rr *r4NativeRoleRig) replayState() (replayed bool, mismatch string) {
	rr.mu.Lock()
	defer rr.mu.Unlock()
	return rr.replayed, rr.mismatch
}

// replayLocked is the capture that answers r, the role read rr has just counted: the replay's,
// where r is the read it was armed for and names exactly the path and query the capture sent, and
// nil for every other read, which the listener answers. The read it was armed for that names
// another request is recorded in mismatch. rr.mu is held.
func (rr *r4NativeRoleRig) replayLocked(r *http.Request) *r4NativeRoleCapture {
	if rr.replay == nil || rr.reads != rr.replayOn {
		return nil
	}
	if mismatch := r4NativeReplayMismatch(rr.replay, r.URL.EscapedPath(), r.URL.RawQuery); mismatch != "" {
		rr.mismatch = mismatch
		return nil
	}
	rr.replayed = true
	return rr.replay
}

// counts is the role reads and publishes Dispatch made since arm, and whether the cut fired.
func (rr *r4NativeRoleRig) counts() (reads, publishes int, cut bool) {
	rr.mu.Lock()
	reads, publishes, fired := rr.reads, rr.publishes, rr.fired
	rr.mu.Unlock()
	if fired != nil {
		select {
		case <-fired:
			cut = true
		default:
		}
	}
	return reads, publishes, cut
}

// intercept runs on the fault proxy's goroutine, so it reports a failed listener call as a 502 to
// Dispatch rather than failing the test there, and records a replayed read's mismatch for the case
// to fail on (replayLocked).
func (rr *r4NativeRoleRig) intercept(w http.ResponseWriter, r *http.Request) bool {
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/v1/roles/"+rr.role:
		rr.mu.Lock()
		rr.reads++
		replay := rr.replayLocked(r)
		answering := rr.answering
		rr.mu.Unlock()
		if replay != nil {
			maps.Copy(w.Header(), replay.answer.header.Clone())
			w.Header().Del("Content-Length")
			w.WriteHeader(replay.answer.status)
			_, _ = w.Write(replay.answer.body)
			return true
		}
		if !answering {
			return false
		}
		s := rr.eph.Stack
		req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, s.Listener.url(r.URL.RequestURI()), nil)
		if err != nil {
			w.WriteHeader(http.StatusBadGateway)
			return true
		}
		req.Header.Set("Authorization", "Bearer "+idRefListenerAPIToken)
		// This runs on the proxy's goroutine, where a test may not FailNow, so the failure is
		// reported with t.Error and the forward still answers Dispatch.
		resp, err := s.DirectHTTP.Do(req)
		if err != nil {
			if failure := identifierListenerCallFailure(rr.t, req.Method, req.URL.String(), err); failure != "" {
				rr.t.Error(failure)
			}
			w.WriteHeader(http.StatusBadGateway)
			return true
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			if failure := identifierListenerCallFailure(rr.t, req.Method, req.URL.String(), err); failure != "" {
				rr.t.Error(failure)
			}
			w.WriteHeader(http.StatusBadGateway)
			return true
		}
		if resp.StatusCode == http.StatusNotFound {
			var refusal map[string]any
			if json.Unmarshal(body, &refusal) == nil {
				refusal["answering"] = true
				body, _ = json.Marshal(refusal)
			}
		}
		maps.Copy(w.Header(), resp.Header)
		w.Header().Del("Content-Length")
		w.WriteHeader(resp.StatusCode)
		_, _ = w.Write(body)
		return true
	case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/publish":
		rr.mu.Lock()
		rr.publishes++
		cut := rr.cutOnPublish
		rr.cutOnPublish = false
		native404 := rr.native404
		rr.mu.Unlock()
		if cut {
			fired := rr.armCutOnceDecided(r.Context())
			rr.mu.Lock()
			rr.fired = fired
			rr.mu.Unlock()
		}
		if native404 == nil {
			return false
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write(native404)
		return true
	}
	return false
}

// r4NativeCutHoldBound bounds the hold of the publish that arms a role rig's cut
// (armCutOnceDecided). Dispatch gives the publish envoy.CallWindow, 5 s (internal/dispatch/envoy
// client.go:380 at B, :382 at H), and the session read the cut fails takes the listener's
// roleHolderReadTimeout, 2 s (cmd/listener/role_holder.go:543 at B, :544 at H), of it, so the
// publish still meets that refusal inside its window.
const r4NativeCutHoldBound = 2 * time.Second

// armCutOnceDecided holds the publish that arms the cut, unchanged, until rr's listener has decided
// every copy its outbox gave it (r4NativeAwaitCopiesDecided), reads that once more, and then arms
// the cut after the claim read of rr's role. The post that makes the publish also puts its event's
// copy on each agent subject it reaches, and the listener stores that copy's wake only on a bus the
// cut has not closed, so without the hold the wake lands inside the window on a build whose
// listener decides the copy before the cut and on no other. Work still owed fails the case, named;
// the publish goes on either way, so the try ends as it would.
func (rr *r4NativeRoleRig) armCutOnceDecided(ctx context.Context) <-chan struct{} {
	s := rr.eph.Stack
	if err := r4NativeAwaitCopiesDecided(ctx, s, r4NativeCutHoldBound); err != nil {
		rr.t.Error(err)
	} else if pending, err := r4NativeCopiesUndecided(ctx, s); err != nil {
		rr.t.Errorf("%s: read what its listener owes just before the cut: %v", s.Role, err)
	} else if pending != "" {
		rr.t.Errorf("%s: its listener owes work again just before the cut: %s", s.Role, pending)
	}
	return s.Probes.ListenerNATS.ArmCutAfter(r4NativeRoleClaimRead(rr.role), 1)
}

// r4NativeCopiesUndecided is what s owes before a cut of its listener's bus may fall: each event
// its outbox has yet to publish (unpublishedEventPredicate), by id and type, and once none is left,
// each message its listener's durable has yet to decide and each agent wake its sends owe
// (r4OwedWakesPending). The events are read first because the outbox writes an event's published_at
// only once its sends reached their destinations (recordBatch, internal/dispatch/outbox
// publisher.go:1069 at B, :1070 at H), so a durable read after them finds each copy, decided or
// not. It is empty once nothing is owed.
func r4NativeCopiesUndecided(ctx context.Context, s *identifierRoleStack) (string, error) {
	var events []string
	if err := s.Pool.QueryRow(ctx, `select coalesce(array_agg(id::text || ' ' || type order by id), '{}') from events where `+unpublishedEventPredicate).Scan(&events); err != nil {
		return "", fmt.Errorf("%s: read the events its outbox has yet to publish: %w", s.Role, err)
	}
	if len(events) > 0 {
		return "events its outbox has yet to publish: " + strings.Join(events, ", "), nil
	}
	pending, _, err := r4OwedWakesPending(ctx, s)
	return pending, err
}

// r4NativeAwaitCopiesDecided waits, for at most bound, until r4NativeCopiesUndecided reads nothing
// owed on s, and answers the reading's error, or once bound has passed, an error naming its last
// reading.
func r4NativeAwaitCopiesDecided(ctx context.Context, s *identifierRoleStack, bound time.Duration) error {
	var pending string
	var err error
	identifierAwait(bound, func() bool {
		pending, err = r4NativeCopiesUndecided(ctx, s)
		return err != nil || pending == ""
	})
	if err != nil || pending == "" {
		return err
	}
	return fmt.Errorf("%s: the publish that arms its listener's cut waited %s for the listener to decide every copy it was given; last reading: %s", s.Role, bound, pending)
}

// TestR4NativeCutHoldWaitsForEachCopyItsListenerOwes holds the hold of a role rig's cut
// (r4NativeAwaitCopiesDecided) to what it waits for, on a database and a stream no Dispatch and no
// listener serve, so nothing it waits for ever comes on its own: an event the outbox has not
// published fails the wait at its bound naming the event, and once the event is published, its
// copy on a session's agent subject, which no durable takes and whose wake the stream does not
// hold, fails it naming the wake the copy owes. With the wake stored and the copy acknowledged the
// wait ends.
func TestR4NativeCutHoldWaitsForEachCopyItsListenerOwes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	var event int64
	if err := database.Pool.QueryRow(ctx, `
		with project as (insert into projects (key, name, default_assignee) values ('R4HOLD', 'R4HOLD', 'alice') returning key)
		insert into events (project_key, seq, type, actor, payload, notify)
		select key, 1, 'project.updated', '{"kind":"user","id":"ada@example.test"}', '{}', true from project
		returning id`).Scan(&event); err != nil {
		t.Fatalf("seed an unpublished event: %v", err)
	}
	pool, err := pgxpool.NewWithConfig(ctx, database.Pool.Config())
	if err != nil {
		t.Fatalf("open a pool on the database: %v", err)
	}
	t.Cleanup(pool.Close)
	_, natsURL := testnats.Start(t)
	bustest.ProvisionStream(t, []string{natsURL}, testnatsstream.Settings{})
	nc, err := natsgo.Connect(natsURL)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(nc.Close)
	js, err := nc.JetStream()
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	const session = "0195d1a0-3242-7000-8000-00000000c0d5"
	durable, err := r4ListenerDurableFor([]string{"ENVOY_MACHINE_ID=fixture-listener", "ENVOY_CONSUMER_NAMES=fixed"})
	if err != nil {
		t.Fatal(err)
	}
	subject := contracts.LegacyAgentSubject(session)
	if _, err := js.AddConsumer(bus.Stream, &natsgo.ConsumerConfig{Durable: durable, FilterSubject: subject, AckPolicy: natsgo.AckExplicitPolicy}); err != nil {
		t.Fatalf("create the durable: %v", err)
	}
	dedupe := fmt.Sprintf("dispatch-%d", event)
	copied, err := json.Marshal(contracts.Envelope{EventID: dedupe, Source: "dispatch", Topic: subject, DedupeKey: dedupe})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.Publish(subject, copied, natsgo.MsgId(dedupe)); err != nil {
		t.Fatalf("store the copy: %v", err)
	}
	s := &identifierRoleStack{Role: "R4HOLD", Pool: pool, Listener: &nativeListenerProcess{}, Probes: &identifierExternalProbes{NATSJetStream: js, ListenerDurable: durable}}
	const bound = 500 * time.Millisecond
	wake := "legion.wake.agent." + session + "." + dedupe
	for _, step := range []struct {
		name, want string
		before     string
	}{
		{name: "an unpublished event", want: fmt.Sprintf("events its outbox has yet to publish: %d project.updated", event)},
		{name: "a copy whose wake the stream does not hold", want: "owes " + wake, before: fmt.Sprintf(`update events set published_at = now() where id = %d`, event)},
	} {
		if step.before != "" {
			if _, err := database.Pool.Exec(ctx, step.before); err != nil {
				t.Fatalf("%s: %v", step.name, err)
			}
		}
		err := r4NativeAwaitCopiesDecided(ctx, s, bound)
		if err == nil {
			t.Fatalf("%s: the hold ended, want it to fail at its bound", step.name)
		}
		if !strings.Contains(err.Error(), "waited "+bound.String()) || !strings.Contains(err.Error(), step.want) {
			t.Errorf("%s: the hold failed with %q, want its bound and %q named", step.name, err, step.want)
		}
		t.Logf("must-fail control, %s: %v", step.name, err)
	}
	if _, err := js.Publish(bus.LegionWakeTopic, []byte(`{"kind":"agent_message"}`), natsgo.MsgId(wake)); err != nil {
		t.Fatalf("store the wake: %v", err)
	}
	sub, err := js.PullSubscribe(subject, durable, natsgo.Bind(bus.Stream, durable))
	if err != nil {
		t.Fatalf("bind the durable: %v", err)
	}
	msgs, err := sub.Fetch(1, natsgo.MaxWait(10*time.Second))
	if err != nil || len(msgs) != 1 {
		t.Fatalf("take the copy: %d messages, %v", len(msgs), err)
	}
	if err := msgs[0].AckSync(); err != nil {
		t.Fatalf("acknowledge the copy: %v", err)
	}
	if err := r4NativeAwaitCopiesDecided(ctx, s, bound); err != nil {
		t.Errorf("with the event published, the copy acknowledged and its wake stored, the hold failed: %v", err)
	}
}

// reconnect restores the listener's bus and waits until each bus client the cut closed has
// reconnected and the listener reads the role from its bus again (r4NativeRestoreListenerBus), any
// text a failure names masked by mask.
func (rr *r4NativeRoleRig) reconnect(t *testing.T, mask func(string) string) {
	t.Helper()
	s := rr.eph.Stack
	rr.busMark = r4NativeRestoreListenerBus(t, s, s.Probes.ListenerNATS, s.DirectHTTP, rr.busMark, rr.role, mask)
}

// r4NativeRoleReadQuery is the query of Dispatch's role read (internal/dispatch/envoy Client.Role's
// includeUnresponsive, at B and H alike), which a capture sends and a replay requires.
const r4NativeRoleReadQuery = "include=unresponsive"

// r4NativeRoleReadPath is the escaped path of Dispatch's role read of role (Client.Role).
func r4NativeRoleReadPath(role string) string {
	return "/v1/roles/" + url.PathEscape(role)
}

// r4NativeReplyKeptRead is the role read of a reply to a kept attempt that the case replays: the
// reply reads the role twice before its transaction, lookUpRoleHolderReply's read, which the
// listener answers live, and keptRoleHolder's, the second.
const r4NativeReplyKeptRead = 2

// r4NativeRoleReadAnswer names a side's captured answer among the answers the case compares.
const r4NativeRoleReadAnswer = "role_read"

// r4NativeReplyCaptureTries is how many reads one capture makes before it fails. Which answer a
// read gets is decided inside the listener (r4NativeRoleCaptureClass), so a read that misses is
// made again. It is the smallest count at which every read missing has a chance below 1e-6 at the
// worst miss rate measured for any side and holder form, 0.65: 0.65^33 is about 6.7e-7, and
// 0.65^32 about 1.0e-6.
const r4NativeReplyCaptureTries = 33

// idRefCaptureMeasureEnv is the count of measuring reads (r4NativeRoleRig.measure) each side that
// captures makes for each holder form before its capture, and of measuring tries each moved-role
// probe makes for each side and holder form before its budgeted tries (r4NativeMovedRoleMeasure).
// The wrapper sets it from IDENTIFIER_REFUSALS_CAPTURE_MEASURE, which it takes only beside a
// development selector.
const idRefCaptureMeasureEnv = "IDENTIFIER_REFUSALS_E2E_CAPTURE_MEASURE"

// r4NativeCaptureMeasureOf is the count raw, idRefCaptureMeasureEnv's value, asks of a run whose
// development selector is devSelector: 0 where raw is empty, and an error where raw is no positive
// integer written plainly or the run has no selector, since a measurement proves nothing.
func r4NativeCaptureMeasureOf(raw, devSelector string) (int, error) {
	if raw == "" {
		return 0, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 || strconv.Itoa(n) != raw {
		return 0, fmt.Errorf("%s=%q is not a positive integer", idRefCaptureMeasureEnv, raw)
	}
	if devSelector == "" {
		return 0, fmt.Errorf("%s=%q needs a development selector (%s): a measurement is no proof", idRefCaptureMeasureEnv, raw, idRefDevSelectorEnv)
	}
	return n, nil
}

// The classes of a capture's read (r4NativeRoleCaptureClass), and the name a measuring read gives
// an answer none of them names.
const (
	r4NativeCaptureHit                 = "reconnect-wait"
	r4NativeCaptureHolderLapsed        = "holder-lapsed"
	r4NativeCaptureReadLost            = "read-lost"
	r4NativeCaptureRefusedReconnecting = "refused-while-reconnecting"
	r4NativeCaptureUnnamed             = "unnamed"
)

// r4NativeRoleCaptureClass names a capture's read of role, whose claim names holder and whose
// listener's build shows that holder as shown, by the listener's whole answer: its status and its
// body's error. The cut falls just after the read's claim read is answered. nats.go marks its
// connection down only once its read loop meets the close, while that answer reaches the role read
// on another goroutine, so the order of those steps inside the listener decides the answer:
//
//   - r4NativeCaptureHit: nats.go marked the connection down after the claim's answer reached the
//     read and before Refresh read the connection's state (bus.BoundedOn), so the session read
//     waited for the reconnect until its bound. The holder is matched as the build shows it or as
//     it is, so a holder that leaked still reaches the case's scans.
//   - r4NativeCaptureHolderLapsed: Refresh read the state first, and a holder nats.go's key alphabet
//     refuses was read as not found with nothing sent (bus.KeyValue.Get,
//     SessionRegistry.applyRead): the lapsed holder's 404.
//   - r4NativeCaptureReadLost: the claim read or the session read was lost with the connection.
//     The claim read is lost where nats.go marked the connection down before the claim's answer
//     reached the read ("read role %s's claim: %w", internal/store/roles.go:1155 at both). The
//     session read is lost where Refresh read the state first: a holder the alphabet takes is sent
//     and lost, and a holder it refuses, which nats.go refuses with nothing sent, is answered lost
//     all the same where the read's wait saw the drop before that refusal came back
//     (internal/bus/kv.go:984-993, :1157-1163 and internal/bus/request_lost.go:69 at both). Either
//     session read's text holds the holder as Refresh writes it, "read session %s from the bucket:
//     %w" (internal/session/registry.go:1861 at B, the holder as it is; :1862 at H, through
//     lonecr.Diagnostic), under the resolution's and the listener's prefixes (below).
//   - r4NativeCaptureRefusedReconnecting: Refresh read the state as connected, and nats.go marked
//     the connection down before the session read's send, which it then refused at once, the
//     listener keeping no reconnect buffer. Only a holder the alphabet takes reaches that send, since
//     nats.go refuses any other key first. The answer names no holder: Refresh hands on the error of
//     a read it answered as it is (internal/session/registry.go:1863 and :1939-1940 at B ccd91893,
//     :1864 and :1940-1941 at H), kvAnswer names the refusal "bus: " + ErrReconnecting
//     (internal/bus/kv.go:554-556 and internal/bus/reconnecting.go:26 and :41 at both), the
//     resolution prefixes "read role holder session: " (internal/roles/roles.go:167 at both), and the
//     listener writes "%s: %s" of its bus-unanswered prefix and that error (writeBusUnavailable,
//     cmd/listener/api.go:438 at B, :439 at H).
//
// It is "" for any other answer, which no order of these explains.
func r4NativeRoleCaptureClass(role, holder, shown string, status int, errText string) string {
	const (
		wait    = "bus: NATS is reconnecting: context deadline exceeded"
		lost    = "bus: a JetStream call: bus: the request was lost with its NATS connection"
		refused = "bus: NATS is reconnecting"
	)
	unanswered := contracts.BusUnansweredPrefix + ": "
	sessionRead := func(named, tail string) string {
		return unanswered + "read role holder session: read session " + named + " from the bucket: " + tail
	}
	takesKey := r4NativeNATSKeyValid(holder)
	switch status {
	case http.StatusServiceUnavailable:
		if errText == sessionRead(shown, wait) || errText == sessionRead(holder, wait) {
			return r4NativeCaptureHit
		}
		if errText == unanswered+"read role "+role+"'s claim: "+lost || errText == sessionRead(shown, lost) {
			return r4NativeCaptureReadLost
		}
		if takesKey && errText == unanswered+"read role holder session: "+refused {
			return r4NativeCaptureRefusedReconnecting
		}
	case http.StatusNotFound:
		if !takesKey && errText == "role "+role+" holder "+shown+" lapsed; claim retained (last seen unavailable)" {
			return r4NativeCaptureHolderLapsed
		}
	}
	return ""
}

// r4NativeCaptureCounts is the count of reads of each class in classes, in one order, as a log
// line names them.
func r4NativeCaptureCounts(classes map[string]int) string {
	parts := make([]string, 0, 5)
	for _, class := range []string{r4NativeCaptureHit, r4NativeCaptureHolderLapsed, r4NativeCaptureReadLost, r4NativeCaptureRefusedReconnecting, r4NativeCaptureUnnamed} {
		parts = append(parts, fmt.Sprintf("%s=%d", class, classes[class]))
	}
	return strings.Join(parts, " ")
}

// r4NativeReplyUnnamed is text with form's side tokens written as <L> and <R>, quoted, so a line
// names the text in full but holds neither token nor a raw CR.
func r4NativeReplyUnnamed(form r4NativeIdentifierForm, text string) string {
	return strconv.Quote(strings.NewReplacer(form.left, "<L>", form.right, "<R>").Replace(text))
}

// r4NativeReplayMismatch is how the role read Dispatch sent, by its escaped path and raw query,
// differs from the read capture sent, and "" where it does not.
func r4NativeReplayMismatch(capture *r4NativeRoleCapture, escapedPath, rawQuery string) string {
	if escapedPath == capture.path && rawQuery == capture.query {
		return ""
	}
	return fmt.Sprintf("Dispatch sent GET %s?%s where the capture sent GET %s?%s", escapedPath, rawQuery, capture.path, capture.query)
}

// r4NativeRoleCapture is a side's own listener's answer to the role read Dispatch's keptRoleHolder
// makes, which the case reads from that listener itself and then replays to that side's Dispatch:
// the path and query the read named, the listener's answer, that answer as the case compares it,
// every line the listener wrote over the capture's reads, and the count of reads of each class.
type r4NativeRoleCapture struct {
	path, query string
	answer      httpAnswer
	observed    identifierObservedAnswer
	lines       []string
	classes     map[string]int
}

// captureTry makes one read of rr's role on its listener, by the path and query of Dispatch's role
// read, with the listener's bus first restored (reconnect, masking a failure's text by mask) and
// then cut just after the read's claim read is answered (r4NativeRoleClaimRead), and returns the
// listener's answer, the call's window and the stand-in's record of the cut.
func (rr *r4NativeRoleRig) captureTry(t *testing.T, mask func(string) string) (httpAnswer, identifierTimeWindow, r4NativeNATSCutLanding) {
	t.Helper()
	s := rr.eph.Stack
	rr.reconnect(t, mask)
	s.Probes.ListenerNATS.ArmCutAfter(r4NativeRoleClaimRead(rr.role), 1)
	start := time.Now().UTC()
	ans := r4NativeListenerCall(t, s.DirectHTTP, http.MethodGet, s.Listener.url(r4NativeRoleReadPath(rr.role)+"?"+r4NativeRoleReadQuery), idRefListenerAPIToken, nil)
	return ans, identifierTimeWindow{Start: start, End: time.Now().UTC()}, s.Probes.ListenerNATS.CutLanding()
}

// capture reads rr's role on its listener (captureTry) until the answer is the reconnect wait,
// within r4NativeReplyCaptureTries reads, and logs each read with its class
// (r4NativeRoleCaptureClass) for the holder as side's build shows it, shown. An answer no class
// names, or a read the cut did not follow, fails the case at once, naming the answer's text with
// the holder's tokens masked. Where the rehearsal head, which shows the holder whole, answers what
// only the holder's words, protected, explain, the failure names the kept protection; protected is
// "" on every other side.
func (rr *r4NativeRoleRig) capture(t *testing.T, side string, form r4NativeIdentifierForm, shown, protected string) *r4NativeRoleCapture {
	t.Helper()
	s := rr.eph.Stack
	mark := r4NativeLogMarkOf(s)
	c := &r4NativeRoleCapture{path: r4NativeRoleReadPath(rr.role), query: r4NativeRoleReadQuery, classes: map[string]int{}}
	for try := 1; try <= r4NativeReplyCaptureTries; try++ {
		ans, window, landing := rr.captureTry(t, func(text string) string { return r4NativeReplyUnnamed(form, text) })
		_, errText := r4NativeJSONErrorField(t, ans.body)
		class := r4NativeRoleCaptureClass(rr.role, rr.holder, shown, ans.status, errText)
		if class == "" && protected != "" && r4NativeRoleCaptureClass(rr.role, rr.holder, protected, ans.status, errText) != "" {
			t.Fatalf("%s %s capture read %d: kept protection (R4 rule D05): the rehearsal head's listener shows the lone-CR holder by its words (status=%d error_sha=%s text=%s)",
				side, form.name, try, ans.status, sha256HexString(errText)[:12], r4NativeReplyUnnamed(form, errText))
		}
		if class == "" || !landing.Fired {
			t.Fatalf("%s %s capture read %d: no order of the listener's reads after the cut explains its answer (status=%d class=%q error_sha=%s text=%s record=%s)",
				side, form.name, try, ans.status, class, sha256HexString(errText)[:12], r4NativeReplyUnnamed(form, errText), r4NativeCutLandingLine(landing))
		}
		c.classes[class]++
		t.Logf("r4-capture-try: case=%s side=%s stack=%s try=%d class=%s error_sha=%s record=%s",
			t.Name(), side, s.Role, try, class, sha256HexString(errText)[:12], r4NativeCutLandingLine(landing))
		if class != r4NativeCaptureHit {
			continue
		}
		c.answer = ans
		c.observed = r4NativeObservedFromAnswer(http.MethodGet, ans, nil, window, "")
		mark.collect(t, nil)
		c.lines = strings.Split(s.Listener.Output.String()[mark.listener:], "\n")
		t.Logf("r4-capture-tries: case=%s side=%s stack=%s tries=%d %s", t.Name(), side, s.Role, try, r4NativeCaptureCounts(c.classes))
		return c
	}
	t.Fatalf("%s %s: none of the capture's %d reads met the reconnect wait (%s)", side, form.name, r4NativeReplyCaptureTries, r4NativeCaptureCounts(c.classes))
	return nil
}

// measure makes n reads as a capture makes them (captureTry) and logs each with its class, an
// answer no class names, or a read the cut did not follow, as r4NativeCaptureUnnamed with its text
// masked, then one line of the count of each class, from which each holder form's rate of each
// order is read. It asserts nothing.
func (rr *r4NativeRoleRig) measure(t *testing.T, side string, form r4NativeIdentifierForm, shown string, n int) {
	t.Helper()
	s := rr.eph.Stack
	classes := map[string]int{}
	for try := 1; try <= n; try++ {
		ans, _, landing := rr.captureTry(t, func(text string) string { return r4NativeReplyUnnamed(form, text) })
		_, errText := r4NativeJSONErrorField(t, ans.body)
		class, text := r4NativeRoleCaptureClass(rr.role, rr.holder, shown, ans.status, errText), ""
		if class == "" || !landing.Fired {
			class, text = r4NativeCaptureUnnamed, " text="+r4NativeReplyUnnamed(form, errText)
		}
		classes[class]++
		t.Logf("r4-capture-measure-try: case=%s side=%s form=%s stack=%s try=%d class=%s status=%d error_sha=%s%s record=%s",
			t.Name(), side, form.name, s.Role, try, class, ans.status, sha256HexString(errText)[:12], text, r4NativeCutLandingLine(landing))
	}
	t.Logf("r4-capture-measure: case=%s side=%s form=%s stack=%s tries=%d %s", t.Name(), side, form.name, s.Role, n, r4NativeCaptureCounts(classes))
}

// r4NativeRoleCaptureLeaks is the listener-answer scan of capture for tokens: its answer's body
// and headers and every line its listener wrote over its reads.
func r4NativeRoleCaptureLeaks(caseID string, capture r4NativeRoleCapture, tokens []identifierSideTokenPair) []identifierLeakFinding {
	return scanIdentifierLeaks(capture.answer.body, capture.answer.header, capture.lines, identifierLeakScanConfig{CaseID: caseID, Tokens: tokens})
}

// r4NativeRoleCaptureWithRawHolder is capture with each LoneCRWords its answer's error holds put
// back as holder, which a listener without the lone-CR protection writes there: B's Refresh
// formats the session id it read as it is.
func r4NativeRoleCaptureWithRawHolder(capture r4NativeRoleCapture, holder string) r4NativeRoleCapture {
	var body map[string]any
	if json.Unmarshal(capture.answer.body, &body) != nil {
		return capture
	}
	if text, ok := body["error"].(string); ok {
		body["error"] = strings.ReplaceAll(text, r4NativeLoneCRWords, holder)
		capture.answer.body, _ = json.Marshal(body)
	}
	return capture
}

// TestR4NativeRoleCaptureClassNamesEachOrderByItsText holds a capture's classes to each build's
// whole text: the reconnect wait with the holder as H shows a lone-CR one, as B shows it and as a
// leaking build would; the lapsed holder's 404 on a holder nats.go's key alphabet refuses; the lost
// claim read on any holder, and the lost session read on any holder as the build shows it, a
// lone-CR holder through H's words or raw as B writes it and a literal-backslash-r holder as it is;
// and the session read refused while the connection reconnects on a holder the alphabet takes. The
// lapsed 404 of a holder the alphabet takes, H's lost session read with B's raw lone-CR spelling,
// the lost session read of another holder, the refused session read on a lone-CR or
// literal-backslash-r holder or with its wait's deadline or in a 404, the wait cut short or
// overtaken or in another status or of another holder, a lapsed holder H shows raw or last seen or
// in a 503, another role's claim, a lost claim read in a 404 and a claim read that waited for the
// reconnect name none.
func TestR4NativeRoleCaptureClassNamesEachOrderByItsText(t *testing.T) {
	t.Parallel()
	const role = "r4-d05-reply-role"
	const refused, takes, literal = "TRRPLCRAA\rTRRPLCRBB", "TRRPLORDAA-TRRPLORDBB", `TRRPLBSAA\rTRRPLBSBB`
	const (
		wait        = "bus: NATS is reconnecting: context deadline exceeded"
		lost        = "bus: a JetStream call: bus: the request was lost with its NATS connection"
		unavailable = "(last seen unavailable)"
	)
	unanswered := contracts.BusUnansweredPrefix + ": "
	sessionRead := func(named, tail string) string {
		return unanswered + "read role holder session: read session " + named + " from the bucket: " + tail
	}
	lapsed := func(named, seen string) string {
		return "role " + role + " holder " + named + " lapsed; claim retained " + seen
	}
	claimLost := unanswered + "read role " + role + "'s claim: " + lost
	refusedSend := unanswered + "read role holder session: bus: NATS is reconnecting"
	words := r4NativeLoneCRWords
	for _, c := range []struct {
		name, holder, shown string
		status              int
		text, class         string
	}{
		{"H's wait of its shown holder", refused, words, http.StatusServiceUnavailable, sessionRead(words, wait), r4NativeCaptureHit},
		{"B's wait of its raw holder", refused, refused, http.StatusServiceUnavailable, sessionRead(refused, wait), r4NativeCaptureHit},
		{"a leaking H's wait of the raw holder", refused, words, http.StatusServiceUnavailable, sessionRead(refused, wait), r4NativeCaptureHit},
		{"the wait of a holder the alphabet takes", takes, takes, http.StatusServiceUnavailable, sessionRead(takes, wait), r4NativeCaptureHit},
		{"H's lapsed holder the alphabet refuses", refused, words, http.StatusNotFound, lapsed(words, unavailable), r4NativeCaptureHolderLapsed},
		{"B's lapsed holder the alphabet refuses", refused, refused, http.StatusNotFound, lapsed(refused, unavailable), r4NativeCaptureHolderLapsed},
		{"a lost claim read", refused, words, http.StatusServiceUnavailable, claimLost, r4NativeCaptureReadLost},
		{"a lost claim read of a holder the alphabet takes", takes, takes, http.StatusServiceUnavailable, claimLost, r4NativeCaptureReadLost},
		{"a lost session read of a holder the alphabet takes", takes, takes, http.StatusServiceUnavailable, sessionRead(takes, lost), r4NativeCaptureReadLost},
		{"a session read refused on the reconnecting connection", takes, takes, http.StatusServiceUnavailable, refusedSend, r4NativeCaptureRefusedReconnecting},
		{"a lapsed holder the alphabet takes", takes, takes, http.StatusNotFound, lapsed(takes, unavailable), ""},
		{"H's lost session read of a lone-CR holder", refused, words, http.StatusServiceUnavailable, sessionRead(words, lost), r4NativeCaptureReadLost},
		{"B's lost session read of a lone-CR holder", refused, refused, http.StatusServiceUnavailable, sessionRead(refused, lost), r4NativeCaptureReadLost},
		{"the lost session read of a literal-backslash-r holder", literal, literal, http.StatusServiceUnavailable, sessionRead(literal, lost), r4NativeCaptureReadLost},
		{"H's lost session read with B's raw lone-CR spelling", refused, words, http.StatusServiceUnavailable, sessionRead(refused, lost), ""},
		{"the lost session read of another holder than a lone-CR one", refused, words, http.StatusServiceUnavailable, sessionRead("r4-d05-other", lost), ""},
		{"the lost session read of another holder than a literal-backslash-r one", literal, literal, http.StatusServiceUnavailable, sessionRead("r4-d05-other", lost), ""},
		{"the lost session read of another holder than an ordinary one", takes, takes, http.StatusServiceUnavailable, sessionRead("r4-d05-other", lost), ""},
		{"the refused session read of a lone-CR holder", refused, words, http.StatusServiceUnavailable, refusedSend, ""},
		{"the refused session read of a literal-backslash-r holder", literal, literal, http.StatusServiceUnavailable, refusedSend, ""},
		{"the refused session read with its wait's deadline", takes, takes, http.StatusServiceUnavailable, refusedSend + ": context deadline exceeded", ""},
		{"the refused session read in a 404", takes, takes, http.StatusNotFound, refusedSend, ""},
		{"the wait cut short", refused, words, http.StatusServiceUnavailable, sessionRead(words, "bus: NATS is reconnecting"), ""},
		{"an overtaken session read", takes, takes, http.StatusServiceUnavailable, sessionRead(takes, "context deadline exceeded"), ""},
		{"the wait in a 500", refused, words, http.StatusInternalServerError, sessionRead(words, wait), ""},
		{"the wait of another holder", refused, words, http.StatusServiceUnavailable, sessionRead("r4-d05-other", wait), ""},
		{"H's lapsed holder shown raw", refused, words, http.StatusNotFound, lapsed(refused, unavailable), ""},
		{"a lapsed holder last seen", refused, refused, http.StatusNotFound, lapsed(refused, "(last seen 1765900000)"), ""},
		{"a lapsed holder in a 503", refused, refused, http.StatusServiceUnavailable, lapsed(refused, unavailable), ""},
		{"another role's lost claim read", refused, refused, http.StatusServiceUnavailable, unanswered + "read role other's claim: " + lost, ""},
		{"a lost claim read in a 404", refused, refused, http.StatusNotFound, claimLost, ""},
		{"a claim read that waited for the reconnect", takes, takes, http.StatusServiceUnavailable, unanswered + "read role " + role + "'s claim: " + wait, ""},
	} {
		if class := r4NativeRoleCaptureClass(role, c.holder, c.shown, c.status, c.text); class != c.class {
			t.Errorf("%s: class=%q, want %q", c.name, class, c.class)
		}
	}
}

// TestR4NativeRoleRigReplaysOnlyTheReadItWasArmedFor holds the fault proxy's replay to the one role
// read it was armed for, and to that read only where it names the capture's path and query: the
// reads before and after it go to the listener, the armed read gets the captured status, headers
// and body, and an armed read with no query, another query or another spelling of the path goes to
// the listener too, recorded as a mismatch with nothing replayed.
func TestR4NativeRoleRigReplaysOnlyTheReadItWasArmedFor(t *testing.T) {
	t.Parallel()
	rr := &r4NativeRoleRig{role: "r4-d05-reply-role"}
	capture := &r4NativeRoleCapture{
		path: r4NativeRoleReadPath(rr.role), query: r4NativeRoleReadQuery,
		answer: httpAnswer{
			status: http.StatusServiceUnavailable,
			header: http.Header{"Content-Type": {"application/json"}, "Retry-After": {"1"}},
			body:   []byte(`{"error":"captured"}`),
		},
	}
	read := func(target string) (*httptest.ResponseRecorder, bool) {
		rec := httptest.NewRecorder()
		return rec, rr.intercept(rec, httptest.NewRequest(http.MethodGet, target, nil))
	}
	sent := capture.path + "?" + capture.query
	rr.arm(false)
	rr.replayRead(r4NativeReplyKeptRead, capture)
	if _, handled := read(sent); handled {
		t.Fatal("the read before the armed one was answered from the capture")
	}
	rec, handled := read(sent)
	if !handled || rec.Code != http.StatusServiceUnavailable || rec.Body.String() != `{"error":"captured"}` || rec.Header().Get("Retry-After") != "1" {
		t.Fatalf("the armed read: handled=%t status=%d body=%q, want the captured 503", handled, rec.Code, rec.Body.String())
	}
	if _, handled := read(sent); handled {
		t.Fatal("the read after the armed one was answered from the capture")
	}
	if replayed, mismatch := rr.replayState(); !replayed || mismatch != "" {
		t.Fatalf("replayed=%t mismatch=%q, want the armed read replayed", replayed, mismatch)
	}
	for _, other := range []string{capture.path, capture.path + "?include=unresponsive,stopped", "/v1/roles/r4-d05-reply%2Drole?" + capture.query} {
		rr.arm(false)
		rr.replayRead(r4NativeReplyKeptRead, capture)
		read(sent)
		if _, handled := read(other); handled {
			t.Errorf("an armed read of %s was answered from the capture", other)
		}
		if replayed, mismatch := rr.replayState(); replayed || mismatch == "" {
			t.Errorf("an armed read of %s: replayed=%t mismatch=%q, want a mismatch and nothing replayed", other, replayed, mismatch)
		}
	}
}

// TestR4NativeCaptureMeasureNeedsAPositiveCountAndASelector holds the measurement's count to a
// positive integer written plainly in a run with a development selector, and to none where it is
// unset; a count in a run with no selector, zero, a negative, a padded or signed count, a fraction
// and a word are refused.
func TestR4NativeCaptureMeasureNeedsAPositiveCountAndASelector(t *testing.T) {
	t.Parallel()
	const selector = "^TestIdentifierRefusalsLive$/^r4$/^target-read$/^reply-role-holder$"
	for _, c := range []struct {
		raw, selector string
		want          int
		refused       bool
	}{
		{"", "", 0, false},
		{"", selector, 0, false},
		{"100", selector, 100, false},
		{"1", selector, 1, false},
		{"100", "", 0, true},
		{"0", selector, 0, true},
		{"-5", selector, 0, true},
		{"05", selector, 0, true},
		{"+5", selector, 0, true},
		{"1.5", selector, 0, true},
		{"ten", selector, 0, true},
	} {
		n, err := r4NativeCaptureMeasureOf(c.raw, c.selector)
		if (err != nil) != c.refused || n != c.want {
			t.Errorf("raw=%q selector=%q: n=%d err=%v, want n=%d refused=%t", c.raw, c.selector, n, err, c.want, c.refused)
		}
	}
}

// TestR4NativeRoleCaptureLeaksFindTheRawHolder holds the listener-answer scan to a capture whose
// answer shows a lone-CR holder by its words and whose listener lines hold none of its tokens, and
// holds its control to the same answer with the raw holder put back at its slot, as a listener
// without the protection writes it, and to a capture whose listener logged a token: each of those
// two fails the scan.
func TestR4NativeRoleCaptureLeaksFindTheRawHolder(t *testing.T) {
	t.Parallel()
	const left, right = "TRRPLCRAA", "TRRPLCRBB"
	holder := left + "\r" + right
	tokens := []identifierSideTokenPair{{FieldID: "holder_session_id", Left: left, Right: right}}
	wait := func(named string) []byte {
		body, _ := json.Marshal(map[string]string{"error": contracts.BusUnansweredPrefix +
			": read role holder session: read session " + named + " from the bucket: bus: NATS is reconnecting: context deadline exceeded"})
		return body
	}
	protected := r4NativeRoleCapture{
		answer: httpAnswer{
			status: http.StatusServiceUnavailable,
			header: http.Header{"Content-Type": {"application/json"}, "Retry-After": {"1"}},
			body:   wait(r4NativeLoneCRWords),
		},
		lines: []string{`time=2026-12-18T07:44:57.000Z level=INFO msg="envoy nats disconnected" name=envoy`},
	}
	if findings := r4NativeRoleCaptureLeaks("protected", protected, tokens); len(findings) != 0 {
		t.Fatalf("the protected capture failed the scan: %s", formatLeakFindingsSummary(findings))
	}
	raw := r4NativeRoleCaptureWithRawHolder(protected, holder)
	if !bytes.Equal(raw.answer.body, wait(holder)) {
		t.Fatal("the raw holder was not put back at its slot")
	}
	if len(r4NativeRoleCaptureLeaks("raw", raw, tokens)) == 0 {
		t.Error("the capture with the raw holder at its slot passed the scan")
	}
	logged := protected
	logged.lines = []string{`time=2026-12-18T07:44:57.000Z level=WARN msg="read role holder session" holder=` + left}
	if len(r4NativeRoleCaptureLeaks("logged", logged, tokens)) == 0 {
		t.Error("a capture whose listener logged the holder's left token passed the scan")
	}
}

// TestR4NativeRoleWakeDrawsBindByTheReportEachCarries holds the draws of a role post's two wake
// reports on the shared wake subject, a role report and an agent report each side's listener
// stored in an order of its own, to the report each carries (r4BindDraws): in either order each
// report's dedupe_key, event_id and trace_id bind to the other side's of the same report, and a
// draw already bound to another report's draw is a difference naming its member and both values.
func TestR4NativeRoleWakeDrawsBindByTheReportEachCarries(t *testing.T) {
	t.Parallel()
	const session, role = "0195d1a0-3242-7000-8000-00000000a2f6", "r4-d05-reply-role"
	start := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	lWin := identifierTimeWindow{Start: start, End: start.Add(2 * time.Second)}
	rWin := identifierTimeWindow{Start: start.Add(time.Minute), End: start.Add(time.Minute + 2*time.Second)}
	draw := func(digit string) string { return strings.Repeat(digit, 32) }
	type wake struct{ key, trace, payload string }
	at := func(win identifierTimeWindow) int64 { return win.Start.Add(500 * time.Millisecond).UnixMilli() }
	roleWake := func(win identifierTimeWindow, key, trace string) wake {
		return wake{key, trace, fmt.Sprintf(`{"kind":"role_message","role":%q,"at":%d,"kept":true}`, role, at(win))}
	}
	agentWake := func(win identifierTimeWindow, event int, trace string) wake {
		return wake{fmt.Sprintf("legion.wake.agent.%s.dispatch-%d", session, event), trace,
			fmt.Sprintf(`{"kind":"agent_message","session":%q,"at":%d}`, session, at(win))}
	}
	window := func(win identifierTimeWindow, wakes ...wake) r4Observation {
		var calls []map[string]any
		for i, w := range wakes {
			event := identifierKeyedEventID(w.key)
			data, err := json.Marshal(map[string]string{
				"event_id": event, "source": "envoy", "source_event_id": event, "dedupe_key": w.key,
				"topic": identifierSharedWakeSubject, "trace_id": w.trace, "payload": w.payload,
			})
			if err != nil {
				t.Fatal(err)
			}
			calls = append(calls, map[string]any{
				"stream": "S", "sequence": json.Number(strconv.Itoa(i + 1)), "subject": identifierSharedWakeSubject,
				"headers": map[string]any{"Nats-Msg-Id": []any{w.key}}, "data": identifierEffectPayload(data),
			})
		}
		var obs r4Observation
		r4ObserveWindow(&obs, "post_comment", &identifierRequestEffectDelta{
			Tables: map[string][]r4TableRow{}, Probes: map[string]int64{}, Calls: map[string][]map[string]any{"nats": calls}, Window: win,
		})
		return obs
	}
	// compare binds b's and h's draws after the pairs earlier holds, as r4BindWindows does after a
	// case's own bindings, and compares them.
	compare := func(b, h r4Observation, earlier ...[2]string) (r4ComparisonConfig, identifierComparisonResult) {
		cfg := r4ComparisonConfig{IDBinder: newIdentifierIDBinder()}
		for _, pair := range earlier {
			if err := cfg.IDBinder.BindPair(pair[0], pair[1], "an earlier binding"); err != nil {
				t.Fatal(err)
			}
		}
		r4BindWindows(&cfg, b, h)
		return cfg, compareR4BToH(b, h, cfg)
	}
	lFresh, rFresh := "legion.wake."+draw("b"), "legion.wake."+draw("c")
	lRole, lAgent := roleWake(lWin, lFresh, draw("5")), agentWake(lWin, 3, draw("6"))
	rRole, rAgent := roleWake(rWin, rFresh, draw("7")), agentWake(rWin, 7, draw("8"))
	b := window(lWin, lRole, lAgent)
	for name, h := range map[string]r4Observation{
		"in-one-order":       window(rWin, rRole, rAgent),
		"in-the-other-order": window(rWin, rAgent, rRole),
	} {
		cfg, res := compare(b, h)
		for _, w := range [][2]wake{{lRole, rRole}, {lAgent, rAgent}} {
			for _, pair := range [][2]string{{w[0].key, w[1].key}, {identifierKeyedEventID(w[0].key), identifierKeyedEventID(w[1].key)}, {w[0].trace, w[1].trace}} {
				if got := cfg.IDBinder.leftToRight[pair[0]]; got != pair[1] {
					t.Errorf("%s: draw %s must bind to %s of the same report, got %q", name, pair[0], pair[1], got)
				}
			}
		}
		if len(cfg.DrawFaults) != 0 || !res.Equal {
			t.Errorf("%s: each report's draws must bind to its own and compare equal: faults=%v differences=%v", name, cfg.DrawFaults, res.Differences)
		}
	}
	// The left role report's trace already bound to the right agent report's, as a pairing by
	// stream order binds it.
	cfg, res := compare(b, window(rWin, rAgent, rRole), [2]string{lRole.trace, rAgent.trace})
	named := false
	for _, fault := range cfg.DrawFaults {
		named = named || fault.Answer == "window:post_comment" && fault.Member == "trace_id" && fault.Left == lRole.trace && fault.Right == rRole.trace && fault.Reason != ""
	}
	text := fmt.Sprintf("answer:window:post_comment: wake-draw:trace_id left=%q right=%q", lRole.trace, rRole.trace)
	differs := false
	for _, d := range res.Differences {
		differs = differs || strings.HasPrefix(d, text)
	}
	if !named || !differs || res.Equal {
		t.Errorf("a wake draw bound to another report's draw must fail by name (%s): faults=%v differences=%v", text, cfg.DrawFaults, res.Differences)
	}
}

// TestR4NativeSweptRoleWakeIsSetAsideFromThePairing holds a role post's window where one side's
// listener also published the kept-role sweep's wake report of the post's role, as run
// 20261223T100504Z-9482ef335261-f213 recorded r4/target-read/reply-role-holder/lf (B's
// legion.wake.role.r4-d05-reply-role.1798021200, 0.6 s after the post): the sweep's report is set
// aside on that side (setAsideSweptRoleWakes), so the post's own role report still pairs with the
// other side's and binds its draws, the stream count compares less the sweep's message, wherever the
// report stands in the window. The same report under a key the sweep never names is a difference.
func TestR4NativeSweptRoleWakeIsSetAsideFromThePairing(t *testing.T) {
	t.Parallel()
	const session, role = "0195d1a0-3242-7000-8000-00000000a2f6", "r4-d05-reply-role"
	start := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	lWin := identifierTimeWindow{Start: start, End: start.Add(2 * time.Second)}
	rWin := identifierTimeWindow{Start: start.Add(time.Minute), End: start.Add(time.Minute + 2*time.Second)}
	draw := func(digit string) string { return strings.Repeat(digit, 32) }
	type wake struct{ key, trace, payload string }
	at := func(win identifierTimeWindow) int64 { return win.Start.Add(500 * time.Millisecond).UnixMilli() }
	roleWake := func(win identifierTimeWindow, key, trace string) wake {
		return wake{key, trace, fmt.Sprintf(`{"kind":"role_message","role":%q,"at":%d,"kept":true}`, role, at(win))}
	}
	agentWake := func(win identifierTimeWindow, event int, trace string) wake {
		return wake{fmt.Sprintf("legion.wake.agent.%s.dispatch-%d", session, event), trace,
			fmt.Sprintf(`{"kind":"agent_message","session":%q,"at":%d}`, session, at(win))}
	}
	window := func(win identifierTimeWindow, wakes ...wake) r4Observation {
		var calls []map[string]any
		for i, w := range wakes {
			event := identifierKeyedEventID(w.key)
			data, err := json.Marshal(map[string]string{
				"event_id": event, "source": "envoy", "source_event_id": event, "dedupe_key": w.key,
				"topic": identifierSharedWakeSubject, "trace_id": w.trace, "payload": w.payload,
			})
			if err != nil {
				t.Fatal(err)
			}
			calls = append(calls, map[string]any{
				"stream": "S", "sequence": json.Number(strconv.Itoa(i + 1)), "subject": identifierSharedWakeSubject,
				"headers": map[string]any{"Nats-Msg-Id": []any{w.key}}, "data": identifierEffectPayload(data),
			})
		}
		var obs r4Observation
		r4ObserveWindow(&obs, "post_comment", &identifierRequestEffectDelta{
			Tables: map[string][]r4TableRow{}, Probes: map[string]int64{"nats_stream_head": int64(len(calls))},
			Calls: map[string][]map[string]any{"nats": calls}, Window: win,
		})
		return obs
	}
	compare := func(b, h r4Observation) (r4ComparisonConfig, identifierComparisonResult) {
		cfg := r4ComparisonConfig{IDBinder: newIdentifierIDBinder()}
		r4BindWindows(&cfg, b, h)
		return cfg, compareR4BToH(b, h, cfg)
	}
	interval := lWin.Start.Truncate(identifierKeptRoleSweepInterval).Unix()
	lRole, lAgent := roleWake(lWin, "legion.wake."+draw("b"), draw("5")), agentWake(lWin, 3, draw("6"))
	rRole, rAgent := roleWake(rWin, "legion.wake."+draw("c"), draw("7")), agentWake(rWin, 7, draw("8"))
	swept := roleWake(lWin, fmt.Sprintf("legion.wake.role.%s.%d", role, interval), draw("9"))
	h := window(rWin, rRole, rAgent)
	for name, b := range map[string]r4Observation{
		"the sweep's report last":         window(lWin, lRole, lAgent, swept),
		"the sweep's report first":        window(lWin, swept, lRole, lAgent),
		"the sweep's report between them": window(lWin, lRole, swept, lAgent),
	} {
		cfg, res := compare(b, h)
		for _, pair := range [][2]string{{lRole.key, rRole.key}, {lRole.trace, rRole.trace}, {lAgent.trace, rAgent.trace}} {
			if got := cfg.IDBinder.leftToRight[pair[0]]; got != pair[1] {
				t.Errorf("%s: draw %s must bind to %s of the same report, got %q", name, pair[0], pair[1], got)
			}
		}
		setAside := slices.ContainsFunc(res.Bindings, func(r identifierBindingRecord) bool {
			return r.Kind == "set-aside" && strings.HasSuffix(r.Source, swept.key)
		})
		if len(cfg.DrawFaults) != 0 || !res.Equal || !setAside {
			t.Errorf("%s: the sweep's report must be set aside and the rest compare equal: set_aside=%t faults=%v differences=%v", name, setAside, cfg.DrawFaults, res.Differences)
		}
	}
	for name, key := range map[string]string{
		"a key off the sweep's interval": fmt.Sprintf("legion.wake.role.%s.%d", role, interval+1),
		"a report's fresh key":           "legion.wake." + draw("d"),
	} {
		extra := roleWake(lWin, key, draw("9"))
		if _, res := compare(window(lWin, lRole, lAgent, extra), h); res.Equal {
			t.Errorf("must-fail control %s: an extra role report the sweep does not name must stay a difference", name)
		} else {
			t.Logf("must-fail control %s: %v", name, res.Differences)
		}
	}
}

// post posts kind on rr's issue to rr's role in aside mode, as a person, and returns the post's id,
// its answer whole (r4NativeObservedSend) and the Dispatch lines its request logged.
func (rr *r4NativeRoleRig) post(t *testing.T, h *identifierRefusalsHarness, kind r4NativePostKind, text string) (string, identifierObservedAnswer, []string) {
	t.Helper()
	s := rr.eph.Stack
	body := map[string]any{"body": text, "delivery": "aside"}
	if kind.name == "comment" {
		body["mentions"] = []map[string]any{{"target": "role:" + rr.role}}
	} else {
		body["target"] = "role:" + rr.role
	}
	encoded, _ := json.Marshal(body)
	ans, observed, lines := r4NativeObservedSend(t, s, identifierBuiltRequest{
		Method:     http.MethodPost,
		Path:       "/api/v1/issues/" + rr.issue + "/" + kind.path,
		Body:       string(encoded),
		Credential: credPersonCookie,
		UserAgent:  h.nextUserAgent("r4-role-" + kind.name + "-" + s.Role),
	})
	if ans.status != http.StatusCreated {
		t.Fatalf("%s create %s to role %s status=%d", s.Role, kind.name, rr.role, ans.status)
	}
	var out struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(ans.body, &out); err != nil || out.ID == "" {
		t.Fatalf("%s decode created %s id: err=%v", s.Role, kind.name, err)
	}
	return out.ID, observed, lines
}

// settled waits for attempt 1 of kind's post id to leave pending, and returns its state, session
// and error.
func (rr *r4NativeRoleRig) settled(t *testing.T, kind r4NativePostKind, id string) (state, session, failure string) {
	t.Helper()
	s := rr.eph.Stack
	query := fmt.Sprintf(`SELECT state, coalesce(session_id, ''), coalesce(error, '') FROM %s WHERE %s = $1 AND attempt = 1`, kind.table, kind.idColumn)
	r4NativeWaitUntil(t, 20*time.Second, s.Role+" "+kind.name+" attempt 1 settles", func() bool {
		return s.Pool.QueryRow(context.Background(), query, id).Scan(&state, &session, &failure) == nil && state != "pending"
	})
	return state, session, failure
}

// receiptError is the payload.error of the first receipt of kind's post id.
func (rr *r4NativeRoleRig) receiptError(t *testing.T, kind r4NativePostKind, id string) string {
	t.Helper()
	s := rr.eph.Stack
	var got *string
	r4NativeWaitUntil(t, 10*time.Second, s.Role+" "+kind.receipt+" payload.error", func() bool {
		return s.Pool.QueryRow(context.Background(),
			`SELECT payload->>'error' FROM events WHERE type = $1 AND payload->>$2 = $3 ORDER BY id ASC LIMIT 1`,
			kind.receipt, kind.idColumn, id).Scan(&got) == nil && got != nil && *got != ""
	})
	return *got
}

// slotDRefusal is the 404 rr's own listener answers a publish to rr's role that asks for no keep:
// its slot D refusal of the role's lapsed holder (roleHolderRefusal). A native listener answers
// Dispatch's own publish this 404 only when its keep fails, so each build's case replays its own
// listener's refusal to its Dispatch, as native/slot-d/publish's Dispatch subcase does.
func (rr *r4NativeRoleRig) slotDRefusal(t *testing.T) []byte {
	t.Helper()
	s := rr.eph.Stack
	keepFalse := false
	ans := r4NativeListenerCall(t, s.DirectHTTP, http.MethodPost, s.Listener.url("/v1/messages/publish"), idRefListenerAPIToken, map[string]any{
		"source":  "envoy",
		"topic":   "notifications.role." + rr.role,
		"message": "slot D refusal of the role's lapsed holder",
		"keep":    &keepFalse,
	})
	if ans.status != http.StatusNotFound {
		t.Fatalf("%s listener publish to role %s with keep:false status=%d, want 404", s.Role, rr.role, ans.status)
	}
	return ans.body
}

// r4NativeRequestKeyRows counts the request_keys rows that hold key.
func r4NativeRequestKeyRows(t *testing.T, s *identifierRoleStack, key string) int64 {
	t.Helper()
	var n int64
	if err := s.Pool.QueryRow(context.Background(), `SELECT count(*) FROM request_keys WHERE idempotency_key = $1`, key).Scan(&n); err != nil {
		t.Fatalf("%s count request_keys rows of %s: %v", s.Role, key, err)
	}
	return n
}

// r4NativeServed is an answer's status, code and error as a case records it beside the other
// builds': an error that holds a lone CR by its digest and length alone, any other in full too.
func r4NativeServed(ans identifierObservedAnswer) string {
	var body struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}
	_ = json.Unmarshal(ans.Body, &body)
	served := fmt.Sprintf("status=%d code=%q error_sha256=%s error_len=%d", ans.Status, body.Code, sha256HexString(body.Error)[:16], len(body.Error))
	if r4NativeHoldsLoneCR(body.Error) {
		return served + " error=(holds a lone carriage return)"
	}
	return served + fmt.Sprintf(" error=%q", body.Error)
}

func r4NativeCaseTargetReadReplyRoleHolder(t *testing.T, h *identifierRefusalsHarness) {
	for _, form := range r4NativeIdentifierForms("TRRPL") {
		t.Run(form.name, func(t *testing.T) { r4NativeTargetReadReplyRoleHolderForm(t, h, form) })
	}
}

// r4NativeReplySide is what one build served the reply routes of one role case, by reply
// (<post kind>_reply), with the ids of the posts they answered, the Idempotency-Key each reply
// sent, which its answer names back, and the capture its Dispatch's kept-role read was answered
// from, nil on a side that kept no attempt.
type r4NativeReplySide struct {
	role     string
	absent   bool
	ids      map[string]string
	keys     map[string]string
	answers  map[string]identifierObservedAnswer
	lines    map[string][]string
	reqLogs  map[string]r4OutputsRequestLog
	logs     map[string]r4NativeLogs
	probes   map[string]int64
	attempts r4NativeAttemptSet
	window   identifierTimeWindow
	capture  *r4NativeRoleCapture
}

func (side r4NativeReplySide) observation() r4Observation {
	obs := r4Observation{Role: side.role, Answers: side.answers, Probes: side.probes, Window: side.window}
	r4OutputsObserveRequestLogs(&obs, side.reqLogs)
	return obs
}

// r4NativeReplyBinder binds the comment and message ids left's and right's replies name, and the
// Idempotency-Key each side's replies sent.
func r4NativeReplyBinder(t *testing.T, left, right r4NativeReplySide) *identifierIDBinder {
	t.Helper()
	binder := newIdentifierIDBinder()
	for _, kind := range r4NativePostKinds {
		if err := binder.BindPair(left.ids[kind.name], right.ids[kind.name], kind.source); err != nil {
			t.Fatalf("bind %s: %v", kind.source, err)
		}
		name := kind.name + "_reply"
		if err := binder.BindPair(left.keys[name], right.keys[name], name+" request Idempotency-Key"); err != nil {
			t.Fatalf("bind %s's Idempotency-Key: %v", name, err)
		}
	}
	return binder
}

// r4NativeReplyReadRefresh reports whether a reply's answer is keptRoleHolder's 503 for the read
// this case targets: the listener's role read failing in Refresh on a reconnecting bus. The reply's
// earlier role read (lookUpRoleHolderReply) answers a failure in words of its own.
func r4NativeReplyReadRefresh(t *testing.T, ans httpAnswer) bool {
	t.Helper()
	code, msg := r4NativeJSONErrorField(t, ans.body)
	return ans.status == http.StatusServiceUnavailable && code == "ENVOY_UNAVAILABLE" &&
		!strings.HasPrefix(msg, "the Envoy listener did not say who holds ") && r4NativeReadRefreshFailed(msg)
}

// r4NativeReplyHolderChecks is what H's answer to a reply whose kept-role holder read failed must
// hold: the 503 ENVOY_UNAVAILABLE whose error names the failed session read with the holder as R4
// shows it (form.shown), and holds no lone CR and no part of a lone-CR holder.
func r4NativeReplyHolderChecks(form r4NativeIdentifierForm, ans identifierObservedAnswer) []string {
	var problems []string
	if ans.Status != http.StatusServiceUnavailable {
		problems = append(problems, fmt.Sprintf("status=%d, want 503", ans.Status))
	}
	var body struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(ans.Body, &body); err != nil {
		return append(problems, fmt.Sprintf("refusal body does not decode: %v", err))
	}
	if body.Code != "ENVOY_UNAVAILABLE" {
		problems = append(problems, fmt.Sprintf("code=%q, want ENVOY_UNAVAILABLE", body.Code))
	}
	if !strings.Contains(body.Error, "read role holder session: read session "+form.shown()+" from the bucket: bus: NATS is reconnecting:") {
		problems = append(problems, "error does not name the failed session read of the holder as R4 shows it")
	}
	if r4NativeHoldsLoneCR(form.value) && (r4NativeHoldsLoneCR(body.Error) || strings.Contains(body.Error, form.left) || strings.Contains(body.Error, form.right)) {
		problems = append(problems, fmt.Sprintf("error holds a lone CR or a part of the lone-CR holder (sha256=%s len=%d)", sha256HexString(body.Error)[:16], len(body.Error)))
	}
	return problems
}

// r4NativeReplyWithError is ans with its refusal's error replaced by text, for a control to check.
func r4NativeReplyWithError(ans identifierObservedAnswer, text string) identifierObservedAnswer {
	var body map[string]any
	if json.Unmarshal(ans.Body, &body) != nil || body == nil {
		body = map[string]any{}
	}
	body["error"] = text
	ans.Body, _ = json.Marshal(body)
	return ans
}

// r4NativeReplyByteChanged is obs with one byte of answer's error changed outside the holder: the
// f of the "from the bucket" that follows the holder's slot. The body keeps its length, so its
// Content-Length and its access line's bytes still bind.
func r4NativeReplyByteChanged(obs r4Observation, answer string) (r4Observation, bool) {
	ans := obs.Answers[answer]
	body := bytes.Replace(ans.Body, []byte(" from the bucket:"), []byte(" From the bucket:"), 1)
	if bytes.Equal(body, ans.Body) {
		return obs, false
	}
	ans.Body = body
	obs.Answers = maps.Clone(obs.Answers)
	obs.Answers[answer] = ans
	return obs, true
}

func r4NativeTargetReadReplyRoleHolderForm(t *testing.T, h *identifierRefusalsHarness, form r4NativeIdentifierForm) {
	const (
		caseID  = "r4/target-read/reply-role-holder"
		role    = "r4-d05-reply-role"
		replier = "r4-d05-replier"
	)
	holderID := form.value
	tokens := []identifierSideTokenPair{{FieldID: "holder_session_id", Left: form.left, Right: form.right}}
	runsBase := identifierRunsBase(h)
	raw := r4ExpectsRaw(h)
	measure, err := r4NativeCaptureMeasureOf(strings.TrimSpace(os.Getenv(idRefCaptureMeasureEnv)), h.Inputs.DevSelector)
	if err != nil {
		t.Fatal(err)
	}

	probe := func(t *testing.T, side string, input identifierRoleInput) r4NativeReplySide {
		t.Helper()
		rr := r4NativeStartRoleRig(t, h, side+"-d05-reply", input, role, holderID)
		defer rr.eph.stop(t)
		s := rr.eph.Stack
		out := r4NativeReplySide{
			role: side, ids: map[string]string{}, keys: map[string]string{}, answers: map[string]identifierObservedAnswer{},
			lines: map[string][]string{}, reqLogs: map[string]r4OutputsRequestLog{},
			logs: map[string]r4NativeLogs{}, probes: map[string]int64{},
		}
		start := time.Now().UTC()
		sendsBefore := s.Probes.ListenerProxy.sendRequests.Load()

		rr.setAnswering(true)
		kept := true
		var states []string
		posts := map[string]identifierObservedAnswer{}
		for _, kind := range r4NativePostKinds {
			window := beginR4Window(t, s.Pool, side+" role post")
			id, observed, _ := rr.post(t, h, kind, "kept for the role's next holder")
			state, session, _ := rr.settled(t, kind, id)
			observed.RequestEffects = r4WindowRoute(window.end(t), http.MethodPost, "/api/v1/issues/"+rr.issue+"/"+kind.path)
			posts[kind.name] = observed
			out.ids[kind.name] = id
			states = append(states, fmt.Sprintf("%s=%s", kind.name, state))
			kept = kept && state == "queued" && session == ""
		}
		rr.setAnswering(false)
		if !kept && side != "W" {
			t.Fatalf("%s recorded no attempt kept for role %s on both posts (%s)", side, role, strings.Join(states, " "))
		}

		// The race that decides whether the listener's kept-role read meets the reconnect is inside
		// the listener, so a side that kept its attempts reads that answer from its own listener until
		// it does, and its Dispatch's kept-role read of each reply is answered with it.
		if kept {
			// H shows a lone-CR holder by its words; the rehearsal head shows it whole, as B does.
			shown, protected := holderID, ""
			switch {
			case side == "H" && !raw:
				shown = form.shown()
			case side == "H" && r4NativeHoldsLoneCR(holderID):
				protected = form.shown()
			}
			if measure > 0 {
				rr.measure(t, side, form, shown, measure)
			}
			out.capture = rr.capture(t, side, form, shown, protected)
			out.answers[r4NativeRoleReadAnswer] = out.capture.observed
			rr.reconnect(t, func(text string) string { return r4NativeReplyUnnamed(form, text) })
		}
		for _, kind := range r4NativePostKinds {
			name := kind.name + "_reply"
			rr.arm(false)
			if kept {
				rr.replayRead(r4NativeReplyKeptRead, out.capture)
			}
			mark := r4NativeLogMarkOf(s)
			key := fmt.Sprintf("r4-d05-%s-%s", name, form.name)
			body, _ := json.Marshal(map[string]any{
				"actor":   map[string]string{"kind": "session", "id": replier},
				"attempt": 1,
				"body":    "reply to the attempt kept for the role",
			})
			ans, observed, lines, reqLog := r4OutputsSendLogged(t, s, identifierBuiltRequest{
				Method:         http.MethodPost,
				Path:           fmt.Sprintf(kind.reply, out.ids[kind.name]),
				Body:           string(body),
				Credential:     credSharedAgent,
				UserAgent:      h.nextUserAgent("d05-" + name + "-" + side),
				IdempotencyKey: key,
			}, "/api/v1/"+kind.path+"/{id}/reply")
			reads, _, _ := rr.counts()
			if kept {
				replayed, mismatch := rr.replayState()
				switch {
				case mismatch != "":
					t.Fatalf("%s %s/%s: the role read the case replays was another request than the capture's: %s", side, form.name, name, mismatch)
				case reads != r4NativeReplyKeptRead || !replayed:
					t.Fatalf("%s %s/%s: Dispatch made %d role reads, and the capture answered its read %d: %t", side, form.name, name, reads, r4NativeReplyKeptRead, replayed)
				case !r4NativeReplyReadRefresh(t, ans):
					code, _ := r4NativeJSONErrorField(t, ans.body)
					t.Fatalf("%s %s/%s: the reply whose kept-role read got the captured reconnect wait answered status=%d code=%q, not keptRoleHolder's 503 for that read",
						side, form.name, name, ans.status, code)
				}
			}
			out.answers[name], out.lines[name], out.reqLogs[name] = observed, lines, reqLog
			out.keys[name] = key
			out.logs[name] = mark.collect(t, nil, r4NativeLogRoleLines(role)...)
			out.probes["role_reads/"+name] = int64(reads)
			out.probes["request_keys/"+name] = r4NativeRequestKeyRows(t, s, key)
		}
		out.attempts = r4NativeCaptureAttemptSet(t, s, out.ids["comment"], out.ids["message"], start, sendsBefore)
		out.attempts.obs.Answers = map[string]identifierObservedAnswer{}
		for kind, observed := range posts {
			out.attempts.obs.Answers["post_"+kind] = observed
		}
		out.window = identifierTimeWindow{Start: start, End: time.Now().UTC()}
		if !kept {
			out.absent = true
			for _, kind := range r4NativePostKinds {
				name := kind.name + "_reply"
				t.Logf("w-absent: %s/%s/%s W kept no attempt for the role (%s), so its reply reads no kept-role holder: W predates publishForRole and keptRoleHolder (internal/dispatch/api/comment_delivery.go at 6cece6d2 has neither, and internal/dispatch/envoy/client.go there has no PublishToRole) (%s)",
					caseID, form.name, name, strings.Join(states, " "), r4NativeServed(out.answers[name]))
			}
		}
		return out
	}

	var wSide, bSide *r4NativeReplySide
	if identifierRunsWarning(h) {
		w := probe(t, "W", h.Inputs.Warning)
		wSide = &w
	}
	if runsBase {
		b := probe(t, "B", h.Inputs.Base)
		bSide = &b
	}
	hSide := probe(t, "H", h.Inputs.Head)

	for _, kind := range r4NativePostKinds {
		name := kind.name + "_reply"
		label := caseID + "/" + form.name + "/" + name
		var served []string
		if wSide != nil {
			served = append(served, "W{"+r4NativeServed(wSide.answers[name])+"}")
		}
		if bSide != nil {
			served = append(served, "B{"+r4NativeServed(bSide.answers[name])+"}")
		}
		served = append(served, "H{"+r4NativeServed(hSide.answers[name])+"}")
		t.Logf("r4-served case=%s %s", label, strings.Join(served, " "))

		// An outage answer is no key's answer (storedStatus): only a run that kept its failure
		// (keepKeyedFailure) stores a 5xx, and this reply keeps none.
		if n := hSide.probes["request_keys/"+name]; n != 0 {
			t.Errorf("H %s: %d request_keys rows hold the key of the reply its 503 answered, want none", label, n)
		}
		if raw {
			ans := hSide.answers[name]
			r4NativeRequireRawError(t, "H "+label, "D05", bSide.answers[name].Body, ans.Body)
			if !r4NativeHoldsLoneCR(holderID) {
				continue
			}
			r4NativeAssertShown(t, raw, label, "D05",
				r4NativeShown{body: bSide.answers[name].Body, header: bSide.answers[name].Header, lines: bSide.lines[name]},
				r4NativeShown{body: ans.Body, header: ans.Header, lines: hSide.lines[name]}, tokens, nil)
			// The control is the enforcement build's answer: the raw check must refuse the head's
			// error with the holder written by its words.
			_, bErr := r4NativeJSONErrorField(t, bSide.answers[name].Body)
			_, hErr := r4NativeJSONErrorField(t, ans.Body)
			if converted := strings.ReplaceAll(hErr, holderID, r4NativeLoneCRWords); converted == hErr || converted == bErr {
				t.Errorf("%s control failed: the rehearsal head's error with the holder by its words is not refused as B's", label)
			}
			continue
		}
		for _, problem := range r4NativeReplyHolderChecks(form, hSide.answers[name]) {
			t.Errorf("H %s: %s", label, problem)
		}
		if r4NativeHoldsLoneCR(holderID) {
			ans := hSide.answers[name]
			r4NativeAssertNoLeakOnH(t, label, ans.Body, ans.Header, hSide.lines[name], tokens, nil)
			// Without the listener's Refresh protection the error reads one of two ways: with the raw
			// holder at its slot, or, where the client's reason view (listenerReasonView) meets that
			// lone CR, with the client's wording before the whole listener reason as LoneCRWords.
			_, hErr := r4NativeJSONErrorField(t, ans.Body)
			const reasonFrom = "listener returned 503: "
			at := strings.Index(hErr, reasonFrom)
			if at < 0 || !strings.Contains(hErr, r4NativeLoneCRWords) {
				t.Errorf("H %s: its error holds no %q or no LoneCRWords to build the unprotected controls from", label, reasonFrom)
			} else {
				for control, text := range map[string]string{
					"the raw holder at its slot":   strings.ReplaceAll(hErr, r4NativeLoneCRWords, holderID),
					"the client's opaque fallback": hErr[:at+len(reasonFrom)] + r4NativeLoneCRWords,
				} {
					if len(r4NativeReplyHolderChecks(form, r4NativeReplyWithError(ans, text))) == 0 {
						t.Errorf("%s control failed: H's checks pass its error with %s", label, control)
					}
				}
			}
		}
	}
	var roleRead []string
	if bSide != nil {
		roleRead = append(roleRead, "B{"+r4NativeServed(bSide.capture.observed)+"}")
	}
	roleRead = append(roleRead, "H{"+r4NativeServed(hSide.capture.observed)+"}")
	t.Logf("r4-served case=%s/%s/%s %s", caseID, form.name, r4NativeRoleReadAnswer, strings.Join(roleRead, " "))
	if r4NativeHoldsLoneCR(holderID) {
		label := caseID + "/" + form.name + "/" + r4NativeRoleReadAnswer
		if raw {
			r4NativeAssertShown(t, raw, label, "D05",
				r4NativeShown{body: bSide.capture.answer.body, header: bSide.capture.answer.header, lines: bSide.capture.lines},
				r4NativeShown{body: hSide.capture.answer.body, header: hSide.capture.answer.header, lines: hSide.capture.lines}, tokens, nil)
		} else if findings := r4NativeRoleCaptureLeaks(label, *hSide.capture, tokens); len(findings) != 0 {
			t.Errorf("H %s: the listener-answer scan of its capture failed: %s", label, formatLeakFindingsSummary(findings))
		}
		// The control is an answer of a listener without the lone-CR protection: B's own capture, or
		// in production mode, which runs no B, H's with the raw holder where B's listener writes it.
		unprotected, source := r4NativeRoleCaptureWithRawHolder(*hSide.capture, holderID), "H's capture with the raw holder at its slot"
		if bSide != nil {
			unprotected, source = *bSide.capture, "B's capture"
		}
		if len(r4NativeRoleCaptureLeaks(label, unprotected, tokens)) == 0 {
			t.Errorf("%s control failed: the listener-answer scan passes %s, an answer without the lone-CR protection", label, source)
		}
	}
	if bSide == nil && (wSide == nil || wSide.absent) {
		r4NativeHeadUncompared(t, caseID+"/"+form.name, "W predates publishForRole and keptRoleHolder and production mode runs no B")
		return
	}
	// The head is compared with B, or in production mode, which runs no B, with W.
	var left r4NativeReplySide
	if wSide != nil {
		left = *wSide
	}
	if bSide != nil {
		left = *bSide
	}
	var wObs *r4Observation
	var wb r4ComparisonConfig
	var wAttempts *r4NativeAttemptSet
	if wSide != nil && !wSide.absent {
		obs := wSide.observation()
		wObs, wAttempts = &obs, &wSide.attempts
		if bSide != nil {
			wb = r4ComparisonConfig{IDBinder: r4NativeReplyBinder(t, *wSide, *bSide)}
			r4OutputsRequestLogConfig(&wb, wSide.reqLogs, bSide.reqLogs, false)
		}
	}
	binder := r4NativeReplyBinder(t, left, hSide)
	bh := r4ComparisonConfig{IDBinder: binder}
	r4OutputsRequestLogConfig(&bh, left.reqLogs, hSide.reqLogs, true)
	compared := []string{r4NativeRoleReadAnswer}
	for _, kind := range r4NativePostKinds {
		compared = append(compared, kind.name+"_reply")
	}
	if r4NativeHoldsLoneCR(holderID) {
		for _, answer := range compared {
			bh.Permitted = append(bh.Permitted, r4PermittedTransform{
				RuleID: "D05", Location: r4JSONLocation(answer, "$.error"), Kind: r4TransformWholeIdentifier, Slot: holderID,
			})
		}
	}
	leftObs, hObs := left.observation(), hSide.observation()
	var bObs *r4Observation
	var bAttempts *r4NativeAttemptSet
	if bSide != nil {
		bObs, bAttempts = &leftObs, &bSide.attempts
	}
	r4NativeAssertHead(t, raw, caseID+"/"+form.name, wObs, bObs, hObs, wb, bh)
	r4OutputsLogControls(t, caseID+"/"+form.name, left.reqLogs, hSide.reqLogs, binder)
	r4NativeCompareAttemptSets(t, raw, caseID+"/"+form.name+"/attempts", wAttempts, bAttempts, hSide.attempts, "", "", "")
	control := bh
	if raw {
		control = r4RawComparison(bh)
	}
	for _, name := range compared {
		if changed, ok := r4NativeReplyByteChanged(hObs, name); !ok {
			t.Errorf("%s/%s/%s: H's error holds no %q to change a byte of", caseID, form.name, name, " from the bucket:")
		} else if compareR4BToH(leftObs, changed, r4Control(control)).Equal {
			t.Errorf("%s/%s/%s comparator control failed: H's error with one byte outside the holder changed was not rejected", caseID, form.name, name)
		}
	}
	for _, kind := range r4NativePostKinds {
		name := kind.name + "_reply"
		var wLogs, bLogs *r4NativeLogs
		if wSide != nil && !wSide.absent {
			logs := wSide.logs[name]
			wLogs = &logs
		}
		if bSide != nil {
			logs := bSide.logs[name]
			bLogs = &logs
		}
		r4NativeLogCompare(t, raw, caseID+"/"+form.name+"/"+name, wLogs, bLogs, hSide.logs[name], nil)
	}
}

// r4NativePublishFailure is a listener refusal of Dispatch's role publish that carries the role's
// holder, under the R4 rule that owns it.
type r4NativePublishFailure struct {
	name, ruleID string
	refresh      bool
}

var r4NativePublishFailures = []r4NativePublishFailure{
	{name: "slot-d-404", ruleID: "D33"},
	{name: "refresh", ruleID: "D05", refresh: true},
}

func r4NativeCaseSlotDRolePublishAttempt(t *testing.T, h *identifierRefusalsHarness) {
	for _, failure := range r4NativePublishFailures {
		t.Run(failure.name, func(t *testing.T) {
			for _, form := range r4NativeIdentifierForms("SLDRP") {
				t.Run(form.name, func(t *testing.T) { r4NativeRolePublishAttemptForm(t, h, failure, form) })
			}
		})
	}
}

// r4NativePublishSide is what one build recorded of its failed role publishes, by post kind.
type r4NativePublishSide struct {
	absent   map[string]bool
	errors   map[string]string
	receipts map[string]string
	lines    map[string][]string
	attempts map[string]r4NativeAttemptSet
	logs     map[string]r4NativeLogs
}

// r4NativePublishAttemptChecks is what H's recorded failure of a role publish must hold, and what
// the case's negative control requires B's raw text to break: the holder at its slot as R4 shows it
// (form.shown), and no lone CR or part of a lone-CR holder.
func r4NativePublishAttemptChecks(failure r4NativePublishFailure, form r4NativeIdentifierForm, text string) []string {
	var problems []string
	switch {
	case failure.refresh && !strings.HasPrefix(text, "envoy listener: "):
		problems = append(problems, "does not open with the prefix a listener outage records (listenerUnreachablePrefix)")
	case failure.refresh && !strings.Contains(text, "read session "+form.shown()+" from the bucket: bus: NATS is reconnecting:"):
		problems = append(problems, "does not name the failed session read of the holder as R4 shows it")
	case !failure.refresh && !strings.Contains(text, "holder "+form.shown()+" lapsed; claim retained"):
		problems = append(problems, "does not name the lapsed holder as R4 shows it")
	}
	if r4NativeHoldsLoneCR(form.value) && (r4NativeHoldsLoneCR(text) || strings.Contains(text, form.left) || strings.Contains(text, form.right)) {
		problems = append(problems, "holds a lone CR or a part of the lone-CR holder")
	}
	return problems
}

// r4NativeAttemptsHolderSwapped is set with each from its rows' error fields and receipts'
// payload.error hold written as to, and how many it wrote: LoneCRWords put back as the holder is
// the raw value B's producer formats, and the holder written as LoneCRWords is the enforcement
// build's conversion of it.
func r4NativeAttemptsHolderSwapped(set r4NativeAttemptSet, from, to string) (r4NativeAttemptSet, int) {
	out := set
	out.obs.Tables = map[string][]r4TableRow{}
	n := 0
	swap := func(values map[string]any, field string) {
		if value, ok := values[field].(string); ok && strings.Contains(value, from) {
			values[field] = strings.ReplaceAll(value, from, to)
			n++
		}
	}
	for table, rows := range set.obs.Tables {
		copied := make([]r4TableRow, len(rows))
		for i, row := range rows {
			columns := maps.Clone(row.Columns)
			swap(columns, "error")
			swap(columns, "resolve_error")
			if payload, ok := columns["payload"].(map[string]any); ok {
				payload = maps.Clone(payload)
				swap(payload, "error")
				columns["payload"] = payload
			}
			copied[i] = r4TableRow{Key: row.Key, Columns: columns}
		}
		out.obs.Tables[table] = copied
	}
	return out, n
}

func r4NativeRolePublishAttemptForm(t *testing.T, h *identifierRefusalsHarness, failure r4NativePublishFailure, form r4NativeIdentifierForm) {
	const role = "r4-slotd-rpa-role"
	caseID := "r4/native/slot-d/role-publish-attempt/" + failure.name + "/" + form.name
	holderID := form.value
	tokens := []identifierSideTokenPair{{FieldID: "holder_session_id", Left: form.left, Right: form.right}}
	raw := r4ExpectsRaw(h)

	probe := func(t *testing.T, side string, input identifierRoleInput) r4NativePublishSide {
		t.Helper()
		out := r4NativePublishSide{
			absent: map[string]bool{}, errors: map[string]string{}, receipts: map[string]string{},
			lines: map[string][]string{}, attempts: map[string]r4NativeAttemptSet{}, logs: map[string]r4NativeLogs{},
		}
		for _, kind := range r4NativePostKinds {
			for try := range 10 {
				// Each try runs on a rig of its own: a try that misses the target read leaves its
				// post, its attempt and their events behind, and W, B and H can win the race on
				// different tries, so a try kept on a used rig starts where the other sides' does not.
				rr := r4NativeStartRoleRig(t, h, side+"-slotd-rpa", input, role, holderID)
				s := rr.eph.Stack
				rr.setAnswering(true)
				mark := r4NativeLogMarkOf(s)
				rr.arm(failure.refresh)
				if !failure.refresh {
					rr.setNative404(rr.slotDRefusal(t))
				}
				start := time.Now().UTC()
				sendsBefore := s.Probes.ListenerProxy.sendRequests.Load()
				window := beginR4Window(t, s.Pool, side+" role publish post")
				id, postObs, lines := rr.post(t, h, kind, "role publish attempt")
				state, _, failed := rr.settled(t, kind, id)
				_, publishes, cut := rr.counts()
				stop := func() {
					s.Probes.ListenerNATS.Restore()
					rr.eph.stop(t)
				}
				if publishes == 0 {
					stop()
					if side != "W" {
						t.Fatalf("%s %s made no POST /v1/messages/publish for its %s (attempt state=%q)", side, caseID, kind.name, state)
					}
					out.absent[kind.name] = true
					t.Logf("w-absent: %s/%s W made no POST /v1/messages/publish (attempt state=%q error_sha256=%s len=%d): W predates publishForRole (internal/dispatch/envoy/client.go at 6cece6d2 has no PublishToRole)",
						caseID, kind.name, state, sha256HexString(failed)[:16], len(failed))
					break
				}
				if failure.refresh && !(cut && r4NativeReadRefreshFailed(failed)) {
					stop()
					t.Logf("%s %s/%s try %d missed the target read (state=%q cut=%v); trying again", side, caseID, kind.name, try, state, cut)
					continue
				}
				if failed == "" {
					stop()
					t.Fatalf("%s %s/%s attempt settled %q with no error", side, caseID, kind.name, state)
				}
				commentID, messageID := id, ""
				if kind.name == "message" {
					commentID, messageID = "", id
				}
				out.errors[kind.name] = failed
				out.receipts[kind.name] = rr.receiptError(t, kind, id)
				out.lines[kind.name] = lines
				attempts := r4NativeCaptureAttemptSet(t, s, commentID, messageID, start, sendsBefore)
				attempts.obs.Answers = map[string]identifierObservedAnswer{"post": postObs}
				r4ObserveWindow(&attempts.obs, "post", r4WindowRoute(window.end(t), http.MethodPost, "/api/v1/issues/"+rr.issue+"/"+kind.path))
				out.attempts[kind.name] = attempts
				out.logs[kind.name] = mark.collect(t, nil, r4NativeLogRoleLines(role)...)
				stop()
				break
			}
			if !out.absent[kind.name] && out.errors[kind.name] == "" {
				t.Fatalf("%s %s/%s: no try of 10 failed the publish's holder session read in Refresh on a reconnecting bus", side, caseID, kind.name)
			}
		}
		return out
	}

	var wSide, bSide *r4NativePublishSide
	if identifierRunsWarning(h) {
		w := probe(t, "W", h.Inputs.Warning)
		wSide = &w
	}
	if identifierRunsBase(h) {
		b := probe(t, "B", h.Inputs.Base)
		bSide = &b
	}
	hSide := probe(t, "H", h.Inputs.Head)

	for _, kind := range r4NativePostKinds {
		label := caseID + "/" + kind.name
		texts := map[string]string{kind.table + ".error": hSide.errors[kind.name], kind.receipt + ".payload.error": hSide.receipts[kind.name]}
		if !raw {
			for field, text := range texts {
				for _, problem := range r4NativePublishAttemptChecks(failure, form, text) {
					t.Errorf("H %s %s: %s", label, field, problem)
				}
			}
		}
		if r4NativeHoldsLoneCR(holderID) {
			var bLines []string
			if bSide != nil {
				bLines = bSide.lines[kind.name]
			}
			r4NativeAssertShown(t, raw, label, failure.ruleID, r4NativeShown{lines: bLines}, r4NativeShown{lines: hSide.lines[kind.name]}, tokens, nil)
		}
		if bSide == nil && (wSide == nil || wSide.absent[kind.name]) {
			r4NativeHeadUncompared(t, label, "W predates publishForRole and production mode runs no B")
			continue
		}
		// The head is held to B, or in production mode, which runs no B, to W.
		var left r4NativePublishSide
		var leftRole string
		if wSide != nil {
			left, leftRole = *wSide, "W"
		}
		if bSide != nil {
			left, leftRole = *bSide, "B"
		}

		for field, pair := range map[string][2]string{
			kind.table + ".error":           {left.errors[kind.name], hSide.errors[kind.name]},
			kind.receipt + ".payload.error": {left.receipts[kind.name], hSide.receipts[kind.name]},
		} {
			if raw {
				r4RequireRaw(t, "H "+label+" "+field, failure.ruleID, pair[0], pair[1])
			} else if pair[1] != strings.ReplaceAll(pair[0], holderID, form.shown()) {
				t.Errorf("H %s %s differs from %s's with only the holder replaced (left_sha256=%s len=%d h_sha256=%s len=%d)",
					label, field, leftRole, sha256HexString(pair[0])[:16], len(pair[0]), sha256HexString(pair[1])[:16], len(pair[1]))
			}
		}
		var wAttempts, bAttempts *r4NativeAttemptSet
		var wLogs, bLogs *r4NativeLogs
		if wSide != nil && !wSide.absent[kind.name] {
			attempts, logs := wSide.attempts[kind.name], wSide.logs[kind.name]
			wAttempts, wLogs = &attempts, &logs
		}
		if bSide != nil {
			attempts, logs := bSide.attempts[kind.name], bSide.logs[kind.name]
			bAttempts, bLogs = &attempts, &logs
		}
		leftAttempts, hAttempts := left.attempts[kind.name], hSide.attempts[kind.name]
		r4NativeCompareAttemptSets(t, raw, label+"/attempts", wAttempts, bAttempts, hAttempts, failure.ruleID, holderID, r4TransformWholeIdentifier)
		r4NativeLogCompare(t, raw, label+"/logs", wLogs, bLogs, hSide.logs[kind.name], nil)

		if !r4NativeHoldsLoneCR(holderID) {
			continue
		}
		for field, text := range map[string]string{kind.table + ".error": left.errors[kind.name], kind.receipt + ".payload.error": left.receipts[kind.name]} {
			if len(r4NativePublishAttemptChecks(failure, form, text)) == 0 {
				t.Errorf("%s negative control failed: %s's %s, whose holder no owner protects, passes H's checks", label, leftRole, field)
			}
		}
		attemptCfg := r4NativeAttemptComparison(t, leftAttempts, hAttempts, failure.ruleID, holderID, r4TransformWholeIdentifier)
		if raw {
			// The control is the enforcement build's rows: the raw comparison must refuse the head's
			// attempt rows and receipts with the holder written by its words.
			converted, n := r4NativeAttemptsHolderSwapped(hAttempts, holderID, r4NativeLoneCRWords)
			if n == 0 {
				t.Errorf("%s comparator control found no raw holder in the rehearsal head's attempt rows and receipts to convert", label)
			} else if compareR4BToH(leftAttempts.obs, converted.obs, r4Control(r4RawComparison(attemptCfg))).Equal {
				t.Errorf("%s comparator control failed: the rehearsal head's attempt rows and receipts with the holder by its words were not rejected", label)
			}
			continue
		}
		putBack, n := r4NativeAttemptsHolderSwapped(hAttempts, r4NativeLoneCRWords, holderID)
		if n == 0 {
			t.Errorf("%s comparator control found no LoneCRWords in H's attempt rows and receipts to put back", label)
		} else if compareR4BToH(leftAttempts.obs, putBack.obs, r4Control(attemptCfg)).Equal {
			t.Errorf("%s comparator control failed: H's attempt rows and receipts with the raw holder put back were not rejected", label)
		}
	}
}
