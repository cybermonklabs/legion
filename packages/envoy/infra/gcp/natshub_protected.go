package gcp

import (
	"fmt"
	"slices"
	"strings"

	"github.com/pulumi/pulumi-go-provider/infer"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/natsgrant"
)

type ProtectedConsumersArgs struct {
	Projects           []string `pulumi:"projects"`
	ListenerMachineIDs []string `pulumi:"listenerMachineIds"`
}

func (p *ProtectedConsumersArgs) Annotate(a infer.Annotator) {
	a.SetToken("gcp", "ProtectedConsumers")
}

type protectedUserKind struct {
	families natsgrant.FamilyGrant
	required bool
	listed   bool
	explicit bool
}

var protectedUserKinds = map[core.UserKind]protectedUserKind{
	core.KindHost:         {families: natsgrant.FamilyGrantHost},
	core.KindListenerHost: {families: natsgrant.FamilyGrantListener, required: true, listed: true},
	core.KindListener:     {families: natsgrant.FamilyGrantListener, required: true, listed: true},
	core.KindDispatch:     {families: natsgrant.FamilyGrantListener, listed: true},
	core.KindDaemon:       {required: true},
	core.KindClickHouse:   {},
	core.KindPermissions:  {explicit: true},
}

func kindOwner(kind core.UserKind, machineID string, githubWebhook bool) natsgrant.ConsumerOwner {
	switch kind {
	case core.KindHost:
		return natsgrant.ListenerPairOwner(machineID)
	case core.KindListenerHost:
		if githubWebhook {
			return natsgrant.WebhookListenerOwner(machineID)
		}
		return natsgrant.SessionListenerOwner(machineID)
	case core.KindListener:
		return natsgrant.SessionListenerOwner(machineID)
	case core.KindDispatch:
		return natsgrant.DispatchOwner(machineID)
	case core.KindDaemon:
		return natsgrant.DaemonOwner()
	case core.KindClickHouse:
		return natsgrant.ClickHouseOwner()
	}
	return natsgrant.ConsumerOwner{}
}

func protectedConsumers(args *ProtectedConsumersArgs) (*natsgrant.ProtectedConsumers, error) {
	if args == nil {
		return nil, nil
	}
	pc, err := natsgrant.NewProtectedConsumers(args.Projects, args.ListenerMachineIDs)
	if err != nil {
		input := "protectedConsumers"
		switch {
		case strings.HasPrefix(err.Error(), "projects:"):
			input += ".projects"
		case strings.HasPrefix(err.Error(), "listenerMachineIds:"):
			input += ".listenerMachineIds"
		}
		return nil, core.InputErrorf(input, "protectedConsumers.%w", err)
	}
	return pc, nil
}

func protectedUserPermissions(kind userKind, id string, pc *natsgrant.ProtectedConsumers) (core.Permissions, error) {
	policy, known := protectedUserKinds[kind.kind]
	if policy.explicit {
		return kind.grant(id), nil
	}
	if pc == nil {
		if !known || policy.required {
			return core.Permissions{}, core.InputErrorf("protectedConsumers",
				"protectedConsumers is required for a %s user: its grant can reach protected consumers", kind.input)
		}
		return kind.grant(id), nil
	}
	var owner natsgrant.ConsumerOwner
	if kind.owner != nil {
		owner = kind.owner(id)
	}
	return core.WithProtectedConsumerDenies(kind.grant(id), pc, owner), nil
}

func protectedListenerID(pc *natsgrant.ProtectedConsumers, listed []string, id, where string) error {
	if pc != nil && !slices.Contains(listed, id) {
		return core.InputErrorf("protectedConsumers.listenerMachineIds",
			"protectedConsumers.listenerMachineIds must include %s's machine id %q", where, id)
	}
	return nil
}

func protectedConsumersSeedFields(p *ProtectedConsumersArgs) []struct{ path, value string } {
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
