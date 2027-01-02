package workflow

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

func TestAChildLeavingTheWorkflowNeverClosesItsTree(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		fact   intake.Fact
		notice record.NoticeKind
		op     string
	}{
		{name: "closed by a human", fact: intake.DispatchIssue{Key: "LEGION-209", ResolvedRepo: "sjawhar/legion", Seq: 2, Type: "issue.closed", Status: "done", Title: "child", Parent: "LEGION-208", Rank: "V"}, notice: "child-closed", op: "issue_close"},
		{name: "moved to backlog", fact: intake.DispatchIssue{Key: "LEGION-209", ResolvedRepo: "sjawhar/legion", Seq: 2, Type: "issue.updated", Status: "backlog", Title: "child", Parent: "LEGION-208", Rank: "V"}, notice: "child-status", op: "end_session"},
		{name: "moved to icebox", fact: intake.DispatchIssue{Key: "LEGION-209", ResolvedRepo: "sjawhar/legion", Seq: 2, Type: "issue.updated", Status: "icebox", Title: "child", Parent: "LEGION-208", Rank: "V"}, notice: "child-status", op: "end_session"},
		{name: "moved to triage", fact: intake.DispatchIssue{Key: "LEGION-209", ResolvedRepo: "sjawhar/legion", Seq: 2, Type: "issue.updated", Status: "triage", Title: "child", Parent: "LEGION-208", Rank: "V"}, notice: "child-status", op: "end_session"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			now := time.Date(2026, 9, 23, 4, 0, 0, 0, time.UTC)
			seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 7, Status: "in_progress", Rank: "U", LastDispatchSeq: 1}, phase.Implementing)
			parent := "LEGION-208"
			seedAt(t, pool, record.Issue{Key: "LEGION-209", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "child", Parent: &parent, Phase: phase.Merging, Generation: 7, Status: "retro", Rank: "V", LastDispatchSeq: 1}, phase.Merging)
			seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: "implementer"})
			seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-209", Role: claim.RoleMerger, Claim: "child-merger", HandoffCommit: "head-43"})
			seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-209", Repo: "sjawhar/legion", Number: 43, Branch: "legion/LEGION-209", HeadSHA: "head-43", Failing: []string{}})
			engine := New(record.NewStore(), Config{Project: "LEGION", Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, ProductionCheckRole: claim.RoleTester, Repositories: testRepositories, Clock: func() time.Time { return now }}, nil, testCore)

			result, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "api", "child-leaves", tc.fact, engine, admissionStub{})
			if err != nil || result.Refusal != nil {
				t.Fatalf("ApplyFact = %#v, %v", result, err)
			}
			var rootPhase phase.Phase
			var lingering bool
			if err := pool.QueryRow(context.Background(), "select phase, linger_until is not null from issues where key = 'LEGION-208'").Scan(&rootPhase, &lingering); err != nil {
				t.Fatalf("read root: %v", err)
			}
			if rootPhase != phase.Implementing || lingering {
				t.Fatalf("root phase=%s lingering=%t, want implementing and no linger", rootPhase, lingering)
			}
			var childPhase phase.Phase
			if err := pool.QueryRow(context.Background(), "select phase from issues where key = 'LEGION-209'").Scan(&childPhase); err != nil {
				t.Fatalf("read child: %v", err)
			}
			if childPhase != phase.Done {
				t.Fatalf("child phase = %s, want parked in done", childPhase)
			}
			assertOutboxCount(t, pool, "linger_close", 0)
			stopped := superviseRequests(t, pool, tc.op)
			for _, role := range claim.Roles {
				if stopped["LEGION-209/"+string(role)] != 1 || stopped["LEGION-208/"+string(role)] != 0 {
					t.Fatalf("%s rows %v, want one for every one of the child's claims, and none of the root's", tc.op, stopped)
				}
			}
			for _, other := range []string{"end_session", "issue_close", "tree_close"} {
				if other != tc.op && len(superviseRequests(t, pool, other)) != 0 {
					t.Fatalf("the child's leave as %s queued %s rows %v, want %s rows alone", tc.notice, other, superviseRequests(t, pool, other), tc.op)
				}
			}
			if started := superviseRequests(t, pool, "start"); len(started) != 0 {
				t.Fatalf("starts = %v, want none", started)
			}
			got := issueSuspensions(t, pool, "LEGION-209")
			if len(got) != 1 || got[0].Tree != "LEGION-208" || got[0].Generation != 7 || got[0].TreeGeneration != 7 {
				t.Fatalf("issue suspensions of the child = %+v, want one of its tree at both generations 7", got)
			}
			if got := issueSuspensions(t, pool, "LEGION-208"); len(got) != 0 {
				t.Fatalf("the child's leave suspended the root's issue: %+v", got)
			}
			if got := noticeKinds(t, pool, "LEGION-209"); !containsNotice(got, tc.notice) {
				t.Fatalf("child notices = %v, want %s for the tree's architect", got, tc.notice)
			}
		})
	}
}

func TestARootMovedToTriageLingersItsTree(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	now := time.Date(2026, 9, 23, 4, 0, 0, 0, time.UTC)
	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 7, Status: "in_progress", Rank: "U", LastDispatchSeq: 1}, phase.Implementing)
	engine := New(record.NewStore(), Config{Project: "LEGION", Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, ProductionCheckRole: claim.RoleTester, Repositories: testRepositories, Clock: func() time.Time { return now }}, nil, testCore)
	if _, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "dispatch", "root-triage", intake.DispatchIssue{Key: "LEGION-208", ResolvedRepo: "sjawhar/legion", Seq: 2, Type: "issue.updated", Status: "triage", Title: "root", Rank: "U"}, engine, admissionStub{}); err != nil {
		t.Fatalf("ApplyFact: %v", err)
	}
	var rootPhase phase.Phase
	var lingering bool
	if err := pool.QueryRow(context.Background(), "select phase, linger_until is not null from issues where key = 'LEGION-208'").Scan(&rootPhase, &lingering); err != nil {
		t.Fatalf("read root: %v", err)
	}
	if rootPhase != phase.Done || !lingering {
		t.Fatalf("root in triage: phase=%s lingering=%t, want its tree lingering", rootPhase, lingering)
	}
	assertOutboxCount(t, pool, "linger_close", 1)
}

func TestALeaveKeepsQueuedReportReturnsAndLaunchExecutions(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	mergedRoot(t, rig)
	root := rig.issue(waitRoot)
	if root.Lingers() {
		t.Fatalf("%s already lingers before the backlog move", waitRoot)
	}

	implementer, err := claim.NewToken("legion", waitRoot, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	now := rig.now
	execution := record.TaskLaunchExecution{SourceIssue: waitRoot, Attempt: "fa74d521-e2c9-4def-bacc-1af433861ec9", Launch: 1}
	execution.Execution.BindingID = "87152cb3-2307-4d69-bc81-048400dba97a"
	execution.Execution.TeamRun = "5f83409c-69e7-4655-9533-a63495ec9ece"
	execution.Execution.EndedAt = &now
	queued := []struct {
		kind    string
		payload record.OutboxPayload
		id      int64
	}{
		{kind: "report_return", payload: record.ReturnedReport{
			Role: claim.RoleImplementer, Claim: implementer, Session: "session-208", Run: execution.Attempt,
			Launch: 1, Receipt: "c9e04167-967b-4c0d-9cf8-cbe5b7706837", Reason: "The report needs its revision.",
		}},
		{kind: "task_launch_execution", payload: execution},
	}
	records := record.NewStore()
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		for i := range queued {
			row, err := record.NewOutboxRow(waitRoot, queued[i].payload, now.Add(24*time.Hour))
			if err != nil {
				return err
			}
			if _, err := record.DecodeOutboxPayload(row); err != nil {
				return err
			}
			id, err := records.EnqueueID(t.Context(), tx, row)
			if err != nil {
				return err
			}
			queued[i].id = id
		}
		return nil
	})

	mustTake(t, "Dispatch moves the root to backlog", rig.fact(intake.DispatchIssue{
		Key: waitRoot, Seq: root.LastDispatchSeq + 1, Type: "issue.updated", Status: "backlog",
		Title: root.Title, Rank: root.Rank, ResolvedRepo: waitRepo,
	}))
	lingering(t, rig.pool, waitRoot)

	for _, row := range queued {
		t.Run(row.kind, func(t *testing.T) {
			var kept bool
			if err := rig.pool.QueryRow(t.Context(), `select exists (
				select 1 from outbox where id = $1 and issue = $2 and kind = $3
			)`, row.id, waitRoot, row.kind).Scan(&kept); err != nil {
				t.Fatalf("read %s row %d: %v", row.kind, row.id, err)
			}
			if !kept {
				t.Errorf("the backlog move dropped the original %s row %d for %s", row.kind, row.id, waitRoot)
			}
		})
	}
}

func noticeKinds(t *testing.T, pool *pgxpool.Pool, issue string) []record.NoticeKind {
	t.Helper()
	rows, err := pool.Query(t.Context(), "select payload->>'kind' from outbox where kind = 'notice' and issue = $1 order by id", issue)
	if err != nil {
		t.Fatalf("read notices: %v", err)
	}
	defer rows.Close()
	var kinds []record.NoticeKind
	for rows.Next() {
		var kind record.NoticeKind
		if err := rows.Scan(&kind); err != nil {
			t.Fatalf("scan notice: %v", err)
		}
		kinds = append(kinds, kind)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate notices: %v", err)
	}
	return kinds
}

func containsNotice(kinds []record.NoticeKind, want record.NoticeKind) bool {
	for _, kind := range kinds {
		if kind == want {
			return true
		}
	}
	return false
}

func issueSuspensions(t *testing.T, pool *pgxpool.Pool, issue string) []record.IssueSuspend {
	t.Helper()
	rows, err := pool.Query(t.Context(), "select payload from outbox where kind = 'issue_suspend' and issue = $1 order by id", issue)
	if err != nil {
		t.Fatalf("read issue suspensions: %v", err)
	}
	defer rows.Close()
	var suspensions []record.IssueSuspend
	for rows.Next() {
		var payload []byte
		if err := rows.Scan(&payload); err != nil {
			t.Fatalf("scan issue suspension: %v", err)
		}
		var suspension record.IssueSuspend
		if err := json.Unmarshal(payload, &suspension); err != nil {
			t.Fatalf("decode issue suspension %s: %v", payload, err)
		}
		suspensions = append(suspensions, suspension)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate issue suspensions: %v", err)
	}
	return suspensions
}

func TestStopActsFencesAnIssueCloseLikeASuspend(t *testing.T) {
	t.Parallel()
	until := time.Date(2026, 9, 23, 5, 0, 0, 0, time.UTC)
	lingering := &record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Generation: 7, LingerUntil: &until}
	for _, tc := range []struct {
		name      string
		id        int64
		stop      record.SuperviseRequest
		lastStart int64
		root      *record.Issue
		want      bool
	}{
		{name: "an issue close no start followed", id: 10, stop: record.SuperviseRequest{Op: "issue_close"}, lastStart: 4, want: true},
		{name: "an issue close a newer start superseded", id: 10, stop: record.SuperviseRequest{Op: "issue_close"}, lastStart: 11, want: false},
		{name: "an issue close with no id", id: 0, stop: record.SuperviseRequest{Op: "issue_close"}, lastStart: 11, want: true},
		{name: "an issue close of a lingering tree reads no root", id: 10, stop: record.SuperviseRequest{Op: "issue_close"}, lastStart: 11, root: lingering, want: false},
		{name: "a suspend a newer start superseded", id: 10, stop: record.SuperviseRequest{Op: "end_session"}, lastStart: 11, want: false},
		{name: "an unordered suspend with an earlier number", id: 10, stop: record.SuperviseRequest{Op: "end_session", Unordered: true}, lastStart: 11, want: true},
		{name: "an unordered issue close with an earlier number", id: 10, stop: record.SuperviseRequest{Op: "issue_close", Unordered: true}, lastStart: 11, want: true},
		{name: "a step stop no start followed", id: 10, stop: record.SuperviseRequest{Op: "step_stop"}, lastStart: 4, want: true},
		{name: "a step stop a newer start superseded", id: 10, stop: record.SuperviseRequest{Op: "step_stop"}, lastStart: 11, want: false},
		{name: "a tree close of its linger", id: 10, stop: record.SuperviseRequest{Op: "tree_close", Linger: 7}, lastStart: 11, root: lingering, want: true},
		{name: "a tree close with no root", id: 10, stop: record.SuperviseRequest{Op: "tree_close", Linger: 7}, lastStart: 4, want: false},
		{name: "a start is not a stop", id: 10, stop: record.SuperviseRequest{Op: "start"}, lastStart: 4, want: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := StopActs(tc.id, tc.stop, tc.lastStart, tc.root); got != tc.want {
				t.Fatalf("StopActs(%d, %s, %d, %v) = %t, want %t", tc.id, tc.stop.Op, tc.lastStart, tc.root != nil, got, tc.want)
			}
		})
	}
}
