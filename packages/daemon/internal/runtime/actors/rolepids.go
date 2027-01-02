package actors

import (
	"sync"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// RoleProcessLog is the message of the line the runtime logs for each role process a role launcher
// reports: at the role's start, and again at each resume of its actor and each new connection of
// the daemon, with the claim, the actor's UID and activation, the role's generation and its PID.
// The line is how an operator reads each role's PID in a normal build, and sees whether a resume
// kept it.
const RoleProcessLog = "actor runtime: role process"

type rolePIDLog struct {
	mu     sync.Mutex
	logged map[claim.Token]loggedRolePID
}

type loggedRolePID struct {
	actor, activation string
	generation        uint64
	pid               int
}

func (r *Runtime) logRolePID(token claim.Token) {
	_, key, err := ownerOf(r.project, token)
	if err != nil {
		return
	}
	r.mu.Lock()
	owner, known := r.known[key]
	r.mu.Unlock()
	if !known || owner.UID == "" {
		return
	}
	state, connected := r.launchers.State(token, owner.UID)
	if !connected || state.Child == nil || state.Child.PID <= 0 {
		return
	}
	seen := loggedRolePID{actor: owner.UID, activation: owner.Activation, generation: state.Child.Generation, pid: state.Child.PID}
	r.rolePIDs.mu.Lock()
	if r.rolePIDs.logged == nil {
		r.rolePIDs.logged = map[claim.Token]loggedRolePID{}
	}
	if r.rolePIDs.logged[token] == seen {
		r.rolePIDs.mu.Unlock()
		return
	}
	r.rolePIDs.logged[token] = seen
	r.rolePIDs.mu.Unlock()
	r.log.Info(RoleProcessLog, "claim", token, "actor", owner.UID, "activation", owner.Activation,
		"generation", state.Child.Generation, "pid", state.Child.PID)
}
