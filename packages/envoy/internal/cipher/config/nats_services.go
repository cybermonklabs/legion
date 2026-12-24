package config

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
)

const NATSServicesVariable = "BROKER_NATS_SERVICES"

const NATSFixedWakeRetireVariable = "BROKER_NATS_FIXED_WAKE_RETIRE"

// FixedWakeRetirement names the fixed daemon and issuer selected by the deployment.
// The verified exchange list still has to name this project at connection time.
type FixedWakeRetirement struct{ Project, Issuer string }

// attachFixedWakeRetirements reads project=account=issuer=fixed rows, never subjects.
func attachFixedWakeRetirements(raw string, services []NATSService) error {
	projects := make(map[string]bool)
	for i, row := range strings.Fields(raw) {
		fields := strings.Split(row, "=")
		bad := func(reason string) error {
			return fmt.Errorf("%s entry %d: %s", NATSFixedWakeRetireVariable, i+1, reason)
		}
		if len(fields) != 4 || fields[2] == "" || fields[3] != "fixed" || oauthwire.ValidProjects(fields[:1]) != nil {
			return bad("expected project=ServiceAccount=issuer=fixed")
		}
		project, account, issuer := fields[0], fields[1], fields[2]
		index := slices.IndexFunc(services, func(s NATSService) bool {
			return s.Kind == NATSDaemon && !s.AllProjects && boot.IsPodKind(s.Account.Kind) &&
				s.Account.Address == account && slices.Contains(s.Issuers, issuer)
		})
		if index < 0 {
			return bad("account and issuer need a matching scoped Kubernetes daemon in BROKER_NATS_SERVICES")
		}
		if projects[project] || services[index].WakeRetirement.Project != "" {
			return bad("project or daemon account appears twice")
		}
		projects[project] = true
		services[index].WakeRetirement = FixedWakeRetirement{Project: project, Issuer: issuer}
	}
	return nil
}

type NATSServiceKind string

const (
	NATSDispatch          NATSServiceKind = "dispatch"
	NATSListener          NATSServiceKind = "listener"
	NATSWebhookListener   NATSServiceKind = "webhook-listener"
	NATSIntakeReceiver    NATSServiceKind = "intake-receiver"
	NATSDaemon            NATSServiceKind = "daemon"
	NATSMeasure           NATSServiceKind = "measure"
	NATSJSRead            NATSServiceKind = "jsread"
	NATSProofFrontier     NATSServiceKind = "proof-frontier"
	NATSStepDown          NATSServiceKind = "stepdown"
	NATSOSSVFind          NATSServiceKind = "ossv-find"
	NATSOSSVFindConsumers NATSServiceKind = "ossv-find-consumers"
	NATSOperator          NATSServiceKind = "operator"
	NATSProbe             NATSServiceKind = "probe"
	NATSEdgeListener      NATSServiceKind = "edge-listener"
	NATSTopology          NATSServiceKind = "topology"
	NATSConsumerAge       NATSServiceKind = "consumer-age"
	NATSConsumerDrill     NATSServiceKind = "consumer-drill"
	NATSCaptureRead       NATSServiceKind = "capture-read"
)

var natsServiceMachines = map[NATSServiceKind]bool{
	NATSDispatch: true, NATSListener: true, NATSWebhookListener: true, NATSEdgeListener: true,
	NATSIntakeReceiver: false, NATSDaemon: false, NATSMeasure: false, NATSJSRead: false,
	NATSProofFrontier: false, NATSStepDown: false, NATSOSSVFind: false, NATSOSSVFindConsumers: false,
	NATSOperator: false, NATSProbe: false, NATSTopology: false, NATSConsumerAge: false,
	NATSConsumerDrill: false, NATSCaptureRead: false,
}

func NATSServiceKinds() []NATSServiceKind { return slices.Sorted(maps.Keys(natsServiceMachines)) }

func (kind NATSServiceKind) RequiresKubernetes() bool {
	return kind == NATSProofFrontier || kind == NATSCaptureRead
}

func onlyOne(kind NATSServiceKind) bool {
	return kind == NATSOperator || kind == NATSProbe || kind == NATSProofFrontier || kind == NATSConsumerDrill
}

type NATSService struct {
	Kind           NATSServiceKind
	MachineID      string
	Account        identity.Account
	Issuers        []string
	AllProjects    bool
	Projects       []string
	WakeRetirement FixedWakeRetirement
	Text           string
}

func (s NATSService) Name() string {
	if s.MachineID != "" {
		return string(s.Kind) + "/" + s.MachineID
	}
	return string(s.Kind) + "/" + s.Account.Address
}

func (s NATSService) User() string {
	switch s.Kind {
	case NATSStepDown:
		return natscred.StepDownUser
	case NATSCaptureRead:
		return string(NATSCaptureRead)
	default:
		return natscred.ServiceUser
	}
}

const (
	noMachineID      = "-"
	allProjectsScope = "*"
	exchangeScope    = "-"
)

func ParseNATSServices(raw string, identities boot.Settings) ([]NATSService, error) {
	var services []NATSService
	type asked struct{ user, account string }
	seen := map[asked]string{}
	kinds := map[NATSServiceKind]string{}
	for _, text := range strings.Fields(raw) {
		entry, err := parseNATSService(text, identities)
		if err != nil {
			return nil, err
		}
		key := asked{entry.User(), entry.Account.Address}
		if other, twice := seen[key]; twice {
			return nil, fmt.Errorf("%s names the account %s in both %q and %q; one account connects as one service for each CONNECT user, and both entries are asked for by the user %q, so name it once", NATSServicesVariable, entry.Account.Address, other, text, entry.User())
		}
		if other, twice := kinds[entry.Kind]; twice && onlyOne(entry.Kind) {
			return nil, fmt.Errorf("%s lists a second %s entry, %q, beside %q; a deployment has one %s identity, so list one", NATSServicesVariable, entry.Kind, text, other, entry.Kind)
		}
		seen[key] = text
		kinds[entry.Kind] = text
		services = append(services, entry)
	}
	return services, nil
}

func parseNATSService(text string, identities boot.Settings) (NATSService, error) {
	form := func() error {
		return fmt.Errorf("%s must be <kind>/<machine id or ->/<scope>=<account> entries, scope * or - where allowed, or <KEY>[,<KEY>…] for edge-listener and proof-frontier, the kind one of dispatch, listener, webhook-listener, intake-receiver, edge-listener, daemon, measure, jsread, proof-frontier, stepdown, ossv-find, ossv-find-consumers, topology, consumer-age, consumer-drill, capture-read, operator or probe and the account system:serviceaccount:<namespace>:<name> or google:<service account email>, got %q", NATSServicesVariable, text)
	}
	withAccount, names, named := cutIssuerNames(text)
	head, account, ok := strings.Cut(withAccount, "=")
	if !ok || !named {
		return NATSService{}, form()
	}
	parts := strings.Split(head, "/")
	if len(parts) != 3 {
		return NATSService{}, form()
	}
	entry := NATSService{Kind: NATSServiceKind(parts[0]), Text: text}
	machineID, scope := parts[1], parts[2]
	requiresMachine, known := natsServiceMachines[entry.Kind]
	if !known {
		return NATSService{}, form()
	}
	if requiresMachine {
		if machineID == noMachineID {
			return NATSService{}, fmt.Errorf("%s entry %q names no machine id, which the %s grant is built for", NATSServicesVariable, text, entry.Kind)
		}
		if !natsgrant.ServiceMachineID(machineID) {
			return NATSService{}, fmt.Errorf("%s entry %q names a machine id that is empty or holds a wildcard, a space or a control character", NATSServicesVariable, text)
		}
		if err := bus.CheckListenerMachineID(machineID); err != nil {
			return NATSService{}, fmt.Errorf("%s entry %q names a machine id that %w", NATSServicesVariable, text, err)
		}
		entry.MachineID = machineID
	} else if machineID != noMachineID {
		return NATSService{}, fmt.Errorf("%s entry %q names a machine id, which a %s's grant does not take; write -", NATSServicesVariable, text, entry.Kind)
	}
	switch {
	case entry.Kind == NATSEdgeListener && (scope == allProjectsScope || scope == exchangeScope):
		return NATSService{}, fmt.Errorf("%s entry %q gives an edge listener %s, and an edge listener serves only the projects its entry names: write them as <KEY>[,<KEY>…]", NATSServicesVariable, text, scope)
	case entry.Kind == NATSEdgeListener || entry.Kind == NATSProofFrontier:
		projects, err := serviceProjects(text, scope)
		if err != nil {
			return NATSService{}, err
		}
		entry.Projects = projects
	case scope == allProjectsScope:
		entry.AllProjects = true
	case scope == exchangeScope:
		switch entry.Kind {
		case NATSIntakeReceiver:
			return NATSService{}, fmt.Errorf("%s entry %q scopes the receiver to exchange projects; its stores span all projects, so write *", NATSServicesVariable, text)
		case NATSMeasure:
			return NATSService{}, fmt.Errorf("%s entry %q holds the measurement job to its exchange projects, which its grant cannot be held to: it reads a KV bucket and no project's messages, so write *", NATSServicesVariable, text)
		case NATSJSRead:
			return NATSService{}, fmt.Errorf("%s entry %q holds the JetStream reader to its exchange projects, which its grant cannot be held to: its stream reads list every project's subjects, so write *", NATSServicesVariable, text)
		case NATSStepDown:
			return NATSService{}, fmt.Errorf("%s entry %q holds the leader step-down service to its exchange projects, which its grant cannot be held to: it holds the leader step-down of the notification stream, which serves every project, so write *", NATSServicesVariable, text)
		case NATSOSSVFind:
			return NATSService{}, fmt.Errorf("%s entry %q holds the OSS Verify find-index runner to its exchange projects, which its grant cannot be held to: it names a consumer of the notification stream, which serves every project, so write *", NATSServicesVariable, text)
		case NATSOSSVFindConsumers:
			return NATSService{}, fmt.Errorf("%s entry %q holds the Job that makes the OSS Verify find-index runner's durable to its exchange projects, which its grant cannot be held to: it names a consumer of the notification stream, which serves every project, so write *", NATSServicesVariable, text)
		case NATSTopology:
			return NATSService{}, fmt.Errorf("%s entry %q holds the topology service to its exchange projects, which its grant cannot be held to: it creates and updates streams, and no project scope can hold a stream create, so write *", NATSServicesVariable, text)
		case NATSConsumerAge, NATSConsumerDrill:
			return NATSService{}, fmt.Errorf("%s entry %q holds the %s job to its exchange projects, which its grant cannot be held to: it reads the notification stream, which serves every project, so write *", NATSServicesVariable, text, entry.Kind)
		case NATSCaptureRead:
			return NATSService{}, fmt.Errorf("%s entry %q scopes capture reads to exchange projects; the notification stream serves all projects, so write *", NATSServicesVariable, text)
		case NATSOperator, NATSProbe:
			return NATSService{}, fmt.Errorf("%s entry %q holds the %s to its exchange projects, which its grant cannot be held to: it reaches no project's messages and no project scope can hold a stream create, so write *", NATSServicesVariable, text, entry.Kind)
		}
	default:
		return NATSService{}, form()
	}
	parsed, err := ParseAccount(NATSServicesVariable, text, account)
	if errors.Is(err, boot.ErrAccountForm) {
		return NATSService{}, form()
	}
	if err != nil {
		return NATSService{}, err
	}
	if entry.Kind.RequiresKubernetes() && !boot.IsPodKind(parsed.Kind) {
		return NATSService{}, fmt.Errorf("%s entry %q must name a Kubernetes ServiceAccount", NATSServicesVariable, text)
	}
	entry.Account = parsed
	if entry.Issuers, err = identities.EntryIssuers(parsed, NATSServicesVariable, text, names); err != nil {
		return NATSService{}, err
	}
	return entry, nil
}

func serviceProjects(text, scope string) ([]string, error) {
	projects := strings.Split(scope, ",")
	if len(projects) <= oauthwire.MaxProjects {
		slices.Sort(projects)
	}
	if err := oauthwire.ValidProjects(projects); err != nil {
		return nil, fmt.Errorf("%s entry %q lists projects that are no list of project keys: %w", NATSServicesVariable, text, err)
	}
	return projects, nil
}

func (n NATSCallout) EdgeListeners() []api.EdgeListener {
	var edges []api.EdgeListener
	for _, entry := range n.Services {
		if entry.Kind == NATSEdgeListener {
			edges = append(edges, api.EdgeListener{
				Account: entry.Account, Issuers: slices.Clone(entry.Issuers), Projects: slices.Clone(entry.Projects),
			})
		}
	}
	return edges
}
