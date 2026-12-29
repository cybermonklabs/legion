package main

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dedupe"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

func TestWakeReportsRespectAProjectPublishDeny(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		host bool
	}{
		{"host-suppresses-role-report", true},
		{"both-copies-control-redelivers", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			client := deniedGrantClientOwnedWith(t, nil, nil,
				"notifications.legion.*.wake", "private.*.notifications.legion.*.wake")
			met := metrics.New()
			var store wakeStore
			if row.host {
				store.hostDropped = met.NewCounter("test_host_wakes_dropped", "Host reports not stored")
			}
			if !row.host {
				const target = "ses_host_wake_target"
				const durable = "host-wake-proof"
				subject := contracts.LegacyAgentSubject(target)
				sub, err := client.JS().PullSubscribe(subject, durable, natsgo.BindStream(bus.Stream), natsgo.ManualAck(), natsgo.AckWait(time.Minute))
				if err != nil {
					t.Fatal(err)
				}
				item := listenerTestEnvelope(subject, "host-wake-original")
				if _, err := client.PublishStoredAck(ctx, subject, item, item.DedupeKey); err != nil {
					t.Fatal(err)
				}
				read := legionEntryRead{made: true, entry: &legionagents.Entry{LegionProject: "acme"}}
				const delay = time.Millisecond
				cfg := listenerDeliveryHandlerConfig{
					client: client, logger: logging.NewWithWriter("test", &lockedBuffer{}),
					deferredUnplaceable:    newUnplaceableDeferrals(delay),
					unplaceableRetryWindow: delay, attemptCache: dedupe.New[bus.MsgKey](time.Minute),
					messagesDelivered: met.NewCounter("test_delivered", "Delivery outcomes"),
					messagesNAKed:     met.NewCounter("test_naked", "Messages given back"),
				}
				take := func() (*natsgo.Msg, *natsgo.MsgMetadata) {
					t.Helper()
					msgs, err := sub.Fetch(1, natsgo.Context(ctx))
					if err != nil || len(msgs) != 1 {
						t.Fatalf("pull original message: got %d, error %v", len(msgs), err)
					}
					metadata, err := msgs[0].Metadata()
					if err != nil {
						t.Fatal(err)
					}
					return msgs[0], metadata
				}
				msg, first := take()
				reportNoRecordWake(cfg, deliveryMessage{mode: durableDelivery, msg: msg, metadata: first}, item, target, read)
				repeated, second := take()
				if second.NumDelivered != 2 || second.Sequence.Stream != first.Sequence.Stream {
					t.Fatalf("control's next delivery = %+v, want redelivery of stream sequence %d", second, first.Sequence.Stream)
				}
				reportNoRecordWake(cfg, deliveryMessage{mode: durableDelivery, msg: repeated, metadata: second}, item, target, read)
				if copies := storedWakeCopies(t, client, wakeKindAgent, target); len(copies) != 1 || len(copies[bus.LegionWakeTopic]) != 1 {
					t.Fatalf("wakes = %v, want one shared copy", copies)
				}
			}

			const role = "legion-acme-acme-1-reviewer"
			logs := &lockedBuffer{}
			reporter := newWakeReporter(ctx, client)
			reporter.store = store
			reportRoleWake(&listenerDeps{wakes: reporter}, logging.NewWithWriter("test", logs), role, false)
			if row.host {
				body := registryBody(t, met)
				if !slices.Contains(strings.Split(body, "\n"), `test_host_wakes_dropped{kind="role_message"} 1`) {
					t.Error("missing counted host drop for the role report")
				}
				if copies := storedWakeCopies(t, client, wakeKindRole, role); len(copies) != 0 {
					t.Fatalf("host stored role wakes: %v", copies)
				}
				return
			}
			testwait.Eventually(t, "the route reports the wake outcome under the same policy", func() bool {
				return logRecords(logs.String(), "legion wake report not published", func(row map[string]any) bool {
					return row["level"] == "WARN" && row["role"] == role
				}) == 1
			})
			if copies := storedWakeCopies(t, client, wakeKindRole, role); len(copies) != 1 || len(copies[bus.LegionWakeTopic]) != 1 {
				t.Fatalf("route wakes = %v, want one shared copy", copies)
			}
		})
	}
}

func TestHostWakeStartupSuppressesProjectReports(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                      string
		host, private, unresolved bool
	}{
		{name: "host_private", host: true, private: true},
		{name: "host_public", host: true},
		{name: "host_unresolved", host: true, unresolved: true},
		{name: "non_host_public"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			permissions := natsgrant.Permissions{Publish: []string{">"}, Subscribe: []string{">"}}
			if row.private {
				permissions.PublishDeny = append(
					[]string{"notifications.legion.*.wake", "private.*.notifications.legion.*.wake"},
					natsgrant.PrivateProjectsRead()...)
			}
			_, uri := testnats.StartConfig(t, fmt.Sprintf(`jetstream {}
authorization { users: [
  { user: provisioner, password: provisioner },
  { user: listener, password: listener, permissions: %s }
] }`, grantPermissions(permissions)), []string{"-js"}, false)
			writerURI, listenerURI := asUser(t, uri, "provisioner"), asListenerUser(t, uri)
			bustest.ProvisionURL(t, writerURI, 1)
			client, err := bus.ConnectOwningStream([]string{writerURI}, bus.WithName("host-wake-observer"), bus.WithReplicas(1), bus.WithEnvironment(testnats.SeedOnly("")))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(client.Close)
			if row.private {
				bucket := createSyncedBucket(t, client.JS())
				if _, err := bucket.Put("INFRA", []byte("private")); err != nil {
					t.Fatal(err)
				}
				if _, err := bucket.Get("INFRA"); err != nil {
					t.Fatalf("the provisioner could not read the seeded private project: %v", err)
				}
				reader, err := bus.Connect([]string{listenerURI}, bus.WithEnvironment(testnats.SeedOnly("")))
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(reader.Close)
				if _, err := bus.OpenKeyValue(t.Context(), reader.Conn, reader.JS(), bus.PrivateProjectsBucket); !errors.Is(err, bus.ErrPublishDenied) {
					t.Fatalf("the listener's listing read = %v; want a broker permission refusal", err)
				}
			}
			agents, err := legionagents.Open(t.Context(), client.Conn, legionagents.WithReplicas(1))
			if err != nil {
				t.Fatal(err)
			}
			const target = "ses_host_wake_startup"
			if !row.unresolved {
				putLegionAgent(t, agents, legionAgentEntry(target, "INFRA-204", "implementer"))
			}

			acks := watchAcks(t, writerURI)
			const machine = "host-wake-startup"
			env := []string{"ENVOY_UNPLACEABLE_RETRY_WINDOW=100ms"}
			if row.host {
				env = append(env, "ENVOY_LISTENER_ROLE=host")
			}
			listener := startListenerProcessAsIs(t, aloneListenerBinary(t), listenerURI, machine, env...)
			t.Cleanup(func() {
				if t.Failed() {
					t.Log(listener.Output.String())
				}
			})
			listener.waitHealthy(t)
			rig := processRig{publisher: client}
			_, seq := rig.store(t, target)
			durable := bus.ListenerDurable(machine)
			if first := acks.answer(t, durable, seq, 1); !first.waited(100 * time.Millisecond) {
				t.Fatalf("initial missing-session wait: %s", first)
			}
			second := acks.answer(t, durable, seq, 2)
			copies := storedWakeCopies(t, client, wakeKindAgent, target)
			want := 2
			if row.host {
				want = 0
			}
			if row.host && len(copies) != 0 || !row.host && (len(copies) != 2 || len(copies[bus.LegionWakeTopic]) != 1 || len(copies[contracts.LegionWakeSubject("infra")]) != 1) {
				t.Fatalf("wake copies = %v, want %d; ack outcome %s", copies, want, second)
			}
			if !second.acknowledged() {
				t.Fatalf("host listener did not acknowledge the original: %s", second)
			}
			testwait.Eventually(t, "JetStream settles the original without a wake retry", func() bool {
				info, err := client.JS().ConsumerInfo(bus.Stream, durable)
				return err == nil && info.AckFloor.Stream >= seq && info.NumAckPending == 0
			})
			if row.host {
				status, body := callListener(t, listener.port, http.MethodGet, "/metrics", "")
				if status != http.StatusOK || !slices.ContainsFunc(strings.Split(body, "\n"), func(line string) bool {
					return strings.HasPrefix(line, "envoy_listener_host_wakes_dropped_total{") &&
						strings.Contains(line, `kind="agent_message"`) && strings.HasSuffix(line, "} 1")
				}) {
					t.Fatalf("host listener did not count the dropped wake; metrics status %d", status)
				}
			}
			const role = "legion-infra-infra-205-reviewer"
			status, body := callListener(t, listener.port, http.MethodPost, "/v1/messages/publish",
				`{"topic":"notifications.role.`+role+`","message":"wake the unheld role"}`)
			if status != http.StatusNotFound {
				t.Fatalf("publish to unheld role returned %d: %s", status, body)
			}
			if row.host {
				status, body := callListener(t, listener.port, http.MethodGet, "/metrics", "")
				if status != http.StatusOK || !slices.Contains(strings.Split(body, "\n"), `envoy_listener_host_wakes_dropped_total{kind="role_message"} 1`) {
					t.Fatalf("the role route did not count the host drop, metrics status %d", status)
				}
				if copies := storedWakeCopies(t, client, wakeKindRole, role); len(copies) != 0 {
					t.Fatalf("the role route stored host wakes: %v", copies)
				}
			} else {
				testwait.Eventually(t, "the non-host role route retains both wake copies", func() bool {
					copies := storedWakeCopies(t, client, wakeKindRole, role)
					return len(copies) == 2 && len(copies[bus.LegionWakeTopic]) == 1 &&
						len(copies[contracts.LegionWakeSubject("infra")]) == 1
				})
			}
			if row.host {
				const direct = "ses_host_wake_direct"
				status, body := callListener(t, listener.port, http.MethodPost, "/v1/messages/send",
					`{"target_session":"`+direct+`","message":"wake the missing agent"}`)
				if status != http.StatusNotFound {
					t.Fatalf("send to the missing agent returned %d: %s", status, body)
				}
				status, body = callListener(t, listener.port, http.MethodGet, "/metrics", "")
				if status != http.StatusOK || !slices.Contains(strings.Split(body, "\n"), `envoy_listener_host_wakes_dropped_total{kind="agent_message"} 2`) {
					t.Fatalf("the send route did not count the second agent drop, metrics status %d", status)
				}
				if copies := storedWakeCopies(t, client, wakeKindAgent, direct); len(copies) != 0 {
					t.Fatalf("the send route stored host wakes: %v", copies)
				}
			}
			testwait.Eventually(t, "the listener stores readiness on the shared subject", func() bool {
				copies := storedWakeCopies(t, client, wakeKindReady, "")
				return len(copies) == 1 && len(copies[bus.LegionWakeTopic]) == 1
			})
		})
	}
}

func TestHostWakeSweepAndFollowedReportsSettleWithoutStoring(t *testing.T) {
	t.Parallel()
	rig := newWakeCopiesRig(t)
	cfg := rig.cfg()
	met := metrics.New()
	cfg.wakeStore.hostDropped = met.NewCounter("test_host_wakes_dropped", "Host reports not stored")
	cfg.wakesWithoutProject = newWakesWithoutProjectCounter(met)

	role := rig.role(wakeRowProject)
	keepWakingCopy(t, cfg, role)
	raiseKeptRoleWake(testwait.Context(t), cfg, role, []keptLaneWait{{lane: keptLane{role: role}, from: 1}})
	if copies := storedWakeCopies(t, rig.harness.client, wakeKindRole, role); len(copies) != 0 {
		t.Fatalf("host sweep stored role wakes: %v", copies)
	}

	const follower = "ses_host_wake_followed"
	const topic = "notifications.team.host-wake-followed"
	putWakeFollower(t, rig.harness, follower, topic, true)
	fake := clocktest.New(cfg.now().Truncate(followedWakeInterval).Add(time.Minute))
	cfg.clock, cfg.now = fake, fake.Now
	item := listenerTestEnvelope(topic, "host-followed-original")
	message := deliveryMessage{metadata: &natsgo.MsgMetadata{NumDelivered: 1}}
	for range 2 {
		if reportFollowedWakes(cfg, message, item, nil) {
			t.Fatal("a suppressed followed wake requested redelivery")
		}
	}
	if copies := storedWakeCopies(t, rig.harness.client, wakeKindFollowed, follower); len(copies) != 0 {
		t.Fatalf("host follower stored wakes: %v", copies)
	}
	body := registryBody(t, met)
	for _, kind := range []string{"role_message", "followed_topic"} {
		if !slices.Contains(strings.Split(body, "\n"), `test_host_wakes_dropped{kind="`+kind+`"} 1`) {
			t.Errorf("expected one counted host drop for %s", kind)
		}
	}
	if got, shown := noProjectCounts(t, met)[[2]string{wakeKindFollowed, "no_entry"}]; !shown || got != 0 {
		t.Fatalf("the host follower looked up a missing project entry for a report it must drop: metric %d (shown: %t), want 0", got, shown)
	}
}

func TestAHostListenerStoresNoWakeFromAnyProducer(t *testing.T) {
	t.Parallel()
	rig := newWakeCopiesRig(t)
	met := metrics.New()
	host := wakeStore{hostDropped: met.NewCounter("test_host_wakes_dropped", "Host reports not stored")}
	rig.deps.wakes.store = host
	rig.deps.delivery.wakeStore = host
	kinds := []string{wakeKindRole, wakeKindAgent, wakeKindFollowed}
	drops := func() map[string]int64 {
		body := registryBody(t, met)
		counted := make(map[string]int64, len(kinds))
		for _, kind := range kinds {
			counted[kind] = max(counterValue(t, body, fmt.Sprintf("test_host_wakes_dropped{kind=%q}", kind)), 0)
		}
		return counted
	}
	for _, producer := range wakeProducers() {
		t.Run(producer.site, func(t *testing.T) {
			before := drops()
			raised := producer.raise(t, rig, wakeRowProject)
			after := testwait.Until(t, "the host listener to count the dropped "+raised.kind+" wake of "+raised.name, func() (map[string]int64, bool) {
				counted := drops()
				return counted, counted[raised.kind] > before[raised.kind]
			})
			for _, kind := range kinds {
				want := before[kind]
				if kind == raised.kind {
					want++
				}
				if after[kind] != want {
					t.Fatalf("%s: host drops of %s = %d, want %d (before the producer: %v, after: %v)", producer.site, kind, after[kind], want, before, after)
				}
			}
			if copies := storedWakeCopies(t, rig.harness.client, raised.kind, raised.name); len(copies) != 0 {
				t.Fatalf("%s: the host listener stored wakes %v, want none", producer.site, copies)
			}
			if producer.durableAgent && !slices.ContainsFunc(deliveryRecords(t, rig.harness.logs.String(), "host listener dropped the agent wake"), func(r deliveryRecord) bool {
				return r.SessionID == raised.name && r.DeliveryStatus == "wake_dropped_by_host"
			}) {
				t.Fatalf("%s: the durable logged no wake_dropped_by_host outcome for %s", producer.site, raised.name)
			}
		})
	}
}
