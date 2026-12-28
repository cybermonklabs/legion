package main

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/legionclaim"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/owedwakes"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

func TestAWakeOwedWhenTheListenerStopsIsPublishedByItsNextStart(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	const target, machine = "ses_owed_restart", "owed-restart"
	_, admin, uri := owedGrantBus(t, natsgrant.Listener(machine))
	conn := admin.Conn
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open the test's JetStream context: %v", err)
	}
	known, err := session.OpenKnownSessions(ctx, bustest.Fixture(conn), session.WithKnownSessionReplicas(1))
	if err != nil {
		t.Fatalf("open the known-session store: %v", err)
	}
	t.Cleanup(known.StopWatch)
	testwait.Until(t, "the known-session store to open its bucket and read it whole", func() (bool, bool) {
		opened := known.Opened()
		return opened, opened
	})
	recordKnown(t, known, session.KnownSession{SessionID: target, Title: "a stopped session"})
	testwait.Until(t, "the known-session store to hold the record of "+target, func() (bool, bool) {
		_, recorded := known.Get(target)
		return recorded, recorded
	})

	binary := cmdtest.Build(t, "envoy-listener")
	const privacy = "ENVOY_PRIVATE_WAKE_PROJECTS=ACME"
	first := dualListener{listenerProcess: startListenerProcessAsIs(t, binary, uri, machine, dualRetryWindow, privacy), machineID: machine, durable: bus.ListenerDurable(machine)}
	first.waitHealthy(t)
	first.awaitKnown(t, target)
	message := first.send(t, ctx, js, target)
	first.awaitJudged(t, message)
	first.awaitAcknowledged(t, ctx, js, message)
	first.Terminate(t)
	first.WaitExit(t, "SIGTERM")

	entry := legionagents.Entry{
		SessionID: target, LegionProject: dualProjectA, Issue: "ACME-2", Role: "implementer",
		RoleToken: legionclaim.RoleToken(dualProjectA, "ACME-2", "implementer"), Title: "Legion implementer · ACME-2", Harness: "omp",
		StartedAt: "2026-12-01T00:00:00Z",
	}

	second := startListenerProcessAsIs(t, binary, uri, machine, dualRetryWindow, privacy)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the first start's output:\n%s\nthe second start's output:\n%s", first.Output.String(), second.Output.String())
		}
	})
	second.waitHealthy(t)
	payload, err := json.Marshal(entry)
	if err != nil {
		t.Fatal(err)
	}
	if status, body := callListener(t, second.port, http.MethodPut, "/v1/legion/agents/sessions/"+target, string(payload)); status != http.StatusOK {
		t.Fatalf("record %s in the Legion agent registry: %d %s", target, status, body)
	}
	const lane = owedPrivateLane
	stored := testwait.Until(t, "the next start to store the owed wake's copy on "+lane, func() (*natsgo.RawStreamMsg, bool) {
		msg, err := js.GetLastMsg(bus.Stream, lane, natsgo.Context(ctx))
		return msg, err == nil
	})
	var item contracts.Envelope
	if err := json.Unmarshal(stored.Data, &item); err != nil {
		t.Fatalf("decode the copy on %s: %v", lane, err)
	}
	wake := dualWake{seq: stored.Sequence, msgID: stored.Header.Get(natsgo.MsgIdHdr), item: item}
	dualRequireKeyed(t, "the copy the next start stored", message, wake, lane, bus.ForwardMsgID(message.key(), lane))
	info, err := js.StreamInfo(bus.Stream, &natsgo.StreamInfoRequest{SubjectsFilter: "private.*.notifications.legion.*.wake"}, natsgo.Context(ctx))
	if err != nil {
		t.Fatalf("read the stream's project wake subjects: %v", err)
	}
	if want := map[string]uint64{lane: 1}; !maps.Equal(info.State.Subjects, want) {
		t.Errorf("the stream holds %v on the projects' wake subjects, want %v: the owed wake once", info.State.Subjects, want)
	}
	if copies := storedWakeCopies(t, admin, wakeKindAgent, target); len(copies) != 1 {
		t.Errorf("after restarting, the agent wake has extra copies: %v", copies)
	}
}

func owedGrantBus(t *testing.T, grant natsgrant.Permissions, flags ...string) (*testnats.Server, *bus.Client, string) {
	t.Helper()
	cfg := fmt.Sprintf(`jetstream {}
authorization {
  users = [
    { user: listener, password: listener, permissions: %s }
    { user: admin, password: admin }
  ]
}
`, grantPermissions(grant))
	server, uri := testnats.StartConfig(t, cfg, append([]string{"-js"}, flags...), false)
	adminURL := asUser(t, uri, "admin")
	admin, err := bus.ConnectOwningStream([]string{adminURL}, bus.WithReplicas(1), answeredRequests(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(admin.Close)
	if err := bustest.Provision(admin.Conn, 1); err != nil {
		t.Fatal(err)
	}
	if err := (*brokerTokens)(nil).open(testwait.Context(t), admin.Conn, 1); err != nil {
		t.Fatal(err)
	}
	return server, admin, asListenerUser(t, uri)
}

func TestAWakeIsSettledOnlyOnceItsObligationIsRecorded(t *testing.T) {
	t.Parallel()
	_, admin, uri := owedGrantBus(t, natsgrant.Listener("owed-writer"))
	adminURL := admin.Conn.ConnectedUrl()
	rig := newWakeCopiesRigOn(t, holdWakeKeyRig(t, newSenderLimitRigOn(t, admin, adminURL)))
	connect := func() *bus.Client {
		writer, err := bus.Connect([]string{uri}, answeredRequests(t))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(writer.Close)
		return writer
	}
	writer := connect()
	h := rig.deps.handoff
	h.client = writer
	openOwedWakes(t, h)
	routePrivateWakes(t, h, "ACME")
	_, lost := watchOwedWakes(t, h)
	const follower, topic = "ses_owed_ack_after_write", "notifications.team.owed-ack-after-write"
	putStoppedFollower(t, rig.harness, follower, topic)
	if err := admin.JS().DeleteKeyValue("envoy_owed_wakes"); err != nil {
		t.Fatal(err)
	}
	cfg := rig.cfg()
	cfg.client = writer
	handler := jetStreamDeliveryHandler(cfg)
	acks := watchAcks(t, adminURL)
	redeliver := make(chan struct{})
	item := listenerTestEnvelope(topic, "owed-ack-after-write")
	run := startEnvelopeDeliveryThrough(t, rig.harness, func(msg *natsgo.Msg) {
		meta, err := msg.Metadata()
		if err != nil {
			t.Error(err)
			return
		}
		if meta.NumDelivered > 1 {
			select {
			case <-redeliver:
			case <-t.Context().Done():
				return
			}
		}
		handler(msg)
	}, follower, item)
	answer := acks.answer(t, run.consumer, run.seq, 1)
	if answer.acknowledged() {
		t.Errorf("first delivery was acknowledged while the owed bucket was deleted: %s", answer)
	}
	if copies := followedCopiesOn(t, admin, follower, topic); len(copies) != 0 {
		t.Errorf("unresolved wake while ACME is private: stored %v, want no copies", copies)
	}
	if got := lost("lost_unrecorded"); got != 0 {
		t.Errorf("the pending delivery already counted %d lost wakes", got)
	}
	if t.Failed() {
		return
	}
	ctx := testwait.Context(t)
	if _, err := owedwakes.Open(ctx, admin.Conn, 1, 73*time.Hour, slog.Default()); err != nil {
		t.Fatal(err)
	}
	close(redeliver)
	if second := acks.answer(t, run.consumer, run.seq, 2); !second.acknowledged() {
		t.Fatalf("redelivery did not acknowledge the recorded wake: %s", second)
	}
	if got := owedWakesOf(t, h, wakeReport{Session: follower}); got != 1 {
		t.Fatalf("redelivery acknowledged with %d owed records, want one", got)
	}
	writer.Close()
	restarted := restartedHandoff(t, rig)
	restarted.client = connect()
	openOwedWakes(t, restarted)
	routePrivateWakes(t, restarted, "ACME")
	catchLandedEntries(t, restarted)
	met := metrics.New()
	restarted.owedWakes = newOwedWakesCounter(met)
	rig.deps.handoff = restarted
	entry := fmt.Sprintf(`{"session_id":%q,"legion_project":"acme","issue":"ACME-1","role":"implementer","role_token":%q,`+
		`"title":"A stopped follower","harness":"omp","started_at":"2026-12-01T00:00:00Z"}`, follower, "legion-acme-acme-1-implementer")
	rec := httptest.NewRecorder()
	rig.mux.ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodPut, "/v1/legion/agents/sessions/"+follower, strings.NewReader(entry)))
	if rec.Code != http.StatusOK {
		t.Fatalf("mirror write answered %d: %s", rec.Code, rec.Body)
	}
	settleLandedEntries(t, restarted)
	requirePrivateWakeAlone(t, "the wake after restart and mirror write", followedCopiesOn(t, admin, follower, topic),
		followedRaised(follower, topic), owedPrivateLane)
	if count := owedWakesOf(t, restarted, wakeReport{Session: follower}); count != 0 {
		t.Errorf("after publishing, %d owed records remain", count)
	}
	if stats := registryBody(t, met); !strings.Contains(stats, `envoy_listener_owed_wakes_total{outcome="published"} 1`+"\n") {
		t.Errorf("published outcome did not count one wake: %s", stats)
	}
}

func TestAHeldWakeSurvivesDeliveryTwentyAndIsPublishedOnce(t *testing.T) {
	t.Parallel()
	rig := newWakeCopiesRig(t)
	h := rig.deps.handoff
	routePrivateWakes(t, h, "ACME")
	_, lost := watchOwedWakes(t, h)
	const follower, topic = "ses_held_past_twenty", "notifications.team.held-past-twenty"
	putStoppedFollower(t, rig.harness, follower, topic)
	client := rig.harness.client
	if err := client.JS().DeleteKeyValue(bus.OwedWakeBucket); err != nil {
		t.Fatal(err)
	}
	acks := watchAcks(t, rig.url)
	cfg := rig.cfg()
	clk := handoffClock(t, h)
	cfg.clock = clk
	met := metrics.New()
	cfg.wakeHolds.registerMetrics(met, clk)
	progressed := make(chan *natsgo.MsgMetadata, 1)
	handler := jetStreamDeliveryHandler(cfg)
	run := startEnvelopeDeliveryThrough(t, rig.harness, func(msg *natsgo.Msg) {
		meta, err := msg.Metadata()
		if err != nil {
			t.Error(err)
			return
		}
		if meta.NumDelivered < 20 {
			if err := msg.Nak(); err != nil {
				t.Error(err)
			}
			return
		}
		clk.Set(meta.Timestamp.Add(5 * time.Minute))
		handler(msg)
		if meta.NumDelivered == 21 {
			progressed <- meta
		}
	}, follower, listenerTestEnvelope(topic, "held-past-twenty"))
	// Ask for another delivery after the listener has made its decision at twenty. The broker
	// still enforces the durable's own delivery limit.
	last := acks.answer(t, run.consumer, run.seq, 20)
	if !last.waited(listenerConsumerAckWait()) {
		t.Fatalf("delivery 20 answered %s, want a NAK delayed by one acknowledgement deadline", last)
	}
	acks.redeliverNow(t, last)
	if !testwait.Holds(5*time.Second, testwait.Poll, func() bool { return len(progressed) != 0 }) {
		t.Fatal("the durable never delivered the held wake a 21st time")
	}
	count := fmt.Sprintf("envoy_listener_held_wakes_past_last_attempt{durable=%q} 1\n", run.consumer)
	age := fmt.Sprintf("envoy_listener_oldest_held_wake_past_last_attempt_age_seconds{durable=%q} 300\n", run.consumer)
	if samples := registryBody(t, met); !strings.Contains(samples, count) || !strings.Contains(samples, age) {
		t.Errorf("metrics on delivery 21: got %q, want %q and %q", samples, count, age)
	}
	if copies := followedCopiesOn(t, client, follower, topic); len(copies) != 0 {
		t.Fatalf("stored %v before the bucket recovered, want no copies", copies)
	}
	if got := lost("lost_unrecorded"); got != 0 {
		t.Fatalf("counted %d unrecorded losses before the bucket recovered", got)
	}
	if _, err := owedwakes.Open(testwait.Context(t), client.Conn, 1, 73*time.Hour, slog.Default()); err != nil {
		t.Fatal(err)
	}
	late := acks.answer(t, run.consumer, run.seq, 21)
	if !late.waited(2 * listenerConsumerAckWait()) {
		t.Fatalf("delivery 21 answered %s, want a NAK delayed by two acknowledgement deadlines", late)
	}
	acks.redeliverNow(t, late)
	if answer := acks.answer(t, run.consumer, run.seq, 22); !answer.acknowledged() {
		t.Fatalf("delivery 22 after the bucket recovered: %s, want an acknowledgement", answer)
	}
	rig.agentOf(t, follower, "acme")
	settleLandedSession(t, h, follower)
	requirePrivateWakeAlone(t, "the held wake after recovery", followedCopiesOn(t, client, follower, topic),
		followedRaised(follower, topic), owedPrivateLane)
}

func TestAnExpiredHeldWakeIsAcknowledgedAndCountedLost(t *testing.T) {
	t.Parallel()
	rig := newWakeCopiesRig(t)
	h := rig.deps.handoff
	routePrivateWakes(t, h, "ACME")
	_, lost := watchOwedWakes(t, h)
	const follower, topic = "ses_held_expired", "notifications.team.held-expired"
	putStoppedFollower(t, rig.harness, follower, topic)
	if err := rig.harness.client.JS().DeleteKeyValue(bus.OwedWakeBucket); err != nil {
		t.Fatal(err)
	}
	cfg := rig.cfg()
	clk := handoffClock(t, h)
	cfg.clock = clk
	acks := watchAcks(t, rig.url)
	handler := jetStreamDeliveryHandler(cfg)
	run := startEnvelopeDeliveryThrough(t, rig.harness, func(msg *natsgo.Msg) {
		meta, err := msg.Metadata()
		if err != nil {
			t.Error(err)
			return
		}
		if meta.NumDelivered < 20 {
			if err := msg.Nak(); err != nil {
				t.Error(err)
			}
			return
		}
		if meta.NumDelivered != 20 {
			return
		}
		clk.Set(meta.Timestamp.Add(72*time.Hour - listenerConsumerAckWait()))
		handler(msg)
	}, follower, listenerTestEnvelope(topic, "held-expired"))
	if got := acks.answer(t, run.consumer, run.seq, 20); !got.acknowledged() {
		t.Fatalf("the expired source answered %s, want an acknowledgement", got)
	}
	if got := lost("lost_expired_unstored"); got != 1 {
		t.Errorf("counted %d expired unstored wakes, want 1", got)
	}
	if got := lost("lost_unrecorded"); got != 0 {
		t.Errorf("counted %d unrecorded wakes, want 0", got)
	}
}

func TestAHostStartsWithoutRequestingTheOwedWakeBucket(t *testing.T) {
	t.Parallel()
	const machine, follower, topic = "owed-host", "ses_owed_host", "notifications.team.owed-host"
	server, admin, uri := owedGrantBus(t, natsgrant.Host(machine), "-DV")
	acks := watchAcks(t, admin.Conn.ConnectedUrl())
	writeStoppedWakeFollower(t, admin, follower, []string{topic})
	const request = "PUB $JS.API.STREAM.INFO.KV_envoy_owed_wakes "
	control := testnats.Connect(t, uri)
	if err := control.Publish("$JS.API.STREAM.INFO.KV_envoy_owed_wakes", nil); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the NATS trace to see the host user's forbidden control request", func() bool {
		return strings.Count(server.Log(), request) > 0
	})
	baseline := strings.Count(server.Log(), request)
	binary := cmdtest.Build(t, "envoy-listener")
	started := time.Now()
	host := startListenerProcessAsIs(t, binary, uri, machine, "ENVOY_LISTENER_ROLE=host")
	host.waitHealthy(t)
	if elapsed := time.Since(started); elapsed >= 2*time.Second {
		t.Errorf("host took %s to start, want less than 2s", elapsed)
	} else {
		t.Logf("host started in %s", elapsed)
	}
	ack, err := admin.PublishAckWithin(testwait.Context(t), listenerTestEnvelope(topic, "owed-host"))
	if err != nil {
		t.Fatal(err)
	}
	if answer := acks.answer(t, bus.ListenerDurable(machine), ack.Sequence, 1); !answer.acknowledged() {
		t.Fatalf("host did not acknowledge its shared-only wake: %s", answer)
	}
	requireSharedWakeAlone(t, "unresolved follower on the host", followedCopiesOn(t, admin, follower, topic))
	if count := strings.Count(server.Log(), request) - baseline; count != 0 {
		t.Fatalf("host made %d owed bucket read requests; want none", count)
	}
}

func TestAListenerWithoutTheOwedBucketGrantRefusesStartup(t *testing.T) {
	t.Parallel()
	const machine = "owed-refused"
	grant := natsgrant.Listener(machine)
	grant.Publish = slices.DeleteFunc(grant.Publish, func(subject string) bool { return strings.Contains(subject, "envoy_owed_wakes") })
	_, _, uri := owedGrantBus(t, grant)
	binary := cmdtest.Build(t, "envoy-listener")
	listener := startListenerProcessAsIs(t, binary, uri, machine)
	testwait.Eventually(t, "the listener to refuse or serve", func() bool {
		select {
		case <-listener.Exited:
			return true
		default:
			return listener.Output.Lines("envoy-listener /v1 open") != ""
		}
	})
	select {
	case <-listener.Exited:
	default:
		t.Fatal("listener served /v1 without access to the owed bucket")
	}
	if output := listener.Output.Lines("wake publisher refuses the start"); !strings.Contains(output, "envoy_owed_wakes") {
		t.Errorf("refusal does not name the owed bucket: %s", output)
	}
	if status := listener.Cmd.ProcessState.ExitCode(); status != 1 {
		t.Errorf("listener exited with status %d, want 1", status)
	}
}

func TestAnUnstoredWakeHoldsItsSourceUntilItIsOwed(t *testing.T) {
	t.Parallel()
	binary := listenertest.Binary(t, listenertest.Build{X: []string{"main.consumerAckWaitBuild=3s"}})
	for _, kind := range []string{wakeKindFollowed, wakeKindAgent} {
		for _, ending := range []string{"bucket_back", "restart"} {
			t.Run(kind+"/"+ending, func(t *testing.T) {
				t.Parallel()
				const machine, target = "owed-held", "ses_owed_held"
				ctx := testwait.Context(t)
				_, admin, uri := owedGrantBus(t, natsgrant.Listener(machine))
				topic := contracts.LegacyAgentSubject(target)
				if kind == wakeKindFollowed {
					topic = "notifications.team.owed-held"
					writeStoppedWakeFollower(t, admin, target, []string{topic})
				}
				env := []string{"ENVOY_PRIVATE_WAKE_PROJECTS=ACME", "ENVOY_UNPLACEABLE_RETRY_WINDOW=1s"}
				listener := startListenerProcessAsIs(t, binary, uri, machine, env...)
				listener.waitHealthy(t)
				if err := admin.JS().DeleteKeyValue(bus.OwedWakeBucket); err != nil {
					t.Fatal(err)
				}
				durable := bus.ListenerDurable(machine)
				acks := watchAcks(t, admin.Conn.ConnectedUrl())
				advisories, err := admin.Conn.SubscribeSync(natsserver.JSAdvisoryConsumerMaxDeliveryExceedPre + "." + bus.Stream + "." + durable)
				if err != nil {
					t.Fatal(err)
				}
				if err := admin.Conn.FlushWithContext(ctx); err != nil {
					t.Fatal(err)
				}
				ack, err := admin.PublishAckWithin(ctx, listenerTestEnvelope(topic, "owed-held"))
				if err != nil {
					t.Fatal(err)
				}
				const held = uint64(16)
				for delivery := uint64(1); delivery < held; delivery++ {
					answer := acks.answer(t, durable, ack.Sequence, delivery)
					if answer.answer != "-NAK" {
						t.Fatalf("delivery %d: got %s, want NAK", delivery, answer)
					}
					acks.redeliverNow(t, answer)
				}
				// Four progress answers a second apart outlast the durable's three-second ack wait.
				testwait.Until(t, fmt.Sprintf("delivery %d to be held past the durable's ack wait", held), func() (string, bool) {
					progress := 0
					for _, answer := range acks.of(durable, ack.Sequence) {
						switch {
						case answer.delivered > held:
							t.Fatalf("the server redelivered the held message as delivery %d: %s", answer.delivered, answer)
						case answer.delivered == held && answer.answer != string(natsserver.AckProgress):
							t.Fatalf("the listener settled held delivery %d: %s", held, answer)
						case answer.delivered == held:
							progress++
						}
					}
					return fmt.Sprintf("%d progress answers", progress), progress >= 4
				})
				if lines := listener.Output.Lines(heldWakeLine); !strings.Contains(lines, fmt.Sprintf(`"delivered":%d`, held)) {
					t.Fatalf("the listener did not log %q for delivery %d:\n%s", heldWakeLine, held, listener.Output.String())
				}
				settled := held
				if ending == "restart" {
					listener.Terminate(t)
					listener.WaitExit(t, "SIGTERM")
					listener = startListenerProcessAsIs(t, binary, uri, machine, env...)
					listener.waitHealthy(t)
					settled++
				} else if _, err := owedwakes.Open(ctx, admin.Conn, 1, 73*time.Hour, slog.Default()); err != nil {
					t.Fatal(err)
				}
				if answer := acks.answer(t, durable, ack.Sequence, settled); !answer.acknowledged() {
					t.Fatalf("delivery %d was answered %s, want its acknowledgement once its wake could be owed", settled, answer)
				}
				reportTopic := ""
				if kind == wakeKindFollowed {
					reportTopic = topic
				}
				records, err := owedwakes.Open(ctx, admin.Conn, 1, 73*time.Hour, slog.Default())
				if err != nil {
					t.Fatal(err)
				}
				key := owedWakeKey(wakeReport{Kind: kind, Session: target, Topic: reportTopic})
				if _, revision, err := records.Get(ctx, key); err != nil || revision == 0 {
					t.Fatalf("the acknowledged source left no owed record under %s: revision %d, error %v", key, revision, err)
				}
				status, body := callListener(t, listener.port, http.MethodGet, "/metrics", "")
				if status != http.StatusOK || counterValue(t, body, wakesLostMetric+`{reason="lost_unrecorded"}`) != 0 {
					t.Fatalf("wanted no wake counted lost, got HTTP %d: %s", status, body)
				}
				if n, _, err := advisories.Pending(); err != nil || n != 0 {
					t.Fatalf("the broker sent %d max-deliveries advisories (error %v), want none", n, err)
				}
				entry, err := json.Marshal(legionagents.Entry{
					SessionID: target, LegionProject: dualProjectA, Issue: "ACME-3", Role: "implementer",
					RoleToken: legionclaim.RoleToken(dualProjectA, "ACME-3", "implementer"), Title: "Legion implementer · ACME-3", Harness: "omp",
					StartedAt: "2026-12-01T00:00:00Z",
				})
				if err != nil {
					t.Fatal(err)
				}
				if status, body := callListener(t, listener.port, http.MethodPut, "/v1/legion/agents/sessions/"+target, string(entry)); status != http.StatusOK {
					t.Fatalf("record %s in the Legion agent registry: %d %s", target, status, body)
				}
				testwait.Until(t, "the owed wake's copy on "+owedPrivateLane, func() (map[string][]wakeCopy, bool) {
					copies := storedWakeCopies(t, admin, kind, target)
					return copies, len(copies[owedPrivateLane]) == 1
				})
				if copies := storedWakeCopies(t, admin, kind, target); len(copies) != 1 {
					t.Fatalf("the held source's wake was stored as %v, want its private copy alone", copies)
				}
				t.Logf("%d NAKs, delivery %d held past the ack wait, delivery %d acknowledged with its wake owed; no advisory, no loss, then one private copy",
					held-1, held, settled)
			})
		}
	}
}

func TestAWakePublisherRefusesAStreamWithAShortDuplicateWindow(t *testing.T) {
	t.Parallel()
	const age = 72 * time.Hour
	for _, window := range []time.Duration{2 * time.Second, age} {
		t.Run(window.String(), func(t *testing.T) {
			t.Parallel()
			const machine = "owed-duplicate-window"
			_, admin, uri := owedGrantBus(t, natsgrant.Listener(machine))
			js := admin.JS()
			info, err := js.StreamInfo(bus.Stream)
			if err != nil {
				t.Fatal(err)
			}
			cfg := info.Config
			cfg.Metadata["dispatch.stream-generation"] = "1000000"
			cfg.MaxAge, cfg.Duplicates = age, window
			testnats.UpdateStream(t, js, cfg)
			listener := startListenerProcessAsIs(t, cmdtest.Build(t, "envoy-listener"), uri, machine)
			testwait.Eventually(t, "the listener to refuse or serve", func() bool {
				select {
				case <-listener.Exited:
					return true
				default:
					return listener.Output.Lines("envoy-listener /v1 open") != ""
				}
			})
			info, err = js.StreamInfo(bus.Stream)
			if err != nil || info.Config.Duplicates != window || info.Config.MaxAge != age {
				t.Fatalf("the test stream did not keep age %s and duplicate window %s: %v, error %v", age, window, info, err)
			}
			if window == age {
				listener.waitHealthy(t)
				return
			}
			select {
			case <-listener.Exited:
				if output := listener.Output.Lines("wake publisher refuses the start"); listener.Cmd.ProcessState.ExitCode() != 1 ||
					!strings.Contains(output, bus.Stream) || !strings.Contains(output, "duplicate window") {
					t.Fatalf("listener did not name the unsafe duplicate window: %s", listener.Output.String())
				}
			default:
				t.Fatalf("listener served with a duplicate window of %s under maximum age %s", window, age)
			}
		})
	}
}
