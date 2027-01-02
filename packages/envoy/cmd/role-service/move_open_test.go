package main

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/movecheck"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/rolestore/rolestoretest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscensus"
	"github.com/sjawhar/envoy/natsversion"
	"github.com/sjawhar/envoy/testnatsstream"
)

var quiet = slog.New(slog.DiscardHandler)

// settingsOn are the settings for servers that run. Own are those of the role service, and nil where the stack has one set.
func settingsOn(t *testing.T, log, own *testnats.Cluster) []string {
	t.Helper()
	addresses := func(prefix string, c *testnats.Cluster) string {
		var all []string
		for _, server := range c.Servers {
			address, err := url.Parse(server.URL())
			require.NoError(t, err)
			all = append(all, prefix+server.Name()+"="+address.Host)
		}
		return strings.Join(all, ",")
	}
	r := &moveRig{t: t, files: t.TempDir()}
	env := []string{
		"NATS_URLS=" + log.URL(), "NATS_SERVER_ADDRESSES=" + addresses("", log), "NATIVE_NATS_SERVER_ADDRESSES=none",
		"NATS_SERVICE_TOKEN_FILE=" + r.file("token", "a token"), "ENVOY_MESSAGE_ID_KEY_FILE=" + r.file("key", strings.Repeat("ab", 32)),
		"ENVOY_DISPATCH_IDENTITY=none",
	}
	if own != nil {
		env = append(env, "NATIVE_NATS_URLS="+own.URL(), "NATIVE_NATS_SERVER_ADDRESSES="+addresses("own-", own))
	}
	return env
}

// callOn is a call on servers that run.
func callOn(t *testing.T, log, own *testnats.Cluster) moveCall {
	t.Helper()
	call, err := readMoveArguments([]string{"--group=small", "--to=listener"}, nil)
	require.NoError(t, err)
	call, err = call.withSettings(settingsOn(t, log, own))
	require.NoError(t, err)
	return call
}

// signedIn are the names of the connections of a move that are open at the servers.
func signedIn(t *testing.T, servers ...*testnats.Server) []string {
	t.Helper()
	var names []string
	for _, server := range servers {
		for _, connection := range server.Connections(t) {
			if connection.Stop == nil && strings.HasPrefix(connection.Name, "envoy-role-move") {
				names = append(names, connection.Name)
			}
		}
	}
	slices.Sort(names)
	return names
}

// provision makes the stores that a start opens on the servers of the log.
func provision(t *testing.T, log *testnats.Cluster) {
	t.Helper()
	conn := testnats.Connect(t, log.URL())
	rolestoretest.Provision(t, log, conn)
	log.CreateKeyValue(t, conn, &nats.KeyValueConfig{Bucket: bus.KnownSessionBucket})
}

// The stop and the opening of a group on real stores. The servers of a test have no system account and another build than a
// stack, so what they show is given here, and the last look ten minutes later is left out.
func TestAGroupOpensOnRealStores(t *testing.T) {
	log := testnats.StartCluster(t, 3)
	provision(t, log)
	conn := testnats.Connect(t, log.URL())
	js, err := conn.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	stream := bustest.ProvisionStream(t, log.URLs(), testnatsstream.Settings{})
	stream.Subjects = append(stream.Subjects, native.NoticePrefix+">")
	_, err = js.UpdateStream(&stream)
	require.NoError(t, err)
	if _, err := js.KeyValue(bus.RoleClaimBucket); errors.Is(err, nats.ErrBucketNotFound) {
		log.CreateKeyValue(t, conn, &nats.KeyValueConfig{Bucket: bus.RoleClaimBucket})
	}
	rolestoretest.Serve(t, conn, roles.Group{Side: roles.GroupListener, Roles: []string{"ACME.reviewer"}}, roles.Group{Side: roles.GroupListener})

	build := natsversion.HubBuild{Version: "2.15.4", GitCommit: "abc1234"}
	found := movecheck.Found{
		Rule:        natsversion.HubRule{Patched: []natsversion.HubBuild{build}},
		Builds:      []movecheck.Build{{Server: movecheck.Server{Name: "log-1"}, Said: "log-1", Build: build}},
		Connections: []natscensus.Connection{{Server: "log-1", ClientName: "envoy-listener one role-rules=2 role-keys=yes"}},
		Sessions:    movecheck.Store{Name: movecheck.SessionStore, State: movecheck.StoreReady},
	}
	reach := moveReach{
		builds: func(context.Context, ...[]movecheck.Server) []movecheck.Build { return found.Builds },
		open: func(ctx context.Context, call moveCall, lost func(error)) (moveStores, error) {
			stores, err := openStores(quiet)(ctx, call, lost)
			stores.ask = func(context.Context) movecheck.Found { return found }
			return stores, err
		},
	}
	env := settingsOn(t, log, nil)
	status := func() ended {
		var out, errs bytes.Buffer
		return read(t, runMove(testwait.Context(t), []string{"--group=small", "--status"}, env, &out, &errs, reach), out.String(), errs.String())
	}
	before := status()
	require.Zero(t, before.code, before.out+before.err)
	require.Equal(t, standing{"listener", "no"}, before.standing, before.out)

	ctx, stop := context.WithCancel(testwait.Context(t))
	defer stop()
	out, errs := &stopsAt{text: "The group is open", stop: stop}, &bytes.Buffer{}
	code := runMove(ctx, append([]string{"--group=small"}, toService[1:]...), env, out, errs, reach)
	t.Log(out.String())
	opened := read(t, code, out.String(), errs.String())
	require.Equal(t, "unfinished", opened.word, opened.err)
	require.Equal(t, standing{"service", "yes"}, opened.standing)
	require.Equal(t, standing{"service", "yes"}, status().standing)
}

func TestEachConnectionOfAMoveThatIsLostEndsItsStart(t *testing.T) {
	log, own := testnats.StartCluster(t, 3), testnats.StartCluster(t, 3)
	provision(t, log)
	oneSet, twoSets := callOn(t, log, nil), callOn(t, log, own)
	all := []string{"envoy-role-move", "envoy-role-move-census", listenersConnection}
	for _, row := range []struct {
		lost string
		at   *testnats.Cluster
		call moveCall
	}{
		{all[0], log, oneSet}, {all[1], log, oneSet}, {all[2], log, oneSet}, {all[0], log, twoSets}, {all[0], own, twoSets},
	} {
		lost := make(chan error, 16)
		stores, err := openStores(quiet)(t.Context(), row.call, func(err error) { lost <- err })
		require.NoError(t, err)
		require.Equal(t, all, signedIn(t, log.Servers...))
		if len(row.call.own) > 0 {
			require.Equal(t, all[:1], signedIn(t, own.Servers...))
		}
		require.Empty(t, lost)
		for _, server := range row.at.Servers {
			if slices.Contains(signedIn(t, server), row.lost) {
				require.Equal(t, 1, server.DisconnectClient(t, row.lost))
			}
		}
		require.ErrorContains(t, testwait.Receive(t, "the loss of "+row.lost, lost), row.lost+": ")
		stores.close()
		for name, cluster := range map[string]*testnats.Cluster{"the log": log, "the role service": own} {
			testwait.Until(t, "the servers of "+name+" to have no connection of the move", func() ([]string, bool) {
				names := signedIn(t, cluster.Servers...)
				return names, len(names) == 0
			})
		}
	}
}

func TestAStartThatCannotConnectEverywhereLeavesNothingOpen(t *testing.T) {
	log, own := testnats.StartCluster(t, 3), testnats.StartCluster(t, 3)
	call := callOn(t, log, own)
	_, err := openStores(quiet)(t.Context(), call, func(error) {})
	require.Error(t, err, "no server has the list of private projects")
	provision(t, log)
	for _, server := range own.Servers {
		server.Stop(t)
	}
	_, err = openStores(quiet)(t.Context(), call, func(error) {})
	require.Error(t, err)
	testwait.Until(t, "the server to have no connection of the move", func() ([]string, bool) {
		names := signedIn(t, log.Servers...)
		return names, len(names) == 0
	})
}
