package hook

import (
	"context"

	"github.com/sjawhar/envoy/agenthost/dispatchsettings"
)

// recordClaudeSession is session-hook's recordSession: the session id handoff under the parent
// Claude process, the forked-from list, the transcript's kept sources and the handoff's touch. It
// reports its own failures on stderr.
func recordClaudeSession(ctx context.Context, run *Run, input openAsksInput) {}

// exportClaudeEnv appends DISPATCH_HOST, ENVOY_CONFIG_FILE and the jj attribution's JJ_CONFIG to
// CLAUDE_ENV_FILE. An error it gives is uncaught in the Bun hook: the caller crashes with it.
func exportClaudeEnv(ctx context.Context, run *Run, input openAsksInput, chosen dispatchsettings.ConfigFile) error {
	return nil
}
