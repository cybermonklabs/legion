package core

import "github.com/sjawhar/envoy/natsgrant"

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

func WithFamilyDenies(p Permissions, grant natsgrant.FamilyGrant) Permissions {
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

func IntakeReceiverPermissions() Permissions {
	return rules(natsgrant.IntakeReceiver())
}

func ClickHousePermissions() Permissions {
	return rules(natsgrant.ClickHouse())
}
