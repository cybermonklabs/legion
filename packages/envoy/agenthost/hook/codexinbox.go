package hook

import (
	"context"
	"path/filepath"

	"github.com/sjawhar/envoy/agenthost/hookkit"
)

func codexInboxDirectory(pd, session string) string {
	return filepath.Join(pd, "codex-inbox", hookkit.EncodeURIComponent(session))
}

func (r *Run) discardStatusLines(ctx context.Context, inbox string) error { return nil }

func retryHookTake(inbox, name string) error { return nil }
