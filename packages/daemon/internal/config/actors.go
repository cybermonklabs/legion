package config

import (
	"errors"
	"fmt"
	"maps"
	"net"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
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
	actorsOpsKey     = actorsKey + ".operators"
	actorsWorkersKey = actorsKey + ".workers"

	// ModelGatewayAudience is the audience of the actor token the model gateway takes, one string
	// on both stacks.
	ModelGatewayAudience = "https://model-gateway.internal.theorem.dev"

	defaultModelGatewayHost = "model-gateway.internal.theorem.dev"
	defaultGitHubHost       = "github.com"
	actorTLSPort            = 443
)

// Actors is the `runtime: actors:` block. APIAddress is the HTTPS origin `https://<host>[:port]`
// of Agent Substrate's control API, which the daemon dials over gRPC with TLS, at port 443 where
// the origin names no port; APIAudience, the audience of the Google ID token the daemon presents to
// that API, is APIAddress where the block names none. IssueTemplate and ControllerTemplate name the
// actor templates CI wrote. IssueColdTemplate and ControllerColdTemplate name the compatible twin of
// each, a template object with another UID that CI writes beside it: the owner points an actor at
// the other one of the pair to start it cold with its volume (the INFRA-9380 spec's Recovery). Each
// is empty when the block names none, and a cold start that needs it leaves the actor stopped with
// an alert. WorkerStreamHost is the DNS name of the project's worker stream, which
// the egress gateway passes through. WorkerStreamCAFile and SessionDSNFile are paths inside an
// actor, which its template provides: the CA bundle each role's worker shim trusts for the worker
// stream, and the file of the session store's DSN, the actor database login. TokenRoutes are the
// HTTPS origins of the actor-token routes, one for each audience, which the gateway inspects, and
// Egress names the other hosts an actor reaches. Env is the operator's plain variables that every
// role of an actor is told, the model route's PI_CONFIG_FILES among them, as runtime.kubernetes.pod.env
// is a pod's. Workers names the worker cluster that the daemon reads for its actors' recovery; nil
// reads none, so a crashed actor whose save is not confirmed stays stopped with an alert.
type Actors struct {
	APIAddress             string
	APIAudience            string
	IssueTemplate          string
	ControllerTemplate     string
	IssueColdTemplate      string
	ControllerColdTemplate string
	WorkerStreamHost       string
	WorkerStreamCAFile     string
	SessionDSNFile         string
	ActorTokenIssuers      []ActorTokenIssuer
	TokenRoutes            ActorTokenRoutes
	Egress                 ActorEgress
	Env                    map[string]string
	// Operators sets up the operator route beside the worker stream; nil serves no route.
	Operators *ActorOperators
	Workers   *ActorWorkers
}

// ActorWorkers is the `runtime: actors: workers:` block: the Agent Substrate worker cluster whose
// worker pods and nodes the daemon reads and watches, to confirm that a crashed actor's old worker
// stopped and to learn when a worker pod or node goes away (Kubeconfig and Context, the daemon's own
// in-cluster credentials when Kubeconfig is empty), Namespaces, the namespaces of its worker pods,
// and CrashSubscription, the full name of the Pub/Sub subscription to the log sink's topic of
// Agent Substrate's ate.actor.crashed events, empty when the daemon reads none.
type ActorWorkers struct {
	Kubeconfig        string
	Context           string
	Namespaces        []string
	CrashSubscription string
}

// ActorOperators is the `runtime: actors: operators:` block: the cluster whose Roles in
// agent-session-control admit each operator's request (Kubeconfig and Context, the daemon's own
// in-cluster credentials when Kubeconfig is empty), which also holds the namespace actor-rescue,
// and a rescue's claim writer and copy. ClaimWriter is the claim writer's HTTPS origin, trusted by
// ClaimWriterCAFile (the system's roots when empty); ClaimTokenFile is the daemon's own token for
// the writer's audience, a projected service account token. RescueImage is the copy pod's image,
// pinned by digest, and RescueWorkerPool the microVM node pool the pod runs on.
type ActorOperators struct {
	Kubeconfig        string
	Context           string
	ClaimWriter       string
	ClaimWriterCAFile string
	ClaimTokenFile    string
	RescueImage       string
	RescueWorkerPool  string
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

// ActorEndpoint is one host an actor reaches, and its port: 443 where the block names none.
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

// ActorEgress names the hosts an actor reaches.
type ActorEgress struct {
	EnvoyWSS       ActorEndpoint
	EnvoyListener  ActorEndpoint
	Dispatch       ActorEndpoint
	CipherAPI      ActorEndpoint
	CipherAirlock  ActorEndpoint
	SessionStore   ActorEndpoint
	ModelGateway   ActorEndpoint
	GitHub         ActorEndpoint
	GoogleAPIs     []ActorEndpoint
	BuildEndpoints []ActorEndpoint
	GradeEndpoints []ActorEndpoint
}

// Passthrough is every endpoint the egress gateway passes through without reading it.
func (e ActorEgress) Passthrough() []ActorEndpoint {
	return []ActorEndpoint{e.EnvoyWSS, e.EnvoyListener, e.Dispatch, e.CipherAPI, e.CipherAirlock, e.SessionStore, e.ModelGateway, e.GitHub}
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
	for _, template := range []struct {
		name   string
		target *string
		pair   string
	}{{"issue_cold_template", &block.IssueColdTemplate, block.IssueTemplate}, {"controller_cold_template", &block.ControllerColdTemplate, block.ControllerTemplate}} {
		key := actorsKey + "." + template.name
		if *template.target, err = optionalString(fields[template.name], key); err != nil {
			return nil, err
		}
		switch {
		case *template.target == "":
		case len(validation.IsDNS1123Label(*template.target)) != 0:
			return nil, fmt.Errorf("%s is %q, which is not a template name: a DNS label of at most 63 characters of a-z, 0-9 and `-`", key, *template.target)
		case *template.target == template.pair:
			return nil, fmt.Errorf("%s is %q, the template it is the twin of: a cold start needs a template object with another UID", key, *template.target)
		}
	}
	key := actorsKey + ".worker_stream_host"
	if block.WorkerStreamHost, err = requiredString(fields["worker_stream_host"], key, ": the launcher's actor token names it as its audience"); err != nil {
		return nil, err
	}
	if !dnsName(block.WorkerStreamHost) {
		return nil, fmt.Errorf("%s is %q, which is not a DNS name in lowercase with no scheme, port or path: the launcher's audience is https:// and this name", key, block.WorkerStreamHost)
	}
	for _, file := range []struct {
		name, why string
		target    *string
	}{
		{"worker_stream_ca_file", "each role's worker shim trusts only this bundle for the worker stream", &block.WorkerStreamCAFile},
		{"session_dsn_file", "each Oh My Pi and Claude Code start keeps its session in the session store this file names", &block.SessionDSNFile},
	} {
		key := actorsKey + "." + file.name
		if *file.target, err = requiredString(fields[file.name], key, ": it is a path inside the actor, which its template provides, and "+file.why); err != nil {
			return nil, err
		}
		if !filepath.IsAbs(*file.target) || filepath.Clean(*file.target) != *file.target {
			return nil, fmt.Errorf("%s is %q, which is not a clean absolute path inside the actor", key, *file.target)
		}
	}
	if block.Env, err = readOperatorEnv(fields["env"], actorsKey+".env",
		"an actor's roles sign in with its actor token, and the block's env carries no credential"); err != nil {
		return nil, err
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
	if fields["operators"] != nil {
		if block.Operators, err = readActorOperators(fields["operators"]); err != nil {
			return nil, err
		}
	}
	if fields["workers"] != nil {
		if block.Workers, err = readActorWorkers(fields["workers"]); err != nil {
			return nil, err
		}
	}
	return block, nil
}

var subscriptionShape = regexp.MustCompile(`^projects/[a-z][a-z0-9-]{4,28}[a-z0-9]/subscriptions/[A-Za-z][A-Za-z0-9._~%+-]{2,254}$`)

func readActorWorkers(value *yaml.Node) (*ActorWorkers, error) {
	if value.Kind != yaml.MappingNode {
		return nil, errors.New(actorsWorkersKey + " must be a mapping")
	}
	fields, err := describedMembers(value, actorsWorkersKey, actorsWorkersKey)
	if err != nil {
		return nil, err
	}
	block := &ActorWorkers{}
	if fields["kubeconfig"] != nil {
		if block.Kubeconfig, err = cleanAbsolutePath(fields["kubeconfig"], actorsWorkersKey+".kubeconfig"); err != nil {
			return nil, err
		}
	}
	if block.Context, err = optionalString(fields["context"], actorsWorkersKey+".context"); err != nil {
		return nil, err
	}
	if block.Context != "" && block.Kubeconfig == "" {
		return nil, errors.New(actorsWorkersKey + ".context names a context, and the block names no kubeconfig: in-cluster credentials have no contexts")
	}
	key := actorsWorkersKey + ".namespaces"
	if fields["namespaces"] == nil {
		return nil, errors.New(key + " is required: the daemon watches the worker pods in them")
	}
	if block.Namespaces, err = readStrings(fields["namespaces"], key); err != nil {
		return nil, err
	}
	if len(block.Namespaces) == 0 {
		return nil, errors.New(key + " names no namespace: the daemon watches the worker pods in them")
	}
	seen := map[string]bool{}
	for _, namespace := range block.Namespaces {
		if len(validation.IsDNS1123Label(namespace)) != 0 || seen[namespace] {
			return nil, fmt.Errorf("%s names %q, which is not a namespace name, or names it twice", key, namespace)
		}
		seen[namespace] = true
	}
	key = actorsWorkersKey + ".crash_subscription"
	if block.CrashSubscription, err = optionalString(fields["crash_subscription"], key); err != nil {
		return nil, err
	}
	if block.CrashSubscription != "" && !subscriptionShape.MatchString(block.CrashSubscription) {
		return nil, fmt.Errorf("%s is %q, which is not a Pub/Sub subscription's full name, projects/<project>/subscriptions/<subscription>", key, block.CrashSubscription)
	}
	return block, nil
}

var (
	rescueImageShape = regexp.MustCompile(`^[^[:space:]@]+@sha256:[0-9a-f]{64}$`)
	rescuePoolShape  = regexp.MustCompile(`^(substrate|stg)-mvm-(4|8|16)g$`)
)

func readActorOperators(value *yaml.Node) (*ActorOperators, error) {
	if value.Kind != yaml.MappingNode {
		return nil, errors.New(actorsOpsKey + " must be a mapping")
	}
	fields, err := describedMembers(value, actorsOpsKey, actorsOpsKey)
	if err != nil {
		return nil, err
	}
	block := &ActorOperators{}
	for _, file := range []struct {
		name   string
		target *string
	}{{"kubeconfig", &block.Kubeconfig}, {"claim_writer_ca_file", &block.ClaimWriterCAFile}} {
		if fields[file.name] != nil {
			if *file.target, err = cleanAbsolutePath(fields[file.name], actorsOpsKey+"."+file.name); err != nil {
				return nil, err
			}
		}
	}
	if block.Context, err = optionalString(fields["context"], actorsOpsKey+".context"); err != nil {
		return nil, err
	}
	if block.Context != "" && block.Kubeconfig == "" {
		return nil, errors.New(actorsOpsKey + ".context names a context, and the block names no kubeconfig: in-cluster credentials have no contexts")
	}
	if block.ClaimWriter, err = requiredHTTPSOrigin(fields["claim_writer"], actorsOpsKey+".claim_writer"); err != nil {
		return nil, err
	}
	if fields["claim_token_file"] == nil {
		return nil, errors.New(actorsOpsKey + ".claim_token_file is required: the daemon sends the claim writer its own token for the writer's audience")
	}
	if block.ClaimTokenFile, err = cleanAbsolutePath(fields["claim_token_file"], actorsOpsKey+".claim_token_file"); err != nil {
		return nil, err
	}
	key := actorsOpsKey + ".rescue_image"
	if block.RescueImage, err = requiredString(fields["rescue_image"], key, ": a rescue copies an actor's work out with it"); err != nil {
		return nil, err
	}
	if !rescueImageShape.MatchString(block.RescueImage) {
		return nil, fmt.Errorf("%s is %q, which is not pinned by digest (`@sha256:…`)", key, block.RescueImage)
	}
	key = actorsOpsKey + ".rescue_worker_pool"
	if block.RescueWorkerPool, err = requiredString(fields["rescue_worker_pool"], key, ": a rescue pod mounts an actor's work volume only on Agent Substrate's microVM pools"); err != nil {
		return nil, err
	}
	if !rescuePoolShape.MatchString(block.RescueWorkerPool) {
		return nil, fmt.Errorf("%s is %q, which is none of the pools the share's admission lets a rescue pod name (%s)", key, block.RescueWorkerPool, rescuePoolShape)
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
	} {
		key := actorsEgressKey + "." + host.name
		raw, err := optionalString(fields[host.name], key)
		if err != nil {
			return egress, err
		}
		switch {
		case raw == "" && host.fallback == "":
			return egress, errors.New(key + " is required: an actor reaches no host its egress policy leaves out")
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

func (a *Actors) checkHosts() error {
	passed := map[string]bool{a.WorkerStreamHost: true}
	for _, endpoint := range a.Egress.Passthrough() {
		passed[endpoint.Host] = true
	}
	inspected := map[string]string{}
	inspect := func(host, key string) {
		if _, named := inspected[host]; !named {
			inspected[host] = key
		}
	}
	for _, route := range []struct{ name, origin string }{
		{"launcher", a.TokenRoutes.Launcher}, {"model_gateway", a.TokenRoutes.ModelGateway}, {"cipher", a.TokenRoutes.Cipher},
	} {
		u, _ := url.Parse(route.origin)
		inspect(u.Hostname(), actorsRoutesKey+"."+route.name)
	}
	for _, endpoint := range a.Egress.Inspected() {
		inspect(endpoint.Host, actorsEgressKey)
	}
	for _, host := range slices.Sorted(maps.Keys(inspected)) {
		if passed[host] {
			return fmt.Errorf("%s names %s, which the egress gateway also passes through: one host is either inspected or passed through", inspected[host], host)
		}
	}
	return nil
}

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

func dnsName(host string) bool {
	return host != "" && net.ParseIP(host) == nil && len(validation.IsDNS1123Subdomain(host)) == 0
}
