package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"golang.org/x/net/dns/dnsmessage"
)

func TestListenerBinaryAdmitsOnlyTheListedAWSRoleBesideKubernetes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, role, roles string }{
		{"plain comma list", "arn:aws:iam::123456789012:role/workloads/dispatch", "arn:aws:iam::123456789012:role/workloads/dispatch, arn:aws:iam::123456789012:role/workloads/second"},
		{"JSON list with a literal comma", "arn:aws:iam::123456789012:role/work=loads,example/dispatch=blue,green", `["arn:aws:iam::123456789012:role/work=loads,example/dispatch=blue,green","arn:aws:iam::123456789012:role/workloads/second"]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testListenerAWSRoleRoutes(t, tc.role, tc.roles)
		})
	}
}

func testListenerAWSRoleRoutes(t *testing.T, role, roles string) {
	t.Helper()
	const (
		otherRole = "arn:aws:iam::123456789012:role/workloads/other"
		audience  = "envoy-aws"
	)
	aws, kubernetes, actor := oidctest.New(t), oidctest.New(t), oidctest.New(t)
	awsKey := aws.PublishKey(t, "aws")
	kubernetesKey := kubernetes.PublishKey(t, "kubernetes")
	actorKey := actor.PublishKey(t, "actor")
	const actorSubject = "agent:trial:builder"
	awsToken := func(subject, principal, aud string) string {
		claims := aws.Claims(subject, aud)
		claims["exp"] = time.Now().Add(5 * time.Minute).Unix()
		claims["https://sts.amazonaws.com/"] = map[string]string{"aws_account": "123456789012", "principal_id": principal}
		return aws.Mint(t, awsKey, claims)
	}
	listener := startListenerProcess(t, armedListenerBinary(t), testnats.URL(t), "role-identity",
		"ENVOY_OIDC_ISSUER=cluster="+kubernetes.URL()+",substrate="+actor.URL(),
		"ENVOY_OIDC_AUDIENCE="+listenerTestAudience,
		"ENVOY_OIDC_ACCOUNTS="+listenerTestSubject+"=cluster,"+actorSubject+"=substrate",
		"ENVOY_OIDC_AWS_ISSUER="+aws.URL(),
		"ENVOY_OIDC_AWS_AUDIENCE="+audience,
		"ENVOY_OIDC_AWS_ROLES="+roles,
		"ENVOY_DISPATCH_PRINCIPAL="+role)
	listener.waitHealthy(t)
	base := "http://127.0.0.1:" + strconv.Itoa(listener.port)
	const sessions = "/v1/sessions"
	const liveRegistration = "/v1/registry/absent-role-identity-session?view=live-move-registration"
	listed := awsToken(role, role, audience)
	for _, test := range []struct {
		name, route, token string
		want               int
	}{
		{"listed role", sessions, listed, http.StatusOK},
		{"role unlisted by the same issuer", sessions, awsToken(otherRole, otherRole, audience), http.StatusUnauthorized},
		{"the listed subject with a different requesting role", sessions, awsToken(role, otherRole, audience), http.StatusUnauthorized},
		{"token for another service", sessions, awsToken(role, role, "dispatch"), http.StatusUnauthorized},
		{"Kubernetes caller", sessions, kubernetes.Mint(t, kubernetesKey, kubernetes.Claims(listenerTestSubject, listenerTestAudience)), http.StatusOK},
		{"Agent Substrate actor", sessions, actor.Mint(t, actorKey, actor.Claims(actorSubject, listenerTestAudience)), http.StatusOK},
		{"the listed AWS role signed by the projected issuer", sessions, kubernetes.Mint(t, kubernetesKey, kubernetes.Claims(role, listenerTestAudience)), http.StatusUnauthorized},
		{"the Kubernetes subject from the actor issuer", sessions, actor.Mint(t, actorKey, actor.Claims(listenerTestSubject, listenerTestAudience)), http.StatusUnauthorized},
		{"the Dispatch principal reaches the registration lookup", liveRegistration, listed, http.StatusNotFound},
		{"the actor cannot read the live move registration", liveRegistration, actor.Mint(t, actorKey, actor.Claims(actorSubject, listenerTestAudience)), http.StatusForbidden},
		{"listed role after the refusals", sessions, listed, http.StatusOK},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := mustRequest(t, http.MethodGet, base+test.route).WithContext(testwait.Context(t))
			request.Header.Set("Authorization", "Bearer "+test.token)
			status, body := do(t, request)
			if status != test.want {
				t.Fatalf("status %d, want %d: %s", status, test.want, body)
			}
		})
	}
}

func TestListenerAWSAndNamedRoutesWaitForSigningKeys(t *testing.T) {
	t.Parallel()
	const (
		role     = "arn:aws:iam::123456789012:role/workloads/dispatch"
		audience = "envoy-aws"
	)
	aws, cluster := oidctest.New(t), oidctest.New(t)
	listener := startListenerProcess(t, promptListenerBinary(t), testnats.URL(t), "role-key-wait",
		"ENVOY_OIDC_ISSUER=cluster="+cluster.URL(),
		"ENVOY_OIDC_AUDIENCE="+listenerTestAudience,
		"ENVOY_OIDC_ACCOUNTS="+listenerTestSubject+"=cluster",
		"ENVOY_OIDC_AWS_ISSUER="+aws.URL(),
		"ENVOY_OIDC_AWS_AUDIENCE="+audience,
		"ENVOY_OIDC_AWS_ROLES="+role)
	listener.waitHealthy(t)
	base := "http://127.0.0.1:" + strconv.Itoa(listener.port)
	for _, tc := range []struct {
		name   string
		issuer *oidctest.Issuer
		claims map[string]any
	}{
		{"AWS", aws, aws.Claims(role, audience)},
		{"named issuer", cluster, cluster.Claims(listenerTestSubject, listenerTestAudience)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.issuer == aws {
				tc.claims["exp"] = time.Now().Add(5 * time.Minute).Unix()
				tc.claims["https://sts.amazonaws.com/"] = map[string]string{"principal_id": role}
			}
			get := func(token string) *http.Response { return listenerIdentityAnswer(t, base, token) }
			first := tc.issuer.Mint(t, tc.issuer.PublishKey(t, "first"), tc.claims)
			if response := get(first); response.StatusCode != http.StatusOK {
				t.Fatalf("route before the key read stalls = %d, want 200", response.StatusCode)
			}
			release := tc.issuer.HoldKeys(t)
			next := tc.issuer.Mint(t, tc.issuer.PublishKey(t, "next"), tc.claims)
			response := get(next)
			defer release()
			wantRetryableListenerIdentity(t, response)
			if reads := tc.issuer.JWKSFetches(); reads != 2 {
				t.Fatalf("the key source saw %d reads, want the original read and a second read held at the deadline", reads)
			}
			release()
			if response := get(next); response.StatusCode != http.StatusOK {
				t.Fatalf("route after the key read resumes = %d, want 200", response.StatusCode)
			}
		})
	}
}

func TestListenerAWSRouteWaitsForSigningKeyDNS(t *testing.T) {
	t.Parallel()
	const (
		role     = "arn:aws:iam::123456789012:role/workloads/dispatch"
		audience = "envoy-aws"
	)
	keys := oidctest.New(t)
	signing := keys.PublishKey(t, "aws")
	jwks, err := url.Parse(keys.URL() + "/keys")
	if err != nil {
		t.Fatal(err)
	}
	name := dnsmessage.MustNewName("signing-keys.example.test.")
	jwks.Host = net.JoinHostPort(name.String(), jwks.Port())
	discovery := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"issuer":%q,"jwks_uri":%q}`, "http://"+r.Host, jwks)
	}))
	t.Cleanup(discovery.Close)
	dns, queried, release := heldKeyDNS(t, name)
	proxy := httptest.NewServer(&httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			r.SetURL(&url.URL{Scheme: "http", Host: jwks.Host})
		},
		Transport: &http.Transport{DialContext: (&net.Dialer{Resolver: dns}).DialContext},
	})
	t.Cleanup(proxy.Close)
	defer release()
	listener := startListenerProcess(t, promptListenerBinary(t), testnats.URL(t), "role-dns-wait",
		"HTTP_PROXY="+proxy.URL, "NO_PROXY=",
		"ENVOY_OIDC_AWS_ISSUER="+discovery.URL,
		"ENVOY_OIDC_AWS_AUDIENCE="+audience,
		"ENVOY_OIDC_AWS_ROLES="+role)
	listener.waitHealthy(t)
	base := "http://127.0.0.1:" + strconv.Itoa(listener.port)
	claims := keys.Claims(role, audience)
	claims["iss"] = discovery.URL
	claims["exp"] = time.Now().Add(5 * time.Minute).Unix()
	claims["https://sts.amazonaws.com/"] = map[string]string{"principal_id": role}
	token := keys.Mint(t, signing, claims)
	response := listenerIdentityAnswer(t, base, token)
	select {
	case <-queried:
	default:
		t.Fatal("the listener returned before the signing-key name reached the DNS fixture")
	}
	if got := keys.JWKSFetches(); got != 0 {
		t.Fatalf("the signing-key endpoint saw %d reads while DNS was still held", got)
	}
	wantRetryableListenerIdentity(t, response)
	release()
	if response := listenerIdentityAnswer(t, base, token); response.StatusCode != http.StatusOK || keys.JWKSFetches() != 1 {
		t.Fatalf("after DNS answered, route status = %d and key reads = %d, want 200 and one read", response.StatusCode, keys.JWKSFetches())
	}
}

func heldKeyDNS(t *testing.T, name dnsmessage.Name) (*net.Resolver, <-chan struct{}, func()) {
	t.Helper()
	server, err := net.ListenPacket("udp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = server.Close() })
	queried, allowed := make(chan struct{}), make(chan struct{})
	seen := sync.OnceFunc(func() { close(queried) })
	release := sync.OnceFunc(func() { close(allowed) })
	t.Cleanup(release)
	go func() {
		received := make([]byte, 512)
		for {
			n, addr, err := server.ReadFrom(received)
			if err != nil {
				return
			}
			var query dnsmessage.Message
			if err := query.Unpack(received[:n]); err != nil || len(query.Questions) != 1 || query.Questions[0].Name != name {
				continue
			}
			seen()
			<-allowed
			answer := dnsmessage.Message{
				Header:    dnsmessage.Header{ID: query.ID, Response: true, RecursionAvailable: true},
				Questions: query.Questions,
			}
			if query.Questions[0].Type == dnsmessage.TypeA {
				answer.Answers = []dnsmessage.Resource{{
					Header: dnsmessage.ResourceHeader{Name: name, Type: dnsmessage.TypeA, Class: dnsmessage.ClassINET, TTL: 30},
					Body:   &dnsmessage.AResource{A: [4]byte{127, 0, 0, 1}},
				}}
			}
			if packed, err := answer.Pack(); err == nil {
				_, _ = server.WriteTo(packed, addr)
			}
		}
	}()
	resolver := &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "udp4", server.LocalAddr().String())
	}}
	return resolver, queried, release
}

func listenerIdentityAnswer(t *testing.T, base, token string) *http.Response {
	t.Helper()
	request := mustRequest(t, http.MethodGet, base+"/v1/sessions").WithContext(testwait.Context(t))
	request.Header.Set("Authorization", "Bearer "+token)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = response.Body.Close() })
	return response
}

func wantRetryableListenerIdentity(t *testing.T, response *http.Response) {
	t.Helper()
	var body listenerwire.APIError
	err := json.NewDecoder(response.Body).Decode(&body)
	if response.StatusCode != http.StatusServiceUnavailable || response.Header.Get("Retry-After") != "1" || err != nil || body.Code != "identity_unchecked" {
		t.Fatalf("route while the key read stalls = %d, Retry-After %q, error %+v (%v); want retryable 503", response.StatusCode, response.Header.Get("Retry-After"), body, err)
	}
}

func TestListenerRequiresIssuerOnNamedDispatchPrincipal(t *testing.T) {
	t.Parallel()
	getenv := func(key string) string {
		if key == "ENVOY_DISPATCH_PRINCIPAL" {
			return listenerTestSubject
		}
		return ""
	}
	_, err := listenerDispatchPrincipal(getenv, "cluster=https://cluster.example,substrate=https://substrate.example", nil, nil, nil, &namedListenerIdentities{})
	if err == nil {
		t.Fatal("listener accepted a privileged principal with no named issuer")
	}
}
