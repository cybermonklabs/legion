//go:build unix

package rendering

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	server "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/infra/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/testexec"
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

func TestNatsMemberLeavesAnUncappedSingleMembersFileStoreToTheServer(t *testing.T) {
	_, key := testnats.User(t)
	unset := renderedMemberOptions(t, key, "", NatsMemberConfig{Name: "upgraded", Primary: true})
	require.Zero(t, unset.JetStreamMaxStore, "a single member without maxFileStoreGb writes no max_file_store")
	capped := renderedMemberOptions(t, key, "", NatsMemberConfig{Name: "upgraded", Primary: true, MaxFileStoreGb: 1})
	require.Equal(t, int64(1<<30), capped.JetStreamMaxStore, "control: a given limit is written")
	upgraded := runMemberServer(t, unset)
	require.Positive(t, upgraded.JetStreamConfig().MaxStore, "the server sizes the store from its disk")

	launch, err := NatsLaunch(operatorAuthorization(key), []string{"fixture"}, nil, "server.conf")
	require.NoError(t, err)
	_, err = launch.Member(NatsMemberConfig{Name: "first", Primary: true, Cluster: "example-hub", Routes: []string{"127.0.0.1"}})
	var refused *core.InputError
	require.ErrorAs(t, err, &refused)
	require.Equal(t, "maxFileStoreGb", refused.Input, "a cluster member needs a limit: %v", err)
}

func TestNatsMemberWritesTheRoutePingBesideTheCalloutsClientPing(t *testing.T) {
	const (
		authKey       = "UDOLL5K64CAO7IWO3XJTHILQNTX2L4MQ7IWIAATEEPU42KK2I4QTPOT4"
		calloutIssuer = "AB2TCXFBYSIN24KFPVJARBN5CHCL4ZCV5SBWSONTZ2WYXS3XTAEK6S3G"
		calloutXKey   = "XBVCTZK3PV5Y7TBIVYTDZBP3O2YGHUUL7MMENN4DTZIREJCPGLTAF6EL"
	)
	withCallout := &core.Authorization{
		Users: []core.User{{Name: "example-auth", NKey: authKey, HasSeed: true,
			Publish: &core.Rules{Allow: []string{"$SYS._INBOX.>"}}, Subscribe: &core.Rules{Allow: []string{"$SYS.REQ.USER.AUTH"}},
		}},
		Callout: &core.AuthCallout{Issuer: calloutIssuer, XKey: calloutXKey, ServiceUser: "example-auth"},
	}
	password := strings.Repeat("p", 32)
	clustered := renderedOptions(t, withCallout, password, NatsMemberConfig{Name: "first", Primary: true, Cluster: "example-hub", MaxFileStoreGb: 1, Routes: []string{"127.0.0.1"}})
	require.Equal(t, 20*time.Second, clustered.PingInterval, "the callout's client ping")
	require.Equal(t, 2, clustered.MaxPingsOut)
	require.Equal(t, 30*time.Second, clustered.Cluster.PingInterval, "a route keeps 30 s beside the callout's 20 s client ping")
	require.Equal(t, 2, clustered.Cluster.MaxPingsOut)

	_, key := testnats.User(t)
	plain := renderedMemberOptions(t, key, password, NatsMemberConfig{Name: "first", Primary: true, Cluster: "example-hub", MaxFileStoreGb: 1, Routes: []string{"127.0.0.1"}})
	require.Equal(t, 30*time.Second, plain.Cluster.PingInterval, "a route without a callout")
	require.Equal(t, 2, plain.Cluster.MaxPingsOut)
	require.Zero(t, plain.PingInterval, "control: no callout, no client ping")

	single := renderedOptions(t, withCallout, "", NatsMemberConfig{Name: "solo", Primary: true})
	require.Equal(t, 20*time.Second, single.PingInterval)
	require.Zero(t, single.Cluster.PingInterval, "control: a single member writes no route")
}

type serverErrors struct {
	mu    sync.Mutex
	lines []string
}

func (l *serverErrors) Errorf(format string, v ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, fmt.Sprintf(format, v...))
}

func (l *serverErrors) logged() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.lines)
}

func (*serverErrors) Noticef(string, ...any) {}
func (*serverErrors) Warnf(string, ...any)   {}
func (*serverErrors) Fatalf(string, ...any)  {}
func (*serverErrors) Debugf(string, ...any)  {}
func (*serverErrors) Tracef(string, ...any)  {}

var cloudWatchTerm = regexp.MustCompile(`"([^"]*)"`)

func TestNatsJetStreamErrorFilterCountsTheServersFileLimitLine(t *testing.T) {
	serverLog := &serverErrors{}
	s, err := server.NewServer(&server.Options{Host: "127.0.0.1", Port: -1, JetStream: true, StoreDir: t.TempDir(), JetStreamMaxStore: 64 << 10})
	require.NoError(t, err)
	s.SetLogger(serverLog, false, false)
	go s.Start()
	t.Cleanup(func() {
		s.Shutdown()
		s.WaitForShutdown()
	})
	require.True(t, s.ReadyForConnections(5*time.Second))
	c := testnats.Connect(t, s.ClientURL())
	t.Cleanup(c.Close)
	js, err := c.JetStream()
	require.NoError(t, err)
	_, err = js.AddStream(&nats.StreamConfig{Name: "FILLS_THE_SERVER", Subjects: []string{"fill"}, Storage: nats.FileStorage})
	require.NoError(t, err)
	for i := 0; err == nil; i++ {
		require.Less(t, i, 1000, "the server stored 1000 KiB past its 64 KiB file store limit")
		_, err = js.Publish("fill", make([]byte, 1024))
	}
	require.ErrorContains(t, err, "insufficient resources")
	require.Eventually(t, func() bool { return len(serverLog.logged()) > 0 }, 5*time.Second, 20*time.Millisecond)
	lines := serverLog.logged()
	require.Len(t, lines, 1, "the server's errors: %q", lines)

	counted := map[string][]string{}
	for _, f := range NatsMetricFilters("example-bus", "example/NATS") {
		for _, term := range cloudWatchTerm.FindAllStringSubmatch(f.Pattern, -1) {
			if strings.Contains(lines[0], term[1]) {
				counted[f.MetricName] = append(counted[f.MetricName], term[1])
			}
		}
	}
	require.Equal(t, map[string][]string{"JetStreamErrors": {"JetStream file resource limits exceeded for server"}}, counted,
		"the server's refusal %q is counted once, by the file limit term alone, which no other term matched", lines[0])
}

func operatorAuthorization(key string) *core.Authorization {
	return &core.Authorization{Users: []core.User{{Name: "operator", NKey: key, HasSeed: true,
		Publish: &core.Rules{Allow: []string{">"}}, Subscribe: &core.Rules{Allow: []string{">"}},
	}}}
}

func renderedMemberOptions(t *testing.T, key, password string, member NatsMemberConfig) *server.Options {
	t.Helper()
	return renderedOptions(t, operatorAuthorization(key), password, member)
}

func renderedOptions(t *testing.T, auth *core.Authorization, password string, member NatsMemberConfig) *server.Options {
	t.Helper()
	root := t.TempDir()
	launch, err := NatsLaunch(auth, []string{"fixture"}, []string{"--store_dir", "/data"}, "server.conf")
	require.NoError(t, err)
	launch, err = launch.Member(member)
	require.NoError(t, err)
	script := launch.Script
	require.NotEmpty(t, script)
	require.NoError(t, testexec.WriteFile(filepath.Join(root, "nats-server"), []byte("#!/bin/sh\nexit 0\n"), 0o700))
	script = strings.ReplaceAll(script, "/data", "./data")
	script = strings.ReplaceAll(script, "/bin/busybox flock", "flock")
	require.NoError(t, os.Mkdir(filepath.Join(root, "data"), 0o700))
	cmd := exec.CommandContext(testwait.Context(t), "/bin/sh", "-ec", script)
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "PATH="+root+":"+os.Getenv("PATH"), routePasswordEnv+"="+password)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "%s", out)
	opts, err := server.ProcessConfigFile(filepath.Join(root, "server.conf"))
	require.NoError(t, err)
	require.Equal(t, "./data", opts.StoreDir)
	opts.StoreDir = filepath.Join(root, "data")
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
