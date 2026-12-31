//go:build hubkind

package gcp_test

import (
	"context"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/sjawhar/envoy/infra/gcp"
	"github.com/sjawhar/envoy/infra/hubfile"
	"github.com/sjawhar/envoy/infra/internal/natschart"
	"github.com/sjawhar/envoy/internal/testwait"
)

func (h *kindHub) zzReader(t *testing.T, name string) string {
	t.Helper()
	pods := h.client.CoreV1().Pods(kindNamespace)
	_, err := pods.Create(t.Context(), &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name}, Spec: corev1.PodSpec{
		RestartPolicy: corev1.RestartPolicyNever,
		Containers: []corev1.Container{{Name: "reader", Image: requiredEnv(t, "HUB_KIND_NATS_IMAGE"), Command: []string{"sh", "-c", "ls /old; wc -c < /old/auth.conf"},
			VolumeMounts: []corev1.VolumeMount{{Name: "old", MountPath: "/old"}}}},
		Volumes: []corev1.Volume{{Name: "old", VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{LocalObjectReference: corev1.LocalObjectReference{Name: kindShared}}}}},
	}}, metav1.CreateOptions{})
	require.NoError(t, err)
	var phase corev1.PodPhase
	testwait.WithinPolling(t, kindRoll, time.Second, "the reader "+name+" to end", func() bool {
		pod, err := pods.Get(t.Context(), name, metav1.GetOptions{})
		require.NoError(t, err)
		phase = pod.Status.Phase
		return phase == corev1.PodSucceeded || phase == corev1.PodFailed
	})
	log, err := h.kubectl(t, "logs", name)
	require.NoError(t, err)
	t.Logf("OBS a program that reads auth.conf in the old place: %s: %q", phase, strings.TrimSpace(log))
	return string(phase)
}

func TestZZTesterNewHub(t *testing.T) {
	t.Cleanup(func() { require.NoError(t, natschart.Close()) })
	h := newKindHub(t, kindNamespace)
	step := func(name string, run func(t *testing.T)) {
		began := time.Now()
		ok := t.Run(name, func(t *testing.T) { h.t = t; run(t) })
		t.Logf("ZZ %s: ok=%t %s", name, ok, time.Since(began).Round(time.Second))
		if !ok {
			t.FailNow()
		}
	}
	flat := func() *gcp.ClusteredNatsHubArgs { return flatHub("example.more") }
	fileA := func() *gcp.ClusteredNatsHubArgs { return accountsHub("example.a") }
	var before [3]kindServer

	step("1 a hub that begins with accounts", func(t *testing.T) {
		h.deploy(t, "a", 0, fileA())
		before = h.servers(t, "a", "a", "a")
		require.NotContains(t, h.shared(t), "auth.conf", "no auth.conf in the old place from the start")
		require.Equal(t, string(corev1.PodFailed), h.zzReader(t, "example-reader-new"))
	})

	step("2 the way back is the first change since the hub's creation", func(t *testing.T) {
		hub, err := h.client.AppsV1().StatefulSets(kindNamespace).Get(t.Context(), kindHubName, metav1.GetOptions{})
		require.NoError(t, err)
		t.Logf("OBS generation before the way back: %d", hub.Generation)
		ctx, stop := context.WithCancel(t.Context())
		var filled, moved time.Time
		var wait sync.WaitGroup
		wait.Add(1)
		go func() {
			defer wait.Done()
			for ctx.Err() == nil && (filled.IsZero() || moved.IsZero()) {
				gone := false
				for i := range before {
					pod, err := h.client.CoreV1().Pods(kindNamespace).Get(ctx, kindHubName+"-"+string(rune('0'+i)), metav1.GetOptions{})
					gone = gone || (err == nil && (string(pod.UID) != before[i].Pod || pod.DeletionTimestamp != nil))
				}
				if gone && moved.IsZero() {
					moved = time.Now()
				}
				held, err := h.client.CoreV1().ConfigMaps(kindNamespace).Get(ctx, kindShared, metav1.GetOptions{})
				if err == nil && held.Data["auth.conf"] != "" && filled.IsZero() {
					filled = time.Now()
				}
				if gone && filled.IsZero() {
					t.Errorf("a server restarts before the old place has the file")
				}
				testwait.Pause(50 * time.Millisecond)
			}
		}()
		t.Cleanup(func() { stop(); wait.Wait() })
		h.deploy(t, "flat", 0, flat())
		after := h.servers(t, "flat", "flat", "flat")
		stop()
		wait.Wait()
		require.False(t, filled.IsZero() || moved.IsZero())
		t.Logf("OBS the old place had the file %s before the first server left", moved.Sub(filled).Round(10*time.Millisecond))
		for i := range after {
			t.Logf("OBS server %d: volumes %q, the file of its pod %t, names %q", i, after[i].Volumes, after[i].AuthConf == h.files["flat"].AuthConf, after[i].Names)
			require.NotEqual(t, before[i].Pod, after[i].Pod)
		}
		require.Equal(t, string(corev1.PodSucceeded), h.zzReader(t, "example-reader-flat"))
	})

	step("3 forward again, and each server restarts once more", func(t *testing.T) {
		h.deploy(t, "a", 0, fileA())
		now := h.servers(t, "a", "a", "a")
		for i := range now {
			h.replacePod(t, i, now[i])
		}
		h.servers(t, "a", "a", "a")
	})

	step("4 the object of the file of now is deleted", func(t *testing.T) {
		now := h.servers(t, "a", "a", "a")
		require.NoError(t, h.client.CoreV1().ConfigMaps(kindNamespace).Delete(t.Context(), h.files["a"].ConfigMap, metav1.DeleteOptions{}))
		_, err := hubfile.Now(t.Context(), h.client, kindNamespace, kindHubName)
		t.Logf("OBS hubfile.Now without it: %v", err)
		require.ErrorContains(t, err, h.files["a"].ConfigMap)
		script := `. "$1/lib/hub-file.sh"
kubectl --kubeconfig "$2" -n envoy get statefulset envoy-nats -o json > "$3/hub.json" || exit 9
hub_auth_conf envoy envoy-nats "$3/hub.json" "$3/auth.conf" kubectl --kubeconfig "$2"; echo "exit $?"`
		out, err := exec.CommandContext(t.Context(), "bash", "-c", script, "gate", filepath.Join("..", "..", "scripts"), h.kubeconfig, t.TempDir()).CombinedOutput()
		require.NoError(t, err, "%s", out)
		t.Logf("OBS the gate's reader without it: %s", strings.TrimSpace(string(out)))
		require.NotContains(t, string(out), "exit 0")
		exists := func() bool {
			list, err := h.client.CoreV1().ConfigMaps(kindNamespace).List(t.Context(), metav1.ListOptions{})
			require.NoError(t, err)
			return slices.ContainsFunc(list.Items, func(c corev1.ConfigMap) bool { return c.Name == h.files["a"].ConfigMap })
		}
		h.apply(h.args(fileA()))
		t.Logf("OBS after the same deploy again the object is there: %t", exists())
		if !exists() {
			_, err := h.stack.Refresh(t.Context())
			t.Logf("OBS pulumi refresh: %v", err)
			h.apply(h.args(fileA()))
			t.Logf("OBS after a refresh and the same deploy it is there: %t", exists())
		}
		after := h.servers(t, "a", "a", "a")
		require.Equal(t, now, after, "no server restarts for it")
		h.replacePod(t, 1, after[1])
		h.servers(t, "a", "a", "a")
	})
}
