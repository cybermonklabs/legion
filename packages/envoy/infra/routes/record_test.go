package routes_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/infra/routes"
)

const inClusterConfigView = `*" config view --minify --output json") echo "error: current-context must exist in order to minify" >&2; exit 1 ;;`

func TestRecordAndCheckRunWithoutAKubeconfig(t *testing.T) {
	run := func(t *testing.T, script string, inPod bool) (int, int, string) {
		h := cleanHub()
		src, dir := fakeKubeHub(t, h)
		require.NoError(t, src.Close())
		require.NoError(t, os.WriteFile(filepath.Join(dir, "kubectl"), []byte(script), 0o700))
		opener := fakeKubectlOpener(dir)
		if inPod {
			opener = inPodKubectlOpener(dir, "10.96.0.1")
		}
		out := filepath.Join(t.TempDir(), "routes.json")
		var stdout, stderr bytes.Buffer
		base := []string{"--namespace", "envoy", "--statefulset", "envoy-nats", "--kubectl", filepath.Join(dir, "kubectl")}
		back := h.atEnv()
		record := routes.Command(context.Background(), append(append([]string{"record"}, base...), "--out", out), &stdout, &stderr, opener)
		back()
		if record != 0 {
			return record, -1, stderr.String()
		}
		check := routes.Command(context.Background(), append(append([]string{"check"}, base...), "--record", out), &stdout, &stderr, opener)
		return record, check, stdout.String() + stderr.String()
	}
	t.Run("control: through a kubeconfig context", func(t *testing.T) {
		record, check, out := run(t, fakeKubectl, false)
		require.Equal(t, []int{0, 0}, []int{record, check}, out)
	})
	t.Run("in a pod, with no kubeconfig", func(t *testing.T) {
		script := strings.Replace(fakeKubectl, `*" config view --minify --output json") [ -f "$dir/config.json" ] || { echo "error: current-context must exist in order to minify" >&2; exit 1; }
  exec cat "$dir/config.json" ;;`, inClusterConfigView, 1)
		require.NotEqual(t, fakeKubectl, script, "the fake's config view answers as in a pod")
		record, check, out := run(t, script, true)
		require.Equal(t, []int{0, 0}, []int{record, check}, out)
	})
}

func TestRoutesRefusesAHubThatEachStageRestarts(t *testing.T) {
	run := func(t *testing.T, args []string, volume string, env, restarted bool) (code int, stdout, stderr, calls string) {
		t.Helper()
		h := cleanHub()
		if restarted {
			for i := range h.pods {
				h.pods[i].UID = podUID(10 + i)
			}
		}
		src, dir := fakeKubeHub(t, h)
		require.NoError(t, src.Close())
		if env {
			defer h.atEnv()()
		}
		var sts map[string]any
		body, err := os.ReadFile(filepath.Join(dir, "statefulset.json"))
		require.NoError(t, err)
		require.NoError(t, json.Unmarshal(body, &sts))
		sts["spec"].(map[string]any)["template"] = map[string]any{"spec": map[string]any{"volumes": []any{
			map[string]any{"name": "pid", "emptyDir": map[string]any{}}, map[string]any{"name": volume},
		}}}
		body, err = json.Marshal(sts)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(dir, "statefulset.json"), body, 0o600))
		require.NoError(t, os.Remove(filepath.Join(dir, "calls")))
		var outs, errs bytes.Buffer
		code = routes.Command(context.Background(), append(args, "--namespace", "envoy", "--statefulset", "envoy-nats",
			"--kubectl", filepath.Join(dir, "kubectl")), &outs, &errs, fakeKubectlOpener(dir))
		body, err = os.ReadFile(filepath.Join(dir, "calls"))
		require.NoError(t, err)
		return code, outs.String(), errs.String(), string(body)
	}
	const refusal = `the StatefulSet envoy/envoy-nats has the volume "hub-file"`
	atEnv := filepath.Join(t.TempDir(), "routes.json")
	code, _, stderr, _ := run(t, []string{"record", "--out", atEnv}, "config", true, false)
	require.Equal(t, 0, code, "control: a hub whose servers reload their file: %s", stderr)

	t.Run("record", func(t *testing.T) {
		out := filepath.Join(t.TempDir(), "routes.json")
		code, stdout, stderr, calls := run(t, []string{"record", "--out", out}, "hub-file", true, false)
		require.Equal(t, 2, code, stdout)
		require.Contains(t, stderr, refusal)
		require.NoFileExists(t, out)
		require.NotContains(t, calls, " get pod ")
	})
	t.Run("check", func(t *testing.T) {
		code, stdout, stderr, calls := run(t, []string{"check", "--record", atEnv}, "hub-file", false, true)
		require.Equal(t, 2, code, stdout)
		require.Contains(t, stderr, refusal)
		require.Empty(t, stdout, "no verdict on the password")
		require.NotContains(t, calls, " get pod ")
	})
	t.Run("control: check of new pods on a hub whose servers reload their file", func(t *testing.T) {
		code, stdout, _, _ := run(t, []string{"check", "--record", atEnv}, "config", false, true)
		require.Equal(t, 1, code, stdout)
		require.Contains(t, stdout, "envoy-nats-0: password read: has run a new container since the record")
	})
}

func TestKubectlRecordWaitsForTheControllerToObserveTheSpec(t *testing.T) {
	h := cleanHub()
	src, dir := fakeKubeHub(t, h)
	t.Cleanup(func() { require.NoError(t, src.Close()) })
	back := h.atEnv()
	defer back()
	write := func(generation, observed int) {
		t.Helper()
		sts, err := json.Marshal(map[string]any{"kind": "StatefulSet", "metadata": map[string]any{"generation": generation},
			"spec": map[string]any{"replicas": len(h.pods)},
			"status": map[string]any{"observedGeneration": observed, "replicas": len(h.pods), "updatedReplicas": len(h.pods),
				"currentRevision": "envoy-nats-new", "updateRevision": "envoy-nats-new"}})
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(dir, "statefulset.json"), sts, 0o600))
	}
	write(5, 5)
	_, err := routes.Take(context.Background(), src, "envoy", "envoy-nats", started)
	require.NoError(t, err, "control: the controller has observed generation 5")
	write(6, 5)
	_, err = routes.Take(context.Background(), src, "envoy", "envoy-nats", started)
	require.Error(t, err, "generation 6 not yet observed: the status's revisions are the roll before")
}

func TestKubectlRecordNeedsBothHalvesOfAFinishedRoll(t *testing.T) {
	h := cleanHub()
	src, dir := fakeKubeHub(t, h)
	t.Cleanup(func() { require.NoError(t, src.Close()) })
	back := h.atEnv()
	defer back()
	write := func(current string, pod2Revision string) {
		t.Helper()
		sts, err := json.Marshal(map[string]any{"kind": "StatefulSet", "spec": map[string]any{"replicas": len(h.pods)},
			"status": map[string]any{"replicas": len(h.pods), "updatedReplicas": len(h.pods), "currentRevision": current, "updateRevision": "envoy-nats-new"}})
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(dir, "statefulset.json"), sts, 0o600))
		p := h.pods[2]
		pod := kubePod(p.Name, p.UID, p.IP, p.Ready, int(p.RestartCount), p.StartedAt)
		pod["metadata"].(map[string]any)["labels"] = map[string]any{"controller-revision-hash": pod2Revision}
		body, err := json.Marshal(pod)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(dir, "pod-"+p.Name+".json"), body, 0o600))
	}
	write("envoy-nats-new", "envoy-nats-new")
	_, err := routes.Take(context.Background(), src, "envoy", "envoy-nats", started)
	require.NoError(t, err, "control: a finished roll, every pod on its revision")
	write("envoy-nats-old", "envoy-nats-new")
	_, err = routes.Take(context.Background(), src, "envoy", "envoy-nats", started)
	require.ErrorContains(t, err, "not on the update revision of a finished roll", "every replica updated, the current revision still the old")
	write("envoy-nats-new", "envoy-nats-old")
	_, err = routes.Take(context.Background(), src, "envoy", "envoy-nats", started)
	require.ErrorContains(t, err, "envoy-nats-2 not on the update revision of a finished roll", "a finished roll's status, one pod on another revision")
}

func TestKubectlRecordRefusesARollThatHasNotFinished(t *testing.T) {
	h := cleanHub()
	src, dir := fakeKubeHub(t, h)
	t.Cleanup(func() { require.NoError(t, src.Close()) })
	back := h.atEnv()
	defer back()
	routeEnv := []any{
		map[string]any{"name": "GOMEMLIMIT", "value": "1638MiB"},
		map[string]any{"name": "NATS_ROUTE_PASSWORD", "valueFrom": map[string]any{"secretKeyRef": map[string]any{"name": "envoy-nats-route", "key": "route"}}},
		map[string]any{"name": "NATS_ROUTE_URLS", "value": "[nats://route:$(NATS_ROUTE_PASSWORD)@envoy-nats-0.envoy-nats-headless:6222]"},
	}
	write := func(updated int, currentRevision string, revisions map[string]string, env map[string][]any) {
		t.Helper()
		sts, err := json.Marshal(map[string]any{"kind": "StatefulSet", "spec": map[string]any{"replicas": len(h.pods)},
			"status": map[string]any{"replicas": len(h.pods), "readyReplicas": len(h.pods), "updatedReplicas": updated,
				"currentRevision": currentRevision, "updateRevision": "envoy-nats-new"}})
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(dir, "statefulset.json"), sts, 0o600))
		for _, p := range h.pods {
			pod := kubePod(p.Name, p.UID, p.IP, true, 0, started)
			pod["metadata"].(map[string]any)["labels"] = map[string]any{"controller-revision-hash": revisions[p.Name]}
			pod["spec"] = map[string]any{"containers": []any{map[string]any{"name": "nats", "env": env[p.Name]}}}
			body, err := json.Marshal(pod)
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(filepath.Join(dir, "pod-"+p.Name+".json"), body, 0o600))
		}
	}
	allNew := map[string]string{"envoy-nats-0": "envoy-nats-new", "envoy-nats-1": "envoy-nats-new", "envoy-nats-2": "envoy-nats-new"}
	allEnv := map[string][]any{"envoy-nats-0": routeEnv, "envoy-nats-1": routeEnv, "envoy-nats-2": routeEnv}

	write(3, "envoy-nats-new", allNew, allEnv)
	_, err := routes.Take(context.Background(), src, "envoy", "envoy-nats", started.Add(time.Minute))
	require.NoError(t, err, "control: the env roll has finished on every pod")

	write(2, "envoy-nats-old", map[string]string{"envoy-nats-0": "envoy-nats-old", "envoy-nats-1": "envoy-nats-new", "envoy-nats-2": "envoy-nats-new"}, allEnv)
	_, err = routes.Take(context.Background(), src, "envoy", "envoy-nats", started.Add(time.Minute))
	require.ErrorContains(t, err, "envoy-nats-0", "a pod the roll has not reached yet")

	write(3, "envoy-nats-new", allNew, map[string][]any{"envoy-nats-0": routeEnv, "envoy-nats-1": routeEnv,
		"envoy-nats-2": {map[string]any{"name": "GOMEMLIMIT", "value": "1638MiB"}}})
	_, err = routes.Take(context.Background(), src, "envoy", "envoy-nats", started.Add(time.Minute))
	require.ErrorContains(t, err, "envoy-nats-2", "a pod whose nats container has no route variables: env has not been applied")
}

func TestCheckRefusesARecordOfAnotherContext(t *testing.T) {
	h := cleanHub()
	h.atEnv()
	out := filepath.Join(t.TempDir(), "routes.json")
	code, _, stderr, _ := runRoutes(h, "record", "--namespace", "envoy", "--statefulset", "envoy-nats", "--out", out, "--context", "staging")
	require.Equal(t, 0, code, stderr)

	code, stdout, stderr, _ := runRoutes(cleanHub(), "check", "--namespace", "envoy", "--statefulset", "envoy-nats", "--record", out, "--context", "staging")
	require.Equal(t, 0, code, "control: the context the record was taken through: stdout %q stderr %q", stdout, stderr)

	code, stdout, stderr, _ = runRoutes(cleanHub(), "check", "--namespace", "envoy", "--statefulset", "envoy-nats", "--record", out, "--context", "production")
	require.Equal(t, 2, code, "a record taken through another context: stdout %q stderr %q", stdout, stderr)
}
