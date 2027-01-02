package admit

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelock"
)

func TestATreeWithNoDesignGateRowGoesThroughWhenItsGateIsOffOrDispatchShowsTheApproval(t *testing.T) {
	t.Parallel()
	const root, member = "LEGION-1", "LEGION-2"
	positional := &dispatch.WorkflowPlan{ID: "positional", Source: "owner", Tasks: []dispatch.WorkflowTask{{ID: "work"}}}
	tasks := &dispatch.WorkflowPlan{ID: "tasks", Source: "owner", Tasks: []dispatch.WorkflowTask{{ID: "work", Role: "implementer"}}}
	ungated := dispatch.WorkflowApprovalBasis{Approved: true, Revision: 9}
	approved := dispatch.WorkflowApprovalBasis{Required: true, Approved: true, Revision: 9,
		Cited: []dispatch.WorkflowApprovalInput{{ArtifactID: "spec", Name: "spec.md", Version: 2, Approved: true}}}
	asked := dispatch.WorkflowApprovalBasis{Required: true, Revision: 9,
		Cited: []dispatch.WorkflowApprovalInput{{ArtifactID: "spec", Name: "spec.md", Version: 2}}}
	noRoute := &dispatch.Error{Status: http.StatusNotFound, Code: "NO_ROUTE"}
	for _, tc := range []struct {
		name     string
		gate     config.DesignGate
		plan     *dispatch.WorkflowPlan
		approval dispatch.WorkflowApprovalBasis
		err      error
		rootGoes bool
		members  bool
	}{
		{name: "gate off, positional plan, before the import", gate: config.DesignGateOff, plan: positional, approval: ungated, rootGoes: true, members: true},
		{name: "gate off, tasks, after the import", gate: config.DesignGateOff, plan: tasks, approval: ungated, rootGoes: true, members: true},
		{name: "gate off, a Dispatch without the workflow route", gate: config.DesignGateOff, err: noRoute, rootGoes: true, members: true},
		{name: "gate on, positional plan, a person's approval in Dispatch", gate: config.DesignGateRootIssues, plan: positional, approval: approved, rootGoes: true, members: true},
		{name: "gate on, tasks, a person's approval in Dispatch", gate: config.DesignGateRootIssues, plan: tasks, approval: approved, rootGoes: true, members: true},
		{name: "gate on, positional plan, approval asked and not given", gate: config.DesignGateRootIssues, plan: positional, approval: asked},
		{name: "gate on, tasks, approval asked and not given", gate: config.DesignGateRootIssues, plan: tasks, approval: asked, members: true},
		{name: "gate on, a Dispatch that requires no approval", gate: config.DesignGateRootIssues, plan: positional, approval: ungated},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			admission := newAdmissionWithGate(t, 4, tc.gate, slog.New(slog.NewTextHandler(io.Discard, nil)))
			seedSlotted(t, pool, root, "A")
			seedMirror(t, pool, root, "in_progress")
			seedMirrorChild(t, pool, member, "todo", root)
			inTx(t, pool, func(tx pgx.Tx) {
				child := record.Issue{Key: member, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
					Project: testProject, Title: member, Tree: root, Phase: phase.Admitted, Generation: 1, Status: "todo", Rank: "B"}
				if err := seedIssueAt(context.Background(), tx, record.NewStore(), child, phase.Admitted); err != nil {
					t.Fatalf("seed the member %s: %v", member, err)
				}
			})
			admission.UseTaskAdmission(func(_ context.Context, key string) (dispatch.WorkflowSnapshot, error) {
				return dispatch.WorkflowSnapshot{Issue: key, Project: testProject, Revision: 100, Status: "in_progress", Open: true,
					Labeled: true, Plan: tc.plan, Approval: tc.approval, Admission: dispatch.WorkflowAdmission{Eligible: true}}, tc.err
			}, func(string) {})

			var issues []record.Issue
			var slots []record.Slot
			var facts record.LineFacts
			ctx := admission.ReadTaskAdmission(t.Context(), []string{root, member})
			if err := store.TransactScoped(ctx, testpg.ForProject(pool), "read the admission line", treelock.Exclusive(),
				func(ctx context.Context, tx pgx.Tx) error {
					var err error
					issues, slots, facts, err = admission.reread(ctx, tx)
					return err
				}); err != nil {
				t.Fatalf("read the admission facts: %v", err)
			}
			byKey := make(map[string]record.Issue, len(issues))
			for _, issue := range issues {
				byKey[issue.Key] = issue
			}
			if _, found := byKey[member]; !found {
				t.Fatalf("the admission read %d issues and not the member %s", len(issues), member)
			}
			if got := facts.DesignGateHolds(byKey[root]); got == tc.rootGoes {
				t.Fatalf("the design gate holds the root's own first phase: %t, want %t; no design_gates row exists", got, !tc.rootGoes)
			}
			if got := facts.MembersEnter(root); got != tc.members {
				t.Fatalf("the members enter: %t, want %t; no design_gates row exists", got, tc.members)
			}
			line, held := record.Waiting(issues, slots, facts)
			var keys []string
			for _, entry := range line {
				keys = append(keys, entry.Issue.Key)
			}
			if slices.Contains(keys, root) != tc.rootGoes || slices.Contains(keys, member) != tc.members {
				t.Fatalf("the admission line = %v, want the root in it: %t, the member in it: %t", keys, tc.rootGoes, tc.members)
			}
			for _, row := range held {
				if named := row.Reason == record.HeldDesignGate; row.Issue == member && named == tc.members {
					t.Fatalf("the member is held as %+v; want the design gate named: %t", row, !tc.members)
				}
			}
		})
	}
}
