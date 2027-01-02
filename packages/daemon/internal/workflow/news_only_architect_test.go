package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestNewsAloneHoldsNoRootArchitectStartBack(t *testing.T) {
	t.Parallel()
	const rowEntry = 3
	root := record.Issue{Key: "LEGION-208", Tree: "LEGION-208", Phase: phase.Admitted, Generation: 2}
	newsStart := record.QueuedSupervise{ID: 7, Request: record.SuperviseRequest{Op: "start", Tree: root.Key, Role: claim.RoleArchitect,
		Generation: root.Generation, News: true}}
	wakeStart := record.QueuedSupervise{ID: 7, Request: record.SuperviseRequest{Op: "start", Tree: root.Key, Role: claim.RoleArchitect,
		Generation: root.Generation, Task: "Your pod was released and has come back."}}
	idle := &record.RoleClaim{State: supervise.StateIdle, Tree: root.Key, GivenEntry: rowEntry - 1}

	for _, tc := range []struct {
		name    string
		run     record.RoleRun
		pending bool
		why     string
	}{
		{
			name: "no claim, and a start of news alone queued", run: record.RoleRun{Queued: []record.QueuedSupervise{newsStart}},
			why: "a start of news alone reaches no claim that does not exist, and hands no entry's work to one that does",
		},
		{
			name: "a claim between turns, and a start of news alone queued",
			run:  record.RoleRun{Queued: []record.QueuedSupervise{newsStart}, Claim: idle},
			why:  "the start does not bring the architect the work its row names",
		},
		{
			name: "control: no claim, and a wake's start queued", run: record.RoleRun{Queued: []record.QueuedSupervise{wakeStart}},
			pending: true, why: "that start creates the claim, and a second would start two architects of one tree",
		},
		{
			name: "control: a claim between turns, and a wake's start queued", run: record.RoleRun{Queued: []record.QueuedSupervise{wakeStart}, Claim: idle},
			pending: true, why: "the architect gets the wake's work first, and the next pass starts the entry's",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if reason, pending := ArchitectStartPending(root, rowEntry, tc.run); pending != tc.pending {
				t.Fatalf("ArchitectStartPending = %t (%q), want %t: %s", pending, reason, tc.pending, tc.why)
			}
		})
	}
}
