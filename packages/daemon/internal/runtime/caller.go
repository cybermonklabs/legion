package runtime

import (
	"context"
	"errors"
)

// ErrCallersIncomplete is the error Callers wraps when it could not read every place a caller can
// run. It still returns the callers it read: the writer writes them, and a caller it could not read
// has no entry until a later pass reads it, so it takes the gateway's class for a caller with no
// entry, never a class from an old entry.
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
	// Issue is the key of the issue the caller runs, empty for the project's controller.
	Issue      string
	Controller bool
}

// CallerSource is a runtime whose callers are listed in the project's caller record (package
// callerrecord): the Sandbox runtime for pods now, the actor runtime for actors later. The writer
// reads each caller's class from the store by its issue, so a source answers only which callers
// run and for which issue.
type CallerSource interface {
	// Callers lists every caller of the project that runs now. It returns an error, and no caller,
	// when the runtime's view is not in step, so the writer writes no list it could not see. Where
	// some places could not be read, it returns the callers it read and an error that wraps
	// ErrCallersIncomplete.
	Callers(ctx context.Context) ([]Caller, error)
	// WatchCallers makes the runtime call wake, which must not block, each time a caller may have
	// started, been replaced or ended. A later call replaces the earlier wake; nil stops it.
	WatchCallers(wake func())
}
