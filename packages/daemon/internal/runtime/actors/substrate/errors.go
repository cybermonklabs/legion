package substrate

import "errors"

var (
	// ErrExists is CreateActor's answer when Agent Substrate reaches the insert of the actor and finds
	// the name taken (gRPC ALREADY_EXISTS). Other refusals can come before that check; see Client.
	ErrExists = errors.New("the actor already exists")
	// ErrGone is a call that Agent Substrate refused with gRPC NOT_FOUND: for a call that names
	// the actor's UID, the actor of that UID is not there. See Client.
	ErrGone = errors.New("the actor is not there")
	// ErrChanged means an answer holds an actor with another UID than the one the call named.
	ErrChanged = errors.New("the actor's UID is not the one named")
	// ErrNoUID means a call that needs the actor's atespace, name and UID was given a Ref without
	// all three; the client sends no request.
	ErrNoUID = errors.New("the call needs the actor's atespace, name and UID")
	// ErrNoRequestID means a CreateActor was given no request ID; the client sends no request.
	ErrNoRequestID = errors.New("CreateActor needs the request ID that the owner record holds")
	// ErrNoActor means Agent Substrate answered a Suspend, Resume, Revert or Update call with no
	// actor.
	ErrNoActor = errors.New("the answer from Agent Substrate holds no actor")
)
