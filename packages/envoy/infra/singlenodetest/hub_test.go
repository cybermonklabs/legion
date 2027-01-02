// Package singlenodetest_test runs the parts of the one-machine setup as its Compose file starts them.
package singlenodetest_test

import (
	"bytes"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/sjawhar/envoy/infra/singlenode"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/topology"
)

const composeDir = "../../deploy/compose"

type mount struct{ Type, Source, Target string }

func (m *mount) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind == yaml.ScalarNode {
		name, target, _ := strings.Cut(node.Value, ":")
		target, _, _ = strings.Cut(target, ":")
		*m = mount{Type: "volume", Source: name, Target: target}
		return nil
	}
	type long mount
	return node.Decode((*long)(m))
}

type service struct {
	Image       string
	User        string
	Command     []string
	Environment map[string]string
	Ports       []string
	NetworkMode string `yaml:"network_mode"`
	Volumes     []mount
}

type machine struct {
	services map[string]service
	volumes  map[string]string
	files    map[string]string
}

type composeFile struct {
	Services map[string]service
	Volumes  map[string]any
	Configs  map[string]struct{ Content string }
}

func readCompose(t *testing.T, path string) (file composeFile) {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	require.NoError(t, yaml.Unmarshal(data, &file))
	return file
}

func newMachine(t *testing.T) machine {
	t.Helper()
	file := readCompose(t, filepath.Join(composeDir, "single-node.compose.yml"))
	m := machine{services: file.Services, volumes: map[string]string{}, files: map[string]string{}}
	for name := range file.Volumes {
		m.volumes[name] = t.TempDir()
	}
	for name, config := range file.Configs {
		m.files[name] = config.Content
	}
	return m
}

var composeDefault = regexp.MustCompile(`\$\{[A-Z_]+:-([^}]*)\}`)

func (m machine) command(t *testing.T, name string) []string {
	t.Helper()
	run, known := m.services[name]
	require.True(t, known, "the setup has no service %s", name)
	root := t.TempDir()
	for _, mounted := range run.Volumes {
		source := m.volumes[mounted.Source]
		if mounted.Type == "bind" {
			source = mounted.Source
			if !filepath.IsAbs(source) {
				var err error
				source, err = filepath.Abs(filepath.Join(composeDir, source))
				require.NoError(t, err)
			}
		}
		require.NotEmpty(t, source, "the setup has no volume %s", mounted.Source)
		target := filepath.Join(root, mounted.Target)
		require.NoError(t, os.MkdirAll(filepath.Dir(target), 0o700))
		require.NoError(t, os.Symlink(source, target))
	}
	args := make([]string, 0, len(run.Command))
	for _, arg := range run.Command {
		flagName, value, given := strings.Cut(composeDefault.ReplaceAllString(arg, "$1"), "=")
		if strings.HasPrefix(value, "/") {
			value = filepath.Join(root, value)
		}
		if given {
			flagName += "=" + value
		}
		args = append(args, flagName)
	}
	return args
}

func flagValue(t *testing.T, args []string, name string) string {
	t.Helper()
	for _, arg := range args {
		if value, found := strings.CutPrefix(arg, name+"="); found {
			return value
		}
	}
	t.Fatalf("no %s in %v", name, args)
	return ""
}

func (m machine) init(t *testing.T) {
	t.Helper()
	args := m.command(t, "init")
	require.Equal(t, "single-node", args[0])
	if own := os.Getuid(); own != 0 {
		args = slices.DeleteFunc(args, func(arg string) bool { return strings.HasPrefix(arg, "--directory=") })
		for i, arg := range args {
			for _, service := range []string{"stores", "login"} {
				if strings.HasPrefix(arg, "--user="+service+":") {
					args[i] = fmt.Sprintf("--user=%s:%d", service, own)
				}
			}
		}
	}
	args = append(args, "--passwd=/dev/null", "--image-tag=105.0.0")
	var out bytes.Buffer
	require.Zero(t, singlenode.Command(args[1:], &out, &out), out.String())
}

func startHub(t *testing.T, command []string) (server *natsserver.Server, stop func()) {
	t.Helper()
	flags := flag.NewFlagSet("nats-server", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	opts, err := natsserver.ConfigureOptions(flags, command, nil, nil, nil)
	natsserver.FlagSnapshot = nil
	require.NoError(t, err)
	require.Equal(t, [6]int{}, [6]int{opts.HTTPSPort, opts.Websocket.Port, opts.MQTT.Port, opts.LeafNode.Port, opts.Gateway.Port, opts.Cluster.Port}, "the server opens a port that other machines may reach")
	opts.Host, opts.Port, opts.HTTPPort, opts.NoSigs = "127.0.0.1", -1, -1, true
	return testnats.StartOptions(t, opts)
}

func TestInitKnowsTheNumberOfEachService(t *testing.T) {
	t.Parallel()
	setup := newMachine(t)
	init := setup.services["init"]
	services, met := map[string]string{}, map[string]bool{}
	for _, arg := range init.Command {
		if value, found := strings.CutPrefix(arg, "--user="); found {
			service, number, _ := strings.Cut(value, ":")
			require.NotContains(t, services, number, "two services have one number")
			services[number] = service
		}
	}
	passwd := slices.IndexFunc(init.Volumes, func(m mount) bool { return m.Target == flagValue(t, init.Command, "--passwd") })
	require.GreaterOrEqual(t, passwd, 0, "init reads the users of its own container")
	require.Equal(t, "/etc/passwd", init.Volumes[passwd].Source)
	require.Equal(t, "ghcr.io/cybermonklabs/legion/envoy:"+flagValue(t, init.Command, "--image-tag"), setup.services["listener"].Image,
		"init checks another release than the listener's")
	for name, run := range setup.services {
		switch name {
		case "init":
			require.Equal(t, "0:0", run.User)
		case "nats":
			require.Empty(t, run.User, "the server owns what an earlier setup's server wrote as root")
		default:
			number, group, _ := strings.Cut(run.User, ":")
			require.Equal(t, number, group, name)
			require.Contains(t, services, number, "init does not check the number of %s", name)
			met[number] = true
		}
	}
	for line := range strings.Lines(setup.files["postgres-users"]) {
		if fields := strings.Split(line, ":"); fields[2] != "0" {
			require.Equal(t, services[fields[2]], fields[0], "Postgres takes another number for %s", fields[0])
			require.Equal(t, fields[2], fields[3], fields[0])
			met[fields[2]] = true
		}
	}
	require.Len(t, met, len(services), "init checks the number of a service that the setup does not have")
}

func TestOnlyThisMachineReachesThePortsOfTheSetup(t *testing.T) {
	t.Parallel()
	for name, run := range newMachine(t).services {
		require.NotEqual(t, "host", run.NetworkMode, "other machines reach each port of %s that listens on every address", name)
		for _, published := range run.Ports {
			require.True(t, strings.HasPrefix(published, "127.0.0.1:"), "other machines reach %s at %s", name, published)
		}
	}
}

//nolint:paralleltest // natsserver.ConfigureOptions writes nats-server's package-level FlagSnapshot.
func TestTheHubWritesEachMessageToDiskAndKeepsAnEarlierSetupsMessages(t *testing.T) {
	setup := newMachine(t)
	earlier := machine{services: readCompose(t, "testdata/earlier.compose.yml").Services, volumes: setup.volumes}

	server, stop := startHub(t, earlier.command(t, "nats"))
	require.False(t, server.JetStreamConfig().SyncAlways, "the earlier setup's server already syncs each write, so this test shows nothing")
	conn := testnats.Connect(t, server.ClientURL())
	js, err := jetstream.New(conn)
	require.NoError(t, err)
	_, err = js.CreateStream(t.Context(), jetstream.StreamConfig{Name: "WAITING", Subjects: []string{"waiting.>"}})
	require.NoError(t, err)
	_, err = js.Publish(t.Context(), "waiting.one", []byte("before the move"))
	require.NoError(t, err)
	conn.Close()
	stop()

	setup.init(t)
	hub, makeStores := setup.command(t, "nats"), setup.command(t, "stores")
	settings, err := natsserver.ProcessConfigFile(flagValue(t, hub, "--config"))
	require.NoError(t, err)
	largest, err := strconv.ParseInt(flagValue(t, makeStores, "--max-store-bytes"), 10, 64)
	require.NoError(t, err)
	require.GreaterOrEqual(t, settings.JetStreamMaxStore, largest*int64(len(topology.Declared())), "the setup's server refuses stores on a machine with a small disk")
	server, _ = startHub(t, hub)
	require.True(t, server.JetStreamConfig().SyncAlways, "the setup's server answers a write before it is on disk")
	seed, err := os.ReadFile(flagValue(t, makeStores, "--seed-file"))
	require.NoError(t, err)
	stores, err := testnats.ConnectSeed(t, server.ClientURL(), string(seed))
	require.NoError(t, err, "the setup's server does not know the login of the stores")
	stores.Close()
	_, err = nats.Connect(server.ClientURL(), nats.Timeout(testwait.UntilGiveUp(t)))
	require.ErrorIs(t, err, nats.ErrAuthorization, "a connection with no credential got in")

	held, err := server.Jsz(&natsserver.JSzOptions{Accounts: true, Streams: true})
	require.NoError(t, err)
	kept := map[string]uint64{}
	for _, account := range held.AccountDetails {
		for _, stream := range account.Streams {
			kept[stream.Name] = stream.State.Msgs
		}
	}
	require.Equal(t, map[string]uint64{"WAITING": 1}, kept, "the setup's server lost what the earlier setup kept")
}
