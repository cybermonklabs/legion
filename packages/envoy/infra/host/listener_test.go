package host_test

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pulumi/pulumi-command/sdk/go/command"
	"github.com/pulumi/pulumi-docker/sdk/v5/go/docker"
	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/host"
	"github.com/sjawhar/envoy/infra/internal/pulumitest"
	"github.com/sjawhar/envoy/testexec"
)

const (
	containerType = "docker:index/container:Container"
	imageType     = "docker:index/remoteImage:RemoteImage"
	commandType   = "command:remote:Command"
	listenerType  = "envoy-infra:host:Listener"
	exampleImage  = "ghcr.io/cybermonklabs/legion/envoy:example"
)

func newMocks() *pulumitest.Mocks {
	return &pulumitest.Mocks{Computed: func(args pulumi.MockResourceArgs) (string, resource.PropertyMap) {
		if args.TypeToken != imageType {
			return "", nil
		}
		return "", resource.PropertyMap{"imageId": resource.NewProperty("sha256:" + args.Name)}
	}}
}

func run(t *testing.T, args *host.ListenerArgs, check func(*host.Listener), pkgs ...string) (*pulumitest.Mocks, error) {
	t.Helper()
	m := newMocks()
	err := m.Run(func(ctx *pulumi.Context) error {
		var provs []pulumi.ProviderResource
		for _, pkg := range pkgs {
			var (
				prov pulumi.ProviderResource
				err  error
			)
			switch pkg {
			case "docker":
				prov, err = docker.NewProvider(ctx, "docker-host", &docker.ProviderArgs{})
			case "command":
				prov, err = command.NewProvider(ctx, "command-host", &command.ProviderArgs{})
			default:
				t.Fatalf("no provider for package %q", pkg)
			}
			if err != nil {
				return err
			}
			provs = append(provs, prov)
		}
		l, err := host.NewListener(ctx, "example-host-a", args, pulumi.Providers(provs...))
		if err != nil {
			return err
		}
		if check != nil {
			check(l)
		}
		return nil
	})
	return m, err
}

func exampleArgs() *host.ListenerArgs {
	return &host.ListenerArgs{
		MachineID: "example-host-a",
		NatsUrls:  pulumi.StringArray{pulumi.String("nats://hub.internal.example:4222")},
		Image:     exampleImage,
	}
}

var exampleEnvs = []string{
	"PORT=9020",
	"ENVOY_MACHINE_ID=example-host-a",
	"NATS_URLS=nats://hub.internal.example:4222",
	"ENVOY_ALLOW_REMOTE_NATS=1",
}

func envsOf(t *testing.T, r pulumitest.Registration) ([]string, bool) {
	t.Helper()
	v, secret := pulumitest.Plain(r.Inputs["envs"])
	require.True(t, v.IsArray(), "envs is %s", v.TypeString())
	var envs []string
	for _, e := range v.ArrayValue() {
		envs = append(envs, e.StringValue())
	}
	return envs, secret
}

func withoutEnvs(r pulumitest.Registration) map[string]any {
	in := r.Inputs.Mappable()
	delete(in, "envs")
	return in
}

var exampleContainer = map[string]any{
	"name":                "envoy-listener",
	"image":               "sha256:example-host-a-image",
	"command":             []any{"/usr/local/bin/envoy-listener"},
	"restart":             "unless-stopped",
	"stopTimeout":         float64(30),
	"destroyGraceSeconds": float64(30),
	"networkMode":         "host",
	"logOpts":             map[string]any{"max-file": "5", "max-size": "20m"},
	"healthcheck": map[string]any{
		"tests":       []any{"CMD", "curl", "-f", "http://127.0.0.1:9020/healthz"},
		"interval":    "10s",
		"timeout":     "3s",
		"retries":     float64(3),
		"startPeriod": "30s",
	},
	"wait":        true,
	"waitTimeout": float64(90),
}

// If this test fails because it is brittle, delete it.
func TestListenerDefaultsReproduceTheDockerHostContainer(t *testing.T) {
	t.Parallel()
	var captured sync.WaitGroup
	var containerName string
	var port int
	m, err := run(t, exampleArgs(), func(l *host.Listener) {
		captured.Add(2)
		l.ContainerName.ApplyT(func(v string) string { containerName = v; captured.Done(); return v })
		l.Port.ApplyT(func(v int) int { port = v; captured.Done(); return v })
	}, "docker")
	require.NoError(t, err)
	captured.Wait()

	comp := m.One(t, listenerType)
	require.Equal(t, "example-host-a", comp.Name)

	image := m.One(t, imageType)
	require.Equal(t, "example-host-a-image", image.Name)
	require.Equal(t, map[string]any{"name": exampleImage, "keepLocally": true}, image.Inputs.Mappable())

	container := m.One(t, containerType)
	require.Equal(t, "example-host-a-container", container.Name)
	require.Equal(t, exampleContainer, withoutEnvs(container))
	envs, secret := envsOf(t, container)
	require.ElementsMatch(t, exampleEnvs, envs)
	require.False(t, secret, "envs without a seed hold no secret")

	require.True(t, container.RPC.GetDeleteBeforeReplace(), "the container is deleted before it is replaced")
	for _, child := range []pulumitest.Registration{image, container} {
		require.Equal(t, "urn:pulumi:s::p::"+listenerType+"::example-host-a", child.RPC.GetParent(),
			"%s's parent is the listener", child.Name)
		require.Contains(t, child.RPC.GetProvider(), "::pulumi:providers:docker::docker-host::",
			"%s uses the docker provider the listener was given", child.Name)
		require.Empty(t, child.RPC.GetAliases(), "%s is adopted from nothing", child.Name)
	}
	require.NotContains(t, m.Types(), commandType, "no watchdog without one asked for")

	require.Equal(t, "envoy-listener", containerName)
	require.Equal(t, 9020, port)
}

// If this test fails because it is brittle, delete it.
func TestListenerNatsUrlsFromAnOutputResolveIntoTheSameEnvs(t *testing.T) {
	t.Parallel()
	args := exampleArgs()
	args.NatsUrls = pulumi.String("nats://hub.internal.example:4222").ToStringOutput().
		ApplyT(func(u string) []string { return []string{u} }).(pulumi.StringArrayOutput)
	m, err := run(t, args, nil, "docker")
	require.NoError(t, err)

	envs, _ := envsOf(t, m.One(t, containerType))
	require.ElementsMatch(t, exampleEnvs, envs)
}

// If this test fails because it is brittle, delete it.
func TestListenerSeedIsAppendedAndMakesTheEnvsSecret(t *testing.T) {
	t.Parallel()
	args := exampleArgs()
	args.Seed = pulumi.String("SUEXAMPLESEED")
	m, err := run(t, args, nil, "docker")
	require.NoError(t, err)

	envs, secret := envsOf(t, m.One(t, containerType))
	require.ElementsMatch(t, append(slices.Clone(exampleEnvs), "NATS_NKEY_SEED=SUEXAMPLESEED"), envs)
	require.True(t, secret, "envs holding the seed are secret")
}

func TestListenerWaitForHealthy(t *testing.T) {
	t.Parallel()
	t.Run("unset waits up to 90 s", func(t *testing.T) {
		m, err := run(t, exampleArgs(), nil, "docker")
		require.NoError(t, err)
		in := m.One(t, containerType).Inputs
		require.Equal(t, resource.NewProperty(true), in["wait"])
		require.Equal(t, resource.NewProperty(float64(90)), in["waitTimeout"])
	})
	t.Run("false neither waits nor sets a timeout", func(t *testing.T) {
		args := exampleArgs()
		args.WaitForHealthy = pulumi.BoolRef(false)
		m, err := run(t, args, nil, "docker")
		require.NoError(t, err)
		in := m.One(t, containerType).Inputs
		require.Equal(t, resource.NewProperty(false), in["wait"])
		require.NotContains(t, in, resource.PropertyKey("waitTimeout"))
	})
}

// If this test fails because it is brittle, delete it.
func TestListenerRendersTheHostRoleOnlyForAHostUser(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		hostUser *bool
		role     bool
	}{
		{name: "unset renders no role"},
		{name: "false renders no role", hostUser: pulumi.BoolRef(false)},
		{name: "true renders the host role", hostUser: pulumi.BoolRef(true), role: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			args := exampleArgs()
			args.HostUser = row.hostUser
			m, err := run(t, args, nil, "docker")
			require.NoError(t, err)
			envs, _ := envsOf(t, m.One(t, containerType))
			want := slices.Clone(exampleEnvs)
			if row.role {
				want = append(want, "ENVOY_LISTENER_ROLE=host")
				require.Equal(t, "ENVOY_LISTENER_ROLE=host", envs[len(envs)-1], "the role is rendered last")
			}
			require.ElementsMatch(t, want, envs)
		})
	}
}

func TestListenerAdoptAliasesEachChildToItsRootLevelName(t *testing.T) {
	t.Parallel()
	args := exampleArgs()
	args.Watchdog = &host.WatchdogArgs{Host: "example-host-a"}
	args.Adopt = &host.AdoptArgs{
		Container: pulumi.StringRef("listener-example-host-a"),
		Image:     pulumi.StringRef("envoy-image-example-host-a"),
		Watchdog:  pulumi.StringRef("watchdog-example-host-a"),
	}
	m, err := run(t, args, nil, "docker", "command")
	require.NoError(t, err)

	for typ, name := range map[string]string{
		containerType: "listener-example-host-a",
		imageType:     "envoy-image-example-host-a",
		commandType:   "watchdog-example-host-a",
	} {
		aliases := m.One(t, typ).RPC.GetAliases()
		require.Len(t, aliases, 1, "aliases of the %s", typ)
		spec := aliases[0].GetSpec()
		require.Equal(t, name, spec.GetName(), "alias of the %s", typ)
		require.True(t, spec.GetNoParent(), "the %s's alias has no parent", typ)
	}
}

func TestListenerRefusesMissingProvidersBeforeRegistering(t *testing.T) {
	t.Parallel()
	t.Run("docker", func(t *testing.T) {
		m, err := run(t, exampleArgs(), nil)
		require.ErrorContains(t, err, `envoy-infra:host:Listener needs a "docker" provider in its providers option`)
		require.Empty(t, m.Types())
	})
	t.Run("command, with a watchdog", func(t *testing.T) {
		args := exampleArgs()
		args.Watchdog = &host.WatchdogArgs{Host: "example-host-a"}
		m, err := run(t, args, nil, "docker")
		require.ErrorContains(t, err, `envoy-infra:host:Listener needs a "command" provider in its providers option`)
		require.Equal(t, []string{"pulumi:providers:docker"}, m.Types())
	})
}

func TestListenerRefusesInvalidInputs(t *testing.T) {
	t.Parallel()
	type refusal = struct {
		name     string
		listener string
		edit     func(*host.ListenerArgs)
		err      []string
		input    string
	}
	cases := []refusal{
		{
			name: "a watchdog for a container not named envoy-listener",
			edit: func(a *host.ListenerArgs) {
				a.Watchdog = &host.WatchdogArgs{Host: "example-host-a"}
				a.ContainerName = pulumi.StringRef("envoy-listener-b")
			},
			err: []string{"watchdog", `containerName "envoy-listener-b"`},
		},
		{
			name: "a watchdog with a seed",
			edit: func(a *host.ListenerArgs) {
				a.Watchdog = &host.WatchdogArgs{Host: "example-host-a"}
				a.Seed = pulumi.String("SUEXAMPLESEED")
			},
			err: []string{"watchdog and seed"},
		},
		{
			name: "a watchdog host with a scheme",
			edit: func(a *host.ListenerArgs) { a.Watchdog = &host.WatchdogArgs{Host: "ssh://example-host-a"} },
			err:  []string{"watchdog.host", `"ssh://example-host-a"`},
		},
		{
			name: "a watchdog host with a user",
			edit: func(a *host.ListenerArgs) { a.Watchdog = &host.WatchdogArgs{Host: "agent@example-host-a"} },
			err:  []string{"watchdog.host", `"agent@example-host-a"`},
		},
		{
			name: "adopt.watchdog without a watchdog",
			edit: func(a *host.ListenerArgs) {
				a.Adopt = &host.AdoptArgs{Watchdog: pulumi.StringRef("example-host-a-watchdog")}
			},
			err: []string{`adopt.watchdog names "example-host-a-watchdog", but watchdog is not set`},
		},
		{
			name: "a machine id holding '%', refused by core with the component's name",
			edit: func(a *host.ListenerArgs) {
				a.MachineID = "example%2Ehost-a"
			},
			err:   []string{"envoy-infra:host:Listener example-host-a: machineId holds '%', which starts an escape in the listener's NATS names, so another machine id can give the same names"},
			input: "machineId",
		},
	}
	for _, unsafe := range []string{`"`, "$", "`", `\`, "\n"} {
		listener := "example-host-a" + unsafe + "id"
		cases = append(cases, refusal{
			name:     fmt.Sprintf("a watchdog on a listener named %q", listener),
			listener: listener,
			edit:     func(a *host.ListenerArgs) { a.Watchdog = &host.WatchdogArgs{Host: "example-host-a"} },
			err:      []string{fmt.Sprintf("%q", listener), "watchdog", `", $, a backtick, \ or a newline`},
		})
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			args := exampleArgs()
			c.edit(args)
			listener := c.listener
			if listener == "" {
				listener = "example-host-a"
			}
			err := host.ResolveListener(listener, args)
			require.Error(t, err)
			for _, want := range c.err {
				require.ErrorContains(t, err, want)
			}
			var refused *core.InputError
			if c.input != "" {
				require.True(t, errors.As(err, &refused), "%v wraps a core.InputError", err)
				require.Equal(t, c.input, refused.Input)
			} else {
				require.False(t, errors.As(err, &refused), "%v is the host's own refusal", err)
			}
		})
	}
}

func TestListenerRefusesBeforeRegistering(t *testing.T) {
	t.Parallel()
	args := exampleArgs()
	args.MachineID = "a\nENVEOF\nid"
	args.Watchdog = &host.WatchdogArgs{Host: "example-host-a"}
	m, err := run(t, args, nil, "docker", "command")
	require.ErrorContains(t, err, "machineId contains a control character")
	require.ElementsMatch(t, []string{"pulumi:providers:docker", "pulumi:providers:command"}, m.Types(),
		"nothing registered beyond the test's providers")
}

func TestListenerSenderMessageLimit(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name        string
		rate, burst *int
		want        []string
	}{
		{"no limit", nil, nil, nil},
		{"a rate alone", pulumi.IntRef(4), nil, []string{"ENVOY_SENDER_MESSAGES_PER_MINUTE=4"}},
		{"a rate and a burst", pulumi.IntRef(4), pulumi.IntRef(8), []string{"ENVOY_SENDER_MESSAGES_PER_MINUTE=4", "ENVOY_SENDER_MESSAGE_BURST=8"}},
	} {
		t.Run("host:Listener renders "+row.name, func(t *testing.T) {
			args := exampleArgs()
			args.SenderMessagesPerMinute, args.SenderMessageBurst = row.rate, row.burst
			m, err := run(t, args, nil, "docker")
			require.NoError(t, err)
			envs, _ := envsOf(t, m.One(t, containerType))
			require.ElementsMatch(t, slices.Concat(exampleEnvs, row.want), envs)
		})
	}
	for _, row := range []struct {
		name        string
		rate, burst *int
		input       string
	}{
		{"a rate of 0", pulumi.IntRef(0), nil, "senderMessagesPerMinute"},
		{"a rate of 60001", pulumi.IntRef(60001), nil, "senderMessagesPerMinute"},
		{"a burst of 0", pulumi.IntRef(4), pulumi.IntRef(0), "senderMessageBurst"},
		{"a burst with no rate", nil, pulumi.IntRef(8), "senderMessageBurst"},
	} {
		t.Run("host:Listener refuses "+row.name, func(t *testing.T) {
			args := exampleArgs()
			args.SenderMessagesPerMinute, args.SenderMessageBurst = row.rate, row.burst
			var refused *core.InputError
			require.True(t, errors.As(host.ResolveListener("example-host-a", args), &refused))
			require.Equal(t, row.input, refused.Input)

			m, err := run(t, args, nil, "docker")
			require.ErrorContains(t, err, "envoy-infra:host:Listener example-host-a: "+row.input+" ")
			require.Equal(t, []string{"pulumi:providers:docker"}, m.Types(), "nothing registered beyond the test's provider")
		})
	}
}

func TestListenerNatsUrlCoreRefusesFailsTheRun(t *testing.T) {
	t.Parallel()
	args := exampleArgs()
	args.NatsUrls = pulumi.StringArray{pulumi.String("nats://a:1,nats://b:2")}
	_, err := run(t, args, nil, "docker")
	require.ErrorContains(t, err, "natsUrls[0] contains a comma")
}

func TestListenerNatsUrlThatWouldEscapeTheWatchdogHeredocFailsTheRun(t *testing.T) {
	t.Parallel()
	args := exampleArgs()
	args.NatsUrls = pulumi.StringArray{pulumi.String(
		"nats://hub.internal.example:4222\nENVEOF\ntouch /root/injected\ncat > /dev/null << 'ENVEOF'")}
	args.WaitForHealthy = pulumi.BoolRef(false)
	args.Watchdog = &host.WatchdogArgs{Host: "example-host-a"}
	m, err := run(t, args, nil, "docker", "command")
	require.ErrorContains(t, err, "natsUrls[0] contains a control character")
	for _, r := range m.Registrations() {
		create, _ := pulumitest.Plain(r.Inputs["create"])
		require.False(t, create.IsString() && strings.Contains(create.StringValue(), "touch /root/injected"),
			"%s %s carries the URL's command", r.Type, r.Name)
	}
}

func TestListenerNameIsFreeWithoutAWatchdog(t *testing.T) {
	t.Parallel()
	require.NoError(t, host.ResolveListener("example-host-$a", exampleArgs()))
}

func TestListenerBlankSeedFailsTheRun(t *testing.T) {
	t.Parallel()
	args := exampleArgs()
	args.Seed = pulumi.String(" ")
	_, err := run(t, args, nil, "docker")
	require.ErrorContains(t, err, "seed is blank")
}

func watchdogOf(t *testing.T, args *host.ListenerArgs) (pulumitest.Registration, *pulumitest.Mocks) {
	t.Helper()
	args.Watchdog = &host.WatchdogArgs{Host: "example-host-a"}
	m, err := run(t, args, nil, "docker", "command")
	require.NoError(t, err)
	return m.One(t, commandType), m
}

func readGolden(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	require.NoError(t, err)
	return string(b)
}

// If this test fails because it is brittle, delete it.
func TestListenerWatchdogTextsAreTheirGoldens(t *testing.T) {
	t.Parallel()
	cmd, m := watchdogOf(t, exampleArgs())

	require.Equal(t, "example-host-a-watchdog", cmd.Name)
	require.Equal(t, readGolden(t, "watchdog-create.golden"), cmd.Inputs["create"].StringValue())
	require.Equal(t, readGolden(t, "watchdog-delete.golden"), cmd.Inputs["delete"].StringValue())

	conn, _ := pulumitest.Plain(cmd.Inputs["connection"])
	require.Equal(t, "example-host-a", conn.ObjectValue()["host"].StringValue())
	require.Contains(t, cmd.RPC.GetProvider(), "::pulumi:providers:command::command-host::")
	container := m.One(t, containerType)
	require.Contains(t, cmd.RPC.GetDependencies(),
		"urn:pulumi:s::p::"+listenerType+"$"+containerType+"::"+container.Name,
		"the watchdog is deployed after the container")
}

// If this test fails because it is brittle, delete it.
func TestListenerWatchdogOnAnotherPortMovesOnlyItsTwoPortLines(t *testing.T) {
	t.Parallel()
	args := exampleArgs()
	args.Port = pulumi.IntRef(9021)
	cmd, _ := watchdogOf(t, args)

	want := strings.Split(readGolden(t, "watchdog-create.golden"), "\n")
	got := strings.Split(cmd.Inputs["create"].StringValue(), "\n")
	require.Len(t, got, len(want))
	var changed [][2]string
	for i := range want {
		if want[i] != got[i] {
			changed = append(changed, [2]string{want[i], got[i]})
		}
	}
	require.Equal(t, [][2]string{
		{"PORT=9020", "PORT=9021"},
		{`  "healthcheck_cmd": "curl -sf http://127.0.0.1:9020/healthz"`, `  "healthcheck_cmd": "curl -sf http://127.0.0.1:9021/healthz"`},
	}, changed)
	require.Equal(t, readGolden(t, "watchdog-delete.golden"), cmd.Inputs["delete"].StringValue())
}

const deployWatchdog = "../../deploy/envoy-watchdog.sh"

const removedListenerDocker = `#!/bin/sh
case "$1" in
inspect)
	echo "Error: No such object: $4" >&2
	exit 1
	;;
run)
	n=0
	while [ -e "$DOCKER_RUNS/$n" ]; do n=$((n + 1)); done
	printf '%s\n' "$@" >"$DOCKER_RUNS/$n"
	;;
*)
	echo "docker $*: not a call for a removed container" >&2
	exit 2
	;;
esac
`

func heredocOf(t *testing.T, create, path, end string) string {
	t.Helper()
	_, rest, found := strings.Cut(create, "cat > "+path+" << '"+end+"'\n")
	require.True(t, found, "the create command writes %s", path)
	body, _, found := strings.Cut(rest, "\n"+end+"\n")
	require.True(t, found, "the heredoc of %s ends at a line %s", path, end)
	return body
}

func recreateRemovedListener(t *testing.T, args ...string) []string {
	t.Helper()
	bin, runs := t.TempDir(), t.TempDir()
	require.NoError(t, testexec.WriteFile(filepath.Join(bin, "docker"), []byte(removedListenerDocker), 0o700))
	cmd := exec.CommandContext(t.Context(), "bash", args...)
	cmd.Env = []string{"PATH=" + bin + string(os.PathListSeparator) + os.Getenv("PATH"), "DOCKER_RUNS=" + runs}
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "bash %q: %s", args, out)
	calls, err := os.ReadDir(runs)
	require.NoError(t, err)
	require.Len(t, calls, 1, "bash %q made one docker run: %s", args, out)
	recorded, err := os.ReadFile(filepath.Join(runs, calls[0].Name()))
	require.NoError(t, err)
	return strings.Split(strings.TrimSuffix(string(recorded), "\n"), "\n")
}

func stopTimeoutOf(t *testing.T, args []string) (time.Duration, bool) {
	t.Helper()
	for i, arg := range args {
		value, given := strings.CutPrefix(arg, "--stop-timeout=")
		if !given && arg == "--stop-timeout" && i+1 < len(args) {
			value, given = args[i+1], true
		}
		if given {
			seconds, err := strconv.Atoi(value)
			require.NoError(t, err, "docker run %q", args)
			return time.Duration(seconds) * time.Second, true
		}
	}
	return 0, false
}

func TestEachWatchdogRecreatesARemovedListenerWithA30SecondStopTimeout(t *testing.T) {
	t.Parallel()
	cmd, _ := watchdogOf(t, exampleArgs())
	create := cmd.Inputs["create"].StringValue()
	dir := t.TempDir()
	config := filepath.Join(dir, "watchdog.json")
	require.NoError(t, os.WriteFile(config, []byte(heredocOf(t, create, "/etc/envoy/watchdog.json", "CFGEOF")), 0o600))
	const configLine = `CONFIG="/etc/envoy/watchdog.json"`
	script := heredocOf(t, create, "/usr/local/bin/envoy-watchdog", "SCRIPTEOF")
	require.Equal(t, 1, strings.Count(script, configLine), "the rendered script names its config once")
	rendered := filepath.Join(dir, "envoy-watchdog")
	require.NoError(t, os.WriteFile(rendered, []byte(strings.Replace(script, configLine, "CONFIG="+core.ShellQuote(config), 1)), 0o600))

	for _, watchdog := range []struct {
		name string
		args []string
	}{
		{"the rendered envoy-watchdog", []string{rendered}},
		{"deploy/envoy-watchdog.sh", []string{deployWatchdog, config}},
	} {
		t.Run(watchdog.name, func(t *testing.T) {
			t.Parallel()
			args := recreateRemovedListener(t, watchdog.args...)
			require.Equal(t, exampleImage, args[len(args)-1], "docker run %q recreates the listener from its image", args)
			got, given := stopTimeoutOf(t, args)
			require.True(t, given, "%s recreates a removed listener with docker run %q, which gives no --stop-timeout, so Docker gives the container its default of 10 seconds to stop, under the listener's 28-second stop budget: want 30 seconds", watchdog.name, args)
			require.Equal(t, 30*time.Second, got, "%s recreates a removed listener with docker run %q: want a stop timeout of 30 seconds, above the listener's 28-second stop budget", watchdog.name, args)
		})
	}
}
