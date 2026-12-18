//go:build unix

package topology_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/topology"
)

// listing is the object `list --json` prints, in the shape the hub's storage sizing reads: the
// table's version, the digest of its inputs, the file store each hub member needs and every row.
type listing struct {
	Version      string `json:"version"`
	InputsDigest string `json:"inputsDigest"`
	FileStore    int64  `json:"fileStore"`
	Stores       []struct {
		Name      string   `json:"name"`
		Kind      string   `json:"kind"`
		Owner     string   `json:"owner"`
		MaxBytes  int64    `json:"maxBytes"`
		MaxMsgs   int64    `json:"maxMsgs"`
		MaxAge    string   `json:"maxAge"`
		Replicas  int      `json:"replicas"`
		Consumers []string `json:"consumers"`
	} `json:"stores"`
}

// `list --json` prints, with no hub, the table's version, its inputs' digest, the file store a
// hub member needs for every row's byte limit with its Raft room, and every row in order with its
// kind, owner, limits, copies and durables; the CI events row comes out with its 72-hour age,
// three copies, its byte limit and no durable.
func TestTopologyListPrintsTheTableAsJSON(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	require.Equal(t, 0, run(t.Context(), []string{"list", "--json"}, "", &stdout, &stderr), stderr.String())
	var listed listing
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &listed), stdout.String())
	declared := topology.Declared()
	require.Equal(t, topology.Version, listed.Version)
	require.Equal(t, declared[0].Config().Metadata[topology.InputsMetadataKey], listed.InputsDigest)
	require.Equal(t, reconcile.FileStore(declared), listed.FileStore)
	require.Len(t, listed.Stores, len(declared))
	for i, store := range declared {
		require.Equal(t, store.Name(), listed.Stores[i].Name)
		require.Equal(t, store.Config().MaxBytes, listed.Stores[i].MaxBytes, store.Name())
	}
	ci := listed.Stores[len(listed.Stores)-1]
	require.Equal(t, "ENVOY_CI_EVENTS", ci.Name)
	require.Equal(t, "stream", ci.Kind)
	require.Equal(t, "72h0m0s", ci.MaxAge)
	require.Equal(t, 3, ci.Replicas)
	require.Positive(t, ci.MaxBytes)
	require.NotEmpty(t, ci.Owner)
	require.Empty(t, ci.Consumers)
	require.Equal(t, []string{"dispatch-ci-revisions"}, listed.Stores[0].Consumers)
}

// `list` prints JSON alone, so a call without --json is a usage error.
func TestTopologyListRequiresJSON(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	require.Equal(t, 2, run(t.Context(), []string{"list"}, "", &stdout, &stderr))
	require.Empty(t, stdout.String())
	require.Contains(t, stderr.String(), "--json")
}

// The file store a hub member needs is every row's byte limit with a tenth more for Raft, in whole
// bytes rounded up: 1 MiB and 3 bytes need 1,153,437 bytes, not 1,153,436.
func TestTheFileStoreIsTheByteLimitsWithTheirRaftRoom(t *testing.T) {
	t.Parallel()
	rows := topology.Declared()[2:3]
	rows[0].Stream.MaxBytes = 1<<20 + 3
	require.Equal(t, int64(1_153_437), reconcile.FileStore(rows))
}

type brokenWriter struct{}

func (brokenWriter) Write([]byte) (int, error) { return 0, errors.New("no space left on device") }

// `list --json` exits 1 and names the failure when its output cannot be written, so a caller does
// not take an empty table for the declared one.
func TestTopologyListFailsWhenItsOutputCannotBeWritten(t *testing.T) {
	t.Parallel()
	var stderr bytes.Buffer
	require.Equal(t, 1, run(t.Context(), []string{"list", "--json"}, "", brokenWriter{}, &stderr))
	require.Contains(t, stderr.String(), "no space left on device")
}
