package store

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelifecycle"
)

const (
	stateProject = "LEGION"
	stateRun     = "0b9f5c2e-4f1d-4c8a-9d57-2f3a6e8b1c40"
)

var stateTask = supervise.Delivery{ID: "delivery-1", Task: "test it", QueuedAt: at(1), DeliveredAt: at(2), ConfirmedAt: at(3), Generation: 1}

func stateClaim(t *testing.T, issue string, role claim.Role, state supervise.ClaimState) supervise.Claim {
	t.Helper()
	token, err := claim.NewToken("legion", issue, role)
	if err != nil {
		t.Fatalf("the token of %s's %s: %v", issue, role, err)
	}
	return supervise.Claim{Token: token, Project: "legion", Tree: issue, Issue: issue, Role: role, Generation: 1, State: state}
}

func recordIssue(t *testing.T, s *Store, key, project string) {
	t.Helper()
	putRunIssue(t, s, record.Issue{Key: key, Tree: key, Project: project, Title: "recorded", Phase: phase.Implementing, Generation: 1,
		Status: "in_progress", Rank: "A", LastDispatchSeq: 1})
}

func openTree(t *testing.T, s *Store, key string) {
	t.Helper()
	if _, err := s.OpenTreeLifecycle(context.Background(), "legion", key, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatalf("open the lifecycle of %s: %v", key, err)
	}
}
