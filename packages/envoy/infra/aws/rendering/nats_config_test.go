//go:build unix

package rendering

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	server "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestNatsMemberRefusesARealStandaloneStoreBeforeChangingIt(t *testing.T) {
	root := t.TempDir()
	open := func() (*server.Server, nats.JetStreamContext) {
		s := runMemberServer(t, &server.Options{Host: "127.0.0.1", Port: -1, JetStream: true, StoreDir: root})
		c := testnats.Connect(t, s.ClientURL())
		t.Cleanup(c.Close)
		js, err := c.JetStream()
		require.NoError(t, err)
		return s, js
	}
	s, js := open()
	_, err := js.AddStream(&nats.StreamConfig{Name: "OLD_MAIL", Subjects: []string{"mail.old"}, Storage: nats.FileStorage})
	require.NoError(t, err)
	ack, err := js.Publish("mail.old", []byte("old mail stays on the mounted store"))
	require.NoError(t, err)
	s.Shutdown()
	s.WaitForShutdown()

	check := func(cluster, member string) ([]byte, error) {
		return exec.CommandContext(testwait.Context(t), "/bin/sh", "-ec", clusterStoreGuard(root, cluster, member)).CombinedOutput()
	}
	out, err := check("", "legacy-member")
	require.NoError(t, err, "%s", out)
	out, err = check("new-cluster", "legacy-member")
	require.Error(t, err)
	require.Contains(t, string(out), "Refusing to open a standalone JetStream store")
	_, err = os.Stat(filepath.Join(root, ".envoy-cluster-identity"))
	require.ErrorIs(t, err, os.ErrNotExist)
	_, recovered := open()
	message, err := recovered.GetMsg("OLD_MAIL", ack.Sequence)
	require.NoError(t, err)
	require.Equal(t, "old mail stays on the mounted store", string(message.Data))
}

func TestNatsMemberRendersAnAuthenticatedRouteAndBoundsItsFileStore(t *testing.T) {
	seed, key := testnats.User(t)
	password := strings.Repeat("p", 32)
	first := renderedMemberOptions(t, key, password, NatsMemberConfig{Name: "first", Primary: true, Cluster: "example-hub", MaxFileStoreGb: 9, Routes: []string{"127.0.0.1"}})
	first.Routes[0].Host = "127.0.0.1:1"
	one := runMemberServer(t, first)

	for _, row := range []struct {
		name, password string
		allowed        bool
	}{
		{"wrong-password", strings.Repeat("x", 32), false}, {"correct-password", password, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			opts := renderedMemberOptions(t, key, row.password, NatsMemberConfig{Name: row.name, Cluster: "example-hub", MaxFileStoreGb: 9, Routes: []string{"127.0.0.1"}})
			require.Len(t, opts.Routes, 1)
			opts.Routes[0].Host = net.JoinHostPort("127.0.0.1", strconv.Itoa(one.ClusterAddr().Port))
			two := runMemberServer(t, opts)
			if !row.allowed {
				require.Never(t, func() bool { return two.NumRoutes() > 0 }, time.Second, 20*time.Millisecond)
				return
			}
			require.Eventually(t, func() bool { return two.NumRoutes() > 0 }, 5*time.Second, 20*time.Millisecond)
			producer, err := testnats.ConnectSeed(t, one.ClientURL(), seed)
			require.NoError(t, err)
			t.Cleanup(producer.Close)
			consumer, err := testnats.ConnectSeed(t, two.ClientURL(), seed)
			require.NoError(t, err)
			t.Cleanup(consumer.Close)
			sub, err := consumer.SubscribeSync("member.route.check")
			require.NoError(t, err)
			require.NoError(t, consumer.Flush())
			require.Eventually(t, func() bool {
				if producer.Publish("member.route.check", []byte("cross-member marker")) != nil {
					return false
				}
				message, err := sub.NextMsg(100 * time.Millisecond)
				return err == nil && string(message.Data) == "cross-member marker"
			}, 5*time.Second, 20*time.Millisecond)
		})
	}

	standalone := renderedMemberOptions(t, key, "", NatsMemberConfig{Name: "restored", Primary: true, MaxFileStoreGb: 1, SyncAlways: true})
	require.True(t, standalone.SyncAlways)
	require.Equal(t, int64(1<<30), standalone.JetStreamMaxStore)
	solo := runMemberServer(t, standalone)
	producer, err := testnats.ConnectSeed(t, solo.ClientURL(), seed)
	require.NoError(t, err)
	t.Cleanup(producer.Close)
	js, err := producer.JetStream()
	require.NoError(t, err)
	_, err = js.AddStream(&nats.StreamConfig{Name: "TOO_BIG", Subjects: []string{"oversize"}, Storage: nats.FileStorage, MaxBytes: 2 << 30})
	require.ErrorContains(t, err, "insufficient storage resources")
	_, err = js.AddStream(&nats.StreamConfig{Name: "SMALL", Subjects: []string{"small"}, Storage: nats.FileStorage, MaxBytes: 1024, Discard: nats.DiscardNew})
	require.NoError(t, err)
	_, err = js.Publish("small", []byte("within the stream's limit"))
	require.NoError(t, err)
	_, err = js.Publish("small", make([]byte, 1024))
	require.ErrorContains(t, err, "maximum bytes exceeded")
}

func renderedMemberOptions(t *testing.T, key, password string, member NatsMemberConfig) *server.Options {
	t.Helper()
	root := t.TempDir()
	config := filepath.Join(root, "server.conf")
	auth := &core.Authorization{Users: []core.User{{Name: "operator", NKey: key, HasSeed: true,
		Publish: &core.Rules{Allow: []string{">"}}, Subscribe: &core.Rules{Allow: []string{">"}},
	}}}
	launch, err := NatsLaunch(auth, []string{"fixture"}, []string{"--store_dir", "/data"}, config)
	require.NoError(t, err)
	launch, err = launch.Member(member)
	require.NoError(t, err)
	script := launch.Script
	require.NotEmpty(t, script)
	launcher := filepath.Join(root, "nats-server")
	require.NoError(t, os.WriteFile(launcher, []byte("#!/bin/sh\nexit 0\n"), 0o700))
	script = strings.ReplaceAll(script, "/data", filepath.Join(root, "data"))
	script = strings.ReplaceAll(script, "/bin/busybox flock", "flock")
	require.NoError(t, os.Mkdir(filepath.Join(root, "data"), 0o700))
	cmd := exec.CommandContext(testwait.Context(t), "/bin/sh", "-ec", script)
	cmd.Env = append(os.Environ(), "PATH="+root+":"+os.Getenv("PATH"), routePasswordEnv+"="+password)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "%s", out)
	opts, err := server.ProcessConfigFile(config)
	require.NoError(t, err)
	require.Equal(t, member.Name, opts.ServerName)
	require.Equal(t, "127.0.0.1", opts.HTTPHost, "monitoring is local to the task")
	require.Equal(t, 8222, opts.HTTPPort)
	opts.Host, opts.Port, opts.HTTPPort = "127.0.0.1", -1, 0
	if member.Cluster != "" {
		require.Equal(t, 6222, opts.Cluster.Port)
		require.Equal(t, "route", opts.Cluster.Username)
		require.Equal(t, password, opts.Cluster.Password)
		opts.Cluster.Host, opts.Cluster.Port = "127.0.0.1", -1
	}
	return opts
}

func runMemberServer(t *testing.T, opts *server.Options) *server.Server {
	t.Helper()
	s, err := server.NewServer(opts)
	require.NoError(t, err)
	go s.Start()
	t.Cleanup(func() {
		s.Shutdown()
		s.WaitForShutdown()
	})
	require.True(t, s.ReadyForConnections(5*time.Second), fmt.Sprintf("%s did not open its client socket", opts.ServerName))
	return s
}
