package daemon

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/admit"
	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
)

func TestAMergedIssuesCloseLandsOnScratchDispatchWhenItsOwnEchoArrivesLate(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		late func(s *lateEchoScratch)
	}{
		{name: "the echo of the daemon's testing arrives after its move to merging", late: func(s *lateEchoScratch) {
			testing := s.writes("testing")
			s.movesToMerging()
			s.writes("retro")
			s.deliverThrough(testing)
			s.merges()
			s.writesStatuses()
		}},
		{name: "the echo of the daemon's retro arrives after its move to verifying", late: func(s *lateEchoScratch) {
			s.deliverThrough(s.writes("testing"))
			s.movesToMerging()
			retro := s.writes("retro")
			s.merges()
			s.writesStatuses()
			s.deliverThrough(retro)
		}},
		{name: "control: each echo arrives before the daemon's next move", late: func(s *lateEchoScratch) {
			s.deliverThrough(s.writes("testing"))
			s.movesToMerging()
			s.deliverThrough(s.writes("retro"))
			s.merges()
			s.writesStatuses()
			s.deliverThrough(s.shown().LastSeq)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newLateEchoScratch(t)
			tc.late(s)
			s.readsChecks()
			s.writesStatuses()
			if issue := storedIssueOf(t, context.Background(), s.pool, s.records, s.issue); issue.Phase != phase.Done || issue.Status != record.DoneStatus {
				t.Fatalf("the issue's record = phase %s, status %s, want done at phase done", issue.Phase, issue.Status)
			}
			var shown struct {
				Status   string  `json:"status"`
				ClosedAt *string `json:"closed_at"`
			}
			dispatchCall(t, s.baseURL, http.MethodGet, "/api/v1/issues/"+s.issue, nil, &shown)
			if shown.Status != record.DoneStatus || shown.ClosedAt == nil {
				t.Fatalf("scratch Dispatch shows %s at status %s with closed_at %v after the daemon closed it, want done with a closed_at", s.issue, shown.Status, shown.ClosedAt)
			}
		})
	}
}

type lateEchoScratch struct {
	t         *testing.T
	baseURL   string
	issue     string
	client    *dispatch.HTTPClient
	pool      *store.Pool
	records   record.Store
	engine    *workflow.Engine
	admission *admit.Admission
	runner    *outbox
	applied   int64
}

func newLateEchoScratch(t *testing.T) *lateEchoScratch {
	t.Helper()
	baseURL, token := startScratchDispatch(t)
	key := createScratchDispatchIssue(t, baseURL, "legion")
	dispatchCall(t, baseURL, http.MethodPut, "/api/v1/projects/LEGION/default-repository", map[string]any{"repo": "acme/widgets"}, nil)
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
	admission := admit.New(records, engine, 10, "LEGION", quietLogger())
	client := dispatch.New(baseURL, api.DaemonAPIVersion(), dispatch.BearerTransport(token, nil))
	s := &lateEchoScratch{t: t, baseURL: baseURL, issue: key, client: client, pool: pool, records: records, engine: engine, admission: admission,
		runner: &outbox{dispatchProject: "LEGION", pool: pool, records: records, dispatch: client, handlers: []intake.Handler{engine, admission},
			now: time.Now, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}}
	s.applied = s.writes("in_progress")
	shown := s.shown()
	putOutboxIssue(t, pool, records, record.Issue{Key: key, Tree: key, HandedOver: true, Rank: shown.Rank, Repo: "acme/widgets", DefaultBranch: "main",
		GitHubRepo: "acme/widgets", Project: "LEGION", Title: shown.Title, Phase: phase.Testing, Generation: 1, Status: "testing",
		DispatchStatus: "in_progress", LastDispatchSeq: s.applied})
	holdSlot(t, pool, key)
	openTree(t, pool, "LEGION", key)
	return s
}

func (s *lateEchoScratch) shown() dispatch.Issue {
	s.t.Helper()
	shown, err := s.client.IssueRow(context.Background(), s.issue)
	if err != nil {
		s.t.Fatalf("read %s on scratch Dispatch: %v", s.issue, err)
	}
	return shown
}

func (s *lateEchoScratch) writes(status string) int64 {
	s.t.Helper()
	written, err := s.client.SetStatusAt(context.Background(), s.shown(), status)
	if err != nil {
		s.t.Fatalf("write %s's %s as the daemon: %v", s.issue, status, err)
	}
	return written.LastSeq
}

func (s *lateEchoScratch) deliverThrough(last int64) {
	s.t.Helper()
	for _, event := range loggedEventsAfter(s.t, s.client, s.issue, s.applied) {
		if event.seq > last {
			return
		}
		if event.fact != nil {
			applyOwnWriteFact(s.t, s.pool, fmt.Sprintf("%s-%d", s.issue, event.seq), event.fact, s.engine, s.admission)
			settleOwedPasses(s.t, s.pool, s.engine, s.admission)
		}
		s.applied = event.seq
	}
}

func (s *lateEchoScratch) movesToMerging() {
	s.t.Helper()
	if err := store.Transact(context.Background(), s.pool, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := s.records.Issue(ctx, tx, s.issue)
		if err != nil {
			return err
		}
		issue.Status = "retro"
		if _, err := seedIssueAt(ctx, tx, s.records, *issue, phase.Merging); err != nil {
			return err
		}
		return s.records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: s.issue,
			Repo: "acme/widgets", Number: 42, Branch: claim.IssueBranch(s.issue), HeadSHA: "head"})
	}); err != nil {
		s.t.Fatalf("move %s to merging: %v", s.issue, err)
	}
}

func (s *lateEchoScratch) merges() {
	s.t.Helper()
	ctx := context.Background()
	if _, err := intake.ApplyFact(ctx, s.pool, "github", "merged-42",
		intake.PullRequestMerged{Repo: "acme/widgets", Number: 42, MergeSHA: "merge-42"}, s.engine, s.admission); err != nil {
		s.t.Fatalf("apply the merge: %v", err)
	}
	if issue := storedIssueOf(s.t, ctx, s.pool, s.records, s.issue); issue.Phase != phase.Verifying {
		s.t.Fatalf("the merged issue stands in %s, want verifying", issue.Phase)
	}
}

func (s *lateEchoScratch) readsChecks() {
	s.t.Helper()
	ctx := context.Background()
	if _, err := intake.ApplyFact(ctx, s.pool, "outbox", "read", intake.CloseChecksRead{Issue: s.issue, Generation: 1, ReadAt: time.Now().Add(time.Second),
		Answer: &record.CheckReadAnswer{Results: dispatch.IssueResults{Issue: s.issue}}}, s.engine, s.admission); err != nil {
		s.t.Fatalf("apply the read of the checks: %v", err)
	}
	if _, err := s.pool.Exec(ctx, "delete from outbox where issue = $1 and kind in ('close_read', 'close_wait_publish')", s.issue); err != nil {
		s.t.Fatalf("finish the close's other rows: %v", err)
	}
}

func (s *lateEchoScratch) writesStatuses() {
	s.t.Helper()
	if drained, _ := s.runner.drain(context.Background(), s.issue, []record.OutboxKind{record.OutboxKindDispatchStatus}); !drained {
		s.t.Fatalf("the status lane of %s did not drain", s.issue)
	}
}
