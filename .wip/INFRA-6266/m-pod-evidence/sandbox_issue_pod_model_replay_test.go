package sandbox

//ci:reads tests/models/issue-pod/** TestIssuePodModelAgreesWithTheCode replays launch, hung-observation and content-drift paths

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/modelreplay"
	"github.com/sjawhar/legion/daemon/internal/claim"
	evidence "github.com/sjawhar/legion/daemon/internal/podmodelevidence"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"
)

func TestIssuePodModelAgreesWithTheCode(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		steps int
	}{
		{"before_hello", 2}, {"after_hello", 3}, {"binding_error", 2},
		{"silent_launcher", 6}, {"disconnected_launcher", 5}, {"content_drift", 2}, {"no_digest", 3},
		{"orphan_dirty", 2}, {"orphan_clean", 1},
	} {
		t.Run(tc.name, func(t *testing.T) { replaySandboxPod(t, tc.name, tc.steps) })
	}
}

func replaySandboxPod(t *testing.T, name string, steps int) {
	var g *rig
	var spec runtime.SpawnSpec
	var first runtime.Locator
	var remade string
	var fail atomic.Bool
	evidence.Replay(t, name, steps, func(state modelreplay.State, event string, want modelreplay.Record) error {
		if state.Index == 0 {
			if name == "disconnected_launcher" {
				g = newRig(t, []k8sruntime.Object{runningSandbox(t, rootToken, claim.RoleArchitect), runningPod(rootToken, "uid-pod-root", claim.RoleArchitect)})
				first = sandboxLocator(rootToken, "uid-pod-root")
			} else if name == "orphan_dirty" || name == "orphan_clean" {
				g = newRig(t, nil, withWorkspaceRead(shimwire.WorkspaceWorkResult{OK: true, Head: "model-head", Changed: name == "orphan_dirty"}))
				spec = workerSpec(t)
				first = g.spawn(spec)
				g.store.retire(spec.Claim)
				g.store.close(testTree)
			} else if name == "content_drift" || name == "no_digest" {
				cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "model-content", Namespace: testNamespace}, Data: map[string]string{"key": "old-private-content"}}
				secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "model-content-secret", Namespace: testNamespace}, Data: map[string][]byte{"key": []byte("old-secret-content")}}
				g = newRig(t, []k8sruntime.Object{cm, secret}, withOptions(func(o *Options) {
					o.Pod.Volumes = append(o.Pod.Volumes,
						corev1.Volume{Name: "model-content", VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{LocalObjectReference: corev1.LocalObjectReference{Name: cm.Name}}}},
						corev1.Volume{Name: "model-secret", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: secret.Name}}})
					o.Pod.VolumeMounts = append(o.Pod.VolumeMounts,
						corev1.VolumeMount{Name: "model-content", MountPath: "/etc/model/config", SubPath: "key", ReadOnly: true},
						corev1.VolumeMount{Name: "model-secret", MountPath: "/etc/model/secret", SubPath: "key", ReadOnly: true})
				}))
				spec = workerSpec(t)
				first = g.spawn(spec)
			} else {
				g = newRig(t, nil)
				spec = workerSpec(t)
				first = g.spawn(spec)
			}
			g.kube.PrependReactor("get", "secrets", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
				if a.(k8stesting.GetAction).GetName() == roleSecretName(first.Sandbox.Name, claim.RoleReviewer) && fail.CompareAndSwap(true, false) {
					return true, nil, fmt.Errorf("model binding read: %w", context.DeadlineExceeded)
				}
				return false, nil, nil
			})
		}
		switch event {
		case "init", "stutter":
		case "dirty-disk": // The real launcher's scripted disk reply was installed before it connected.
		case "orphan":
			if err := g.r.ReconcileOrphans(g.ctx, nil, 0); err != nil {
				return err
			}
			present := g.sandbox(first.Sandbox.Name) != nil
			if present != (evidence.Number(t, want, "replacements") == 0) {
				return evidence.Difference("orphan Sandbox present after its real sweep", present, evidence.Number(t, want, "replacements") == 0)
			}
		case "remake-pod":
			remade = g.recreatePod(first.Sandbox.Name, first.Sandbox.PodUID)
		case "hello-rebind":
			accept := g.r.LauncherResolver()
			for _, role := range []claim.Role{claim.RoleArchitect, claim.RoleReviewer} {
				if handler, _, why := accept(rigLauncherHello(g, first.Sandbox.Name, remade, role)); handler == nil {
					return fmt.Errorf("launcher hello refused: %s", why)
				}
			}
			redial(t, g, spec.Claim, 0, false)
		case "binding-error":
			fail.Store(true)
		case "launch":
			if name == "binding_error" {
				err := failedLaunch(t, g, spec)
				if err == nil || !strings.Contains(err.Error(), "read its pod's launcher bindings") {
					return evidence.Difference("binding read error", err, "failed launch, unchanged pod")
				}
				if p := g.pod(first.Sandbox.Name); p == nil || string(p.UID) != first.Sandbox.PodUID {
					return fmt.Errorf("binding read failure replaced the real pod")
				}
			} else {
				got := g.resumeNext(first, &spec)
				if want["lastLaunch"] == "keep" && got.Sandbox.PodUID != remade {
					return evidence.Difference("launch pod UID", got.Sandbox.PodUID, remade)
				}
			}
		case "almost-five-minutes":
			g.advance(299 * time.Second)
		case "tick":
			g.advance(time.Second)
		case "five-minutes":
			g.advance(5 * time.Minute)
		case "disconnect": // This case starts with an unconnected recorded pod, as readoption does.
		case "detect-hang":
			got, err := g.r.Probe(g.ctx, first)
			if err != nil {
				return err
			}
			hung := evidence.Record(t, want, "hang")["detected"] == true
			if hung && got.Kind != runtime.Gone {
				return evidence.Difference("hung pod process observation", got.Kind, runtime.Gone)
			}
			if !hung && got.Kind == runtime.Gone {
				return fmt.Errorf("the production probe declared the pod gone before five minutes")
			}
		case "diagnose", "replace-hung":
			return fmt.Errorf("interface gap: baseline Sandbox has no hung diagnostic/delete entry point; no behavior verdict for %s", event)
		case "no-digest":
			g.editPod(first.Sandbox.Name, "the model pod has no recorded content digests", func(p *corev1.Pod) { p.Annotations = nil })
		case "change-key":
			cm, err := g.kube.CoreV1().ConfigMaps(testNamespace).Get(g.ctx, "model-content", metav1.GetOptions{})
			if err != nil {
				return err
			}
			cm.Data["key"] = "new-private-content"
			if _, err = g.kube.CoreV1().ConfigMaps(testNamespace).Update(g.ctx, cm, metav1.UpdateOptions{}); err != nil {
				return err
			}
			secret, err := g.kube.CoreV1().Secrets(testNamespace).Get(g.ctx, "model-content-secret", metav1.GetOptions{})
			if err != nil {
				return err
			}
			secret.Data["key"] = []byte("new-secret-content")
			if _, err = g.kube.CoreV1().Secrets(testNamespace).Update(g.ctx, secret, metav1.UpdateOptions{}); err != nil {
				return err
			}
		case "drift-sweep":
			got, err := g.r.PodDrift(g.ctx, runtime.Known{Claim: first.Claim, Locator: &first})
			if err != nil {
				return err
			}
			expected := evidence.Record(t, want, "keys")["annotation"] == true
			config, secret := false, false
			for _, reason := range got {
				if strings.Contains(reason.Text, "new-private-content") || strings.Contains(reason.Text, "new-secret-content") {
					return fmt.Errorf("content drift disclosed mounted content: %s", reason.Text)
				}
				if strings.Contains(reason.Text, "model-content") && !strings.Contains(reason.Text, "model-content-secret") && strings.Contains(reason.Text, "key") {
					config = true
				}
				if strings.Contains(reason.Text, "model-content-secret") && strings.Contains(reason.Text, "key") {
					secret = true
				}
				if (strings.Contains(reason.Text, "model-content") || strings.Contains(reason.Text, "model-content-secret")) && !reason.Kind.Drains() {
					return fmt.Errorf("mounted key drift breaks instead of draining: %+v", reason)
				}
			}
			if config != expected || secret != expected {
				return evidence.Difference("changed ConfigMap and Secret key drift", []bool{config, secret}, []bool{expected, expected})
			}
		default:
			return fmt.Errorf("interface gap: Sandbox input %q", event)
		}
		return nil
	})
}
