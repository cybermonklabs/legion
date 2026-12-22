package store_test

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func TestRowsForTheBuildBeforeB(t *testing.T) {
	t.Parallel()
	st := beforeBStore(t, true)
	ctx := t.Context()
	if n, err := st.Migrate(ctx); err != nil || n == 0 {
		t.Fatalf("migrate the fresh writer database: applied %d migrations, error %v", n, err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	records := record.NewStore()
	recordtest.Seed(t, st.Pool(), record.Issue{Key: beforeBIssue, Repo: beforeBRepo, GitHubRepo: beforeBRepo, DefaultBranch: "main",
		Tree: beforeBIssue, Project: "LEGION", Title: "Review completion", Phase: phase.Reviewing, Generation: 1,
		Status: "in_progress", Rank: "U", LastDispatchSeq: 1}, phase.Reviewing)
	var reviewer record.Run
	if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutPullRequest(ctx, tx, record.PullRequest{Issue: beforeBIssue, Repo: beforeBRepo,
			Number: beforeBPull, Branch: claim.IssueBranch(beforeBIssue), Base: "main", HeadSHA: beforeBHead,
			State: record.PullRequestOpen, Generation: 1, Failing: []string{}}); err != nil {
			return err
		}
		var err error
		reviewer, err = recordtest.SeedEntry(ctx, tx, records, beforeBIssue, claim.RoleReviewer,
			record.RunEntry{Entry: 1, Task: "Review the change.", Given: "Review the change."}, now.Add(-time.Minute))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Clock: func() time.Time { return now }}, slog.New(slog.DiscardHandler), workflowtest.Core)
	runner := workflowcore.Runner(st.Pool(), workflowcore.New(records, engine)).WithClock(engine)
	const key = "review-completion-before-b"
	fact := intake.HandoffComplete{Issue: beforeBIssue, Claim: reviewer.Claim, Role: claim.RoleReviewer, Task: "default",
		Generation: 1, Serving: 1, Entry: 1, Commit: beforeBHead, Verdict: "pass", Summary: "The change is correct.",
		Report: `{"head":"` + beforeBHead + `","decision":"approve"}`, HandoffRecord: "review-report", HandoffVersion: 1,
		Session: "ses-reviewer", OwnClaim: true, Received: now}
	result, err := intake.ApplyFact(ctx, st.Pool(), "api", key, fact, workflowcore.Completion(runner, key))
	if err != nil || result.Refusal != nil || result.Duplicate || result.Unspent {
		t.Fatalf("apply the review verdict: result %+v, error %v", result, err)
	}
	if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := requireBeforeBReview(ctx, tx); err != nil {
			return err
		}
		return enqueueBeforeBRows(ctx, tx, records, now)
	}); err != nil {
		t.Fatal(err)
	}
	if dir := os.Getenv("LEGION_GO_JOB_ARTIFACTS"); dir != "" {
		beforeBPostgres(t, st, "pg_dump", "--format=custom", "--no-owner", "--no-privileges", "--file="+filepath.Join(dir, "before-b.dump"))
	}
}

func enqueueBeforeBRows(ctx context.Context, tx pgx.Tx, records *record.Postgres, now time.Time) error {
	const run = "0b9f5c2e-4f1d-4c8a-9d57-2f3a6e8b1c40"
	point := record.ObligationRef{Kind: "round", Subject: beforeBIssue + "/default/reviewer/round", Episode: 1}
	payloads := []record.OutboxPayload{
		record.OrdinaryStatusWrite("needs_review", "in_progress", ""),
		record.MessagePost{Body: "The review is ready."},
		record.Notice{Kind: "phase-finished", Role: claim.RoleReviewer, Phase: phase.Reviewing, Summary: "Review completed."},
		record.ControllerNotice{Kind: record.TreeStalledNotice, Reason: "The tree has stopped."},
		record.SuperviseRequest{Op: "start", Tree: beforeBIssue, Role: claim.RoleArchitect, Task: "Read the review."},
		record.GateSeed{ArtifactID: "artifact-208", Version: 1},
		record.LingerClose{Generation: 1},
		record.IssueSuspend{Tree: beforeBIssue, Generation: 1, TreeGeneration: 1},
		record.WorkspaceRemove{Linger: 1},
		record.IssueBranch{Generation: 1},
		record.TaskBranch{Generation: 1, Task: "follow", Heads: map[string]string{claim.IssueBranch(beforeBIssue): beforeBHead}},
		record.CheckWakeDue{Look: 1, OpenedAt: now, Reason: "a look was requested"},
		record.CheckLook{Look: 1, OpenedAt: now}, record.CheckBound{}, record.WaitDue{ID: "wait-1"},
		record.RoleMessage{Role: "legion.legion.LEGION-208.reviewer", Body: "The check passed."},
		record.CoreOutage{Project: "LEGION", Action: "join", Item: 1, Effect: 1, Obligation: &point},
		record.CorePoint{Core: "workflow", Project: "LEGION", ID: 1, Due: now.UnixMilli(), Obligation: point, Point: "work"},
		record.TaskPullRequestsClose{Generation: 1, Numbers: []int{beforeBPull + 1}, Comment: "This task was removed."},
		record.TaskCopyRemove{Task: "follow", Branch: claim.IssueBranch(beforeBIssue) + ".follow"},
		record.PhaseEnded{Role: claim.RoleTester, From: phase.Testing, To: phase.AwaitingChildren, Reason: "Waiting for open children."},
		record.HookPrompt{Hook: "review-back", Role: claim.RoleImplementer, From: phase.Reviewing, To: phase.Implementing, Count: 1, Prompt: "Read the findings."},
		record.UpdateAsk{Role: claim.RoleReviewer, Round: "pod:replacement", Text: "The pod needs to restart."},
		record.IssueWorkspaceCheck{Tree: beforeBIssue, Generation: 1, TreeGeneration: 1, Role: claim.RoleImplementer},
		record.IssueRelease{Tree: beforeBIssue, Generation: 1, TreeGeneration: 1},
		record.GatedStepsPublish{Project: "LEGION", Steps: []record.DesignStep{record.DesignStepSpec}},
		record.ProjectControllerPublish{}, record.ClaimRelease{Session: "ses-reviewer"},
		record.DesignGatesPublish{Issue: beforeBIssue, Gates: []record.DesignGateDocument{{Step: record.DesignStepSpec, ArtifactID: "artifact-208"}}, Open: new(true)},
		record.MergeQueueRead{Repo: beforeBRepo, Number: beforeBPull, Head: beforeBHead},
		record.MergeQueueRemoval{Repo: beforeBRepo, Number: beforeBPull, Head: beforeBHead},
		record.PendingBasisSeed{Step: record.DesignStepSpec, ArtifactID: "artifact-208", BasisArtifactID: "artifact-100", BasisVersion: 1, Ask: "ask-100", Generation: 1, RegisteredAt: now},
		record.ReparentSeed{Parent: "LEGION-100", Tree: "LEGION-100", Ran: "The issue ran as a root."},
		record.DesignNewsReconcile{}, record.RoleHoldersPublish{Issue: beforeBIssue},
		record.StateChange{Project: "LEGION", Run: run, Issue: beforeBIssue, Changes: []record.StateFieldChange{
			{Field: record.StateFieldPhase, Old: json.RawMessage(`"testing"`), New: json.RawMessage(`"reviewing"`)},
		}},
		record.StateAdmission{Project: "LEGION", Run: run, Admission: json.RawMessage(`{}`)},
		record.StateBoot{Project: "LEGION", Run: run, Settings: json.RawMessage(`{}`), SchemaVersion: 20261126163320},
		record.StepRecord{ID: run, Task: "default", Step: 4, Kind: "step", Role: "reviewer", Type: "review", Agent: "reviewer", Generation: 1,
			EndedAt: &now, EndCommit: new(beforeBHead), Result: new("passed")},
		record.ConflictConfirm{Repo: beforeBRepo, Number: beforeBPull, Head: beforeBHead, FirstReadAt: now},
		record.MergeForwardMessage{Repo: beforeBRepo, Role: claim.RoleImplementer, Step: record.MergeForwardAsk, Head: beforeBHead, Base: "main", Phase: phase.Implementing,
			PullRequest: beforeBPull, Why: record.ConflictCheckNotGreen},
		record.PlanRecord{ID: run, Generation: 1, Source: "default", Tasks: []record.PlanRecordTask{{ID: "default", Steps: []string{"reviewer"}}}},
		record.CloseRead{Generation: 1}, record.CloseWaitPublish{Generation: 1},
		record.MergeRead{Issue: beforeBIssue, Generation: 1, Requester: record.RequesterPerson, Request: "issue.updated todo by user:a-person"},
		record.ForwardMergeRead{ID: "observation", Generation: 1, Repo: beforeBRepo, Number: beforeBPull, BaseBranch: "main", Head: beforeBHead},
		record.RetroBound{Generation: 1},
		record.PullRequestLinkRead{Repo: beforeBRepo, Number: beforeBPull + 1},
		record.PullRequestBranchRead{Generation: 1, Repo: beforeBRepo, Number: beforeBPull, Branches: []string{claim.IssueBranch(beforeBIssue)}},
		record.AgentMessage{Role: claim.RoleReviewer, Session: "ses-reviewer", Text: "Read the follow-through."},
		record.CapPrompt{Role: claim.RoleReviewer, Claim: "legion-legion-legion-208-reviewer", Body: "The input task passed."},
		record.GatewayClass{Issue: beforeBIssue},
	}
	seen := make(map[record.OutboxKind]bool, len(payloads))
	for _, payload := range payloads {
		kind := payload.OutboxKind()
		if seen[kind] {
			return fmt.Errorf("two fixtures for outbox kind %s", kind)
		}
		issue := beforeBIssue
		switch kind {
		case record.OutboxKindGatedStepsPublish, record.OutboxKindProjectControllerPublish,
			record.OutboxKindStateBoot, record.OutboxKindStateChange, record.OutboxKindStateAdmission:
			issue = "LEGION"
		}
		row, err := record.NewOutboxRow(issue, payload, now)
		if err != nil {
			return fmt.Errorf("build %s: %w", kind, err)
		}
		if err := records.Enqueue(ctx, tx, row); err != nil {
			return fmt.Errorf("enqueue %s: %w", kind, err)
		}
		seen[kind] = true
	}
	for _, lane := range record.OutboxLanes() {
		for _, kind := range record.LaneKinds(lane) {
			if !seen[kind] {
				return fmt.Errorf("no writer fixture for outbox kind %s", kind)
			}
		}
	}
	return nil
}
