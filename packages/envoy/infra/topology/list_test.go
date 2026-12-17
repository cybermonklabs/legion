//go:build unix

package topology_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/topology"
)

// `list --json` prints every row of the table in order, with no hub, each with the stream
// configuration nats-server is given for it; the CI events row comes out with its subjects,
// retention, age, replicas and byte limit, its owner, no consumer and the readings its limit
// takes.
func TestTopologyListPrintsTheTableAsJSON(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	require.Equal(t, 0, run(t.Context(), []string{"list", "--json"}, "", &stdout, &stderr), stderr.String())
	var listed []struct {
		Name      string            `json:"name"`
		Kind      string            `json:"kind"`
		Owner     string            `json:"owner"`
		Stream    nats.StreamConfig `json:"stream"`
		Consumers []json.RawMessage `json:"consumers"`
		Limit     *struct {
			Size struct{ Value string } `json:"Size"`
		} `json:"limit"`
	}
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &listed), stdout.String())
	declared := topology.Declared()
	require.Len(t, listed, len(declared))
	for i, store := range declared {
		require.Equal(t, store.Name(), listed[i].Name)
		require.Equal(t, store.Config().MaxBytes, listed[i].Stream.MaxBytes, store.Name())
	}
	ci := listed[len(listed)-1]
	require.Equal(t, "ENVOY_CI_EVENTS", ci.Name)
	require.Equal(t, "stream", ci.Kind)
	require.Equal(t, []string{"notifications.ci.>"}, ci.Stream.Subjects)
	require.Equal(t, nats.LimitsPolicy, ci.Stream.Retention)
	require.Equal(t, nats.DiscardOld, ci.Stream.Discard)
	require.Equal(t, 3, ci.Stream.Replicas)
	require.EqualValues(t, 72*3600, ci.Stream.MaxAge.Seconds())
	require.Positive(t, ci.Stream.MaxBytes)
	require.NotEmpty(t, ci.Owner)
	require.Empty(t, ci.Consumers)
	require.NotNil(t, ci.Limit)
	require.NotEmpty(t, ci.Limit.Size.Value)

	stdout.Reset()
	require.Equal(t, 0, run(t.Context(), []string{"list"}, "", &stdout, &stderr), stderr.String())
	require.Contains(t, lines(stdout.String()), "stream ENVOY_CI_EVENTS owner "+ci.Owner)
}

// brokenWriter refuses every write, as a full disk or a closed pipe does.
type brokenWriter struct{}

func (brokenWriter) Write([]byte) (int, error) { return 0, errors.New("no space left on device") }

// `list` exits 1 and names the failure when its output cannot be written, in either form, so a
// caller does not take an empty table for the declared one.
func TestTopologyListFailsWhenItsOutputCannotBeWritten(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{{"list"}, {"list", "--json"}} {
		var stderr bytes.Buffer
		require.Equal(t, 1, run(t.Context(), args, "", brokenWriter{}, &stderr), "%v", args)
		require.Contains(t, stderr.String(), "no space left on device", "%v", args)
	}
}
