package actors

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors/substrate"
)

func TestTheEgressPolicyPassesThroughTheStreamAndInjectsEachRoutesActorToken(t *testing.T) {
	t.Parallel()
	cfg := testActorsConfig()
	rules, err := egressRules(cfg)
	if err != nil {
		t.Fatal(err)
	}
	describe := func(rule substrate.Rule) string {
		var headers []string
		for _, h := range rule.Headers {
			headers = append(headers, fmt.Sprintf("%s=%s<%s,%ds>", h.Header, h.Prefix, strings.Join(h.ActorJWTAudiences, ","), h.ActorJWTSeconds))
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
	want := []string{
		pass(streamHost, 443),
		pass("envoy.legion.example", 443), pass("envoy-listener.legion.example", 443), pass("dispatch.legion.example", 443),
		pass("cipher.legion.example", 443), pass("airlock.legion.example", 443), pass("sessions.legion.example", 6432),
		pass("model-gateway.internal.theorem.dev", 443), pass("github.com", 443),
		route("launcher-token.legion.example", "https://"+streamHost),
		route("model-token.legion.example", config.ModelGatewayAudience),
		route("cipher-token.legion.example", "https://cipher.legion.example"),
		describe(substrate.Rule{Kind: substrate.RuleHTTPS, Hostnames: []string{"storage.googleapis.com"}, Ports: []int32{443}}),
	}
	if !slices.Equal(got, want) {
		t.Fatalf("egress rules:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// Each registry that egress.registries names is a TLS passthrough rule on its own port, after the
// fixed hosts, so a Docker project's dockerd pulls through the gateway unread. The control is the
// same configuration with no registry, whose policy names neither host.
func TestTheEgressPolicyPassesThroughEachImageRegistry(t *testing.T) {
	t.Parallel()
	passes := func(cfg *config.Actors, host string, port int32) bool {
		t.Helper()
		rules, err := egressRules(cfg)
		if err != nil {
			t.Fatal(err)
		}
		return slices.ContainsFunc(rules, func(rule substrate.Rule) bool {
			return rule.Kind == substrate.RuleTLSPassthrough && slices.Equal(rule.Hostnames, []string{host}) && slices.Equal(rule.Ports, []int32{port})
		})
	}
	plain := testActorsConfig()
	if passes(plain, "us-west1-docker.pkg.dev", 443) || passes(plain, "registry.legion.example", 5000) {
		t.Fatalf("control: the policy of a configuration with no registry passes a registry through")
	}
	cfg := testActorsConfig()
	cfg.Egress.Registries = []config.ActorEndpoint{{Host: "us-west1-docker.pkg.dev", Port: 443}, {Host: "registry.legion.example", Port: 5000}}
	if !passes(cfg, "us-west1-docker.pkg.dev", 443) || !passes(cfg, "registry.legion.example", 5000) {
		rules, _ := egressRules(cfg)
		t.Errorf("egress rules %+v, want a TLS passthrough rule for us-west1-docker.pkg.dev:443 and registry.legion.example:5000", rules)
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
