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
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
// list. Every set built on natsgrant's listener grant denies a publish on Dispatch's lane, on
// GitHub's lane and on the CI lane, but the lanes its own user publishes, and Dispatch's set keeps
// the CI lane open too (the comment on natsgrant's dispatchLane says which). Dispatch's set also
// denies the listener's resume lane. Every set built on the listener grant whose subscribe can
// reach the CI lane denies a subscription to it, which no program reads but through JetStream;
// EdgePermissions and DispatchPermissions subscribe no lane subject and carry no such deny.
// HostPermissions and EdgePermissions hold
// no stream's create or update, which the other sets built on the listener grant keep for the
// listener that owns the notification stream.
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// list. Every set built on natsgrant's listener grant denies a publish on Dispatch's lane and on
// GitHub's lane, but the lane its own user publishes (the comment on natsgrant's dispatchLane says
// which). Dispatch's set also denies the listener's resume lane. No set has a subscribe deny.
=======
// list. Every set denies the delete of the catch-up service's durable on the notification stream,
// as every natsgrant grant does. Every set built on natsgrant's listener grant also denies a
// publish on Dispatch's lane and on GitHub's lane, except the lane its own user publishes (the
// comment on natsgrant's dispatchLane says which), and every store-service lane and the CI events
// subjects. Dispatch's set additionally denies the listener's resume lane. No set has a subscribe
// deny.
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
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
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
// ListenerHostPermissions with GitHub's lane and the CI lane taken off its publish deny, and the
// CI events stream's info and create ($JS.API.STREAM.INFO.ENVOY_CI_EVENTS,
// $JS.API.STREAM.CREATE.ENVOY_CI_EVENTS), with the info and creates of each durable topology
// declares on that stream (ClickHouse's, clickhouse-ci), last in its publish. The set still denies
// Dispatch's lane. A gcp:NatsHub user with listenerMachineId and githubWebhook holds it.
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// ListenerHostPermissions with GitHub's lane taken off its publish deny. The set still denies
// Dispatch's lane. A gcp:NatsHub user with listenerMachineId and githubWebhook holds it.
=======
// ListenerHostPermissions with GitHub's lane taken off its publish deny. The set still denies
// Dispatch's lane, every store-service lane and the CI events subjects. A gcp:NatsHub user with
// listenerMachineId and githubWebhook holds it.
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
func WebhookListenerHostPermissions(machineID string) Permissions {
	return rules(natsgrant.WebhookListenerHost(machineID))
}

// EdgePermissions is the grant of an edge listener's own NATS user (natsgrant.Edge), or its refusal.
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
// Like every set built on the listener grant, it denies Dispatch's lane, GitHub's lane and the CI
// lane.
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
// Like every set built on the listener grant, it denies Dispatch's lane and GitHub's lane.
=======
// Like every set built on the listener grant, it denies Dispatch's, GitHub's and store-service
// lanes, and the CI events subjects.
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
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
// envoy-listener beside it share (natsgrant.Dispatch). It denies GitHub's lane and keeps Dispatch's
// lane and the CI lane open.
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

// DaemonPermissions is the NATS grant one Legion daemon needs (natsgrant.Daemon), which the
// daemon's real-NATS proof also reads, so the proof and the hub's rendered user share it.
func DaemonPermissions() Permissions {
	return rules(natsgrant.Daemon())
}

// HostPermissions is the grant of a host's one NATS user, which its listener and every session on
// the host share (natsgrant.Host). It holds no stream's create or update, so its listener owns no
// stream: a listener whose user no session shares makes the notification stream and the buckets
// the host's listener opens.
func HostPermissions(machineID string) Permissions {
	return rules(natsgrant.Host(machineID))
}

// IntakeReceiverPermissions wraps the receiver's one grant for a static NATS user.
func IntakeReceiverPermissions() Permissions {
	return rules(natsgrant.IntakeReceiver())
}
