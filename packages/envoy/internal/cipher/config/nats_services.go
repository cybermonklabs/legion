package config

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
)

// NATSServicesVariable is the setting ParseNATSServices reads.
const NATSServicesVariable = "BROKER_NATS_SERVICES"

// NATSServiceKind is which kind of service a BROKER_NATS_SERVICES entry names.
type NATSServiceKind string

// The kinds of entry. Dispatch, a listener, the webhook listener, a Legion daemon, the measurement
// job, the JetStream reader (natsgrant.JSRead), the leader step-down service (natsgrant.StepDown),
// the OSS Verify find-index runner (natsgrant.OSSVFind), the Job that makes that runner's
// durable (natsgrant.OSSVFindConsumers), the deployment's one operator identity
// (natsgrant.Operator, of the writer hold's phase) and the writer hold's probe
// (natsgrant.HoldProbe) are services the NATS auth service admits by their platform identity, each
// answered with its kind's grant of natsgrant. The webhook listener is the listener that receives
// GitHub's webhook (its ENVOY_WEBHOOKS names github): its grant is a listener's with GitHub's lane
// off its publish deny (natsgrant.WebhookListener), so it publishes every GitHub event, which a
// listener's grant refuses. The JetStream reader reads every stream's and consumer's names and
// infos and no message; a deployment lists one jsread entry for each account its Legion pods run
// under. The leader step-down service asks the leader of the notification stream, or of one of
// its consumers, to step down, and reads nothing; a deployment lists one stepdown entry for each
// account its step-down command runs under. The OSS Verify find-index runner reads the info of its
// one durable of the notification stream (natsgrant.OSSVFindDurable), pulls its messages and
// acknowledges them, and creates no consumer; the Job that makes that durable creates or updates
// it and reads its info, and a create can read every message a filter subject it names admits,
// and deliver each to a subject of its choosing, so the deployment runs an ossv-find-consumers
// entry's account only in the Job of its apply. A client asks for a stepdown entry with the
// CONNECT user natscred.StepDownUser, and for an entry of every other kind but edge-session with
// natscred.ServiceUser (Asks), so an account may hold one stepdown entry beside one entry of
// another kind.
//
// An edge-session entry names the edge listener of a machine, whose account opens one connection
// for each session that holds a relay socket on it: the auth service admits each such connection
// by the edge's platform identity and the agent token of the caller the socket serves, which it
// asks Dispatch about, with natsgrant.EdgeSession of that token and that session, and nothing of
// any project. Its connections ask for it with the CONNECT user natscred.EdgeSessionUserPrefix and
// the session's id. An edge-listener entry, which named the projects an edge listener served, still
// parses, so a broker starts under a setting that lists one, and the auth service refuses its
// connection: no grant serves an edge listener.
const (
	NATSDispatch          NATSServiceKind = "dispatch"
	NATSListener          NATSServiceKind = "listener"
	NATSWebhookListener   NATSServiceKind = "webhook-listener"
	NATSDaemon            NATSServiceKind = "daemon"
	NATSMeasure           NATSServiceKind = "measure"
	NATSJSRead            NATSServiceKind = "jsread"
	NATSStepDown          NATSServiceKind = "stepdown"
	NATSOSSVFind          NATSServiceKind = "ossv-find"
	NATSOSSVFindConsumers NATSServiceKind = "ossv-find-consumers"
	NATSOperator          NATSServiceKind = "operator"
	NATSProbe             NATSServiceKind = "probe"
	NATSEdgeListener      NATSServiceKind = "edge-listener"
	NATSEdgeSession       NATSServiceKind = "edge-session"
)

// onlyOne reports whether a list may name kind once at most: the deployment has one operator
// identity and one hold probe.
func onlyOne(kind NATSServiceKind) bool { return kind == NATSOperator || kind == NATSProbe }

// NATSService is one BROKER_NATS_SERVICES entry, as ParseNATSServices reads it at load. It is the
// one reading of an entry: the NATS auth service admits services by it, and every check of Load
// that asks an entry's kind or account asks it.
type NATSService struct {
	Kind NATSServiceKind
	// MachineID is the machine id the entry names: the one Dispatch's, a listener's and the webhook
	// listener's grants name their durable and queue group by, and the one an edge session's user
	// is named under (edge-session/<machine id>/<session id>); required for those kinds and for an
	// edge listener's, and refused for the others.
	MachineID string
	// Account is the platform account whose token the service presents, with its kind: a
	// ServiceAccount subject, or a Google account address.
	Account identity.Account
	// AllProjects is the grant whole, the entry written with *; otherwise the projects come from
	// the broker's exchange list for Account. An edge-session entry, written with *, which there
	// means that the entry names no project, sets it false, and so does an edge listener's entry,
	// which names projects in place of * or -: neither entry's grant is held to projects
	// (natsgrant.EdgeSession names none, and no grant serves an edge listener).
	AllProjects bool
	// Text is the entry as the setting gives it, which every refusal naming the entry quotes.
	Text string
}

// Name is the name the user the auth service answers this entry's connections with carries,
// <kind>/<machine id or account>, which a server's connection listing (/connz) reports. An edge
// session's user adds its session's id after it.
func (s NATSService) Name() string {
	if s.MachineID != "" {
		return string(s.Kind) + "/" + s.MachineID
	}
	return string(s.Kind) + "/" + s.Account.Address
}

// Asks reports whether user, the CONNECT user a client sent with its platform token, asks for this
// entry (NATSServiceFor): natscred.StepDownUser for a stepdown entry, natscred.EdgeSessionUserPrefix
// and the session's id for an edge-session entry, each of whose connections sends a user of its
// own session, and natscred.ServiceUser for an entry of every other kind.
func (s NATSService) Asks(user string) bool {
	if s.Kind == NATSEdgeSession {
		return strings.HasPrefix(user, natscred.EdgeSessionUserPrefix)
	}
	return user == s.serviceUser()
}

// serviceUser is the one CONNECT user that asks for an entry of every kind but edge-session:
// natscred.StepDownUser for a stepdown entry and natscred.ServiceUser for the others.
func (s NATSService) serviceUser() string {
	if s.Kind == NATSStepDown {
		return natscred.StepDownUser
	}
	return natscred.ServiceUser
}

// NATSServiceFor is the entry of services a client asks for (Asks) with a platform token of
// account and the CONNECT user user, and false for none. It is the one lookup of an entry, a
// service's and an edge session's alike (natscallout's decideService and decideEdgeSession), and
// at most one entry answers it: ParseNATSServices names an account once for each user, and an
// edge-session entry's account in no other entry but an edge listener's, which no edge session's
// user asks for.
func NATSServiceFor(services []NATSService, account identity.Account, user string) (NATSService, bool) {
	for _, entry := range services {
		if entry.Account == account && entry.Asks(user) {
			return entry, true
		}
	}
	return NATSService{}, false
}

// noMachineID is how an entry writes a kind that takes no machine id, and allProjectsScope and
// exchangeScope the two scopes an entry of a service takes.
const (
	noMachineID      = "-"
	allProjectsScope = "*"
	exchangeScope    = "-"
)

// ParseNATSServices reads BROKER_NATS_SERVICES: whitespace-separated <kind>/<machine id or ->/<* or
// ->=<account> entries, in order, where * is the grant whole and - means "the projects this
// account's exchange entry lists", and the account is written as BROKER_API_ACCOUNTS writes one
// (ParseAccount). An edge session's entry is edge-session/<machine id>/*=<account>, where * means
// the entry names no project. An edge listener's entry writes, in place of * or -, the projects it
// served: edge-listener/<machine id>/<KEY>[,<KEY>…]=<account>; it still parses, and the auth
// service refuses its connection. It refuses, naming the entry: an entry of none of these forms or
// of an unknown kind; a dispatch, listener, webhook-listener, edge-listener or edge-session entry
// with no machine id, and a daemon, measure, jsread, stepdown, ossv-find, ossv-find-consumers,
// operator or probe entry with one; an empty machine id, one holding a wildcard, a space or a
// control character (natsgrant.ServiceMachineID), and one the listener refuses
// (bus.CheckListenerMachineID: one holding the escape character '%', or whose durable name is too
// long), so the auth service takes every machine id a listener starts with, a dotted one among
// them, whose names the grant escapes as the listener does (bus.ListenerDurable,
// bus.ListenerQueue); a measure entry with -, since its grant holds a KV read no project scope can
// hold and it reads no project's messages; a jsread entry with -, since its stream reads list
// every project's subjects and cannot be held to projects; a stepdown entry with -, since its
// grant holds the leader step-down of the notification stream, which serves every project, and
// cannot be held to projects; an ossv-find or ossv-find-consumers entry with -, since its grant
// names a consumer of the notification stream, which serves every project, and cannot be held to
// projects; an operator or probe entry with -, since the writer hold and the buckets command reach
// no project's messages and no project scope can hold a stream create; an edge-session entry with
// any scope but *, since an edge session's grant names no project; a second operator or probe
// entry, since a deployment has one operator identity and one probe; an edge listener's entry with
// * or -, or whose projects are no list of at most oauthwire.MaxProjects project keys named once
// each; an account ParseAccount refuses (a namespace's default account, a Google default or
// service-agent account); an account given twice for one CONNECT user, since one account connects
// as one service for each user: two stepdown entries of one account, or two of one account of
// other kinds, naming both; and an edge-session entry whose account another entry names, but an
// edge listener's, naming both, since the edge's platform token would then connect, as the user
// that other entry answers, with that entry's grant, which no agent token holds to its projects.
// An account may hold one stepdown entry beside one entry of another kind, the user telling them
// apart, and an edge-session entry beside an edge listener's, whose connection the auth service
// refuses. A deployment may list more than one jsread entry and more than one stepdown entry, each
// its own account.
func ParseNATSServices(raw string) ([]NATSService, error) {
	var services []NATSService
	type asked struct{ user, account string }
	seen := map[asked]string{}
	kinds := map[NATSServiceKind]string{}
	// named is the first entry of each account but an edge listener's, which an edge-session
	// entry of that account is refused beside.
	named := map[string]NATSService{}
	for _, text := range strings.Fields(raw) {
		entry, err := parseNATSService(text)
		if err != nil {
			return nil, err
		}
		account := entry.Account.Address
		if entry.Kind != NATSEdgeListener {
			if other, twice := named[account]; twice && (entry.Kind == NATSEdgeSession || other.Kind == NATSEdgeSession) {
				return nil, fmt.Errorf("%s names the account %s in both %q and %q; an edge-session entry's account is the public edge's, whose platform token would connect as the other entry's service with its grant, which no agent token holds to its projects, so give the edge an account of its own", NATSServicesVariable, account, other.Text, text)
			}
			if _, twice := named[account]; !twice {
				named[account] = entry
			}
		}
		if entry.Kind != NATSEdgeSession {
			key := asked{entry.serviceUser(), account}
			if other, twice := seen[key]; twice {
				return nil, fmt.Errorf("%s names the account %s in both %q and %q; one account connects as one service for each CONNECT user, and both entries are asked for by the user %q, so name it once", NATSServicesVariable, account, other, text, entry.serviceUser())
			}
			seen[key] = text
		}
		if other, twice := kinds[entry.Kind]; twice && onlyOne(entry.Kind) {
			return nil, fmt.Errorf("%s lists a second %s entry, %q, beside %q; a deployment has one %s identity, so list one", NATSServicesVariable, entry.Kind, text, other, entry.Kind)
		}
		kinds[entry.Kind] = text
		services = append(services, entry)
	}
	return services, nil
}

func parseNATSService(text string) (NATSService, error) {
	form := func() error {
		return fmt.Errorf("%s must be <kind>/<machine id or ->/<* or ->=<account> entries, an edge-listener entry's projects <KEY>[,<KEY>…] in place of * or -, the kind one of dispatch, listener, webhook-listener, edge-listener, edge-session, daemon, measure, jsread, stepdown, ossv-find, ossv-find-consumers, operator or probe and the account system:serviceaccount:<namespace>:<name> or google:<service account email>, got %q", NATSServicesVariable, text)
	}
	head, account, ok := strings.Cut(text, "=")
	if !ok {
		return NATSService{}, form()
	}
	parts := strings.Split(head, "/")
	if len(parts) != 3 {
		return NATSService{}, form()
	}
	entry := NATSService{Kind: NATSServiceKind(parts[0]), Text: text}
	machineID, scope := parts[1], parts[2]
	switch entry.Kind {
	case NATSDispatch, NATSListener, NATSWebhookListener, NATSEdgeListener, NATSEdgeSession:
		if machineID == noMachineID {
			return NATSService{}, fmt.Errorf("%s entry %q names no machine id, which the %s entry needs", NATSServicesVariable, text, entry.Kind)
		}
		if !natsgrant.ServiceMachineID(machineID) {
			return NATSService{}, fmt.Errorf("%s entry %q names a machine id that is empty or holds a wildcard, a space or a control character", NATSServicesVariable, text)
		}
		if err := bus.CheckListenerMachineID(machineID); err != nil {
			return NATSService{}, fmt.Errorf("%s entry %q names a machine id that %w", NATSServicesVariable, text, err)
		}
		entry.MachineID = machineID
	case NATSDaemon, NATSMeasure, NATSJSRead, NATSStepDown, NATSOSSVFind, NATSOSSVFindConsumers, NATSOperator, NATSProbe:
		if machineID != noMachineID {
			return NATSService{}, fmt.Errorf("%s entry %q names a machine id, which a %s's grant does not take; write -", NATSServicesVariable, text, entry.Kind)
		}
	default:
		return NATSService{}, form()
	}
	switch {
	case entry.Kind == NATSEdgeListener:
		if err := checkEdgeProjects(text, scope); err != nil {
			return NATSService{}, err
		}
	case entry.Kind == NATSEdgeSession && scope != allProjectsScope:
		return NATSService{}, fmt.Errorf("%s entry %q gives an edge session %s, and an edge session's grant names no project: its connections serve the projects Dispatch answers each caller's agent token sees, so write *", NATSServicesVariable, text, scope)
	case entry.Kind == NATSEdgeSession:
		// * names no project here, so the entry is held to none: AllProjects stays false.
	case scope == allProjectsScope:
		entry.AllProjects = true
	case scope == exchangeScope:
		switch entry.Kind {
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
	entry.Account = parsed
	return entry, nil
}

// checkEdgeProjects reads an edge-listener entry's scope: project keys separated by commas, at
// most oauthwire.MaxProjects, each named once, with * and - refused. Edge-listener entries keep
// their load-time checks, this one, the issuer rule of Load and the no-service rule of
// loadNATSCallout, so a setting that loads today still loads; the auth service refuses their
// connections, and nothing reads the projects.
func checkEdgeProjects(text, scope string) error {
	if scope == allProjectsScope || scope == exchangeScope {
		return fmt.Errorf("%s entry %q gives an edge listener %s, and an edge-listener entry's scope is a list of project keys: write them as <KEY>[,<KEY>…]", NATSServicesVariable, text, scope)
	}
	projects := strings.Split(scope, ",")
	slices.Sort(projects)
	if err := oauthwire.ValidProjects(projects); err != nil {
		return fmt.Errorf("%s entry %q lists projects that are no list of project keys: %w", NATSServicesVariable, text, err)
	}
	return nil
}
