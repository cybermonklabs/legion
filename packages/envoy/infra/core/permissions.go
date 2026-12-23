package core

import (
	"slices"

	"github.com/sjawhar/envoy/natsgrant"
)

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
// list. Every set built on natsgrant's listener grant denies a publish on Dispatch's lane, on
// GitHub's lane and on the CI lane, but the lanes its own user publishes, and Dispatch's set keeps
// the CI lane open too (the comment on natsgrant's dispatchLane says which). Dispatch's set also
// denies the listener's resume lane. Every set built on the listener grant whose subscribe can
// reach the CI lane denies a subscription to it, which no program reads but through JetStream;
// EdgePermissions and DispatchPermissions subscribe no lane subject and carry no such deny.
// HostPermissions and EdgePermissions hold
// no stream's create or update, which the other sets built on the listener grant keep for the
// listener that owns the notification stream.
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
// ListenerHostPermissions with GitHub's lane and the CI lane taken off its publish deny, and the
// CI events stream's info and create ($JS.API.STREAM.INFO.ENVOY_CI_EVENTS,
// $JS.API.STREAM.CREATE.ENVOY_CI_EVENTS), with the info and creates of each durable topology
// declares on that stream (ClickHouse's, clickhouse-ci), last in its publish. The set still denies
// Dispatch's lane. A gcp:NatsHub user with listenerMachineId and githubWebhook holds it.
func WebhookListenerHostPermissions(machineID string) Permissions {
	return rules(natsgrant.WebhookListenerHost(machineID))
}

// EdgePermissions is the grant of an edge listener's own NATS user (natsgrant.Edge), or its refusal.
// Like every set built on the listener grant, it denies Dispatch's lane, GitHub's lane and the CI
// lane.
func EdgePermissions(machineID string, projects []string) (Permissions, error) {
	grant, err := natsgrant.Edge(machineID, projects)
	if err != nil {
		return Permissions{}, err
	}
	return rules(grant), nil
}

// DispatchDurables are the fixed stream consumers whose Dispatch grant includes deletion
// (natsgrant.DispatchDurables). The merge bot's runner durable is not one of them: mergebot's
// TestRunnerConsumerUsesDispatchGrantWithoutDelete fails when it is. Nor is the CI intake's
// dispatch-ci, which Dispatch never deletes.
func DispatchDurables() []string {
	return natsgrant.DispatchDurables()
}

// DispatchReservedDurables are every fixed durable Dispatch binds, which a hub reserves for one
// Dispatch user: DispatchDurables and the two it never deletes (natsgrant.DispatchReservedDurables).
func DispatchReservedDurables() []string {
	return natsgrant.DispatchReservedDurables()
}

// DispatchPermissions is the grant of Dispatch's one NATS user, which envoy-dispatch and the
// envoy-listener beside it share (natsgrant.Dispatch). It keeps Dispatch's lane, GitHub's lane and
// the CI lane open, and denies both stream barriers and the listener's resume lane alone.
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

// overlapsJetStream reports whether some subject matches both entry and the JetStream API's
// requests or the acknowledgements (natsgrant.SubjectsOverlap): a publish of either can have the
// server store an answer on a reply subject of the publisher's choosing.
func overlapsJetStream(entry string) bool {
	return natsgrant.SubjectsOverlap(entry, jsAPIPrefix+">") || natsgrant.SubjectsOverlap(entry, "$JS.ACK.>")
}

// heldGrant is u's grant in the held render, which replaces the grant of each static writer with
// no stop path for a hold's length: the session user's natsgrant.HeldSession, a daemon's
// natsgrant.HeldDaemon, and natsgrant.HeldAPI of the rules of an explicit permissions user whose
// publish allow overlaps the JetStream API or the acknowledgements (overlapsJetStream, so an allow
// of > is one). A listener's, a host's and Dispatch's users, which servingHold or their supervisor
// stops, keep theirs, as does a permissions user that overlaps neither. A clickHouse user keeps its
// grant too, natsgrant.ClickHouse, which the auth service gives the same reader's callout
// credential in every phase, held included. It is false for a kind the held render does not know,
// "" among them, whose stop path it cannot tell.
func (u User) heldGrant() (Permissions, bool) {
	kept := Permissions{Publish: *u.Publish, Subscribe: *u.Subscribe}
	switch u.Kind {
	case KindSession:
		return rules(natsgrant.HeldSession()), true
	case KindDaemon:
		return rules(natsgrant.HeldDaemon()), true
	case KindPermissions:
		if !slices.ContainsFunc(u.Publish.Allow, overlapsJetStream) {
			return kept, true
		}
		return rules(natsgrant.HeldAPI(natsgrant.Permissions{
			Publish: u.Publish.Allow, PublishDeny: u.Publish.Deny,
			Subscribe: u.Subscribe.Allow, SubscribeDeny: u.Subscribe.Deny,
		})), true
	case KindListener, KindListenerHost, KindHost, KindDispatch, KindClickHouse:
		return kept, true
	}
	return Permissions{}, false
}

// withHeldGrants is a with each keyed user holding its held grant (heldGrant) when Held is set,
// else a as it is; a pending user is never rendered, so it keeps none. It refuses, as an
// InputError naming heldRender, a keyed user whose kind the held render does not know, naming the
// user, for an authorization validated returns.
func (a Authorization) withHeldGrants() (Authorization, error) {
	if !a.Held {
		return a, nil
	}
	users := slices.Clone(a.Users)
	for i, u := range users {
		if u.NKey == "" {
			continue
		}
		grant, ok := u.heldGrant()
		if !ok {
			return Authorization{}, InputErrorf("heldRender", "heldRender: %s %q has kind %q, which the held render does not know, so it cannot tell whether the user has a stop path", u.label(i), u.Name, u.Kind)
		}
		users[i].Publish, users[i].Subscribe = &grant.Publish, &grant.Subscribe
	}
	a.Users = users
	return a, nil
}

// IntakeReceiverPermissions wraps the receiver's one grant for a static NATS user.
func IntakeReceiverPermissions() Permissions {
	return rules(natsgrant.IntakeReceiver())
}

// ClickHousePermissions is the grant of the event store's NATS reader, Redpanda Connect, as a
// static user holds it (natsgrant.ClickHouse): the info, pull and acknowledgements of ClickHouse's
// two durables, clickhouse-notifications and clickhouse-ci, and every reply inbox. It holds no
// consumer create, so each durable must exist before the reader binds it. A gcp:NatsHub or
// gcp:ClusteredNatsHub user with clickHouse holds it; the auth service answers the reader's
// broker-minted credential with the same grant.
func ClickHousePermissions() Permissions {
	return rules(natsgrant.ClickHouse())
}
