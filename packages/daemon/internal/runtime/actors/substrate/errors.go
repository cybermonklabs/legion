package substrate

import "errors"

var (
	// ErrExists is CreateActor's answer when Agent Substrate reaches the insert of the actor and finds
	// the name taken (gRPC ALREADY_EXISTS). Other refusals can come before that check; see Client.
	ErrExists = errors.New("the actor already exists")
	// ErrGone means Agent Substrate holds no actor of that name (gRPC NOT_FOUND).
	ErrGone = errors.New("the actor is not there")
	// ErrChanged means the name holds an actor with another UID, or a version other than the one
	// a call named (gRPC ABORTED).
	ErrChanged = errors.New("the actor's UID or version is not the one named")
	// ErrNoUID means a call that needs the actor's atespace, name and UID was given a Ref without
	// all three; the client sends no request.
	ErrNoUID = errors.New("the call needs the actor's atespace, name and UID")
	// ErrNoActor means Agent Substrate answered a Suspend, Resume, Revert or Update call with no
	// actor.
	ErrNoActor = errors.New("the answer from Agent Substrate holds no actor")
)
