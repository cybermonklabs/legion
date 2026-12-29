package daemon

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func (r *flowDeliveryRig) wantLegacyRepositories(first time.Time, want ...string) {
	r.t.Helper()
	var at time.Time
	if err := r.pool.QueryRow(r.t.Context(), `select first_boot_at from flow_boots where project=$1`, r.issue.Project).Scan(&at); err != nil || !at.Equal(first) {
		r.t.Fatalf("first boot: got %v (%v), want %v", at, err, first)
	}
	var got []string
	for repo, reasons := range r.readFlowReasons() {
		if slices.Contains(reasons, "merges-before-record") {
			got = append(got, repo)
		}
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		r.t.Fatalf("legacy repositories at %v: got %v, want %v", r.now, got, want)
	}
	var delivered int
	if err := r.pool.QueryRow(r.t.Context(), `select count(*) from flow_runs where project=$1 and delivered_at is not null`, r.issue.Project).Scan(&delivered); err != nil || delivered != 0 {
		r.t.Fatalf("legacy deliveries at %v: got %d (%v), want 0", r.now, delivered, err)
	}
}

func TestFlowActiveBeforeRecordIsUnknownUntilItLeaves(t *testing.T) {
	t.Parallel()
	r := newFlowDelivery(t, phase.Implementing)
	if _, err := r.pool.Exec(t.Context(), `delete from flow_runs where id=$1`, r.run); err != nil {
		t.Fatal(err)
	}
	r.fact("first-boot", intake.DaemonBooted{Boot: 1})
	wantUnseeded := func(want bool) {
		t.Helper()
		var got bool
		if err := r.pool.QueryRow(t.Context(), `select exists (select 1 from flow_unseeded where project=$1 and issue=$2)`,
			r.issue.Project, r.issue.Key).Scan(&got); err != nil || got != want {
			t.Fatalf("the old run needs seeding: got %t (%v), want %t", got, err, want)
		}
		if unknown := slices.Contains(r.readFlowReasons()[r.issue.Repo], "runs-before-record"); unknown != want {
			t.Fatalf("the in-flight reading reports a pre-record run: got %t, want %t", unknown, want)
		}
	}
	wantUnseeded(true)
	r.fact("leave", intake.DispatchIssue{Key: r.issue.Key, ResolvedRepo: r.issue.Repo, Seq: 2, Type: "issue.updated",
		Status: "backlog", Title: r.issue.Title, Rank: r.issue.Rank, HandedOver: true})
	wantUnseeded(false)
}

func (r *flowDeliveryRig) readFlowReasons() map[string][]string {
	r.t.Helper()
	w := workflowRuntime{pool: r.pool, dispatchProject: r.issue.Project}
	var reasons map[string][]string
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		var err error
		reasons, err = w.flowReadingReasons(ctx, tx, r.now)
		return err
	})
	return reasons
}

func TestNativeFlowBootKeepsPreRecordMergesUnknown(t *testing.T) {
	t.Parallel()
	const project = "FLOW"
	st := openOutboxStore(t, isolatedOutboxPool(t))
	first := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	r := &flowDeliveryRig{t: t, pool: st.Pool(), records: record.NewStore(), issue: record.Issue{Project: project}, now: first}
	w := &workflowRuntime{bootStore: st, pool: r.pool, records: r.records, dispatchProject: project}
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		for _, row := range []struct {
			number    int
			repo      string
			snapshot  bool
			mergedRow bool
			own       bool
			heldTask  bool
			ownOpen   bool
		}{
			{21, "acme/a", true, true, true, false, false},
			{22, "acme/b", false, false, false, false, false},
			{23, "acme/linked", true, true, false, false, false},
			{24, "acme/row-only", false, true, true, false, false},
			{25, "acme/snapshot-only", true, false, false, false, false},
			{26, "acme/held-task", false, true, true, true, false},
			{27, "acme/linked-with-own", true, true, false, false, true},
			{28, "acme/link-not-taken", false, true, false, false, false},
		} {
			issue := runningRoot(fmt.Sprintf("FLOW-%d", row.number), phase.Done)
			issue.Repo, issue.GitHubRepo, issue.LastDispatchSeq = row.repo, row.repo, 1
			if err := recordtest.WriteIssue(ctx, tx, r.records, issue); err != nil {
				return err
			}
			mergeAt := first.Add(-time.Hour)
			if row.snapshot {
				if _, err := r.records.PutMergeSnapshot(ctx, tx, issue.Key, record.Merge{Number: row.number, Repo: row.repo,
					Head: "old-head", SHA: "old-merge", Base: "main", MergedAt: mergeAt}); err != nil {
					return err
				}
			}
			if !row.mergedRow {
				continue
			}
			branch, task := "linked-work", ""
			if row.own {
				branch = claim.IssueBranch(issue.Key)
			} else if err := r.records.ReplacePullRequestLinks(ctx, tx, issue.Key, []record.PullRequestLink{{Repo: row.repo, Number: row.number}}); err != nil {
				return err
			}
			if row.heldTask {
				task = "a"
				version := record.PlanVersion{Issue: issue.Key, Generation: issue.Generation, Source: record.PlanSourceDefault, GivenAt: mergeAt}
				if err := r.records.PutPlan(ctx, tx, version, []record.PlanTask{
					{Issue: issue.Key, Generation: issue.Generation, Task: "a", State: record.TaskDone, Branch: branch},
					{Issue: issue.Key, Generation: issue.Generation, Task: "b", State: record.TaskHeld, Branch: claim.TaskBranch(issue.Key, "b")},
				}, nil); err != nil {
					return err
				}
			}
			if err := r.records.PutPullRequest(ctx, tx, record.PullRequest{Issue: issue.Key, Repo: row.repo,
				Number: row.number, Task: task, Branch: branch, Base: "main", HeadSHA: "old-head", MergeSHA: "old-merge",
				State: record.PullRequestMerged, MergedAsOwn: row.own, MergedAt: mergeAt}); err != nil {
				return err
			}
			if row.ownOpen {
				if err := r.records.PutPullRequest(ctx, tx, record.PullRequest{Issue: issue.Key, Repo: row.repo,
					Number: 100 + row.number, Branch: claim.IssueBranch(issue.Key), Base: "main", HeadSHA: "own-head",
					State: record.PullRequestOpen}); err != nil {
					return err
				}
			}
		}
		return nil
	})
	want := []string{"acme/a", "acme/linked", "acme/row-only", "acme/snapshot-only"}
	for _, at := range []time.Time{first, first.Add(10 * time.Hour)} {
		if err := w.initFlowBoot(t.Context(), st, at); err != nil {
			t.Fatal(err)
		}
		r.now = at
		r.wantLegacyRepositories(first, want...)
	}
	r.now = first.Add(24 * time.Hour)
	r.wantLegacyRepositories(first)

	const oldKey, oldRepo, oldPull = "FLOW-24", "acme/row-only", 24
	engine := workflow.New(r.records, workflow.Config{Project: project, Clock: func() time.Time { return r.now }}, quietLogger(), workflowtest.Core)
	w.engine = engine
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		issue, err := r.records.Issue(ctx, tx, oldKey)
		if err != nil || issue == nil {
			return fmt.Errorf("read legacy issue %s: %v", oldKey, err)
		}
		if err := engine.ClearGeneration(ctx, tx, *issue, r.now); err != nil {
			return err
		}
		if old, err := r.records.PullRequestByNumber(ctx, tx, oldRepo, oldPull); err != nil || old != nil {
			return fmt.Errorf("legacy pull after generation clear = %v, want no row: %v", old, err)
		}
		issue.Generation++
		issue.Status, issue.DispatchStatus, issue.Phase = "in_progress", "in_progress", phase.Admitted
		if err := recordtest.WriteIssue(ctx, tx, r.records, *issue); err != nil {
			return err
		}
		return r.records.OpenFlowRun(ctx, tx, *issue, r.now, "resume", false)
	})
	snapshot := deliveredSnapshot(oldKey, func(s *dispatch.WorkflowSnapshot) {
		s.Project = project
		s.Plan.Generation = 2
		s.PullRequests[0].Repository = oldRepo
		s.PullRequests[0].Number = oldPull
		s.Checks[0].Repository = oldRepo
	})
	if err := w.closeDelivered(t.Context(), snapshot); err != nil {
		t.Fatal(err)
	}
	var runID int64
	if err := r.pool.QueryRow(t.Context(), `select id from flow_runs where issue = $1 and project = $2 and ended_at is null`, oldKey, project).Scan(&runID); err != nil {
		t.Fatal(err)
	}
	r.wantDelivery(runID, time.Time{})
	r.now = r.now.Add(time.Minute)
	snapshot.PullRequests[0].Number = oldPull + 1
	if err := w.closeDelivered(t.Context(), snapshot); err != nil {
		t.Fatal(err)
	}
	r.wantDelivery(runID, r.now)
}
