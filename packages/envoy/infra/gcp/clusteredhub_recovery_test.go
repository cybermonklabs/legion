package gcp_test

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/internal/testkit/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/infra/gcp"
)

const (
	recoverySwitchName = "envoy-nats-recovery"
	recoverySecret     = "abcdefghijklmnopqrstuvwxyz"
	recoverySecretHash = "$2a$06$.rCVZVOThsIa97pEDOxvGuRRgzG64bvtJ0938xuqzv18d3ZpQhstC"
)

var recoverySwitchVolume = map[string]any{"op": "add", "path": "/spec/volumes/-", "value": map[string]any{
	"name": "recovery-switch", "configMap": map[string]any{"name": recoverySwitchName, "optional": true},
}}

func recoverySwitchContainer(configVolume string) map[string]any {
	return map[string]any{
		"name": "recovery-switch", "image": reloaderImage, "command": []any{"/bin/sh", "-c", gcp.ClusteredHubStartScript},
		"env":       []any{map[string]any{"name": "POD_NAME", "valueFrom": map[string]any{"fieldRef": map[string]any{"fieldPath": "metadata.name"}}}},
		"resources": appResources("50m", "64Mi"),
		"volumeMounts": []any{
			map[string]any{"name": configVolume, "mountPath": "/etc/nats-config"},
			map[string]any{"name": "pid", "mountPath": "/var/run/nats"},
			map[string]any{"name": "recovery-switch", "mountPath": "/etc/nats-recovery"},
		},
	}
}

// The hub makes the switch empty. An administrator writes it while the hub is closed, so no later deploy
// takes what stands in it away.
func TestClusteredNatsHubMakesAnEmptyRecoverySwitchAndLeavesItsContentAlone(t *testing.T) {
	t.Parallel()
	for _, args := range []*gcp.ClusteredNatsHubArgs{clusteredArgs(), hubWithAccounts()} {
		held := runClusteredHub(t, args).Named(t, configMapType, recoverySwitchName)
		requireClusteredKubernetesChild(t, held)
		require.Equal(t, map[string]any{
			"apiVersion": "v1", "kind": "ConfigMap", "metadata": map[string]any{"name": recoverySwitchName, "namespace": "envoy"},
		}, inputsOf(held))
		require.Equal(t, []string{"data"}, held.RPC.GetIgnoreChanges())
	}
}

var startCommand = []string{"/bin/sh", "-c", gcp.ClusteredHubStartScript}

var podPath = regexp.MustCompile(`(^|[\s=>])(/(?:etc|var)/)`)

func startInPod(t *testing.T, command []string, root, pod string) *exec.Cmd {
	t.Helper()
	require.Equal(t, []string{"/bin/sh", "-c"}, command[:2])
	script := strings.NewReplacer("sleep 5", "sleep 0.05", "sleep 1", "sleep 0.05").Replace(podPath.ReplaceAllString(command[2], "${1}"+root+"${2}"))
	require.NotEqual(t, command[2], script)
	cmd := exec.Command(command[0], command[1], script)
	cmd.Env = append(os.Environ(), "POD_NAME="+pod)
	return cmd
}

func writeSwitch(t *testing.T, root string, entries map[string]string) {
	t.Helper()
	mounted := filepath.Join(root, "etc", "nats-recovery")
	require.NoError(t, os.MkdirAll(mounted, 0o755))
	version, err := os.MkdirTemp(mounted, "..version")
	require.NoError(t, err)
	for name, text := range entries {
		require.NoError(t, os.WriteFile(filepath.Join(version, name), []byte(text), 0o600))
	}
	next := filepath.Join(mounted, "..data_tmp")
	require.NoError(t, os.Symlink(filepath.Base(version), next))
	require.NoError(t, os.Rename(next, filepath.Join(mounted, "..data")))
	for _, name := range []string{"administrator", "wait"} {
		link := filepath.Join(mounted, name)
		if _, held := entries[name]; !held {
			require.NoError(t, os.RemoveAll(link))
		} else if err := os.Symlink(filepath.Join("..data", name), link); !errors.Is(err, os.ErrExist) {
			require.NoError(t, err)
		}
	}
}

func podRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	for _, dir := range []string{"etc/nats-config", "etc/nats-recovery", "var/run/nats"} {
		require.NoError(t, os.MkdirAll(filepath.Join(root, dir), 0o755))
	}
	require.NoError(t, os.WriteFile(filepath.Join(root, "etc/nats-config/recovery.conf"), []byte("port: 4322\n"), 0o600))
	return root
}

const (
	normalStart   = "include ../../../etc/nats-config/nats.conf\n"
	recoveryStart = "RECOVERY_ADMINISTRATOR: \"" + recoverySecretHash + "\"\nport: 4322\n"
)

// A server starts with the normal file only where the switch has no administrator, and with the recovery
// file where it holds the hash of the administrator's secret.
func TestTheRecoverySwitchChoosesTheServersFile(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		entries map[string]string
		want    string
		said    string
	}{
		{"an empty switch", nil, normalStart, "the normal file"},
		{"an empty wait", map[string]string{"wait": ""}, normalStart, "the normal file"},
		{"an administrator", map[string]string{"administrator": recoverySecretHash + "\n", "wait": "envoy-nats-0 envoy-nats-10"}, recoveryStart, "the RECOVERY FILE: only the administrator signs in, on port 4322"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			root := podRoot(t)
			writeSwitch(t, root, row.entries)
			p := cmdtest.Start(t, "the pod's first container", startInPod(t, startCommand, root, "envoy-nats-1"))
			p.WaitExit(t, "it read a switch that lets this server start")
			said := p.Output.String()
			require.True(t, p.Cmd.ProcessState.Success(), said)
			got, err := os.ReadFile(filepath.Join(root, "var/run/nats/start.conf"))
			require.NoError(t, err)
			require.Equal(t, row.want, string(got))
			require.Equal(t, "envoy-nats-1 starts NATS with "+row.said+"\n", said)
		})
	}
}

// An entry administrator that holds no hash closes the server like one that does: it never starts with the
// normal file, and not with the recovery file either, where NATS would take plain text as the secret itself.
// It says so, and starts once the entry holds a hash.
func TestAServerWithoutAHashOfTheAdministratorsSecretStartsNoNATS(t *testing.T) {
	t.Parallel()
	holding := func(text string) func(*testing.T, string) {
		return func(t *testing.T, root string) { writeSwitch(t, root, map[string]string{"administrator": text}) }
	}
	for name, write := range map[string]func(*testing.T, string){
		"empty":                  holding(""),
		"an empty line":          holding("\n"),
		"plain text":             holding(recoverySecret),
		"a hash that is cut off": holding(recoverySecretHash[:len(recoverySecretHash)-1]),
		"more than a hash":       holding(recoverySecretHash + "\n" + recoverySecret),
		"cannot be read": func(t *testing.T, root string) {
			holding(recoverySecretHash)(t, root)
			held := filepath.Join(root, "etc/nats-recovery/..data/administrator")
			require.NoError(t, os.Remove(held))
			require.NoError(t, os.Mkdir(held, 0o700))
		},
		"a link to nothing": func(t *testing.T, root string) {
			holding(recoverySecretHash)(t, root)
			require.NoError(t, os.Remove(filepath.Join(root, "etc/nats-recovery/..data/administrator")))
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root := podRoot(t)
			start := filepath.Join(root, "var/run/nats/start.conf")
			write(t, root)
			p := cmdtest.Start(t, "the pod's first container", startInPod(t, startCommand, root, "envoy-nats-1"))
			p.WaitForOutput(t, "envoy-nats-1 waits and does not start NATS. The recovery switch: its entry administrator is no bcrypt hash, or cannot be read")
			require.NoFileExists(t, start)
			writeSwitch(t, root, map[string]string{"administrator": recoverySecretHash})
			p.WaitExit(t, "its administrator has a hash")
			got, err := os.ReadFile(start)
			require.NoError(t, err)
			require.Equal(t, recoveryStart, string(got))
		})
	}
}

// A switch that is not mounted yet is no empty switch, and a server that wait names looks again until wait
// names it no more. Both say what they wait for, and neither writes the file that NATS starts with.
func TestAServerWaitsForTheRecoverySwitch(t *testing.T) {
	t.Parallel()
	for _, separator := range []string{",", " ", "\n"} {
		root := podRoot(t)
		start := filepath.Join(root, "var/run/nats/start.conf")
		p := cmdtest.Start(t, "the pod's first container", startInPod(t, startCommand, root, "envoy-nats-1"))
		p.WaitForOutput(t, "envoy-nats-1: the recovery switch is not mounted yet")
		require.NoFileExists(t, start)
		writeSwitch(t, root, map[string]string{"administrator": recoverySecretHash, "wait": strings.Join([]string{"envoy-nats-0", "envoy-nats-1", "envoy-nats-2"}, separator)})
		p.WaitForOutput(t, "envoy-nats-1 waits and does not start NATS. The recovery switch: its entry wait names this server")
		require.NoFileExists(t, start)
		writeSwitch(t, root, map[string]string{"administrator": recoverySecretHash, "wait": "envoy-nats-2"})
		p.WaitExit(t, "its name is taken out of wait")
		got, err := os.ReadFile(start)
		require.NoError(t, err)
		require.Equal(t, recoveryStart, string(got))
	}
}

// An entry wait that cannot be read could name this server, so the server waits until it can read the entry.
func TestAServerWaitsWhileTheEntryWaitCannotBeRead(t *testing.T) {
	t.Parallel()
	for name, spoil := range map[string]func(held string) error{
		"cannot be read":    func(held string) error { return os.Mkdir(held, 0o700) },
		"a link to nothing": func(string) error { return nil },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root := podRoot(t)
			start := filepath.Join(root, "var/run/nats/start.conf")
			writeSwitch(t, root, map[string]string{"wait": "envoy-nats-2"})
			held := filepath.Join(root, "etc/nats-recovery/..data/wait")
			require.NoError(t, os.Remove(held))
			require.NoError(t, spoil(held))
			p := cmdtest.Start(t, "the pod's first container", startInPod(t, startCommand, root, "envoy-nats-1"))
			p.WaitForOutput(t, "envoy-nats-1 waits and does not start NATS. The recovery switch: its entry wait cannot be read")
			require.NoFileExists(t, start)
			writeSwitch(t, root, map[string]string{"wait": "envoy-nats-2"})
			p.WaitExit(t, "its entry wait can be read, and names another server")
			got, err := os.ReadFile(start)
			require.NoError(t, err)
			require.Equal(t, normalStart, string(got))
		})
	}
}

// Without the recovery file there is nothing to start with: a server that started with no file at all would
// admit everybody.
func TestAServerWithoutItsRecoveryFileDoesNotStart(t *testing.T) {
	t.Parallel()
	root := podRoot(t)
	require.NoError(t, os.Remove(filepath.Join(root, "etc/nats-config/recovery.conf")))
	writeSwitch(t, root, map[string]string{"administrator": recoverySecretHash})
	p := cmdtest.Start(t, "the pod's first container", startInPod(t, startCommand, root, "envoy-nats-1"))
	p.WaitExit(t, "it found no recovery file")
	require.False(t, p.Cmd.ProcessState.Success(), p.Output.String())
}
