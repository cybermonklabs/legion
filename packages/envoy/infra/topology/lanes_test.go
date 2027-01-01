//go:build unix

package topology_test

import (
	"bytes"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	command "github.com/sjawhar/envoy/infra/topology"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/topology"
)

const (
	addLanes   = "ENVOY_TOPOLOGY_ADD_LANES"
	listLane   = "notifications.envoy.list.*"
	wakeLane   = "notifications.envoy.brokerwake.>"
	noticeLane = "notifications.envoy.notice.>"
	letterLane = "notifications.envoy.deadletter.*.*"
)

func TestTopologyRefusesTheLanesSettingBeforeItConnects(t *testing.T) {
	for _, row := range []struct{ lanes, set, says string }{
		{listLane + ",notifications.envoy.list.>", "today", `names "notifications.envoy.list.>"`},
		{"notifications.agent.>", "one", `names "notifications.agent.>"`},
		{listLane + ",", "today", `names ""`},
		{listLane, "native", "belongs on today's servers, and the run is for --set native"},
	} {
		t.Setenv(addLanes, row.lanes)
		for _, word := range []string{"apply", "check"} {
			var stdout, stderr bytes.Buffer
			code := command.Command(t.Context(), []string{word, "--servers", "nats://127.0.0.1:1", "--seed-file", "unread", "--set", row.set}, &stdout, &stderr)
			require.Equal(t, 2, code, "%s of %q: %s", word, row.lanes, stderr.String())
			require.Contains(t, stderr.String(), addLanes+" names ")
			require.Contains(t, stderr.String(), row.says)
			require.Empty(t, stdout.String())
		}
	}
	for lanes, set := range map[string]string{"": "native", " ": "native", strings.Join(rowOf(t, topology.Stream).HeldSubjects, ","): "today"} {
		t.Setenv(addLanes, lanes)
		var stdout, stderr bytes.Buffer
		code := command.Command(t.Context(), []string{"check", "--servers", "nats://127.0.0.1:1", "--seed-file", "unread", "--set", set}, &stdout, &stderr)
		require.Equal(t, 1, code, "a run with the lanes %q must get as far as its seed file: %s", lanes, stderr.String())
	}
}

func TestTopologyJudgesTheLogByTheNamedLanes(t *testing.T) {
	h := startNamedHub(t, "envoy-test")
	alone := []string{"--stores", topology.MeasureStream}
	require.Equal(t, 0, h.run(t, "apply", alone...).code)
	testnats.AwaitStreamCopies(t, h.admin, topology.MeasureStream, 3)
	watch := h.watchWrites(t)
	missing := setRun{code: 1}
	for _, lane := range []string{listLane, wakeLane, noticeLane, letterLane} {
		missing.stdout = append(missing.stdout, "stream ENVOY_NOTIFICATIONS lacks the lane "+lane)
	}

	t.Setenv(addLanes, strings.Join([]string{listLane, " " + wakeLane, noticeLane, letterLane}, ","))
	require.Equal(t, missing, h.run(t, "check", alone...))
	absent := h.run(t, "apply", alone...)
	require.Equal(t, 0, absent.code, absent.stderr)
	require.Empty(t, absent.stdout)
	require.Contains(t, absent.stderr, "added no lane to stream ENVOY_NOTIFICATIONS: the hub has no such stream")

	h.makeReserved(t, rowOf(t, topology.Stream))
	testnats.AwaitStreamCopies(t, h.admin, topology.Stream, 3)
	watch.take(t)
	require.Equal(t, missing, h.run(t, "check", alone...))
	t.Setenv(addLanes, "")
	require.Equal(t, setRun{}, h.run(t, "check", alone...))
	require.Equal(t, setRun{}, h.run(t, "apply", alone...))
	require.Empty(t, watch.take(t))

	log, err := h.admin.StreamInfo("ENVOY_NOTIFICATIONS", nats.Context(testwait.Context(t)))
	require.NoError(t, err)
	log.Config.Subjects = append(log.Config.Subjects, listLane, wakeLane, noticeLane, letterLane)
	testnats.UpdateStream(t, h.admin, log.Config)
	watch.take(t)
	t.Setenv(addLanes, strings.Join([]string{letterLane, wakeLane, noticeLane, listLane}, ","))
	require.Equal(t, setRun{}, h.run(t, "check", alone...))
	require.Equal(t, setRun{}, h.run(t, "apply", alone...))
	require.Empty(t, watch.take(t))
}
