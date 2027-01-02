package main

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"cloud.google.com/go/secretmanager/apiv1/secretmanagerpb"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"

	"github.com/sjawhar/envoy/internal/cipher/placeholder"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/proxy"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/gcp/gcptest"
	"github.com/sjawhar/envoy/internal/testgrpc"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	gcpAirlockHost        = "secretmanager.googleapis.com"
	gcpAirlockKind        = "google"
	gcpAirlockName        = "GCLOUD_TEST"
	gcpAirlockGrantID     = "grant-gcloud-test"
	gcpAirlockToken       = "the-real-access-token-of-the-grant"
	gcpAirlockPlaceholder = placeholder.Prefix + "GgCcLlOoUuDdTtEeSsTtPpLlAaCcEeHh"
	gcpAirlockPolicy      = "policy-v1"
)

type gcpAirlockGrant struct{}

func (g gcpAirlockGrant) AirlockConnection(_ context.Context, placeholder string) (requests.AirlockConnection, error) {
	if placeholder != gcpAirlockPlaceholder {
		return requests.AirlockConnection{}, requests.ErrGrantNotLive
	}
	return requests.AirlockConnection{
		GrantID: gcpAirlockGrantID,
		Names: map[string]requests.AirlockGrantName{
			gcpAirlockName: {Type: "google-login", Slots: map[string]string{requests.SlotValue: gcpAirlockPlaceholder}},
		},
		Policy: g.policy(),
	}, nil
}

// policy is the one policy this grant is decided under, of profile generation 0.
func (g gcpAirlockGrant) policy() requests.AirlockPolicy {
	return requests.AirlockPolicy{Rules: g.AirlockRules()}
}

func (gcpAirlockGrant) HoldsPolicy(context.Context, requests.AirlockPolicy) (bool, error) {
	return true, nil
}

func (g gcpAirlockGrant) HeadPolicy(context.Context) (requests.AirlockPolicy, error) {
	return g.policy(), nil
}

func (gcpAirlockGrant) AirlockValues(_ context.Context, grantID string) (map[string]requests.AirlockSecret, string, error) {
	if grantID != gcpAirlockGrantID {
		return nil, "", requests.ErrGrantNotLive
	}
	return map[string]requests.AirlockSecret{
		gcpAirlockName: {Type: "google-login", Slots: map[string]string{requests.SlotValue: gcpAirlockToken}, Expires: time.Now().Add(time.Hour)},
	}, gcpAirlockPolicy, nil
}

func (gcpAirlockGrant) AirlockCheck(_ context.Context, grantID string) (string, error) {
	if grantID != gcpAirlockGrantID {
		return "", requests.ErrGrantNotLive
	}
	return gcpAirlockPolicy, nil
}

func (gcpAirlockGrant) PolicyVersion() string { return gcpAirlockPolicy }

func (gcpAirlockGrant) AirlockAccessPlaceholder(context.Context, string, string, string, string) (string, error) {
	return "", fmt.Errorf("this grant has no Azure exchange")
}

func (gcpAirlockGrant) ProxyGrantsOfEnrollment(context.Context, string, string, []string) ([]requests.AirlockConnection, error) {
	return nil, nil
}

func (gcpAirlockGrant) ProxyPlaceholderGrant(_ context.Context, placeholder string) (string, error) {
	if placeholder == gcpAirlockPlaceholder {
		return gcpAirlockGrantID, nil
	}
	return "", nil
}

func (gcpAirlockGrant) AirlockRules() proxyrules.Rules {
	return proxyrules.Rules{
		Kinds: []proxyrules.Kind{{Name: gcpAirlockKind, Hosts: []string{gcpAirlockHost}, Ways: []string{proxyrules.WayMint}}},
		Names: []proxyrules.Binding{{Name: gcpAirlockName, Kind: gcpAirlockKind, Way: proxyrules.WayMint}},
	}
}

// TestGCPSecretListReachesSecretManagerThroughTheAirlockOverGRPC: `agent-secrets secret list`,
// built from this package and run as its own process, with the grant's placeholder in
// CLOUDSDK_AUTH_ACCESS_TOKEN and HTTPS_PROXY naming the proxy with that placeholder as its
// password, lists the secret Secret Manager holds; every Secret Manager call it made reached the
// service carrying the grant's real token and never the placeholder; and nothing it printed
// holds either. Its gRPC client offers h2 alone, so a proxy that answers HTTP/1.1 alone fails
// its TLS handshake with "tls: no application protocol", as every secret form's failed under a
// GCLOUD_DEMO grant before the proxy carried HTTP/2; the command then prints only the class of
// that failure, "did not reach Secret Manager (TLS failed)" (storeUnreached in
// internal/cipher/secretstore/gcp/failure.go). The process is the command's own so the SDK's
// proxy and root certificate caches, each read once per process, read this row's environment.
//
//nolint:paralleltest // it sets environment variables of the whole process (main.startSecretBrokerWith, t.Setenv at secret_test.go:315).
func TestGCPSecretListReachesSecretManagerThroughTheAirlockOverGRPC(t *testing.T) {
	binary := buildAgentSecrets(t)

	fake := gcptest.NewFakeSecretManager()
	held, err := fake.CreateSecret(context.Background(), &secretmanagerpb.CreateSecretRequest{
		Parent: "projects/" + testGCPProject, SecretId: "agent-secrets-demo-deploy-token",
		Secret: &secretmanagerpb.Secret{Annotations: map[string]string{policy.TagOwner: "shared", policy.TagTier: "agent"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fake.AddSecretVersion(context.Background(), &secretmanagerpb.AddSecretVersionRequest{Parent: held.GetName()}); err != nil {
		t.Fatal(err)
	}
	serviceAuthority, err := proxyrulestest.NewAuthority("secret manager stand-in authority")
	if err != nil {
		t.Fatal(err)
	}
	serviceCertificate, _, err := serviceAuthority.Leaf([]string{gcpAirlockHost})
	if err != nil {
		t.Fatal(err)
	}
	service := grpc.NewServer(grpc.Creds(credentials.NewServerTLSFromCert(serviceCertificate)), grpc.UnaryInterceptor(fake.Intercept))
	secretmanagerpb.RegisterSecretManagerServiceServer(service, fake)
	serviceAddr := testgrpc.Serve(t, service)

	proxyAuthority, err := proxyrulestest.NewAuthority("airlock proxy test authority")
	if err != nil {
		t.Fatal(err)
	}
	certFile, keyFile, err := proxyAuthority.WriteFiles(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ca, err := proxy.NewAuthorities(map[int64]proxy.MountedPair{0: {CertFile: certFile, KeyFile: keyFile}}, proxy.AuthorityOptions{}, map[int64][]string{0: {gcpAirlockHost}})
	if err != nil {
		t.Fatal(err)
	}
	proxy := proxy.New(proxy.Options{
		CA: ca, Grants: gcpAirlockGrant{},
		Resolve: func(_ context.Context, host string) ([]netip.Addr, error) {
			if host != gcpAirlockHost {
				return nil, fmt.Errorf("this test resolves %s alone, and the command asked for %s", gcpAirlockHost, host)
			}
			return []netip.Addr{netip.MustParseAddr("93.184.216.34")}, nil
		},
		Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, serviceAddr)
		},
		UpstreamRoots: serviceAuthority.Pool(),
	})
	proxyListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		if err := proxy.Serve(proxyListener); err != nil && err != http.ErrServerClosed {
			t.Errorf("serve the proxy: %v", err)
		}
	}()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = proxy.Shutdown(ctx)
	})
	proxyURL := (&url.URL{Scheme: "http", Host: proxyListener.Addr().String(), User: url.UserPassword("agent-secrets", gcpAirlockPlaceholder)}).String()

	startSecretBrokerWith(t, gcpTestSettings(), gcpServedBy(fake, gcpTestSettings()))
	ctx, cancel := context.WithTimeout(context.Background(), testwait.UntilGiveUp(t))
	defer cancel()
	command := exec.CommandContext(ctx, binary, "secret", "list")
	command.Env = append(os.Environ(),
		"CLOUDSDK_AUTH_ACCESS_TOKEN="+gcpAirlockPlaceholder,
		"HTTPS_PROXY="+proxyURL, "https_proxy="+proxyURL,
		"NO_PROXY=127.0.0.1,localhost", "no_proxy=127.0.0.1,localhost",
		"SSL_CERT_FILE="+certFile, "SSL_CERT_DIR="+t.TempDir(),
		"GOOGLE_API_USE_MTLS_ENDPOINT=never", "GOOGLE_API_USE_CLIENT_CERTIFICATE=false",
	)
	out, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("secret list through the airlock: %v (deadline: %v)\n%s", err, ctx.Err(), out)
	}
	if !strings.Contains(string(out), "DEMO_DEPLOY_TOKEN") {
		t.Fatalf("secret list did not list the secret Secret Manager holds:\n%s", out)
	}
	for _, credential := range []string{gcpAirlockPlaceholder, gcpAirlockToken} {
		if strings.Contains(string(out), credential) {
			t.Fatalf("secret list printed a credential:\n%s", out)
		}
	}
	authorization, calls := fake.CalledUnder()
	if calls == 0 || authorization != "Bearer "+gcpAirlockToken {
		t.Fatalf("Secret Manager was called %d times under %q; want every call under the grant's real token, which the proxy swapped in", calls, authorization)
	}
	t.Logf("secret list made %d Secret Manager calls (%v) through the airlock, each under the grant's real token", calls, fake.Called())
}
