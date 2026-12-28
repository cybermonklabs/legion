package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// perIssueBoard is Dispatch for several issues at once: each issue's stored events, children and
// snapshot.
type perIssueBoard struct {
	*nativeStopBoard
	snapshots map[string]*dispatch.WorkflowSnapshot
}

func (b *perIssueBoard) IssueRow(_ context.Context, key string) (dispatch.Issue, error) {
	s, ok := b.snapshots[key]
	if !ok {
		return dispatch.Issue{}, fmt.Errorf("no issue %s on the board", key)
	}
	return dispatch.Issue{Key: s.Issue, Project: s.Project, Title: s.Issue, Status: s.Status, HandedOver: s.Labeled, LastSeq: s.Revision}, nil
}

type perIssueSnapshots struct {
	dispatch.TaskIssueClient
	board *perIssueBoard
}

func (c perIssueSnapshots) WorkflowSnapshot(_ context.Context, key string) (dispatch.WorkflowSnapshot, error) {
	s, ok := c.board.snapshots[key]
	if !ok {
		return dispatch.WorkflowSnapshot{}, fmt.Errorf("no snapshot of %s on the board", key)
	}
	return *s, nil
}

// TestANativeNoticeOfAnIntermediateReopenedToIceboxChangesNeitherIssue delivers another project's
// stop notices through the native issue worker to an intermediate this daemon closed and a person
// reopened to icebox (done here, icebox in Dispatch), and to the running issue beneath it. Such an
// intermediate is inactive: the stop passes through it and leaves it as it stands (R36, parked
// intermediate), so its own notice changes neither it nor the issue beneath, and the issue beneath
// stops on its own notice. The controls: an active intermediate takes its own notice, and an issue
// reopened to icebox with nothing beneath it is held by its notice.
func TestANativeNoticeOfAnIntermediateReopenedToIceboxChangesNeitherIssue(t *testing.T) {
	t.Parallel()
	const root, mid, leaf, source = "LEGION-420", "LEGION-421", "LEGION-422", "OTHER-1"
	person := dispatch.Actor{Kind: "user", ID: "smoke"}
	notice := func(key string, seq, bySeq int64) json.RawMessage {
		return issueEvent(key, seq, intake.StopReachedEventType, person, map[string]any{"by": source, "by_seq": bySeq, "cause": "backlog"})
	}
	for _, tc := range []struct {
		name     string
		active   bool // the intermediate runs
		beneath  bool // the running issue stands beneath the intermediate
		wantHeld bool // the intermediate's own notice holds it
	}{
		{name: "an intermediate closed here and reopened to icebox", beneath: true},
		{name: "control: an active intermediate", active: true, beneath: true, wantHeld: true},
		{name: "control: an issue reopened to icebox with nothing beneath it", wantHeld: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			pool, records := isolatedOutboxPool(t), record.NewStore()
			under, between := root, mid
			putOutboxIssue(t, pool, records, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: "LEGION", Tree: root, Title: root, Phase: phase.Implementing, Generation: 1, Status: "in_progress",
				DispatchStatus: "in_progress", Rank: "U", LastDispatchSeq: 1, HandedOver: true})
			intermediate := record.Issue{Key: mid, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: "LEGION", Tree: root, Parent: &under, Title: mid, Phase: phase.Done, Generation: 1, Status: record.DoneStatus,
				DispatchStatus: "icebox", Rank: "V", LastDispatchSeq: 1}
			if tc.active {
				intermediate.Phase, intermediate.Status, intermediate.DispatchStatus = phase.Implementing, "in_progress", "in_progress"
			}
			putOutboxIssue(t, pool, records, intermediate)
			children := map[string][]dispatch.IssueSummary{root: {{Key: mid, Status: intermediate.DispatchStatus, Parent: &under}}}
			if tc.beneath {
				putOutboxIssue(t, pool, records, record.Issue{Key: leaf, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
					Project: "LEGION", Tree: root, Parent: &between, Title: leaf, Phase: phase.Implementing, Generation: 1, Status: "in_progress",
					DispatchStatus: "in_progress", Rank: "W", LastDispatchSeq: 2})
				children[mid] = []dispatch.IssueSummary{{Key: leaf, Status: "in_progress", Parent: &between}}
				worker := mustClaimToken(t, leaf, claim.RoleImplementer)
				if _, err := pool.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file,
					state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
					values ($1, 'legion', $2, $3, $4, 1, 'ses-leaf', '/sessions/leaf.jsonl', 'idle', 0, 0, 0, 0)`,
					string(worker), root, leaf, string(claim.RoleImplementer)); err != nil {
					t.Fatalf("seed the implementer claim of %s: %v", leaf, err)
				}
			}
			receipt := func(key string) int64 {
				t.Helper()
				seen, err := store.ReadOnly(ctx, pool, "read the receipts of "+key, func(ctx context.Context, tx pgx.Tx) (map[string]record.StopSeen, error) {
					return records.StopsSeen(ctx, tx, key)
				})
				if err != nil {
					t.Fatal(err)
				}
				return seen[source].BySeq
			}
			board := &perIssueBoard{
				nativeStopBoard: &nativeStopBoard{events: map[int64]json.RawMessage{1002: notice(mid, 2, 9), 1003: notice(leaf, 3, 9)}, children: children},
				snapshots: map[string]*dispatch.WorkflowSnapshot{
					mid:  {Issue: mid, Project: "LEGION", Open: true, Labeled: false, Status: intermediate.DispatchStatus, Revision: 2},
					leaf: {Issue: leaf, Project: "LEGION", Open: true, Labeled: false, Status: "in_progress", Revision: 3},
				},
			}
			engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
			engine.UseTaskSynchronize()
			queue := nativeStopQueue(t, pool, records, board, engine)
			queue.client = perIssueSnapshots{board: board}

			if err := queue.reconcile(ctx, intake.IssueHint{Issue: mid, Kind: intake.StopReachedEventType, Event: 1002, Revision: 2}); err != nil {
				t.Fatalf("the worker's read of %s's own notice: %v", mid, err)
			}
			got := readIssue(t, pool, mid)
			if tc.wantHeld {
				if got.StoppedBy != source || receipt(mid) != 9 {
					t.Fatalf("control: %s at %s here, %s in Dispatch, after its own notice is stopped by %q with receipt %d; want it held by %s at 9",
						mid, got.Status, got.DispatchStatus, got.StoppedBy, receipt(mid), source)
				}
				return
			}
			if got.StoppedBy != "" || receipt(mid) != 0 || got.Status != record.DoneStatus || got.DispatchStatus != "icebox" {
				t.Fatalf("%s, done here and icebox in Dispatch with %s running beneath, after its own notice stands at %s, %s in Dispatch, stopped by %q with receipt %d; want it as it stood, unmarked, no receipt",
					mid, leaf, got.Status, got.DispatchStatus, got.StoppedBy, receipt(mid))
			}
			if below := readIssue(t, pool, leaf); below.StoppedBy != "" || !record.InWorkflow(*below) || receipt(leaf) != 0 {
				t.Fatalf("%s beneath the inactive %s after %s's own notice stands at %s/%s, stopped by %q with receipt %d; want it running until its own notice",
					leaf, mid, mid, below.Phase, below.Status, below.StoppedBy, receipt(leaf))
			}
			if err := queue.reconcile(ctx, intake.IssueHint{Issue: leaf, Kind: intake.StopReachedEventType, Event: 1003, Revision: 3}); err != nil {
				t.Fatalf("the worker's read of %s's own notice: %v", leaf, err)
			}
			if below := readIssue(t, pool, leaf); below.StoppedBy != source || record.InWorkflow(*below) || receipt(leaf) != 9 {
				t.Fatalf("%s after its own notice stands at %s/%s, stopped by %q with receipt %d; want it stopped by %s at 9",
					leaf, below.Phase, below.Status, below.StoppedBy, receipt(leaf), source)
			}
		})
	}
}
