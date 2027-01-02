package daemon

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/admit"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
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
		{name: "the echo of the daemon's in_progress arrives after its move to merging", late: func(s *lateEchoScratch) {
			active := s.writes("in_progress")
			s.movesToMerging()
			s.writes("retro")
			s.deliverThrough(active)
			s.merges()
			s.writesStatuses()
		}},
		{name: "the echo of the daemon's retro arrives after its move to verifying", late: func(s *lateEchoScratch) {
			s.deliverThrough(s.writes("in_progress"))
			s.movesToMerging()
			retro := s.writes("retro")
			s.merges()
			s.writesStatuses()
			s.deliverThrough(retro)
		}},
		{name: "control: each echo arrives before the daemon's next move", late: func(s *lateEchoScratch) {
			s.deliverThrough(s.writes("in_progress"))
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
			s.closesDelivered()
			if issue := storedIssueOf(t, context.Background(), s.pool, s.records, s.issue); issue.Phase != phase.Done || issue.Status != record.DoneStatus {
				t.Fatalf("the issue's record = phase %s, status %s, want done at phase done", issue.Phase, issue.Status)
			}
			var shown struct {
				Status   string  `json:"status"`
				ClosedAt *string `json:"closed_at"`
			}
			dispatchCall(t, s.board.base, http.MethodGet, "/api/v1/issues/"+s.issue, nil, &shown)
			if shown.Status != record.DoneStatus || shown.ClosedAt == nil {
				t.Fatalf("scratch Dispatch shows %s at status %s with closed_at %v after the daemon closed it, want done with a closed_at", s.issue, shown.Status, shown.ClosedAt)
			}
		})
	}
}

type lateEchoScratch struct {
	t         *testing.T
	board     *scratchDispatch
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
	board := startScratchDispatchOn(t, scratchDispatchOptions{})
	key := createScratchDispatchIssue(t, board.base, "legion")
	dispatchCall(t, board.base, http.MethodPatch, "/api/v2/projects/LEGION", map[string]any{"default_repository": "acme/widgets"}, nil)
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
	admission := admit.New(records, engine, 10, "LEGION", quietLogger())
	cfg := config.Config{Project: "LEGION", DispatchURL: board.base, DispatchTokenBroker: true}
	identity := sharedScratchBroker().withDaemonIdentity(nil)
	transport, err := settledDispatch(t.Context(), cfg, func(name string) string {
		value, _ := envValue(identity, name)
		return value
	}, quietLogger())
	if err != nil {
		t.Fatalf("authenticate the daemon to scratch Dispatch: %v", err)
	}
	client := daemonDispatchClient(cfg, transport, "")
	s := &lateEchoScratch{t: t, board: board, issue: key, client: client, pool: pool, records: records, engine: engine, admission: admission,
		runner: &outbox{dispatchProject: "LEGION", pool: pool, records: records, dispatch: client, closeState: client.ReadCloseState, handlers: []intake.Handler{engine, admission},
			now: time.Now, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}}
	shown := s.shown()
	s.applied = shown.LastSeq
	putOutboxIssue(t, pool, records, record.Issue{Key: key, Tree: key, HandedOver: true, Rank: shown.Rank, Repo: "acme/widgets", DefaultBranch: "main",
		GitHubRepo: "acme/widgets", Project: "LEGION", Title: shown.Title, Phase: phase.Testing, Generation: 1, Status: "in_progress",
		DispatchStatus: shown.Status, LastDispatchSeq: s.applied})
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
			id := fmt.Sprintf("%s-%d", s.issue, event.seq)
			result, err := intake.ApplyFact(s.t.Context(), s.pool, "dispatch", id, event.fact, s.engine, s.admission)
			if err != nil || result.Refusal != nil {
				s.t.Fatalf("apply %s (%T): refusal %v, error %v", id, event.fact, result.Refusal, err)
			}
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
			Repo: "acme/widgets", Number: 42, Branch: claim.IssueBranch(s.issue), HeadSHA: strings.Repeat("a", 40)})
	}); err != nil {
		s.t.Fatalf("move %s to merging: %v", s.issue, err)
	}
}

func (s *lateEchoScratch) merges() {
	s.t.Helper()
	takeObservedMerge(s.t, s.pool, s.records, s.engine, s.issue, "acme/widgets", 42, strings.Repeat("b", 40), time.Now())
	if issue := storedIssueOf(s.t, s.t.Context(), s.pool, s.records, s.issue); issue.Phase != phase.Verifying {
		s.t.Fatalf("the merged issue stands in %s, want verifying", issue.Phase)
	}
}

func (s *lateEchoScratch) closesDelivered() {
	s.t.Helper()
	ctx := s.t.Context()
	issue := storedIssueOf(s.t, ctx, s.pool, s.records, s.issue)
	merge := issue.Merge
	s.recordDispatchMerge(merge)
	shown := s.shown()
	snapshot := deliveredSnapshot(s.issue, func(snapshot *dispatch.WorkflowSnapshot) {
		snapshot.Status, snapshot.Revision = shown.Status, shown.LastSeq
		snapshot.PullRequests = []dispatch.WorkflowPull{{Repository: merge.Repo, Number: merge.Number,
			Head: merge.Head, Merge: merge.SHA, State: "merged", Base: merge.Base, Protected: true}}
		snapshot.Checks = nil
	})
	var receipt dispatch.CloseRecord
	var closeErr error
	s.runner.requestClose = func(ctx context.Context, key string, request dispatch.CloseRequest) (dispatch.CloseRecord, error) {
		receipt, closeErr = s.client.RequestClose(ctx, key, request)
		return receipt, closeErr
	}
	w := workflowRuntime{pool: s.pool, records: s.records, engine: s.engine}
	if err := w.closeDelivered(ctx, snapshot); err != nil {
		s.t.Fatalf("request the verified close of %s: %v", s.issue, err)
	}
	s.writesStatuses()
	if closeErr != nil || receipt.Issue != s.issue || receipt.Outcome != closedOutcome || receipt.Revision <= shown.LastSeq {
		s.t.Fatalf("scratch Dispatch's close of %s at revision %d answered %+v (%v)", s.issue, shown.LastSeq, receipt, closeErr)
	}
	s.deliverThrough(receipt.Revision)
}

func (s *lateEchoScratch) recordDispatchMerge(merge record.Merge) {
	s.t.Helper()
	ctx := s.t.Context()
	conn, err := pgx.Connect(ctx, s.board.database)
	if err != nil {
		s.t.Fatalf("open scratch Dispatch's database: %v", err)
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, $2, $3, '{}', now())`, merge.Repo, merge.Base, merge.SHA); err != nil {
		s.t.Fatalf("record the default branch of %s on scratch Dispatch: %v", merge.Repo, err)
	}
	if _, err := conn.Exec(ctx, `insert into pull_request_heads
		(repo, number, head_sha, head_ref, base_ref, state, issue_key, event_at, checked_at, merge_commit_sha, merged_at, attribution_complete)
		values ($1, $2, $3, $4, $5, 'merged', $6, $7, now(), $8, $7, true)`,
		merge.Repo, merge.Number, merge.Head, claim.IssueBranch(s.issue), merge.Base, s.issue, merge.MergedAt, merge.SHA); err != nil {
		s.t.Fatalf("record the merge of %s on scratch Dispatch: %v", s.issue, err)
	}
}

func (s *lateEchoScratch) writesStatuses() {
	s.t.Helper()
	if drained, _ := s.runner.drain(context.Background(), s.issue, []record.OutboxKind{record.OutboxKindDispatchStatus}); !drained {
		s.t.Fatalf("the status lane of %s did not drain", s.issue)
	}
}
