package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func TestBlockerMergeCacheRejectsPreviousLocalGeneration(t *testing.T) {
	t.Parallel()
	ctx := cutoverContext(t)
	st, err := store.Open(ctx, blockersDatabase(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	const project, blocker, repo = "LEGION", "LEGION-1", "acme/widgets"
	const seq = 7
	readAt := time.Unix(120, 0).UTC()
	now := readAt.Add(time.Second)
	records := record.NewStoreWithBlockerMerges(project, time.Minute, func() time.Time { return now })
	engine := workflow.New(records, workflow.Config{Project: project, Clock: func() time.Time { return now }},
		quietLogger(), workflowtest.Core)
	issue := record.Issue{Key: blocker, Title: blocker, Project: project, Tree: blocker,
		Repo: repo, GitHubRepo: repo, DefaultBranch: "main", Generation: 1,
		Status: "in_progress", DispatchStatus: "in_progress", Rank: "U", LastDispatchSeq: seq}
	earlier := readAt.Add(-time.Minute)
	if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, records, issue, phase.Verifying); err != nil {
			return err
		}
		if _, err := records.PutMergeSnapshot(ctx, tx, blocker, record.Merge{
			Repo: repo, Number: 12, Base: "main", Head: cutoverHead, SHA: cutoverHead, MergedAt: readAt,
		}); err != nil {
			return err
		}
		if err := records.PutDispatchIssue(ctx, tx, record.DispatchReading{
			Key: blocker, Project: project, Seq: seq, Status: record.Carry(issue.Status),
		}); err != nil {
			return err
		}
		return records.PutBlockerMergeReads(ctx, tx, []record.BlockerMerge{{
			Issue: blocker, Seq: seq, ReadAt: readAt, Known: true, Repo: repo, LegionRun: true,
			LocalGeneration: 1, CreatedAt: earlier,
			Plans:  []record.BlockerPlan{{Generation: 1, MadeAt: earlier, Merging: []string{"ship"}, NeedsKnown: true}},
			Merges: []record.BlockerTaskMerge{{Generation: 1, Task: "ship", Repo: repo, Number: 12, StartedAt: earlier}},
			Pulls: []record.BlockerPull{{Repo: repo, HeadRepo: repo, Number: 12, Branch: "feature/ship",
				Base: "main", DefaultBranch: "main", State: record.PullRequestMerged, CreatedAt: earlier, ClosedAt: readAt, MergedAt: readAt}},
		}})
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		read := func() *record.BlockerMerge {
			t.Helper()
			rows, err := records.DispatchIssuesOf(ctx, tx, []string{blocker})
			if err != nil {
				t.Fatal(err)
			}
			if len(rows) != 1 || rows[0].Seq != seq {
				t.Fatalf("mirror = %+v, want one row at unchanged sequence %d", rows, seq)
			}
			return rows[0].Merge
		}
		if got := read(); got == nil || !got.MergedAt(now) {
			t.Fatalf("the cached first-generation plan did not prove a merge: %+v", got)
		}
		started, err := engine.StartRequestedChange(ctx, tx, blocker, workflow.Request{
			Requester: record.RequesterPerson, Text: "Change the shipped code.", Person: "operator",
		}, workflow.ChangePlace{})
		if err != nil {
			return err
		}
		if started == nil || started.Generation != 2 {
			t.Fatalf("next change = %+v, want generation 2", started)
		}
		if got := read(); got != nil {
			t.Fatalf("cached first-generation merge remained valid after generation two started: %+v", got)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
