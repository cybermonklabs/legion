package workflow

import (
	"context"
	"fmt"
	"time"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// CoreEvents is the workflow core's runner as the engine's own handlers reach it
// (internal/corerun/workflowcore's Events): each event of the core a handler observes is applied to
// its issue's state in the handler's transaction, after the handler's own writes, so the core, not
// the engine, decides what it moves.
type CoreEvents interface {
	// PullRequest applies the core's pull_request event under key to issue: pr, as the handler wrote
	// it, opened, reopened or moved while task stands in implementing; own says pr is the task's own
	// pull request (ownOfTask), and tells that a head other than the commit of the implementer's held
	// completion is told to the architect.
	PullRequest(ctx context.Context, issue, key, task string, pr record.PullRequest, own, tells bool) error
}

// UseCoreEvents has the engine's handlers raise the core's events through events. The runner is
// built over this engine, so it is given here, once, before any fact applies, rather than to New.
func (e *Engine) UseCoreEvents(events CoreEvents) { e.coreEvents = events }

// pullRequestEventKey is the key the pull_request event of one observation of pr is applied under:
// the kind of the fact that observed it, the pull request, its head and GitHub's clock of the fact,
// so a redelivery of the same observation applies once.
func pullRequestEventKey(kind string, pr record.PullRequest, at time.Time) string {
	return fmt.Sprintf("pull_request:%s:%s#%d:%s:%s", kind, pr.Repo, pr.Number, pr.HeadSHA, at.UTC().Format(time.RFC3339Nano))
}
