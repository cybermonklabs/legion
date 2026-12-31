package runtime

import (
	"context"
	"errors"
)

// ErrCallersIncomplete is the error Callers wraps when it could not read every place a caller can
// run. It still returns the callers it read: the writer writes their records and deletes none in
// that pass, since a record of a caller it could not see may belong to a caller that runs.
var ErrCallersIncomplete = errors.New("the runtime could not read every place a caller can run")

// CallerKey names one caller as the model gateway knows it: the iss of the token the caller
// presents, and the caller's UID in that token (a pod's metadata.uid, which its projected token
// carries as kubernetes.io.pod.uid; an actor's UID, which its token carries as
// actor.ate.dev.actorUID).
type CallerKey struct {
	Issuer string
	UID    string
}

// Caller is one running process that calls the model gateway with its own token: an issue's pod or
// the project's controller pod today, an Agent Substrate actor later.
type Caller struct {
	CallerKey
	// Place is where the caller runs, in the runtime's own terms (a Sandbox's name for a pod); the
	// caller-record writer gives it back to CallerAt.
	Place string
	// Issue is the key of the issue the caller runs, empty for the project's controller.
	Issue      string
	Controller bool
}

// CallerEvent is a runtime's word that the caller at Place may have started, been replaced or ended.
type CallerEvent struct {
	Place string
	// Ended is the key of a caller the runtime saw end at Place (its pod gone, finished, or replaced
	// by a pod of another UID), or the zero key.
	Ended CallerKey
}

// CallerSource is a runtime whose callers get caller records (package callerrecord): the Sandbox
// runtime for pods now, the actor runtime for actors later. The writer reads a caller's class from
// the store by its issue, and keys its record by the caller's key, so a source answers only which
// callers run, where, and for which issue.
type CallerSource interface {
	// CallerPlace is the place where the caller of a gateway-class target runs: the issue's or the
	// controller's place, or the Sandbox the target names.
	CallerPlace(target GatewayClassTarget) (string, error)
	// CallerAt is the caller that runs at place now, if one does. It returns an error, and no caller,
	// when the runtime's view is not in step, so no record is deleted for a caller it could not see.
	CallerAt(ctx context.Context, place string) (Caller, bool, error)
	// Callers lists every caller of the project that runs now, with the same error rule as CallerAt.
	// Where some places could not be read, it returns the callers it read and an error that wraps
	// ErrCallersIncomplete.
	Callers(ctx context.Context) ([]Caller, error)
	// WatchCallers makes the runtime call note, which must not block, each time a caller at a place
	// may have started, been replaced or ended. A later call replaces the earlier note.
	WatchCallers(note func(CallerEvent))
}
