package sandbox

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"io/fs"
	"log/slog"
	"math/big"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

func newCertificate(t *testing.T, ca bool) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	serial, err := rand.Int(rand.Reader, big.NewInt(1<<62))
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: serial, Subject: pkix.Name{CommonName: "git-cache"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		IsCA: ca, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func newGitCacheCA(t *testing.T) []byte {
	t.Helper()
	return newCertificate(t, true)
}

func gitCacheClient(data map[string]string) *corev1.ConfigMap {
	return &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: gitCacheClientConfigMap, Namespace: testNamespace}, Data: data}
}

func TestAVirtualPodIsProvisionedWithTheGitCachesCA(t *testing.T) {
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
		{"two certificates in ca.crt", gitCacheClient(map[string]string{gitCacheCAKey: string(ca) + string(newGitCacheCA(t))}), "is not one PEM certificate"},
		{"a certificate that is no CA in ca.crt", gitCacheClient(map[string]string{gitCacheCAKey: string(newCertificate(t, false))}), "certificate is no CA"},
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
			l.virtual = testVirtual()
			err := issuePod{}.provision(g.ctx, g.r, &l, &sandbox{ObjectMeta: metav1.ObjectMeta{Name: l.name, UID: "uid-sandbox-git-cache"}})
			if made := g.sandbox(CacheSandboxName(testProject, spec.Repository)); made != nil {
				t.Errorf("the provision made the repository cache %s for a virtual pod", made.Name)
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
			if string(secret.Data[gitCacheCASecretKey]) != string(ca) || len(secret.Data[provisionTokenKey]) == 0 {
				t.Errorf("the provisioning Secret holds the CA %q and the token %q, want the ConfigMap's ca.crt and the lease", secret.Data[gitCacheCASecretKey], secret.Data[provisionTokenKey])
			}
			if _, held := secret.Data[cacheTokenKey]; held {
				t.Errorf("the provisioning Secret holds a repository cache bearer, %q", secret.Data[cacheTokenKey])
			}
		})
	}
}

func latticeClient(ca []byte) *corev1.ConfigMap {
	return &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "lattice-client", Namespace: testNamespace},
		Data: map[string]string{"ca.crt": string(ca)}}
}

func TestALatticeLaunchChecksItsCAAndMakesNoRepositoryCache(t *testing.T) {
	t.Parallel()
	ca := newCertificate(t, true)
	for _, tc := range []struct {
		name    string
		objects []k8sruntime.Object
		refusal string
	}{
		{"valid CA", []k8sruntime.Object{latticeClient(ca)}, ""},
		{"missing ConfigMap", nil, "not found"},
		{"missing key", []k8sruntime.Object{&corev1.ConfigMap{ObjectMeta: latticeClient(ca).ObjectMeta}}, "holds no such key"},
		{"malformed PEM", []k8sruntime.Object{latticeClient([]byte("not a certificate"))}, "is not one PEM certificate"},
		{"multiple certificates", []k8sruntime.Object{latticeClient(append(slices.Clone(ca), ca...))}, "is not one PEM certificate"},
		{"not a CA", []k8sruntime.Object{latticeClient(newCertificate(t, false))}, "certificate is no CA"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			spec := rootSpec(t)
			g := newRig(t, tc.objects, withOptions(func(opts *Options) { opts.Sandbox.Lattice = latticeFor(spec.Repository) }))
			g.launcher(spec.Claim)
			_, err := g.r.Spawn(g.ctx, spec)
			name := SandboxName(spec.Claim)
			if cache := g.sandbox(CacheSandboxName(testProject, spec.Repository)); cache != nil {
				t.Errorf("the launch made repository cache %s", cache.Name)
			}
			boot := g.secret(secretName(name))
			if tc.refusal != "" {
				if err == nil || !strings.Contains(err.Error(), "ConfigMap lattice-client") || !strings.Contains(err.Error(), tc.refusal) {
					t.Errorf("Spawn = %v, want a refusal naming ConfigMap lattice-client and saying %q", err, tc.refusal)
				}
				if boot != nil || g.pod(name) != nil {
					t.Error("the refused launch wrote a provisioning Secret or started a pod")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if boot == nil {
				t.Fatal("the launch wrote no provisioning Secret")
			}
			if string(boot.Data["LEGION_LATTICE_CA"]) != string(ca) || len(boot.Data["LEGION_PROVISION_TOKEN"]) == 0 {
				t.Error("the Secret did not receive the CA and the provisioning token")
			}
			if _, found := boot.Data[cacheTokenKey]; found {
				t.Error("the Secret carries a repository cache bearer")
			}
		})
	}
}

func withLatticeSystemTrust(repo ghrepo.Repository, bundlePath string) rigOption {
	return withOptions(func(opts *Options) {
		opts.Sandbox.Lattice = latticeFor(repo)
		opts.Sandbox.Lattice.UseSystemCA = true
		opts.Sandbox.Lattice.systemCAFile = bundlePath
	})
}

func checkNoCAConfigMapRead(t *testing.T, g *rig) {
	t.Helper()
	for _, action := range g.kube.Actions() {
		if action.Matches("get", "configmaps") {
			t.Errorf("system trust issued a ConfigMap read: %v", action)
		}
	}
}

func TestALatticeLaunchReadsTheSystemCABundle(t *testing.T) {
	t.Parallel()
	certs := append(newCertificate(t, true), newCertificate(t, true)...)
	for _, tc := range []struct {
		name             string
		refused, missing bool
		bundle           []byte
	}{
		{name: "PEM bundle", bundle: certs},
		{name: "unreadable bundle", refused: true, missing: true},
		{name: "empty bundle", refused: true, bundle: []byte{}},
		{name: "malformed bundle", refused: true, bundle: []byte("malformed")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "ca-certificates.crt")
			if tc.bundle != nil {
				if err := os.WriteFile(path, tc.bundle, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			spec := rootSpec(t)
			g := newRig(t, nil, withLatticeSystemTrust(spec.Repository, path))
			g.launcher(spec.Claim)
			_, err := g.r.Spawn(g.ctx, spec)
			name := SandboxName(spec.Claim)
			boot := g.secret(secretName(name))
			checkNoCAConfigMapRead(t, g)
			if tc.refused {
				if err == nil || !strings.Contains(err.Error(), path) {
					t.Errorf("Spawn = %v, want a refusal naming %s", err, path)
				}
				if tc.missing && !errors.Is(err, fs.ErrNotExist) {
					t.Errorf("Spawn = %v, want the missing bundle's cause", err)
				}
				if boot != nil || g.pod(name) != nil {
					t.Error("the refused launch wrote a provisioning Secret or started a pod")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if boot == nil || !slices.Equal(boot.Data["LEGION_LATTICE_CA"], tc.bundle) {
				t.Errorf("the launch did not copy the system bundle into the provisioning Secret")
			}
		})
	}
}

func TestTheRefreshCopiesTheChangedSystemCAForALiveLatticePod(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "ca-certificates.crt")
	first := newCertificate(t, true)
	if err := os.WriteFile(path, first, 0o600); err != nil {
		t.Fatal(err)
	}
	spec := rootSpec(t)
	g := newRig(t, []k8sruntime.Object{latticeClient(first)}, withLatticeSystemTrust(spec.Repository, path))
	g.spawn(spec)
	name := SandboxName(spec.Claim)
	g.eventually("the runtime to hold the pod", func() bool { return g.r.storedPod(name) != nil })

	updated := append(newCertificate(t, true), newCertificate(t, true)...)
	for _, contents := range [][]byte{updated, []byte{}} {
		if err := os.WriteFile(path, contents, 0o600); err != nil {
			t.Fatal(err)
		}
		g.r.refreshGitHubCredentials(g.ctx)
		boot := g.secret(secretName(name))
		if boot == nil || !slices.Equal(boot.Data["LEGION_LATTICE_CA"], updated) {
			t.Errorf("the live pod did not keep the updated system bundle after refreshing %d file bytes", len(contents))
		}
	}
	checkNoCAConfigMapRead(t, g)
}

func TestTheRefreshCopiesTheChangedCAForALiveLatticePod(t *testing.T) {
	t.Parallel()
	spec := rootSpec(t)
	g := newRig(t, []k8sruntime.Object{latticeClient(newCertificate(t, true))},
		withOptions(func(opts *Options) { opts.Sandbox.Lattice = latticeFor(spec.Repository) }))
	g.spawn(spec)
	name := SandboxName(spec.Claim)
	g.eventually("the runtime to hold the pod", func() bool { return g.r.storedPod(name) != nil })
	newCA := newCertificate(t, true)
	configMaps := g.kube.CoreV1().ConfigMaps(testNamespace)
	if _, err := configMaps.Update(g.ctx, latticeClient(newCA), metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	g.r.refreshGitHubCredentials(g.ctx)
	boot := g.secret(secretName(name))
	if boot == nil || string(boot.Data["LEGION_LATTICE_CA"]) != string(newCA) {
		t.Fatal("the live pod's provisioning Secret did not receive the changed CA")
	}
	if _, err := configMaps.Update(g.ctx, latticeClient([]byte("invalid")), metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	g.r.refreshGitHubCredentials(g.ctx)
	boot = g.secret(secretName(name))
	if boot == nil || string(boot.Data["LEGION_LATTICE_CA"]) != string(newCA) {
		t.Fatal("an invalid ConfigMap changed the CA in the live pod's provisioning Secret")
	}
}

func TestTheRefreshKeepsTheCAOfALiveLatticePodThatUsesAnotherServer(t *testing.T) {
	t.Parallel()
	const started, moved = "https://lattice.example:8443", "https://lattice-b.example:8443"
	for _, tc := range []struct {
		name   string
		server string
		system bool
		kept   bool
	}{
		{name: "another server with system trust", server: moved, system: true, kept: true},
		{name: "another server with a ConfigMap CA", server: moved, kept: true},
		{name: "the same server with system trust", server: started, system: true},
		{name: "the same server with a ConfigMap CA", server: started},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			spec := rootSpec(t)
			first, second := "first", "second"
			tokens := &leaseTokens{}
			tokens.lease.Store(&first)
			older, newer := newCertificate(t, true), newCertificate(t, true)
			g := newRig(t, []k8sruntime.Object{latticeClient(older)}, withOptions(func(opts *Options) {
				opts.Tokens = tokens
				opts.Sandbox.Lattice = latticeFor(spec.Repository)
			}))
			g.spawn(spec)
			name := SandboxName(spec.Claim)
			pod := g.pod(name)
			boot := g.secret(secretName(name))
			if pod == nil || envOf(pod.Spec.Containers[0])[latticeServerVariable] != started || boot == nil || !slices.Equal(boot.Data[latticeCASecretKey], older) {
				t.Fatalf("the fixture did not start a Lattice pod on %s with the first CA", started)
			}
			bundle := filepath.Join(t.TempDir(), "ca-certificates.crt")
			if err := os.WriteFile(bundle, newer, 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := g.kube.CoreV1().ConfigMaps(testNamespace).Update(g.ctx, latticeClient(newer), metav1.UpdateOptions{}); err != nil {
				t.Fatal(err)
			}
			logs := &logBuffer{}
			r := secondRuntime(t, g, func(opts *Options) {
				opts.Tokens = tokens
				opts.Log = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelInfo}))
				opts.Sandbox.Lattice = latticeFor(spec.Repository)
				opts.Sandbox.Lattice.Server = tc.server
				opts.Sandbox.Lattice.UseSystemCA = tc.system
				if tc.system {
					opts.Sandbox.Lattice.systemCAFile = bundle
				}
			})()
			g.eventually("the configured runtime to hold the pod", func() bool { return r.storedPod(name) != nil })
			tokens.lease.Store(&second)

			r.refreshGitHubCredentials(g.ctx)

			boot = g.secret(secretName(name))
			if boot == nil {
				t.Fatal("the refresh left the pod with no provisioning Secret")
			}
			want, wantName := newer, "the configured source's new CA"
			if tc.kept {
				want, wantName = older, "the CA it started with"
			}
			if !slices.Equal(boot.Data[latticeCASecretKey], want) {
				t.Errorf("the pod on %s, with the configuration on %s, holds another CA after the refresh, want %s", started, tc.server, wantName)
			}
			if got, wantToken := string(boot.Data[provisionTokenKey]), "ghs_second_"+spec.Repository.Owner(); got != wantToken {
				t.Errorf("the pod's provisioning token is %q after the refresh, want the new lease %q", got, wantToken)
			}
			kept := slices.ContainsFunc(strings.Split(logs.String(), "\n"), func(line string) bool {
				return strings.Contains(line, name) && strings.Contains(line, started) && strings.Contains(line, moved)
			})
			if kept != tc.kept {
				t.Errorf("a log line names the pod with both servers: %t, want %t: %s", kept, tc.kept, logs.String())
			}

			// The next pod starts on the configuration that the runtime holds now: its server and
			// the new CA of its trust source. Under system trust the ConfigMap is no source, so it
			// gets the first CA back: a next pod that read it would hold the live pod's first CA.
			if tc.system {
				if _, err := g.kube.CoreV1().ConfigMaps(testNamespace).Update(g.ctx, latticeClient(older), metav1.UpdateOptions{}); err != nil {
					t.Fatal(err)
				}
			}
			next := g.spawn(childSpec(t))
			nextPod, nextBoot := g.pod(next.Sandbox.Name), g.secret(secretName(next.Sandbox.Name))
			if nextPod == nil || nextBoot == nil {
				t.Fatalf("the next launch, of %s, started no pod or wrote no provisioning Secret", childToken)
			}
			if got := envOf(nextPod.Spec.Containers[0])[latticeServerVariable]; got != tc.server {
				t.Errorf("the next pod starts on %s, want the configured server %s", got, tc.server)
			}
			if !slices.Equal(nextBoot.Data[latticeCASecretKey], newer) {
				t.Errorf("the next pod, on %s, holds another CA than the configured source's new CA", tc.server)
			}
		})
	}
}

func TestAReplacementInLatticeModeDoesNotWaitForARepositoryCache(t *testing.T) {
	t.Parallel()
	spec := rootSpec(t)
	g := newRig(t, nil, withOptions(func(opts *Options) { opts.Sandbox.Lattice = latticeFor(spec.Repository) }))
	if err := g.r.IssueRepositoryCacheWait(spec.Issue, spec.Repository); err != nil {
		t.Errorf("a replacement lattice pod is waiting on a cache: %v", err)
	}
	if err := g.r.CheckIssueRepositoryCache(g.ctx, spec.Issue, spec.Repository); err != nil {
		t.Errorf("a replacement lattice pod checked for a cache: %v", err)
	}
}

func TestReplacementCacheChecksUseTheLatticeIssueSelection(t *testing.T) {
	t.Parallel()
	spec := rootSpec(t)
	sibling := childSpec(t)
	g := newRig(t, nil, withOptions(func(opts *Options) {
		opts.Sandbox.Lattice = latticeFor(spec.Repository)
		opts.Sandbox.Lattice.Issues = []string{spec.Issue}
	}))
	for _, check := range []func(string, ghrepo.Repository) error{
		g.r.IssueRepositoryCacheWait,
		func(issue string, repo ghrepo.Repository) error {
			return g.r.CheckIssueRepositoryCache(g.ctx, issue, repo)
		},
	} {
		if err := check(spec.Issue, spec.Repository); err != nil {
			t.Errorf("selected issue %s waits for an unused cache: %v", spec.Issue, err)
		}
		if err := check(sibling.Issue, spec.Repository); err == nil || !strings.Contains(err.Error(), spec.Repository.String()) {
			t.Errorf("checkout issue %s accepted a missing cache for %s: %v", sibling.Issue, spec.Repository, err)
		}
	}
}

func TestTheCacheSweepKeepsTheCacheForAPartlySelectedRepository(t *testing.T) {
	t.Parallel()
	spec := rootSpec(t)
	g := newRig(t, nil, withOptions(func(opts *Options) {
		opts.CacheRepositories = func() []ghrepo.Repository { return []ghrepo.Repository{spec.Repository} }
		opts.Sandbox.Lattice = latticeFor(spec.Repository)
		opts.Sandbox.Lattice.Issues = []string{spec.Issue}
	}))
	if err := g.r.EnsureRepositoryCache(g.ctx, spec.Repository); err != nil {
		t.Fatal(err)
	}
	cacheStored(g, spec.Repository)
	if err := g.r.SweepRepositoryCaches(g.ctx); err != nil {
		t.Fatal(err)
	}
	cache := g.sandbox(CacheSandboxName(testProject, spec.Repository))
	if cache == nil || cache.Annotations[annotationCacheUnusedAt] != "" {
		t.Errorf("the sweep did not retain the cache for future checkout issues of %s", spec.Repository)
	}
}

func TestTheCacheSweepUsesTheLivePodsWorkspaceMode(t *testing.T) {
	t.Parallel()
	spec := rootSpec(t)
	latticeOnly := ghrepo.MustParse("example/lattice-only")
	cached := func() []ghrepo.Repository { return []ghrepo.Repository{spec.Repository, latticeOnly} }
	g := newRig(t, nil, withOptions(func(opts *Options) { opts.CacheRepositories = cached }))
	loc := g.spawn(spec)
	cacheStored(g, spec.Repository)
	secondRuntime(t, g, func(opts *Options) {
		opts.CacheRepositories = cached
		opts.Sandbox.Lattice = latticeFor(latticeOnly)
		opts.Sandbox.Lattice.Repositories = append(opts.Sandbox.Lattice.Repositories, spec.Repository.String())
	})()
	if err := g.r.SweepRepositoryCaches(g.ctx); err != nil {
		t.Fatal(err)
	}
	if cache := g.sandbox(CacheSandboxName(testProject, latticeOnly)); cache != nil {
		t.Errorf("the sweep created a cache for the lattice-only repository %s", latticeOnly)
	}
	name := CacheSandboxName(testProject, spec.Repository)
	cache := g.sandbox(name)
	if cache == nil || cache.Annotations[annotationCacheUnusedAt] != "" {
		t.Errorf("the sweep did not retain the cache used by the live checkout pod %s", loc.Sandbox.Name)
	}
}

func TestALiveLatticePodKeepsItsWorkspaceWhenTheSettingIsRemoved(t *testing.T) {
	t.Parallel()
	spec := rootSpec(t)
	g := newRig(t, []k8sruntime.Object{latticeClient(newCertificate(t, true))},
		withOptions(func(opts *Options) { opts.Sandbox.Lattice = latticeFor(spec.Repository) }))
	loc := g.spawn(spec)
	pod := g.pod(loc.Sandbox.Name)
	if pod == nil || pod.Labels["legion.dev/workspace"] != "lattice" {
		t.Fatal("the fixture did not start a lattice pod")
	}
	secondRuntime(t, g, func(opts *Options) { opts.Sandbox.Lattice = nil })()
	g.launcher(spec.Claim)
	next := g.resumeNext(loc, &spec)
	if next.Sandbox.PodUID != loc.Sandbox.PodUID {
		t.Fatalf("the configuration change replaced pod %s with %s", loc.Sandbox.PodUID, next.Sandbox.PodUID)
	}
	pod = g.pod(next.Sandbox.Name)
	if pod.Labels["legion.dev/workspace"] != "lattice" || envOf(pod.Spec.Containers[0])["LEGION_LATTICE_SERVER"] != "https://lattice.example:8443" {
		t.Error("the kept roles container lost its lattice address")
	}
}

// The other direction of the test above: a live Git pod whose operator overlay mounts over the
// Lattice CA keeps its Git workspace through a role resume after its issue joins the Lattice
// selection, since a kept pod renders nothing. The Lattice pod that would replace it carries that
// CA mount, so its launch is refused before it writes anything.
func TestALiveGitPodKeepsItsWorkspaceWhenItsIssueJoinsLattice(t *testing.T) {
	t.Parallel()
	spec := rootSpec(t)
	overlay := func(opts *Options) {
		opts.Pod.Volumes = []corev1.Volume{{Name: "operator-ca", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: "operator-ca"}}}}
		opts.Pod.VolumeMounts = []corev1.VolumeMount{{Name: "operator-ca", MountPath: "/etc/lattice/ca.crt", SubPath: "ca.crt", ReadOnly: true}}
	}
	g := newRig(t, []k8sruntime.Object{latticeClient(newCertificate(t, true))}, withOptions(overlay))
	loc := g.spawn(spec)
	if pod := g.pod(loc.Sandbox.Name); pod == nil || pod.Labels["legion.dev/workspace"] == "lattice" {
		t.Fatal("the fixture did not start a Git pod")
	}
	secondRuntime(t, g, func(opts *Options) {
		overlay(opts)
		opts.Sandbox.Lattice = latticeFor(spec.Repository)
	})()
	g.launcher(spec.Claim)
	next := g.resumeNext(loc, &spec)
	if next.Sandbox.PodUID != loc.Sandbox.PodUID {
		t.Fatalf("the resume after the issue joined Lattice replaced pod %s with %s", loc.Sandbox.PodUID, next.Sandbox.PodUID)
	}
	pod := g.pod(next.Sandbox.Name)
	if pod.Labels["legion.dev/workspace"] == "lattice" || envOf(pod.Spec.Containers[0])["LEGION_LATTICE_SERVER"] != "" {
		t.Error("the kept roles container gained a Lattice workspace")
	}

	if err := g.r.ReplacePod(g.ctx, runtime.Known{Claim: spec.Claim, Locator: &next}, stillDue); err != nil {
		t.Fatalf("ReplacePod: %v", err)
	}
	g.clearActions()
	spec = nextGeneration(spec, spec.Generation+1)
	resumed := spec
	resumed.ResumeSessionFile = resumeSession
	if _, err := g.r.Resume(g.ctx, &next, resumed); err == nil || !strings.Contains(err.Error(), "Lattice") || !strings.Contains(err.Error(), "/etc/lattice") {
		t.Fatalf("the launch that replaces the Git pod with a Lattice pod = %v, want a refusal naming Lattice and /etc/lattice", err)
	}
	for _, w := range g.writes() {
		if w.resource == "sandboxes" || w.resource == "pods" || (w.resource == "secrets" && strings.HasPrefix(w.name, next.Sandbox.Name)) {
			t.Errorf("the refused Lattice launch wrote %s", w)
		}
	}
	if s := g.sandbox(next.Sandbox.Name); s == nil || s.mode() != modeSuspended {
		t.Errorf("after the refused launch the issue's Sandbox is %+v, want it still suspended", s)
	}
}

// A Claude Code role loads the Lattice save hook's plugin by the workspace mode of the pod it
// starts in. A live Lattice pod kept after the project removes its Lattice block keeps the hook,
// and a live Git pod kept after its issue joins the Lattice selection starts none.
func TestAKeptPodsWorkspaceModeDecidesTheLatticeSaveHook(t *testing.T) {
	t.Parallel()
	hook := filepath.Join(claudePluginDir, "legion", "lattice")
	for _, tc := range []struct {
		name        string
		first, then bool
	}{
		{name: "a Lattice pod kept after the Lattice block is removed", first: true},
		{name: "a Git pod kept after its issue joins the Lattice selection", then: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			spec := claudeWorkerSpec(t)
			selection := func(on bool) func(*Options) {
				return func(opts *Options) {
					opts.Sandbox.Lattice = nil
					if on {
						opts.Sandbox.Lattice = latticeFor(spec.Repository)
					}
				}
			}
			g := newRig(t, []k8sruntime.Object{latticeClient(newCertificate(t, true))}, withOptions(selection(tc.first)))
			loc := g.spawn(spec)
			if got := slices.Contains(lastStart(t, g, spec.Claim).Argv, hook); got != tc.first {
				t.Fatalf("the first start in the new pod loads the Lattice save hook %s: %t, want %t", hook, got, tc.first)
			}
			secondRuntime(t, g, selection(tc.then))()
			spec = nextGeneration(spec, spec.Generation+1)
			next := g.spawn(spec)
			if next.Sandbox.PodUID != loc.Sandbox.PodUID {
				t.Fatalf("the launch replaced pod %s with %s, so this case proves nothing", loc.Sandbox.PodUID, next.Sandbox.PodUID)
			}
			start := lastStart(t, g, spec.Claim)
			if start.Generation != spec.Generation {
				t.Fatalf("the last start is of generation %d, want %d", start.Generation, spec.Generation)
			}
			if got := slices.Contains(start.Argv, hook); got != tc.first {
				t.Errorf("the start in the kept pod loads the Lattice save hook %s: %t, want %t, by the kept pod's own workspace mode", hook, got, tc.first)
			}
		})
	}
}

func spawnOnGitCache(t *testing.T, g *rig, ca []byte, keys ...string) ([]string, ghrepo.Repository) {
	t.Helper()
	var pods []string
	for _, key := range keys {
		pods = append(pods, spawnIssue(t, g, key))
	}
	repo, _ := fetchRepository(g.pod(pods[0]))
	address := gitCacheRepository(testVirtualGitCache, repo)
	for _, name := range pods {
		g.update(g.pod(name), func(p *corev1.Pod) {
			for i, c := range p.Spec.InitContainers {
				for j, e := range c.Env {
					if c.Name == initContainer && e.Name == "LEGION_REPOSITORY_CACHE_URL" {
						p.Spec.InitContainers[i].Env[j] = corev1.EnvVar{Name: workspace.GitCacheURLVariable, Value: address}
					}
				}
			}
		})
		editSecret(g, secretName(name), func(s *corev1.Secret) { s.Data[gitCacheCASecretKey] = ca })
	}
	g.eventually("the store to hold the pods on the git cache", func() bool {
		for _, name := range pods {
			if p := g.r.storedPod(name); p == nil || gitCacheOf(p.Spec) != address {
				return false
			}
		}
		return true
	})
	return pods, repo
}

func TestTheRefreshKeepsAGitCachePodsCAAtTheConfigMaps(t *testing.T) {
	t.Parallel()
	logs := &logBuffer{}
	g := newRig(t, nil, withLog(logs))
	pods, _ := spawnOnGitCache(t, g, newGitCacheCA(t), "LEGION-401", "LEGION-402")
	configMaps := g.kube.CoreV1().ConfigMaps(testNamespace)
	tick := func(what string, want []byte, wantReads int) {
		t.Helper()
		g.clearActions()
		refreshTick(g)
		for _, name := range pods {
			if got := g.secret(secretName(name)).Data[gitCacheCASecretKey]; string(got) != string(want) {
				t.Errorf("%s: %s's Secret holds the CA %.60q, want %.60q", what, name, got, want)
			}
		}
		reads := 0
		for _, request := range g.requests() {
			if request.resource == "configmaps" {
				reads++
			}
		}
		if reads != wantReads {
			t.Errorf("%s: the tick read the ConfigMap %d times, want %d", what, reads, wantReads)
		}
	}

	first := newGitCacheCA(t)
	if _, err := configMaps.Create(g.ctx, gitCacheClient(map[string]string{gitCacheCAKey: string(first)}), metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	tick("the ConfigMap made", first, 2)
	if n := strings.Count(logs.String(), "sandbox runtime: git cache CA refreshed"); n != len(pods) {
		t.Errorf("the tick logged %d git cache CA refreshes, want one for each pod: %s", n, logs.String())
	}
	tick("the ConfigMap as it was", first, 1)

	second := newGitCacheCA(t)
	if _, err := configMaps.Update(g.ctx, gitCacheClient(map[string]string{gitCacheCAKey: string(second)}), metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	tick("the ConfigMap's CA changed", second, 2)

	if _, err := configMaps.Update(g.ctx, gitCacheClient(map[string]string{gitCacheCAKey: "not a certificate"}), metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	tick("the ConfigMap's ca.crt no CA", second, 1)

	if err := configMaps.Delete(g.ctx, gitCacheClientConfigMap, metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	tick("the ConfigMap gone", second, 1)
	if n := strings.Count(logs.String(), "sandbox runtime: git cache CA read failed"); n != 2 || !strings.Contains(logs.String(), gitCacheClientConfigMap) {
		t.Errorf("the two ticks with no CA to read logged %d failures, want one each, naming %s: %s", n, gitCacheClientConfigMap, logs.String())
	}
}

func TestTheRefreshNeverWritesAnOlderGitCacheCAOverALaunchsNewerOne(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	older, newer := newGitCacheCA(t), newGitCacheCA(t)
	pods, _ := spawnOnGitCache(t, g, newGitCacheCA(t), "LEGION-403", "LEGION-404")
	if _, err := g.kube.CoreV1().ConfigMaps(testNamespace).Create(g.ctx, gitCacheClient(map[string]string{gitCacheCAKey: string(older)}), metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	boots := []string{secretName(pods[0]), secretName(pods[1])}
	var bootReads atomic.Int32
	var launched atomic.Pointer[string]
	g.kube.PrependReactor("get", "secrets", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
		name := a.(k8stesting.GetAction).GetName()
		if !slices.Contains(boots, name) || bootReads.Add(1) != int32(len(boots)) {
			return false, nil, nil
		}
		if err := g.kube.Tracker().Update(corev1.SchemeGroupVersion.WithResource("configmaps"), gitCacheClient(map[string]string{gitCacheCAKey: string(newer)}), testNamespace); err != nil {
			t.Error(err)
		}
		editSecret(g, name, func(s *corev1.Secret) { s.Data[gitCacheCASecretKey] = newer })
		launched.Store(&name)
		return false, nil, nil
	})

	g.r.refreshGitHubCredentials(g.ctx)

	boot := launched.Load()
	if boot == nil {
		t.Fatalf("the walk read the boot Secrets %d times, want each of %v read once", bootReads.Load(), boots)
	}
	if got := g.secret(*boot).Data[gitCacheCASecretKey]; string(got) != string(newer) {
		t.Errorf("%s holds %.60q after the tick, want the launch's newer CA %.60q (the tick's first read was %.60q)", *boot, got, newer, older)
	}
	g.r.refreshGitHubCredentials(g.ctx)
	for _, boot := range boots {
		if got := g.secret(boot).Data[gitCacheCASecretKey]; string(got) != string(newer) {
			t.Errorf("%s holds %.60q at the next tick, want the ConfigMap's %.60q", boot, got, newer)
		}
	}
}
