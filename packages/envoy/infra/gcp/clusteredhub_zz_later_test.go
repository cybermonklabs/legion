//go:build hubkind

package gcp_test

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/sjawhar/envoy/infra/gcp"
	"github.com/sjawhar/envoy/infra/internal/natschart"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natslayout"
)

func TestZZTesterLaterRoll(t *testing.T) {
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
	fileB := func() *gcp.ClusteredNatsHubArgs {
		args := accountsHub("example.b")
		args.MaxFileStoreGb = pulumi.IntRef(5)
		return args
	}
	var old map[string]string
	var before [3]kindServer

	step("1 a held roll from A to B, each server killed and then its pod deleted, and 100 s later nothing has reloaded", func(t *testing.T) {
		h.deploy(t, "flat", 0, flat())
		h.servers(t, "flat", "flat", "flat")
		old = h.shared(t)
		h.deploy(t, "a", 0, fileA())
		all := h.settled(t, "a", "a", "a")
		h.deploy(t, "b", 2, fileB())
		h.servers(t, "a", "a", "b")
		held := h.settled(t, "a", "a", "b")
		require.Equal(t, all[:2], held[:2], "a held server neither restarts nor reloads")
		for i := range 3 {
			now := h.servers(t, "a", "a", "b")
			h.killContainer(t, i, now[i])
			h.replacePod(t, i, now[i])
		}
		before = h.servers(t, "a", "a", "b")
		require.Equal(t, before, h.settled(t, "a", "a", "b"), "no server reloads after its restart")
		require.Equal(t, old, h.shared(t))
	})

	step("2 the way back to A, looked at again after 100 s", func(t *testing.T) {
		h.deploy(t, "a", 0, fileA())
		h.servers(t, "a", "a", "a")
		after := h.settled(t, "a", "a", "a")
		require.Equal(t, before[:2], after[:2], "a server that never left A does not restart")
		require.NotEqual(t, before[2].Pod, after[2].Pod)
		before = after
	})

	step("3 the same where the object of A is gone, looked at again after 100 s", func(t *testing.T) {
		h.deploy(t, "b", 2, fileB())
		held := h.servers(t, "a", "a", "b")
		require.Equal(t, before[:2], held[:2])
		require.NoError(t, h.client.CoreV1().ConfigMaps(kindNamespace).Delete(t.Context(), h.files["a"].ConfigMap, metav1.DeleteOptions{}))
		h.deploy(t, "a", 0, fileA())
		h.servers(t, "a", "a", "a")
		after := h.settled(t, "a", "a", "a")
		require.Equal(t, before[:2], after[:2], "a server that never left A does not restart")
		before = after
	})

	step("4 after the setting emptied the old place, it has the file again before the first server restarts", func(t *testing.T) {
		digest, err := natslayout.DeclaredGraphDigestOf([]byte(h.files["a"].AuthConf))
		require.NoError(t, err)
		h.zzProof(t, digest)
		dropped := fileA()
		dropped.DropSharedAuthConf = true
		h.deploy(t, "a", 0, dropped)
		require.NotContains(t, h.shared(t), "auth.conf")
		now := h.servers(t, "a", "a", "a")
		require.Equal(t, before, now)
		ctx, stop := context.WithCancel(t.Context())
		var filled, moved time.Time
		var wait sync.WaitGroup
		wait.Add(1)
		go func() {
			defer wait.Done()
			for ctx.Err() == nil && (filled.IsZero() || moved.IsZero()) {
				gone := false
				for i := range now {
					pod, err := h.client.CoreV1().Pods(kindNamespace).Get(ctx, fmt.Sprintf("%s-%d", kindHubName, i), metav1.GetOptions{})
					gone = gone || (err == nil && (string(pod.UID) != now[i].Pod || pod.DeletionTimestamp != nil))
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
		h.servers(t, "flat", "flat", "flat")
		stop()
		wait.Wait()
		require.False(t, filled.IsZero() || moved.IsZero())
		t.Logf("OBS the old place had the file %s before the first server left", moved.Sub(filled).Round(10*time.Millisecond))
		require.Equal(t, old, h.shared(t))
	})
}
