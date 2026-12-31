package config

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
	"k8s.io/apimachinery/pkg/util/validation"
)

// RuntimeActors is the runtime that runs each issue's roles, and the project's controller, in an
// Agent Substrate actor whose PID 1 is `legion launcher --actor`.
const RuntimeActors = "actors"

const (
	actorsKey        = "runtime." + RuntimeActors
	actorsIssuersKey = actorsKey + ".actor_token_issuers[]"
	actorsRoutesKey  = actorsKey + ".token_routes"
	actorsEgressKey  = actorsKey + ".egress"

	// ModelGatewayAudience is the audience of the actor token the model gateway takes, one string
	// on both stacks.
	ModelGatewayAudience = "https://model-gateway.internal.theorem.dev"

	defaultModelGatewayHost = "model-gateway.internal.theorem.dev"
	defaultGitHubHost       = "github.com"
	actorTLSPort            = 443
)

// errActorsNotRun refuses a daemon's start under runtime actors: this release reads and checks the
// block, and no daemon code constructs an actor runtime from it yet.
var errActorsNotRun = errors.New("runtime actors: this release reads and checks runtime.actors, and its daemon runs no actor yet, so it does not start; run runtime kubernetes or tmux until a release that runs actors")

const actorsNotRunWarning = "runtime.actors is read and checked, and this release's daemon refuses to start with it: no daemon code runs actors yet"

// Actors is the `runtime: actors:` block.
type Actors struct {
	// APIAddress is the HTTPS origin of Agent Substrate's control API.
	APIAddress string
	// APIAudience is the audience of the ID token the daemon presents to the control API:
	// APIAddress where the block names none.
	APIAudience string
	// IssueTemplate and ControllerTemplate name the actor templates CI wrote.
	IssueTemplate      string
	ControllerTemplate string
	// WorkerStreamHost is the DNS name of the project's worker stream.
	WorkerStreamHost string
	// ActorTokenIssuers are the issuers whose actor tokens the daemon takes.
	ActorTokenIssuers []ActorTokenIssuer
	// TokenRoutes are the HTTPS origins of the actor-token routes, one for each audience.
	TokenRoutes ActorTokenRoutes
	// Egress names the hosts an actor reaches.
	Egress ActorEgress
}

// LauncherAudience is the audience of the actor token a launcher says hello with: `https://` and
// the worker stream's DNS name, not the stream's wss:// URL.
func (a *Actors) LauncherAudience() string { return "https://" + a.WorkerStreamHost }

// CipherAudience is the audience of the actor token PID 1 keeps for Cipher: the HTTPS origin of
// Cipher's API.
func (a *Actors) CipherAudience() string { return a.Egress.CipherAPI.Origin() }

// ActorTokenIssuer is one actor-token issuer: its https origin, as its tokens' iss claim names it,
// and the PEM bundle of the only roots its discovery and key fetches trust (the system's when
// empty).
type ActorTokenIssuer struct {
	URL    string
	CAFile string
}

// ActorTokenRoutes are the origins of the token routes, each serving the actor token for one
// audience at `<origin>/v1/actor-token`.
type ActorTokenRoutes struct {
	Launcher     string
	ModelGateway string
	Cipher       string
}

// ActorEndpoint is one host an actor reaches, and its port.
type ActorEndpoint struct {
	Host string
	Port int
}

func (e ActorEndpoint) String() string { return net.JoinHostPort(e.Host, strconv.Itoa(e.Port)) }

// Origin is the endpoint's HTTPS origin, which leaves out port 443.
func (e ActorEndpoint) Origin() string {
	if e.Port == actorTLSPort {
		return "https://" + e.Host
	}
	return "https://" + e.String()
}

// ActorEgress names the hosts an actor reaches. SpendRelay's Host is empty where the block names
// none.
type ActorEgress struct {
	EnvoyWSS       ActorEndpoint
	EnvoyListener  ActorEndpoint
	Dispatch       ActorEndpoint
	CipherAPI      ActorEndpoint
	CipherAirlock  ActorEndpoint
	SessionStore   ActorEndpoint
	ModelGateway   ActorEndpoint
	GitHub         ActorEndpoint
	SpendRelay     ActorEndpoint
	GoogleAPIs     []ActorEndpoint
	BuildEndpoints []ActorEndpoint
	GradeEndpoints []ActorEndpoint
}

// Passthrough is every endpoint the egress gateway passes through without reading it.
func (e ActorEgress) Passthrough() []ActorEndpoint {
	hosts := []ActorEndpoint{e.EnvoyWSS, e.EnvoyListener, e.Dispatch, e.CipherAPI, e.CipherAirlock, e.SessionStore, e.ModelGateway, e.GitHub}
	if e.SpendRelay.Host != "" {
		hosts = append(hosts, e.SpendRelay)
	}
	return hosts
}

// Inspected is every endpoint of the egress block that the gateway inspects: the Google APIs and the
// build and grade clusters' endpoints. The token routes are inspected too.
func (e ActorEgress) Inspected() []ActorEndpoint {
	hosts := make([]ActorEndpoint, 0, len(e.GoogleAPIs)+len(e.BuildEndpoints)+len(e.GradeEndpoints))
	hosts = append(hosts, e.GoogleAPIs...)
	hosts = append(hosts, e.BuildEndpoints...)
	return append(hosts, e.GradeEndpoints...)
}

func readActors(value *yaml.Node) (*Actors, error) {
	if value.Kind != yaml.MappingNode {
		return nil, errors.New(actorsKey + " must be a mapping")
	}
	fields, err := describedMembers(value, actorsKey, actorsKey)
	if err != nil {
		return nil, err
	}
	block := &Actors{}
	if block.APIAddress, err = requiredHTTPSOrigin(fields["api_address"], actorsKey+".api_address"); err != nil {
		return nil, err
	}
	if block.APIAudience, err = optionalString(fields["api_audience"], actorsKey+".api_audience"); err != nil {
		return nil, err
	}
	if block.APIAudience == "" {
		block.APIAudience = block.APIAddress
	}
	for _, template := range []struct {
		name   string
		target *string
	}{{"issue_template", &block.IssueTemplate}, {"controller_template", &block.ControllerTemplate}} {
		key := actorsKey + "." + template.name
		if *template.target, err = requiredString(fields[template.name], key, ": CI writes the template, and the daemon makes each actor from it"); err != nil {
			return nil, err
		}
		if len(validation.IsDNS1123Label(*template.target)) != 0 {
			return nil, fmt.Errorf("%s is %q, which is not a template name: a DNS label of at most 63 characters of a-z, 0-9 and `-`", key, *template.target)
		}
	}
	key := actorsKey + ".worker_stream_host"
	if block.WorkerStreamHost, err = requiredString(fields["worker_stream_host"], key, ": the launcher's actor token names it as its audience"); err != nil {
		return nil, err
	}
	if !dnsName(block.WorkerStreamHost) {
		return nil, fmt.Errorf("%s is %q, which is not a DNS name in lowercase with no scheme, port or path: the launcher's audience is https:// and this name", key, block.WorkerStreamHost)
	}
	if block.ActorTokenIssuers, err = readActorTokenIssuers(fields["actor_token_issuers"]); err != nil {
		return nil, err
	}
	if block.TokenRoutes, err = readActorTokenRoutes(fields["token_routes"]); err != nil {
		return nil, err
	}
	if block.Egress, err = readActorEgress(fields["egress"]); err != nil {
		return nil, err
	}
	if err := block.checkHosts(); err != nil {
		return nil, err
	}
	return block, nil
}

func readActorTokenIssuers(value *yaml.Node) ([]ActorTokenIssuer, error) {
	key := actorsKey + ".actor_token_issuers"
	switch {
	case value == nil:
		return nil, errors.New(key + " is required: the daemon takes an actor token only from an issuer it names")
	case value.Kind != yaml.SequenceNode:
		return nil, fmt.Errorf("%s must be an array of issuers, each a mapping with url and an optional ca_file", key)
	case len(value.Content) == 0:
		return nil, errors.New(key + " names no issuer: the daemon takes an actor token only from an issuer it names")
	}
	issuers := make([]ActorTokenIssuer, 0, len(value.Content))
	seen := map[string]bool{}
	for index, entry := range value.Content {
		field := fmt.Sprintf("%s[%d]", key, index)
		if entry.Kind != yaml.MappingNode {
			return nil, fmt.Errorf("%s must be a mapping with url and an optional ca_file", field)
		}
		fields, err := describedMembers(entry, field, actorsIssuersKey)
		if err != nil {
			return nil, err
		}
		var issuer ActorTokenIssuer
		if issuer.URL, err = requiredHTTPSOrigin(fields["url"], field+".url"); err != nil {
			return nil, err
		}
		if seen[issuer.URL] {
			return nil, fmt.Errorf("%s names %s, which an earlier issuer names", field+".url", issuer.URL)
		}
		seen[issuer.URL] = true
		if fields["ca_file"] != nil {
			if issuer.CAFile, err = cleanAbsolutePath(fields["ca_file"], field+".ca_file"); err != nil {
				return nil, err
			}
		}
		issuers = append(issuers, issuer)
	}
	return issuers, nil
}

func readActorTokenRoutes(value *yaml.Node) (ActorTokenRoutes, error) {
	var routes ActorTokenRoutes
	switch {
	case value == nil:
		return routes, errors.New(actorsRoutesKey + " is required: each process in an actor gets its actor token from a route the egress gateway inspects")
	case value.Kind != yaml.MappingNode:
		return routes, errors.New(actorsRoutesKey + " must be a mapping of launcher, model_gateway and cipher to an HTTPS origin each")
	}
	fields, err := describedMembers(value, actorsRoutesKey, actorsRoutesKey)
	if err != nil {
		return routes, err
	}
	seen := map[string]string{}
	for _, route := range []struct {
		name   string
		target *string
	}{{"launcher", &routes.Launcher}, {"model_gateway", &routes.ModelGateway}, {"cipher", &routes.Cipher}} {
		key := actorsRoutesKey + "." + route.name
		if *route.target, err = requiredHTTPSOrigin(fields[route.name], key); err != nil {
			return routes, err
		}
		if other, taken := seen[*route.target]; taken {
			return routes, fmt.Errorf("%s names %s, which %s names too: the gateway puts one audience's token into the requests to one origin", key, *route.target, other)
		}
		seen[*route.target] = key
	}
	return routes, nil
}

func readActorEgress(value *yaml.Node) (ActorEgress, error) {
	var egress ActorEgress
	switch {
	case value == nil:
		return egress, errors.New(actorsEgressKey + " is required: it names every host an actor reaches")
	case value.Kind != yaml.MappingNode:
		return egress, errors.New(actorsEgressKey + " must be a mapping")
	}
	fields, err := describedMembers(value, actorsEgressKey, actorsEgressKey)
	if err != nil {
		return egress, err
	}
	for _, host := range []struct {
		name     string
		target   *ActorEndpoint
		fallback string
	}{
		{"envoy_wss", &egress.EnvoyWSS, ""},
		{"envoy_listener", &egress.EnvoyListener, ""},
		{"dispatch", &egress.Dispatch, ""},
		{"cipher_api", &egress.CipherAPI, ""},
		{"cipher_airlock", &egress.CipherAirlock, ""},
		{"session_store", &egress.SessionStore, ""},
		{"model_gateway", &egress.ModelGateway, defaultModelGatewayHost},
		{"github", &egress.GitHub, defaultGitHubHost},
		{"spend_relay", &egress.SpendRelay, "-"},
	} {
		key := actorsEgressKey + "." + host.name
		raw, err := optionalString(fields[host.name], key)
		if err != nil {
			return egress, err
		}
		switch {
		case raw == "" && host.fallback == "":
			return egress, errors.New(key + " is required: an actor reaches no host its egress policy leaves out")
		case raw == "" && host.fallback == "-":
			continue
		case raw == "":
			raw = host.fallback
		}
		if *host.target, err = parseActorEndpoint(raw, key); err != nil {
			return egress, err
		}
	}
	for _, list := range []struct {
		name   string
		target *[]ActorEndpoint
	}{{"google_apis", &egress.GoogleAPIs}, {"build_endpoints", &egress.BuildEndpoints}, {"grade_endpoints", &egress.GradeEndpoints}} {
		node := fields[list.name]
		if node == nil {
			continue
		}
		key := actorsEgressKey + "." + list.name
		entries, err := readStrings(node, key)
		if err != nil {
			return egress, err
		}
		for index, raw := range entries {
			endpoint, err := parseActorEndpoint(raw, fmt.Sprintf("%s[%d]", key, index))
			if err != nil {
				return egress, err
			}
			if list.name == "google_apis" && !strings.HasSuffix(endpoint.Host, ".googleapis.com") {
				return egress, fmt.Errorf("%s[%d] is %q, which is no host under googleapis.com", key, index, raw)
			}
			*list.target = append(*list.target, endpoint)
		}
	}
	return egress, nil
}

// checkHosts refuses a host that the gateway would both pass through and inspect: an egress rule
// names a host once, with one kind. The worker stream is passed through.
func (a *Actors) checkHosts() error {
	passed := map[string]bool{a.WorkerStreamHost: true}
	for _, endpoint := range a.Egress.Passthrough() {
		passed[endpoint.Host] = true
	}
	inspected := map[string]string{}
	for name, origin := range map[string]string{"launcher": a.TokenRoutes.Launcher, "model_gateway": a.TokenRoutes.ModelGateway, "cipher": a.TokenRoutes.Cipher} {
		u, _ := url.Parse(origin)
		inspected[u.Hostname()] = actorsRoutesKey + "." + name
	}
	for _, endpoint := range a.Egress.Inspected() {
		inspected[endpoint.Host] = actorsEgressKey
	}
	for host, key := range inspected {
		if passed[host] {
			return fmt.Errorf("%s names %s, which the egress gateway also passes through: one host is either inspected or passed through", key, host)
		}
	}
	return nil
}

// requiredHTTPSOrigin reads an https origin, `https://<host>[:port]` with a lowercase DNS name and
// nothing after it, in the canonical form an iss claim or a URL's origin takes.
func requiredHTTPSOrigin(value *yaml.Node, key string) (string, error) {
	raw, err := requiredString(value, key, "")
	if err != nil {
		return "", err
	}
	refused := fmt.Errorf("%s is %q, which is not an HTTPS origin: https://<host>[:port], with a lowercase DNS name and no user, path, query or fragment", key, raw)
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Path != "" || u.RawPath != "" || u.Opaque != "" ||
		u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.Contains(raw, "#") || u.String() != raw || !dnsName(u.Hostname()) {
		return "", refused
	}
	if port := u.Port(); port != "" {
		if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 || strconv.Itoa(n) != port {
			return "", refused
		}
	} else if strings.HasSuffix(u.Host, ":") {
		return "", refused
	}
	return raw, nil
}

// parseActorEndpoint reads `host` or `host:port`, with a lowercase DNS name and port 443 where none
// is named.
func parseActorEndpoint(raw, key string) (ActorEndpoint, error) {
	host, port := raw, actorTLSPort
	if strings.Contains(raw, ":") {
		named, text, err := net.SplitHostPort(raw)
		if err != nil {
			return ActorEndpoint{}, fmt.Errorf("%s is %q, which is not host or host:port", key, raw)
		}
		n, err := strconv.Atoi(text)
		if err != nil || n < 1 || n > 65535 || strconv.Itoa(n) != text {
			return ActorEndpoint{}, fmt.Errorf("%s is %q, whose port is not a number from 1 to 65535", key, raw)
		}
		host, port = named, n
	}
	if !dnsName(host) {
		return ActorEndpoint{}, fmt.Errorf("%s is %q, whose host is not a DNS name in lowercase: an egress rule names an exact host, which the gateway resolves itself", key, raw)
	}
	return ActorEndpoint{Host: host, Port: port}, nil
}

// dnsName is whether host is a lowercase DNS name and not an IP address.
func dnsName(host string) bool {
	return host != "" && net.ParseIP(host) == nil && len(validation.IsDNS1123Subdomain(host)) == 0
}
