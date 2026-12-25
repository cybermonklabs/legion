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

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/legionclaim"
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
	if err := known.RecordWithin(ctx, session.KnownSession{SessionID: target, Title: "a stopped session"}, nil); err != nil {
		t.Fatalf("record %s as a known session: %v", target, err)
	}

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
