package logmove

import (
	"bytes"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"k8s.io/client-go/kubernetes"
)

func TestACommandThatCannotRunNamesWhatIsWrong(t *testing.T) {
	t.Parallel()
	servers := []string{"--old-servers", "nats://old", "--new-servers", "nats://new", "--token-file", "/none"}
	deployment := []string{"--namespace", "n", "--log-service", "s", "--old-name", "o", "--new-name", "w", "--listener", "l", "--new-health", "http://h"}
	for _, row := range []struct {
		args []string
		want string
		code int
	}{
		{nil, "the command is copy, compare, switch or back", 1},
		{[]string{"move"}, "the command is copy, compare, switch or back", 1},
		{[]string{"copy"}, "is required", 1},
		{append([]string{"switch"}, servers...), "is required", 1},
		{slices.Concat([]string{"switch"}, servers, deployment, []string{"--limit", "0s"}), "--limit must be above 0", 1},
		{slices.Concat([]string{"copy"}, servers, []string{"--stores", "ENVOY_MAILBOXES"}), `"ENVOY_MAILBOXES", which is no store of the move`, 1},
		{slices.Concat([]string{"copy"}, servers, []string{"--again", "ENVOY_MAILBOXES"}), "--again names ENVOY_MAILBOXES", 1},
		{slices.Concat([]string{"copy"}, servers, []string{"--max-bytes", "ENVOY_CI_COPIES"}), "want <store>=<bytes>", 1},
		{slices.Concat([]string{"compare"}, servers, []string{"--limit", "1m"}), "not defined: -limit", 1},
		{slices.Concat([]string{"copy"}, servers, []string{"now"}), "no words after its flags", 1},
		{slices.Concat([]string{"copy"}, servers, []string{"--max-bytes", "ENVOY_CI_COPIES=5"}), "--token-file", 1},
		{slices.Concat([]string{"switch"}, servers, deployment), "--token-file", 3},
		{slices.Concat([]string{"back"}, servers, deployment), "--token-file", 3},
	} {
		t.Run(strings.Join(row.args, " "), func(t *testing.T) {
			t.Parallel()
			var out, problem bytes.Buffer
			code := Command(t.Context(), row.args, &out, &problem, func() (kubernetes.Interface, error) { return nil, errors.New("no cluster") })
			require.Equal(t, row.code, code)
			require.Contains(t, problem.String(), row.want)
		})
	}
}

func TestTheStoresThatGoOver(t *testing.T) {
	t.Parallel()
	all, err := options{}.chosen()
	require.NoError(t, err)
	require.Equal(t, []string{
		"ENVOY_CI_COPIES", "ENVOY_CI_RECEIPTS", "ENVOY_NOTIFICATIONS", "KV_envoy_ci_state", "KV_envoy_dpop_proofs", "KV_envoy_presence", "KV_envoy_private_projects", "KV_envoy_transfers", "KV_legion_agents",
	}, all)
	named, err := options{stores: "KV_envoy_transfers,ENVOY_NOTIFICATIONS"}.chosen()
	require.NoError(t, err)
	require.Equal(t, []string{"ENVOY_NOTIFICATIONS", "KV_envoy_transfers"}, named)
}
