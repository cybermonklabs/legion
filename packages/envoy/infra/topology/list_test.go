//go:build unix

package topology_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	command "github.com/sjawhar/envoy/infra/topology"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/topology"
)

type listing struct {
	FileStore int64         `json:"fileStore"`
	Stores    []listedStore `json:"stores"`
	Readers   []struct {
		Stream    string   `json:"stream"`
		Consumers []string `json:"consumers"`
	} `json:"readers"`
}

type listedStore struct {
	Name      string   `json:"name"`
	Kind      string   `json:"kind"`
	Owner     string   `json:"owner"`
	MaxBytes  int64    `json:"maxBytes"`
	MaxMsgs   int64    `json:"maxMsgs"`
	MaxAge    string   `json:"maxAge"`
	Replicas  int      `json:"replicas"`
	Consumers []string `json:"consumers"`
	Subjects  []string `json:"subjects"`
}

func reportedFileStore(stores []listedStore) int64 {
	var limits int64
	for _, store := range stores {
		limits += max(store.MaxBytes, 0)
	}
	return limits + (limits+9)/10
}

func listTopology(t *testing.T, extra ...string) listing {
	t.Helper()
	var stdout, stderr bytes.Buffer
	require.Equal(t, 0, command.Command(t.Context(), append([]string{"list", "--json"}, extra...), &stdout, &stderr), stderr.String())
	var got listing
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &got), stdout.String())
	return got
}

func TestTopologyListPrintsTheTableAsJSON(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	require.Equal(t, 0, command.Command(t.Context(), []string{"list", "--json"}, &stdout, &stderr), stderr.String())
	var listed listing
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &listed), stdout.String())
	var keys map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &keys))
	require.NotContains(t, keys, "version")
	require.NotContains(t, keys, "inputsDigest")
	declared := slices.DeleteFunc(topology.Declared(), func(store topology.Store) bool {
		return store.Name() == webhookHandledStream
	})
	require.Equal(t, reportedFileStore(listed.Stores), listed.FileStore)
	require.Len(t, listed.Stores, len(declared))
	for i, store := range declared {
		require.Equal(t, store.Name(), listed.Stores[i].Name)
		require.Equal(t, store.Config().MaxBytes, listed.Stores[i].MaxBytes, store.Name())
		if config := store.Config(); config.Mirror == nil && len(config.Sources) == 0 {
			require.NotEmpty(t, config.Subjects, "%s declares no subject, so a hub gives it its own name as one, and the list does not say so", store.Name())
		}
		require.Equal(t, append([]string{}, store.Config().Subjects...), listed.Stores[i].Subjects, store.Name())
		switch listed.Stores[i].Name {
		case "ENVOY_CI_REVISIONS", "ENVOY_NOTIFICATIONS", webhookHandledStream:
			t.Errorf("topology list includes an unmanaged stream: %s", listed.Stores[i].Name)
		}
	}
	var made, consumers []string
	for _, line := range madeLines() {
		if consumer, ok := strings.CutPrefix(line, "made consumer "); ok {
			durable, stream, _ := strings.Cut(consumer, " on stream ")
			made = append(made, stream+"."+durable)
		}
	}
	for _, store := range listed.Stores {
		for _, consumer := range store.Consumers {
			consumers = append(consumers, store.Name+"."+consumer)
		}
	}
	for _, readers := range listed.Readers {
		require.False(t, slices.ContainsFunc(declared, func(store topology.Store) bool { return store.Name() == readers.Stream }), "readers names %s, a stream of stores", readers.Stream)
		for _, consumer := range readers.Consumers {
			consumers = append(consumers, readers.Stream+"."+consumer)
		}
	}
	require.Equal(t, made, consumers, "the listing's consumers are not those that apply makes")
	privateProjects := listed.Stores[3]
	require.Equal(t, "KV_envoy_private_projects", privateProjects.Name)
	require.Equal(t, "bucket", privateProjects.Kind)
	require.Equal(t, "0s", privateProjects.MaxAge)
	require.Equal(t, 3, privateProjects.Replicas)
	require.NotEmpty(t, privateProjects.Owner)
	require.Empty(t, privateProjects.Consumers)
	ci := listed.Stores[5]
	require.Equal(t, "ENVOY_CI_EVENTS", ci.Name)
	require.Equal(t, "stream", ci.Kind)
	require.Equal(t, "72h0m0s", ci.MaxAge)
	require.Equal(t, 3, ci.Replicas)
	require.Positive(t, ci.MaxBytes)
	require.NotEmpty(t, ci.Owner)
	require.Equal(t, []string{"clickhouse-ci"}, ci.Consumers)
	type row struct {
		Name, Kind, Owner, MaxAge string
		MaxBytes                  int64
		Replicas                  int
		Consumers                 []string
	}
	var after []row
	for _, store := range listed.Stores {
		if slices.Contains([]string{"KV_envoy_merge_state", "KV_envoy_webhook_redelivery", "KV_envoy_presence"}, store.Name) {
			after = append(after, row{store.Name, store.Kind, store.Owner, store.MaxAge, store.MaxBytes, store.Replicas, store.Consumers})
		}
	}
	require.Equal(t, []row{
		{"KV_envoy_merge_state", "bucket", "dispatch://INFRA-8494", "0s", -1, 3, []string{}},
		{"KV_envoy_webhook_redelivery", "bucket", "dispatch://INFRA-7173", "72h0m0s", -1, 3, []string{}},
		{"KV_envoy_presence", "stream", "dispatch://INFRA-7053", "1h0m0s", -1, 3, []string{}},
	}, after)
	byName := map[string]int{}
	for i, store := range listed.Stores {
		byName[store.Name] = i
	}
	copies := listed.Stores[byName["ENVOY_CI_COPIES"]]
	require.Equal(t, "ENVOY_CI_COPIES", copies.Name)
	require.Equal(t, "stream", copies.Kind)
	require.Equal(t, "12h0m0s", copies.MaxAge)
	require.Equal(t, 3, copies.Replicas)
	require.Equal(t, int64(1_002_000_000_000), copies.MaxBytes)
	require.Equal(t, []string{"dispatch-ci"}, copies.Consumers)
	receipts := listed.Stores[byName["ENVOY_CI_RECEIPTS"]]
	require.Equal(t, "ENVOY_CI_RECEIPTS", receipts.Name)
	require.Equal(t, "72h0m0s", receipts.MaxAge)
	require.Equal(t, 3, receipts.Replicas)
	require.Equal(t, int64(303_000_000_000), receipts.MaxBytes)
	require.Equal(t, []string{"dispatch-ci-receipts"}, receipts.Consumers)
	require.Equal(t, "bucket", listed.Stores[0].Kind)
}

func TestTopologyListReservesWebhookIntakeOnlyOnOptIn(t *testing.T) {
	t.Parallel()
	previous := listTopology(t)
	for _, store := range previous.Stores {
		require.NotEqual(t, webhookHandledStream, store.Name)
	}
	require.Equal(t, previous, listTopology(t, "--webhook-intake=false"))
	withIntake := listTopology(t, "--webhook-intake")
	require.Len(t, withIntake.Stores, len(previous.Stores)+1)
	index := slices.IndexFunc(withIntake.Stores, func(store listedStore) bool {
		return store.Name == webhookHandledStream
	})
	require.Greater(t, index, 0, "the bucket belongs after webhook redelivery")
	require.Less(t, index, len(withIntake.Stores)-1, "the bucket belongs before presence")
	require.Equal(t, "KV_envoy_webhook_redelivery", withIntake.Stores[index-1].Name)
	require.Equal(t, "KV_envoy_presence", withIntake.Stores[index+1].Name)
	handled := withIntake.Stores[index]
	require.Equal(t, []string{"$KV.envoy_webhook_handled.>"}, handled.Subjects)
	age, err := time.ParseDuration(handled.MaxAge)
	require.NoError(t, err)
	require.Equal(t, 72*time.Hour, age, "handled delivery IDs are retained for 72 hours")
	require.EqualValues(t, webhookHandledBytes, handled.MaxBytes, "the operator budgets 25 GiB per replica")
	require.Equal(t, previous.Stores, slices.Delete(withIntake.Stores, index, index+1))
	require.EqualValues(t, webhookHandledBytes+webhookHandledBytes/10, withIntake.FileStore-previous.FileStore)
}

func TestTopologyListIncludesIntake(t *testing.T) {
	var stdout, stderr bytes.Buffer
	require.Equal(t, 0, command.Command(t.Context(), []string{"list", "--json"}, &stdout, &stderr), stderr.String())
	var listed listing
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &listed))
	rows := map[string]int{}
	for i, row := range listed.Stores {
		rows[row.Name] = i
	}
	require.Contains(t, rows, "ENVOY_INTAKE_DELIVERIES")
	require.Contains(t, rows, "OBJ_envoy_intake_bodies")
	deliveries := listed.Stores[rows["ENVOY_INTAKE_DELIVERIES"]]
	require.Equal(t, "stream", deliveries.Kind)
	require.Equal(t, []string{"envoy-intake-github", "envoy-intake-slack"}, deliveries.Consumers)
	require.EqualValues(t, 27<<30, deliveries.MaxBytes)
	require.EqualValues(t, 1_600_000, deliveries.MaxMsgs)
	require.Equal(t, 3, deliveries.Replicas)
	bodies := listed.Stores[rows["OBJ_envoy_intake_bodies"]]
	require.Equal(t, "object", bodies.Kind)
	require.EqualValues(t, 3181<<20, bodies.MaxBytes)
	require.Empty(t, bodies.Consumers)
	require.Equal(t, 3, bodies.Replicas)
}

func TestTopologyListGivesEachRowItsSubjects(t *testing.T) {
	t.Parallel()
	data, err := command.ListingJSON([]topology.Store{
		{Stream: &nats.StreamConfig{Name: "TWO", Subjects: []string{"a.>", "b.*"}}},
		{Stream: &nats.StreamConfig{Name: "NONE", Mirror: &nats.StreamSource{Name: "TWO"}}},
		{Bucket: &nats.KeyValueConfig{Bucket: "kept"}},
		{Object: &nats.ObjectStoreConfig{Bucket: "bodies"}},
	})
	require.NoError(t, err)
	var listed struct {
		Stores []struct {
			Name     string    `json:"name"`
			Subjects *[]string `json:"subjects"`
		} `json:"stores"`
	}
	require.NoError(t, json.Unmarshal(data, &listed), string(data))
	got := map[string][]string{}
	for _, store := range listed.Stores {
		require.NotNil(t, store.Subjects, "%s lists no subjects", store.Name)
		got[store.Name] = *store.Subjects
	}
	require.Equal(t, map[string][]string{
		"TWO":        {"a.>", "b.*"},
		"NONE":       {},
		"KV_kept":    {"$KV.kept.>"},
		"OBJ_bodies": {"$O.bodies.C.>", "$O.bodies.M.>"},
	}, got)
}

// If this test fails because it is brittle, delete it.
func TestTopologyApplyRecognizesGoogleAudience(t *testing.T) {
	var stdout, stderr bytes.Buffer
	require.Equal(t, 2, command.Command(t.Context(), []string{"apply", "--google-audience", "test-topology"}, &stdout, &stderr))
	require.Contains(t, stderr.String(), "--servers is required")
	require.NotContains(t, stderr.String(), "a flag it does not take")
}

func TestTopologyApplyRefusesGoogleAudienceWithAnyOtherCredential(t *testing.T) {
	for _, other := range []string{"--token-file", "--seed-file"} {
		var stdout, stderr bytes.Buffer
		require.Equal(t, 2, command.Command(t.Context(), []string{"apply", "--google-audience", "test-topology", other, "unread"}, &stdout, &stderr))
		require.Contains(t, stderr.String(), "exactly one of --token-file, --seed-file and --google-audience")
		require.NotContains(t, stderr.String(), "--servers is required")
	}
}

func TestTopologyListPrintsTheCIEventsRowAtBothKindsLimit(t *testing.T) {
	t.Parallel()
	listed := listTopology(t)
	ci := listed.Stores[5]
	require.Equal(t, "ENVOY_CI_EVENTS", ci.Name)
	require.Equal(t, int64(134_836_387_840), ci.MaxBytes)
	listed.Stores[5].MaxBytes = 106_184_048_640
	require.Equal(t, int64(31_517_573_120), listed.FileStore-reportedFileStore(listed.Stores))
}

func TestTopologyListRequiresJSON(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	require.Equal(t, 2, command.Command(t.Context(), []string{"list"}, &stdout, &stderr))
	require.Empty(t, stdout.String())
	require.Contains(t, stderr.String(), "--json")
}

func TestTheFileStoreIsTheByteLimitsWithTheirRaftRoom(t *testing.T) {
	t.Parallel()
	rows := topology.Declared()[1:2]
	require.Equal(t, topology.MeasureStream, rows[0].Name())
	rows[0].Stream.MaxBytes = 1<<20 + 3
	require.Equal(t, int64(1_153_437), reconcile.FileStore(rows))
}

type brokenWriter struct{}

func (brokenWriter) Write([]byte) (int, error) { return 0, errors.New("no space left on device") }

func TestTopologyListFailsWhenItsOutputCannotBeWritten(t *testing.T) {
	t.Parallel()
	var stderr bytes.Buffer
	require.Equal(t, 1, command.Command(t.Context(), []string{"list", "--json"}, brokenWriter{}, &stderr))
	require.Contains(t, stderr.String(), "no space left on device")
}
