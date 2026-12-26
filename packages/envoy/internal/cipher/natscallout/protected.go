package natscallout

import (
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/natsgrant"
)

func ownerOf(entry config.NATSService) natsgrant.ConsumerOwner {
	switch entry.Kind {
	case config.NATSListener:
		return natsgrant.SessionListenerOwner(entry.MachineID)
	case config.NATSWebhookListener:
		return natsgrant.WebhookListenerOwner(entry.MachineID)
	case config.NATSEdgeListener:
		return natsgrant.ListenerPairOwner(entry.MachineID)
	case config.NATSDispatch:
		return natsgrant.DispatchOwner(entry.MachineID)
	case config.NATSDaemon:
		return natsgrant.DaemonOwner()
	case config.NATSProofFrontier:
		return natsgrant.ProofFrontierOwner(entry.Projects)
	case config.NATSOSSVFind:
		return natsgrant.OSSVFindOwner()
	case config.NATSOSSVFindConsumers:
		return natsgrant.OSSVFindConsumersOwner()
	case config.NATSTopology:
		return natsgrant.TopologyOwner()
	}
	return natsgrant.ConsumerOwner{}
}

func serviceGrant(entry config.NATSService) natsgrant.Permissions {
	writer := ""
	switch entry.Kind {
	case config.NATSListener:
		writer = "Listener"
	case config.NATSWebhookListener:
		writer = "WebhookListener"
	case config.NATSDispatch:
		writer = "Dispatch"
	case config.NATSRoleStorage:
		writer = "kind:" + natsgrant.KindRoleStorage
	case config.NATSRoleRPC:
		writer = "kind:" + natsgrant.KindRoleRPC
	}
	grant := baseServiceGrant(entry)
	if len(grant.Publish) == 0 {
		return grant
	}
	return natsgrant.FamilyDenyForWriter(grant, writer)
}

func protectedServiceGrant(entry config.NATSService, pc *natsgrant.ProtectedConsumers) natsgrant.Permissions {
	grant := serviceGrant(entry)
	if pc != nil {
		grant = pc.Deny(grant, ownerOf(entry))
	}
	return grant
}
