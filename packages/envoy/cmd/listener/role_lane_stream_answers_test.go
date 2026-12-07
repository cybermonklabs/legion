package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// fullStreamMaxBytes is the byte limit of the small stream these tests fill (bus.WithStreamMaxBytes):
// a stream the listener creates with a limit refuses new messages once full (DiscardNew).
const fullStreamMaxBytes = 64 << 10

// emptyFill purges what bustest.FillStream stored, so the stream has room again.
func emptyFill(t *testing.T, client *bus.Client) {
	t.Helper()
	if err := client.JS().PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Subject: "notifications.github.fill.>"}); err != nil {
		t.Fatalf("purge the fill: %v", err)
	}
}

// A role forward that a full stream refuses is held, not ended: the stream answers 10077 "maximum
// bytes exceeded", which the bus names bus.ErrStreamFull, and the same forward is stored once the
// stream has room. The forward is the listener's own (startRoleForward) to a real stream with a
// 64 KiB byte limit. Once the fill is purged, the holder's agent subject holds the one copy, the
// listener logs one forwarded line and no failed one, and no exception is published.
func TestRoleLaneHoldsAForwardAFullStreamRefusesUntilItHasRoom(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarnessOn(t, setupPublishTestClient(t, bus.WithStreamMaxBytes(fullStreamMaxBytes)))
	const (
		role   = "full-stream"
		holder = "ses_full_stream"
	)
	if err := harness.sessions.Put(holder, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true}); err != nil {
		t.Fatalf("register holder: %v", err)
	}
	if _, err := harness.registry.SetRole(holder, "test-machine", role, false); err != nil {
		t.Fatalf("claim role: %v", err)
	}
	bustest.FillStream(t, harness.client)
	cfg := wireTestRoleForwarder(t, harness.config)
	handler := coreNATSDeliveryHandler(cfg)
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, "full-stream")
	item.Payload = `{"type":"worker-queued"}`
	probe, err := harness.client.Conn.SubscribeSync(bus.ExceptionTopicPrefix + item.Topic)
	if err != nil {
		t.Fatalf("subscribe exception probe: %v", err)
	}
	t.Cleanup(func() { _ = probe.Unsubscribe() })
	if err := harness.client.Conn.Flush(); err != nil {
		t.Fatalf("flush exception probe: %v", err)
	}

	handler(&natsgo.Msg{Data: marshalListenerEnvelope(t, item)})
	waitFor(t, "the forward a full stream refused to be held", func() bool {
		for _, record := range linesIn(harness.logs.String(), roleHeldLine, map[string]any{"event_id": item.EventID}) {
			if strings.Contains(fmt.Sprint(record["error"]), bus.ErrStreamFull.Error()) {
				return true
			}
		}
		return false
	})
	emptyFill(t, harness.client)
	cfg.roleForwards.settled(t)

	logs := harness.logs.String()
	if countLogged(logs, "listener role forwarded", item.EventID) != 1 || strings.Contains(logs, `"msg":"listener role forward failed"`) {
		t.Fatalf("want one forwarded line and no failed line:\n%s", logs)
	}
	if stored := storedOnSubjects(t, harness.client, contracts.LegacyAgentSubject(holder), holder); stored != 1 {
		t.Fatalf("the holder's agent subject holds %d copies, want 1", stored)
	}
	if message, err := probe.NextMsg(250 * time.Millisecond); !errors.Is(err, natsgo.ErrTimeout) {
		t.Fatalf("a held message published an exception (or the probe failed): %v %v", message, err)
	}
}

// A publish to a role with no live holder whose keep fails on NATS - here a full stream - is
// answered the bus-unavailable 503, which a sender retries, not the 404 that says nothing could be
// kept: a sender that treats 404 as final (the stall teller) would drop a message the next keep
// stores. The controls: the same publish with keep: false is still the 404, and once the stream has
// room the same publish is kept and answered 202.
func TestAPublishWhoseKeepFailsOnNATSIsAnsweredUnavailable(t *testing.T) {
	t.Parallel()
	client := setupPublishTestClient(t, bus.WithStreamMaxBytes(fullStreamMaxBytes))
	registry, sessions := setupSessionsTest(t, nil, nil)
	d := withPublishRoute(t, &listenerDeps{client: client, registry: registry, sessions: sessions})
	const (
		role   = "kept-on-a-full-stream"
		sender = "ses_kept_sender"
	)
	if err := sessions.Put(sender, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true}); err != nil {
		t.Fatalf("register the publishing session: %v", err)
	}
	body := func(keep string) string {
		return `{"topic":"` + contracts.RoleTopicPrefix + role + `","source":"agent","source_session":"` + sender + `","message":"wait for the next holder"` + keep + `}`
	}
	bustest.FillStream(t, client)

	recorder, _ := publishThrough(d, body(""))
	if recorder.Code != http.StatusServiceUnavailable || recorder.Header().Get("Retry-After") == "" {
		t.Fatalf("publish to an unheld role whose keep a full stream refused: status %d, Retry-After %q, body %s; want 503 with Retry-After",
			recorder.Code, recorder.Header().Get("Retry-After"), recorder.Body.String())
	}
	if !strings.Contains(recorder.Body.String(), streamFullPrefix) {
		t.Fatalf("the 503's body %q does not name the full stream (%s)", recorder.Body.String(), streamFullPrefix)
	}
	recorder, _ = publishThrough(d, body(`,"keep":false`))
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("publish with keep: false on a full stream: status %d, body %s; want the 404 that keeps nothing", recorder.Code, recorder.Body.String())
	}

	emptyFill(t, client)
	recorder, _ = publishThrough(d, body(""))
	if recorder.Code != http.StatusAccepted {
		t.Fatalf("publish once the stream has room: status %d, body %s; want 202 kept", recorder.Code, recorder.Body.String())
	}
	var answer keptPublishAnswer
	if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil || !answer.Kept {
		t.Fatalf("publish once the stream has room: answer %s (%v), want kept", recorder.Body.String(), err)
	}
}

// On a three-copy stream whose leader keeps changing, a forward to a subject the stream captures is
// sometimes answered no responders (nats.go's own JetStream publish retries that answer for this
// reason). The role lane holds such a forward and sends it again under the same Nats-Msg-Id, so
// every message the lane takes is stored once on the holder's agent subject and none is reported
// delivery_failed. The run goes on until at least 300 forwards were sent and three of them were
// answered no responders - counted off the held lines and the failed lines alike, so a lane that
// ends them is seen too; a run that never draws three cannot show the case, and the shared wait
// fails it at its give-up, naming what it drew.
func TestRoleLaneHoldsForwardsALeaderChangeAnswersNoResponders(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	client, err := bus.ConnectOwningStream(cluster.URLs(), bus.WithReplicas(3))
	if err != nil {
		t.Fatalf("connect to the cluster: %v", err)
	}
	t.Cleanup(client.Close)
	js := cluster.JetStream(t)
	testnats.AwaitSettledStream(t, js, bus.Stream)
	harness := newListenerDeliveryHarnessOn(t, client)
	const (
		role   = "leader-change"
		holder = "ses_leader_change"
	)
	if err := harness.sessions.Put(holder, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true}); err != nil {
		t.Fatalf("register holder: %v", err)
	}
	if _, err := harness.registry.SetRole(holder, "test-machine", role, false); err != nil {
		t.Fatalf("claim role: %v", err)
	}
	cfg := wireTestRoleForwarder(t, harness.config)
	handler := coreNATSDeliveryHandler(cfg)
	admin := testnats.Connect(t, cluster.URL())
	t.Cleanup(admin.Close)

	var stepdowns atomic.Int32
	stop := make(chan struct{})
	stepped := make(chan struct{})
	go func() {
		defer close(stepped)
		for {
			select {
			case <-stop:
				return
			case <-time.After(700 * time.Millisecond):
				// The pace of the leader changes is the fault the row is about, a stream whose
				// leader keeps changing under the forwards: it passes and fails nothing, which the
				// counts of the held lines and the stored copies decide.
			}
			if _, err := admin.Request("$JS.API.STREAM.LEADER.STEPDOWN."+bus.Stream, nil, 5*time.Second); err == nil {
				stepdowns.Add(1)
			}
		}
	}()
	stopStepdowns := sync.OnceFunc(func() {
		close(stop)
		<-stepped
	})
	t.Cleanup(stopStepdowns)
	noResponders := func() int {
		count := 0
		logs := harness.logs.String()
		for _, name := range []string{roleHeldLine, "listener role forward failed"} {
			for _, record := range linesIn(logs, name, nil) {
				if strings.Contains(fmt.Sprint(record["error"]), natsgo.ErrNoResponders.Error()) {
					count++
				}
			}
		}
		return count
	}
	// Each question of the shared wait sends the next forward until the run has drawn what it
	// needs, so the forwards go out at the wait's own pace over the leader changes.
	type drawn struct{ LeaderChanges, Sent, NoResponders int }
	sent := 0
	testwait.Until(t, "at least 300 forwards sent over the leader changes, three of them answered no responders, without which this run cannot show how the lane treats one", func() (drawn, bool) {
		got := drawn{int(stepdowns.Load()), sent, noResponders()}
		if got.Sent >= 300 && got.NoResponders >= 3 {
			return got, true
		}
		item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, fmt.Sprintf("leader-change-%d", sent))
		item.Payload = `{"type":"worker-queued"}`
		handler(&natsgo.Msg{Data: marshalListenerEnvelope(t, item)})
		sent++
		return got, false
	})
	stopStepdowns()
	seen := noResponders()
	testnats.AwaitSettledStream(t, js, bus.Stream)
	cfg.roleForwards.settled(t)

	logs := harness.logs.String()
	if failed := linesIn(logs, "listener role forward failed", nil); len(failed) != 0 {
		t.Fatalf("%d forwards reported failed during the leader changes, want none: %v", len(failed), failed)
	}
	if stored := storedOnSubjects(t, harness.client, contracts.LegacyAgentSubject(holder), holder); stored != uint64(sent) {
		t.Fatalf("the holder's agent subject holds %d copies of %d messages, want one each", stored, sent)
	}
	t.Logf("%d leader changes; %d messages, each stored once; %d forwards answered no responders, each held", stepdowns.Load(), sent, seen)
}

// A role message whose keep fails on NATS is held, not given up: the role nobody claims is kept for
// its next holder, but the stream is full, so the keep fails (bus.ErrStreamFull, which
// keepFailureHolds holds for) and the lane holds the message and runs its delivery again. Once the
// stream has room the next run keeps it, under the reason unclaimed, with no no_holder exception.
// Over the three keeps the full stream refuses first, the message logs one ERROR line, its first
// hold's: a held message logs one ERROR, not one per attempt, whether its forwards or its keeps
// failed.
func TestRoleLaneHoldsAMessageWhoseKeepFailedOnNATS(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarnessOn(t, setupPublishTestClient(t, bus.WithStreamMaxBytes(fullStreamMaxBytes)))
	const role = "kept-on-a-full-stream"
	bustest.FillStream(t, harness.client)
	var keeps atomic.Int32
	cfg := harness.config
	cfg.keepPublish = func(ctx context.Context, subject string, item contracts.Envelope, msgID string) (bus.StoredAck, error) {
		keeps.Add(1)
		return harness.client.PublishStoredAck(ctx, subject, item, msgID)
	}
	cfg = wireTestRoleForwarder(t, cfg)
	handler := coreNATSDeliveryHandler(cfg)
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, "kept-on-a-full-stream")
	item.Payload = `{"type":"worker-queued"}`
	probe, err := harness.client.Conn.SubscribeSync(bus.ExceptionTopicPrefix + item.Topic)
	if err != nil {
		t.Fatalf("subscribe exception probe: %v", err)
	}
	t.Cleanup(func() { _ = probe.Unsubscribe() })
	if err := harness.client.Conn.Flush(); err != nil {
		t.Fatalf("flush exception probe: %v", err)
	}

	handler(&natsgo.Msg{Data: marshalListenerEnvelope(t, item)})
	waitFor(t, "the message whose keep a full stream refused to be held", func() bool {
		for _, record := range linesIn(harness.logs.String(), roleHeldLine, map[string]any{"event_id": item.EventID}) {
			if strings.Contains(fmt.Sprint(record["error"]), bus.ErrStreamFull.Error()) {
				return true
			}
		}
		return false
	})
	testwait.Until(t, "three keeps the full stream refused", func() (int32, bool) {
		made := keeps.Load()
		return made, made >= 3
	})
	emptyFill(t, harness.client)
	cfg.roleForwards.settled(t)

	if errorLines := errorLinesOf(harness.logs.String(), item.EventID); len(errorLines) != 1 || errorLines[0]["msg"] != roleHeldLine {
		t.Fatalf("ERROR lines for %s over %d keeps: %v, want the first hold's alone:\n%s", item.EventID, keeps.Load(), errorLines, harness.logs.String())
	}

	kept := linesIn(harness.logs.String(), "listener kept role message for the role's next holder", map[string]any{"role": role})
	if len(kept) != 1 || kept[0]["reason"] != string(roleKeptUnclaimed) {
		t.Fatalf("the kept lines for role %s are %v, want one naming %s:\n%s", role, kept, roleKeptUnclaimed, harness.logs.String())
	}
	if strings.Contains(harness.logs.String(), `"msg":"listener role has no holder"`) {
		t.Fatalf("a message whose keep failed on NATS was given up as no_holder:\n%s", harness.logs.String())
	}
	if message, err := probe.NextMsg(250 * time.Millisecond); !errors.Is(err, natsgo.ErrTimeout) {
		t.Fatalf("a held message published an exception (or the probe failed): %v %v", message, err)
	}
}

// A held role message the listener's stop cannot keep either - the stream is full - leaves no copy
// anywhere the listener knows of, and ends under the stop rule: one ERROR line that names its
// event id, its message id and its role, with the reason held_at_shutdown, and one count. Its
// forwards failed on the connection, so the stream may hold one of them: the count is
// stop_unknown, and no exception is published. However many attempts the lane made while it held
// the message, it logged the hold at ERROR once: the row stops the listener only once the lane has
// held the message twice and started its third attempt.
func TestARoleMessageHeldAtShutdownThatCannotBeKeptIsLoggedAtError(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarnessOn(t, setupPublishTestClient(t, bus.WithStreamMaxBytes(fullStreamMaxBytes)))
	const (
		role   = "unkept-at-shutdown"
		holder = "ses_unkept_at_shutdown"
	)
	if err := harness.sessions.Put(holder, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true}); err != nil {
		t.Fatalf("register holder: %v", err)
	}
	if _, err := harness.registry.SetRole(holder, "test-machine", role, false); err != nil {
		t.Fatalf("claim role: %v", err)
	}
	var forwards atomic.Int32
	cfg := harness.config
	cfg.forwardRole = inlineForward(func(string, contracts.Envelope, string, time.Duration) error {
		forwards.Add(1)
		return errors.New("nats: connection closed")
	})
	cfg = wireTestRoleForwarder(t, cfg)
	handler := coreNATSDeliveryHandler(cfg)
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, "unkept-at-shutdown")
	item.Payload = `{"type":"worker-queued"}`
	probe := exceptionProbe(t, harness.client)

	handler(&natsgo.Msg{Data: marshalListenerEnvelope(t, item)})
	testwait.Until(t, "the lane's third attempt at the held message", func() (int32, bool) {
		made := forwards.Load()
		return made, made >= 3
	})
	bustest.FillStream(t, harness.client)
	cfg.roleForwards.stopHolding()
	cfg.roleForwards.keepHeldNow()
	cfg.roleForwards.settled(t)

	logs := harness.logs.String()
	held := linesIn(logs, roleHeldLine, map[string]any{"event_id": item.EventID})
	if len(held) != 1 || held[0]["level"] != "ERROR" || held[0]["attempt"] != float64(1) {
		t.Fatalf("held lines %v after %d attempts, want one at ERROR for the first and none for the rest:\n%s", held, forwards.Load(), logs)
	}
	unkept := linesIn(logs, roleHeldUnkeptLine, map[string]any{"event_id": item.EventID})
	if len(unkept) != 1 || unkept[0]["level"] != "ERROR" || unkept[0]["reason"] != string(roleKeptAtShutdown) ||
		unkept[0]["delivery_status"] != roleStopUnknownStatus || unkept[0]["role"] != role || unkept[0]["msg_id"] != bus.KeptMsgID(item.DedupeKey, role) {
		t.Fatalf("the unkept lines for %s are %v, want one ERROR naming %s, delivery_status %s, role %s and msg_id %s:\n%s",
			item.EventID, unkept, roleKeptAtShutdown, roleStopUnknownStatus, role, bus.KeptMsgID(item.DedupeKey, role), logs)
	}
	body := metricsBody(t, harness)
	if unknown, unstored := counterValue(t, body, deliveredSeries(roleStopUnknownStatus)), counterValue(t, body, deliveredSeries(roleStopUnstoredStatus)); unknown != 1 || unstored != -1 {
		t.Fatalf("the delivery outcome counter counts %s %d and %s %d (-1: never counted), want 1 and none:\n%s",
			roleStopUnknownStatus, unknown, roleStopUnstoredStatus, unstored, body)
	}
	noException(t, probe)
	assertNothingKept(t, harness.client, role)
}

// A keep that a stream refuses for the message itself - a sealed stream, which no attempt gets
// past - ends the message as the same answer ends a forward (bus.StreamRefusesMessage), not as a
// keep that failed on NATS: the role lane gives a message to a role nobody claims up as no_holder,
// with its exception and no hold, and the publish route answers its 404 that keeps nothing, not
// the 503 that has its sender send again.
func TestAKeepASealedStreamRefusesEndsTheMessage(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	const role = "kept-on-a-sealed-stream"
	info, err := harness.client.JS().StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	config := info.Config
	config.Sealed = true
	if _, err := harness.client.JS().UpdateStream(&config); err != nil {
		t.Fatalf("seal the stream: %v", err)
	}
	cfg := wireTestRoleForwarder(t, harness.config)
	handler := coreNATSDeliveryHandler(cfg)
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, "kept-on-a-sealed-stream")
	item.Payload = `{"type":"worker-queued"}`
	probe := exceptionProbe(t, harness.client)

	handler(&natsgo.Msg{Data: marshalListenerEnvelope(t, item)})
	assertDeliveryException(t, probe, item, "no_holder")
	cfg.roleForwards.settled(t)
	if held := countLogged(harness.logs.String(), roleHeldLine, item.EventID); held != 0 {
		t.Fatalf("a message whose keep a sealed stream refused was held %d times:\n%s", held, harness.logs.String())
	}

	recorder, _ := publishThrough(harness.publishDeps(t),
		`{"topic":"`+contracts.RoleTopicPrefix+role+`","source":"agent","message":"a sealed stream keeps nothing"}`)
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("publish to an unheld role on a sealed stream: status %d, body %s; want the 404 that keeps nothing", recorder.Code, recorder.Body.String())
	}
}

// A forward the stream refuses for the message itself is answered at once, and as a refusal: the
// publish route makes one forward and answers 409 under streamRefusedPrefix, recorded
// stream_refused, with no Retry-After. Retried to the send's window it would answer the 504 that
// a sender re-sends on, so a sealed stream would have every sender re-sending for as long as the
// stream stands. The count of forwards is what holds that: a route that retried the refusal makes
// more than one inside its window, whatever the box's load.
func TestAForwardASealedStreamRefusesIsAnsweredAtOnce(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	const (
		role   = "forward-on-a-sealed-stream"
		holder = "ses_sealed_forward"
	)
	claimRoleWith(t, harness, holder, role, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true})
	deps := harness.publishDeps(t)
	var forwards atomic.Int32
	delivery := *deps.delivery
	delivery.forwardRole = inlineForward(func(string, contracts.Envelope, string, time.Duration) error {
		forwards.Add(1)
		return fmt.Errorf("%w: %w", bus.ErrForwardNotStored,
			&natsgo.APIError{Code: 400, ErrorCode: 10109, Description: "invalid operation on sealed stream"})
	})
	deps.delivery = &delivery

	recorder, _ := publishThrough(deps,
		`{"topic":"`+contracts.RoleTopicPrefix+role+`","source":"agent","message":"a sealed stream stores nothing"}`)

	if recorder.Code != http.StatusConflict || recorder.Header().Get("Retry-After") != "" {
		t.Fatalf("publish whose forward a sealed stream refused: status %d, Retry-After %q, body %s; want 409 with no Retry-After",
			recorder.Code, recorder.Header().Get("Retry-After"), recorder.Body.String())
	}
	if !strings.Contains(recorder.Body.String(), streamRefusedPrefix) {
		t.Fatalf("the 409's body %q does not name the stream's refusal (%s)", recorder.Body.String(), streamRefusedPrefix)
	}
	if got := forwards.Load(); got != 1 {
		t.Fatalf("the route made %d forwards, want 1: a refusal is not retried", got)
	}
}

// A role message the lane takes once the listener stopped is kept at once, with no holder resolved
// (deliverRoleMessage): a message to a role nobody claims is kept under held_at_shutdown, not under
// the unclaimed a resolution would name.
func TestARoleMessageTakenAfterTheStopIsKeptWithoutAResolution(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	const role = "taken-after-the-stop"
	cfg := wireTestRoleForwarder(t, harness.config)
	handler := coreNATSDeliveryHandler(cfg)
	cfg.roleForwards.stopHolding()
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, "taken-after-the-stop")
	item.Payload = `{"type":"worker-queued"}`

	handler(&natsgo.Msg{Data: marshalListenerEnvelope(t, item)})
	cfg.roleForwards.settled(t)

	kept := linesIn(harness.logs.String(), "listener kept role message for the role's next holder", map[string]any{"role": role})
	if len(kept) != 1 || kept[0]["reason"] != string(roleKeptAtShutdown) {
		t.Fatalf("the kept lines for role %s are %v, want one naming %s:\n%s", role, kept, roleKeptAtShutdown, harness.logs.String())
	}
}

// A role message the lane takes once the listener stopped, to a role token no claim can name, is
// refused by its keep under a rule (errRoleNotKeepable): it was never held, so it is given up as
// delivery_failed with its exception, not reported as a held message no keep could store.
func TestARoleMessageTakenAfterTheStopThatNoKeepTakesIsDeliveryFailed(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	const role = "legion-demo-Unkeepable-architect"
	cfg := wireTestRoleForwarder(t, harness.config)
	handler := coreNATSDeliveryHandler(cfg)
	cfg.roleForwards.stopHolding()
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, "unkeepable-after-the-stop")
	item.Payload = `{"type":"worker-queued"}`
	probe := exceptionProbe(t, harness.client)

	handler(&natsgo.Msg{Data: marshalListenerEnvelope(t, item)})
	assertDeliveryException(t, probe, item, "delivery_failed")
	cfg.roleForwards.settled(t)

	logs := harness.logs.String()
	if strings.Contains(logs, roleHeldUnkeptLine) || countLogged(logs, roleKeepRefusedLine, item.EventID) != 1 {
		t.Fatalf("want one %q line and no %q line:\n%s", roleKeepRefusedLine, roleHeldUnkeptLine, logs)
	}
	assertNothingKept(t, harness.client, role)
}
