package workflow

import (
	"bytes"
	"context"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
)

func queuedStatusRows(t *testing.T, pool *pgxpool.Pool, issue string) []record.StatusWrite {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select payload->>'kind', payload->>'status', coalesce(payload->>'observedStatus', ''),
		coalesce(payload->>'reason', ''), coalesce((payload->>'closeGeneration')::bigint, 0)
		from outbox where kind = 'dispatch_status' and issue = $1 order by id`, issue)
	if err != nil {
		t.Fatalf("read the status rows of %s: %v", issue, err)
	}
	defer rows.Close()
	var writes []record.StatusWrite
	for rows.Next() {
		var write record.StatusWrite
		if err := rows.Scan(&write.Kind, &write.Status, &write.ObservedStatus, &write.Reason, &write.CloseGeneration); err != nil {
			t.Fatalf("scan a status row of %s: %v", issue, err)
		}
		writes = append(writes, write)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the status rows of %s: %v", issue, err)
	}
	return writes
}

func TestCloseRootAsksDispatchToCloseAndTheIssueLeavesOnlyOnDispatchsClose(t *testing.T) {
	t.Parallel()
	root := record.Issue{Key: "LEGION-1", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-1", Project: "LEGION",
		Title: "Root", Generation: 2, Status: "in_progress", DispatchStatus: "in_progress", Rank: "U", LastDispatchSeq: 1}
	for _, tc := range []struct {
		name  string
		issue record.Issue
	}{
		{"a root at admitted", root},
		{"a root in planning", func() record.Issue { r := root; r.Phase = phase.Planning; return r }()},
		{"a root that waits on a person", func() record.Issue {
			r := root
			r.Phase, r.Awaiting = phase.AwaitingPerson, &record.Awaiting{Ask: "ask-1", Since: record.EventMark{Seq: 1, At: time.Date(2026, 9, 22, 12, 0, 0, 0, time.UTC)}}
			return r
		}()},
		{"a child", record.Issue{Key: "LEGION-2", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-1", Parent: new("LEGION-1"),
			Project: "LEGION", Title: "Child", Phase: phase.Planning, Generation: 2, Status: "in_progress", DispatchStatus: "in_progress", Rank: "V", LastDispatchSeq: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			if tc.issue.Phase == "" {
				tc.issue.Phase = phase.Admitted
			}
			if tc.issue.Key != root.Key {
				seedAt(t, pool, func() record.Issue { r := root; r.Phase = phase.Planning; return r }(), phase.Planning)
			}
			seedAt(t, pool, tc.issue, tc.issue.Phase)
			seedTreeLifecycle(t, pool, "LEGION-1")
			if tc.issue.Phase == phase.Admitted {
				seedArchitectClaimIn(t, pool, root.Key, root.Key, root.Generation, supervise.StateWorking)
			}
			var logged bytes.Buffer
			engine := testEngine(config.DesignGateRootIssues, slog.New(slog.NewTextHandler(&logged, nil)))
			apply := func(id string, fact intake.Fact) intake.Result {
				t.Helper()
				result, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "api", id, fact, engine, admissionStub{})
				if err != nil {
					t.Fatalf("apply %s: %v", id, err)
				}
				return result
			}

			if result := apply("close", intake.CloseRoot{Issue: tc.issue.Key, Reason: "the human decided no change is needed"}); result.Refusal != nil {
				t.Fatalf("close refused: %+v; want the request queued for Dispatch's verified close", result.Refusal)
			}
			want := []record.StatusWrite{record.CloseRequest("in_progress", "Closed at its architect's request: the human decided no change is needed", 2)}
			if got := queuedStatusRows(t, pool, tc.issue.Key); len(got) != 1 || got[0] != want[0] {
				t.Fatalf("status rows %+v, want only the close request %+v", got, want)
			}
			before := *issueRecord(t, pool, tc.issue.Key)
			if before.Phase != tc.issue.Phase || before.Status == record.DoneStatus || !record.InWorkflow(before) {
				t.Fatalf("after the request %s = phase %s status %s, want it still at %s in the workflow until Dispatch closes it", tc.issue.Key, before.Phase, before.Status, tc.issue.Phase)
			}
			assertOutboxCount(t, pool, "linger_close", 0)
			assertOutboxCount(t, pool, "supervise", 0)
			if tc.issue.Parent != nil {
				if got := noticesOfKind(t, pool, tc.issue.Key, "child-closed"); len(got) != 0 {
					t.Fatalf("the child close request notified its parent before Dispatch closed it: %+v", got)
				}
			}

			apply("closed", intake.DispatchIssue{Key: tc.issue.Key, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.closed", Status: "done",
				Title: tc.issue.Title, Rank: tc.issue.Rank, Parent: derefParent(tc.issue.Parent), DaemonActor: true})
			if after := *issueRecord(t, pool, tc.issue.Key); record.InWorkflow(after) {
				t.Fatalf("after Dispatch's close %s = phase %s status %s, want it out of the workflow", tc.issue.Key, after.Phase, after.Status)
			}
			if tc.issue.Phase == phase.Admitted {
				ends := superviseRowsOf(t, pool, tc.issue.Key, "end_session")
				var architectEnds int
				for _, end := range ends {
					if end.Reason != "the tree of LEGION-1 lingers" {
						t.Fatalf("session end after Dispatch's close has reason %q, want the linger's reason", end.Reason)
					}
					if end.Role == "architect" {
						architectEnds++
					}
				}
				if architectEnds != 1 {
					t.Fatalf("session ends after Dispatch's close = %+v, want one architect session end", ends)
				}
			}
			if tc.issue.Parent != nil {
				if got := noticesOfKind(t, pool, tc.issue.Key, "child-closed"); len(got) != 1 {
					t.Fatalf("the Dispatch close sent child-closed notices %+v, want exactly one", got)
				}
			}
			if tc.issue.Key == root.Key && tc.issue.Phase == phase.Admitted {
				after := issueRecord(t, pool, root.Key)
				if after.Status != record.DoneStatus || after.Phase != phase.Done || !after.Lingers() {
					t.Fatalf("after Dispatch's close the admitted root = phase %s status %s linger %v, want done and lingering",
						after.Phase, after.Status, after.LingerUntil)
				}
				assertOutboxCount(t, pool, "linger_close", 1)
				rows, err := pool.Query(t.Context(), `select distinct payload->>'reason' from outbox where kind = 'supervise' and payload->>'op' = 'end_session'`)
				if err != nil {
					t.Fatalf("read the queued session ends: %v", err)
				}
				reasons, err := pgx.CollectRows(rows, pgx.RowTo[string])
				if err != nil || len(reasons) != 1 || reasons[0] != "the tree of LEGION-1 lingers" {
					t.Fatalf("end-session reasons %q, %v, want only the linger's reason", reasons, err)
				}
				apply("linger", intake.LingerExpired{Issue: root.Key, Generation: root.Generation})
				want := []string{
					`msg="workflow: issue left the workflow" issue=LEGION-1 tree=LEGION-1 status=done`,
					`msg="workflow: tree lingers" tree=LEGION-1 generation=2 until=2026-09-23T01:00:00.000Z`,
					`msg="workflow: linger closed the tree" tree=LEGION-1 generation=2 issues=1`,
				}
				var got []string
				for _, line := range strings.Split(logged.String(), "\n") {
					_, message, _ := strings.Cut(line, "msg=\"")
					if strings.HasPrefix(message, "workflow: issue left the workflow\"") ||
						strings.HasPrefix(message, "workflow: tree lingers\"") ||
						strings.HasPrefix(message, "workflow: linger closed the tree\"") {
						got = append(got, "msg=\""+message)
					}
				}
				if !slices.Equal(got, want) {
					t.Fatalf("close journal = %q, want %q", got, want)
				}
			}
		})
	}
}

func queuedCloseEvent(t *testing.T, pool *pgxpool.Pool, key string) intake.DispatchIssue {
	t.Helper()
	issue := storedIssue(t, pool, key)
	writes := slices.DeleteFunc(queuedStatusRows(t, pool, key), record.StatusWrite.OnlyLooks)
	if len(writes) != 1 || writes[0].Kind != record.CloseStatusRow || writes[0].Status != record.DoneStatus ||
		writes[0].ObservedStatus != issue.DispatchStatus || writes[0].CloseGeneration != issue.Generation {
		t.Fatalf("%s's status rows = %+v, want one verified close of generation %d over %q", key, writes, issue.Generation, issue.DispatchStatus)
	}
	if issue.Status == record.DoneStatus || !record.InWorkflow(issue) {
		t.Fatalf("%s stands at %s with status %q before Dispatch closes it, want it in the workflow", key, issue.Phase, issue.Status)
	}
	return intake.DispatchIssue{Key: key, Seq: issue.LastDispatchSeq + 1, Type: "issue.closed", Status: record.DoneStatus,
		Title: issue.Title, Parent: derefParent(issue.Parent), Rank: issue.Rank, ResolvedRepo: issue.Repo, HandedOver: issue.HandedOver, DaemonActor: true}
}

func derefParent(parent *string) string {
	if parent == nil {
		return ""
	}
	return *parent
}

func TestCloseRootReplacesTheIssuesQueuedStatusRows(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := migratedPool(t)
	seedAt(t, pool, record.Issue{Key: "LEGION-1", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-1", Project: "LEGION",
		Title: "Root", Phase: phase.Planning, Generation: 2, Status: "in_progress", DispatchStatus: "todo", Rank: "U", LastDispatchSeq: 1}, phase.Planning)
	seedTreeLifecycle(t, pool, "LEGION-1")
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	row, err := record.NewOutboxRow("LEGION-1", record.OrdinaryStatusWrite("in_progress", "todo", ""), time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if err := record.NewStore().Enqueue(ctx, tx, row); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "api", "close", intake.CloseRoot{Issue: "LEGION-1", Reason: "moot"},
		testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
		t.Fatalf("apply the close: %v", err)
	}
	if got := queuedStatusRows(t, pool, "LEGION-1"); len(got) != 1 || got[0].Kind != record.CloseStatusRow {
		t.Fatalf("status rows %+v, want the queued start dropped and the close request alone", got)
	}
}

func TestCloseRootOfAnIssueDispatchShowsDoneLeavesWithNoRequest(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedAt(t, pool, record.Issue{Key: "LEGION-1", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-1", Project: "LEGION",
		Title: "Root", Phase: phase.Planning, Generation: 3, NextChange: 3, Status: "in_progress", DispatchStatus: record.DoneStatus, Rank: "U", LastDispatchSeq: 4}, phase.Planning)
	seedTreeLifecycle(t, pool, "LEGION-1")
	if _, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "api", "close", intake.CloseRoot{Issue: "LEGION-1", Reason: "the next change is moot"},
		testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
		t.Fatalf("apply the close: %v", err)
	}
	if got := queuedStatusRows(t, pool, "LEGION-1"); len(got) != 0 {
		t.Fatalf("status rows %+v, want none: Dispatch already shows the issue done", got)
	}
	if after := *issueRecord(t, pool, "LEGION-1"); record.InWorkflow(after) {
		t.Fatalf("after the close LEGION-1 = phase %s status %s, want it out of the workflow, as Dispatch shows it done", after.Phase, after.Status)
	}
}

func TestAPhaseChangeIsOneJournalLine(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedIssue(t, pool, record.Issue{Key: "LEGION-1", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: "LEGION-1", Project: "LEGION", Title: "Root", Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: "U"})
	seedTreeLifecycle(t, pool, "LEGION-1")
	var logged bytes.Buffer
	engine := testEngine(config.DesignGateOff, slog.New(slog.NewTextHandler(&logged, nil)))
	if _, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "api", "gate", intake.GateRegistered{Issue: "LEGION-1", ArtifactID: "art-1", Version: 1}, engine, admissionStub{}); err != nil {
		t.Fatalf("register the gate: %v", err)
	}
	startUnblockedChildren(t, pool, engine)
	var got []string
	for _, line := range strings.Split(strings.TrimSpace(logged.String()), "\n") {
		if strings.Contains(line, `msg="workflow: phase changed"`) {
			got = append(got, line[strings.Index(line, "msg="):])
		}
	}
	if len(got) != 1 {
		t.Fatalf("phase lines %q, want one, of the move from admitted to planning", got)
	}
	for _, attr := range []string{" issue=LEGION-1 ", " tree=LEGION-1 ", " from=admitted ", " to=planning ", " trigger=gate_opened ", " status=in_progress "} {
		if !strings.Contains(got[0]+" ", attr) {
			t.Fatalf("the phase line %q, want it to carry %q", got[0], strings.TrimSpace(attr))
		}
	}
}
