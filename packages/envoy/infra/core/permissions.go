package core

import (
	"slices"

	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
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
	return listenerEntry(natsgrant.KindListener, machineID)
}

func WebhookListenerPermissions(machineID string) Permissions {
	return listenerEntry(natsgrant.KindWebhookListener, machineID)
}

func listenerEntry(kind, machineID string) Permissions {
	grant, err := natsgrant.ListenerEntry(kind, machineID, natslayout.StoreAccountWords(), true)
	if err != nil {
		panic("core: a listener's own kind has no grant: " + err.Error())
	}
	return rules(grant)
}

func DispatchDurables() []string {
	return natsgrant.DispatchDurables()
}

func DispatchReservedDurables() []string {
	return natsgrant.DispatchReservedDurables()
}

func DispatchPermissions(machineID string) Permissions {
	return rules(natsgrant.Dispatch(machineID, natslayout.StoreAccountWords()))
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

func overlapsJetStream(entry string) bool {
	return natsgrant.SubjectsOverlap(entry, jsAPIPrefix+">") || natsgrant.SubjectsOverlap(entry, "$JS.ACK.>")
}

func (u User) heldGrant() (Permissions, bool) {
	kept := Permissions{Publish: *u.Publish, Subscribe: *u.Subscribe}
	switch u.Kind {
	case KindSession:
		return u.withDenies(natsgrant.HeldSession()), true
	case KindDaemon:
		return u.withDenies(natsgrant.HeldDaemon()), true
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

func (u User) withDenies(held natsgrant.Permissions) Permissions {
	held.PublishDeny = union(u.Publish.Deny, held.PublishDeny)
	held.SubscribeDeny = union(u.Subscribe.Deny, held.SubscribeDeny)
	return rules(held)
}

func union(first, second []string) []string {
	all := slices.Clone(first)
	for _, entry := range second {
		if !slices.Contains(all, entry) {
			all = append(all, entry)
		}
	}
	return all
}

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
