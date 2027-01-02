package actors

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/launcher"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors/substrate"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// The variables that make this test binary the Google client child of
// TestAnActorsGoogleClientSendsAHeaderThatEachHostsRuleExchanges, and tell it where the TLS test
// endpoint is, the CA file it trusts, and the URLs it gets.
const (
	googleClientChildVariable    = "LEGION_ACTORS_TEST_GOOGLE_CLIENT"
	googleClientEndpointVariable = "LEGION_ACTORS_TEST_GOOGLE_ENDPOINT"
	googleClientCAVariable       = "LEGION_ACTORS_TEST_GOOGLE_CA_FILE"
	googleClientURLsVariable     = "LEGION_ACTORS_TEST_GOOGLE_URLS"
)

// v-reach-legion's rows for the Google API and the build and grade endpoints, with real processes:
// for an issue actor and for the project's controller actor, each on its own, the Google client
// that roles use runs as a child process in the environment of the actor's role start, as the
// runtime builds it (actorstart) and the actor's launcher puts its metadata endpoint into it
// (launcher.ServeActorMetadata and launcher.MetadataEnv, which an actor's launcher runs). The
// client finds its credential as Google's client libraries do, by application default credentials
// (golang.org/x/oauth2/google, which kubectl's gke-gcloud-auth-plugin
// --use_application_default_credentials also uses), and GETs each Google API, build and grade host
// of the configuration from a TLS test endpoint that stands in for the host. The test asserts two
// things for each host: (a) each request carries an Authorization header, a bearer token; and (b)
// the one rule of the EgressPolicy that the daemon wrote for the actor names that host and puts
// exactly the token of the workload identity provider's exchange into that header: the URL of
// Google's Security Token Service, the provider as the audience, the cloud-platform scope, the
// access token type, the Authorization header and the bearer prefix (reachOf, wantGoogleExchange).
// The egress gateway replaces an Authorization header only where the request carries one (pinned
// Agent Substrate b850fc75, cmd/atenet/internal/router/egress/credentials.go, applyEffects), so
// (a) is what makes (b) reach the request. Agent Substrate's egress gateway makes the exchange
// itself and puts its token in place of the placeholder: no test here plays it, and the production
// run (v-reach-legion-prod) checks it. The control is the same client in the same environment
// whose metadata endpoint answers no token, as a client with no credential finds none: it sends no
// request with an Authorization header. The plants are an actor's launcher whose endpoint answers
// no token, which fails (a), and a Google rule whose exchange asks for Cloud Storage's read-only
// scope, which fails (b).
//
//nolint:paralleltest // launcher.ServeActorMetadata names its endpoint in this process's own environment.
func TestAnActorsGoogleClientSendsAHeaderThatEachHostsRuleExchanges(t *testing.T) {
	for _, name := range []string{launcher.MetadataHostVariable, launcher.MetadataIPVariable, launcher.MetadataRootVariable} {
		t.Setenv(name, "")
		if err := os.Unsetenv(name); err != nil {
			t.Fatal(err)
		}
	}
	g := newRig(t)
	issue, controller := g.spec(testIssue, claim.RoleTester, 1), g.controllerSpec(1)
	for _, spec := range []runtime.SpawnSpec{issue, controller} {
		if _, err := g.r.Spawn(g.ctx, spec); err != nil {
			t.Fatal(err)
		}
	}
	var rows []reachRow
	for _, row := range reachRows(g.actors) {
		if row.exchange != nil {
			rows = append(rows, row)
		}
	}
	if len(rows) != 3 {
		t.Fatalf("the configuration has %d Google API, build and grade hosts, want one of each", len(rows))
	}
	hosts := make([]string, 0, len(rows))
	for _, row := range rows {
		hosts = append(hosts, row.host)
	}
	calls := &recordedCalls{}
	endpoint := httptest.NewUnstartedServer(calls)
	certificate, ca := hostsCertificate(t, hosts)
	endpoint.TLS = &tls.Config{Certificates: []tls.Certificate{certificate}, MinVersion: tls.VersionTLS12}
	endpoint.StartTLS()
	t.Cleanup(endpoint.Close)
	caFile := filepath.Join(t.TempDir(), "endpoint-ca.pem")
	if err := os.WriteFile(caFile, ca, 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(g.ctx)
	stopped, metadata := launcher.ServeActorMetadata(ctx, "127.0.0.1:0", t.Logf)
	if metadata == "" {
		cancel()
		t.Fatal("the actor's metadata endpoint did not listen")
	}
	t.Cleanup(func() {
		cancel()
		<-stopped
	})
	noToken := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(noToken.Close)

	for _, actor := range []struct {
		name  string
		spec  runtime.SpawnSpec
		owner Owner
	}{{"issue", issue, g.owner(testIssue)}, {"controller", controller, g.controllerOwner()}} {
		t.Run(actor.name+" actor", func(t *testing.T) {
			policy, ok, err := g.client.EgressPolicy(g.ctx, substrate.Ref{Atespace: actor.owner.Atespace, Name: actor.owner.Name, UID: actor.owner.UID})
			if err != nil || !ok {
				t.Fatalf("the egress policy of %s: held %t, %v; want the policy the daemon wrote", actor.owner.Name, ok, err)
			}
			for _, row := range rows {
				if err := reachOf(policy, row); err != nil {
					t.Errorf("(b) %s of %s: %v", row.destination, actor.owner.Name, err)
				}
			}
			start, ok := g.launcherStart(actor.spec.Claim, 1)
			if !ok {
				t.Fatalf("the %s actor's role was sent no start", actor.name)
			}
			run := actor.name + "-role-environment"
			out, err := runGoogleClient(ctx, t, roleEnvironment(t, start, metadata), endpoint.Listener.Addr().String(), caFile, googleURLs(rows, run))
			if err != nil {
				t.Errorf("the Google client in the %s actor's role environment: %v\n%s", actor.name, err, out)
			}
			for _, row := range rows {
				got := calls.to(row.host, run)
				if len(got) != 1 || !strings.HasPrefix(got[0], "Bearer ") || len(got[0]) == len("Bearer ") {
					t.Errorf("(a) the Google client in the %s actor sent %d requests to %s, %s; want one with an Authorization header, a bearer token, for the egress gateway to replace",
						actor.name, len(got), row.host, describeAuthorizations(got))
				}
			}

			control := actor.name + "-no-token"
			if out, err := runGoogleClient(ctx, t, roleEnvironment(t, start, noToken.Listener.Addr().String()), endpoint.Listener.Addr().String(), caFile,
				googleURLs(rows, control)); err == nil {
				t.Errorf("control: the Google client whose metadata endpoint answers no token ran clean, want it to find no credential:\n%s", out)
			}
			for _, row := range rows {
				for _, authorization := range calls.to(row.host, control) {
					if authorization != "" {
						t.Errorf("control: the Google client with no credential sent %s an Authorization header", row.host)
					}
				}
			}
		})
	}
}

// TestAnActorsGoogleClientChild is the Google client that
// TestAnActorsGoogleClientSendsAHeaderThatEachHostsRuleExchanges starts as a child process in a
// role's environment: it finds its credential by application default credentials, as Google's
// client libraries do, and GETs each URL with it from the TLS test endpoint, which it dials in place
// of each URL's host. Started by no test, it skips.
func TestAnActorsGoogleClientChild(t *testing.T) {
	if os.Getenv(googleClientChildVariable) == "" {
		t.Skip("the child process of TestAnActorsGoogleClientSendsAHeaderThatEachHostsRuleExchanges")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	credentials, err := google.FindDefaultCredentials(ctx, "https://www.googleapis.com/auth/cloud-platform")
	if err != nil {
		t.Fatalf("application default credentials: %v", err)
	}
	ca, err := os.ReadFile(os.Getenv(googleClientCAVariable))
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(ca) {
		t.Fatal("the endpoint's CA file holds no certificate")
	}
	endpoint := os.Getenv(googleClientEndpointVariable)
	var dialer net.Dialer
	client := &http.Client{Timeout: 20 * time.Second, Transport: &oauth2.Transport{Source: credentials.TokenSource, Base: &http.Transport{
		TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12},
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, network, endpoint)
		},
	}}}
	for _, target := range strings.Fields(os.Getenv(googleClientURLsVariable)) {
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
		if err != nil {
			t.Fatal(err)
		}
		response, err := client.Do(request)
		if err != nil {
			t.Errorf("GET %s: %v", target, err)
			continue
		}
		_ = response.Body.Close()
		if response.StatusCode != http.StatusNoContent {
			t.Errorf("GET %s: %s, want 204 from the test endpoint", target, response.Status)
		}
	}
}

// roleEnvironment is the environment of the role's start as the actor's launcher runs it: the
// start's own, with the launcher's metadata endpoint at metadata. Role-init gives each role a home
// of its own, which holds no Google credential file; an empty directory stands in for it, so that
// the client cannot read a credential file from the home of the user the test runs as.
func roleEnvironment(t *testing.T, start shimwire.LauncherStart, metadata string) []string {
	t.Helper()
	env := launcher.MetadataEnv(slices.Clone(start.Env), metadata)
	if shimwire.EnvValue(env, "HOME") == "" {
		env = append(env, "HOME="+t.TempDir())
	}
	return env
}

// googleURLs are the URLs the client gets, one for each row's host and port, on path.
func googleURLs(rows []reachRow, path string) []string {
	urls := make([]string, 0, len(rows))
	for _, row := range rows {
		host := row.host
		if row.port != 443 {
			host = net.JoinHostPort(row.host, strconv.Itoa(int(row.port)))
		}
		urls = append(urls, "https://"+host+"/"+path)
	}
	return urls
}

// runGoogleClient runs this test binary as the Google client, in env and nothing else.
func runGoogleClient(ctx context.Context, t *testing.T, env []string, endpoint, caFile string, urls []string) (string, error) {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	child := exec.CommandContext(ctx, self, "-test.run=^TestAnActorsGoogleClientChild$", "-test.count=1", "-test.v")
	child.Env = append(slices.Clone(env), googleClientChildVariable+"=1", googleClientEndpointVariable+"="+endpoint,
		googleClientCAVariable+"="+caFile, googleClientURLsVariable+"="+strings.Join(urls, " "))
	out, err := child.CombinedOutput()
	return string(out), err
}

// recordedCalls records the Authorization header of each request the TLS test endpoint answers, by
// the host the client named in its TLS handshake and the request's path.
type recordedCalls struct {
	mu    sync.Mutex
	calls map[string][]string
}

func (c *recordedCalls) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	if c.calls == nil {
		c.calls = map[string][]string{}
	}
	key := r.TLS.ServerName + " " + r.URL.Path
	c.calls[key] = append(c.calls[key], r.Header.Get("Authorization"))
	c.mu.Unlock()
	w.WriteHeader(http.StatusNoContent)
}

func (c *recordedCalls) to(host, path string) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.calls[host+" /"+path])
}

// describeAuthorizations names each recorded header by its form alone, so that no failure prints
// a token.
func describeAuthorizations(headers []string) string {
	forms := make([]string, 0, len(headers))
	for _, header := range headers {
		switch {
		case header == "":
			forms = append(forms, "no Authorization header")
		case strings.HasPrefix(header, "Bearer ") && len(header) > len("Bearer "):
			forms = append(forms, "a bearer token")
		default:
			forms = append(forms, fmt.Sprintf("an Authorization header of %d bytes that is no bearer token", len(header)))
		}
	}
	return "[" + strings.Join(forms, ", ") + "]"
}

// hostsCertificate is a self-signed certificate for hosts, and its PEM, which the client trusts.
func hostsCertificate(t *testing.T, hosts []string) (tls.Certificate, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "the Google client's test endpoint"}, DNSNames: hosts,
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}
