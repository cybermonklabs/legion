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

// Caller is one running process that calls the model gateway with its own token: an issue's pod or
// the project's controller pod, or an issue's or the controller's Agent Substrate actor. UID is the
// caller's UID in that token: a pod's metadata.uid, which its projected token carries as
// kubernetes.io.pod.uid, or an actor's UID, which its actor token carries as actorUID. Issue is the
// key of the issue the caller runs, empty for the project's controller.
type Caller struct {
	UID        string
	Issue      string
	Controller bool
}

// CallerSource is a runtime whose callers are listed in the project's caller record (package
// callerrecord): the Sandbox runtime for pods and the actor runtime for actors. The writer reads
// each caller's class from the store by its issue, and names the issuer of the source's tokens
// itself, so a source answers only which callers run and for which issue. Callers lists every
// caller of the project that runs now. It returns an error, and no caller, when the runtime's view
// is not in step, so the writer writes no list it could not see. Where some places could not be
// read, it returns the callers it read and an error that wraps ErrCallersIncomplete. WatchCallers
// makes the runtime call wake, which must not block, each time a caller may have started, been
// replaced or ended. A later call replaces the earlier wake; nil stops it.
type CallerSource interface {
	Callers(ctx context.Context) ([]Caller, error)
	WatchCallers(wake func())
}
