package gateway

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
)

// SessionCgroupLookup names the session a delegated cgroup belongs to.
type SessionCgroupLookup interface {
	SessionForCgroup(context.Context, string) (uuid.UUID, bool, error)
}

// UnixPeer is what the kernel says about the process on the other end of a Unix socket.
type UnixPeer struct {
	UID       uint32
	Session   uuid.UUID
	IsTool    bool
	PIDFDMode string
}

// PeerUser is one line of the service's peer table: the Unix account a tool runs as and the
// person whose authority its connections carry. The service resolves each configured account
// name to its UID once, through the host's own name service, so a connection is never named by
// anything the client sends.
type PeerUser struct {
	Name  string
	Actor event.Actor
}

func validatePeerUsers(allowed map[string]bool, peers map[uint32]PeerUser) error {
	if len(peers) == 0 {
		return nil
	}
	if len(allowed) == 0 {
		return fmt.Errorf("peer users need a tool-user list")
	}
	names := make(map[string]uint32, len(peers))
	people := make(map[string]string, len(peers))
	for uid, peer := range peers {
		if uid == 0 {
			return fmt.Errorf("peer user %q is root", peer.Name)
		}
		if !allowed[peer.Name] {
			return fmt.Errorf("peer user %q is not a listed tool user", peer.Name)
		}
		if peer.Actor.Kind != event.ActorPerson || peer.Actor.Via != "" || !peer.Actor.CanAct() {
			return fmt.Errorf("peer user %q has no valid person", peer.Name)
		}
		if other, taken := names[peer.Name]; taken {
			return fmt.Errorf("peer user %q has uid %d and %d", peer.Name, other, uid)
		}
		names[peer.Name] = uid
		if other, taken := people[peer.Actor.ID]; taken {
			return fmt.Errorf("peer users %q and %q act for %s", other, peer.Name, peer.Actor)
		}
		people[peer.Actor.ID] = peer.Name
	}
	for name := range allowed {
		if _, mapped := names[name]; !mapped {
			return fmt.Errorf("tool user %q has no peer user", name)
		}
	}
	return nil
}

// unixPeerActor is the identity a connection gets from its peer alone: a registered tool speaks
// for its session, and any other process speaks for the person its UID is mapped to.
func unixPeerActor(peer UnixPeer, peers map[uint32]PeerUser) (event.Actor, string, error) {
	if peer.IsTool {
		if peer.Session == uuid.Nil {
			return event.Actor{}, "", fmt.Errorf("gateway: a tool peer named no session")
		}
		return event.SessionActor(peer.Session), "", nil
	}
	mapped, ok := peers[peer.UID]
	if !ok {
		return event.Actor{}, "", fmt.Errorf("gateway: uid %d is not a configured peer user", peer.UID)
	}
	return mapped.Actor, mapped.Name, nil
}
