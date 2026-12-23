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
// three copies, its byte limit and ClickHouse's durable, and the three rows after intake's two,
// the merge-state and webhook redelivery buckets and the presence bucket's stream, with their
// owners, ages and copies, no byte limit and no durable.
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
	privateProjects := listed.Stores[4]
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
	require.Equal(t, []string{"dispatch-ci-revisions"}, listed.Stores[0].Consumers)
	type row struct {
		Name, Kind, Owner, MaxAge string
		MaxBytes                  int64
		Replicas                  int
		Consumers                 []string
	}
	var after []row
	for _, store := range listed.Stores[8:] {
		after = append(after, row{store.Name, store.Kind, store.Owner, store.MaxAge, store.MaxBytes, store.Replicas, store.Consumers})
	}
	require.Equal(t, []row{
		{"KV_envoy_merge_state", "bucket", "dispatch://INFRA-8494", "0s", -1, 3, []string{}},
		{"KV_envoy_webhook_redelivery", "bucket", "dispatch://INFRA-7173", "72h0m0s", -1, 3, []string{}},
		{"KV_envoy_presence", "stream", "dispatch://INFRA-7053", "1h0m0s", -1, 3, []string{}},
	}, after)
	require.Equal(t, "bucket", listed.Stores[1].Kind)
}

func TestTopologyListIncludesIntake(t *testing.T) {
	var stdout, stderr bytes.Buffer
	require.Equal(t, 0, run(t.Context(), []string{"list", "--json"}, "", &stdout, &stderr), stderr.String())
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

func TestTopologyApplyRecognizesGoogleAudience(t *testing.T) {
	var stdout, stderr bytes.Buffer
	// Without --servers, argument validation must stop before requesting a token.
	require.Equal(t, 2, run(t.Context(), []string{"apply", "--google-audience", "test-topology"}, "", &stdout, &stderr))
	require.Contains(t, stderr.String(), "--servers is required")
	require.NotContains(t, stderr.String(), "a flag it does not take")
}

func TestTopologyApplyRefusesGoogleAudienceWithAnyOtherCredential(t *testing.T) {
	for _, other := range []string{"--token-file", "--seed-file"} {
		var stdout, stderr bytes.Buffer
		require.Equal(t, 2, run(t.Context(), []string{"apply", "--google-audience", "test-topology", other, "unread"}, "", &stdout, &stderr))
		require.Contains(t, stderr.String(), "exactly one of --token-file, --seed-file and --google-audience")
		require.NotContains(t, stderr.String(), "--servers is required")
	}
}

// `list --json` prints the CI events row at its byte limit, sized for workflow_job and
// workflow_run together, 134,836,387,840 bytes, and the file store a hub member needs exceeds the
// one for the row at the workflow_job load alone, 106,184,048,640 bytes, by the rise with its
// tenth for Raft: 1.1 × 28,652,339,200 bytes.
func TestTopologyListPrintsTheCIEventsRowAtBothKindsLimit(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	require.Equal(t, 0, run(t.Context(), []string{"list", "--json"}, "", &stdout, &stderr), stderr.String())
	var listed listing
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &listed), stdout.String())
	ci := listed.Stores[5]
	require.Equal(t, "ENVOY_CI_EVENTS", ci.Name)
	require.Equal(t, int64(134_836_387_840), ci.MaxBytes)
	jobsAlone := topology.Declared()
	for _, row := range jobsAlone {
		if row.Name() == "ENVOY_CI_EVENTS" {
			row.Stream.MaxBytes = 106_184_048_640
		}
	}
	require.Equal(t, int64(31_517_573_120), listed.FileStore-reconcile.FileStore(jobsAlone))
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
