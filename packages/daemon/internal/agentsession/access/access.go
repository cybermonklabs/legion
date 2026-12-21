// Package access defines what an actor may do to a session.
package access

import (
	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
)

type Action string

const (
	Message    Action = "message"
	Cancel     Action = "cancel"
	Close      Action = "close"
	Rewind     Action = "rewind"
	Fork       Action = "fork"
	Compact    Action = "compact"
	Workspace  Action = "workspace"
	Read       Action = "read"
	StartChild Action = "start_child"
)

type Relation string

const (
	Owner    Relation = "owner"
	Operator Relation = "operator"
	Ancestor Relation = "ancestor"
	Self     Relation = "self"
	Other    Relation = "other"
	None     Relation = "none"
)

func Actions() []Action {
	return []Action{Message, Cancel, Close, Rewind, Fork, Compact, Workspace, Read, StartChild}
}

var permissions = map[Relation]map[Action]bool{
	Owner:    {Message: true, Cancel: true, Close: true, Rewind: true, Fork: true, Compact: true, Workspace: true, Read: true, StartChild: true},
	Operator: {Message: true, Cancel: true, Close: true, Rewind: true, Fork: true, Compact: true, Workspace: true, Read: true, StartChild: true},
	Ancestor: {Message: true, Cancel: true, Close: true},
	Self:     {Message: true, Fork: true, Compact: true, StartChild: true},
	Other:    {Message: true},
	None:     {},
}

func Permits(r Relation, a Action) bool { return permissions[r][a] }

// Relate returns the first relation that holds. The relay is not part of an actor's identity.
func Relate(sid uuid.UUID, owner event.Actor, ancestors []uuid.UUID, operators []string, a event.Actor) Relation {
	if a.Kind == event.ActorPerson {
		for _, id := range operators {
			if a.ID == id {
				return Operator
			}
		}
	}
	// The migration's marker is not an owner credential.
	if !owner.IsUnrecorded() && a.Kind == owner.Kind && a.ID == owner.ID {
		return Owner
	}
	switch a.Kind {
	case event.ActorSession:
		id, err := uuid.Parse(a.ID)
		if err != nil {
			return None
		}
		if id == sid {
			return Self
		}
		for _, ancestor := range ancestors {
			if ancestor == id {
				return Ancestor
			}
		}
		return Other
	case event.ActorService:
		return Other
	default:
		return None
	}
}

// Caller is the person or service a listener authenticates by token.
type Caller struct {
	Actor event.Actor
	Token []byte
}
