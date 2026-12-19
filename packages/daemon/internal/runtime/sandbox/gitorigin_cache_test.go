package sandbox

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	corev1 "k8s.io/api/core/v1"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"

	"github.com/sjawhar/envoy/logtest"

	"github.com/sjawhar/legion/daemon/internal/repocache"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// originBase is a git base URL holding a `$`, which workspace.ParseGitBaseURL takes and the kubelet
// reads as the start of a reference, so a cache pod's template stores it doubled (kubeletLiteral)
// and the process is handed it as written. otherOriginBase is another deployment's base.
const (
	originBase      = "https://git.example.test/legion$mirror"
	otherOriginBase = "https://git.example.test:8443/other"
)

// originBundle and renewedOriginBundle are two CA bundles, which the runtime carries as bytes it
// does not read.
var (
	originBundle        = []byte("# the git origin's authority\n")
	renewedOriginBundle = []byte("# the git origin's authority, renewed\n")
)

// atGitOrigin is sharedAccount with the deployment's git origin at base, "" for GitHub, and its CA
// bundle ca, nil for none, as boot hands them to the runtime (Options.GitBaseURL and GitCA).
func atGitOrigin(base string, ca []byte) func(*Options) {
	return func(o *Options) {
		sharedAccount(o)
		o.GitBaseURL, o.GitCA = base, ca
	}
}

// cacheWrittenUnder is cacheRepo's cache as a runtime configured by written left it: its Sandbox
// Running with the pod template that configuration writes, and its Secret holding the tokens and
// that configuration's bundle (writeCacheSecret).
func cacheWrittenUnder(t *testing.T, written func(*Options)) []k8sruntime.Object {
	t.Helper()
	r := configuredRuntime(t, written)
	u := cacheObjectOf(t, r, cacheRepo, "uid-cache", modeRunning, "")
	s, err := decodeSandbox(u)
	if err != nil {
		t.Fatal(err)
	}
	secret := &corev1.Secret{
		ObjectMeta: r.cacheSecretMeta(s, cacheRepo),
		Type:       corev1.SecretTypeOpaque,
		Data:       r.withGitOriginCA(map[string][]byte{provisionTokenKey: []byte("ghs_provision_acme"), cacheTokenKey: []byte(strings.Repeat("0f", 32))}),
	}
	return []k8sruntime.Object{u, secret}
}

// cacheOriginOf is what a cache pod made from spec is told of the git origin: the base URL its
// cache container is handed (workspace.GitBaseURLVariable, as the kubelet expands it), "" for
// none; the file it is told holds the bundle (workspace.GitOriginCAFileVariable), "" for none; and
// the file at which its provisioning volume projects the bundle's key (gitOriginCAKey) in that
// container, "" where it projects none.
func cacheOriginOf(t *testing.T, spec corev1.PodSpec) (base, caFile, projected string) {
	t.Helper()
	cache := containerNamed(t, spec, cacheContainer)
	env := envOf(cache)
	base = kubeExpand(env[workspace.GitBaseURLVariable], env)
	caFile = kubeExpand(env[workspace.GitOriginCAFileVariable], env)
	mounted := ""
	for _, mount := range cache.VolumeMounts {
		if mount.Name == provisionVolume {
			mounted = mount.MountPath
		}
	}
	for _, v := range spec.Volumes {
		if v.Name != provisionVolume || v.Secret == nil {
			continue
		}
		for _, item := range v.Secret.Items {
			if item.Key == gitOriginCAKey {
				projected = mounted + "/" + item.Path
			}
		}
	}
	return base, caFile, projected
}

// requireCacheOrigin fails t unless a cache pod made from spec is told base and, where ca is a
// bundle, the one file its provisioning volume projects the bundle at; with no bundle it is told
// no file and projects none.
func requireCacheOrigin(t *testing.T, what string, spec corev1.PodSpec, base string, ca []byte) {
	t.Helper()
	got, caFile, projected := cacheOriginOf(t, spec)
	if got != base {
		t.Errorf("%s is told the git base URL %q, want %q", what, got, base)
	}
	switch {
	case len(ca) == 0 && (caFile != "" || projected != ""):
		t.Errorf("%s, with no bundle configured, is told the bundle is at %q and projects it at %q, want neither", what, caFile, projected)
	case len(ca) > 0 && (caFile == "" || caFile != projected):
		t.Errorf("%s is told the bundle is at %q and projects it at %q, want the one file", what, caFile, projected)
	}
}

// requireMountable fails t unless a pod made from spec can mount secret: its provisioning volume is
// optional, or every key it projects is one secret holds. The kubelet refuses to mount a Secret
// volume that projects a key its Secret lacks, so every pod the Sandbox controller makes from such
// a template stays in ContainerCreating.
func requireMountable(t *testing.T, what string, spec corev1.PodSpec, secret *corev1.Secret) {
	t.Helper()
	if secret == nil {
		t.Errorf("%s: the cache's Secret is not there", what)
		return
	}
	for _, v := range spec.Volumes {
		if v.Name != provisionVolume || v.Secret == nil {
			continue
		}
		if v.Secret.Optional != nil && *v.Secret.Optional {
			return
		}
		for _, item := range v.Secret.Items {
			if _, ok := secret.Data[item.Key]; !ok {
				t.Errorf("%s projects the key %s, which its Secret %s does not hold, so no pod of it mounts the Secret", what, item.Key, secret.Name)
			}
		}
		return
	}
	t.Errorf("%s holds no %s volume", what, provisionVolume)
}

// requireSecretBundle fails t unless secret holds ca under gitOriginCAKey, or no such key where ca
// is nil.
func requireSecretBundle(t *testing.T, what string, secret *corev1.Secret, ca []byte) {
	t.Helper()
	if secret == nil {
		t.Errorf("%s: the cache's Secret is not there", what)
		return
	}
	held, ok := secret.Data[gitOriginCAKey]
	switch {
	case len(ca) == 0 && ok:
		t.Errorf("%s the cache's Secret still holds a bundle (%q), want none", what, held)
	case len(ca) > 0 && !bytes.Equal(held, ca):
		t.Errorf("%s the cache's Secret holds the bundle %q, want %q", what, held, ca)
	}
}

// A cache pod follows the git origin as the configuration now names it, as it follows the cache's
// bucket (TestRepositoryCacheBucketAccountReconciliation): a Sandbox whose pod template was
// written for another base, or with a bundle where none is configured now, or without one where
// one is, is given a new pod whose container is told the base and the bundle's file, and whose
// Secret projection names the bundle's key exactly where a bundle is configured. The replacement
// keeps the Sandbox, by uid, and its volume claim template, and the next ensure writes nothing: a
// template compared as it stores the base, `$` doubled, is not made again at every ensure. A
// template written for the origin and the bundle the configuration names is left alone, and so is
// one whose bundle's bytes alone were renewed, which reach the pod through its Secret, as a token
// does. At every step the template projects no key its Secret lacks. A pod sending a tar keeps
// running until it sends none, its Secret still mountable while it waits, a token refresh
// included.
func TestACachePodFollowsTheGitOriginAndItsBundle(t *testing.T) {
	t.Parallel()
	name := CacheSandboxName(testProject, cacheRepo)
	gitHub := atGitOrigin("", nil)
	ensure := func(t *testing.T, g *rig) {
		t.Helper()
		if err := g.r.EnsureRepositoryCache(g.ctx, cacheRepo); err != nil {
			t.Fatalf("EnsureRepositoryCache: %v", err)
		}
	}
	// podWrites are the ensure's writes to the cache's Sandbox and pods.
	podWrites := func(g *rig) []string {
		var out []string
		for _, w := range g.writes() {
			if w.resource == "sandboxes" || w.resource == "pods" {
				out = append(out, w.String())
			}
		}
		return out
	}
	// replaced is whether the ensure suspended the cache's Sandbox and then set it Running with a
	// pod template, which is how a cache pod is made again.
	replaced := func(t *testing.T, g *rig) bool {
		t.Helper()
		var suspended, running bool
		for _, w := range g.writes() {
			if w.resource == "sandboxes" && w.verb == "patch" {
				suspended = suspended || modePatched(t, w.patch, modeSuspended)
				running = running || suspended && modePatched(t, w.patch, modeRunning) && templatePatch(t, w.patch) != nil
			}
		}
		return suspended && running
	}
	secret := func(g *rig) *corev1.Secret { return g.secret(cacheSecretName(name)) }

	for _, tc := range []struct {
		name string
		// written is the configuration the Sandbox's pod template and Secret were written under;
		// live is whether a pod of it runs, on the configured account and image, else its
		// controller acknowledges suspension but makes no pod.
		written func(*Options)
		live    bool
		// base and ca are the origin the ensure runs under, and replaced whether it makes the
		// pod again.
		base     string
		ca       []byte
		replaced bool
	}{
		{name: "the origin and bundle the template was written for are left alone", written: atGitOrigin(originBase, originBundle), live: true,
			base: originBase, ca: originBundle},
		{name: "a renewed bundle reaches the Secret and leaves the pod", written: atGitOrigin(originBase, originBundle), live: true,
			base: originBase, ca: renewedOriginBundle},
		{name: "an origin set on a cache made for GitHub makes the pod again", written: gitHub, live: true,
			base: originBase, replaced: true},
		{name: "an origin and its bundle set on a cache made for GitHub make the pod again", written: gitHub, live: true,
			base: originBase, ca: originBundle, replaced: true},
		{name: "a bundle added to the origin makes the pod again", written: atGitOrigin(originBase, nil), live: true,
			base: originBase, ca: originBundle, replaced: true},
		{name: "the bundle removed from the origin makes the pod again", written: atGitOrigin(originBase, originBundle), live: true,
			base: originBase, replaced: true},
		{name: "the origin and its bundle removed make the pod again for GitHub", written: atGitOrigin(originBase, originBundle), live: true,
			replaced: true},
		{name: "the origin removed makes the pod again for GitHub", written: atGitOrigin(originBase, nil), live: true,
			replaced: true},
		{name: "another origin makes the pod again", written: atGitOrigin(otherOriginBase, originBundle), live: true,
			base: originBase, ca: originBundle, replaced: true},
		{name: "an origin set before the pod is made rewrites its template", written: gitHub,
			base: originBase, ca: originBundle, replaced: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			objects := cacheWrittenUnder(t, tc.written)
			options := []rigOption{withOptions(atGitOrigin(tc.base, tc.ca))}
			if tc.live {
				live := cachePod(cacheRepo, "uid-pod-old", "uid-cache", testImage, corev1.PodRunning)
				live.Spec.ServiceAccountName = otherAccount
				objects = append(objects, live)
			} else {
				options = append(options, withHeld())
			}
			g := newRig(t, objects, options...)
			before := g.sandbox(name)
			g.clearActions()
			ensure(t, g)
			if !tc.replaced {
				if writes := podWrites(g); len(writes) > 0 {
					t.Fatalf("a cache whose template names the configured origin was written: %q", writes)
				}
				kept := g.sandbox(name).Spec.PodTemplate.Spec
				requireCacheOrigin(t, "the kept pod template", kept, tc.base, tc.ca)
				requireMountable(t, "the kept pod template", kept, secret(g))
				requireSecretBundle(t, "after the ensure", secret(g), tc.ca)
				return
			}
			if !replaced(t, g) {
				t.Fatalf("the ensure did not make the cache's pod again: writes %q", podWrites(g))
			}
			after := g.sandbox(name)
			if after == nil || after.UID != before.UID || !jsonEqual(t, after.Spec.VolumeClaimTemplates, before.Spec.VolumeClaimTemplates) {
				t.Fatalf("the cache Sandbox is %+v, want %s kept with its volume claim template %+v", after, before.UID, before.Spec.VolumeClaimTemplates)
			}
			requireCacheOrigin(t, "the replacement's pod template", after.Spec.PodTemplate.Spec, tc.base, tc.ca)
			requireMountable(t, "the replacement's pod template", after.Spec.PodTemplate.Spec, secret(g))
			if tc.live {
				g.eventually("the replacement pod", func() bool {
					pod := g.r.storedPod(name)
					return pod != nil && ownedBy(pod, before.UID) && pod.DeletionTimestamp == nil && pod.UID != "uid-pod-old"
				})
			}
			g.clearActions()
			ensure(t, g)
			if writes := podWrites(g); len(writes) > 0 {
				t.Errorf("the ensure after the replacement wrote %q, want nothing: the replacement names the configured origin", writes)
			}
			settled := g.sandbox(name).Spec.PodTemplate.Spec
			requireCacheOrigin(t, "the settled pod template", settled, tc.base, tc.ca)
			requireMountable(t, "the settled pod template", settled, secret(g))
			requireSecretBundle(t, "once settled", secret(g), tc.ca)
		})
	}

	t.Run("a pod sending a tar loses its bundle only once it sends none", func(t *testing.T) {
		var streams atomic.Int64
		streams.Store(1)
		served := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set(workspace.CacheRepositoryHeader, cacheRepo.String())
			n := int(streams.Load())
			_ = json.NewEncoder(w).Encode(repocache.Health{Ready: true, Repo: cacheRepo.String(), Streams: &n})
		}))
		t.Cleanup(served.Close)
		live := cachePod(cacheRepo, "uid-pod-old", "uid-cache", testImage, corev1.PodRunning)
		live.Spec.ServiceAccountName, live.Status.PodIP = otherAccount, "10.0.0.5"
		logs := &logtest.Buffer{}
		g := newRig(t, append(cacheWrittenUnder(t, atGitOrigin(originBase, originBundle)), live), withLog(logs), withOptions(gitHub),
			withCacheDial((&podNetwork{routes: map[string]string{"10.0.0.5:8418": served.Listener.Addr().String()}}).dial))
		g.clearActions()
		ensure(t, g)
		if writes := podWrites(g); len(writes) > 0 {
			t.Errorf("removing the origin replaced a cache pod sending a tar: %q", writes)
		}
		if !strings.Contains(logs.String(), "repository cache pod is replaced once it serves no stream") {
			t.Errorf("the waiting replacement was not logged:\n%s", logs)
		}
		requireMountable(t, "the pod template of a pod sending a tar", g.sandbox(name).Spec.PodTemplate.Spec, secret(g))
		g.r.refreshCacheTokens(g.ctx)
		requireMountable(t, "after a token refresh, the pod template of a pod sending a tar", g.sandbox(name).Spec.PodTemplate.Spec, secret(g))

		streams.Store(0)
		g.clearActions()
		ensure(t, g)
		if !replaced(t, g) {
			t.Fatalf("a cache pod sending no tar was not made again for GitHub: writes %q", podWrites(g))
		}
		requireCacheOrigin(t, "the replacement's pod template", g.sandbox(name).Spec.PodTemplate.Spec, "", nil)
		requireMountable(t, "the replacement's pod template", g.sandbox(name).Spec.PodTemplate.Spec, secret(g))
		g.eventually("the replacement pod", func() bool {
			pod := g.r.storedPod(name)
			return pod != nil && pod.DeletionTimestamp == nil && pod.UID != "uid-pod-old"
		})
		g.clearActions()
		ensure(t, g)
		if writes := podWrites(g); len(writes) > 0 {
			t.Errorf("the ensure after the replacement wrote %q, want nothing", writes)
		}
		requireSecretBundle(t, "once settled", secret(g), nil)
	})
}
