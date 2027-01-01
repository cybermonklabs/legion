//go:build natslive

package stores

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/kvpublish"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func TestEachSessionOfTheIndexIsNamedOnce(t *testing.T) {
	t.Parallel()
	cluster, admin, _ := recordsCluster(t)
	createStream(t, cluster, logConfig("log-a"))
	createStream(t, cluster, fanoutConfig())
	store := connectedStore(t, cluster.URL())
	rows, err := store.FanoutSessions(testnats.Context(t))
	require.NoError(t, err)
	require.Empty(t, rows)
	lists, err := store.ListedSessions(testnats.Context(t))
	require.NoError(t, err)
	require.Empty(t, lists)

	key := func(key string, err error) string {
		require.NoError(t, err)
		return "$KV." + native.FanoutBucket + "." + key
	}
	longer := strings.Repeat("a", 201)
	for _, subject := range []string{
		key(native.FanoutRowKey(6, "ses_b")), key(native.FanoutRowKey(6, "ses_b")),
		key(native.FanoutRowKey(2, "ses_a")), key(native.FanoutRowKey(7, "ses_a")),
		key(native.FanoutRowKey(1, longer)), key(native.FanoutBehindKey(1, "ses_behind")), key(native.FanoutPlaceKey(1)),
		native.SessionListPrefix + "ses_d", native.SessionListPrefix + "ses_c", native.SessionListPrefix + "ses_d",
		native.SessionListPrefix + longer, native.SessionListPrefix + "ses_e.part",
	} {
		_, err := kvpublish.Put(testnats.Context(t), admin, subject, []byte("{}"))
		require.NoError(t, err, subject)
	}
	rows, err = store.FanoutSessions(testnats.Context(t))
	require.NoError(t, err)
	require.Equal(t, []string{"ses_a", "ses_b"}, rows)
	lists, err = store.ListedSessions(testnats.Context(t))
	require.NoError(t, err)
	require.Equal(t, []string{"ses_c", "ses_d"}, lists)
}
