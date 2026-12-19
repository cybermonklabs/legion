package sandbox

import (
	"bytes"
	"crypto/tls"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"

	"github.com/sjawhar/legion/daemon/internal/repocache"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// cacheTLSServer serves, over TLS with the certificate and key the cache name's Secret holds, as the
// cache's process serves them, a /readyz that answers 200 and a /healthz naming the cache's
// repository with streams streams.
func cacheTLSServer(t *testing.T, g *rig, name string, streams int) *httptest.Server {
	t.Helper()
	server := httptest.NewUnstartedServer(healthHandler(cacheRepo.String(), streams))
	serveAsCache(t, g, name, server)
	return server
}

// serveAsCache starts server over TLS with the certificate and key the cache name's Secret holds,
// until the test ends.
func serveAsCache(t *testing.T, g *rig, name string, server *httptest.Server) {
	t.Helper()
	secret := g.secret(cacheSecretName(name))
	if secret == nil {
		t.Fatalf("the cache %s holds no Secret", name)
	}
	pair, err := tls.X509KeyPair(secret.Data[cacheTLSCertKey], secret.Data[cacheTLSKeyKey])
	if err != nil {
		t.Fatalf("the cache %s's Secret holds no certificate and key: %v", name, err)
	}
	server.TLS = &tls.Config{Certificates: []tls.Certificate{pair}, MinVersion: tls.VersionTLS12}
	server.StartTLS()
	t.Cleanup(server.Close)
}

// healthHandler answers /readyz 200 and /healthz as a ready cache of repo with streams streams.
func healthHandler(repo string, streams int) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/readyz":
		case "/healthz":
			w.Header().Set(workspace.CacheRepositoryHeader, repo)
			_ = json.NewEncoder(w).Encode(repocache.Health{Ready: true, Repo: repo, Head: "0123abcd", Streams: &streams})
		default:
			http.NotFound(w, r)
		}
	})
}

// The cache pod's readiness probe, as cachePodTemplate writes it, run as the kubelet runs an HTTPS
// probe, which checks no certificate, passes against a cache serving TLS with its Secret's
// certificate. Control: the same probe over HTTP fails against that server.
func TestCachePodBecomesReadyOverHTTPS(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	if err := g.r.EnsureRepositoryCache(g.ctx, cacheRepo); err != nil {
		t.Fatal(err)
	}
	name := CacheSandboxName(testProject, cacheRepo)
	probe := g.r.cachePodTemplate(name, cacheRepo).Spec.Containers[0].ReadinessProbe.HTTPGet
	if probe == nil || probe.Path != "/readyz" || probe.Port.IntValue() != repocache.Port {
		t.Fatalf("the cache pod's readiness probe is %+v, want GET /readyz on %d", probe, repocache.Port)
	}
	server := cacheTLSServer(t, g, name, 0)
	kubelet := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}} //nolint:gosec // The kubelet checks no certificate of an HTTPS probe.
	probed := func(scheme corev1.URIScheme) error {
		if scheme == "" {
			scheme = corev1.URISchemeHTTP
		}
		response, err := kubelet.Get(strings.ToLower(string(scheme)) + "://" + server.Listener.Addr().String() + probe.Path)
		if err != nil {
			return err
		}
		defer func() { _ = response.Body.Close() }()
		if response.StatusCode < 200 || response.StatusCode >= 400 {
			return &probeFailure{response.Status}
		}
		return nil
	}
	if err := probed(probe.Scheme); err != nil {
		t.Errorf("the probe of scheme %q failed against the cache serving TLS: %v", probe.Scheme, err)
	}
	if err := probed(corev1.URISchemeHTTP); err == nil {
		t.Error("control: an HTTP probe passed against the cache serving TLS")
	}
}

// probeFailure is a probe's answer outside 200 to 399, which the kubelet counts as a failure.
type probeFailure struct{ status string }

func (p *probeFailure) Error() string { return "the probe answered " + p.status }

// A health read of a cache pod that serves TLS reaches it at its pod address, which its
// certificate does not name, and trusts the certificate for the Service name, the one its
// certificate holds, so it reports the pod's streams. Control: the same read with no server name
// fails.
func TestCacheHealthReadsOverTLSByPodIP(t *testing.T) {
	t.Parallel()
	network := &podNetwork{routes: map[string]string{}}
	g := newRig(t, nil, withCacheDial(network.dial))
	name := readyCache(t, g, "10.0.0.5")
	network.route("10.0.0.5:8418", cacheTLSServer(t, g, name, 3).Listener.Addr().String())
	pod := g.r.storedPod(name)
	if pod.Labels[labelCacheTLS] != "true" {
		t.Fatalf("the cache pod carries %v, want %s", pod.Labels, labelCacheTLS)
	}
	if streams := g.r.cacheStreams(g.ctx, pod, cacheRepo); streams != 3 {
		t.Errorf("the streams read over TLS at the pod's address = %d, want 3", streams)
	}
	address, client, err := g.r.cacheHealthRequest(pod)
	if err != nil || !strings.HasPrefix(address, "https://10.0.0.5:") {
		t.Fatalf("the health read asks %q (%v), want https://10.0.0.5", address, err)
	}
	client.Transport.(*http.Transport).TLSClientConfig.ServerName = ""
	if _, err := cacheHealthOf(g.ctx, client, address, cacheRepo); err == nil {
		t.Error("control: the read with no server name passed, so the certificate was checked for nothing")
	}
}

// The scheme of a health read follows the pod's label, not its image: a pod that carries
// labelCacheTLS, on an image other than the runtime's, is read over TLS and reports its streams,
// and a pod without the label, as an earlier release made, is read over plain HTTP. Control: the
// labelled pod read as a choice by image would read it, over plain HTTP, reports no stream.
func TestHealthReadSchemeFollowsPodLabel(t *testing.T) {
	t.Parallel()
	network := &podNetwork{routes: map[string]string{}}
	g := newRig(t, nil, withCacheDial(network.dial))
	name := readyCache(t, g, "10.0.0.5")
	network.route("10.0.0.5:8418", cacheTLSServer(t, g, name, 3).Listener.Addr().String())
	plain := httptest.NewServer(healthHandler(cacheRepo.String(), 2))
	t.Cleanup(plain.Close)
	network.route("10.0.0.6:8418", plain.Listener.Addr().String())

	labelled := g.r.storedPod(name).DeepCopy()
	labelled.Spec.Containers[0].Image = "ghcr.io/example/legion:another-release"
	if streams := g.r.cacheStreams(g.ctx, labelled, cacheRepo); streams != 3 {
		t.Errorf("the labelled pod on another image reported %d streams, want 3 read over TLS", streams)
	}
	earlier := labelled.DeepCopy()
	delete(earlier.Labels, labelCacheTLS)
	earlier.Status.PodIP = "10.0.0.6"
	if streams := g.r.cacheStreams(g.ctx, earlier, cacheRepo); streams != 2 {
		t.Errorf("the pod without the label reported %d streams, want 2 read over plain HTTP", streams)
	}
	byImage := labelled.DeepCopy()
	delete(byImage.Labels, labelCacheTLS)
	if streams := g.r.cacheStreams(g.ctx, byImage, cacheRepo); streams != 0 {
		t.Errorf("control: the TLS pod read over plain HTTP reported %d streams, want 0", streams)
	}
}

// A rewrite of the cache's Secret keeps its CA: a refreshed token keeps the CA and the serving
// certificate, and a serving certificate within its renewal window is signed again by the same CA,
// so the CA an issue pod's Secret holds verifies the new certificate. The CA's key stays in the
// cache's Secret alone: neither the cache pod nor an issue pod projects it, and no issue pod's
// Secret holds it. Control: a CA key that is not the CA's makes a new CA, whose bytes differ.
func TestCacheCAKeptAcrossSecretRewrite(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	repo := rootSpec(t).Repository
	if err := g.r.EnsureRepositoryCache(g.ctx, repo); err != nil {
		t.Fatal(err)
	}
	name := CacheSandboxName(testProject, repo)
	first := *g.secret(cacheSecretName(name)).DeepCopy()
	ca, caKey, cert := first.Data[cacheCAKey], first.Data[cacheCAKeyKey], first.Data[cacheTLSCertKey]
	if len(ca) == 0 || len(caKey) == 0 || len(cert) == 0 {
		t.Fatalf("the cache's Secret holds the keys %v, want its CA, the CA's key and its certificate", slices.Sorted(maps.Keys(first.Data)))
	}

	editSecret(g, cacheSecretName(name), func(s *corev1.Secret) { s.Data[cacheTokenKey] = []byte("not a bearer token") })
	if err := g.r.EnsureRepositoryCache(g.ctx, repo); err != nil {
		t.Fatal(err)
	}
	rewritten := g.secret(cacheSecretName(name))
	if !cacheBearerShape.Match(rewritten.Data[cacheTokenKey]) || !bytes.Equal(rewritten.Data[cacheCAKey], ca) || !bytes.Equal(rewritten.Data[cacheTLSCertKey], cert) {
		t.Fatal("the rewrite for a new token changed the CA or the certificate, or wrote no token")
	}

	host := g.r.cacheHost(name)
	expiring, err := repocache.TLS{CA: ca, CAKey: caKey}.IssueLeaf(time.Now().Add(-360*24*time.Hour), host)
	if err != nil {
		t.Fatal(err)
	}
	editSecret(g, cacheSecretName(name), func(s *corev1.Secret) {
		s.Data[cacheTLSCertKey], s.Data[cacheTLSKeyKey] = expiring.Cert, expiring.Key
	})
	if err := g.r.EnsureRepositoryCache(g.ctx, repo); err != nil {
		t.Fatal(err)
	}
	renewed := g.secret(cacheSecretName(name))
	if bytes.Equal(renewed.Data[cacheTLSCertKey], expiring.Cert) || !bytes.Equal(renewed.Data[cacheCAKey], ca) || !bytes.Equal(renewed.Data[cacheCAKeyKey], caKey) {
		t.Fatal("the certificate within its renewal window was kept, or its renewal changed the CA")
	}
	if err := (repocache.TLS{CA: ca, Cert: renewed.Data[cacheTLSCertKey], Key: renewed.Data[cacheTLSKeyKey]}).Check(time.Now(), host); err != nil {
		t.Errorf("the CA issue pods hold refuses the renewed certificate: %v", err)
	}

	issue := spawnIssue(t, g, "LEGION-411")
	var boot *corev1.Secret
	testwait.Eventually(t, "the issue pod's provisioning Secret", func() bool { boot = g.secret(secretName(issue)); return boot != nil })
	if !bytes.Equal(boot.Data[cacheCAKey], ca) || boot.Data[cacheCAKeyKey] != nil || boot.Data[cacheTLSKeyKey] != nil {
		t.Errorf("the issue pod's Secret holds the keys %v, want the cache's CA and neither key", slices.Sorted(maps.Keys(boot.Data)))
	}
	for _, items := range [][]corev1.KeyToPath{g.r.cacheItems(), g.r.provisionItems()} {
		if slices.ContainsFunc(items, func(k corev1.KeyToPath) bool { return k.Key == cacheCAKeyKey }) {
			t.Errorf("a pod projects the CA's key: %v", items)
		}
	}

	other, err := repocache.NewCA(time.Now(), host)
	if err != nil {
		t.Fatal(err)
	}
	editSecret(g, cacheSecretName(name), func(s *corev1.Secret) { s.Data[cacheCAKeyKey] = other.CAKey })
	if err := g.r.EnsureRepositoryCache(g.ctx, repo); err != nil {
		t.Fatal(err)
	}
	remade := g.secret(cacheSecretName(name)).Data[cacheCAKey]
	if bytes.Equal(remade, ca) {
		t.Error("control: a CA key of another CA kept the CA's bytes, so the test could not see a CA made again")
	}
	if _, err := repocache.CAPool(remade); err != nil {
		t.Errorf("the remade CA is no CA certificate: %v", err)
	}
}
