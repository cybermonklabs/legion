//go:build hubkind

package gcp_test

import (
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/sjawhar/envoy/infra/gcp"
	"github.com/sjawhar/envoy/infra/hubfile"
	"github.com/sjawhar/envoy/infra/internal/natschart"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/natsproof"
)

func (h *kindHub) zzPod(t *testing.T, i int) string {
	t.Helper()
	pod, err := h.client.CoreV1().Pods(kindNamespace).Get(t.Context(), fmt.Sprintf("%s-%d", kindHubName, i), metav1.GetOptions{})
	if err != nil {
		return err.Error()
	}
	var out []string
	for _, s := range pod.Status.ContainerStatuses {
		state := "running"
		if s.State.Waiting != nil {
			state = "waiting " + s.State.Waiting.Reason
		}
		if s.State.Terminated != nil {
			state = fmt.Sprintf("terminated %d", s.State.Terminated.ExitCode)
		}
		out = append(out, fmt.Sprintf("%s: ready=%t restarts=%d %s", s.Name, s.Ready, s.RestartCount, state))
	}
	return fmt.Sprintf("uid=%s volumes=%q %s", pod.UID, hubVolumes(pod.Spec), strings.Join(out, "; "))
}

func (h *kindHub) zzProof(t *testing.T, digest string) {
	t.Helper()
	maps_ := h.client.CoreV1().ConfigMaps(kindNamespace)
	held, err := maps_.Get(t.Context(), natsproof.ProofsConfigMap, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		_, err = maps_.Create(t.Context(), &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: natsproof.ProofsConfigMap}, Data: map[string]string{natsproof.LayoutKey: digest}}, metav1.CreateOptions{})
		require.NoError(t, err)
		return
	}
	require.NoError(t, err)
	held.Data = map[string]string{natsproof.LayoutKey: digest}
	_, err = maps_.Update(t.Context(), held, metav1.UpdateOptions{})
	require.NoError(t, err)
}

func (h *kindHub) zzGate(t *testing.T) (string, string) {
	t.Helper()
	dir := t.TempDir()
	script := `set -u
. "$1/lib/hub-file.sh"
kubectl --kubeconfig "$2" -n envoy get statefulset envoy-nats -o json > "$3/hub.json" || exit 9
hub_auth_conf envoy envoy-nats "$3/hub.json" "$3/auth.conf" kubectl --kubeconfig "$2"; echo "exit $?"`
	out, err := exec.CommandContext(t.Context(), "bash", "-c", script, "gate", filepath.Join("..", "..", "scripts"), h.kubeconfig, dir).CombinedOutput()
	require.NoError(t, err, "%s", out)
	text, _ := os.ReadFile(filepath.Join(dir, "auth.conf"))
	return strings.TrimSpace(string(out)), string(text)
}

func TestZZTesterHubFile(t *testing.T) {
	t.Cleanup(func() { require.NoError(t, natschart.Close()) })
	h := newKindHub(t, kindNamespace)
	step := func(name string, needed bool, run func(t *testing.T)) {
		began := time.Now()
		ok := t.Run(name, func(t *testing.T) { h.t = t; run(t) })
		t.Logf("ZZ %s: ok=%t %s", name, ok, time.Since(began).Round(time.Second))
		if !ok && needed {
			t.FailNow()
		}
	}
	flat := func() *gcp.ClusteredNatsHubArgs { return flatHub("example.more") }
	fileA := func() *gcp.ClusteredNatsHubArgs {
		args := accountsHub("example.a")
		args.MaxFileStoreGb = pulumi.IntRef(5)
		return args
	}
	fileB := func() *gcp.ClusteredNatsHubArgs {
		args := accountsHub("example.b")
		args.MaxFileStoreGb = pulumi.IntRef(3)
		return args
	}
	dropped := func(args *gcp.ClusteredNatsHubArgs) *gcp.ClusteredNatsHubArgs {
		args.DropSharedAuthConf = true
		return args
	}
	digestOf := func(t *testing.T, name string) string {
		t.Helper()
		digest, err := natslayout.DeclaredGraphDigestOf([]byte(h.files[name].AuthConf))
		require.NoError(t, err)
		return digest
	}
	unmoved := func(t *testing.T, names ...string) [3]kindServer {
		t.Helper()
		now := h.servers(t, names...)
		later := h.settled(t, names...)
		require.Equal(t, now, later, "no server reloads or restarts while nothing is deployed")
		return later
	}
	bounce := func(t *testing.T, i int, names ...string) {
		t.Helper()
		now := h.servers(t, names...)
		h.killContainer(t, i, now[i])
		killed := h.servers(t, names...)
		require.Equal(t, now[i].Pod, killed[i].Pod)
		require.NotEqual(t, now[i].Container, killed[i].Container)
		h.replacePod(t, i, killed[i])
		h.servers(t, names...)
	}
	var old map[string]string
	var before [3]kindServer

	step("1 a file at the limit is taken by a real API server and one byte more is not", false, func(t *testing.T) {
		for size, want := range map[int]bool{1 << 20: true, 1<<20 + 1: false} {
			_, err := h.client.CoreV1().ConfigMaps(kindNamespace).Create(t.Context(), &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{Name: fmt.Sprintf("example-size-%d", size)}, Immutable: pulumi.BoolRef(true),
				Data: map[string]string{"auth.conf": strings.Repeat("\"x\"\n", size/4) + strings.Repeat("#", size%4)},
			}, metav1.CreateOptions{})
			t.Logf("OBS size %d: %v", size, err)
			require.Equal(t, want, err == nil)
		}
	})

	step("2 the first deploy with accounts is the first change of the hub, brings another nats.conf, and is held", true, func(t *testing.T) {
		h.deploy(t, "flat", 0, flat())
		before = h.servers(t, "flat", "flat", "flat")
		old = h.shared(t)
		h.deploy(t, "a", 2, fileA())
		require.NotEqual(t, h.files["flat"].NatsConf, h.files["a"].NatsConf, "the two files differ in nats.conf too")
		h.servers(t, "flat", "flat", "a")
		after := h.settled(t, "flat", "flat", "a")
		require.Equal(t, before[:2], after[:2])
		require.Equal(t, old, h.shared(t))
	})

	step("3 a killed server of the held first roll keeps both texts and reloads nothing", true, func(t *testing.T) {
		for i := range 3 {
			bounce(t, i, "flat", "flat", "a")
		}
		unmoved(t, "flat", "flat", "a")
		require.Equal(t, old, h.shared(t))
	})

	step("4 the gate's reader finds the template's file in the held roll", false, func(t *testing.T) {
		out, text := h.zzGate(t)
		t.Logf("OBS gate: %s", out)
		require.Equal(t, h.files["a"].ConfigMap+"\nexit 0", out)
		require.Equal(t, h.files["a"].AuthConf, text)
	})

	step("5 the object of A is gone in the middle of a roll to B, and A comes back", true, func(t *testing.T) {
		h.deploy(t, "a", 0, fileA())
		h.servers(t, "a", "a", "a")
		h.deploy(t, "b", 2, fileB())
		held := h.servers(t, "a", "a", "b")
		require.NoError(t, h.client.CoreV1().ConfigMaps(kindNamespace).Delete(t.Context(), h.files["a"].ConfigMap, metav1.DeleteOptions{}))
		_, err := hubfile.OfPods(t.Context(), h.client, kindNamespace, kindHubName)
		t.Logf("OBS OfPods with A gone: %v", err)
		require.ErrorContains(t, err, h.files["a"].ConfigMap)
		_, _ = h.kubectl(t, "delete", "pod", kindHubName+"-1", "--wait=true")
		testwait.Pause(30 * time.Second)
		t.Logf("OBS server 1, whose pod was deleted while A is gone: %s", h.zzPod(t, 1))
		h.deploy(t, "a", 0, fileA())
		after := h.servers(t, "a", "a", "a")
		require.Equal(t, held[0], after[0], "server 0 never left A and does not restart")
		require.Equal(t, old, h.shared(t))
	})

	step("6 the setting with a key that fits from before, while two servers lack the file", false, func(t *testing.T) {
		h.zzProof(t, digestOf(t, "a"))
		h.deploy(t, "flat", 0, flat())
		h.servers(t, "flat", "flat", "flat")
		h.deploy(t, "a", 2, fileA())
		h.servers(t, "flat", "flat", "a")
		proof, err := h.client.CoreV1().ConfigMaps(kindNamespace).Get(t.Context(), natsproof.ProofsConfigMap, metav1.GetOptions{})
		require.NoError(t, err)
		t.Logf("OBS the key after the way back and the new roll: %q, digest of A %q", proof.Data, digestOf(t, "a"))
		h.hubStack.args = h.args(dropped(fileA()))
		_, previewed := h.stack.Preview(t.Context())
		t.Logf("OBS preview of dropSharedAuthConf with two servers on the old place: error=%v", previewed)
		_, updated := h.stack.Up(t.Context())
		if previewed != nil {
			t.Logf("OBS update of it: error=%v", updated)
			require.ErrorContains(t, previewed, "dropSharedAuthConf")
			require.ErrorContains(t, updated, "dropSharedAuthConf")
			require.Equal(t, old, h.shared(t), "a refused deploy leaves the old place as it was")
			unmoved(t, "flat", "flat", "a")
			bounce(t, 0, "flat", "flat", "a")
			h.deploy(t, "a", 0, fileA())
			h.servers(t, "a", "a", "a")
			h.deploy(t, "a", 0, dropped(fileA()))
			require.NotContains(t, h.shared(t), "auth.conf", "the same key is enough once each server has the file")
			return
		}
		t.Logf("OBS update: error=%v; keys of the old place now: %q", updated, slices.Sorted(maps.Keys(h.shared(t))))
		testwait.Pause(kubeletSync)
		files, err := h.kubectl(t, "exec", kindHubName+"-0", "--container", "nats", "--", "ls", "/etc/nats-config")
		t.Logf("OBS server 0 sees %q %v", strings.Fields(files), err)
		log, _ := h.kubectl(t, "logs", kindHubName+"-0", "--container", "nats", "--tail=6")
		t.Logf("OBS server 0's log before a restart:\n%s", log)
		_, _ = h.kubectl(t, "exec", kindHubName+"-0", "--container", "nats", "--", "sh", "-c", "kill -9 $(pidof nats-server)")
		testwait.Pause(60 * time.Second)
		t.Logf("OBS server 0 after its container was killed: %s", h.zzPod(t, 0))
		log, _ = h.kubectl(t, "logs", kindHubName+"-0", "--container", "nats", "--tail=6")
		t.Logf("OBS server 0's log after it:\n%s", log)
		t.Errorf("the setting was taken while two servers read the old place")
	})

	step("7 the way back to a file without accounts repairs what the setting did", true, func(t *testing.T) {
		h.deploy(t, "flat", 0, flat())
		h.servers(t, "flat", "flat", "flat")
		require.Equal(t, old, h.shared(t))
	})

	step("8 each server restarts after the old place has lost the file", true, func(t *testing.T) {
		h.deploy(t, "a", 0, fileA())
		h.servers(t, "a", "a", "a")
		h.zzProof(t, digestOf(t, "a"))
		h.deploy(t, "a", 0, dropped(fileA()))
		require.NotContains(t, h.shared(t), "auth.conf")
		for i := range 3 {
			bounce(t, i, "a", "a", "a")
		}
		before = unmoved(t, "a", "a", "a")
	})

	step("9 a way back to a file without accounts is held, and taken back from its middle", true, func(t *testing.T) {
		h.deploy(t, "flat", 2, flat())
		require.Equal(t, h.files["flat"].AuthConf, h.shared(t)["auth.conf"])
		h.servers(t, "a", "a", "flat")
		held := h.settled(t, "a", "a", "flat")
		require.Equal(t, before[:2], held[:2])
		out, text := h.zzGate(t)
		t.Logf("OBS gate: %s", out)
		require.Equal(t, h.files["flat"].AuthConf, text)
		for i := range 3 {
			bounce(t, i, "a", "a", "flat")
		}
		held = h.servers(t, "a", "a", "flat")
		h.deploy(t, "a", 0, fileA())
		after := h.servers(t, "a", "a", "a")
		require.Equal(t, held[:2], after[:2])
		require.Equal(t, h.files["flat"].AuthConf, h.shared(t)["auth.conf"], "the old place keeps the file without accounts")
	})

	step("10 synced writes, which main brings to the chart's values, on a hub with a file of its own", false, func(t *testing.T) {
		before := h.servers(t, "a", "a", "a")
		synced := func() *gcp.ClusteredNatsHubArgs {
			args := fileA()
			args.SyncAlways = true
			return args
		}
		shared := h.shared(t)
		h.deploy(t, "synced", 2, synced())
		require.Equal(t, h.files["a"].ConfigMap, h.files["synced"].ConfigMap, "auth.conf is the same text")
		require.NotContains(t, h.files["a"].NatsConf, "sync_interval")
		require.Contains(t, h.files["synced"].NatsConf, "sync_interval")
		h.servers(t, "a", "a", "synced")
		held := h.settled(t, "a", "a", "synced")
		require.Equal(t, before[:2], held[:2], "a held server neither restarts nor reloads")
		h.deploy(t, "synced", 0, synced())
		after := h.servers(t, "synced", "synced", "synced")
		for i := range after {
			require.NotEqual(t, before[i].Pod, after[i].Pod)
			said, err := h.kubectl(t, "exec", fmt.Sprintf("%s-%d", kindHubName, i), "--container", "nats", "--", "sh", "-c", "wget -qO- http://127.0.0.1:8222/varz | grep -i sync")
			require.NoError(t, err)
			t.Logf("OBS server %d says of its syncs: %s", i, strings.Join(strings.Fields(said), " "))
			require.Contains(t, strings.ReplaceAll(said, " ", ""), "\"sync_always\":true")
		}
		require.Equal(t, shared, h.shared(t), "the old place is as it was")
		h.deploy(t, "a", 0, fileA())
		h.servers(t, "a", "a", "a")
	})
}
