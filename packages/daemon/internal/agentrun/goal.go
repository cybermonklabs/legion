package agentrun

import (
	"context"
	"strings"
	"time"

	acp "github.com/coder/acp-go-sdk"
)

const goalMissing = "Legion runtime: the goal context is missing. Run `dispatch goal` before you go on."

// GoalCommand is a shell command that prints the goal context of a root architect, or why it is missing and what
// to run. It prints nothing for an issue without an open goal. It reads no input, because a program can leave the
// input of a hook open.
const GoalCommand = "dispatch goal </dev/null 2>&1 || echo '" + goalMissing + "'"

const goalTimeout = 25 * time.Second

// GoalHooks gives the hooks that put what GoalCommand prints before the model's first request after each
// compaction, in the form that the settings of Claude Code and of Codex share.
func GoalHooks() map[string]any {
	return map[string]any{"SessionStart": []map[string]any{{
		"matcher": "compact",
		"hooks":   []map[string]any{{"type": "command", "command": GoalCommand, "timeout": 60}},
	}}}
}

func (r *runner) goal(t *turn) (blocks []acp.ContentBlock, asked bool) {
	r.mu.Lock()
	asks := r.settings.Goal && !r.goalGiven && !r.standsAlone(t)
	r.mu.Unlock()
	if !asks {
		return nil, false
	}
	ctx, done := context.WithTimeout(r.serving, goalTimeout)
	defer done()
	output := &shellOutput{}
	err := r.host.Run(ctx, r.inShell(GoalCommand, output))
	said, _ := output.text()
	text := strings.TrimSpace(said)
	if err != nil {
		r.log.Error("the goal context did not come", "error", err)
		text = strings.TrimSpace(text + "\n" + goalMissing)
	}
	if text == "" {
		return nil, true
	}
	return []acp.ContentBlock{acp.TextBlock(text)}, true
}
