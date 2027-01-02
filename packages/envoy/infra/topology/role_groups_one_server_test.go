//go:build unix

package topology

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

// A hub of one server can keep only one copy of a store, and every run there can have the same settings.
func TestAFirstRunOnOneServerKeepsOneCopyOfEachRoleStore(t *testing.T) {
	t.Parallel()
	seed, public := testnats.User(t)
	_, server := testnats.StartNkeyUsers(t, testnats.NkeyUser{Public: public})
	seedFile := filepath.Join(t.TempDir(), "topology.seed")
	require.NoError(t, os.WriteFile(seedFile, []byte(seed+"\n"), 0o600))
	conn, err := testnats.ConnectSeed(t, server, seed)
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)

	rows, err := SelectStores(natsgrant.RoleServiceStores())
	require.NoError(t, err)
	for i := range rows {
		stream := *rows[i].Stream
		stream.Replicas = 1
		rows[i].Stream, rows[i].MaxBytesCap = &stream, 64<<20
	}
	beside, err := storesBesideGroups(oneSet)
	require.NoError(t, err)
	first, err := readFirstGroups("create," + firstGroups)
	require.NoError(t, err)
	apply := func() ([]reconcile.Change, error) {
		start := time.Unix(0, 0).UTC()
		clk := clocktest.New(start)
		wait := &grantWait{
			clock: clk, end: start, stderr: io.Discard, stores: rows, besideGroups: beside, firstGroups: first,
			admit: func(ctx context.Context, bounded bool) (*attempt, error) {
				return admitted(ctx, clk, server, seedFile, nil, 0, start, io.Discard, bounded)
			},
		}
		defer wait.close()
		return wait.apply(testwait.Context(t))
	}

	_, err = apply()
	require.NoError(t, err)
	for _, name := range natsgrant.RoleServiceStores() {
		info, err := js.StreamInfo(name, nats.Context(testwait.Context(t)))
		require.NoError(t, err, name)
		require.Equal(t, 1, info.Config.Replicas, name)
		require.NotContains(t, info.Config.Metadata, topology.RoleGroupKeysMetadataKey, name)
	}
	for _, bucket := range []string{topology.RoleGroupsBucket, topology.RoleGroupsCopyBucket} {
		for _, key := range []string{bus.RoleGroupSmall, bus.RoleGroupRest} {
			_, err := js.GetLastMsg("KV_"+bucket, "$KV."+bucket+"."+key, nats.Context(testwait.Context(t)))
			require.NoError(t, err, "%s in %s", key, bucket)
		}
	}
	again, err := apply()
	require.NoError(t, err)
	require.Empty(t, again)

	for _, name := range []string{roleGroupsStream, roleGroupsCopy} {
		require.NoError(t, js.DeleteStream(name, nats.Context(testwait.Context(t))))
	}
	_, err = apply()
	require.ErrorContains(t, err, lostGroups)
	for _, name := range []string{roleGroupsStream, roleGroupsCopy} {
		_, err := js.StreamInfo(name, nats.Context(testwait.Context(t)))
		require.ErrorIs(t, err, nats.ErrStreamNotFound, name)
	}
}
