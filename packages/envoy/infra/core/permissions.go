package core

import (
	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

type Permissions struct {
	Publish, Subscribe Rules
}

func rules(grant natsgrant.Permissions) Permissions {
	return Permissions{
		Publish:   Rules{Allow: grant.Publish, Deny: grant.PublishDeny},
		Subscribe: Rules{Allow: grant.Subscribe, Deny: grant.SubscribeDeny},
	}
}

func WithProtectedConsumerDenies(p Permissions, pc *natsgrant.ProtectedConsumers, owner natsgrant.ConsumerOwner) Permissions {
	return rules(pc.Deny(natsgrant.Permissions{
		Publish: p.Publish.Allow, PublishDeny: p.Publish.Deny,
		Subscribe: p.Subscribe.Allow, SubscribeDeny: p.Subscribe.Deny,
	}, owner))
}

func withFamilyDenies(p Permissions, grant natsgrant.FamilyGrant) Permissions {
	return rules(natsgrant.FamilyDeny(natsgrant.Permissions{
		Publish: p.Publish.Allow, PublishDeny: p.Publish.Deny,
		Subscribe: p.Subscribe.Allow, SubscribeDeny: p.Subscribe.Deny,
	}, grant))
}

func ListenerPermissions(machineID string) Permissions {
	return rules(natsgrant.Listener(machineID))
}

func ListenerHostPermissions(machineID string) Permissions {
	return rules(natsgrant.ListenerHost(machineID))
}

func WebhookListenerHostPermissions(machineID string) Permissions {
	return rules(natsgrant.WebhookListenerHost(machineID))
}

func EdgePermissions(machineID string, projects []string) (Permissions, error) {
	grant, err := natsgrant.Edge(machineID, projects)
	if err != nil {
		return Permissions{}, err
	}
	return rules(grant), nil
}

func DispatchDurables() []string {
	return natsgrant.DispatchDurables()
}

func DispatchReservedDurables() []string {
	return natsgrant.DispatchReservedDurables()
}

func DispatchPermissions(machineID string) Permissions {
	return rules(natsgrant.Dispatch(machineID))
}

func SessionPermissions() Permissions {
	return rules(natsgrant.SessionPattern())
}

func DaemonPermissions() Permissions {
	return rules(natsgrant.Daemon())
}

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

func IntakeReceiverPermissions() Permissions {
	return rules(natsgrant.IntakeReceiver())
}

func ClickHousePermissions() Permissions {
	return rules(natsgrant.ClickHouse())
}
