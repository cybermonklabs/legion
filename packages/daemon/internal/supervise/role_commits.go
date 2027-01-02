package supervise

import (
	"context"
	"fmt"
)

type rolePhase struct {
	generation uint64
	commits    bool
	read       bool
}

func (m *Machine) roleCommits(ctx context.Context) (bool, error) {
	if kept := m.committing; kept.read && kept.generation == m.claim.Generation {
		return kept.commits, nil
	}
	reading, cancel := m.bounded(ctx)
	commits, err := m.deps.RoleCommits.InPhase(reading, m.claim.Issue, m.claim.Role)
	cancel()
	if err != nil {
		return false, fmt.Errorf("whether the %s commits in its phase on %s: %w", m.claim.Role, m.claim.Issue, err)
	}
	m.committing = rolePhase{generation: m.claim.Generation, commits: commits, read: true}
	return commits, nil
}
