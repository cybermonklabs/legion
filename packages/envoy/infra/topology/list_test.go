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

func TestTopologyListGivesEachRowItsMaxMsgsPerSubject(t *testing.T) {
	t.Parallel()
	data, err := command.ListingJSON([]topology.Store{
		{Bucket: &nats.KeyValueConfig{Bucket: "kept", History: 5}},
		{Bucket: &nats.KeyValueConfig{Bucket: "latest"}},
		{Stream: &nats.StreamConfig{Name: "PER_SUBJECT", MaxMsgsPerSubject: 3}},
		{Stream: &nats.StreamConfig{Name: "UNLIMITED"}},
		{Object: &nats.ObjectStoreConfig{Bucket: "bodies"}},
	})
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

func TestTopologyListKeepsUnresolvedMessageSizeOwed(t *testing.T) {
	t.Parallel()
	data, err := command.ListingJSON([]topology.Store{{
		Stream: &nats.StreamConfig{Name: "OWED", MaxBytes: 0},
		MaxMsgSizeOwed: &topology.OwedLimit{
			Floor: 123,
			Owed:  []string{"INFRA-8538: retained wrapper", "INFRA-7052: retained source"},
		},
	}})
	require.NoError(t, err)
	var listed struct {
		Stores []struct {
			MaxBytes       int64 `json:"maxBytes"`
			MaxMsgSizeOwed struct {
				Floor  int32    `json:"floor"`
				OwedBy []string `json:"owedBy"`
			} `json:"maxMsgSizeOwed"`
		} `json:"stores"`
	}
	require.NoError(t, json.Unmarshal(data, &listed))
	require.Len(t, listed.Stores, 1)
	require.Zero(t, listed.Stores[0].MaxBytes)
	require.EqualValues(t, 123, listed.Stores[0].MaxMsgSizeOwed.Floor)
	require.Equal(t, []string{"INFRA-7052", "INFRA-8538"}, listed.Stores[0].MaxMsgSizeOwed.OwedBy)
}
