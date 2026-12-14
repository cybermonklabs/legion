package sandbox

import (
	"context"
	"errors"
	"sync"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	kubefake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/privacy"
)

func TestPlacementEmptyUsesAuthoritativeOldLoginEvidence(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                                                      string
		private                                                   bool
		login                                                     privacy.Login
		pod, sandbox, terminating, suspended, probe, cache, other bool
		want                                                      bool
	}{
		{name: "empty", want: true},
		{name: "publicPod", login: privacy.LoginPublic, pod: true},
		{name: "publicSandbox", login: privacy.LoginPublic, sandbox: true},
		{name: "terminatingPublicPod", login: privacy.LoginPublic, pod: true, terminating: true},
		{name: "terminatingPublicSandbox", login: privacy.LoginPublic, sandbox: true, terminating: true},
		{name: "suspendedPublicSandbox", login: privacy.LoginPublic, sandbox: true, suspended: true},
		{name: "publicProbe", login: privacy.LoginPublic, pod: true, sandbox: true, probe: true},
		{name: "privateDoesNotBlockClosing", login: privacy.LoginPrivate, pod: true, sandbox: true, want: true},
		{name: "publicDoesNotBlockReturn", private: true, login: privacy.LoginPublic, pod: true, sandbox: true, want: true},
		{name: "privatePodBlocksReturn", private: true, login: privacy.LoginPrivate, pod: true},
		{name: "terminatingPrivateBlocksReturn", private: true, login: privacy.LoginPrivate, pod: true, terminating: true},
		{name: "suspendedPrivateBlocksReturn", private: true, login: privacy.LoginPrivate, sandbox: true, suspended: true},
		{name: "unknownPod", pod: true},
		{name: "unknownSandbox", sandbox: true},
		{name: "unknownBlocksReturn", private: true, pod: true, sandbox: true},
		{name: "cacheHasNoLogin", cache: true, pod: true, sandbox: true, want: true},
		{name: "anotherProject", login: privacy.LoginPublic, pod: true, sandbox: true, other: true, want: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			opts := testOptions()
			opts.PrivateSessionDSNClass = "project-private-login"
			opts.PlacementLock = &sync.RWMutex{}
			opts.Privacy = privacy.New(testProject, &placementStateReader{state: loginState(row.login)}, privacy.Options{PrivateLoginConfigured: true})
			opts.Privacy.Refresh(t.Context())
			r, err := configure(opts)
			if err != nil {
				t.Fatal(err)
			}
			l, err := r.prepare(workerSpec(t))
			if err != nil {
				t.Fatal(err)
			}
			s := r.sandboxManifest(l)
			if row.cache {
				s = r.cacheManifest(workerSpec(t).Repository)
			}
			if row.login == privacy.LoginUnknown && !row.cache {
				s.Spec.PodTemplate.Spec = corev1.PodSpec{}
			}
			if row.suspended {
				s.Spec.OperatingMode = modeSuspended
			}
			if row.probe {
				s.Labels[labelProbe] = "image"
			}
			if row.other {
				s.Labels[labelProject] = "other"
			}
			if row.terminating {
				s.DeletionTimestamp = new(metav1.Now())
			}
			var objects []*unstructured.Unstructured
			if row.sandbox {
				u, err := encodeSandbox(s)
				if err != nil {
					t.Fatal(err)
				}
				objects = append(objects, u)
			}
			r.dyn = newDynamic(t, objects...)
			kube := kubefake.NewClientset()
			r.kube = kube
			if row.pod {
				pod := &corev1.Pod{ObjectMeta: s.ObjectMeta, Spec: s.Spec.PodTemplate.Spec}
				if _, err := kube.CoreV1().Pods(testNamespace).Create(context.Background(), pod, metav1.CreateOptions{}); err != nil {
					t.Fatal(err)
				}
			}
			confirmed := false
			empty, err := r.PlacementEmpty(context.Background(), row.private, func(context.Context) error { confirmed = true; return nil })
			if err != nil || empty != row.want || confirmed != row.want {
				t.Fatalf("PlacementEmpty = %t, %v; confirmed=%t, want %t", empty, err, confirmed, row.want)
			}
		})
	}
}

func TestPlacementEmptyNeverConfirmsAnUnreadAPIList(t *testing.T) {
	t.Parallel()
	r, err := configure(testOptions())
	if err != nil {
		t.Fatal(err)
	}
	r.dyn = newDynamic(t)
	kube := kubefake.NewClientset()
	r.kube = kube
	kube.PrependReactor("list", "pods", func(k8stesting.Action) (bool, k8sruntime.Object, error) { return true, nil, errors.New("unavailable") })
	empty, err := r.PlacementEmpty(context.Background(), false, func(context.Context) error { t.Fatal("confirmed an unread list"); return nil })
	if err == nil || empty {
		t.Fatalf("PlacementEmpty = %t, %v", empty, err)
	}
}

func TestAKeptPodOpensNoLoginDrift(t *testing.T) {
	t.Parallel()
	for _, store := range []ompsessions.Store{postgresStore, cloudSQLWriterStore} {
		for _, login := range []privacy.Login{privacy.LoginPublic, privacy.LoginPrivate} {
			opts := testOptions()
			opts.SessionStore = store
			opts.PrivateSessionDSNClass = "project-private-login"
			reader := &placementStateReader{state: loginState(login)}
			opts.Privacy = privacy.New(testProject, reader, privacy.Options{PrivateLoginConfigured: true})
			opts.Privacy.Refresh(t.Context())
			r, err := configure(opts)
			if err != nil {
				t.Fatal(err)
			}
			l, err := r.prepare(workerSpec(t))
			if err != nil {
				t.Fatal(err)
			}
			pod := &corev1.Pod{Spec: r.podTemplate(l).Spec}
			state := dispatch.Privacy{State: dispatch.PrivacyClosing}
			if login == privacy.LoginPrivate {
				state.State = dispatch.PrivacyPublic
			}
			reader.mu.Lock()
			reader.state = state
			reader.mu.Unlock()
			r.privacy.Refresh(t.Context())
			if moved, drift := r.movedSessionStore(pod); drift {
				t.Fatalf("kept %v pod in %s has address drift: %+v", login, state.State, moved)
			}
		}
	}
}
