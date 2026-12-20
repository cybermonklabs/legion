package sandbox

import (
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
)

// testVirtualGitCache is testVirtual reading the git cache (store: git-cache).
func testVirtualGitCache() *Virtual {
	v := testVirtual()
	v.GitCache = true
	return v
}

// storeLaunches are the root's launch on each store a virtual pod reads, as prepare chooses it
// from the virtual block: the repository cache's (testVirtual) and the git cache's
// (testVirtualGitCache), each from its own runtime.
func storeLaunches(t *testing.T) (k1, git launch, k1Runtime, gitRuntime *Runtime) {
	t.Helper()
	k1Runtime, gitRuntime = sandboxRuntime(t, virtualSandbox(testVirtual())), sandboxRuntime(t, virtualSandbox(testVirtualGitCache()))
	return launchOf(t, k1Runtime, rootSpec(t)), launchOf(t, gitRuntime, rootSpec(t)), k1Runtime, gitRuntime
}

// The vws sidecar hands vwsd the token file of the store it reads, which vwsd tells apart by the
// store's address alone (lattice's cmd/vwsd, openStore): the git cache's git+https store, which
// takes the pod's GitHub lease, LEGION_PROVISION_TOKEN, as HTTP Basic, or the repository cache,
// which takes its own bearer, LEGION_REPOSITORY_CACHE_TOKEN. Each store is the one prepare chooses
// from the virtual block: the git cache's pod is the golden root-microvm-virtual-git.json and the
// repository cache's is root-microvm-virtual.json (TestVirtualPodShape). Neither pod names the
// other store's token anywhere in vwsd's command line, and each names a file its provisioning
// volume projects. workspace-init, which reads the same address by the same rule, is told the
// bearer's file (LEGION_REPOSITORY_CACHE_TOKEN_FILE) by the repository cache's pod alone.
func TestVwsTokenFileFollowsTheStore(t *testing.T) {
	t.Parallel()
	const (
		lease  = "LEGION_PROVISION_TOKEN"
		bearer = "LEGION_REPOSITORY_CACHE_TOKEN"
	)
	k1, git, k1Runtime, gitRuntime := storeLaunches(t)
	checkGolden(t, "root-microvm-virtual-git", launchManifest(t, gitRuntime, git))

	for _, tc := range []struct {
		r           *Runtime
		l           launch
		want, never string
	}{
		{k1Runtime, k1, bearer, lease},
		{gitRuntime, git, lease, bearer},
	} {
		pod := tc.r.podTemplate(tc.l).Spec
		tc := struct{ store, want, never string }{tc.l.cacheURL, tc.want, tc.never}
		if len(pod.InitContainers) == 0 || pod.InitContainers[0].Name != "vws" {
			t.Fatalf("store %s: the init containers are %v, want vws first", tc.store, containerNames(pod.InitContainers))
		}
		command := pod.InitContainers[0].Command
		if i := slices.Index(command, "--cache-token-file"); i < 0 || i+1 >= len(command) || command[i+1] != ProvisionDir+"/"+tc.want {
			t.Errorf("store %s: vws runs %q, want --cache-token-file %s/%s", tc.store, command, ProvisionDir, tc.want)
		}
		if slices.ContainsFunc(command, func(arg string) bool { return strings.Contains(arg, tc.never) }) {
			t.Errorf("store %s: vws runs %q, which names %s, the other store's token", tc.store, command, tc.never)
		}
		projected := false
		for _, volume := range pod.Volumes {
			if volume.Name == provisionVolume && volume.Secret != nil {
				projected = slices.Contains(volume.Secret.Items, corev1.KeyToPath{Key: tc.want, Path: tc.want})
			}
		}
		if !projected {
			t.Errorf("store %s: the pod's %s volume does not project %s at its name, so vws's token file would not exist", tc.store, provisionVolume, tc.want)
		}
		var told bool
		for _, container := range pod.InitContainers {
			if container.Name == initContainer {
				told = slices.ContainsFunc(container.Env, func(e corev1.EnvVar) bool { return e.Name == "LEGION_REPOSITORY_CACHE_TOKEN_FILE" })
			}
		}
		if told != (tc.want == bearer) {
			t.Errorf("store %s: workspace-init is told LEGION_REPOSITORY_CACHE_TOKEN_FILE: %v, want it told where the store is the repository cache alone", tc.store, told)
		}
	}
}

// The vws sidecar and workspace-init trust the CA file of the provisioning Secret for either store,
// which holds the CA of the cache the pod reads (issuePod.provision), so a git cache's pod differs
// from the repository cache's in no mount: its vws sidecar's mounts are the repository cache pod's
// exactly, the shared vws volume and the provisioning Secret, and no pod mounts a ConfigMap. Its
// provisioning volume projects the token and the CA and no repository cache bearer, which its
// Secret does not hold; the repository cache's pod projects all three, as before
// (root-microvm-virtual.json).
func TestTheCacheCAIsTheProvisioningSecretsForEitherStore(t *testing.T) {
	t.Parallel()
	k1, git, k1Runtime, gitRuntime := storeLaunches(t)
	vwsMounts := func(pod corev1.PodSpec) []corev1.VolumeMount {
		for _, container := range pod.InitContainers {
			if container.Name == vwsContainer {
				return container.VolumeMounts
			}
		}
		return nil
	}
	want := vwsMounts(k1Runtime.podTemplate(k1).Spec)
	if len(want) != 2 {
		t.Fatalf("the repository cache pod's vws mounts are %v, want two", want)
	}
	ca := ProvisionDir + "/" + cacheCAKey
	for _, tc := range []struct {
		r   *Runtime
		l   launch
		git bool
	}{
		{k1Runtime, k1, false},
		{gitRuntime, git, true},
	} {
		tc := struct {
			store string
			git   bool
			pod   corev1.PodSpec
		}{tc.l.cacheURL, tc.git, tc.r.podTemplate(tc.l).Spec}
		pod := tc.pod
		var sidecarCA, initCA string
		for _, container := range pod.InitContainers {
			if i := slices.Index(container.Command, "--cache-ca-file"); container.Name == vwsContainer && i >= 0 && i+1 < len(container.Command) {
				sidecarCA = container.Command[i+1]
			}
			for _, e := range container.Env {
				if container.Name == initContainer && e.Name == "LEGION_REPOSITORY_CACHE_CA_FILE" {
					initCA = e.Value
				}
			}
		}
		if sidecarCA != ca || initCA != ca {
			t.Errorf("store %s: vws trusts %q and workspace-init %q, want %s", tc.store, sidecarCA, initCA, ca)
		}
		if got := vwsMounts(pod); !reflect.DeepEqual(got, want) {
			t.Errorf("store %s: vws mounts %v, want the repository cache pod's %v", tc.store, got, want)
		}
		var items []corev1.KeyToPath
		for _, volume := range pod.Volumes {
			if volume.ConfigMap != nil {
				t.Errorf("store %s: the pod mounts the ConfigMap %s as %s", tc.store, volume.ConfigMap.Name, volume.Name)
			}
			if volume.Name == provisionVolume && volume.Secret != nil {
				items = volume.Secret.Items
			}
		}
		bearer := slices.Contains(items, corev1.KeyToPath{Key: cacheTokenKey, Path: cacheTokenKey})
		if !slices.Contains(items, corev1.KeyToPath{Key: cacheCAKey, Path: cacheCAKey}) || bearer == tc.git {
			t.Errorf("store %s: the provisioning volume projects %v, want the CA, and the bearer for the repository cache alone", tc.store, items)
		}
	}
}

// prepare takes an issue pod's store from its virtual block: the git cache's store for the pod's
// repository (GitCacheStore) where the block reads the git cache, and the repository's
// repository cache everywhere else, an issue the block does not name among them; the
// controller's pod reads no cache.
func TestPrepareTakesTheStoreTheVirtualBlockChooses(t *testing.T) {
	t.Parallel()
	k1, git, _, gitRuntime := storeLaunches(t)
	repo := rootSpec(t).Repository
	if want := GitCacheStore(repo); git.cacheURL != want {
		t.Errorf("the git cache pod's store is %q, want GitCacheStore's %q", git.cacheURL, want)
	}
	if want := gitRuntime.cacheURL(CacheSandboxName(gitRuntime.project, repo)); k1.cacheURL != want {
		t.Errorf("the repository cache pod's store is %q, want the repository cache's %q", k1.cacheURL, want)
	}
	token, err := claim.NewToken(testProject, "LEGION-301", claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	other := launchOf(t, gitRuntime, testSpec(t, token, claim.RoleArchitect, "LEGION-301"))
	if want := gitRuntime.cacheURL(CacheSandboxName(gitRuntime.project, other.spec.Repository)); other.virtual != nil || other.cacheURL != want {
		t.Errorf("an issue the block names no virtual workspace for reads %q (virtual %v), want the repository cache's %q", other.cacheURL, other.virtual, want)
	}
	if controller := launchOf(t, gitRuntime, controllerSpec(t)); controller.cacheURL != "" {
		t.Errorf("the controller's pod reads the cache %q, want none", controller.cacheURL)
	}
}

// A launch's store is one of the two forms the cluster admits a virtual pod with: the repository
// cache's https://HOST[:PORT], as its admission's own expression takes it (repositoryCacheStore),
// or exactly GitCacheStore of the pod's repository. Every other form, each made from those two,
// is refused, naming both: of the git cache's form, the https form, .git, a trailing "/", a port,
// another host, another repository and another case; of the repository cache's, a path, a
// trailing "/", user information, and the seven the policy's expression refuses, which the
// daemon's own address (r.cacheURL, built from Kubernetes DNS names) is never one of. No row
// writes a URL of its own.
func TestTheStoreIsOneOfTheTwoFormsTheClusterAdmits(t *testing.T) {
	t.Parallel()
	k1, git, _, _ := storeLaunches(t)
	repo := rootSpec(t).Repository
	store := GitCacheStore(repo)
	parsed, err := url.Parse(store)
	if err != nil {
		t.Fatal(err)
	}
	host := parsed.Host
	for _, tc := range []struct {
		name, store string
		admitted    bool
	}{
		{"the repository cache's address", k1.cacheURL, true},
		{"the git cache's store, from prepare", git.cacheURL, true},
		{"the https form of the git cache's store", strings.TrimPrefix(store, "git+"), false},
		{"the git cache's store with .git", store + ".git", false},
		{"the git cache's store with a trailing /", store + "/", false},
		{"the git cache's store with a port", strings.Replace(store, host, host+":443", 1), false},
		{"the git cache's store on another host", strings.Replace(store, host, "git-cache.example.com", 1), false},
		{"the git cache's store of another repository", GitCacheStore(ghrepo.MustParse(repo.Owner() + "/other")), false},
		{"the git cache's store in another case", GitCacheStore(ghrepo.MustParse(strings.ToUpper(repo.String()))), false},
		{"the repository cache's address with a path", k1.cacheURL + "/" + repo.String(), false},
		{"the repository cache's address with a trailing /", k1.cacheURL + "/", false},
		{"the repository cache's address with user information", strings.Replace(k1.cacheURL, "https://", "https://user:secret@", 1), false},
		{"the repository cache's address in upper case", strings.ToUpper(k1.cacheURL), false},
		{"the repository cache's address with an upper-case host", strings.Replace(k1.cacheURL, "legion-cache", "LEGION-cache", 1), false},
		{"the repository cache's address with an underscore", strings.Replace(k1.cacheURL, "legion-cache", "legion_cache", 1), false},
		{"the repository cache's address as an IPv6 literal", "https://[::1]:8418", false},
		{"the repository cache's address with an empty port", strings.TrimSuffix(k1.cacheURL, ":"+k1.cacheURL[strings.LastIndex(k1.cacheURL, ":")+1:]) + ":", false},
		{"the repository cache's address with a leading dash", strings.Replace(k1.cacheURL, "https://", "https://-", 1), false},
		{"the repository cache's address with a trailing dot in its host", strings.Replace(k1.cacheURL, ":"+k1.cacheURL[strings.LastIndex(k1.cacheURL, ":")+1:], ".:"+k1.cacheURL[strings.LastIndex(k1.cacheURL, ":")+1:], 1), false},
	} {
		err := cacheStoreRefusal(tc.store, repo)
		switch {
		case !tc.admitted && (tc.store == k1.cacheURL || tc.store == git.cacheURL):
			t.Errorf("%s: the row is %q, an address the cluster admits: it made no form of its own", tc.name, tc.store)
		case tc.admitted && err != nil:
			t.Errorf("%s: %q is refused: %v", tc.name, tc.store, err)
		case !tc.admitted && (err == nil || !strings.Contains(err.Error(), "https://HOST[:PORT]") || !strings.Contains(err.Error(), store)):
			t.Errorf("%s: %q gives %v, want a refusal naming https://HOST[:PORT] and %s", tc.name, tc.store, err, store)
		case !tc.admitted && strings.Contains(err.Error(), "secret"):
			t.Errorf("%s: the refusal %q quotes the user information", tc.name, err)
		}
	}
}
