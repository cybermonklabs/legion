package api

import (
	"context"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// countingRecords counts what a route reads of the records: the issues it reads one at a time
// (Store.Issue) and the trees it reads whole (Store.TreeIssues).
type countingRecords struct {
	record.Store
	issues atomic.Int64
	trees  atomic.Int64
}

func (c *countingRecords) Issue(ctx context.Context, tx pgx.Tx, key string) (*record.Issue, error) {
	c.issues.Add(1)
	return c.Store.Issue(ctx, tx, key)
}

func (c *countingRecords) TreeIssues(ctx context.Context, tx pgx.Tx, tree string) ([]record.Issue, error) {
	c.trees.Add(1)
	return c.Store.TreeIssues(ctx, tx, tree)
}

// rerun_child judges the tree from one read of the child and its tree (ownedIssueInTree): those
// records carry the architect's place in the tree (record.ArchitectOfTreeIn), its ownership of the
// child (record.OwnsUnder), the parent chain a closed ancestor is found on
// (childstep.UnderClosedParent) and the root whose leave from the workflow stops a rerun. It read
// the root by itself and then the tree again through a helper of its own, so one request's two
// judgements stood on two snapshots of the tree and a helper no other route had a use for. A
// sub-architect's request read the tree to judge its ownership and again for the two judgements.
// Now childOfTree reads the tree once for every judgement, so each architect's request is held to
// one read.
func TestRerunChildJudgesTheTreeFromOneRead(t *testing.T) {
	// underChild is an issue under statusChild that is out of the workflow: the architect of
	// statusChild may run it again.
	const underChild = "LEGION-300"
	for _, tc := range []struct {
		name string
		// architect is the issue whose architect calls rerun_child. issue is the issue out of the
		// workflow under it that the call names.
		architect, issue string
	}{
		{name: "the root's architect on its child", architect: statusRoot, issue: statusChild},
		{name: "a sub-architect on an issue under its own", architect: statusChild, issue: underChild},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, handlers, statuses := statusHarness(t)
			counting := &countingRecords{Store: record.NewStore()}
			h.handler = NewServer("127.0.0.1", 8437, Options{
				Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, DispatchProject: testDispatchProject,
				OperatorToken: testOperatorToken, Controller: h.store, Grants: credential.New(nil), Pool: h.store.Pool(),
				Record: counting, Handlers: handlers, Dispatch: statuses,
			}).Handler
			personsBacklog(t, h, handlers, statuses, statusChild)
			parent := statusChild
			h.recordIssue(record.Issue{Key: underChild, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: statusRoot, Parent: &parent,
				Project: testDispatchProject, Title: "under the child", Phase: phase.Done, Generation: 1, Status: "backlog", DispatchStatus: "backlog",
				Rank: "C", LastDispatchSeq: 7})
			architect := newLiveClaim(t, h, statusRoot, claim.RoleArchitect)
			if tc.architect != statusRoot {
				architect = newLiveClaimIn(t, h, statusRoot, tc.architect, claim.RoleArchitect)
			}
			setIssue(t, h, statusRoot, func(issue *record.Issue) { issue.Phase, issue.Status = phase.Done, "done" })

			issues, trees := counting.issues.Load(), counting.trees.Load()
			recorder := h.request(http.MethodPost, "/legion/v1/children/rerun", map[string]any{"grantId": architect.grant(t), "issue": tc.issue}, nil)
			refused(t, recorder, http.StatusConflict, "PARENT_CLOSED")
			// The issue's own record, which authorizes the request, and the one read of its tree.
			if read, treeReads := counting.issues.Load()-issues, counting.trees.Load()-trees; read != 1 || treeReads != 1 {
				t.Fatalf("the refused rerun read %d issues one at a time and %d whole trees, want 1 and 1: the tree it is refused by is read once", read, treeReads)
			}
		})
	}
}

// rerun_child on a child the record still holds in the workflow is refused CHILD_RUNNING, and the
// refusal says what the architect does next: an architect writes no status on a child, so it asks
// the controller or a person to take a running child out of the workflow, and calls rerun_child
// again once read_record shows the child at phase done. The refusal reads nothing from Dispatch
// and writes nothing, whatever Dispatch shows. A rerun the record takes writes todo at the
// sequence of its own reading of the child.
func TestRerunChildOfARunningChildSaysWhoTakesItOut(t *testing.T) {
	const want = "LEGION-209 is in phase planning, so rerun_child cannot run it again now: rerun_child takes a child out of the workflow at done. " +
		"To stop or restart a running child, ask the controller (escalate) or a person. Call rerun_child again when read_record shows LEGION-209 at phase done."
	for _, shows := range []string{"backlog", "in_progress"} {
		t.Run("Dispatch shows "+shows, func(t *testing.T) {
			h, _, statuses := statusHarness(t)
			architect := newLiveClaim(t, h, statusRoot, claim.RoleArchitect)
			shown := statuses.issues[statusChild]
			shown.Status, shown.LastSeq = shows, 5
			statuses.issues[statusChild] = shown
			statuses.reads = nil
			recorder := h.request(http.MethodPost, "/legion/v1/children/rerun", map[string]any{"grantId": architect.grant(t), "issue": statusChild}, nil)
			if reason := refused(t, recorder, http.StatusConflict, "CHILD_RUNNING"); reason != want {
				t.Fatalf("the CHILD_RUNNING refusal says %q, want %q", reason, want)
			}
			if len(statuses.reads) != 0 || len(statuses.writes) != 0 {
				t.Fatalf("the refused rerun read %v and wrote %v in Dispatch, want nothing", statuses.reads, statuses.writes)
			}
			if child := recordedChild(t, h, statusChild); child == nil || child.Phase != phase.Planning || child.Generation != 1 {
				t.Fatalf("the child after the refused rerun = %#v, want it in planning at generation 1 as before", child)
			}
		})
	}
	t.Run("a rerun the record takes", func(t *testing.T) {
		h, handlers, statuses := statusHarness(t)
		architect := newLiveClaim(t, h, statusRoot, claim.RoleArchitect)
		backlog := intake.DispatchIssue{Key: statusChild, Seq: 5, Type: "issue.updated", Status: "backlog", Title: "the child", Parent: statusRoot, Rank: "B",
			ResolvedRepo: "acme/widgets"}
		if _, err := intake.ApplyFact(context.Background(), h.store.Pool(), "dispatch", "person-backlog", backlog, handlers...); err != nil {
			t.Fatalf("apply a person's backlog of the child: %v", err)
		}
		shown := statuses.issues[statusChild]
		shown.Status, shown.LastSeq = "backlog", 5
		statuses.issues[statusChild] = shown
		if child := recordedChild(t, h, statusChild); child == nil || child.Phase != phase.Done {
			t.Fatalf("the child after a person's backlog = %#v, want it at phase done: this case proves nothing", child)
		}
		recorder := h.request(http.MethodPost, "/legion/v1/children/rerun", map[string]any{"grantId": architect.grant(t), "issue": statusChild}, nil)
		if recorder.Code != http.StatusOK {
			t.Fatalf("rerun = %d %s, want 200", recorder.Code, recorder.Body)
		}
		if want := []statusWrite{{issue: statusChild, status: "todo", seq: 5}}; !slices.Equal(statuses.writes, want) {
			t.Fatalf("Dispatch writes = %v, want %v", statuses.writes, want)
		}
	})
}
