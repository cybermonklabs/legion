package config

import (
	"errors"
	"fmt"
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

// NATSServicesVariable is the setting ParseNATSServices reads.
const NATSServicesVariable = "BROKER_NATS_SERVICES"

// NATSServiceKind is which kind of service a BROKER_NATS_SERVICES entry names.
type NATSServiceKind string

// The kinds of entry. Dispatch, a listener, the webhook listener, a Legion daemon, the measurement
// job, the JetStream reader (natsgrant.JSRead), the leader step-down service (natsgrant.StepDown),
// the OSS Verify find-index runner (natsgrant.OSSVFind), the Job that makes that runner's
// durable (natsgrant.OSSVFindConsumers), the provisioning Job that applies topology's public
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
// table (natsgrant.Topology), the job that measures the age of ClickHouse's durables' oldest
// unacknowledged messages (natsgrant.ConsumerAge), the consumer drill job (natsgrant.ConsumerDrill),
// an edge listener, the deployment's one operator identity (natsgrant.Operator, of the writer
// hold's phase) and the writer hold's probe (natsgrant.HoldProbe) are services the NATS auth
// service admits by their platform identity, each answered with its kind's grant of natsgrant,
// an edge listener's built for the projects its entry
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// table (natsgrant.Topology), an edge listener, the deployment's one operator identity
// (natsgrant.Operator, of the writer hold's phase) and the writer hold's probe
// (natsgrant.HoldProbe) are services the NATS auth service admits by their platform identity, each
// answered with its kind's grant of natsgrant, an edge listener's built for the projects its entry
=======
// table (natsgrant.Topology), the backup Job that snapshots the table's backed-up stores
// (natsgrant.Backup), an edge listener, the deployment's one operator identity
// (natsgrant.Operator, of the writer hold's phase) and the writer hold's probe
// (natsgrant.HoldProbe) are services the NATS auth service admits by their platform identity, each
// answered with its kind's grant of natsgrant, an edge listener's built for the projects its entry
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
// lists (natsgrant.Edge). The webhook listener is the listener that receives GitHub's webhook (its
// ENVOY_WEBHOOKS names github): its grant is a listener's with GitHub's lane off its publish deny
// (natsgrant.WebhookListener), so it publishes every GitHub event, which a listener's grant
// refuses. An edge listener's grant keeps a listener's deny of Dispatch's lane and GitHub's lane.
// An edge listener's entry is also read for its projects (NATSCallout.EdgeListeners), whether or
// not the broker runs the auth service. The JetStream reader reads every stream's and consumer's
// names and infos and no message; a deployment lists one jsread entry for each account its Legion
// pods run under. The leader step-down service asks the leader of the notification stream, or of
// one of its consumers, to step down, and reads nothing; a deployment lists one stepdown entry for
// each account its step-down command runs under. The OSS Verify find-index runner reads the info
// of its one durable of the notification stream (natsgrant.OSSVFindDurable), pulls its messages
// and acknowledges them, and creates no consumer; the Job that makes that durable creates or
// updates it and reads its info, and a create can read every message a filter subject it names
// admits, and deliver each to a subject of its choosing, so the deployment runs an
// ossv-find-consumers entry's account only in the Job of its apply. The proof-frontier service
// (natsgrant.ProofFrontier) reads only the Dispatch consumer for each project its entry names.
const (
	NATSDispatch        NATSServiceKind = "dispatch"
	NATSListener        NATSServiceKind = "listener"
	NATSWebhookListener NATSServiceKind = "webhook-listener"
	// NATSIntakeReceiver stores webhook deliveries under its private receiver grant.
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
	// NATSTopology is the topology service, the provisioning Job that applies topology's public
	// table: its grant creates and updates only the declared streams and their declared consumers
	// (natsgrant.Topology). A stream create or update carries a configuration of the caller's
	// choosing, whose source or republish can read any stream of the account, so the deployment
	// runs a topology entry's account only in that Job, an account of its own, since it can hold
	// no other entry asked for with the CONNECT user service. Its entry takes no machine id and
	// refuses -; a deployment may list one for each account of its provisioning Job.
	NATSTopology NATSServiceKind = "topology"
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	// NATSConsumerAge is the job that measures the age of the oldest message each of ClickHouse's
	// durables has not acknowledged: its grant reads the info of ClickHouse's durable of each
	// stream and one stored message at a time of each, and nothing else
	// (natsgrant.ConsumerAge). Its entry takes no machine id and refuses -.
	NATSConsumerAge NATSServiceKind = "consumer-age"
	// NATSConsumerDrill is the one identity that runs the notification consumer drill
	// (natsgrant.ConsumerDrill). Its entry takes no machine id and requires *.
	NATSConsumerDrill NATSServiceKind = "consumer-drill"
	// NATSCaptureRead allows a Kubernetes workload to read stored notifications and the state
	// of the notification stream and ClickHouse's consumer (natsgrant.CaptureRead).
	NATSCaptureRead NATSServiceKind = "capture-read"
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
=======
	// NATSBackup is the backup service, the scheduled Job that snapshots every store topology's
	// public table marks for backup (envoy-infra store backup): its grant reads those streams'
	// infos and snapshots them, and changes no stream (natsgrant.Backup). A snapshot sends every
	// message of its stream to a subject its requester names, so the deployment runs a backup
	// entry's account only in that Job. Its entry takes no machine id and refuses -; a deployment
	// may list one for each account of its backup Job.
	NATSBackup NATSServiceKind = "backup"
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
)

// RequiresKubernetes reports whether the service takes only a Kubernetes identity.
func (kind NATSServiceKind) RequiresKubernetes() bool {
	return kind == NATSProofFrontier || kind == NATSCaptureRead
}

// onlyOne reports whether a deployment may list at most one entry of kind.
func onlyOne(kind NATSServiceKind) bool {
	return kind == NATSOperator || kind == NATSProbe || kind == NATSProofFrontier || kind == NATSConsumerDrill
}

// NATSService is one BROKER_NATS_SERVICES entry, as ParseNATSServices reads it at load. It is the
// one reading of an entry: the NATS auth service admits services by it, the broker's API reads the
// edge listeners from it, and every check of Load that asks an entry's kind or account asks it.
type NATSService struct {
	Kind NATSServiceKind
	// MachineID is the machine id the grant is built for, which Dispatch's, a listener's and the
	// webhook listener's name their durable and queue group by, and an edge listener's its durable
	// and its inbox prefix (natsgrant.EdgeInboxPrefix); required for those four kinds and refused
	// for the others.
	MachineID string
	// Account is the platform account whose token the service presents, with its kind: a
	// ServiceAccount subject, or a Google account address.
	Account identity.Account
	// Issuers is the names of the issuers the account's token is taken from, as the identity
	// provider of its kind reads the entry's issuer field (boot.Settings.EntryIssuers): for a
	// Kubernetes account, those the entry names, or the first issuer of BROKER_K8S_OIDC_ISSUER
	// alone where it names none; for a Google account, none.
	Issuers []string
	// AllProjects takes the kind's whole grant. When false, the grant uses Projects for
	// edge-listener and proof-frontier, or the account's exchange projects for other kinds.
	AllProjects bool
	// Projects lists the project keys in an edge-listener or proof-frontier entry, sorted and
	// unique. It is nil when the entry lists no keys.
	Projects []string
	// Text is the entry as the setting gives it, which every refusal naming the entry quotes.
	Text string
}

// Name is the name the user the auth service answers this entry's connections with carries,
// <kind>/<machine id or account>, which a server's connection listing (/connz) reports.
func (s NATSService) Name() string {
	if s.MachineID != "" {
		return string(s.Kind) + "/" + s.MachineID
	}
	return string(s.Kind) + "/" + s.Account.Address
}

// User is the CONNECT user a client sends with its platform token to ask for this entry
// (natscallout.decideService). A dedicated user lets the same account hold this entry and a
// separate entry for the default service user without combining their grants.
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

// noMachineID is how an entry writes a kind that takes no machine id, and allProjectsScope and
// exchangeScope the two scopes an entry of a service takes.
const (
	noMachineID      = "-"
	allProjectsScope = "*"
	exchangeScope    = "-"
)

// ParseNATSServices reads BROKER_NATS_SERVICES: whitespace-separated <kind>/<machine id or ->/<* or
// ->=<account>[=<issuer name>[,<issuer name>…]] entries, in order, where * is the grant whole and
// - means "the projects this account's exchange entry lists", and the account is written as
// BROKER_API_ACCOUNTS writes one (ParseAccount), and so are the names of the issuers its token is
// taken from, which the identity provider of the account's kind, of identities, reads
// (boot.Settings.EntryIssuers). An edge listener's entry writes, in place of * or -, the projects it
// serves, and names its issuers as every other entry does:
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
// edge-listener/<machine id>/<KEY>[,<KEY>…]=<account>[=<issuer name>[,<issuer name>…]]. A
// proof-frontier entry also requires project keys in place of * or -:
// proof-frontier/-/<KEY>[,<KEY>…]=<account>[=<issuer name>[,<issuer name>…]]. It refuses, naming
// the entry: an entry of none of these forms or of an unknown kind, one ending in "=" with no
// issuer name after it among them; a dispatch, listener, webhook-listener or edge-listener entry
// with no machine id, and a daemon, measure, jsread, proof-frontier, stepdown, ossv-find,
// ossv-find-consumers, topology, consumer-age, consumer-drill, capture-read, operator or probe
// entry with one; an empty machine id or one holding a wildcard, a space or a control character
// (natsgrant.ServiceMachineID), and one the listener
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// edge-listener/<machine id>/<KEY>[,<KEY>…]=<account>[=<issuer name>[,<issuer name>…]]. It
// refuses, naming the entry: an entry of none of these forms or of an unknown kind, one ending in
// "=" with no issuer name after it among them; a dispatch, listener, webhook-listener or
// edge-listener entry with no machine id, and a daemon, measure, jsread, stepdown, ossv-find,
// ossv-find-consumers, topology, operator or probe entry with one; an empty machine id, one holding a
// wildcard, a space or a control character (natsgrant.ServiceMachineID), and one the listener
=======
// edge-listener/<machine id>/<KEY>[,<KEY>…]=<account>[=<issuer name>[,<issuer name>…]]. It
// refuses, naming the entry: an entry of none of these forms or of an unknown kind, one ending in
// "=" with no issuer name after it among them; a dispatch, listener, webhook-listener or
// edge-listener entry with no machine id, and a daemon, measure, jsread, stepdown, ossv-find,
// ossv-find-consumers, topology, backup, operator or probe entry with one; an empty machine id, one holding a
// wildcard, a space or a control character (natsgrant.ServiceMachineID), and one the listener
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
// refuses (bus.CheckListenerMachineID: one holding the escape character '%', or whose durable name
// is too long), so the auth service takes every machine id a listener starts with, a dotted one
// among them, whose names the grant escapes as the listener does (bus.ListenerSpelling), an edge
// listener's inbox prefix among them; a measure entry with -, since its grant holds a KV read no
// project scope can hold and it reads no project's messages; a jsread entry with -, since its
// stream reads list every project's subjects and cannot be held to projects; a stepdown entry with
// -, since its grant holds the leader step-down of the notification stream, which serves every
// project, and cannot be held to projects; an ossv-find or ossv-find-consumers entry with -, since
// its grant names a consumer of the notification stream, which serves every project, and cannot be
// held to projects; a topology entry with -, since its grant creates and updates streams, which no
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
// project scope can hold; a consumer-age or consumer-drill entry with -, since its grant reads the
// notification stream, which serves every project; a capture-read entry without * or with a
// non-Kubernetes account; an operator or probe entry with -, since the writer hold and the buckets
// command reach no project's messages and no project scope can hold a stream create; a
// proof-frontier entry with *, -, an empty scope, or a non-Kubernetes account; a second operator,
// probe, proof-frontier or consumer-drill entry, since a deployment has one identity of each; an
// edge listener's entry with * or -; an edge-listener or proof-frontier entry whose projects are no list of at
// most oauthwire.MaxProjects project keys named once each; an account ParseAccount refuses (a
// namespace's default account, a Google default or service-agent account); the issuer names the
// account's provider refuses (one BROKER_K8S_OIDC_ISSUER does not hold, one named twice, one on a
// google: entry, and any while that list is one bare URL or unset); and an account given twice for
// one CONNECT user (User). The same account may have separate entries for each of the users
// service, stepdown and capture-read.
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// project scope can hold; an operator or probe entry with -, since the writer hold and the buckets
// command reach no project's messages and no project scope can hold a stream create; a second
// operator or probe entry, since a deployment has one operator identity and one probe; an edge
// listener's entry with * or -, or whose projects are no list of at most oauthwire.MaxProjects
// project keys named once each; an account ParseAccount refuses (a namespace's default account, a
// Google default or service-agent account); the issuer names the account's provider refuses (one
// BROKER_K8S_OIDC_ISSUER does not hold, one named twice, one on a google: entry, and any while that
// list is one bare URL or unset); and an account given twice for one CONNECT user (User), since one
// account connects as one service for each user: two stepdown entries of one account, or two of
// one account of other kinds, naming both. An account may hold one stepdown entry beside one entry
// of another kind, the user telling them apart. A deployment may list more than one jsread entry
// and more than one stepdown entry, each its own account.
=======
// project scope can hold; a backup entry with -, since its grant snapshots streams that serve every
// project; an operator or probe entry with -, since the writer hold and the buckets
// command reach no project's messages and no project scope can hold a stream create; a second
// operator or probe entry, since a deployment has one operator identity and one probe; an edge
// listener's entry with * or -, or whose projects are no list of at most oauthwire.MaxProjects
// project keys named once each; an account ParseAccount refuses (a namespace's default account, a
// Google default or service-agent account); the issuer names the account's provider refuses (one
// BROKER_K8S_OIDC_ISSUER does not hold, one named twice, one on a google: entry, and any while that
// list is one bare URL or unset); and an account given twice for one CONNECT user (User), since one
// account connects as one service for each user: two stepdown entries of one account, or two of
// one account of other kinds, naming both. An account may hold one stepdown entry beside one entry
// of another kind, the user telling them apart. A deployment may list more than one jsread entry
// and more than one stepdown entry, each its own account.
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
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
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
		return fmt.Errorf("%s must be <kind>/<machine id or ->/<scope>=<account> entries, scope * or - where allowed, or <KEY>[,<KEY>…] for edge-listener and proof-frontier, the kind one of dispatch, listener, webhook-listener, intake-receiver, edge-listener, daemon, measure, jsread, proof-frontier, stepdown, ossv-find, ossv-find-consumers, topology, consumer-age, consumer-drill, capture-read, operator or probe and the account system:serviceaccount:<namespace>:<name> or google:<service account email>, got %q", NATSServicesVariable, text)
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
		return fmt.Errorf("%s must be <kind>/<machine id or ->/<* or ->=<account> entries, an edge-listener entry's projects <KEY>[,<KEY>…] in place of * or -, the kind one of dispatch, listener, webhook-listener, edge-listener, daemon, measure, jsread, stepdown, ossv-find, ossv-find-consumers, topology, operator or probe and the account system:serviceaccount:<namespace>:<name> or google:<service account email>, got %q", NATSServicesVariable, text)
=======
		return fmt.Errorf("%s must be <kind>/<machine id or ->/<* or ->=<account> entries, an edge-listener entry's projects <KEY>[,<KEY>…] in place of * or -, the kind one of dispatch, listener, webhook-listener, edge-listener, daemon, measure, jsread, stepdown, ossv-find, ossv-find-consumers, topology, backup, operator or probe and the account system:serviceaccount:<namespace>:<name> or google:<service account email>, got %q", NATSServicesVariable, text)
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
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
	switch entry.Kind {
	case NATSDispatch, NATSListener, NATSWebhookListener, NATSEdgeListener:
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
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
	case NATSDaemon, NATSMeasure, NATSJSRead, NATSProofFrontier, NATSStepDown, NATSOSSVFind, NATSOSSVFindConsumers, NATSTopology, NATSConsumerAge, NATSConsumerDrill, NATSCaptureRead, NATSOperator, NATSProbe, NATSIntakeReceiver:
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
	case NATSDaemon, NATSMeasure, NATSJSRead, NATSStepDown, NATSOSSVFind, NATSOSSVFindConsumers, NATSTopology, NATSOperator, NATSProbe:
=======
	case NATSDaemon, NATSMeasure, NATSJSRead, NATSStepDown, NATSOSSVFind, NATSOSSVFindConsumers, NATSTopology, NATSBackup, NATSOperator, NATSProbe:
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
		if machineID != noMachineID {
			return NATSService{}, fmt.Errorf("%s entry %q names a machine id, which a %s's grant does not take; write -", NATSServicesVariable, text, entry.Kind)
		}
	default:
		return NATSService{}, form()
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
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
		case NATSConsumerAge, NATSConsumerDrill:
			return NATSService{}, fmt.Errorf("%s entry %q holds the %s job to its exchange projects, which its grant cannot be held to: it reads the notification stream, which serves every project, so write *", NATSServicesVariable, text, entry.Kind)
		case NATSCaptureRead:
			return NATSService{}, fmt.Errorf("%s entry %q scopes capture reads to exchange projects; the notification stream serves all projects, so write *", NATSServicesVariable, text)
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
=======
		case NATSBackup:
			return NATSService{}, fmt.Errorf("%s entry %q holds the backup service to its exchange projects, which its grant cannot be held to: it snapshots streams that serve every project, so write *", NATSServicesVariable, text)
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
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

// serviceProjects reads the explicit scope of an edge-listener or proof-frontier entry:
// comma-separated project keys, sorted and unique, with the same bound as exchange project lists.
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

// EdgeListeners is each edge listener's entry of Services as the broker's API reads it
// (api.Deps.EdgeListeners): the account its platform token names, the issuers that token is taken
// from, and the projects the entry lists, the projects GET /v1/project-repositories answers it
// about. An entry of any other kind is none, whatever projects its own grant reaches.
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
