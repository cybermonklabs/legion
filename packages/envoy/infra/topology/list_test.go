//go:build unix

package topology_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	command "github.com/sjawhar/envoy/infra/topology"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/topology"
)

type listing struct {
	Version   string        `json:"version"`
	FileStore int64         `json:"fileStore"`
	Stores    []listedStore `json:"stores"`
	Retired   []struct {
		Name      string   `json:"name"`
		MaxBytes  int64    `json:"maxBytes"`
		Replicas  int      `json:"replicas"`
		Consumers []string `json:"consumers"`
	} `json:"retired"`
}

type listedStore struct {
	Name              string    `json:"name"`
	Kind              string    `json:"kind"`
	MaxBytes          int64     `json:"maxBytes"`
	MaxMsgs           int64     `json:"maxMsgs"`
	MaxAge            string    `json:"maxAge"`
	Replicas          int       `json:"replicas"`
	Consumers         []string  `json:"consumers"`
	Subjects          *[]string `json:"subjects"`
	MaxMsgsPerSubject *int64    `json:"maxMsgsPerSubject"`
}

func (l listing) store(t *testing.T, name string) listedStore {
	t.Helper()
	for _, store := range l.Stores {
		if store.Name == name {
			return store
		}
	}
	t.Fatalf("the listing holds no store %s", name)
	return listedStore{}
}

func listTopology(t *testing.T, extra ...string) listing {
	t.Helper()
	var stdout, stderr bytes.Buffer
	require.Equal(t, 0, command.Command(t.Context(), append([]string{"list", "--json"}, extra...), &stdout, &stderr), stderr.String())
	var got listing
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &got), stdout.String())
	return got
}

// `list --json` prints, with no hub, the file store a hub member needs for every row's byte limit
// with its Raft room, and every row in order with its kind, limits, copies, durables and subjects;
// the CI events row comes out with its 72-hour age, three copies, its byte limit and ClickHouse's
// durable. Every row carries its maxMsgsPerSubject.
func TestTopologyListPrintsTheTableAsJSON(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	require.Equal(t, 0, command.Command(t.Context(), []string{"list", "--json"}, &stdout, &stderr), stderr.String())
	var listed listing
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &listed), stdout.String())
	var keys map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &keys))
	require.Equal(t, topology.Version, listed.Version)
	require.NotContains(t, keys, "inputsDigest")
	require.NotContains(t, keys, "sessionMaxAge")
	declared := defaultRows()
	require.Equal(t, reconcile.FileStore(declared, topology.Retired()), listed.FileStore)
	require.Len(t, listed.Stores, len(declared))
	for i, store := range declared {
		require.Equal(t, store.Name(), listed.Stores[i].Name)
		require.Equal(t, store.Config().MaxBytes, listed.Stores[i].MaxBytes, store.Name())
		require.NotNil(t, listed.Stores[i].MaxMsgsPerSubject, "%s lists no maxMsgsPerSubject", store.Name())
		require.NotNil(t, listed.Stores[i].Subjects, "%s lists no subjects", store.Name())
		require.Equal(t, store.Config().Subjects, *listed.Stores[i].Subjects, "%s's subjects", store.Name())
		if config := store.Config(); config.Mirror == nil && len(config.Sources) == 0 {
			require.NotEmpty(t, config.Subjects, "%s declares no subject, so a hub gives it its own name as one, and the list does not say so", store.Name())
		}
	}
	privateProjects := listed.store(t, "KV_envoy_private_projects")
	require.Equal(t, "bucket", privateProjects.Kind)
	require.Equal(t, "0s", privateProjects.MaxAge)
	require.Equal(t, 3, privateProjects.Replicas)
	require.Empty(t, privateProjects.Consumers)
	require.Equal(t, int64(1), *privateProjects.MaxMsgsPerSubject, "a bucket of history 1")
	ci := listed.store(t, "ENVOY_CI_EVENTS")
	require.Equal(t, "stream", ci.Kind)
	require.Equal(t, "72h0m0s", ci.MaxAge)
	require.Equal(t, 3, ci.Replicas)
	require.Positive(t, ci.MaxBytes)
	require.Equal(t, []string{"clickhouse-ci"}, ci.Consumers)
	type row struct {
		Name, Kind, MaxAge string
		MaxBytes           int64
		Replicas           int
		Consumers          []string
	}
	var made []row
	for _, name := range []string{"KV_envoy_merge_state", "KV_envoy_webhook_redelivery", "KV_envoy_presence"} {
		store := listed.store(t, name)
		made = append(made, row{store.Name, store.Kind, store.MaxAge, store.MaxBytes, store.Replicas, store.Consumers})
	}
	require.Equal(t, []row{
		{"KV_envoy_merge_state", "bucket", "0s", 67 << 20, 3, []string{}},
		{"KV_envoy_webhook_redelivery", "bucket", "72h0m0s", 115 << 20, 3, []string{}},
		{"KV_envoy_presence", "bucket", "1h0m0s", 64 << 20, 3, []string{}},
	}, made)
	copies := listed.store(t, "ENVOY_CI_COPIES")
	require.Equal(t, "stream", copies.Kind)
	require.Equal(t, "12h0m0s", copies.MaxAge)
	require.Equal(t, 3, copies.Replicas)
	require.Equal(t, int64(243_000_000_000), copies.MaxBytes)
	require.Equal(t, []string{"dispatch-ci"}, copies.Consumers)
	receipts := listed.store(t, "ENVOY_CI_RECEIPTS")
	require.Equal(t, "72h0m0s", receipts.MaxAge)
	require.Equal(t, 3, receipts.Replicas)
	require.Equal(t, int64(627_000_000_000), receipts.MaxBytes)
	require.Equal(t, []string{"dispatch-ci-receipts"}, receipts.Consumers)
	notifications := listed.store(t, topology.Stream)
	require.Len(t, notifications.Consumers, 16)
	require.Equal(t, durablesOf(rowOf(t, topology.Stream)), notifications.Consumers)
	require.Equal(t, int64(-1), *notifications.MaxMsgsPerSubject, "a stream that declares -1")
	mailboxes := listTopology(t, "--set", "native").store(t, topology.MailboxStream)
	require.Equal(t, int64(-1), *mailboxes.MaxMsgsPerSubject, "a stream that sets none")
	require.Equal(t, "72h0m0s", mailboxes.MaxAge)
	require.Equal(t, int64(20_000_000_000), mailboxes.MaxBytes)
	require.Equal(t, []string{topology.CatchupOldMailDurable}, mailboxes.Consumers)
	transfers := listed.store(t, "KV_envoy_transfers")
	require.Equal(t, "bucket", transfers.Kind)
	require.Equal(t, "0s", transfers.MaxAge)
	require.Equal(t, int64(1<<30), transfers.MaxBytes)
	for _, store := range listed.Stores {
		require.NotEqual(t, topology.ControlStream, store.Name, "the control store has no row")
	}
}

// `list --json` names each retired stream in `retired` alone, with its last byte limit, copies and
// durables, and counts it in `fileStore`. A reader renders a fill alert and checks a store for each
// entry of `stores`, so the breaks it catches are a retired stream among them and one left out of
// `retired` or of `fileStore`.
func TestTopologyListNamesTheRetiredStreamsApart(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	require.Equal(t, 0, command.Command(t.Context(), []string{"list", "--json"}, &stdout, &stderr), stderr.String())
	var listed listing
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &listed), stdout.String())
	require.Len(t, listed.Retired, 1)
	retired := listed.Retired[0]
	require.Equal(t, "ENVOY_CI_REVISIONS", retired.Name)
	require.Equal(t, int64(50_776_244_224), retired.MaxBytes)
	require.Equal(t, 3, retired.Replicas)
	require.Equal(t, []string{"dispatch-ci-revisions"}, retired.Consumers)
	require.False(t, slices.ContainsFunc(listed.Stores, func(store listedStore) bool { return store.Name == retired.Name }), "%s is among the stores", retired.Name)
	require.InDelta(t, 55_853_868_647, listed.FileStore-reconcile.FileStore(defaultRows(), nil), 1, "each side rounds its own tenth up to a byte")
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
	require.Less(t, index, len(withIntake.Stores)-1, "the bucket belongs before the intake stores")
	require.Equal(t, "KV_envoy_webhook_redelivery", withIntake.Stores[index-1].Name)
	require.Equal(t, "ENVOY_INTAKE_DELIVERIES", withIntake.Stores[index+1].Name)
	handled := withIntake.Stores[index]
	require.Equal(t, []string{"$KV.envoy_webhook_handled.>"}, *handled.Subjects)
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
	require.EqualValues(t, 38_570<<20, deliveries.MaxBytes)
	require.EqualValues(t, 1_600_000, deliveries.MaxMsgs)
	require.Equal(t, 3, deliveries.Replicas)
	bodies := listed.Stores[rows["OBJ_envoy_intake_bodies"]]
	require.Equal(t, "object", bodies.Kind)
	require.EqualValues(t, 4_453<<20, bodies.MaxBytes)
	require.Empty(t, bodies.Consumers)
	require.Equal(t, 3, bodies.Replicas)
}

// Each row's maxMsgsPerSubject is a bucket's history, 1 where it sets none, and a stream's or an
// object store's declared max_msgs_per_subject, -1 where it sets none.
func TestTopologyListGivesEachRowItsMaxMsgsPerSubject(t *testing.T) {
	t.Parallel()
	data, err := command.ListingJSON([]topology.Store{
		{Bucket: &nats.KeyValueConfig{Bucket: "kept", History: 5}},
		{Bucket: &nats.KeyValueConfig{Bucket: "latest"}},
		{Stream: &nats.StreamConfig{Name: "PER_SUBJECT", MaxMsgsPerSubject: 3}},
		{Stream: &nats.StreamConfig{Name: "UNLIMITED"}},
		{Object: &nats.ObjectStoreConfig{Bucket: "bodies"}},
	}, nil)
	require.NoError(t, err)
	var listed struct {
		Stores []map[string]json.RawMessage `json:"stores"`
	}
	require.NoError(t, json.Unmarshal(data, &listed), string(data))
	got := map[string]string{}
	for _, store := range listed.Stores {
		var name string
		require.NoError(t, json.Unmarshal(store["name"], &name))
		got[name] = string(store["maxMsgsPerSubject"])
	}
	require.Equal(t, map[string]string{
		"KV_kept":     "5",
		"KV_latest":   "1",
		"PER_SUBJECT": "3",
		"UNLIMITED":   "-1",
		"OBJ_bodies":  "-1",
	}, got)
}

// Each row lists the subjects its configuration captures: a stream's declared subjects, a bucket's
// $KV.<bucket>.> and an object store's chunk and metadata subjects.
func TestTopologyListGivesEachRowItsSubjects(t *testing.T) {
	t.Parallel()
	data, err := command.ListingJSON([]topology.Store{
		{Stream: &nats.StreamConfig{Name: "TWO", Subjects: []string{"a.>", "b.*"}}},
		{Stream: &nats.StreamConfig{Name: "NONE", Mirror: &nats.StreamSource{Name: "TWO"}}},
		{Bucket: &nats.KeyValueConfig{Bucket: "kept"}},
		{Object: &nats.ObjectStoreConfig{Bucket: "bodies"}},
	}, nil)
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

func TestTopologyListPrintsTheCIEventsRowAtHalfItsInputsLimit(t *testing.T) {
	t.Parallel()
	listed := listTopology(t)
	ci := listed.store(t, "ENVOY_CI_EVENTS")
	require.Equal(t, int64(1_808_731_734_016), ci.MaxBytes)
	without := defaultRows()
	for _, row := range without {
		if row.Name() == "ENVOY_CI_EVENTS" {
			row.Stream.MaxBytes = 0
		}
	}
	require.InDelta(t, ci.MaxBytes+ci.MaxBytes/10, listed.FileStore-reconcile.FileStore(without, topology.Retired()), 1, "each side rounds its own tenth up to a byte")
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
	rows := topology.Declared()
	rows = rows[slices.IndexFunc(rows, func(row topology.Store) bool { return row.Name() == topology.MeasureStream }):][:1]
	rows[0].Stream.MaxBytes = 1<<20 + 3
	require.Equal(t, int64(1_153_437), reconcile.FileStore(rows, nil))
}

type brokenWriter struct{}

func (brokenWriter) Write([]byte) (int, error) { return 0, errors.New("no space left on device") }

func TestTopologyListFailsWhenItsOutputCannotBeWritten(t *testing.T) {
	t.Parallel()
	var stderr bytes.Buffer
	require.Equal(t, 1, command.Command(t.Context(), []string{"list", "--json"}, brokenWriter{}, &stderr))
	require.Contains(t, stderr.String(), "no space left on device")
}
