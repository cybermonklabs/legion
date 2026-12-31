//go:build hubkind

package gcp_test

import (
	"context"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/watch"

	"github.com/sjawhar/envoy/infra/gcp"
	"github.com/sjawhar/envoy/infra/internal/natschart"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/natsproof"
)

// TestZZTesterWhole gives three servers A, B, A and B, each by a preview and one whole deploy that waits for the
// roll, and touches nothing between them.
func TestZZTesterWhole(t *testing.T) {
	t.Cleanup(func() { require.NoError(t, natschart.Close()) })
	scratchAwait = true
	h := newKindHub(t, kindNamespace)
	h.limit = 11 * time.Minute
	step := zzSteps(t, h)
	fileA := func() *gcp.ClusteredNatsHubArgs { return accountsHub("example.a") }
	fileB := func() *gcp.ClusteredNatsHubArgs { return accountsHub("example.b") }
	var before [3]kindServer
	var old map[string]string

	step("0 a hub without accounts", func(t *testing.T) {
		h.deploy(t, "flat", 0, flatHub())
		before = h.servers(t, "flat", "flat", "flat")
		old = h.shared(t)
	})
	for i, name := range []string{"a", "b", "a", "b"} {
		step(strconv.Itoa(i+1)+" file "+name+" by one whole deploy", func(t *testing.T) {
			args := fileA()
			if name == "b" {
				args = fileB()
			}
			h.deploy(t, name, 0, args)
			for s := range 3 {
				now, err := h.server(t, s)
				t.Logf("OBS server %d as the deploy passes: err=%v its file %t, volumes %q, names %q", s, err, now.AuthConf == h.files[name].AuthConf, now.Volumes, now.Names)
				require.NoError(t, err)
				require.Equal(t, h.files[name].AuthConf, now.AuthConf)
			}
			after := h.servers(t, name, name, name)
			for s := range after {
				require.NotEqual(t, before[s].Pod, after[s].Pod, "each server restarts for another file")
			}
			require.Equal(t, old, h.shared(t), "the old place stays as it was")
			before = after
		})
	}
	require.NotEqual(t, h.files["a"].ConfigMap, h.files["b"].ConfigMap)
}

func zzVersion(t *testing.T, meta metav1.ObjectMeta) uint64 {
	version, err := strconv.ParseUint(meta.ResourceVersion, 10, 64)
	require.NoError(t, err)
	return version
}

// TestZZTesterOrder takes a hub that began with accounts back to a file without them, and reads the order of the
// writes from the API server's own versions. Then it asks for the setting too early in two ways.
func TestZZTesterOrder(t *testing.T) {
	t.Cleanup(func() { require.NoError(t, natschart.Close()) })
	h := newKindHub(t, kindNamespace)
	step := zzSteps(t, h)
	fileA := func() *gcp.ClusteredNatsHubArgs { return accountsHub("example.a") }
	dropped := func() *gcp.ClusteredNatsHubArgs {
		args := fileA()
		args.DropSharedAuthConf = true
		return args
	}

	step("1 a hub that begins with accounts", func(t *testing.T) {
		h.deploy(t, "a", 0, fileA())
		h.servers(t, "a", "a", "a")
		require.NotContains(t, h.shared(t), "auth.conf")
	})

	step("2 the old place has the file before the StatefulSet names it, and before a server leaves", func(t *testing.T) {
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		maps, err := h.client.CoreV1().ConfigMaps(h.namespace).Watch(ctx, metav1.ListOptions{FieldSelector: "metadata.name=" + kindShared})
		require.NoError(t, err)
		hubs, err := h.client.AppsV1().StatefulSets(h.namespace).Watch(ctx, metav1.ListOptions{FieldSelector: "metadata.name=" + kindHubName})
		require.NoError(t, err)
		pods, err := h.client.CoreV1().Pods(h.namespace).Watch(ctx, metav1.ListOptions{})
		require.NoError(t, err)
		var lock sync.Mutex
		var filled, named, left uint64
		first := func(at *uint64, version uint64) {
			lock.Lock()
			defer lock.Unlock()
			if *at == 0 {
				*at = version
			}
		}
		var wait sync.WaitGroup
		follow := func(w watch.Interface, see func(watch.Event)) {
			wait.Add(1)
			go func() {
				defer wait.Done()
				for event := range w.ResultChan() {
					see(event)
				}
			}()
		}
		follow(maps, func(e watch.Event) {
			if held, ok := e.Object.(*corev1.ConfigMap); ok && held.Data["auth.conf"] != "" {
				first(&filled, zzVersion(t, held.ObjectMeta))
			}
		})
		follow(hubs, func(e watch.Event) {
			if hub, ok := e.Object.(*appsv1.StatefulSet); ok && slices.Equal(hubVolumes(hub.Spec.Template.Spec), []string{"config"}) {
				first(&named, zzVersion(t, hub.ObjectMeta))
			}
		})
		follow(pods, func(e watch.Event) {
			if pod, ok := e.Object.(*corev1.Pod); ok && (e.Type == watch.Deleted || pod.DeletionTimestamp != nil) {
				first(&left, zzVersion(t, pod.ObjectMeta))
			}
		})
		h.deploy(t, "flat", 0, flatHub())
		h.servers(t, "flat", "flat", "flat")
		stop()
		maps.Stop()
		hubs.Stop()
		pods.Stop()
		wait.Wait()
		t.Logf("OBS versions of the API server: the old place has the file at %d, the StatefulSet names it at %d, the first server leaves at %d", filled, named, left)
		require.NotZero(t, filled)
		require.NotZero(t, named)
		require.NotZero(t, left)
		require.Less(t, filled, named, "the old place has the file before the StatefulSet names it")
		require.Less(t, named, left, "no server leaves before the StatefulSet names the file")
	})

	step("3 the setting while one server lacks the file", func(t *testing.T) {
		old := h.shared(t)
		h.deploy(t, "a", 1, fileA())
		h.compared(t, "a")
		before := h.servers(t, "flat", "a", "a")
		h.refused(h.args(dropped()), "dropSharedAuthConf", "1 of 3 servers do not have the StatefulSet's pod template of now")
		require.Equal(t, old, h.shared(t))
		require.Equal(t, before, h.settled(t, "flat", "a", "a"), "nothing changes")
	})

	step("4 the setting with the key of another file", func(t *testing.T) {
		old := h.shared(t)
		h.deploy(t, "a", 0, fileA())
		before := h.servers(t, "a", "a", "a")
		other := fileA()
		other.AccountLayout = string(natslayout.StepContainment)
		settings, err := gcp.ResolveClusteredNatsHub(h.args(other))
		require.NoError(t, err)
		digest, err := natslayout.DeclaredGraphDigestOf([]byte(settings.AuthConf))
		require.NoError(t, err)
		key := func(value string) {
			proofs, err := h.client.CoreV1().ConfigMaps(h.namespace).Get(t.Context(), natsproof.ProofsConfigMap, metav1.GetOptions{})
			require.NoError(t, err)
			require.NotEqual(t, value, proofs.Data[natsproof.LayoutKey])
			proofs.Data[natsproof.LayoutKey] = value
			_, err = h.client.CoreV1().ConfigMaps(h.namespace).Update(t.Context(), proofs, metav1.UpdateOptions{})
			require.NoError(t, err)
		}
		own, err := natslayout.DeclaredGraphDigestOf([]byte(h.files["a"].AuthConf))
		require.NoError(t, err)
		key(digest)
		h.refused(h.args(dropped()), "dropSharedAuthConf", "was with another file")
		require.Equal(t, old, h.shared(t))
		require.Equal(t, before, h.settled(t, "a", "a", "a"), "nothing changes")
		key(own)
		h.deploy(t, "a", 0, dropped())
		require.NotContains(t, h.shared(t), "auth.conf")
		require.Equal(t, before, h.servers(t, "a", "a", "a"))
	})
}
