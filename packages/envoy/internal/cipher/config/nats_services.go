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
	"github.com/sjawhar/envoy/natslayout"
)

const NATSServicesVariable = "BROKER_NATS_SERVICES"

type NATSServiceKind string

const (
	NATSDispatch          NATSServiceKind = natsgrant.KindDispatch
	NATSDispatchListener  NATSServiceKind = natsgrant.KindDispatchListener
	NATSListener          NATSServiceKind = natsgrant.KindListener
	NATSWebhookListener   NATSServiceKind = natsgrant.KindWebhookListener
	NATSIntakeReceiver    NATSServiceKind = natsgrant.KindIntakeReceiver
	NATSBrokerWake        NATSServiceKind = natsgrant.KindBrokerWake
	NATSDaemon            NATSServiceKind = natsgrant.KindDaemon
	NATSMeasure           NATSServiceKind = natsgrant.KindMeasure
	NATSJSRead            NATSServiceKind = natsgrant.KindJSRead
	NATSProofFrontier     NATSServiceKind = natsgrant.KindProofFrontier
	NATSStepDown          NATSServiceKind = natsgrant.KindStepDown
	NATSOSSVFind          NATSServiceKind = natsgrant.KindOSSVFind
	NATSOSSVFindConsumers NATSServiceKind = natsgrant.KindOSSVFindConsumers
	NATSOperator          NATSServiceKind = natsgrant.KindOperator
	NATSProbe             NATSServiceKind = natsgrant.KindProbe
	NATSEdgeListener      NATSServiceKind = natsgrant.KindEdgeListener
	NATSTopology          NATSServiceKind = natsgrant.KindTopology
	NATSConsumerAge       NATSServiceKind = natsgrant.KindConsumerAge
	NATSConsumerDrill     NATSServiceKind = natsgrant.KindConsumerDrill
	NATSWakeAdvisories    NATSServiceKind = natsgrant.KindWakeAdvisories
	NATSCatchupStore      NATSServiceKind = natsgrant.KindCatchupStore
	NATSCatchupAnswer     NATSServiceKind = natsgrant.KindCatchupAnswer
	NATSCaptureRead       NATSServiceKind = natsgrant.KindCaptureRead
	NATSRoleService       NATSServiceKind = natsgrant.KindRoleService
	NATSRoleStorage       NATSServiceKind = natsgrant.KindRoleStorage
	NATSAuditRead         NATSServiceKind = natsgrant.KindAuditRead
	NATSAuditDrill        NATSServiceKind = natsgrant.KindAuditDrill
	NATSAuditDrillControl NATSServiceKind = natsgrant.KindAuditDrillControl
	NATSConnectionCut     NATSServiceKind = natsgrant.KindConnectionCut
	NATSSessionMove       NATSServiceKind = natsgrant.KindSessionMove
	NATSFanout            NATSServiceKind = natsgrant.KindFanout
	NATSFanoutAnswer      NATSServiceKind = natsgrant.KindFanoutAnswer
	NATSSessionWatch      NATSServiceKind = natsgrant.KindSessionWatch
	NATSClickHouse        NATSServiceKind = natsgrant.KindClickHouse
	NATSBuckets           NATSServiceKind = natsgrant.KindBuckets
)

var natsServiceMachines = map[NATSServiceKind]bool{
	NATSDispatch: true, NATSDispatchListener: true, NATSListener: true, NATSWebhookListener: true, NATSEdgeListener: true,
	NATSIntakeReceiver: false, NATSDaemon: false, NATSMeasure: false, NATSJSRead: false,
	NATSCatchupStore: false, NATSCatchupAnswer: false, NATSFanout: false, NATSFanoutAnswer: false,
	NATSProofFrontier: false, NATSStepDown: false, NATSOSSVFind: false, NATSOSSVFindConsumers: false,
	NATSOperator: false, NATSProbe: false, NATSTopology: false, NATSConsumerAge: false,
	NATSConsumerDrill: false, NATSWakeAdvisories: false, NATSCaptureRead: false, NATSSessionMove: false, NATSRoleService: false,
	NATSRoleStorage: false, NATSConnectionCut: false,
	NATSAuditRead: false, NATSAuditDrill: false, NATSAuditDrillControl: false,
	NATSBrokerWake: false, NATSSessionWatch: false, NATSClickHouse: false, NATSBuckets: false,
}

func NATSServiceKinds() []NATSServiceKind { return slices.Sorted(maps.Keys(natsServiceMachines)) }

// CheckAccount refuses an account of an identity kind that an entry of this service kind does not take, and
// says what the entry must name. The kinds here need an account that belongs to one program.
func (kind NATSServiceKind) CheckAccount(account identity.Kind) error {
	switch kind {
	case NATSProofFrontier, NATSCaptureRead, NATSAuditRead, NATSAuditDrill, NATSAuditDrillControl, NATSConnectionCut, NATSSessionWatch:
		if !boot.IsPodKind(account) {
			return errors.New("must name a Kubernetes ServiceAccount")
		}
	case NATSCatchupStore, NATSCatchupAnswer, NATSFanout, NATSFanoutAnswer:
		if !boot.IsPodKind(account) && !boot.IsTaskRoleKind(account) {
			return errors.New("must name a Kubernetes ServiceAccount or the AWS role of its tasks")
		}
	}
	return nil
}

func onlyOne(kind NATSServiceKind) bool {
	switch kind {
	case NATSOperator, NATSProbe, NATSProofFrontier, NATSConsumerDrill, NATSFanout, NATSFanoutAnswer, NATSSessionWatch:
		return true
	}
	return false
}

type NATSService struct {
	Kind        NATSServiceKind
	MachineID   string
	Account     identity.Account
	Issuers     []string
	AllProjects bool
	Projects    []string
	Text        string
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
	case NATSCatchupStore:
		return natscred.CatchupStoreUser
	case NATSCatchupAnswer:
		return natscred.CatchupAnswerUser
	case NATSFanout:
		return natscred.FanoutUser
	case NATSFanoutAnswer:
		return natscred.FanoutAnswerUser
	case NATSCaptureRead, NATSAuditDrill, NATSAuditDrillControl, NATSConnectionCut:
		return string(s.Kind)
	case NATSClickHouse:
		return natscred.ClickHouseUser
	case NATSRoleService:
		return natscred.RoleServiceUser
	case NATSRoleStorage:
		return natscred.RoleStorageUser
	default:
		return natscred.ServiceUser
	}
}

func (s NATSService) Users() []string {
	switch s.Kind {
	case NATSOperator:
		return append([]string{natscred.ServiceUser, natscred.HoldCensusUser}, natslayout.OperatorUsers()...)
	case NATSJSRead:
		return append([]string{natscred.ServiceUser}, natslayout.JSReadUsers()...)
	}
	return []string{s.User()}
}

func (s NATSService) HasUser(user string) bool {
	switch s.Kind {
	case NATSOperator:
		return user == natscred.ServiceUser || user == natscred.HoldCensusUser || natslayout.IsOperatorUser(user)
	case NATSJSRead:
		return slices.Contains(s.Users(), user)
	}
	return user == s.User()
}

const (
	noMachineID      = "-"
	allProjectsScope = "*"
	exchangeScope    = "-"
)

func ParseNATSServices(raw string, identities boot.Settings) ([]NATSService, error) {
	return parseNATSServices(raw, identities, func(setting, text, account string) (identity.Account, error) {
		return identities.ParseAccountFor(identity.UseNATS, setting, text, account)
	})
}

type natsAccountParser func(setting, text, account string) (identity.Account, error)

func parseNATSServices(raw string, identities boot.Settings, parseAccount natsAccountParser) ([]NATSService, error) {
	var services []NATSService
	type asked struct{ user, account string }
	seen := map[asked]string{}
	kinds := map[NATSServiceKind]string{}
	edges := map[string]string{}
	entries := strings.Fields(raw)
	for index, text := range entries {
		if bus.HoldsSeed(text) {
			return nil, fmt.Errorf("%s entry %d holds an nkey seed; the value it holds is not printed", NATSServicesVariable, index+1)
		}
	}
	if bus.HoldsSeed(strings.Join(entries, "")) {
		return nil, fmt.Errorf("%s: the entries hold parts of one nkey seed; the values they hold are not printed", NATSServicesVariable)
	}
	for _, text := range entries {
		entry, err := parseNATSService(text, identities, parseAccount)
		if err != nil {
			return nil, err
		}
		users := entry.Users()
		for _, user := range users {
			if other, twice := seen[asked{user, entry.Account.Address}]; twice {
				return nil, fmt.Errorf("%s names the account %s in both %q and %q; one account connects as one service for each CONNECT user, and both entries are asked for by the user %q, so name it once", NATSServicesVariable, entry.Account.Address, other, text, user)
			}
		}
		if other, twice := kinds[entry.Kind]; twice && onlyOne(entry.Kind) {
			return nil, fmt.Errorf("%s lists a second %s entry, %q, beside %q; a deployment has one %s identity, so list one", NATSServicesVariable, entry.Kind, text, other, entry.Kind)
		}
		if entry.Kind == NATSEdgeListener {
			if other, twice := edges[entry.MachineID]; twice {
				return nil, fmt.Errorf("%s gives the machine id %s to both %q and %q; an edge listener's subjects and reply addresses are its machine's own, so each would read the other's answers: give each edge a machine id of its own", NATSServicesVariable, entry.MachineID, other, text)
			}
			edges[entry.MachineID] = text
		}
		for _, user := range users {
			seen[asked{user, entry.Account.Address}] = text
		}
		kinds[entry.Kind] = text
		services = append(services, entry)
	}
	if err := oneFanoutAccount(services); err != nil {
		return nil, err
	}
	return services, nil
}

// RecordServices are the entries of a BROKER_NATS_SERVICES value as natsgrant.ParseProgramRecords judges a
// stack's records by them. It leaves out the issuers that an entry names, because a record may not stand for
// an account of Envoy's own in any cluster, so a caller needs no identity settings.
func RecordServices(raw string) ([]natsgrant.Service, error) {
	entries := strings.Fields(raw)
	for i, text := range entries {
		entries[i], _, _ = cutIssuerNames(text)
	}
	listed, err := parseNATSServices(strings.Join(entries, " "), boot.Settings{}, boot.ParseAccount)
	if err != nil {
		return nil, err
	}
	services := make([]natsgrant.Service, len(listed))
	for i, entry := range listed {
		services[i] = natsgrant.Service{Kind: string(entry.Kind), MachineID: entry.MachineID, Account: entry.Account.Address}
	}
	return services, nil
}

func oneFanoutAccount(services []NATSService) error {
	at := func(kind NATSServiceKind) int {
		return slices.IndexFunc(services, func(entry NATSService) bool { return entry.Kind == kind })
	}
	store, answer := at(NATSFanout), at(NATSFanoutAnswer)
	if store < 0 || answer < 0 {
		return nil
	}
	a, b := services[store], services[answer]
	if a.Account == b.Account && slices.Equal(slices.Sorted(slices.Values(a.Issuers)), slices.Sorted(slices.Values(b.Issuers))) {
		return nil
	}
	return fmt.Errorf("%s names one account or its issuers in %q and others in %q; fan-out signs in as both with its own account, so name the same in both", NATSServicesVariable, a.Text, b.Text)
}

func parseNATSService(text string, identities boot.Settings, parseAccount natsAccountParser) (NATSService, error) {
	form := func() error {
		var kinds []string
		for _, kind := range NATSServiceKinds() {
			kinds = append(kinds, string(kind))
		}
		return fmt.Errorf("%s must be <kind>/<machine id or ->/<scope>=<account> entries, scope * or - where allowed, or <KEY>[,<KEY>…] for edge-listener and proof-frontier, the kind one of %s and the account %s, got %q", NATSServicesVariable, strings.Join(kinds, ", "), strings.Join(boot.AccountForms(), " or "), text)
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
		case NATSRoleService:
			return NATSService{}, fmt.Errorf("%s entry %q scopes the role service to exchange projects; it passes on every project's role sends, so write *", NATSServicesVariable, text)
		case NATSBrokerWake:
			return NATSService{}, fmt.Errorf("%s entry %q scopes broker wakes to exchange projects. A broker wake belongs to no project, so write *", NATSServicesVariable, text)
		case NATSMeasure:
			return NATSService{}, fmt.Errorf("%s entry %q holds the measurement job to its exchange projects, which its grant cannot be held to: it reads a KV bucket and no project's messages, so write *", NATSServicesVariable, text)
		case NATSCatchupStore, NATSCatchupAnswer:
			return NATSService{}, fmt.Errorf("%s entry %q scopes the read service to exchange projects; it serves every project's sessions, so write *", NATSServicesVariable, text)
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
		case NATSClickHouse:
			return NATSService{}, fmt.Errorf("%s entry %q holds the event store's reader to its exchange projects, which its grant cannot be held to: its durables read every project's notifications, so write *", NATSServicesVariable, text)
		case NATSBuckets:
			return NATSService{}, fmt.Errorf("%s entry %q holds the buckets Job to its exchange projects, which its grant cannot be held to: it creates and restores the operator-managed buckets, and no project scope can hold a stream create, so write *", NATSServicesVariable, text)
		case NATSWakeAdvisories:
			return NATSService{}, fmt.Errorf("%s entry %q holds the wake-advisories subscriber to its exchange projects, which its grant cannot be held to: it reads the wakes of every project from the notification stream and watches the readers that %s enrolls, so write *", NATSServicesVariable, text, NATSWakeReadersVariable)
		case NATSCaptureRead:
			return NATSService{}, fmt.Errorf("%s entry %q scopes capture reads to exchange projects; the notification stream serves all projects, so write *", NATSServicesVariable, text)
		case NATSRoleStorage:
			return NATSService{}, fmt.Errorf("%s entry %q holds the role service's storage to its exchange projects, which its grant cannot be held to: its stores keep the roles of every project, so write *", NATSServicesVariable, text)
		case NATSAuditRead:
			return NATSService{}, fmt.Errorf("%s entry %q holds the audit reader to its exchange projects, which its grant cannot be held to: it reads the audit event of every project's JetStream API answers, so write *", NATSServicesVariable, text)
		case NATSAuditDrill, NATSAuditDrillControl:
			return NATSService{}, fmt.Errorf("%s entry %q holds the %s to its exchange projects, which its grant cannot be held to: it names one stream that cannot exist and no project's messages, so write *", NATSServicesVariable, text, entry.Kind)
		case NATSConnectionCut:
			return NATSService{}, fmt.Errorf("%s entry %q holds the login that ends connections to its exchange projects, which its grant cannot be held to: it lists every connection of the hub, so write *", NATSServicesVariable, text)
		case NATSSessionMove:
			return NATSService{}, fmt.Errorf("%s entry %q holds the move tool to its exchange projects, which its entry cannot be held to: a session's mail path belongs to no project, so write *", NATSServicesVariable, text)
		case NATSFanout, NATSFanoutAnswer:
			return NATSService{}, fmt.Errorf("%s entry %q scopes fan-out to exchange projects; it serves every project's sessions, so write *", NATSServicesVariable, text)
		case NATSSessionWatch:
			return NATSService{}, fmt.Errorf("%s entry %q holds the session watch to its exchange projects, which its grant cannot be held to: its durable reads the shared wake subject, which carries every project's wakes, and it reads which projects are private, so write *", NATSServicesVariable, text)
		case NATSOperator, NATSProbe:
			return NATSService{}, fmt.Errorf("%s entry %q holds the %s to its exchange projects, which its grant cannot be held to: it reaches no project's messages and no project scope can hold a stream create, so write *", NATSServicesVariable, text, entry.Kind)
		}
	default:
		return NATSService{}, form()
	}
	parsed, err := parseAccount(NATSServicesVariable, text, account)
	if errors.Is(err, boot.ErrAccountForm) {
		return NATSService{}, form()
	}
	if err != nil {
		return NATSService{}, err
	}
	if err := entry.Kind.CheckAccount(parsed.Kind); err != nil {
		return NATSService{}, fmt.Errorf("%s entry %q %w", NATSServicesVariable, text, err)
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

// SessionMovers are the session-move entries, which api.SessionPaths admits beside the operator.
func (n NATSCallout) SessionMovers() []api.SessionMover {
	var movers []api.SessionMover
	for _, entry := range n.Services {
		if entry.Kind == NATSSessionMove {
			movers = append(movers, api.SessionMover{Account: entry.Account, Issuers: slices.Clone(entry.Issuers)})
		}
	}
	return movers
}
