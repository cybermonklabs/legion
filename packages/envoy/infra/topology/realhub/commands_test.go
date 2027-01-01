//go:build natslive

package realhub_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

func TestTopologyCommandsOnARealHub(t *testing.T) {
	t.Parallel()
	bin := binaries{
		server:  bazelBinary(t, "nats-server", *serverPath),
		infra:   bazelBinary(t, "envoy-infra", *infraPath),
		callout: bazelBinary(t, "calloutd", *calloutPath),
	}
	version := runCommand(t, bin.server, []string{"--version"}, cleanEnvironment(), nil)
	version.want(t, 0, "nats-server: v2.15.4")
	for _, cut := range []struct {
		name         string
		operatorMade bool
	}{
		{"step_10_operator_made_topology_updates_and_a_listener_cannot", true},
		{"control_10_without_operator_made_a_listener_updates", false},
	} {
		t.Run(cut.name, func(t *testing.T) {
			t.Parallel()
			stepOperatorMade(t, bin, cut.operatorMade)
		})
	}

	t.Run("steps_01_to_07", func(t *testing.T) {
		t.Parallel()
		h := newHub(t, bin, false)
		h.startCallout(t, false)
		for _, step := range []struct {
			name string
			run  func(*testing.T, *hub)
		}{
			{"step_01_apply_check_idempotent", stepApplyCheck},
			{"step_02_read_declared_settings", stepDeclaredSettings},
			{"step_03_repair_and_refuse_destructive_drift", stepDrift},
			{"step_05_refuse_serving_services", stepIsolation},
			{"step_06_bound_unlisted_admission", stepUnlisted},
			{"step_07_retry_transient_admission", stepAdmissionRecovers},
		} {
			if !t.Run(step.name, func(t *testing.T) { step.run(t, h) }) {
				t.Fatal("a shared-cluster step failed; its state cannot be used by the next step")
			}
		}
	})
	t.Run("seeded_steps_08_to_09", func(t *testing.T) {
		t.Parallel()
		h := newHub(t, bin, false)
		h.startCallout(t, false)
		if !t.Run("step_08_apply_and_check_as_seeded_user", func(t *testing.T) {
			h.initialApplyAs(t, user("topology"))
			h.topology(t, "check", user("topology")).wantBesideOwed(t, 0)
		}) {
			t.Fatal("seeded apply failed")
		}
		t.Run("step_09_refuse_other_stream_update", func(t *testing.T) {
			admin := h.open(t, user("admin"))
			const undeclared = "ENVOY_UNDECLARED"
			var stream nats.StreamInfo
			admin.api(t, jsAPI+"STREAM.CREATE."+undeclared, nats.StreamConfig{
				Name: undeclared, Subjects: []string{"envoy-undeclared.>"}, Storage: nats.FileStorage, Replicas: 3,
			}, &stream)
			stream.Config.MaxMsgs = 1
			h.open(t, service("topology")).refused(t, jsAPI+"STREAM.UPDATE."+undeclared, stream.Config)
		})
		t.Run("step_09_add_the_named_lanes_to_the_log_alone", func(t *testing.T) {
			admin := h.open(t, user("admin"))
			held := func() map[string]json.RawMessage {
				t.Helper()
				var answer struct {
					Config map[string]json.RawMessage `json:"config"`
				}
				admin.api(t, jsAPI+"STREAM.INFO."+bus.Stream, nil, &answer)
				return answer.Config
			}
			lanes := []string{"notifications.envoy.list.*", "notifications.envoy.notice.>"}
			run := func(word string) result {
				t.Helper()
				args := []string{"topology", word, "--set", "one", "--servers", strings.Join(h.urls, ","), "--seed-file", h.seeds["topology"]}
				return runCommand(t, h.bin.infra, args, append(cleanEnvironment(), "ENVOY_TOPOLOGY_ADD_LANES="+strings.Join(lanes, ",")), nil)
			}
			before := held()
			var own []string
			require.NoError(t, json.Unmarshal(before["subjects"], &own))
			run("check").wantBesideOwed(t, 1, "stream ENVOY_NOTIFICATIONS lacks the lane "+lanes[0], "stream ENVOY_NOTIFICATIONS lacks the lane "+lanes[1])
			run("apply").wantBesideOwed(t, 0, slices.Insert(heldLines(), 1, fmt.Sprintf("stream ENVOY_NOTIFICATIONS: set subjects from %q to %q", own, append(slices.Clone(own), lanes...)))...)
			after := held()
			require.NotEqual(t, before["subjects"], after["subjects"])
			delete(before, "subjects")
			delete(after, "subjects")
			require.Equal(t, before, after)
			run("apply").wantBesideOwed(t, 0, heldLines()...)
			run("check").wantBesideOwed(t, 0)
		})
	})
	t.Run("step_10_one_apply_makes_an_empty_hub", func(t *testing.T) {
		t.Parallel()
		h := newEmptyHub(t, bin, natsgrant.Topology(), false)
		h.startCallout(t, false)
		env := append(cleanEnvironment(), "ENVOY_TOPOLOGY_HOLD=off")
		apply := func(t *testing.T) result {
			t.Helper()
			return runCommand(t, h.bin.infra, []string{"topology", "apply", "--set", "one", "--servers", strings.Join(h.urls, ","), "--token-file", h.tokens["topology"]}, env, nil)
		}
		var want []string
		for _, store := range topology.Declared() {
			if store.Unresolved() || store.Name() == handledStream {
				continue
			}
			want = append(want, "made stream "+store.Name())
			for _, consumer := range store.Consumers {
				want = append(want, "made consumer "+consumer.Config.Durable+" on stream "+store.Name())
			}
		}
		first := apply(t)
		first.wantBesideOwed(t, 0, want...)
		require.Empty(t, first.stderr)
		h.settle(t)
		carried := slices.DeleteFunc(bus.StreamCarriedSubjects(), func(subject string) bool { return subject == bus.PrivateLegionWakeSubjects() })
		require.Subset(t, h.open(t, user("admin")).stream(t, topology.Stream).Config.Subjects, carried,
			"the stream captures less than every listener's messages but its keyed lane")
		h.takesAMessage(t)
		h.topology(t, "check", service("topology")).wantBesideOwed(t, 0)
		apply(t).wantBesideOwed(t, 0)
	})
	t.Run("step_12_apply_waits_while_a_peers_route_pool_registers_again", func(t *testing.T) {
		t.Parallel()
		const poolSize, hold, offline = 4, 15 * time.Second, "peer offline (status 400, error code 10005)"
		want := madeLines()
		afterRedelivery := slices.Index(want, "made stream KV_envoy_webhook_redelivery") + 1
		want = slices.Insert(want, afterRedelivery, "made stream "+handledStream)
		end, bounded := testwait.GiveUpAt(t)
		took := false
		for forcing := 1; !took; forcing++ {
			if bounded && !time.Now().Before(end) {
				t.Fatalf("no forcing took before the test's deadline; %d missed", forcing-1)
			}
			passed := t.Run(fmt.Sprintf("forcing_%d", forcing), func(t *testing.T) {
				h := newHub(t, bin, false)
				// apply names an absent ENVOY_NOTIFICATIONS as missing and exits 1; and with a member
				// stopped, apply's make of the held stream's consumer fails waiting for that member's copy.
				h.makeReserved(t)
				h.makeReservedConsumers(t)
				i := h.follower(t)
				h.reloadPoolSize(t, i, poolSize)
				continueAfter := h.stop(t, i)
				require.NotEqual(t, fmt.Sprintf("n%d", i+1), h.metaLeader(t, (i+1)%len(h.monitors)), "member n%d leads after its reload", i+1)
				var answered time.Time
				applied := h.topologyThrough(t, slices.Delete(slices.Clone(h.urls), i, i+1), func(line string) {
					if answered.IsZero() && strings.Contains(line, offline+"; applying again until") {
						answered = time.Now()
						continueAfter(hold)
					}
				}, "apply", user("topology"), "--webhook-intake")
				waited := time.Since(answered)
				if !strings.Contains(applied.stderr, "error code 10005)") {
					t.Logf("forcing %d missed: apply met no 10005 answer and exited %d, as when member n%d's STATSZ reaches the meta leader between the reset and the stop", forcing, applied.exit, i+1)
					applied.wantBesideOwed(t, 0, append(firstHeldLines(), want...)...)
					return
				}
				took = true
				applied.wantBesideOwed(t, 0, append(firstHeldLines(), want...)...)
				require.False(t, answered.IsZero(), "apply logged no wait on its peer-offline answer")
				require.GreaterOrEqual(t, waited, hold, "apply was taken %s after its first peer-offline answer, before member n%d continued", waited, i+1)
			})
			if !passed {
				return
			}
		}
	})

	for _, control := range []struct {
		name string
		run  func(*testing.T, binaries)
	}{
		{"control_01_no_topology_entry", controlNoTopology},
		{"control_05_admin_reads", controlAdminReads},
		{"control_05_direct_get", controlDirectGet},
		{"control_05_admin_delete", controlAdminDelete},
		{"control_08_seed_without_consumer_create", controlSeedWithoutCreate},
	} {
		t.Run(control.name, func(t *testing.T) {
			t.Parallel()
			control.run(t, bin)
		})
	}
}

func stepApplyCheck(t *testing.T, h *hub) {
	h.initialApply(t)
	h.topology(t, "check", service("topology")).wantBesideOwed(t, 0)
	h.topology(t, "apply", service("topology")).wantBesideOwed(t, 0, heldLines()...)
}

func stepDeclaredSettings(t *testing.T, h *hub) {
	durables := map[string][]string{}
	var ciEventsBytes int64
	for _, row := range topology.Declared() {
		for _, consumer := range row.Consumers {
			durables[row.Name()] = append(durables[row.Name()], consumer.Config.Durable)
		}
		if row.Name() == "ENVOY_CI_EVENTS" {
			ciEventsBytes = row.Config().MaxBytes
		}
	}
	require.Positive(t, ciEventsBytes, "the existing CI events stream declares a byte limit")
	pinned := map[string]func(*testing.T, nats.StreamConfig){
		"ENVOY_CI_EVENTS": func(t *testing.T, got nats.StreamConfig) {
			require.Equal(t, []string{"notifications.ci.>"}, got.Subjects, "subjects")
			require.Equal(t, nats.LimitsPolicy, got.Retention, "retention")
			require.Equal(t, nats.DiscardNew, got.Discard, "discard policy")
			require.Equal(t, 72*time.Hour, got.MaxAge, "age limit")
			require.Equal(t, 6*time.Hour, got.Duplicates, "duplicate window")
			require.Equal(t, ciEventsBytes, got.MaxBytes, "byte limit declared at the head")
		},
		"KV_envoy_merge_state": func(t *testing.T, got nats.StreamConfig) {
			require.Equal(t, []string{"$KV.envoy_merge_state.>"}, got.Subjects, "subjects")
			require.Equal(t, int64(1), got.MaxMsgsPerSubject, "history")
			require.Zero(t, got.MaxAge, "age limit")
			require.EqualValues(t, 67<<20, got.MaxBytes, "byte limit")
		},
		"KV_envoy_webhook_redelivery": func(t *testing.T, got nats.StreamConfig) {
			require.Equal(t, []string{"$KV.envoy_webhook_redelivery.>"}, got.Subjects, "subjects")
			require.Equal(t, int64(1), got.MaxMsgsPerSubject, "history")
			require.Equal(t, 72*time.Hour, got.MaxAge, "age")
			require.EqualValues(t, 115<<20, got.MaxBytes, "byte limit")
		},
		"KV_envoy_private_projects": func(t *testing.T, got nats.StreamConfig) {
			require.NotEmpty(t, got.Metadata[topology.StreamIDMetadataKey], "identity")
		},
		"KV_envoy_presence": func(t *testing.T, got nats.StreamConfig) {
			require.Equal(t, []string{"$KV.envoy_presence.>"}, got.Subjects, "subjects")
			require.Equal(t, int64(1), got.MaxMsgsPerSubject, "history")
			require.Equal(t, time.Hour, got.MaxAge, "age")
			require.False(t, got.AllowRollup, "rollup headers")
			require.Zero(t, got.SubjectDeleteMarkerTTL, "subject delete marker")
			require.EqualValues(t, 64<<20, got.MaxBytes, "byte limit")
		},
		"KV_envoy_session_records": func(t *testing.T, got nats.StreamConfig) {
			require.Equal(t, []string{"$KV.envoy_session_records.>"}, got.Subjects, "subjects")
			require.NotEmpty(t, got.Metadata[bus.StreamIDMetadataKey], "identity")
			require.Equal(t, int64(1), got.MaxMsgsPerSubject, "history")
			require.Equal(t, 72*time.Hour, got.MaxAge, "age")
			require.Equal(t, nats.DiscardNew, got.Discard, "discard policy")
			require.EqualValues(t, 64<<30, got.MaxBytes, "byte limit")
			require.EqualValues(t, 393_216, got.MaxMsgSize, "message size")
			require.True(t, got.DenyDelete, "deletes")
			require.False(t, got.AllowRollup, "rollup headers")
			require.False(t, got.AllowDirect, "direct reads")
			require.False(t, got.AllowMsgTTL, "message ages")
		},
		"KV_envoy_fanout": func(t *testing.T, got nats.StreamConfig) {
			require.Equal(t, int64(1), got.MaxMsgsPerSubject, "history")
			require.Equal(t, nats.DiscardNew, got.Discard, "discard policy")
			require.Zero(t, got.MaxAge, "age")
			require.False(t, got.AllowRollup, "rollup headers")
			require.True(t, got.AllowMsgTTL, "per-message ages")
			require.True(t, got.DenyDelete, "deny delete")
			require.False(t, got.DenyPurge, "deny purge")
		},
		"KV_envoy_fanout_liveness": func(t *testing.T, got nats.StreamConfig) {
			require.Equal(t, int64(1), got.MaxMsgsPerSubject, "history")
			require.Equal(t, 7*time.Second, got.MaxAge, "age")
		},

		intakeStream: func(t *testing.T, got nats.StreamConfig) {
			require.Equal(t, []string{"envoy.intake.deliveries.github.>", "envoy.intake.deliveries.slack.>", "envoy.intake.deliveries.fence"}, got.Subjects)
			require.Equal(t, nats.InterestPolicy, got.Retention)
			require.Equal(t, nats.DiscardNew, got.Discard)
			require.Zero(t, got.MaxAge)
			require.Equal(t, 2*time.Minute, got.Duplicates)
			require.EqualValues(t, topology.IntakeDeliveriesBytes, got.MaxBytes)
			require.EqualValues(t, 1_600_000, got.MaxMsgs)
			require.EqualValues(t, 1<<20, got.MaxMsgSize)
		},
		bodyStream: func(t *testing.T, got nats.StreamConfig) {
			require.Equal(t, []string{"$O.envoy_intake_bodies.C.>", "$O.envoy_intake_bodies.M.>"}, got.Subjects)
			require.Equal(t, nats.LimitsPolicy, got.Retention)
			require.Equal(t, nats.DiscardNew, got.Discard)
			require.True(t, got.AllowRollup)
			require.True(t, got.AllowDirect)
			require.Zero(t, got.MaxAge)
			require.EqualValues(t, topology.IntakeBodiesBytes, got.MaxBytes)
		},
		"ENVOY_CI_COPIES": func(t *testing.T, got nats.StreamConfig) {
			require.Equal(t, []string{"envoy.ci.copies.>"}, got.Subjects)
			require.Equal(t, nats.LimitsPolicy, got.Retention)
			require.Equal(t, nats.DiscardNew, got.Discard)
			require.Equal(t, nats.FileStorage, got.Storage)
			require.Equal(t, 12*time.Hour, got.MaxAge)
			require.Equal(t, 6*time.Hour, got.Duplicates)
			require.EqualValues(t, 243_000_000_000, got.MaxBytes)
			require.True(t, got.DenyDelete)
			require.False(t, got.AllowMsgTTL)
		},
		"ENVOY_CI_RECEIPTS": func(t *testing.T, got nats.StreamConfig) {
			require.Equal(t, []string{"envoy.ci.receipts.>"}, got.Subjects)
			require.Equal(t, nats.LimitsPolicy, got.Retention)
			require.Equal(t, nats.DiscardNew, got.Discard)
			require.Equal(t, nats.FileStorage, got.Storage)
			require.Equal(t, 72*time.Hour, got.MaxAge)
			require.Equal(t, 6*time.Hour, got.Duplicates)
			require.EqualValues(t, 627_000_000_000, got.MaxBytes)
			require.True(t, got.DenyDelete)
			require.False(t, got.AllowMsgTTL)
		},
	}
	onLog, onRows := []string{}, []string{}
	for slice := range 8 {
		onLog = append(onLog, fmt.Sprintf("fanout-log-%d", slice), fmt.Sprintf("fanout-oldlog-%d", slice))
		onRows = append(onRows, fmt.Sprintf("fanout-rows-%d", slice))
	}
	require.Equal(t, map[string][]string{
		topology.Stream:     onLog,
		"KV_envoy_fanout":   onRows,
		"ENVOY_MAILBOXES":   {topology.CatchupOldMailDurable},
		"ENVOY_CI_EVENTS":   {"clickhouse-ci"},
		"ENVOY_CI_COPIES":   {"dispatch-ci"},
		"ENVOY_CI_RECEIPTS": {"dispatch-ci-receipts"},
		intakeStream:        {githubDurable, slackDurable},
	}, durables, "the durables topology.Declared() names")

	reader := h.open(t, service("jsread"))
	admin := h.open(t, user("admin"))
	js, err := admin.conn.JetStream()
	require.NoError(t, err)
	require.NotContains(t, admin.streamNames(t), handledStream, "the streams the hub holds after an apply without --webhook-intake")
	for _, row := range topology.Declared() {
		if row.Reserved || row.Name() == handledStream {
			continue
		}
		t.Run(row.Name(), func(t *testing.T) {
			if row.Unresolved() {
				_, err := js.StreamInfo(row.Name())
				require.ErrorIs(t, err, nats.ErrStreamNotFound, "apply makes no store whose byte limit is owed")
				return
			}
			probe := admin
			switch row.Name() {
			case "KV_envoy_listener", topology.MeasureStream, "KV_legion_tasks", "KV_envoy_private_projects", "ENVOY_CI_EVENTS":
				probe = reader
			}
			got := probe.stream(t, row.Name())
			require.Equal(t, nats.FileStorage, got.Config.Storage, "storage")
			require.Equal(t, 3, got.Config.Replicas, "replicas")
			require.NotNil(t, got.Cluster)
			require.NotEmpty(t, got.Cluster.Leader)
			require.Len(t, got.Cluster.Replicas, 2)
			want := row.CreateConfig().StreamConfig
			wantBytes := want.MaxBytes
			if wantBytes <= 0 {
				wantBytes = -1
			}
			require.Equal(t, want.Subjects, got.Config.Subjects, "subjects")
			require.Equal(t, want.Retention, got.Config.Retention, "retention")
			require.Equal(t, want.Discard, got.Config.Discard, "discard policy")
			require.Equal(t, want.MaxAge, got.Config.MaxAge, "age")
			require.Equal(t, wantBytes, got.Config.MaxBytes, "byte limit")
			require.Equal(t, want.DenyDelete, got.Config.DenyDelete, "deny delete")
			require.Equal(t, want.DenyPurge, got.Config.DenyPurge, "deny purge")
			require.Equal(t, want.AllowMsgTTL, got.Config.AllowMsgTTL, "per-message TTLs")
			if pin, ok := pinned[row.Name()]; ok {
				pin(t, got.Config)
			}
			require.ElementsMatch(t, durables[row.Name()], probe.consumerNames(t, row.Name()), "the consumers the hub holds")
		})
	}
	var consumer nats.ConsumerInfo
	reader.api(t, jsAPI+"CONSUMER.INFO.ENVOY_CI_EVENTS.clickhouse-ci", nil, &consumer)
	require.Equal(t, "clickhouse-ci", consumer.Config.Durable, "durable name")
	require.Empty(t, consumer.Config.DeliverSubject, "deliver subject of a pull consumer")
	require.Equal(t, nats.AckExplicitPolicy, consumer.Config.AckPolicy, "acknowledgement policy")
	require.Equal(t, nats.DeliverAllPolicy, consumer.Config.DeliverPolicy, "deliver policy")
	require.Equal(t, nats.ReplayInstantPolicy, consumer.Config.ReplayPolicy, "replay policy")
	filters := consumer.Config.FilterSubjects
	if consumer.Config.FilterSubject != "" {
		filters = append(slices.Clone(filters), consumer.Config.FilterSubject)
	}
	require.Equal(t, []string{"notifications.ci.>"}, filters, "filter subject")
	require.Equal(t, time.Minute, consumer.Config.AckWait, "acknowledgement wait")
	require.Equal(t, 10_000, consumer.Config.MaxAckPending, "limit of deliveries not yet acknowledged")
	require.LessOrEqual(t, consumer.Config.MaxDeliver, 0, "redelivery limit")
	require.Zero(t, consumer.Config.Replicas, "replicas of its own, where it takes its stream's")
	require.False(t, consumer.Config.MemoryStorage, "memory storage")
	require.NotNil(t, consumer.Cluster)
	require.Len(t, consumer.Cluster.Replicas, 2)
	for _, row := range []struct {
		name, filter string
		unacked      int
	}{
		{githubDurable, "envoy.intake.deliveries.github.>", 1000},
		{slackDurable, "envoy.intake.deliveries.slack.>", 100},
	} {
		var info nats.ConsumerInfo
		admin.api(t, jsAPI+"CONSUMER.INFO."+intakeStream+"."+row.name, nil, &info)
		require.Equal(t, row.name, info.Config.Durable)
		require.Empty(t, info.Config.DeliverSubject)
		require.Equal(t, row.filter, info.Config.FilterSubject)
		require.Equal(t, nats.AckExplicitPolicy, info.Config.AckPolicy)
		require.Equal(t, nats.DeliverAllPolicy, info.Config.DeliverPolicy)
		require.Equal(t, 30*time.Second, info.Config.AckWait)
		require.Equal(t, -1, info.Config.MaxDeliver)
		require.Equal(t, row.unacked, info.Config.MaxAckPending)
		require.Zero(t, info.Config.InactiveThreshold)
		require.Equal(t, 3, info.Config.Replicas)
	}
}

func stepDrift(t *testing.T, h *hub) {
	const lowered = "stream ENVOY_MEASURE: max_bytes is 524288, declared 1048576"
	const raised = "stream ENVOY_MEASURE: max_bytes is 2097152, declared 1048576"
	h.update(t, topology.MeasureStream, func(c *nats.StreamConfig) {
		c.MaxBytes = 512 << 10
		c.Sources = []*nats.StreamSource{{Name: "KV_legion_tasks"}}
	})
	h.topology(t, "check", service("topology")).wantBesideOwed(t, 1,
		lowered, `stream ENVOY_MEASURE: sources is ["KV_legion_tasks"], declared none`)
	h.topology(t, "apply", service("topology")).wantBesideOwed(t, 0, append(heldLines(),
		"stream ENVOY_MEASURE: set max_bytes from 524288 to 1048576",
		`stream ENVOY_MEASURE: set sources from ["KV_legion_tasks"] to none`)...)
	h.topology(t, "check", service("topology")).wantBesideOwed(t, 0)
	h.update(t, topology.MeasureStream, func(c *nats.StreamConfig) { c.MaxBytes = 2 << 20 })
	left := h.topology(t, "apply", service("topology"))
	left.wantBesideOwed(t, 0, heldLines()...)
	require.Contains(t, left.stdout, "left "+raised+": owed, ")
	require.Empty(t, left.stderr)
	checked := h.topology(t, "check", service("topology"))
	checked.wantBesideOwed(t, 0)
	require.Contains(t, checked.stdout, raised+": owed, ")
	require.Equal(t, int64(2<<20), h.open(t, service("jsread")).stream(t, topology.MeasureStream).Config.MaxBytes)
	h.update(t, topology.MeasureStream, func(c *nats.StreamConfig) { c.MaxBytes = 1 << 20 })
	h.topology(t, "check", service("topology")).wantBesideOwed(t, 0)
}

func stepOperatorMade(t *testing.T, bin binaries, operatorMade bool) {
	h := newHub(t, bin, false)
	// Beside operator-made streams the hub refuses a static login's stream create.
	h.makeReserved(t)
	var flags []string
	if operatorMade {
		h.reloadOperatorMade(t)
		flags = append(flags, "-streams-operator-made")
	}
	h.startCallout(t, false, flags...)
	h.applyBesideReserved(t, service("topology"))
	reader := h.open(t, service("jsread"))
	measure := reader.stream(t, topology.MeasureStream).Config
	measure.MaxBytes = 512 << 10
	h.open(t, service("topology")).api(t, jsAPI+"STREAM.UPDATE."+topology.MeasureStream, measure, nil)
	h.topology(t, "check", service("topology")).wantBesideOwed(t, 1, "stream ENVOY_MEASURE: max_bytes is 524288, declared 1048576")
	h.topology(t, "apply", service("topology")).wantBesideOwed(t, 0, append(heldLines(), "stream ENVOY_MEASURE: set max_bytes from 524288 to 1048576")...)
	require.Equal(t, int64(1<<20), reader.stream(t, topology.MeasureStream).Config.MaxBytes)
	const listenerState = "KV_" + topology.ListenerStateBucket
	config := reader.stream(t, listenerState).Config
	calls := []struct {
		verb string
		body any
	}{
		{"CREATE", config},
		{"UPDATE", config},
		{"DELETE", nil},
		{"RESTORE", map[string]any{"config": config, "state": nats.StreamState{}}},
	}
	for _, login := range []struct {
		identity
		kept int
	}{{service("listener"), 2}, {user("topology"), 2}, {user("admin"), 4}} {
		client := h.open(t, login.identity)
		for i, call := range calls {
			if subject := jsAPI + "STREAM." + call.verb + "." + listenerState; operatorMade || i >= login.kept {
				client.refused(t, subject, call.body)
			} else {
				client.api(t, subject, call.body, nil)
			}
		}
	}
	if operatorMade {
		require.Equal(t, config, reader.stream(t, listenerState).Config, "a refused call changed the stream")
	}
}

func stepIsolation(t *testing.T, h *hub) {
	_, seq := h.knownEvent(t)
	config := h.open(t, service("jsread")).consumer(t).Config
	const wantRefused = 19
	refused := 0
	for _, kind := range []string{"listener", "webhook-listener", "dispatch", "daemon"} {
		for _, request := range []struct {
			name, subject string
			value         any
		}{
			{"consumer_create", createSubject, map[string]any{"stream_name": topology.CIEventsStream, "config": config}},
			{"pull", pullSubject, map[string]any{"batch": 1, "expires": int64(time.Minute)}},
			{"direct_get", directSubject, map[string]any{"seq": seq}},
			{"stored_message_get", getSubject, map[string]any{"seq": seq}},
			{"consumer_delete", deleteSubject, nil},
		} {
			t.Run(kind+"/"+request.name, func(t *testing.T) {
				p := h.open(t, service(kind))
				if kind == "webhook-listener" && request.name == "consumer_create" {
					var consumer nats.ConsumerInfo
					p.api(t, request.subject, request.value, &consumer)
					require.Equal(t, topology.ClickHouseCIDurable, consumer.Config.Durable)
					return
				}
				p.refused(t, request.subject, request.value)
				refused++
			})
		}
	}
	require.Equal(t, wantRefused, refused)
}

func stepUnlisted(t *testing.T, h *hub) {
	cli := h.topology(t, "apply", service("unlisted"))
	cli.want(t, 1)
	require.Contains(t, cli.stderr, "Authorization Violation")

	got := h.topologyAdmission(t, "apply", h.tokens["unlisted"], "1m", nil)
	got.want(t, 1)
	require.Contains(t, got.stderr, "Authorization Violation")
	require.GreaterOrEqual(t, got.elapsed, time.Minute)
	require.Contains(t, got.stderr, "admission wait of 1m0s ended; last refusal: ")
}

func stepAdmissionRecovers(t *testing.T, h *hub) {
	valid, err := os.ReadFile(h.tokens["topology"])
	require.NoError(t, err)
	path := filepath.Join(t.TempDir(), "token")
	unlisted, err := os.ReadFile(h.tokens["unlisted"])
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, unlisted, 0o600))

	const refusalWindow = 25 * time.Second
	var refused bool
	var updateErr error
	got := h.topologyAdmission(t, "check", path, "1m", func(line string) {
		if !refused && strings.Contains(line, " refused: ") {
			refused = true
			time.AfterFunc(refusalWindow, func() {
				updateErr = os.WriteFile(path, valid, 0o600)
			})
		}
	})
	require.NoError(t, updateErr)
	got.wantBesideOwed(t, 0)
	var stamps []time.Time
	for _, line := range strings.Split(got.stderr, "\n") {
		stamp, _, refusal := strings.Cut(line, " refused: ")
		if !refusal {
			continue
		}
		at, err := time.Parse(time.RFC3339Nano, stamp)
		require.NoError(t, err)
		stamps = append(stamps, at)
	}
	require.Len(t, stamps, 3)
	for i := 1; i < len(stamps); i++ {
		gap := stamps[i].Sub(stamps[i-1])
		t.Logf("refusal %d gap: %s", i+1, gap)
		require.GreaterOrEqual(t, gap, 10*time.Second)
	}
	require.GreaterOrEqual(t, got.elapsed, 30*time.Second)
}

func controlNoTopology(t *testing.T, bin binaries) {
	h := newHub(t, bin, false)
	h.startCallout(t, true)
	admin := h.open(t, user("admin"))
	var copied []string
	for _, store := range topology.Declared() {
		if store.Copied {
			copied = append(copied, store.Name())
		}
	}
	slices.Sort(copied)
	testwait.Until(t, "the copied buckets alone before apply", func() ([]string, bool) {
		names := admin.streamNames(t)
		slices.Sort(names)
		return names, slices.Equal(names, copied)
	})
	got := h.topologyAdmission(t, "apply", h.tokens["topology"], "30s", nil)
	got.want(t, 1)
	require.Contains(t, got.stderr, "Authorization Violation")
	require.GreaterOrEqual(t, got.elapsed, 30*time.Second)
	require.Contains(t, got.stderr, "admission wait of 30s ended; last refusal: ")
	require.ElementsMatch(t, copied, admin.streamNames(t), "the streams the hub holds after an apply its topology entry is missing from")
}

func controlAdminReads(t *testing.T, bin binaries) {
	h := appliedHub(t, bin)
	payload, seq := h.knownEvent(t)
	config := h.open(t, service("jsread")).consumer(t).Config
	admin := h.open(t, user("admin"))
	var consumer nats.ConsumerInfo
	admin.api(t, createSubject, map[string]any{"stream_name": topology.CIEventsStream, "config": config}, &consumer)
	require.Equal(t, topology.ClickHouseCIDurable, consumer.Config.Durable)
	require.NotEmpty(t, consumer.Name)
	require.Equal(t, payload, string(admin.request(t, pullSubject, map[string]any{"batch": 1, "expires": int64(time.Minute)}).Data))
	var stored struct {
		Message struct {
			Sequence uint64 `json:"seq"`
			Data     []byte `json:"data"`
		} `json:"message"`
	}
	admin.api(t, getSubject, map[string]any{"seq": seq}, &stored)
	require.Equal(t, seq, stored.Message.Sequence)
	require.Equal(t, payload, string(stored.Message.Data))
}

func controlDirectGet(t *testing.T, bin binaries) {
	h := appliedHub(t, bin)
	h.update(t, topology.CIEventsStream, func(c *nats.StreamConfig) { c.AllowDirect = true })
	payload := "known-direct-event"
	admin := h.open(t, user("admin"))
	seq := admin.publishEvent(t, eventSubject("direct"), payload)
	reads := testnats.NewReadLimit()
	testwait.Until(t, "admin direct get returns the known payload", func() (string, bool) {
		data := body(t, map[string]any{"seq": seq})
		t.Logf("$ NATS request as admin: %s %s", directSubject, data)
		msg, err := h.request(reads, admin.conn, directSubject, data)
		if err != nil {
			t.Logf("direct get error: %v", err)
			return err.Error(), false
		}
		t.Logf("direct get headers=%v\n%s", msg.Header, msg.Data)
		return string(msg.Data), string(msg.Data) == payload
	})
	h.open(t, service("listener")).refused(t, directSubject, map[string]any{"seq": seq})
}

func controlAdminDelete(t *testing.T, bin binaries) {
	h := appliedHub(t, bin)
	h.knownEvent(t)
	reader := h.open(t, service("jsread"))
	testwait.Until(t, "the durable holds one pending event", func() (uint64, bool) {
		pending := reader.consumer(t).NumPending
		return pending, pending == 1
	})
	h.deleteConsumer(t)
	testwait.Until(t, "the CI events stream holds no consumer", func() ([]string, bool) {
		names := reader.consumerNames(t, topology.CIEventsStream)
		return names, len(names) == 0
	})
	require.Equal(t, uint64(1), reader.stream(t, topology.CIEventsStream).State.Msgs)
}

func controlSeedWithoutCreate(t *testing.T, bin binaries) {
	h := newHub(t, bin, true)
	h.startCallout(t, false)
	h.makeReserved(t)
	got := h.topology(t, "apply", user("topology"))
	require.Equal(t, 1, got.exit)
	// apply takes the stream whose limit it may lower first, so that stream's consumer is the first that the
	// login may not make.
	require.Contains(t, got.stderr, `Permissions Violation for Publish to "`+jsAPI+"CONSUMER.CREATE."+topology.CICopiesStream+".dispatch-ci."+topology.CICopiesSubjects+`"`)
}

func appliedHub(t *testing.T, bin binaries) *hub {
	t.Helper()
	h := newHub(t, bin, false)
	h.startCallout(t, false)
	h.initialApply(t)
	return h
}

func (h *hub) initialApply(t *testing.T) {
	t.Helper()
	h.initialApplyAs(t, service("topology"))
}

// An apply without a create word makes no ENVOY_NOTIFICATIONS, so the stream stands before it. Its row is
// the table's first, and so are its lines.
func (h *hub) initialApplyAs(t *testing.T, id identity) {
	t.Helper()
	h.makeReserved(t)
	h.applyBesideReserved(t, id)
}

func (h *hub) applyBesideReserved(t *testing.T, id identity) {
	t.Helper()
	h.topology(t, "apply", id).wantBesideOwed(t, 0, slices.Concat(firstHeldLines(), reservedConsumerLines(), madeLines())...)
	h.settle(t)
}

func reservedConsumerLines() []string {
	var made []string
	for _, row := range topology.Declared() {
		if row.Name() != topology.Stream {
			continue
		}
		for _, consumer := range row.Consumers {
			made = append(made, "made consumer "+consumer.Config.Durable+" on stream "+topology.Stream)
		}
	}
	return made
}

func (p *probe) stream(t *testing.T, name string) nats.StreamInfo {
	t.Helper()
	var info nats.StreamInfo
	p.api(t, jsAPI+"STREAM.INFO."+name, nil, &info)
	return info
}

func (p *probe) consumer(t *testing.T) nats.ConsumerInfo {
	t.Helper()
	var info nats.ConsumerInfo
	p.api(t, jsAPI+"CONSUMER.INFO."+topology.CIEventsStream+"."+topology.ClickHouseCIDurable, nil, &info)
	return info
}

func (p *probe) consumerNames(t *testing.T, stream string) []string {
	t.Helper()
	var info struct {
		Consumers []string `json:"consumers"`
	}
	p.api(t, jsAPI+"CONSUMER.NAMES."+stream, nil, &info)
	return info.Consumers
}

func (h *hub) update(t *testing.T, name string, change func(*nats.StreamConfig)) {
	t.Helper()
	admin := h.open(t, user("admin"))
	config := admin.stream(t, name).Config
	change(&config)
	admin.api(t, jsAPI+"STREAM.UPDATE."+name, config, nil)
}

func (p *probe) publishEvent(t *testing.T, subject, payload string) uint64 {
	t.Helper()
	var ack nats.PubAck
	p.api(t, subject, []byte(payload), &ack)
	require.Equal(t, topology.CIEventsStream, ack.Stream)
	require.NotZero(t, ack.Sequence)
	return ack.Sequence
}

func (h *hub) knownEvent(t *testing.T) (string, uint64) {
	t.Helper()
	payload := "known-event-" + t.Name()
	seq := h.open(t, service("webhook-listener")).publishEvent(t, eventSubject("known"), payload)
	t.Logf("known event stream sequence: %d", seq)
	return payload, seq
}

func eventSubject(word string) string {
	return strings.TrimSuffix(topology.CIEventsSubjects, ">") + "rig.repo." + word
}

func (h *hub) deleteConsumer(t *testing.T) {
	t.Helper()
	var answer struct {
		Type    string `json:"type"`
		Success bool   `json:"success"`
	}
	h.open(t, user("admin")).api(t, deleteSubject, nil, &answer)
	require.Equal(t, "io.nats.jetstream.api.v1.consumer_delete_response", answer.Type)
	require.True(t, answer.Success)
}
