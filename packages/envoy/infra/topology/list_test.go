//go:build unix

package topology_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	command "github.com/sjawhar/envoy/infra/topology"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/topology"
)

type listing struct {
	Version   string          `json:"version"`
	FileStore int64           `json:"fileStore"`
	Retired   []listedRetired `json:"retired"`
	Stores    []listedStore   `json:"stores"`
}

type listedRetired struct {
	Name      string   `json:"name"`
	MaxBytes  int64    `json:"maxBytes"`
	Replicas  int      `json:"replicas"`
	Consumers []string `json:"consumers"`
}

type listedStore struct {
	Name              string      `json:"name"`
	Kind              string      `json:"kind"`
	Owner             string      `json:"owner"`
	MaxBytes          int64       `json:"maxBytes"`
	MaxMsgs           int64       `json:"maxMsgs"`
	MaxAge            string      `json:"maxAge"`
	Replicas          int         `json:"replicas"`
	Consumers         []string    `json:"consumers"`
	Subjects          *[]string   `json:"subjects"`
	MaxMsgsPerSubject *int64      `json:"maxMsgsPerSubject"`
	MaxMsgSizeOwed    *listedOwed `json:"maxMsgSizeOwed"`
}

type listedOwed struct {
	Floor  int32    `json:"floor"`
	OwedBy []string `json:"owedBy"`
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

// `list --json` prints, with no hub, the file store a hub member needs for every row's byte limit
// with its Raft room, and every row in order with its kind, owner, limits, copies and durables;
// the CI events row comes out with its 72-hour age, three copies, its byte limit and ClickHouse's
// durable. Every row carries its maxMsgsPerSubject. ENVOY_NOTIFICATIONS and ENVOY_MAILBOXES, and
// no other row, list their owed max_msg_size with its floor and the issues that owe it.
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
	declared := topology.Declared()
	require.Equal(t, reconcile.FileStore(declared, topology.Retired()), listed.FileStore)
	require.Len(t, listed.Stores, len(declared))
	for i, store := range declared {
		require.Equal(t, store.Name(), listed.Stores[i].Name)
		require.Equal(t, store.Config().MaxBytes, listed.Stores[i].MaxBytes, store.Name())
		require.NotNil(t, listed.Stores[i].MaxMsgsPerSubject, "%s lists no maxMsgsPerSubject", store.Name())
		require.NotNil(t, listed.Stores[i].Subjects, "%s lists no subjects", store.Name())
		require.Equal(t, store.Config().Subjects, *listed.Stores[i].Subjects, "%s's subjects", store.Name())
		if listed.Stores[i].Name == "ENVOY_CI_REVISIONS" {
			t.Errorf("topology list includes an unmanaged stream: %s", listed.Stores[i].Name)
		}
	}
	privateProjects := listed.store(t, "KV_envoy_private_projects")
	require.Equal(t, "bucket", privateProjects.Kind)
	require.Equal(t, "0s", privateProjects.MaxAge)
	require.Equal(t, 3, privateProjects.Replicas)
	require.NotEmpty(t, privateProjects.Owner)
	require.Empty(t, privateProjects.Consumers)
	require.Equal(t, int64(1), *privateProjects.MaxMsgsPerSubject, "a bucket of history 1")
	ci := listed.store(t, "ENVOY_CI_EVENTS")
	require.Equal(t, "stream", ci.Kind)
	require.Equal(t, "72h0m0s", ci.MaxAge)
	require.Equal(t, 3, ci.Replicas)
	require.Positive(t, ci.MaxBytes)
	require.NotEmpty(t, ci.Owner)
	require.Equal(t, []string{"clickhouse-ci"}, ci.Consumers)
	copies := listed.store(t, "ENVOY_CI_COPIES")
	require.Equal(t, "stream", copies.Kind)
	require.Equal(t, "12h0m0s", copies.MaxAge)
	require.Equal(t, 3, copies.Replicas)
	require.Equal(t, int64(1_002_000_000_000), copies.MaxBytes)
	require.Equal(t, []string{"dispatch-ci"}, copies.Consumers)
	receipts := listed.store(t, "ENVOY_CI_RECEIPTS")
	require.Equal(t, "72h0m0s", receipts.MaxAge)
	require.Equal(t, 3, receipts.Replicas)
	require.Equal(t, int64(303_000_000_000), receipts.MaxBytes)
	require.Equal(t, []string{"dispatch-ci-receipts"}, receipts.Consumers)
	notifications := listed.store(t, topology.Stream)
	require.Equal(t, []string{topology.ClickHouseNotificationsDurable}, notifications.Consumers)
	require.Equal(t, int64(-1), *notifications.MaxMsgsPerSubject, "a stream that declares -1")
	require.Equal(t, int64(-1), *listed.store(t, topology.MailboxStream).MaxMsgsPerSubject, "a stream that sets none")
	control := listed.store(t, topology.ControlStream)
	require.Equal(t, "48h0m0s", control.MaxAge)
	require.LessOrEqual(t, control.MaxBytes, int64(0), "an unresolved row lists no byte limit")
	owedSizes := map[string]listedOwed{}
	for _, store := range listed.Stores {
		if store.MaxMsgSizeOwed != nil {
			owedSizes[store.Name] = *store.MaxMsgSizeOwed
		}
	}
	require.Equal(t, map[string]listedOwed{
		topology.Stream:        {Floor: 87_791, OwedBy: []string{"INFRA-7052"}},
		topology.MailboxStream: {Floor: 93_114 + int32(topology.RequestInfoHeaderMaxBytes), OwedBy: []string{"INFRA-7052", "INFRA-8535", "INFRA-8538"}},
	}, owedSizes, "the owed max_msg_sizes the listing names, each with its floor and owners")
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

// `list --json` prints the retired list in a field of its own, each stream with its last declared
// byte limit, copies and durables, and no store of the listing is one of them. The file store holds
// each one's limit beside the rows', with their Raft room.
//
// Controls: a file store that leaves the retired list out; a listing with no retired field, which
// decodes to none.
func TestTopologyListPrintsTheRetiredListApartFromTheStores(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	require.Equal(t, 0, command.Command(t.Context(), []string{"list", "--json"}, &stdout, &stderr), stderr.String())
	var listed listing
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &listed), stdout.String())
	require.Equal(t, []listedRetired{{Name: "ENVOY_CI_REVISIONS", MaxBytes: 50_776_244_224, Replicas: 3, Consumers: []string{"dispatch-ci-revisions"}}}, listed.Retired)
	require.False(t, slices.ContainsFunc(listed.Stores, func(store listedStore) bool { return store.Name == listed.Retired[0].Name }))
	require.Greater(t, listed.FileStore, reconcile.FileStore(topology.Declared(), nil))

	rows := []topology.Store{{Stream: &nats.StreamConfig{Name: "KEPT", MaxBytes: 1_000}}}
	data, err := command.ListingJSON(rows, []topology.RetiredStream{{Name: "GONE", MaxBytes: 500, Replicas: 3}})
	require.NoError(t, err)
	var fixture listing
	require.NoError(t, json.Unmarshal(data, &fixture), string(data))
	require.Equal(t, int64(1_650), fixture.FileStore)
	require.Equal(t, int64(1_100), reconcile.FileStore(rows, nil))

	data, err = command.ListingJSON(rows, nil)
	require.NoError(t, err)
	require.Contains(t, string(data), `"retired": []`, "a list with no name left is printed empty, not left out")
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
	var stdout, stderr bytes.Buffer
	require.Equal(t, 0, command.Command(t.Context(), []string{"list", "--json"}, &stdout, &stderr), stderr.String())
	var listed listing
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &listed), stdout.String())
	ci := listed.store(t, "ENVOY_CI_EVENTS")
	require.Equal(t, int64(298_605_084_672), ci.MaxBytes)
	without := topology.Declared()
	for _, row := range without {
		if row.Name() == "ENVOY_CI_EVENTS" {
			row.Stream.MaxBytes = 0
		}
	}
	require.Equal(t, int64(328_465_593_139), listed.FileStore-reconcile.FileStore(without, topology.Retired()))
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
