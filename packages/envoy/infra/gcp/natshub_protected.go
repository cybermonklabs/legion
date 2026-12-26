package gcp

import (
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/nats"
	"github.com/sjawhar/envoy/natsgrant"
)

func protectedOwner(kind core.UserKind, machine string, webhook bool) natsgrant.ConsumerOwner {
	switch kind {
	case core.KindHost:
		return natsgrant.ListenerPairOwner(machine)
	case core.KindListenerHost, core.KindListener:
		if webhook {
			return natsgrant.WebhookListenerOwner(machine)
		}
		return natsgrant.SessionListenerOwner(machine)
	case core.KindDispatch:
		return natsgrant.DispatchOwner(machine)
	case core.KindDaemon:
		return natsgrant.DaemonOwner()
	case core.KindClickHouse:
		return natsgrant.ClickHouseOwner()
	}
	return natsgrant.ConsumerOwner{}
}

func withProtectedConsumers(auth core.Authorization, args *nats.ProtectedConsumersArgs, users []NATSUserArgs, listener *listenerUser) (core.Authorization, error) {
	pc, err := args.Resolve()
	if err != nil {
		return core.Authorization{}, err
	}
	if pc != nil {
		listed := pc.ListenerMachineIDs()
		check := func(id, where string) error {
			if !slices.Contains(listed, id) {
				return core.InputErrorf("protectedConsumers.listenerMachineIds", "protectedConsumers.listenerMachineIds must include %s's machine id %q", where, id)
			}
			return nil
		}
		for i, u := range users {
			kind, _ := selectedUserKind(fmt.Sprintf("users[%d]", i), u)
			if kind.id != nil && (kind.kind == core.KindListenerHost || kind.kind == core.KindDispatch) {
				if err := check(*kind.id, fmt.Sprintf("users[%d].%s", i, kind.input)); err != nil {
					return core.Authorization{}, err
				}
			}
		}
		if listener != nil {
			if err := check(listener.machineID, listener.path); err != nil {
				return core.Authorization{}, err
			}
		}
	}
	auth.Protected, auth.FamilyDenies = pc, true
	return auth, nil
}

func protectedConsumersSeedFields(p *nats.ProtectedConsumersArgs) []struct{ path, value string } {
	if p == nil {
		return nil
	}
	fields := make([]struct{ path, value string }, 0, len(p.Projects)+len(p.ListenerMachineIDs))
	for i, project := range p.Projects {
		fields = append(fields, struct{ path, value string }{fmt.Sprintf("protectedConsumers.projects[%d]", i), project})
	}
	for i, machine := range p.ListenerMachineIDs {
		fields = append(fields, struct{ path, value string }{fmt.Sprintf("protectedConsumers.listenerMachineIds[%d]", i), machine})
	}
	return fields
}
