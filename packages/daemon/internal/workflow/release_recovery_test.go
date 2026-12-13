package workflow

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestHistoricalRecoveryPreservesAuthorityAndCoversExistingStarts(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		change     func(*record.Issue, *record.Issue, *supervise.Claim, *record.RoleRun)
		pause      int64
		want       bool
		generation uint64
	}{
		{name: "root architect uses tree run not issue generation", want: true, generation: 3},
		{name: "non phase owner uses issue generation", change: func(i, r *record.Issue, c *supervise.Claim, run *record.RoleRun) {
			c.Role = claim.RoleTester
			c.Token = "legion-legion-legion-208-tester"
			c.ServingGeneration = 9
		}, want: true, generation: 9},
		{name: "paused recovery stays held", pause: 12, want: true, generation: 3},
		{name: "operator suspension", change: func(i, r *record.Issue, c *supervise.Claim, run *record.RoleRun) {
			c.SuspendedBy = supervise.SuspendedByOperator
		}},
		{name: "controller suspension", change: func(i, r *record.Issue, c *supervise.Claim, run *record.RoleRun) {
			c.SuspendedBy = supervise.SuspendedByController
		}},
		{name: "failed claim", change: func(i, r *record.Issue, c *supervise.Claim, run *record.RoleRun) { c.State = supervise.StateFailed }},
		{name: "retired claim", change: func(i, r *record.Issue, c *supervise.Claim, run *record.RoleRun) { c.State = supervise.StateRetired }},
		{name: "obsolete tree run", change: func(i, r *record.Issue, c *supervise.Claim, run *record.RoleRun) { c.ServingGeneration = 2 }},
		{name: "obsolete issue generation", change: func(i, r *record.Issue, c *supervise.Claim, run *record.RoleRun) {
			c.Role = claim.RoleTester
			c.ServingGeneration = 8
		}},
		{name: "withdrawn issue", change: func(i, r *record.Issue, c *supervise.Claim, run *record.RoleRun) { i.Status = "backlog" }},
		{name: "closed issue", change: func(i, r *record.Issue, c *supervise.Claim, run *record.RoleRun) {
			i.Status = "done"
			i.Phase = phase.Done
		}},
		{name: "lingering issue", change: func(i, r *record.Issue, c *supervise.Claim, run *record.RoleRun) {
			at := time.Now()
			i.LingerUntil = &at
		}},
		{name: "withdrawn root", change: func(i, r *record.Issue, c *supervise.Claim, run *record.RoleRun) { r.Status = "backlog" }},
		{name: "lingering root", change: func(i, r *record.Issue, c *supervise.Claim, run *record.RoleRun) {
			at := time.Now()
			r.LingerUntil = &at
		}},
		{name: "wrong tree", change: func(i, r *record.Issue, c *supervise.Claim, run *record.RoleRun) { c.Tree = "LEGION-999" }},
		{name: "claim specific start queued", change: func(i, r *record.Issue, c *supervise.Claim, run *record.RoleRun) {
			run.Queued = []record.QueuedSupervise{{ID: 22, Request: record.SuperviseRequest{Op: "start", Role: c.Role, Generation: 3}}}
		}},
		{name: "phase start already covers the claim", change: func(i, r *record.Issue, c *supervise.Claim, run *record.RoleRun) {
			run.Queued = []record.QueuedSupervise{{ID: 22, Request: record.SuperviseRequest{Op: "start", Role: c.Role, Generation: 3, Phase: phase.Implementing}}}
		}},
		{name: "news start does not cover recovery", change: func(i, r *record.Issue, c *supervise.Claim, run *record.RoleRun) {
			run.Queued = []record.QueuedSupervise{{ID: 22, Request: record.SuperviseRequest{Op: "start", Role: c.Role, Generation: 3, News: true}}}
		}, want: true, generation: 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			issue := record.Issue{Key: "LEGION-208", Tree: "LEGION-208", Project: "LEGION", Status: "in_progress", Phase: phase.Implementing, Generation: 9, TreeGeneration: 3}
			root := issue
			c := supervise.Claim{Token: "legion-legion-legion-208-architect", Project: "legion", Issue: issue.Key, Tree: issue.Tree,
				Role: claim.RoleArchitect, State: supervise.StateSuspended, SuspendedBy: supervise.SuspendedByReleased,
				Session: "kept-session", ServingGeneration: 3}
			run := record.RoleRun{Claim: &record.RoleClaim{State: c.State, SuspendedBy: c.SuspendedBy, Tree: c.Tree}}
			if tc.change != nil {
				tc.change(&issue, &root, &c, &run)
			}
			start, owed, err := HistoricalRecoveryStart(issue, root, c, run, tc.pause)
			if err != nil || owed != tc.want {
				t.Fatalf("recovery = %+v, owed %t, %v; want owed %t", start, owed, err, tc.want)
			}
			if !owed {
				return
			}
			if start.Op != "start" || start.Generation != tc.generation || start.Phase != "" || start.Task != "" || start.Entry != 0 {
				t.Fatalf("recovery rewrites workflow work: %+v", start)
			}
			if tc.pause != 0 && (start.Pause != 12 || start.WakeKind != "pause") {
				t.Fatalf("pause-held obligation = %+v", start)
			}
			if tc.pause == 0 && !start.ReleaseResume {
				t.Fatalf("recovery is not an ordinary release resume: %+v", start)
			}
		})
	}
}
