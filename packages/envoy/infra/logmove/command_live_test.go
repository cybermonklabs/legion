//go:build natslive

package logmove

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/topology"
)

// The command moves every store that it knows, each made as the topology declares it, between servers that run the
// two files that a clustered hub renders with its side of the link. The test changes in them only the link's port and
// the one user with which the new servers' start is awaited. The command signs in through the auth service with the
// token of one service account, which the entries log-move and connection-cut name.
func TestTheCommandMovesTheDeclaredStores(t *testing.T) {
	h := startRenderedHubs(t)
	oldAt := h.admin(t)
	log := bus.StreamConfig()
	log.Replicas = 3
	declared := map[string]nats.StreamConfig{bus.Stream: log}
	consumers := map[string][]topology.Consumer{}
	for _, store := range topology.Declared() {
		declared[store.Name()], consumers[store.Name()] = store.Config(), store.Consumers
	}
	streams, err := options{}.chosen()
	require.NoError(t, err)
	before := map[string]*streamInfo{}
	stand := map[string][]reader{}
	for _, name := range streams {
		config, known := declared[name]
		if !known {
			bucket := strings.TrimPrefix(name, "KV_")
			values, known := bus.CopiedBucketConfig(bucket, 3)
			if !known {
				values = nats.KeyValueConfig{Bucket: bucket, TTL: 3 * time.Minute, Storage: nats.FileStorage, Replicas: 3}
			}
			js, err := oldAt.JetStream()
			require.NoError(t, err)
			_, err = js.CreateKeyValue(&values)
			require.NoError(t, err, name)
			made, err := js.StreamInfo(name)
			require.NoError(t, err, name)
			config = made.Config
		} else {
			raw, err := json.Marshal(config)
			require.NoError(t, err)
			var made settings
			require.NoError(t, json.Unmarshal(raw, &made))
			require.NoError(t, createStream(t.Context(), oldAt, made), name)
		}
		for _, consumer := range consumers[name] {
			require.NoError(t, call(t.Context(), oldAt, "CONSUMER.CREATE."+name+"."+consumer.Config.Durable, map[string]any{"stream_name": name, "config": consumer.Config}, nil))
		}
		for n := range 20 {
			subject := strings.NewReplacer(">", fmt.Sprintf("key-%d", n), "*", "any").Replace(config.Subjects[n%len(config.Subjects)])
			_, err := oldAt.Request(subject, []byte(fmt.Sprint(n)), askWait)
			require.NoError(t, err, subject)
		}
		before[name], err = readStream(t.Context(), oldAt, name)
		require.NoError(t, err)
		require.Positive(t, before[name].State.Messages, name)
	}

	token := filepath.Join(t.TempDir(), "token")
	require.NoError(t, os.WriteFile(token, []byte(moveToken), 0o600))
	var health []string
	for _, server := range h.new.Servers {
		health = append(health, server.MonitorURL()+"/healthz")
	}
	kube := deployment(t)
	run := func(word string, more ...string) error {
		args := append([]string{word, "--old-servers", h.old.URL(), "--new-servers", h.new.URL(), "--token-file", token}, more...)
		if word == "switch" || word == "back" {
			args = append(args, "--namespace", "envoy", "--log-service", "envoy-log", "--old-name", "old", "--new-name", "new", "--listener", "envoy-listener", "--new-health", strings.Join(health, ","))
		}
		o, err := parse(word, args)
		require.NoError(t, err)
		o.leaveFor, o.slowWrite, o.slowRequest = time.Second, time.Second, time.Second
		return o.run(t.Context(), word, func() (kubernetes.Interface, error) { return kube, nil }, t.Logf)
	}
	ends := h.admin(t, nats.NoReconnect())
	require.NoError(t, run("copy", "--stores", bus.Stream))
	for _, word := range []string{"switch", "back"} {
		require.ErrorContains(t, run(word, "--stores", bus.Stream), "--stores leaves out ENVOY_CI_COPIES", word)
	}
	require.NoError(t, run("copy"))
	require.NoError(t, run("compare"))
	for _, name := range streams {
		stand[name], err = readers(t.Context(), oldAt, name)
		require.NoError(t, err)
	}
	events := declared[topology.CIEventsStream]
	raw, err := json.Marshal(events)
	require.NoError(t, err)
	var made settings
	require.NoError(t, json.Unmarshal(raw, &made))
	require.NoError(t, createStream(t.Context(), oldAt, made))
	for _, consumer := range consumers[topology.CIEventsStream] {
		require.NoError(t, call(t.Context(), oldAt, "CONSUMER.CREATE."+events.Name+"."+consumer.Config.Durable, map[string]any{"stream_name": events.Name, "config": consumer.Config}, nil))
	}
	_, err = oldAt.Request(strings.Replace(events.Subjects[0], ">", "one", 1), []byte("an event"), askWait)
	require.NoError(t, err)
	require.ErrorContains(t, run("switch", "--limit", "1s"), "the switch went back: the wait passed its limit of 1s: the reader clickhouse-ci of ENVOY_CI_EVENTS stands at number 0 of 1")
	read, err := oldAt.Fetch(t.Context(), apiPrefix+"CONSUMER.MSG.NEXT."+events.Name+"."+topology.ClickHouseCIDurable, []byte(`{"batch":1,"expires":4000000000}`), 1)
	require.NoError(t, err)
	require.Len(t, read, 1)
	require.NoError(t, read[0].AckSync())
	for _, word := range []string{"switch", "back", "copy", "switch", "switch", "compare"} {
		require.NoError(t, run(word), word)
	}
	testwait.Until(t, "the programs to lose the old servers", func() (string, bool) {
		return ends.Status().String(), ends.IsClosed() && oldAt.Stats().Reconnects > 0
	})
	service, err := kube.CoreV1().Services("envoy").Get(t.Context(), "envoy-log", metav1.GetOptions{})
	require.NoError(t, err)
	require.Equal(t, "new", service.Spec.ExternalName)

	for _, name := range streams {
		at := h.operator(t, name)
		after, err := readStream(t.Context(), at, name)
		require.NoError(t, err)
		require.NotNil(t, after, name)
		stands := before[name].Config
		if name == bus.Stream {
			stands[takesBatches], stands[noDelete], stands[noPurge] = true, true, true
		}
		require.Equal(t, fmt.Sprint(declaredPart(stands)), fmt.Sprint(declaredPart(after.Config)), name)
		require.Equal(t, before[name].State.LastSeq, after.State.LastSeq, name)
		require.Equal(t, before[name].State.Messages, after.State.Messages, name)
		moved, err := readers(t.Context(), at, name)
		require.NoError(t, err)
		require.Equal(t, described(stand[name]), described(moved), name)
	}
}

func declaredPart(c settings) settings {
	c = maps.Clone(c)
	metadata, _ := c["metadata"].(map[string]any)
	metadata = maps.Clone(metadata)
	maps.DeleteFunc(metadata, func(key string, _ any) bool { return strings.HasPrefix(key, "_nats.") })
	c["metadata"] = metadata
	return c
}

func described(stand []reader) []string {
	var all []string
	for _, r := range stand {
		all = append(all, fmt.Sprintf("%s %v, %d to read", r.Name, r.Config, r.Pending))
	}
	slices.Sort(all)
	return all
}
