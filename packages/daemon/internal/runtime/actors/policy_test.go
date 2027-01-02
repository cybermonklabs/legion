package actors

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors/substrate"
)

// The policy passes the worker stream and the egress block's other hosts through, puts each token
// route's actor token into its requests, and puts the Google token of the workload identity
// provider's exchange into each request to a Google API and to a build or grade endpoint.
func TestTheEgressPolicyPassesThroughTheStreamAndInjectsEachRoutesActorToken(t *testing.T) {
	t.Parallel()
	rules, err := egressRules(testActorsConfig())
	if err != nil {
		t.Fatal(err)
	}
	describe := func(rule substrate.Rule) string {
		var headers []string
		for _, h := range rule.Headers {
			exchange := ""
			if x := h.TokenExchange; x != nil {
				exchange = fmt.Sprintf(" exchanged at %s for %v resources %v scopes %v as %s with %v", x.URL, x.Audiences, x.Resources, x.Scopes, x.RequestedTokenType, x.Parameters)
			}
			headers = append(headers, fmt.Sprintf("%s=%s<%s,%ds>%s", h.Header, h.Prefix, strings.Join(h.ActorJWTAudiences, ","), h.ActorJWTSeconds, exchange))
		}
		return fmt.Sprintf("%d %s:%v %s", rule.Kind, strings.Join(rule.Hostnames, ","), rule.Ports, strings.Join(headers, ";"))
	}
	var got []string
	for _, rule := range rules {
		got = append(got, describe(rule))
	}
	pass := func(host string, port int32) string {
		return describe(substrate.Rule{Kind: substrate.RuleTLSPassthrough, Hostnames: []string{host}, Ports: []int32{port}})
	}
	route := func(host, audience string) string {
		return describe(substrate.Rule{Kind: substrate.RuleHTTPS, Hostnames: []string{host}, Ports: []int32{443},
			Headers: []substrate.CredentialHeader{{Header: "Authorization", Prefix: "Bearer ", ActorJWTAudiences: []string{audience}, ActorJWTSeconds: 600}}})
	}
	google := func(host string, port int32) string {
		return describe(substrate.Rule{Kind: substrate.RuleHTTPS, Hostnames: []string{host}, Ports: []int32{port},
			Headers: []substrate.CredentialHeader{{Header: "Authorization", Prefix: "Bearer ",
				ActorJWTAudiences: []string{"https://iam.googleapis.com/projects/123456789012/locations/global/workloadIdentityPools/ate-actors/providers/oidc"},
				ActorJWTSeconds:   600,
				TokenExchange: &substrate.TokenExchange{URL: "https://sts.googleapis.com/v1/token",
					Audiences:          []string{"//iam.googleapis.com/projects/123456789012/locations/global/workloadIdentityPools/ate-actors/providers/oidc"},
					Scopes:             []string{"https://www.googleapis.com/auth/cloud-platform"},
					RequestedTokenType: "urn:ietf:params:oauth:token-type:access_token"}}}})
	}
	want := []string{
		pass(streamHost, 443),
		pass("envoy.legion.example", 443), pass("envoy-listener.legion.example", 443), pass("dispatch.legion.example", 443),
		pass("cipher.legion.example", 443), pass("airlock.legion.example", 443), pass("sessions.legion.example", 6432),
		pass("model-gateway.internal.theorem.dev", 443), pass("github.com", 443),
		route("launcher-token.legion.example", "https://"+streamHost),
		route("model-token.legion.example", config.ModelGatewayAudience),
		route("cipher-token.legion.example", "https://cipher.legion.example"),
		google("storage.googleapis.com", 443), google("build.cluster.example", 443), google("grade.cluster.example", 8443),
	}
	if !slices.Equal(got, want) {
		t.Fatalf("egress rules:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// Each host of egress.tls_passthrough gets exactly one rule, TLS passthrough on its port with no
// header: the gateway neither decrypts its TLS nor puts a token into its requests, so a token the
// agent holds itself, such as a service account's token from its own iamcredentials call, reaches the
// host as the agent sent it. Agent Substrate's TlsPassthroughRule has no header effect, and the
// client refuses to write a header on it (substrate.toPolicy). The control is the Google API of the
// same configuration, whose one rule is inspected and puts the exchanged Google token into the request.
func TestTheEgressPolicyPassesEachTLSPassthroughHostThroughUnreadWithNoHeader(t *testing.T) {
	t.Parallel()
	cfg := testActorsConfig()
	cfg.Egress.GoogleAPIs = []config.ActorEndpoint{{Host: "iamcredentials.googleapis.com", Port: 443}}
	cfg.Egress.TLSPassthrough = []config.ActorEndpoint{
		{Host: "compute.googleapis.com", Port: 443}, {Host: "oslogin.googleapis.com", Port: 443},
		{Host: "tunnel.cloudproxy.app", Port: 443}, {Host: "farm.legion.example", Port: 8443},
	}
	rules, err := egressRules(cfg)
	if err != nil {
		t.Fatal(err)
	}
	rulesOf := func(host string) []substrate.Rule {
		var named []substrate.Rule
		for _, rule := range rules {
			if slices.Contains(rule.Hostnames, host) {
				named = append(named, rule)
			}
		}
		return named
	}
	inspected := substrate.Rule{Kind: substrate.RuleHTTPS, Hostnames: []string{"iamcredentials.googleapis.com"}, Ports: []int32{443},
		Headers: []substrate.CredentialHeader{wantGoogleExchange(cfg.WorkloadIdentityProvider)}}
	if got := rulesOf("iamcredentials.googleapis.com"); !reflect.DeepEqual(got, []substrate.Rule{inspected}) {
		t.Fatalf("control: the Google API iamcredentials.googleapis.com has the rules %+v, want one inspected rule with the exchanged Google token", got)
	}
	for _, endpoint := range cfg.Egress.TLSPassthrough {
		want := substrate.Rule{Kind: substrate.RuleTLSPassthrough, Hostnames: []string{endpoint.Host}, Ports: []int32{int32(endpoint.Port)}}
		if got := rulesOf(endpoint.Host); !reflect.DeepEqual(got, []substrate.Rule{want}) {
			t.Errorf("%s has the rules %+v, want exactly one: TLS passthrough on port %d with no header", endpoint, got, endpoint.Port)
		}
	}
}

// A configuration whose egress names a Google API or a build or grade endpoint and no workload
// identity provider gets no policy: the gateway would have no exchange to get those requests their
// Google token from. The control is the same configuration with no such endpoint, whose policy is
// written.
func TestTheEgressPolicyRefusesAnInspectedEndpointWithNoWorkloadIdentityProvider(t *testing.T) {
	t.Parallel()
	none := func() *config.Actors {
		cfg := testActorsConfig()
		cfg.Egress.GoogleAPIs, cfg.Egress.BuildEndpoints, cfg.Egress.GradeEndpoints, cfg.WorkloadIdentityProvider = nil, nil, nil, ""
		return cfg
	}
	if _, err := egressRules(none()); err != nil {
		t.Fatalf("control: egress rules with no Google API, build or grade endpoint and no provider: %v", err)
	}
	for name, change := range map[string]func(*config.Actors){
		"a Google API": func(cfg *config.Actors) {
			cfg.Egress.GoogleAPIs = []config.ActorEndpoint{{Host: "storage.googleapis.com", Port: 443}}
		},
		"a build endpoint": func(cfg *config.Actors) {
			cfg.Egress.BuildEndpoints = []config.ActorEndpoint{{Host: "build.cluster.example", Port: 443}}
		},
		"a grade endpoint": func(cfg *config.Actors) {
			cfg.Egress.GradeEndpoints = []config.ActorEndpoint{{Host: "grade.cluster.example", Port: 443}}
		},
	} {
		cfg := none()
		change(cfg)
		rules, err := egressRules(cfg)
		if err == nil || !strings.Contains(err.Error(), "workload identity provider") {
			t.Errorf("%s and no provider: egress rules = %d rules, %v; want a refusal naming the workload identity provider", name, len(rules), err)
		}
	}
}

func TestTheEgressPolicyRefusesATokenRouteThatIsNoHTTPSOrigin(t *testing.T) {
	t.Parallel()
	for _, origin := range []string{"http://launcher-token.legion.example", "launcher-token.legion.example", "https://:443", "https://h:99999"} {
		cfg := testActorsConfig()
		cfg.TokenRoutes.Launcher = origin
		if _, err := egressRules(cfg); err == nil {
			t.Errorf("egress rules with the launcher token route %q: no error, want a refusal", origin)
		}
	}
}

func TestTheEgressPolicyNamesEachRuleOnce(t *testing.T) {
	t.Parallel()
	cfg := testActorsConfig()
	cfg.Egress.BuildEndpoints = []config.ActorEndpoint{{Host: "storage.googleapis.com", Port: 443}}
	rules, err := egressRules(cfg)
	if err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, rule := range rules {
		if slices.Equal(rule.Hostnames, []string{"storage.googleapis.com"}) {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("storage.googleapis.com has %d rules, want one", count)
	}
}

func TestTheEgressPolicyRefusesTwoCredentialsForOneHostAndPort(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*config.Actors){
		"two token routes whose origins name one host and port": func(cfg *config.Actors) {
			cfg.TokenRoutes.ModelGateway = "https://launcher-token.legion.example:443"
		},
		"an inspected endpoint on a token route's host and port": func(cfg *config.Actors) {
			cfg.Egress.BuildEndpoints = []config.ActorEndpoint{{Host: "cipher-token.legion.example", Port: 443}}
		},
	} {
		cfg := testActorsConfig()
		change(cfg)
		rules, err := egressRules(cfg)
		if err == nil || !strings.Contains(err.Error(), "put different credentials") {
			t.Errorf("%s: egress rules = %d rules, %v; want a refusal naming the different credentials", name, len(rules), err)
		}
	}
}
