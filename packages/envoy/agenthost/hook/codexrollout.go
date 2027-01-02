package hook

import "context"

func rolloutThreadID(rollout string) (string, bool) { return "", false }

func isRootsHook(session, rollout string, agentID any) bool { return false }

func (r *Run) isPersonsTurn(ctx context.Context, rollout, turnID string) (bool, error) {
	return false, nil
}
