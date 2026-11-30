package core

import "github.com/sjawhar/envoy/natsgrant"

// Permissions are one NATS user's publish and subscribe rules, as a User takes them.
type Permissions struct {
	Publish, Subscribe Rules
}

// The sets below are natsgrant's, as the rules a User takes. natsgrant
// (packages/envoy/natsgrant) is the one table of grants, which the auth service also answers
// connections with, so a hub's static user and an admitted connection of the same kind hold the
// same lists; each set's reach is documented there.

// rules wraps a natsgrant grant as the rules of a User: its allow lists, then its deny lists. A hub
// renders each deny list as the user's "deny" list, which nats-server applies after the allow
// list. Every set built on natsgrant's listener grant denies a publish on Dispatch's lane and on
// GitHub's lane, but the lane its own user publishes (the comment on natsgrant's dispatchLane says
// which). Dispatch's set also denies the listener's resume lane. No set has a subscribe deny.
func rules(grant natsgrant.Permissions) Permissions {
	return Permissions{
		Publish:   Rules{Allow: grant.Publish, Deny: grant.PublishDeny},
		Subscribe: Rules{Allow: grant.Subscribe, Deny: grant.SubscribeDeny},
	}
}

// ListenerPermissions is the grant envoy-listener needs as machine machineID (natsgrant.Listener),
// the session consumers' calls included.
func ListenerPermissions(machineID string) Permissions {
	return rules(natsgrant.Listener(machineID))
}

// ListenerHostPermissions is the grant of a listener's own NATS user, one no session shares, as
// machine machineID (natsgrant.ListenerHost): ListenerPermissions and a subscribe to every
// notification topic. HostPermissions stays the set of a user a host's sessions share.
func ListenerHostPermissions(machineID string) Permissions {
	return rules(natsgrant.ListenerHost(machineID))
}

// WebhookListenerHostPermissions is the grant of the user of the listener that receives GitHub's
// webhook (its ENVOY_WEBHOOKS names github), as machine machineID (natsgrant.WebhookListenerHost):
// ListenerHostPermissions with GitHub's lane taken off its publish deny. The set still denies
// Dispatch's lane. A gcp:NatsHub user with listenerMachineId and githubWebhook holds it.
func WebhookListenerHostPermissions(machineID string) Permissions {
	return rules(natsgrant.WebhookListenerHost(machineID))
}

// EdgePermissions is the grant of an edge listener's own NATS user (natsgrant.Edge), or its refusal.
// Like every set built on the listener grant, it denies Dispatch's lane and GitHub's lane.
func EdgePermissions(machineID string, projects []string) (Permissions, error) {
	grant, err := natsgrant.Edge(machineID, projects)
	if err != nil {
		return Permissions{}, err
	}
	return rules(grant), nil
}

// DispatchDurables are the fixed durable consumers of the stream that Dispatch's grant lets it
// bind, beside the listener durable of its machine id (natsgrant.DispatchDurables).
func DispatchDurables() []string {
	return natsgrant.DispatchDurables()
}

// DispatchPermissions is the grant of Dispatch's one NATS user, which envoy-dispatch and the
// envoy-listener beside it share (natsgrant.Dispatch).
func DispatchPermissions(machineID string) Permissions {
	return rules(natsgrant.Dispatch(machineID))
}

// SessionPermissions is the grant any agent session needs, with * for the session id
// (natsgrant.SessionPattern): the user a hub renders for the sessions that share it. Every session
// on that user holds the same set, so one session can read another's relay frames; a session the
// auth service admits holds natsgrant.Session instead, which names its own id alone.
func SessionPermissions() Permissions {
	return rules(natsgrant.SessionPattern())
}

// DaemonPermissions is the grant of the NATS user of project's Legion daemon, which connects with
// its seed (natsgrant.DaemonOfProject), or its refusal of a project that is no project key. It
// allows the info, the create on its one filter, the pull and the acknowledgements of each
// consumer of project's table (natsgrant.DaemonConsumers) alone, the create of each of that
// table's probes, and the delete of each of project's earlier names
// (natsgrant.DaemonEarlierConsumers). It subscribes the public role-lane exceptions and _INBOX.>,
// and denies nothing. It holds no stream call and reaches no consumer of another project or of any
// other client. A gcp:NatsHub or gcp:ClusteredNatsHub user with daemon and daemonProject holds it;
// it serves a daemon of a release that carries cybermonklabs/legion#6234 and no earlier one.
func DaemonPermissions(project string) (Permissions, error) {
	grant, err := natsgrant.DaemonOfProject(project)
	if err != nil {
		return Permissions{}, err
	}
	return rules(grant), nil
}

// HostPermissions is the grant of a host's one NATS user, which its listener and every session on
// the host share (natsgrant.Host).
func HostPermissions(machineID string) Permissions {
	return rules(natsgrant.Host(machineID))
}
