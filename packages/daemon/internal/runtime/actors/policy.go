package actors

import (
	"fmt"
	"net"
	"net/url"
	"reflect"
	"slices"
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

// The token exchange of Google's workload identity federation, as upstream's egress credential
// injection guide gives it (docs/guides/egress-credential-injection.md, "Google Cloud Workload
// Identity Federation"): the egress gateway posts the actor token to Google's Security Token
// Service for an access token with the cloud-platform scope, which STS requires.
const (
	googleTokenURL   = "https://sts.googleapis.com/v1/token"
	googleScope      = "https://www.googleapis.com/auth/cloud-platform"
	googleAccessType = "urn:ietf:params:oauth:token-type:access_token"
)

// egressRules is the egress policy of each actor of the configuration: TLS passthrough with no header
// to the project's worker stream and to each host the roles reach without inspection (the egress
// block's fixed hosts and each host of its tls_passthrough), an inspected HTTPS rule for each token
// route that puts the actor token of the route's audience into the request, and an inspected HTTPS
// rule for each Google API and build and grade endpoint that puts the Google token of the actor's own
// federated identity into the request.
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
		if slices.Contains(cfg.Egress.TLSPassthrough, endpoint) {
			add(substrate.Rule{Kind: substrate.RuleHTTPS, Hostnames: []string{endpoint.Host}, Ports: []int32{int32(endpoint.Port)},
				Headers: []substrate.CredentialHeader{googleToken(cfg.WorkloadIdentityProvider)}})
			continue
		}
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
	inspected := cfg.Egress.Inspected()
	if len(inspected) > 0 && cfg.WorkloadIdentityProvider == "" {
		return nil, fmt.Errorf("actor egress: %v get the Google token of an exchange at the workload identity provider, and the configuration names none", inspected)
	}
	for _, endpoint := range inspected {
		add(substrate.Rule{Kind: substrate.RuleHTTPS, Hostnames: []string{endpoint.Host}, Ports: []int32{int32(endpoint.Port)},
			Headers: []substrate.CredentialHeader{googleToken(cfg.WorkloadIdentityProvider)}})
	}
	if conflict != nil {
		return nil, conflict
	}
	if len(rules) > maxRules {
		return nil, fmt.Errorf("actor egress: %d rules, over Agent Substrate's %d", len(rules), maxRules)
	}
	return rules, nil
}

// googleToken has the egress gateway mint the actor token for the audience of the workload
// identity provider, `https:` and its full resource name (the provider's default allowed audience),
// exchange it at Google's Security Token Service with the provider's full resource name as the
// audience, and put the access token of the actor's own federated identity that it returns into
// the request's Authorization header. The gateway impersonates no service account: a grant names
// the actor's atespace or the actor. STS ends that token when the actor token expires, so it lives
// at most tokenSeconds.
func googleToken(provider string) substrate.CredentialHeader {
	return substrate.CredentialHeader{Header: tokenHeader, Prefix: tokenPrefix,
		ActorJWTAudiences: []string{"https:" + provider}, ActorJWTSeconds: tokenSeconds,
		TokenExchange: &substrate.TokenExchange{URL: googleTokenURL, Audiences: []string{provider},
			Scopes: []string{googleScope}, RequestedTokenType: googleAccessType}}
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
