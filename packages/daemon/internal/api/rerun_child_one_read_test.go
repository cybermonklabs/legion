package api

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// countingRecords counts what a route reads of the records: the issues it reads one at a time
// (Store.Issue) and the trees it reads whole (Store.TreeIssues or Store.ReadManagement).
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

func (c *countingRecords) ReadManagement(ctx context.Context, tx pgx.Tx, tree string) ([]record.Issue, error) {
	c.trees.Add(1)
	return c.Store.ReadManagement(ctx, tx, tree)
}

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
			rootArchitect := newLiveClaim(t, h, statusRoot, claim.RoleArchitect)
			ownersBacklog(t, h, handlers, statuses, rootArchitect, statusChild)
			parent := statusChild
			h.recordIssue(record.Issue{Key: underChild, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: statusRoot, Parent: &parent,
				Project: testDispatchProject, Title: "under the child", Phase: phase.Done, Generation: 1, Status: "backlog", DispatchStatus: "backlog",
				Rank: "C", LastDispatchSeq: 7})
			architect := rootArchitect
			if tc.architect != statusRoot {
				architect = newLiveClaimIn(t, h, statusRoot, tc.architect, claim.RoleArchitect)
			}
			setIssueColumns(t, h, statusRoot, "linger_until = $2", time.Now().Add(time.Hour))

			issues, trees := counting.issues.Load(), counting.trees.Load()
			recorder := h.request(http.MethodPost, "/legion/v1/children/rerun", map[string]any{"grantId": architect.grant(t), "issue": tc.issue}, nil)
			refused(t, recorder, http.StatusConflict, "TREE_LINGERING")
			// The issue's own record, which authorizes the request, and the one read of its tree.
			if read, treeReads := counting.issues.Load()-issues, counting.trees.Load()-trees; read != 1 || treeReads != 1 {
				t.Fatalf("the refused rerun read %d issues one at a time and %d whole trees, want 1 and 1: the tree it is refused by is read once", read, treeReads)
			}
		})
	}
}

func TestRerunChildBeforeTheDaemonTookTheBacklogSaysToWait(t *testing.T) {
	wait := func(status string) string {
		return "Dispatch shows " + status + " for LEGION-209, but the daemon has not taken that move yet. The record still shows LEGION-209 in phase planning. " +
			"Call rerun_child again when read_record shows LEGION-209 at phase done. " +
			"If dispatch read --issue LEGION-209 no longer shows " + status + ", ask a person or the project controller in Dispatch to move LEGION-209 to backlog. Give the reason for the restart."
	}
	const restart = "LEGION-209 is in phase planning, so rerun_child cannot run it again now. " +
		"Ask a person or the project controller in Dispatch to move LEGION-209 to backlog. Give the reason for the restart. " +
		"Then call rerun_child again when read_record shows LEGION-209 at phase done."
	for _, tc := range []struct {
		name string
		// shows is the status Dispatch shows for the child, "" for a read that fails.
		shows string
		want  string
	}{
		{name: "Dispatch shows backlog", shows: "backlog", want: wait("backlog")},
		{name: "Dispatch shows icebox", shows: "icebox", want: wait("icebox")},
		{name: "Dispatch shows triage", shows: "triage", want: wait("triage")},
		{name: "Dispatch shows done", shows: "done", want: wait("done")},
		{name: "Dispatch shows the child running", shows: "in_progress", want: restart},
		{name: "the Dispatch read fails", want: restart},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _, statuses := statusHarness(t)
			architect := newLiveClaim(t, h, statusRoot, claim.RoleArchitect)
			if tc.shows == "" {
				statuses.readFails = map[string]error{statusChild: errors.New("Dispatch answered 503")}
			} else {
				shown := statuses.issues[statusChild]
				shown.Status, shown.LastSeq = tc.shows, 5
				statuses.issues[statusChild] = shown
			}
			statuses.reads = nil
			recorder := h.request(http.MethodPost, "/legion/v1/children/rerun", map[string]any{"grantId": architect.grant(t), "issue": statusChild}, nil)
			reason := refused(t, recorder, http.StatusConflict, "CHILD_RUNNING")
			if reason != tc.want {
				t.Fatalf("the CHILD_RUNNING refusal says %q, want %q", reason, tc.want)
			}
			if want := []string{"issue:" + statusChild}; !slices.Equal(statuses.reads, want) {
				t.Fatalf("the refusal read %v from Dispatch, want the child once, %v", statuses.reads, want)
			}
			if len(statuses.writes) != 0 {
				t.Fatalf("the refused rerun wrote %v to Dispatch, want nothing", statuses.writes)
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

func TestRerunChildUsesTheUnjoinedFormerRootsGoverningLinger(t *testing.T) {
	for _, receiverLingers := range []bool{true, false} {
		name := "the receiving tree lingers"
		if !receiverLingers {
			name = "only the physical tree lingers"
		}
		t.Run(name, func(t *testing.T) {
			h, statuses, architect, before := rerunHarness(t)
			setIssueColumns(t, h, statusChild, "tree = key")
			if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				return record.NewStore().PutIssueManager(ctx, tx, statusChild, record.Manager{
					Tree: statusRoot, ManagedAway: true, Operation: "3ae6dd72-0c24-4408-b826-fc10ba2f3d93",
				})
			}); err != nil {
				t.Fatal(err)
			}
			stop := statusRoot
			if !receiverLingers {
				stop = statusChild
			}
			setIssueColumns(t, h, stop, "linger_until = $2", time.Now().Add(time.Hour))
			statuses.writes = nil
			answer := h.request(http.MethodPost, "/legion/v1/children/rerun",
				map[string]any{"grantId": architect.grant(t), "issue": statusChild}, nil)
			if receiverLingers {
				if reason := refused(t, answer, http.StatusConflict, "TREE_LINGERING"); !strings.Contains(reason, "the tree "+statusRoot+" is lingering") {
					t.Errorf("the refusal should name the governing root: %q", reason)
				}
				if len(statuses.writes) != 0 || recordedChild(t, h, statusChild).Generation != before.Generation {
					t.Fatalf("the refused rerun wrote %v or changed the member's generation", statuses.writes)
				}
				return
			}
			if answer.Code != http.StatusOK || len(statuses.writes) != 1 || statuses.writes[0].issue != statusChild || statuses.writes[0].status != "todo" {
				t.Fatalf("rerun under the running receiver = %d %s; writes %+v", answer.Code, answer.Body, statuses.writes)
			}
		})
	}
}
