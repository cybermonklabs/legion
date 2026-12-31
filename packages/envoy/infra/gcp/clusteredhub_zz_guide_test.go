//go:build hubkind

package gcp_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/pulumi/pulumi/sdk/v3/go/auto/optup"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/sjawhar/envoy/infra/gcp"
	"github.com/sjawhar/envoy/infra/hubfile"
	"github.com/sjawhar/envoy/infra/internal/natschart"
	"github.com/sjawhar/envoy/internal/testwait"
)

func zzSteps(t *testing.T, h *kindHub) func(string, func(*testing.T)) {
	return func(name string, run func(t *testing.T)) {
		began := time.Now()
		ok := t.Run(name, func(t *testing.T) { h.t = t; run(t) })
		t.Logf("ZZ %s: ok=%t %s", name, ok, time.Since(began).Round(time.Second))
		if !ok {
			t.FailNow()
		}
	}
}

func (h *kindHub) zzNow(t *testing.T) string {
	t.Helper()
	file, err := hubfile.Now(t.Context(), h.client, h.namespace, kindHubName)
	require.NoError(t, err)
	return file.ConfigMap
}

// zzPulumi runs the CLI as a person does, in the stack's own directory.
func (h *kindHub) zzPulumi(t *testing.T, args ...string) (string, error) {
	t.Helper()
	command := exec.CommandContext(t.Context(), "pulumi", args...)
	command.Dir = h.stack.Workspace().WorkDir()
	command.Env = os.Environ()
	for name, value := range h.stack.Workspace().GetEnvVars() {
		command.Env = append(command.Env, name+"="+value)
	}
	out, err := command.CombinedOutput()
	t.Logf("OBS pulumi %s: err=%v\n%s", strings.Join(args, " "), err, out[max(0, len(out)-1800):])
	return string(out), err
}

func zzProcesses(match func(argv []string) bool) []int {
	var found []int
	dirs, _ := filepath.Glob("/proc/[0-9]*")
	for _, dir := range dirs {
		text, err := os.ReadFile(filepath.Join(dir, "cmdline"))
		if err != nil {
			continue
		}
		if match(strings.Split(string(text), "\x00")) {
			pid, _ := strconv.Atoi(filepath.Base(dir))
			found = append(found, pid)
		}
	}
	return found
}

func TestZZTesterGuide(t *testing.T) {
	t.Cleanup(func() { require.NoError(t, natschart.Close()) })
	scratchAwait = true
	h := newKindHub(t, kindNamespace)
	h.limit = 11 * time.Minute
	step := zzSteps(t, h)
	fileA := func() *gcp.ClusteredNatsHubArgs { return accountsHub("example.a") }
	fileB := func() *gcp.ClusteredNatsHubArgs { return accountsHub("example.b") }

	step("0 file B and then file A, each by a whole deploy", func(t *testing.T) {
		h.deploy(t, "b", 0, fileB())
		h.servers(t, "b", "b", "b")
		h.deploy(t, "a", 0, fileA())
		h.servers(t, "a", "a", "a")
	})

	for _, c := range []struct {
		name   string
		signal syscall.Signal
	}{{"1 cancelled by one SIGINT", syscall.SIGINT}, {"2 killed", syscall.SIGKILL}} {
		step(c.name+": the three steps of the guide", func(t *testing.T) {
			before := h.servers(t, "a", "a", "a")
			done := make(chan error, 1)
			h.hubStack.args = h.args(fileB())
			go func() {
				_, err := h.stack.Up(context.WithoutCancel(t.Context()), optup.Parallel(4))
				done <- err
			}()
			until := time.Now().Add(3 * time.Minute)
			for h.zzNow(t) != h.files["b"].ConfigMap {
				require.True(t, time.Now().Before(until), "the deploy never wrote B")
				time.Sleep(200 * time.Millisecond)
			}
			for {
				pod, err := h.client.CoreV1().Pods(h.namespace).Get(t.Context(), kindHubName+"-2", metav1.GetOptions{})
				if apierrors.IsNotFound(err) || err == nil && (string(pod.UID) != before[2].Pod || pod.DeletionTimestamp != nil) {
					break
				}
				require.True(t, time.Now().Before(until), "no server restarts")
				time.Sleep(200 * time.Millisecond)
			}
			pids := zzProcesses(func(argv []string) bool {
				return filepath.Base(argv[0]) == "pulumi" && strings.Contains(strings.Join(argv, " "), " up ")
			})
			require.Len(t, pids, 1)
			require.NoError(t, syscall.Kill(pids[0], c.signal))
			if c.signal == syscall.SIGKILL {
				for _, pid := range zzProcesses(func(argv []string) bool {
					return strings.HasPrefix(filepath.Base(argv[0]), "pulumi-resource-kubernetes")
				}) {
					_ = syscall.Kill(pid, syscall.SIGKILL)
				}
			}
			ended := <-done
			require.Error(t, ended)
			require.Equal(t, h.files["b"].ConfigMap, h.zzNow(t))

			h.hubStack.args = h.args(fileA())
			err := h.up(optup.Parallel(4))
			locked := err != nil && strings.Contains(err.Error(), "locked")
			t.Logf("OBS a deploy of A right after: locked=%t err=%v", locked, err != nil)
			require.Equal(t, c.signal == syscall.SIGKILL, locked, "the guide: a killed process leaves the state locked")
			if locked {
				_, err = h.zzPulumi(t, "cancel", "--yes", "--stack", "test")
				require.NoError(t, err)
				err = h.up(optup.Parallel(4))
			}
			require.NoError(t, err, "the guide: a deploy of the earlier file then passes")
			require.Equal(t, h.files["b"].ConfigMap, h.zzNow(t), "the guide: and leaves the servers on the later one")

			listed, err := h.zzPulumi(t, "stack", "--show-urns", "--stack", "test")
			require.NoError(t, err)
			urn := regexp.MustCompile(`urn:pulumi:\S*kubernetes:apps/v1:StatefulSet::\S+`).FindString(listed)
			require.NotEmpty(t, urn)
			_, err = h.zzPulumi(t, "refresh", "--yes", "--stack", "test", "--target", urn)
			require.NoError(t, err)
			h.deploy(t, "a", 0, fileA())
			after := h.servers(t, "a", "a", "a")
			t.Logf("OBS each server runs A again; pods changed: %t %t %t", before[0].Pod != after[0].Pod, before[1].Pod != after[1].Pod, before[2].Pod != after[2].Pod)
		})
	}

	step("3 a deploy that timed out needs neither", func(t *testing.T) {
		before := h.servers(t, "a", "a", "a")
		h.partition, scratchTimeout = 2, "60"
		h.hubStack.args = h.args(fileB())
		err := h.up(optup.Parallel(4))
		require.ErrorContains(t, err, "timed out waiting to be Ready")
		scratchTimeout = ""
		require.Equal(t, h.files["b"].ConfigMap, h.zzNow(t))
		h.deploy(t, "a", 0, fileA())
		after := h.servers(t, "a", "a", "a")
		require.Equal(t, before[:2], after[:2], "a server that never left A does not restart")
	})

	step("4 a held deploy without the annotation fails and with it passes", func(t *testing.T) {
		scratchAwait = false
		defer func() { scratchAwait = true }()
		h.deploy(t, "b", 2, fileB())
		h.servers(t, "a", "a", "b")
		h.deploy(t, "a", 0, fileA())
		h.servers(t, "a", "a", "a")
	})

	step("5 a file by hand over 256 KiB", func(t *testing.T) {
		at := filepath.Join(t.TempDir(), "file.yaml")
		body, err := json.Marshal(map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "metadata": map[string]any{"name": "by-hand"}, "data": map[string]any{"auth.conf": strings.Repeat("x", 300<<10)}})
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(at, body, 0o600))
		_, err = h.kubectl(t, "apply", "-f", at)
		require.ErrorContains(t, err, "262144")
		_, err = h.kubectl(t, "apply", "--server-side", "-f", at)
		require.NoError(t, err)
	})
}

// TestZZTesterRoutes takes a hub's route password through its three stages and then to a layout step, and
// runs the built command at each place.
func TestZZTesterRoutes(t *testing.T) {
	t.Cleanup(func() { require.NoError(t, natschart.Close()) })
	h := newKindHub(t, kindNamespace)
	step := zzSteps(t, h)
	dir := t.TempDir()
	binary := filepath.Join(dir, "envoy-infra")
	build := exec.CommandContext(t.Context(), "go", "build", "-o", binary, "../cmd/envoy-infra")
	build.Env = append(os.Environ(), "GOWORK=off", "CGO_ENABLED=0")
	out, err := build.CombinedOutput()
	require.NoError(t, err, "%s", out)
	routes := func(t *testing.T, args ...string) (int, string, string) {
		t.Helper()
		command := exec.CommandContext(t.Context(), binary, append([]string{"routes"}, append(args, "--namespace", h.namespace, "--statefulset", kindHubName)...)...)
		command.Env = append(os.Environ(), "KUBECONFIG="+h.kubeconfig)
		var stdout, stderr bytes.Buffer
		command.Stdout, command.Stderr = &stdout, &stderr
		err := command.Run()
		var exit *exec.ExitError
		if err != nil && !errors.As(err, &exit) {
			require.NoError(t, err)
		}
		code := command.ProcessState.ExitCode()
		t.Logf("OBS envoy-infra routes %s: exit %d\nstdout: %s\nstderr: %s", args[0], code, stdout.String(), stderr.String())
		return code, stdout.String(), stderr.String()
	}
	refused := func(t *testing.T, record string) {
		t.Helper()
		at := filepath.Join(t.TempDir(), "again.json")
		code, _, stderr := routes(t, "record", "--out", at)
		require.Equal(t, 2, code)
		require.Contains(t, stderr, `the StatefulSet envoy/envoy-nats has the volume "hub-file"`)
		require.NoFileExists(t, at)
		code, stdout, stderr := routes(t, "check", "--record", record)
		require.Equal(t, 2, code)
		require.Contains(t, stderr, `the StatefulSet envoy/envoy-nats has the volume "hub-file"`)
		require.Empty(t, stdout, "no verdict")
	}
	_, err = h.client.CoreV1().Secrets(h.namespace).Create(t.Context(), &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "example-routes"},
		StringData: map[string]string{"password": "example-route-password-0123456789"}}, metav1.CreateOptions{})
	require.NoError(t, err)
	at := func(stage string, args *gcp.ClusteredNatsHubArgs) *gcp.ClusteredNatsHubArgs {
		args.RouteAuthorization = &gcp.ClusteredHubRouteAuthorizationArgs{SecretName: "example-routes", SecretKey: "password", Stage: stage}
		return args
	}
	record := filepath.Join(dir, "record.json")

	step("1 a hub without a layout step: record at env", func(t *testing.T) {
		h.deploy(t, "env", 0, at("env", flatHub()))
		h.servers(t, "env", "env", "env")
		code, _, _ := routes(t, "record", "--out", record)
		require.Equal(t, 0, code)
		require.FileExists(t, record)
	})
	step("2 the routes and the authorization stages, each a reload, and a clean check", func(t *testing.T) {
		before := h.servers(t, "env", "env", "env")
		h.deploy(t, "routes", 0, at("routes", flatHub()))
		h.settled(t, "routes", "routes", "routes")
		h.deploy(t, "authorization", 0, at("authorization", flatHub()))
		after := h.settled(t, "authorization", "authorization", "authorization")
		for i := range after {
			require.Equal(t, before[i].Container, after[i].Container, "a stage is a reload")
			require.NotEqual(t, before[i].Loaded, after[i].Loaded)
		}
		code, _, _ := routes(t, "check", "--record", record)
		require.Equal(t, 0, code)
	})
	step("3 the first layout step held after one server: both commands refuse", func(t *testing.T) {
		h.deploy(t, "a", 2, at("authorization", accountsHub()))
		h.servers(t, "authorization", "authorization", "a")
		refused(t, record)
	})
	step("4 back to the file without a step: the check judges again, and finds the new container", func(t *testing.T) {
		h.deploy(t, "authorization", 0, at("authorization", flatHub()))
		h.servers(t, "authorization", "authorization", "authorization")
		code, stdout, _ := routes(t, "check", "--record", record)
		require.Equal(t, 1, code)
		require.Contains(t, stdout, "envoy-nats-2: password read: has run a new container since the record")
	})
	step("5 the whole first roll: both refuse, and the servers' routes hold with the password", func(t *testing.T) {
		h.deploy(t, "a", 0, at("authorization", accountsHub()))
		h.servers(t, "a", "a", "a")
		refused(t, record)
		text, err := h.kubectl(t, "exec", "envoy-nats-0", "--container", "nats", "--", "sh", "-c", "wget -qO- http://127.0.0.1:8222/routez")
		require.NoError(t, err)
		var routez struct {
			Routes []struct {
				Remote string `json:"remote_name"`
			} `json:"routes"`
		}
		require.NoError(t, json.Unmarshal([]byte(text), &routez))
		names := map[string]bool{}
		for _, r := range routez.Routes {
			names[r.Remote] = true
		}
		require.Equal(t, map[string]bool{"envoy-nats-1": true, "envoy-nats-2": true}, names)
	})
	step("6 a hub that began with a layout step and stage env: record refuses", func(t *testing.T) {
		h.deploy(t, "env-a", 0, at("env", accountsHub()))
		h.servers(t, "env-a", "env-a", "env-a")
		refused(t, record)
	})
}

func TestZZTesterDestroy(t *testing.T) {
	t.Cleanup(func() { require.NoError(t, natschart.Close()) })
	h := newKindHub(t, kindNamespace)
	step := zzSteps(t, h)
	fileA := func() *gcp.ClusteredNatsHubArgs { return accountsHub("example.a") }
	step("a hub with accounts", func(t *testing.T) {
		h.deploy(t, "a", 0, fileA())
		h.servers(t, "a", "a", "a")
	})
	step("after a destroy the old place stays, and a new hub of that name needs it deleted by hand", func(t *testing.T) {
		own := h.zzNow(t)
		_, err := h.zzPulumi(t, "destroy", "--yes", "--stack", "test")
		require.Error(t, err, "the StatefulSet is protected")
		_, err = h.zzPulumi(t, "state", "unprotect", "--all", "--yes", "--stack", "test")
		require.NoError(t, err)
		_, err = h.zzPulumi(t, "destroy", "--yes", "--stack", "test")
		require.NoError(t, err)
		testwait.WithinPolling(t, kindRoll, time.Second, "the StatefulSet and its pods to go", func() bool {
			_, err := h.client.AppsV1().StatefulSets(h.namespace).Get(t.Context(), kindHubName, metav1.GetOptions{})
			gone := apierrors.IsNotFound(err)
			for _, pod := range []string{"-0", "-1", "-2"} {
				_, err := h.client.CoreV1().Pods(h.namespace).Get(t.Context(), kindHubName+pod, metav1.GetOptions{})
				gone = gone && apierrors.IsNotFound(err)
			}
			return gone
		})
		for _, name := range []string{own, kindShared} {
			_, err = h.client.CoreV1().ConfigMaps(h.namespace).Get(t.Context(), name, metav1.GetOptions{})
			require.NoError(t, err, "%s stays", name)
		}
		h.hubStack.args = h.args(fileA())
		err = h.up(optup.Parallel(4))
		require.Error(t, err)
		said := err.Error()
		at := strings.Index(said, kindShared)
		require.True(t, at >= 0, said)
		t.Logf("OBS a new hub beside the old place: %q", said[max(0, at-250):min(len(said), at+250)])
		require.Contains(t, said, "exists")
		require.NoError(t, h.client.CoreV1().ConfigMaps(h.namespace).Delete(t.Context(), kindShared, metav1.DeleteOptions{}))
		h.deploy(t, "a", 0, fileA())
		h.servers(t, "a", "a", "a")
		require.NotContains(t, h.shared(t), "auth.conf")
	})
}
