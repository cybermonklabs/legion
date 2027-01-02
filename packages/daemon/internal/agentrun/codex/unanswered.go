package codex

import "github.com/sjawhar/legion/daemon/internal/agentrun/journal"

// Unanswered finds nothing.
func (c *Codex) Unanswered(string) ([]journal.Call, error) { return nil, nil }
