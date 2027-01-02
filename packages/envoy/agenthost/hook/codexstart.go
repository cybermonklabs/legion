package hook

import "context"

// codexSessionStart is codex-hook's session-start mode.
func codexSessionStart(ctx context.Context, run *Run) int { return 0 }
