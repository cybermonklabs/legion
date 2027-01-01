//go:build natslive

package realhub_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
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

func madeLines() []string {
	made := []string{
		"made stream KV_envoy_listener",
		"made stream ENVOY_MEASURE",
		"made stream KV_legion_tasks",
		"made stream KV_envoy_private_projects",
		"made stream ENVOY_CI_EVENTS",
		"made consumer clickhouse-ci on stream ENVOY_CI_EVENTS",
		"made stream ENVOY_INTAKE_DELIVERIES",
		"made consumer envoy-intake-github on stream ENVOY_INTAKE_DELIVERIES",
		"made consumer envoy-intake-slack on stream ENVOY_INTAKE_DELIVERIES",
		"made stream OBJ_envoy_intake_bodies",
		"made stream KV_envoy_merge_state",
		"made stream KV_envoy_webhook_redelivery",
		"made stream KV_envoy_presence",
		"made stream KV_envoy_session_records",
		"made stream ENVOY_CI_COPIES",
		"made consumer dispatch-ci on stream ENVOY_CI_COPIES",
		"made stream ENVOY_CI_RECEIPTS",
		"made consumer dispatch-ci-receipts on stream ENVOY_CI_RECEIPTS",
	}
	made = append(made, "made stream KV_envoy_fanout")
	for slice := range 8 {
		made = append(made, fmt.Sprintf("made consumer fanout-rows-%d on stream KV_envoy_fanout", slice))
	}
	made = append(made, "made stream KV_envoy_fanout_liveness", "made stream ENVOY_MAILBOXES", "made consumer catchup-old-mail on stream ENVOY_MAILBOXES")
	for slice := range 8 {
		made = append(made, fmt.Sprintf("made consumer fanout-log-%d on stream ENVOY_NOTIFICATIONS", slice),
			fmt.Sprintf("made consumer fanout-oldlog-%d on stream ENVOY_NOTIFICATIONS", slice))
	}
	return made
}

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
			h.topology(t, "apply", user("topology")).want(t, 0, madeLines()...)
			h.settle(t)
			h.topology(t, "check", user("topology")).want(t, 0)
		}) {
			t.Fatal("seeded apply failed")
		}
		t.Run("step_09_refuse_other_stream_update", func(t *testing.T) {
			const other = "KV_" + bus.InterestBucket
			h.open(t, service("topology")).refused(t, jsAPI+"STREAM.UPDATE."+other, nats.StreamConfig{Name: other, MaxMsgs: 1})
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
			own, lanes := bus.StreamCarriedSubjects(), []string{"notifications.envoy.list.*", "notifications.envoy.notice.>"}
			wanted := slices.Concat(own, lanes)
			run := func(word string, servers []string, stderrLine func(string)) result {
				t.Helper()
				args := []string{"topology", word, "--set", "one", "--servers", strings.Join(servers, ","), "--seed-file", h.seeds["topology"]}
				return runCommand(t, h.bin.infra, args, append(cleanEnvironment(), "ENVOY_TOPOLOGY_ADD_LANES="+strings.Join(lanes, ",")), stderrLine)
			}
			before := held()
			run("check", h.urls, nil).want(t, 1, "stream ENVOY_NOTIFICATIONS lacks the lane "+lanes[0], "stream ENVOY_NOTIFICATIONS lacks the lane "+lanes[1])

			const refusal = "update stream ENVOY_NOTIFICATIONS: the stream's leader has led it for less than 1m0s; applying again until "
			const infoSubject, updateSubject = jsAPI + "STREAM.INFO." + bus.Stream, jsAPI + "STREAM.UPDATE." + bus.Stream
			var refused, youngReply, settledReply atomic.Bool
			var updateBeforeRefusal, updateBeforeSettledReply atomic.Bool
			var sentUpdates, acceptedUpdates atomic.Int32
			// The real CLI decides when it has seen the young leader and can retry.
			replies := map[string]func([]byte) []byte{
				infoSubject: func(body []byte) []byte {
					seen, age := &youngReply, 59*time.Second
					if refused.Load() {
						seen, age = &settledReply, time.Minute
					}
					changed := streamInfoAtLeaderAge(body, age)
					if changed != nil {
						seen.Store(true)
					}
					return changed
				},
				updateSubject: func(body []byte) []byte {
					var answer struct {
						Config nats.StreamConfig `json:"config"`
						Error  *json.RawMessage  `json:"error"`
					}
					if json.Unmarshal(body, &answer) == nil && answer.Error == nil && answer.Config.Name == bus.Stream {
						acceptedUpdates.Add(1)
					}
					return nil
				},
			}
			beforeRequest := func(subject string) {
				if subject == updateSubject {
					sentUpdates.Add(1)
					if !refused.Load() {
						updateBeforeRefusal.Store(true)
					}
					if !settledReply.Load() {
						updateBeforeSettledReply.Store(true)
					}
				}
			}
			relayed := make([]string, len(h.urls))
			for i, target := range h.urls {
				relayed[i] = testnats.StartReplyRewrite(t, target, replies, beforeRequest)
			}
			var youngAtRefusal bool
			applied := run("apply", relayed, func(line string) {
				if !refused.Load() && strings.Contains(line, refusal) {
					youngAtRefusal = youngReply.Load()
					refused.Store(true)
				}
			})
			require.True(t, refused.Load(), "the CLI must report its leader-age refusal before the notification lane update")
			require.False(t, updateBeforeRefusal.Load(), "the CLI sent a notification lane update before its leader-age refusal")
			applied.want(t, 0, fmt.Sprintf("stream ENVOY_NOTIFICATIONS: set subjects from %q to %q", own, wanted))
			require.EqualValues(t, 1, sentUpdates.Load(), "the CLI must send one notification lane update")
			require.EqualValues(t, 1, acceptedUpdates.Load(), "the server must accept one notification lane update")
			after := held()
			require.NotEqual(t, before["subjects"], after["subjects"])
			var subjects []string
			require.NoError(t, json.Unmarshal(after["subjects"], &subjects))
			require.Equal(t, wanted, subjects, "the stream must store exactly the original subjects and the two new lanes")
			delete(before, "subjects")
			delete(after, "subjects")
			require.Equal(t, before, after)
			run("apply", h.urls, nil).want(t, 0)
			run("check", h.urls, nil).want(t, 0)
			require.True(t, youngAtRefusal && !updateBeforeSettledReply.Load(), "the CLI must refuse after the 59-second reply and send the update after the 60-second reply")
		})
	})
	t.Run("step_12_apply_waits_while_a_peers_route_pool_registers_again", func(t *testing.T) {
		t.Parallel()
		const poolSize, hold, offline = 4, 15 * time.Second, "peer offline (status 400, error code 10005)"
		want := madeLines()
		afterRedelivery := slices.Index(want, "made stream KV_envoy_webhook_redelivery") + 1
		want = slices.Insert(want, afterRedelivery, "made stream "+handledStream)
		t.Run("forcing_1", func(t *testing.T) {
			stats := &testnats.RouteStatsHold{}
			h := newHubWithRoutes(t, bin, false, stats)
			i := h.follower(t)
			ids := h.serverIDs(t)
			peers := slices.Delete(slices.Clone(ids), i, i+1)
			slices.Sort(peers)
			h.holdRouteStats(t, i, ids, stats)
			h.reloadPoolSize(t, i, poolSize, stats.AllowRoutes)
			testwait.Until(t, "the reloaded follower's STATSZ held on both routes", func() ([]string, bool) {
				held := stats.Held()
				return held, slices.Equal(held, peers)
			})
			t.Logf("held member n%d's STATSZ to both peers after its route pool re-registered", i+1)
			type resumeResult struct {
				at  time.Time
				err error
			}
			stats.Release()
			h.awaitCluster(t)
			t.Log("early STATSZ restored real three-copy placement before SIGSTOP")
			resumed := make(chan resumeResult, 1)
			continueAfter := h.stop(t, i, func(at time.Time, err error) {
				if err == nil {
					stats.Release()
				}
				resumed <- resumeResult{at, err}
			})
			active := (i + 1) % len(h.monitors)
			require.NotEqual(t, fmt.Sprintf("n%d", i+1), h.metaLeader(t, active), "member n%d leads after its reload", i+1)
			h.expectPeerOffline(t, active)
			var refusals []time.Time
			applied := h.topologyThrough(t, slices.Delete(slices.Clone(h.urls), i, i+1), func(line string) {
				if strings.Contains(line, offline+"; applying again until") {
					refusals = append(refusals, time.Now())
					if len(refusals) == 1 {
						continueAfter(hold)
					}
				}
			}, "apply", user("topology"), "--webhook-intake")
			finished := time.Now()
			applied.want(t, 0, want...)
			require.NotEmpty(t, refusals, "apply logged no wait on its peer-offline answer")
			answered := refusals[0]
			result := testwait.Receive(t, "the follower resumed", resumed)
			require.NoError(t, result.err)
			paused := result.at.Sub(answered)
			t.Logf("member n%d resumed %s after apply's first peer-offline refusal", i+1, paused)
			require.GreaterOrEqual(t, paused, hold, "follower resumed before the full peer-offline hold elapsed")
			require.False(t, finished.Before(result.at), "apply finished before the follower resumed")
			require.GreaterOrEqual(t, len(refusals), 2, "apply must retry while the peer is still stopped")
			require.Less(t, refusals[1].Sub(answered), hold/2, "apply logged no retry in the first half of the hold")
			require.True(t, slices.ContainsFunc(refusals[1:], func(at time.Time) bool {
				return at.Sub(answered) >= hold/2 && at.Before(result.at)
			}), "apply logged no retry in the second half of the hold")
			testwait.Until(t, "the resumed follower's real STATSZ forwarded to both peers", func() ([]string, bool) {
				forwarded := stats.Forwarded()
				return forwarded, slices.Equal(forwarded, peers)
			})
			t.Logf("forwarded member n%d's STATSZ to both peers after it resumed", i+1)
		})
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

func streamInfoAtLeaderAge(body []byte, age time.Duration) []byte {
	var answer map[string]json.RawMessage
	var cluster struct {
		LeaderSince time.Time `json:"leader_since"`
	}
	if json.Unmarshal(body, &answer) != nil || answer["error"] != nil ||
		answer["ts"] == nil || json.Unmarshal(answer["cluster"], &cluster) != nil || cluster.LeaderSince.IsZero() {
		return nil
	}
	now, err := json.Marshal(cluster.LeaderSince.Add(age))
	if err != nil {
		return nil
	}
	answer["ts"] = now
	amended, err := json.Marshal(answer)
	if err != nil {
		return nil
	}
	return amended
}

func stepApplyCheck(t *testing.T, h *hub) {
	h.initialApply(t)
	h.topology(t, "check", service("topology")).want(t, 0)
	h.topology(t, "apply", service("topology")).want(t, 0)
}

func stepDeclaredSettings(t *testing.T, h *hub) {
	var ciEventsBytes int64
	var fanoutMsgSize int32
	for _, row := range topology.Declared() {
		switch row.Name() {
		case "ENVOY_CI_EVENTS":
			ciEventsBytes = row.Config().MaxBytes
		case "KV_envoy_fanout":
			fanoutMsgSize = row.Config().MaxMsgSize
		}
	}
	require.Positive(t, ciEventsBytes, "the existing CI events stream declares a byte limit")
	streams := []struct {
		name string
		want func(*testing.T, nats.StreamConfig)
	}{
		{"KV_envoy_listener", func(t *testing.T, got nats.StreamConfig) {
			require.Equal(t, []string{"$KV.envoy_listener.>"}, got.Subjects, "subjects")
			require.Equal(t, int64(1), got.MaxMsgsPerSubject, "history")
			require.Equal(t, 20*time.Minute, got.MaxAge, "age")
		}},
		{"ENVOY_MEASURE", func(t *testing.T, got nats.StreamConfig) {
			require.Equal(t, []string{"envoy-measure.>"}, got.Subjects, "subjects")
			require.Equal(t, nats.LimitsPolicy, got.Retention, "retention")
			require.Equal(t, int64(1<<20), got.MaxBytes, "byte limit")
		}},
		{"KV_legion_tasks", func(t *testing.T, got nats.StreamConfig) {
			require.Equal(t, []string{"$KV.legion_tasks.>"}, got.Subjects, "subjects")
			require.Equal(t, int64(1), got.MaxMsgsPerSubject, "history")
			require.LessOrEqual(t, got.MaxBytes, int64(0), "byte limit")
		}},
		{"KV_envoy_private_projects", func(t *testing.T, got nats.StreamConfig) {
			require.Equal(t, []string{"$KV.envoy_private_projects.>"}, got.Subjects, "subjects")
			require.Equal(t, int64(1), got.MaxMsgsPerSubject, "history")
			require.Zero(t, got.MaxAge, "age")
			require.NotEmpty(t, got.Metadata[bus.StreamIDMetadataKey], "identity")
		}},
		{"ENVOY_CI_EVENTS", func(t *testing.T, got nats.StreamConfig) {
			require.Equal(t, []string{"notifications.ci.>"}, got.Subjects, "subjects")
			require.Equal(t, nats.LimitsPolicy, got.Retention, "retention")
			require.Equal(t, nats.DiscardOld, got.Discard, "discard policy")
			require.Equal(t, 72*time.Hour, got.MaxAge, "age limit")
			require.Equal(t, 2*time.Minute, got.Duplicates, "duplicate window")
			require.Equal(t, ciEventsBytes, got.MaxBytes, "byte limit declared at the head")
		}},
		{"KV_envoy_merge_state", func(t *testing.T, got nats.StreamConfig) {
			require.Equal(t, []string{"$KV.envoy_merge_state.>"}, got.Subjects, "subjects")
			require.Equal(t, int64(1), got.MaxMsgsPerSubject, "history")
			require.Zero(t, got.MaxAge, "age limit")
			require.LessOrEqual(t, got.MaxBytes, int64(0), "byte limit")
		}},
		{"KV_envoy_webhook_redelivery", func(t *testing.T, got nats.StreamConfig) {
			require.Equal(t, []string{"$KV.envoy_webhook_redelivery.>"}, got.Subjects, "subjects")
			require.Equal(t, int64(1), got.MaxMsgsPerSubject, "history")
			require.Equal(t, 72*time.Hour, got.MaxAge, "age")
			require.LessOrEqual(t, got.MaxBytes, int64(0), "byte limit")
		}},
		{"KV_envoy_presence", func(t *testing.T, got nats.StreamConfig) {
			require.Equal(t, []string{"$KV.envoy_presence.>"}, got.Subjects, "subjects")
			require.Equal(t, int64(1), got.MaxMsgsPerSubject, "history")
			require.Equal(t, time.Hour, got.MaxAge, "age")
			require.False(t, got.AllowRollup, "rollup headers")
			require.Zero(t, got.SubjectDeleteMarkerTTL, "subject delete marker")
			require.LessOrEqual(t, got.MaxBytes, int64(0), "byte limit")
		}},
		{"KV_envoy_session_records", func(t *testing.T, got nats.StreamConfig) {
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
		}},
		{intakeStream, func(t *testing.T, got nats.StreamConfig) {
			require.Equal(t, []string{"envoy.intake.deliveries.github.>", "envoy.intake.deliveries.slack.>", "envoy.intake.deliveries.fence"}, got.Subjects)
			require.Equal(t, nats.InterestPolicy, got.Retention)
			require.Equal(t, nats.DiscardNew, got.Discard)
			require.Zero(t, got.MaxAge)
			require.Equal(t, 2*time.Minute, got.Duplicates)
			require.EqualValues(t, 27<<30, got.MaxBytes)
			require.EqualValues(t, 1_600_000, got.MaxMsgs)
			require.EqualValues(t, 1<<20, got.MaxMsgSize)
		}},
		{bodyStream, func(t *testing.T, got nats.StreamConfig) {
			require.Equal(t, []string{"$O.envoy_intake_bodies.C.>", "$O.envoy_intake_bodies.M.>"}, got.Subjects)
			require.Equal(t, nats.LimitsPolicy, got.Retention)
			require.Equal(t, nats.DiscardNew, got.Discard)
			require.True(t, got.AllowRollup)
			require.True(t, got.AllowDirect)
			require.Zero(t, got.MaxAge)
			require.EqualValues(t, 3181<<20, got.MaxBytes)
		}},
		{"ENVOY_CI_COPIES", func(t *testing.T, got nats.StreamConfig) {
			require.Equal(t, []string{"envoy.ci.copies.>"}, got.Subjects)
			require.Equal(t, nats.LimitsPolicy, got.Retention)
			require.Equal(t, nats.DiscardNew, got.Discard)
			require.Equal(t, nats.FileStorage, got.Storage)
			require.Equal(t, 12*time.Hour, got.MaxAge)
			require.Equal(t, 12*time.Hour, got.Duplicates)
			require.EqualValues(t, 1_002_000_000_000, got.MaxBytes)
			require.True(t, got.DenyDelete)
			require.False(t, got.AllowMsgTTL)
		}},
		{"ENVOY_CI_RECEIPTS", func(t *testing.T, got nats.StreamConfig) {
			require.Equal(t, []string{"envoy.ci.receipts.>"}, got.Subjects)
			require.Equal(t, nats.LimitsPolicy, got.Retention)
			require.Equal(t, nats.DiscardNew, got.Discard)
			require.Equal(t, nats.FileStorage, got.Storage)
			require.Equal(t, 72*time.Hour, got.MaxAge)
			require.Equal(t, 72*time.Hour, got.Duplicates)
			require.EqualValues(t, 303_000_000_000, got.MaxBytes)
			require.True(t, got.DenyDelete)
			require.False(t, got.AllowMsgTTL)
		}},
		{"KV_envoy_fanout", func(t *testing.T, got nats.StreamConfig) {
			require.Equal(t, []string{"$KV.envoy_fanout.>"}, got.Subjects, "subjects")
			require.Equal(t, int64(1), got.MaxMsgsPerSubject, "history")
			require.Equal(t, nats.DiscardNew, got.Discard, "discard policy")
			require.Zero(t, got.MaxAge, "age")
			require.EqualValues(t, 16563<<20, got.MaxBytes, "byte limit")
			require.Equal(t, fanoutMsgSize, got.MaxMsgSize, "largest message declared at the head")
			require.False(t, got.AllowRollup, "rollup headers")
			require.True(t, got.AllowMsgTTL, "per-message ages")
			require.True(t, got.DenyDelete, "deny delete")
			require.False(t, got.DenyPurge, "deny purge")
			require.True(t, got.AllowDirect, "direct reads")
		}},
		{"KV_envoy_fanout_liveness", func(t *testing.T, got nats.StreamConfig) {
			require.Equal(t, []string{"$KV.envoy_fanout_liveness.>"}, got.Subjects, "subjects")
			require.Equal(t, int64(1), got.MaxMsgsPerSubject, "history")
			require.Equal(t, 7*time.Second, got.MaxAge, "age")
			require.EqualValues(t, 1<<20, got.MaxBytes, "byte limit")
		}},
		{"ENVOY_MAILBOXES", func(t *testing.T, got nats.StreamConfig) {
			require.Equal(t, []string{"notifications.envoy.mailbox.session.>"}, got.Subjects, "subjects")
			require.NotEmpty(t, got.Metadata[bus.StreamIDMetadataKey], "identity")
			require.Equal(t, nats.DiscardNew, got.Discard, "discard policy")
			require.Equal(t, 72*time.Hour, got.MaxAge, "age")
			require.EqualValues(t, 20_000_000_000, got.MaxBytes, "byte limit")
			require.Equal(t, &nats.RePublish{Source: "notifications.envoy.mailbox.session.>", Destination: "envoy.live.session.>"}, got.RePublish, "republish")
		}},
	}
	reader := h.open(t, service("jsread"))
	admin := h.open(t, user("admin"))
	var names []string
	for _, stream := range streams {
		names = append(names, stream.name)
	}
	require.ElementsMatch(t, append(names, bus.Stream), admin.streamNames(t), "the streams the hub holds after default apply")
	for _, stream := range streams {
		t.Run(stream.name, func(t *testing.T) {
			probe := reader
			if stream.name == intakeStream || stream.name == bodyStream ||
				stream.name == "ENVOY_CI_COPIES" || stream.name == "ENVOY_CI_RECEIPTS" {
				probe = admin
			}
			got := probe.stream(t, stream.name)
			require.Equal(t, nats.FileStorage, got.Config.Storage, "storage")
			require.Equal(t, 3, got.Config.Replicas, "replicas")
			require.NotNil(t, got.Cluster)
			require.NotEmpty(t, got.Cluster.Leader)
			require.Len(t, got.Cluster.Replicas, 2)
			stream.want(t, got.Config)
			require.ElementsMatch(t, defaultDurables[stream.name], probe.consumerNames(t, stream.name), "the consumers the hub holds")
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
	h.topology(t, "check", service("topology")).want(t, 1,
		lowered, `stream ENVOY_MEASURE: sources is ["KV_legion_tasks"], declared none`)
	h.topology(t, "apply", service("topology")).want(t, 0,
		"stream ENVOY_MEASURE: set max_bytes from 524288 to 1048576",
		`stream ENVOY_MEASURE: set sources from ["KV_legion_tasks"] to none`)
	h.topology(t, "check", service("topology")).want(t, 0)
	h.update(t, topology.MeasureStream, func(c *nats.StreamConfig) { c.MaxBytes = 2 << 20 })
	refused := h.topology(t, "apply", service("topology"))
	refused.want(t, 1)
	require.Contains(t, refused.stderr, raised)
	h.topology(t, "check", service("topology")).want(t, 1, raised)
	require.Equal(t, int64(2<<20), h.open(t, service("jsread")).stream(t, topology.MeasureStream).Config.MaxBytes)
	h.update(t, topology.MeasureStream, func(c *nats.StreamConfig) { c.MaxBytes = 1 << 20 })
	h.topology(t, "check", service("topology")).want(t, 0)
}

func stepOperatorMade(t *testing.T, bin binaries, operatorMade bool) {
	h := newHub(t, bin, false)
	var flags []string
	if operatorMade {
		h.reloadOperatorMade(t)
		flags = append(flags, "-streams-operator-made")
	}
	h.startCallout(t, false, flags...)
	h.initialApply(t)
	reader := h.open(t, service("jsread"))
	measure := reader.stream(t, topology.MeasureStream).Config
	measure.MaxBytes = 512 << 10
	h.open(t, service("topology")).api(t, jsAPI+"STREAM.UPDATE."+topology.MeasureStream, measure, nil)
	h.topology(t, "check", service("topology")).want(t, 1, "stream ENVOY_MEASURE: max_bytes is 524288, declared 1048576")
	h.topology(t, "apply", service("topology")).want(t, 0, "stream ENVOY_MEASURE: set max_bytes from 524288 to 1048576")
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
	got.want(t, 0)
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
	h := newHubWithoutLog(t, bin, natsgrant.Topology(), false, nil)
	h.startCallout(t, true)
	admin := h.open(t, user("admin"))
	testwait.Until(t, "no streams before apply", func() ([]string, bool) {
		names := admin.streamNames(t)
		return names, len(names) == 0
	})
	got := h.topologyAdmission(t, "apply", h.tokens["topology"], "30s", nil)
	got.want(t, 1)
	require.Contains(t, got.stderr, "Authorization Violation")
	require.GreaterOrEqual(t, got.elapsed, 30*time.Second)
	require.Contains(t, got.stderr, "admission wait of 30s ended; last refusal: ")
	require.Empty(t, admin.streamNames(t))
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
	got := h.topology(t, "apply", user("topology"))
	require.Equal(t, 1, got.exit)
	require.Contains(t, got.stderr, `Permissions Violation for Publish to "`+createSubject+`"`)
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
	h.topology(t, "apply", service("topology")).want(t, 0, madeLines()...)
	h.settle(t)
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
