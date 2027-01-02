package actors

import (
	"fmt"
	"net"
	"net/url"
	"reflect"
	"strconv"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors/substrate"
)

// The egress gateway puts each actor token into the request to its route as the Authorization
// header, `Bearer <token>`: the header agent-infra's actor-token route reads
// (substrate/actortoken/handler.go, branch INFRA-9380/actor-token-routes). Each token lives 600
// seconds, as the spec's network table says.
const (
	tokenHeader  = "Authorization"
	tokenPrefix  = "Bearer "
	tokenSeconds = 600
	maxRules     = 256
	tlsPort      = 443
)

const (
	stsTokenURL        = "https://sts.googleapis.com/v1/token"
	cloudPlatformScope = "https://www.googleapis.com/auth/cloud-platform"
	accessTokenType    = "urn:ietf:params:oauth:token-type:access_token"
)

// egressRules is the egress policy of each actor of the configuration: TLS passthrough to the
// project's worker stream and to each host the roles reach without inspection, an inspected HTTPS
// rule for each token route that puts the actor token of the route's audience into the request,
// with runtime.actors.workloads an inspected HTTPS rule for the workloads cluster's control plane
// that puts a Google access token of the actor, exchanged from its actor token, into the request,
// and an inspected HTTPS rule for each Google API and build and grade endpoint. The actor token that
// the gateway exchanges lives 600 seconds; the gateway reads the exchanged token's lifetime from the
// token exchange's answer.
func egressRules(cfg *config.Actors) ([]substrate.Rule, error) {
	var rules []substrate.Rule
	seen := map[string]substrate.Rule{}
	var conflict error
	add := func(rule substrate.Rule) {
		key := fmt.Sprint(rule.Kind, rule.Hostnames, rule.Ports)
		earlier, taken := seen[key]
		switch {
		case !taken:
			seen[key] = rule
			rules = append(rules, rule)
		case !reflect.DeepEqual(earlier.Headers, rule.Headers) && conflict == nil:
			conflict = fmt.Errorf("actor egress: two rules for %v port %v put different credentials into the requests", rule.Hostnames, rule.Ports)
		}
	}
	passthrough := func(host string, port int) {
		add(substrate.Rule{Kind: substrate.RuleTLSPassthrough, Hostnames: []string{host}, Ports: []int32{int32(port)}})
	}
	passthrough(cfg.WorkerStreamHost, tlsPort)
	for _, endpoint := range cfg.Egress.Passthrough() {
		passthrough(endpoint.Host, endpoint.Port)
	}
	for _, route := range []struct {
		name, origin, audience string
	}{
		{"launcher", cfg.TokenRoutes.Launcher, cfg.LauncherAudience()},
		{"model_gateway", cfg.TokenRoutes.ModelGateway, config.ModelGatewayAudience},
		{"cipher", cfg.TokenRoutes.Cipher, cfg.CipherAudience()},
	} {
		host, port, err := originHost(route.origin)
		if err != nil {
			return nil, fmt.Errorf("actor egress: the %s token route: %w", route.name, err)
		}
		add(substrate.Rule{Kind: substrate.RuleHTTPS, Hostnames: []string{host}, Ports: []int32{int32(port)},
			Headers: []substrate.CredentialHeader{{Header: tokenHeader, Prefix: tokenPrefix,
				ActorJWTAudiences: []string{route.audience}, ActorJWTSeconds: tokenSeconds}}})
	}
	if w := cfg.Workloads; w != nil {
		add(substrate.Rule{Kind: substrate.RuleHTTPS, Hostnames: []string{w.APIEndpoint.Host}, Ports: []int32{int32(w.APIEndpoint.Port)},
			Headers: []substrate.CredentialHeader{{Header: tokenHeader, Prefix: tokenPrefix,
				ActorJWTAudiences: []string{w.ActorJWTAudience()}, ActorJWTSeconds: tokenSeconds,
				TokenExchange: &substrate.TokenExchange{URL: stsTokenURL, Audiences: []string{w.STSAudience()},
					Scopes: []string{cloudPlatformScope}, RequestedTokenType: accessTokenType}}}})
	}
	for _, endpoint := range cfg.Egress.Inspected() {
		add(substrate.Rule{Kind: substrate.RuleHTTPS, Hostnames: []string{endpoint.Host}, Ports: []int32{int32(endpoint.Port)}})
	}
	if conflict != nil {
		return nil, conflict
	}
	if len(rules) > maxRules {
		return nil, fmt.Errorf("actor egress: %d rules, over Agent Substrate's %d", len(rules), maxRules)
	}
	return rules, nil
}

// originHost is the host and port of an HTTPS origin: 443 where it names none.
func originHost(origin string) (string, int, error) {
	u, err := url.Parse(origin)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" {
		return "", 0, fmt.Errorf("%q is not an HTTPS origin", origin)
	}
	if u.Port() == "" {
		return u.Hostname(), tlsPort, nil
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil || port <= 0 || port > 65535 {
		return "", 0, fmt.Errorf("%q names no port number", net.JoinHostPort(u.Hostname(), u.Port()))
	}
	return u.Hostname(), port, nil
}
