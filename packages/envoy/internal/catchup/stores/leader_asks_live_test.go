//go:build natslive

package stores

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvpublish"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

func TestARecordIsReadBesideAServerThatKnowsNoLeader(t *testing.T) {
	t.Parallel()
	cluster, admin, _ := recordsCluster(t)
	_, err := kvpublish.Update(testnats.Context(t), admin, recordsSubject+"session.ses_a", []byte(`{"v":1}`), 0)
	require.NoError(t, err)
	requireReadsBesideTheMember(t, testnats.StartLeaderlessMember(t, cluster.URLs()[0], recordsStream))
}

func TestAPassOfTheWriterGivesTheReaderTheListOfPrivateProjectsAgain(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, key, state string
		projects         []string
	}{
		{"a private project", "PRIV", "committed", []string{"PRIV"}},
		{"an old deletion", "PRIV", "cancelled", nil},
		{"the completion marker", bus.PrivateProjectsSyncedKey, "committed", []string{"PRIV"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			cluster, _, js := recordsCluster(t)
			const stream = "KV_" + bus.PrivateProjectsBucket
			for _, declared := range topology.Declared() {
				if declared.Name() == stream {
					config := declared.Config()
					config.Metadata = map[string]string{bus.StreamIDMetadataKey: "private-a"}
					createStream(t, cluster, config)
				}
			}
			says := bus.ProjectPrivacy{Explained: true, Newest: 1, NewestState: "committed"}
			pass := func(url string) bus.PrivateProjectsSync {
				writer, err := bus.ConnectPrivateProjects([]string{url}, bus.WithName("private-projects-writer"),
					bus.WithEnvironment(func(string) (string, bool) { return "", false }))
				require.NoError(t, err)
				defer writer.Close()
				synced, err := writer.Sync(testnats.Context(t), func(context.Context, map[string]int64) (map[string]bus.ProjectPrivacy, error) {
					return map[string]bus.ProjectPrivacy{"PRIV": says}, nil
				})
				require.NoError(t, err)
				return synced
			}
			pass(cluster.URLs()[0])
			if row.state == "cancelled" {
				says.Newest, says.NewestState = 2, row.state
				pass(cluster.URLs()[0])
			}
			subject := testnats.KVSubject(bus.PrivateProjectsBucket, row.key)
			newest := func() uint64 {
				message, err := js.GetLastMsg(stream, subject)
				if err != nil {
					return 0
				}
				return message.Sequence
			}
			damaged := newest()
			require.NotZero(t, damaged)
			unread := bustest.StartUnreadableKeys(t, cluster.URLs()[0], bus.PrivateProjectsBucket)
			unread.FailWhere(func(asked bustest.StoredRead) bool {
				return asked.Seq == damaged || asked.Subject == subject && newest() == damaged
			})
			store := connectedStore(t, unread.URL())
			_, err := store.ReadPrivateProjects(testnats.Context(t))
			require.ErrorIs(t, err, bus.ErrUnreadableSubject)
			pass(unread.URL())
			got, err := store.ReadPrivateProjects(testnats.Context(t))
			require.NoError(t, err)
			require.Equal(t, row.projects, got.Projects)
		})
	}
}
