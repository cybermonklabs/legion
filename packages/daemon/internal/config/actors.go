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

	"github.com/sjawhar/legion/daemon/internal/runtime"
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
	// The rescue placement of one worker class, and one of its tolerations.
	actorsPlacementsKey  = actorsOpsKey + ".rescue_placements.<CLASS>"
	actorsTolerationsKey = actorsPlacementsKey + ".tolerations[]"
	// The old cluster of the project's Agent Sandbox runtime, and its copy pod's placement.
	actorsMoveKey          = actorsKey + ".move_from"
	actorsMovePlacementKey = actorsMoveKey + ".copy_placement"
	// The operator's Oh My Pi model-routes file, which every Oh My Pi start in an actor copies.
	actorsModelRoutesKey = actorsKey + ".model_routes_file"
	// The daemon's login for the project's session database, which it sends with each role start.
	actorsDaemonDSNKey = actorsKey + ".daemon_session_dsn_file"

	// ModelGatewayAudience is the audience of the actor token the model gateway takes, one string
	// on both stacks.
	ModelGatewayAudience = "https://model-gateway.internal.theorem.dev"

	defaultModelGatewayHost = "model-gateway.internal.theorem.dev"
	defaultGitHubHost       = "github.com"
	actorTLSPort            = 443
	actorFixedRoot          = "/var/run/legion"
)

// Actors is the `runtime: actors:` block. APIAddress is the HTTPS origin `https://<host>[:port]`
// of Agent Substrate's control API, which the daemon dials over gRPC with TLS, at port 443 where
// the origin names no port, trusting the system's roots for the certificate of the origin's host.
// APITokenFile holds the bearer token the daemon sends that API with each call, which the daemon
// reads again at each call. IssueTemplate and ControllerTemplate name the actor templates CI wrote.
// WorkerStreamHost is the DNS name of the project's worker stream, which the egress gateway passes
// through. WorkerStreamCAFile is a path inside an actor, which its template provides: the CA bundle
// each role's worker shim trusts for the worker stream. SessionDSNFile is where each role reads the
// session store's login, the actor database login's `postgres://` URL: the actor's launcher has
// role-init write it there, mode 0400, at each start, in a memory filesystem of the role's own over
// the file's directory, which the actor's image makes (the worker image makes
// /var/run/legion/session-store). The file is owned by the role's user: the launcher's uid, which
// every role of the actor maps its own user to. DaemonDSNFile is the file in the daemon's own pod
// that holds that login for the project's own session database: the daemon reads it at each role
// start and sends it with the start. TokenRoutes are the HTTPS origins of the actor-token routes,
// one for each audience, which the gateway inspects, and Egress names the other hosts an actor
// reaches. Env is the operator's plain variables that every role of an actor is told, the model
// route's PI_CONFIG_FILES among them, as runtime.kubernetes.pod.env is a pod's. ModelRoutesFile is
// the file in the daemon's own pod that holds the operator's Oh My Pi model-routes file
// (models.yml), which a pod mounts in Oh My Pi's agent directory: the daemon reads it at boot, and
// each Oh My Pi start in an actor writes its own copy there, with the actor's model-gateway token
// command as each provider's key. Every actors project names it: only Oh My Pi may run the
// architect, so every project runs Oh My Pi whatever worker_backends says.
type Actors struct {
	APIAddress         string
	APITokenFile       string
	IssueTemplate      string
	ControllerTemplate string
	WorkerStreamHost   string
	WorkerStreamCAFile string
	SessionDSNFile     string
	DaemonDSNFile      string
	ModelRoutesFile    string
	ActorTokenIssuers  []ActorTokenIssuer
	TokenRoutes        ActorTokenRoutes
	Egress             ActorEgress
	Env                map[string]string
	// Plugins is the exact pi-legion and pi-envoy pair a stale-plugin relaunch installs into an
	// actor's role; nil installs the pair the release workflow linked into the binary, which
	// `legion start` settles before the daemon reads the block. PluginsFromBinary says the pair
	// came from the binary rather than from the file.
	Plugins           *PluginsConfig
	PluginsFromBinary bool
	// Operators sets up the operator route beside the worker stream; nil serves no route.
	Operators *ActorOperators
	// MoveFrom is the old cluster of the project's Agent Sandbox runtime while the project moves onto
	// actors; nil moves nothing.
	MoveFrom *ActorMoveFrom
}

// ActorMoveFrom is the `runtime: actors: move_from:` block: the cluster where the project's Agent
// Sandboxes ran (Kubeconfig and Context, the daemon's own in-cluster credentials when Kubeconfig is
// empty), their Namespace, the copy pod's image, pinned by digest, and its placement, and the
// directory of the daemon's pod where a disk's copy is unpacked (the system's temporary directory
// when empty).
type ActorMoveFrom struct {
	Kubeconfig    string
	Context       string
	Namespace     string
	CopyImage     string
	CopyPlacement RescuePlacement
	WorkDir       string
}

// ActorOperators is the `runtime: actors: operators:` block: the cluster whose Roles in
// agent-session-control admit each operator's request (Kubeconfig and Context, the daemon's own
// in-cluster credentials when Kubeconfig is empty), which also holds the namespace actor-rescue,
// and a rescue's claim writer and copy. ClaimWriter is the claim writer's HTTPS origin, trusted by
// ClaimWriterCAFile (the system's roots when empty); ClaimTokenFile is the daemon's own token for
// the writer's audience, a projected service account token. RescueImage is the copy pod's image,
// pinned by digest. RescuePlacements are the rescue placements of the worker classes, by class: a
// rescue pod runs where the class of the worker pool its actor last ran on says.
type ActorOperators struct {
	Kubeconfig        string
	Context           string
	ClaimWriter       string
	ClaimWriterCAFile string
	ClaimTokenFile    string
	RescueImage       string
	RescuePlacements  map[string]RescuePlacement
}

// RescuePlacement is where a rescue pod of one worker class runs: exactly the node selector and
// the tolerations of the class's worker nodes, which are the nodes that attach the work volume of
// an actor that ran there.
type RescuePlacement struct {
	NodeSelector map[string]string
	Tolerations  []RescueToleration
}

// RescueToleration is one toleration of a rescue pod, of a taint of the class's worker nodes: its
// operator is Equal.
type RescueToleration struct {
	Key      string
	Operator string
	Value    string
	Effect   string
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
	if fields["api_token_file"] == nil {
		return nil, errors.New(actorsKey + ".api_token_file is required: the daemon sends Agent Substrate's control API the bearer token this file holds with each call")
	}
	if block.APITokenFile, err = cleanAbsolutePath(fields["api_token_file"], actorsKey+".api_token_file"); err != nil {
		return nil, err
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
	for _, file := range []struct {
		name, why, place string
		target           *string
	}{
		{"worker_stream_ca_file", ": it is a path inside the actor, which its template provides, and each role's worker shim trusts only this bundle for the worker stream",
			"inside the actor", &block.WorkerStreamCAFile},
		{"session_dsn_file", ": it is the path inside the actor where the launcher writes the session store's login at each start, and each Oh My Pi and Claude Code start keeps its session in the session store it names",
			"inside the actor", &block.SessionDSNFile},
		{"daemon_session_dsn_file", ": it is the file in the daemon's own pod that holds the actor database login for the project's own session database, which the daemon reads at each role start and sends with it",
			"in the daemon's pod", &block.DaemonDSNFile},
	} {
		key := actorsKey + "." + file.name
		if *file.target, err = requiredString(fields[file.name], key, file.why); err != nil {
			return nil, err
		}
		if !filepath.IsAbs(*file.target) || filepath.Clean(*file.target) != *file.target {
			return nil, fmt.Errorf("%s is %q, which is not a clean absolute path %s", key, *file.target, file.place)
		}
	}
	if dir := filepath.Dir(block.SessionDSNFile); filepath.Dir(dir) != actorFixedRoot {
		return nil, fmt.Errorf("%s.session_dsn_file is %q, which is not a file in a directory of its own directly under %s: role-init mounts a memory filesystem of the role's own over that directory",
			actorsKey, block.SessionDSNFile, actorFixedRoot)
	}
	if fields["model_routes_file"] != nil {
		if block.ModelRoutesFile, err = cleanAbsolutePath(fields["model_routes_file"], actorsModelRoutesKey); err != nil {
			return nil, err
		}
	}
	if block.Env, err = readOperatorEnv(fields["env"], actorsKey+".env",
		"an actor's roles sign in with its actor token, and the block's env carries no credential"); err != nil {
		return nil, err
	}
	if block.Plugins, err = readPlugins(fields["plugins"], actorsPluginsKey); err != nil {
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
	if fields["move_from"] != nil {
		if block.MoveFrom, err = readActorMoveFrom(fields["move_from"]); err != nil {
			return nil, err
		}
	}
	return block, nil
}

func readActorMoveFrom(value *yaml.Node) (*ActorMoveFrom, error) {
	if value.Kind != yaml.MappingNode {
		return nil, errors.New(actorsMoveKey + " must be a mapping")
	}
	fields, err := describedMembers(value, actorsMoveKey, actorsMoveKey)
	if err != nil {
		return nil, err
	}
	block := &ActorMoveFrom{}
	for _, file := range []struct {
		name   string
		target *string
	}{{"kubeconfig", &block.Kubeconfig}, {"work_dir", &block.WorkDir}} {
		if fields[file.name] != nil {
			if *file.target, err = cleanAbsolutePath(fields[file.name], actorsMoveKey+"."+file.name); err != nil {
				return nil, err
			}
		}
	}
	if block.Context, err = optionalString(fields["context"], actorsMoveKey+".context"); err != nil {
		return nil, err
	}
	if block.Context != "" && block.Kubeconfig == "" {
		return nil, errors.New(actorsMoveKey + ".context names a context, and the block names no kubeconfig: in-cluster credentials have no contexts")
	}
	key := actorsMoveKey + ".namespace"
	if block.Namespace, err = requiredString(fields["namespace"], key, ": the project's Sandboxes and their disks are there"); err != nil {
		return nil, err
	}
	if len(validation.IsDNS1123Label(block.Namespace)) != 0 {
		return nil, fmt.Errorf("%s is %q, which is not a namespace", key, block.Namespace)
	}
	key = actorsMoveKey + ".copy_image"
	if block.CopyImage, err = requiredString(fields["copy_image"], key, ": the copy pod reads an old disk with it"); err != nil {
		return nil, err
	}
	if !rescueImageShape.MatchString(block.CopyImage) {
		return nil, fmt.Errorf("%s is %q, which is not pinned by digest (`@sha256:…`)", key, block.CopyImage)
	}
	if placement := fields["copy_placement"]; placement != nil {
		if placement.Kind != yaml.MappingNode {
			return nil, errors.New(actorsMovePlacementKey + " must be a mapping with node_selector and tolerations")
		}
		members, err := describedMembers(placement, actorsMovePlacementKey, actorsMovePlacementKey)
		if err != nil {
			return nil, err
		}
		if block.CopyPlacement.NodeSelector, err = readRescueNodeSelector(members["node_selector"], actorsMovePlacementKey+".node_selector"); err != nil {
			return nil, err
		}
		if members["tolerations"] != nil {
			if block.CopyPlacement.Tolerations, err = readRescueTolerations(members["tolerations"], actorsMovePlacementKey+".tolerations"); err != nil {
				return nil, err
			}
		}
	}
	return block, nil
}

var rescueImageShape = regexp.MustCompile(`^[^[:space:]@]+@sha256:[0-9a-f]{64}$`)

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
	if block.RescuePlacements, err = readRescuePlacements(fields["rescue_placements"]); err != nil {
		return nil, err
	}
	return block, nil
}

// rescueTaintEffects are the effects a toleration of a rescue pod may name: each effect of a taint.
var rescueTaintEffects = []string{"NoSchedule", "PreferNoSchedule", "NoExecute"}

func readRescuePlacements(value *yaml.Node) (map[string]RescuePlacement, error) {
	key := actorsOpsKey + ".rescue_placements"
	switch {
	case value == nil:
		return nil, errors.New(key + " is required: a rescue pod runs only on a worker node of the class its actor last ran on, which attaches the actor's work volume")
	case value.Kind != yaml.MappingNode:
		return nil, fmt.Errorf("%s must be a mapping of worker class to its node_selector and tolerations", key)
	case len(value.Content) == 0:
		return nil, errors.New(key + " names no worker class: a rescue pod runs only on a worker node of the class its actor last ran on")
	}
	placements := make(map[string]RescuePlacement, len(value.Content)/2)
	for i := 0; i+1 < len(value.Content); i += 2 {
		class, entry := value.Content[i].Value, value.Content[i+1]
		field := key + "." + class
		if len(validation.IsDNS1123Label(class)) != 0 {
			return nil, fmt.Errorf("%s names the worker class %q, which is not a DNS label: a worker pool of the class is named the class, or the class and `-`", key, class)
		}
		if _, taken := placements[class]; taken {
			return nil, fmt.Errorf("%s names %s twice", key, class)
		}
		if entry.Kind != yaml.MappingNode {
			return nil, fmt.Errorf("%s must be a mapping with node_selector and tolerations", field)
		}
		fields, err := describedMembers(entry, field, actorsPlacementsKey)
		if err != nil {
			return nil, err
		}
		var placement RescuePlacement
		if placement.NodeSelector, err = readRescueNodeSelector(fields["node_selector"], field+".node_selector"); err != nil {
			return nil, err
		}
		if placement.Tolerations, err = readRescueTolerations(fields["tolerations"], field+".tolerations"); err != nil {
			return nil, err
		}
		placements[class] = placement
	}
	return placements, nil
}

func readRescueNodeSelector(value *yaml.Node, key string) (map[string]string, error) {
	switch {
	case value == nil:
		return nil, errors.New(key + " is required: a rescue pod carries exactly the node selector of its worker class")
	case value.Kind != yaml.MappingNode:
		return nil, fmt.Errorf("%s must be a mapping of node label to its value", key)
	case len(value.Content) == 0:
		return nil, errors.New(key + " names no node label: a rescue pod carries exactly the node selector of its worker class")
	}
	selector := make(map[string]string, len(value.Content)/2)
	for i := 0; i+1 < len(value.Content); i += 2 {
		label, node := value.Content[i].Value, value.Content[i+1]
		if len(validation.IsQualifiedName(label)) != 0 {
			return nil, fmt.Errorf("%s names %q, which is not a node label key", key, label)
		}
		if _, taken := selector[label]; taken {
			return nil, fmt.Errorf("%s names %s twice", key, label)
		}
		labelValue, err := requiredString(node, key+"."+label, ": a node selector matches a label's value")
		if err != nil {
			return nil, err
		}
		if len(validation.IsValidLabelValue(labelValue)) != 0 {
			return nil, fmt.Errorf("%s.%s is %q, which is not a label value", key, label, labelValue)
		}
		selector[label] = labelValue
	}
	return selector, nil
}

func readRescueTolerations(value *yaml.Node, key string) ([]RescueToleration, error) {
	switch {
	case value == nil:
		return nil, errors.New(key + " is required: a rescue pod carries exactly the tolerations of its worker class's taints")
	case value.Kind != yaml.SequenceNode:
		return nil, fmt.Errorf("%s must be an array of tolerations, each a mapping with key, operator, value and effect", key)
	case len(value.Content) == 0:
		return nil, errors.New(key + " names no toleration: a rescue pod carries exactly the tolerations of its worker class's taints")
	}
	tolerations := make([]RescueToleration, 0, len(value.Content))
	for index, entry := range value.Content {
		field := fmt.Sprintf("%s[%d]", key, index)
		if entry.Kind != yaml.MappingNode {
			return nil, fmt.Errorf("%s must be a mapping with key, operator, value and effect", field)
		}
		fields, err := describedMembers(entry, field, actorsTolerationsKey)
		if err != nil {
			return nil, err
		}
		var toleration RescueToleration
		for _, part := range []struct {
			name   string
			target *string
		}{{"key", &toleration.Key}, {"operator", &toleration.Operator}, {"value", &toleration.Value}, {"effect", &toleration.Effect}} {
			if *part.target, err = requiredString(fields[part.name], field+"."+part.name, ": a rescue pod tolerates exactly the taint it names"); err != nil {
				return nil, err
			}
		}
		switch {
		case len(validation.IsQualifiedName(toleration.Key)) != 0:
			return nil, fmt.Errorf("%s.key is %q, which is not a taint key", field, toleration.Key)
		case toleration.Operator != "Equal":
			return nil, fmt.Errorf("%s.operator is %q, not Equal: a rescue pod tolerates exactly the taint's key and value", field, toleration.Operator)
		case len(validation.IsValidLabelValue(toleration.Value)) != 0:
			return nil, fmt.Errorf("%s.value is %q, which is not a taint value", field, toleration.Value)
		case !slices.Contains(rescueTaintEffects, toleration.Effect):
			return nil, fmt.Errorf("%s.effect is %q, which is none of the taint effects %s", field, toleration.Effect, strings.Join(rescueTaintEffects, ", "))
		}
		tolerations = append(tolerations, toleration)
	}
	return tolerations, nil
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
		endpoint := originEndpoint(*route.target)
		if other, taken := seen[endpoint]; taken {
			return routes, fmt.Errorf("%s names %s, which %s names too: the gateway puts one audience's token into the requests to one host and port", key, *route.target, other)
		}
		seen[endpoint] = key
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
	routes := map[string]string{}
	for _, route := range []struct{ name, origin string }{
		{"launcher", a.TokenRoutes.Launcher}, {"model_gateway", a.TokenRoutes.ModelGateway}, {"cipher", a.TokenRoutes.Cipher},
	} {
		u, _ := url.Parse(route.origin)
		inspect(u.Hostname(), actorsRoutesKey+"."+route.name)
		routes[originEndpoint(route.origin)] = actorsRoutesKey + "." + route.name
	}
	for _, endpoint := range a.Egress.Inspected() {
		inspect(endpoint.Host, actorsEgressKey)
		at := net.JoinHostPort(endpoint.Host, strconv.Itoa(endpoint.Port))
		if route, taken := routes[at]; taken {
			return fmt.Errorf("%s names %s, which %s names too: the gateway would put that route's token into every request to it", actorsEgressKey, at, route)
		}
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

func originEndpoint(origin string) string {
	u, _ := url.Parse(origin)
	port := u.Port()
	if port == "" {
		port = strconv.Itoa(actorTLSPort)
	}
	return net.JoinHostPort(u.Hostname(), port)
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

// readOperatorEnv reads a runtime block's `env`: the operator's plain variables, by name, that every
// role of the runtime is told. A credential-shaped name is refused, for the reason credential gives.
func readOperatorEnv(value *yaml.Node, key, credential string) (map[string]string, error) {
	if value == nil {
		return nil, nil
	}
	if value.Kind != yaml.MappingNode {
		return nil, fmt.Errorf("%s must be a mapping of variable to value", key)
	}
	env := map[string]string{}
	for i := 0; i+1 < len(value.Content); i += 2 {
		nameNode, entry := value.Content[i], value.Content[i+1]
		name := nameNode.Value
		if nameNode.Kind != yaml.ScalarNode || !envVarName.MatchString(name) {
			return nil, envNameRefusal(key, i/2+1)
		}
		var text string
		if entry.Kind != yaml.ScalarNode || entry.Tag == "!!null" || entry.Decode(&text) != nil {
			return nil, fmt.Errorf("%s entry %d: its value must be a string", key, i/2+1)
		}
		switch _, twice := env[name]; {
		case twice:
			return nil, fmt.Errorf("%s entry %d names a variable an earlier entry names", key, i/2+1)
		case runtime.HoldsSecretValue(name):
			return nil, fmt.Errorf("%s entry %d sets a credential-shaped variable: %s", key, i/2+1, credential)
		}
		if name == runtime.SpendAttributesVariable {
			if why := spendAttributesRefusal(text); why != "" {
				return nil, fmt.Errorf("%s sets %s to %s: %s", key, name, spendAttributesRule, why)
			}
		}
		env[name] = text
	}
	return env, nil
}

// ListenerPresentsBrokerToken reports whether the daemon presents its own broker token to the Envoy
// listener: it holds no envoy_token_file, and it runs under runtime actors, in its own pod, whose
// identity it trades at the secrets broker.
func (c Config) ListenerPresentsBrokerToken() bool {
	return c.EnvoyTokenFile == "" && c.Runtime.Actors != nil
}
