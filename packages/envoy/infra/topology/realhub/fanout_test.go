//go:build natslive

package realhub_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/natsgrant"
)

func TestFanoutReadersOnARealHub(t *testing.T) {
	t.Parallel()
	bin := binaries{server: bazelBinary(t, "nats-server", *serverPath), infra: bazelBinary(t, "envoy-infra", *infraPath), callout: bazelBinary(t, "calloutd", *calloutPath)}
	protected, err := natsgrant.NewProtectedConsumers([]string{"FIXTURE"}, []string{"fixture-listener"})
	require.NoError(t, err)
	h := newHubWithoutLog(t, bin, protected.Deny(natsgrant.Topology(), natsgrant.TopologyOwner()), false)
	admin := h.open(t, user("admin"))
	admin.api(t, jsAPI+"STREAM.CREATE."+bus.Stream, nats.StreamConfig{
		Name: bus.Stream, Subjects: bus.StreamCarriedSubjects(), Storage: nats.FileStorage, Replicas: 3,
		DenyDelete: true, DenyPurge: true, MaxMsgs: 10_000, MaxAge: 5 * 24 * time.Hour, Metadata: map[string]string{"fixture": "unchanged"},
	}, nil)
	logConfig := func() string {
		var info struct {
			Config json.RawMessage `json:"config"`
		}
		admin.api(t, jsAPI+"STREAM.INFO."+bus.Stream, nil, &info)
		return string(info.Config)
	}
	before := logConfig()
	args := []string{"topology", "apply", "--set", "one", "--servers", strings.Join(h.urls, ","), "--seed-file", h.seeds["topology"], "--placement-wait", "30s"}
	got := runCommand(t, bin.infra, args, cleanEnvironment(), nil)
	require.Equal(t, 0, got.exit, got.stderr)
	require.Equal(t, appliedLines(), strings.Split(strings.TrimSpace(got.stdout), "\n"))

	for slice := range 8 {
		for _, reader := range []struct {
			stream, durable string
			filters         []string
		}{
			{"KV_envoy_fanout", fmt.Sprintf("fanout-rows-%d", slice), []string{fmt.Sprintf("$KV.envoy_fanout.newest.%d.>", slice), fmt.Sprintf("$KV.envoy_fanout.behind.%d.>", slice)}},
			{bus.Stream, fmt.Sprintf("fanout-log-%d", slice), nil},
			{bus.Stream, fmt.Sprintf("fanout-oldlog-%d", slice), nil},
		} {
			var info nats.ConsumerInfo
			admin.api(t, jsAPI+"CONSUMER.INFO."+reader.stream+"."+reader.durable, nil, &info)
			require.Equal(t, reader.durable, info.Config.Durable)
			require.Equal(t, nats.AckNonePolicy, info.Config.AckPolicy, reader.durable)
			require.ElementsMatch(t, reader.filters, info.Config.FilterSubjects, "%s: %+v", reader.durable, info.Config)
		}
	}

	got = runCommand(t, bin.infra, args, cleanEnvironment(), nil)
	require.Equal(t, 0, got.exit, got.stderr)
	require.Equal(t, logHolds+"\n", got.stdout)
	require.Equal(t, before, logConfig())
}
