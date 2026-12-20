package sandbox

import (
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"

	"github.com/sjawhar/legion/daemon/internal/repocache"
)

// gitCacheStoreOf is the address of acme's repository of spec on the git cache.
func gitCacheStoreOf(repo string) string {
	return "git+https://git-cache.git-cache.svc.cluster.local/" + repo
}

// newGitCacheCA is the PEM of a new CA, as the git cache's deploy writes into ca.crt.
func newGitCacheCA(t *testing.T) []byte {
	t.Helper()
	ca, err := repocache.NewCA(time.Now(), "git-cache")
	if err != nil {
		t.Fatal(err)
	}
	return ca.CA
}

// gitCacheClient is the git-cache-client ConfigMap of the rig's namespace holding data.
func gitCacheClient(data map[string]string) *corev1.ConfigMap {
	return &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: gitCacheClientConfigMap, Namespace: testNamespace}, Data: data}
}

// A pod whose cache is a git cache is provisioned from the git cache alone: its provisioning Secret
// holds the lease and ca.crt of the git-cache-client ConfigMap, under the key the repository
// cache's CA takes, and no bearer, and no repository cache is made for it. Where that ConfigMap is
// missing, holds no ca.crt, or holds no one PEM CA certificate there, the provision fails before
// it writes anything, which fails the launch, with an error that names the ConfigMap: the pod is
// never made, so it never runs trusting no CA or the system's.
func TestAGitCachePodIsProvisionedWithTheGitCachesCA(t *testing.T) {
	t.Parallel()
	ca := newGitCacheCA(t)
	for _, tc := range []struct {
		name      string
		configMap *corev1.ConfigMap
		refusal   string
	}{
		{"the ConfigMap holds the CA", gitCacheClient(map[string]string{gitCacheCAKey: string(ca)}), ""},
		{"no ConfigMap", nil, `configmaps "git-cache-client" not found`},
		{"no ca.crt", gitCacheClient(map[string]string{"tls.crt": string(ca)}), "the ConfigMap holds no such key"},
		{"no CA in ca.crt", gitCacheClient(map[string]string{gitCacheCAKey: "not a certificate"}), "is not one PEM certificate"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var objects []k8sruntime.Object
			if tc.configMap != nil {
				objects = append(objects, tc.configMap)
			}
			g := newRig(t, objects)
			spec := rootSpec(t)
			l := launchOf(t, g.r, spec)
			l.cacheURL = gitCacheStoreOf(spec.Repository.String())
			err := issuePod{}.provision(g.ctx, g.r, &l, &sandbox{ObjectMeta: metav1.ObjectMeta{Name: l.name, UID: "uid-sandbox-git-cache"}})
			if made := g.sandbox(CacheSandboxName(testProject, spec.Repository)); made != nil {
				t.Errorf("the provision made the repository cache %s for a pod on the git cache", made.Name)
			}
			secret := g.secret(secretName(l.name))
			if tc.refusal != "" {
				if err == nil || !strings.Contains(err.Error(), "ConfigMap "+gitCacheClientConfigMap) || !strings.Contains(err.Error(), tc.refusal) {
					t.Errorf("the provision = %v, want a refusal that names ConfigMap %s and says %q", err, gitCacheClientConfigMap, tc.refusal)
				}
				if secret != nil {
					t.Errorf("a refused provision wrote the provisioning Secret %s", secret.Name)
				}
				return
			}
			if err != nil {
				t.Fatalf("the provision: %v", err)
			}
			if secret == nil {
				t.Fatalf("the provision wrote no Secret %s", secretName(l.name))
			}
			if string(secret.Data[cacheCAKey]) != string(ca) || len(secret.Data[provisionTokenKey]) == 0 {
				t.Errorf("the provisioning Secret holds the CA %q and the token %q, want the ConfigMap's ca.crt and the lease", secret.Data[cacheCAKey], secret.Data[provisionTokenKey])
			}
			if _, held := secret.Data[cacheTokenKey]; held {
				t.Errorf("the provisioning Secret holds a repository cache bearer, %q", secret.Data[cacheTokenKey])
			}
		})
	}
}

// The refresh brings a git cache pod's CA to the git-cache-client ConfigMap's ca.crt on each tick,
// whatever its Secret held and whatever the repository cache of its repository holds, and so
// follows each change of that ConfigMap. A ConfigMap gone, or one whose ca.crt is no CA, leaves the
// CA the Secret holds: a refresh never empties it. The ConfigMap is read once a tick, for both of
// the git cache's pods.
func TestTheRefreshKeepsAGitCachePodsCAAtTheConfigMaps(t *testing.T) {
	t.Parallel()
	logs := &logBuffer{}
	g := newRig(t, nil, withLog(logs))
	pods := []string{spawnIssue(t, g, "LEGION-401"), spawnIssue(t, g, "LEGION-402")}
	repo, _ := fetchRepository(g.pod(pods[0]))
	store := gitCacheStoreOf(repo.String())
	onTheGitCache := func(p *corev1.Pod) bool {
		for _, c := range p.Spec.InitContainers {
			if c.Name == initContainer && slices.Contains(c.Env, corev1.EnvVar{Name: "LEGION_REPOSITORY_CACHE_URL", Value: store}) {
				return true
			}
		}
		return false
	}
	launched := newGitCacheCA(t)
	for _, name := range pods {
		g.update(g.pod(name), func(p *corev1.Pod) {
			for i, c := range p.Spec.InitContainers {
				for j, e := range c.Env {
					if c.Name == initContainer && e.Name == "LEGION_REPOSITORY_CACHE_URL" {
						p.Spec.InitContainers[i].Env[j].Value = store
					}
				}
			}
		})
		editSecret(g, secretName(name), func(s *corev1.Secret) { s.Data[cacheCAKey] = launched })
	}
	g.eventually("the store to hold both pods on the git cache", func() bool {
		for _, name := range pods {
			if p := g.r.storedPod(name); p == nil || !onTheGitCache(p) {
				return false
			}
		}
		return true
	})
	k1 := g.secret(cacheSecretName(CacheSandboxName(testProject, repo)))
	if k1 == nil || len(k1.Data[cacheCAKey]) == 0 {
		t.Fatalf("the repository cache of %s holds no CA to tell from the git cache's", repo)
	}
	configMaps := g.kube.CoreV1().ConfigMaps(testNamespace)
	tick := func(what string, want []byte) {
		t.Helper()
		g.clearActions()
		refreshTick(g)
		for _, name := range pods {
			if got := g.secret(secretName(name)).Data[cacheCAKey]; string(got) != string(want) {
				t.Errorf("%s: %s's Secret holds the CA %.60q, want %.60q (the repository cache's is %.60q)", what, name, got, want, k1.Data[cacheCAKey])
			}
		}
		reads := 0
		for _, request := range g.requests() {
			if request.resource == "configmaps" {
				reads++
			}
		}
		if reads != 1 {
			t.Errorf("%s: the tick read the ConfigMap %d times, want once for both pods", what, reads)
		}
	}

	first := newGitCacheCA(t)
	if _, err := configMaps.Create(g.ctx, gitCacheClient(map[string]string{gitCacheCAKey: string(first)}), metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	tick("the ConfigMap made", first)
	if n := strings.Count(logs.String(), "sandbox runtime: git cache CA refreshed"); n != len(pods) {
		t.Errorf("the tick logged %d git cache CA refreshes, want one for each pod: %s", n, logs.String())
	}

	second := newGitCacheCA(t)
	if _, err := configMaps.Update(g.ctx, gitCacheClient(map[string]string{gitCacheCAKey: string(second)}), metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	tick("the ConfigMap's CA changed", second)

	if _, err := configMaps.Update(g.ctx, gitCacheClient(map[string]string{gitCacheCAKey: "not a certificate"}), metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	tick("the ConfigMap's ca.crt no CA", second)

	if err := configMaps.Delete(g.ctx, gitCacheClientConfigMap, metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	tick("the ConfigMap gone", second)
	if !strings.Contains(logs.String(), "sandbox runtime: git cache CA read failed") || !strings.Contains(logs.String(), gitCacheClientConfigMap) {
		t.Errorf("the ticks with no CA to read logged no failure naming %s: %s", gitCacheClientConfigMap, logs.String())
	}
}
