package sandbox

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/cache"

	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/privacy"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func TestTheTaskLoginComesFromTheLocatedPod(t *testing.T) {
	t.Parallel()
	private := corev1.Volume{Name: "private-session-dsn", VolumeSource: corev1.VolumeSource{CSI: &corev1.CSIVolumeSource{Driver: "secrets-store-gke.csi.k8s.io", ReadOnly: new(true), VolumeAttributes: map[string]string{"secretProviderClass": "private-login"}}}}
	public := corev1.Volume{Name: providersVolume, VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: "providers", Items: []corev1.KeyToPath{{Key: "PUBLIC_SESSION_DSN", Path: ompsessions.DSNFileName}}}}}
	for _, tc := range []struct {
		name    string
		volume  corev1.Volume
		command []string
		cache   bool
		want    privacy.Login
	}{
		{name: "private", volume: private, want: privacy.LoginPrivate},
		{name: "postgres", volume: public, want: privacy.LoginPublic},
		{name: "cloudsql", command: []string{"legion", "launcher", "--session-instance", "instance", "--session-database", "sessions", "--session-user", "writer"}, want: privacy.LoginPublic},
		{name: "cache", cache: true, command: []string{"legion", "workspace-init", "cache"}, want: privacy.LoginNone},
		{name: "cacheWithUnknownSpec", cache: true, want: privacy.LoginUnknown},
		{name: "unknown", want: privacy.LoginUnknown},
		{name: "incompleteCloudSQL", command: []string{"legion", "launcher", "--session-instance", "instance"}, want: privacy.LoginUnknown},
		{name: "wrongCSIDriver", volume: corev1.Volume{Name: "private-session-dsn", VolumeSource: corev1.VolumeSource{CSI: &corev1.CSIVolumeSource{Driver: "other", ReadOnly: new(true), VolumeAttributes: map[string]string{"secretProviderClass": "private-login"}}}}, want: privacy.LoginUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: testNamespace, Name: "issue", UID: types.UID("current"), Labels: map[string]string{labelProject: testProject}}, Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: runtime.IssuePodContainer, Command: tc.command}}}}
			if tc.cache {
				pod.Labels[labelCache] = "cache"
				if len(tc.command) > 0 {
					pod.Spec.Containers[0].Name = cacheContainer
				}
			}
			if tc.volume.Name != "" {
				pod.Spec.Volumes = []corev1.Volume{tc.volume}
				pod.Spec.Containers[0].VolumeMounts = []corev1.VolumeMount{{Name: tc.volume.Name, MountPath: "/login", ReadOnly: true}}
			}
			pods := cache.NewSharedIndexInformer(&cache.ListWatch{}, &corev1.Pod{}, 0, nil)
			if err := pods.GetStore().Add(pod); err != nil {
				t.Fatal(err)
			}
			r := &Runtime{namespace: testNamespace, project: testProject, pods: pods}
			loc := runtime.SandboxLocator{Namespace: testNamespace, Name: "issue", PodUID: "current"}
			if got := r.PodSessionLogin(loc); got != tc.want {
				t.Fatalf("login = %q, want %q", got, tc.want)
			}
			loc.PodUID = "previous"
			if got := r.PodSessionLogin(loc); got != privacy.LoginUnknown {
				t.Fatalf("stale locator login = %q", got)
			}
			loc.PodUID, loc.Namespace = "current", "another"
			if got := r.PodSessionLogin(loc); got != privacy.LoginUnknown {
				t.Fatalf("another namespace login = %q", got)
			}
			loc.Namespace, loc.Name = testNamespace, "missing"
			if got := r.PodSessionLogin(loc); got != privacy.LoginUnknown {
				t.Fatalf("missing pod login = %q", got)
			}
		})
	}
}

func TestDeletingPodIsUnknownForTasksButKeepsItsSpecLogin(t *testing.T) {
	t.Parallel()
	opts := testOptions()
	opts.PrivateSessionDSNClass = "project-private-login"
	opts.Privacy = privacy.New(testProject, &placementStateReader{state: loginState(privacy.LoginPrivate)}, privacy.Options{PrivateLoginConfigured: true})
	opts.Privacy.Refresh(t.Context())
	r, err := configure(opts)
	if err != nil {
		t.Fatal(err)
	}
	l, err := r.prepare(workerSpec(t))
	if err != nil {
		t.Fatal(err)
	}
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: testNamespace, Name: l.name, UID: types.UID("terminating"),
			Labels: map[string]string{labelProject: testProject}, DeletionTimestamp: new(metav1.Now()),
		},
		Spec: r.podTemplate(l).Spec,
	}
	r.pods = cache.NewSharedIndexInformer(&cache.ListWatch{}, &corev1.Pod{}, 0, nil)
	if err := r.pods.GetStore().Add(pod); err != nil {
		t.Fatal(err)
	}
	loc := runtime.SandboxLocator{Namespace: testNamespace, Name: l.name, PodUID: "terminating"}
	if got := r.PodSessionLogin(loc); got != privacy.LoginUnknown {
		t.Fatalf("task login of deleting pod = %q", got)
	}
	if got := podSessionLogin(&pod.Spec); got != privacy.LoginPrivate {
		t.Fatalf("authoritative deleting spec login = %q", got)
	}
}
