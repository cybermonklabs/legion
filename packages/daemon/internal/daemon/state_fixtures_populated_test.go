package daemon

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/apifixture"
	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/capabilities"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/pause"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planwords "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/repocache"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

var populatedReadAt = time.Date(2126, 9, 22, 9, 18, 0, 0, time.UTC)

func at(day, hour, minute, second int) time.Time {
	return time.Date(2126, 9, day, hour, minute, second, 0, time.UTC)
}

var (
	populatedMemoryDrawnAt = at(20, 11, 4, 5)
	populatedPlanDrawnAt   = at(21, 18, 42, 11)
)

var populatedPods = map[string]string{
	"LEGION-207": "3b9d4e1a-2c7f-4a85-b6d0-9e1f2a3c4d57",
	"LEGION-208": "7f0c2f9a-6a4b-4f2e-9a1c-2f0d5a3b7e11",
	"LEGION-218": "c4e2a9d1-5b7f-4c38-8e6a-0d2f1b3a5c79",
	"LEGION-219": "9a1c3e5b-7d2f-4b46-a8c0-e2d4f6a8b0c1",
	"LEGION-220": "5d7f9b1c-3e5a-4c72-9b1d-4f6a8c0e2b93",
}

const podUpdateReasons = "the pod template changed: image ghcr.io/cybermonklabs/legion-worker moved"

func populatedPodLocator(token claim.Token, issue string, generation uint64) *runtime.Locator {
	pod := populatedPods[issue]
	return &runtime.Locator{
		Runtime: runtime.RuntimeSandbox, Claim: token, Incarnation: pod + "/" + strconv.FormatUint(generation, 10),
		Sandbox: &runtime.SandboxLocator{Namespace: "legion", Name: "legion-legion-" + strings.ToLower(issue), PodUID: pod, Container: "roles", Generation: generation},
	}
}

func populatedRecord(s *seeding) {
	issue := func(key, tree string, ph phase.Phase, status, repo string, generation uint64, seq int64) record.Issue {
		branch := "main"
		if repo == "zeta/tools" {
			branch = "release/v7.1"
		}
		return record.Issue{
			Key: key, Tree: tree, Project: "LEGION", Title: key, Phase: ph, Status: status, DispatchStatus: status,
			Generation: generation, LastDispatchSeq: seq, Repo: repo, DefaultBranch: branch, GitHubRepo: repo, HandedOver: true,
		}
	}
	mirror := func(key, status string, seq int64, parent string, blockers ...string) record.DispatchReading {
		if blockers == nil {
			blockers = []string{}
		}
		return record.DispatchReading{Key: key, Project: "LEGION", Seq: seq, Status: record.Carry(status), Parent: record.Carry(parent),
			Blockers: record.Carry(blockers), Applied: true}
	}
	ranked := func(reading record.DispatchReading, rank string) record.DispatchReading {
		reading.Rank = record.Carry(rank)
		return reading
	}

	merged := issue("LEGION-207", "LEGION-207", phase.Done, "done", "acme/widgets", 2, 3)
	lingerUntil := at(22, 10, 10, 12)
	merged.LingerUntil = &lingerUntil
	merged.Resolved = record.Resolved{Priority: record.P2, From: "OTHER-5", Known: true}

	root := issue("LEGION-208", "LEGION-208", phase.Implementing, "in_progress", "acme/widgets", 3, 4)

	child := issue("LEGION-209", "LEGION-208", phase.Admitted, "in_progress", "acme/widgets", 1, 5)
	child.Parent = new("LEGION-208")

	escalated := issue("LEGION-210", "LEGION-210", phase.Held, "in_progress", "acme/widgets", 1, 6)
	escalated.Hold = &record.Hold{From: phase.Implementing, Reason: record.HoldEscalated}

	handed := issue("LEGION-211", "LEGION-211", phase.Implementing, "todo", "acme/widgets", 2, 7)
	handed.Rank, handed.HandedOverFrom, handed.Priority = "00011", "LEGION-200", record.P1
	handed.Resolved = record.Resolved{Priority: record.P1, Known: true}

	answeredAt := at(22, 9, 12, 0)
	answered := issue("LEGION-212", "LEGION-212", phase.AwaitingPerson, "in_progress", "acme/widgets", 1, 8)
	answered.Priority = record.P0
	answered.Awaiting = &record.Awaiting{
		Ask: "9a8fd348-55d5-4d72-a793-3cd037f75f13", Since: record.EventMark{Seq: 14, At: at(22, 8, 5, 0)},
		AnsweredAt: &answeredAt, AnsweredBy: record.AnsweredByAsk,
	}

	labelOff := issue("LEGION-214", "LEGION-214", phase.Admitted, "todo", "zeta/archive", 1, 9)
	labelOff.HandedOver = false
	labelOff.Resolved = record.Resolved{Priority: record.NoPriority, Known: true}

	chained := issue("LEGION-215", "LEGION-215", phase.Admitted, "todo", "sjawhar/legion", 1, 12)
	chained.Rank, chained.Parent, chained.Ancestry = "00015", new("LEGION-217"), []string{"LEGION-217", "LEGION-208"}

	queued := issue("LEGION-216", "LEGION-216", phase.Admitted, "todo", "acme/gadgets", 1, 13)
	queued.Rank = "00016"

	waiting := issue("LEGION-218", "LEGION-218", phase.Reviewing, "needs_review", "acme/widgets", 1, 10)
	stuck := issue("LEGION-219", "LEGION-219", phase.Reviewing, "needs_review", "zeta/tools", 3, 11)

	childAtWork := issue("LEGION-220", "LEGION-208", phase.Implementing, "in_progress", "acme/widgets", 1, 15)
	childAtWork.Parent = new("LEGION-208")

	stepAtWork := issue("LEGION-240", "LEGION-240", phase.Step, "in_progress", "acme/widgets", 1, 16)
	stepHeld := issue("LEGION-241", "LEGION-241", phase.Held, "in_progress", "acme/widgets", 1, 17)
	stepHeld.Hold = &record.Hold{From: phase.Step, Reason: record.HoldEscalated}

	for _, key := range []string{"LEGION-240", "LEGION-241"} {
		s.in(key+"'s plan", func(ctx context.Context, tx pgx.Tx) error {
			version := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: populatedStepPlans[key], Source: record.PlanSourceOwner,
				GivenBy: s.token("LEGION", key, claim.RoleArchitect), GivenAt: at(22, 7, 40, 0)}
			task := record.PlanTask{Issue: key, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Build the widget, then check it.", State: record.TaskWaiting}
			return s.records.PutPlan(ctx, tx, version, []record.PlanTask{task}, populatedStepSteps(key))
		})
	}
	s.putRecorded(
		recorded{merged, mirror("LEGION-207", "done", 3, ""), at(22, 8, 40, 12)},
		recorded{root, mirror("LEGION-208", "in_progress", 4, ""), at(22, 8, 58, 14)},
		recorded{child, mirror("LEGION-209", "in_progress", 5, "LEGION-208", "LEGION-210", "LEGION-213"), at(22, 7, 30, 0)},
		recorded{escalated, mirror("LEGION-210", "in_progress", 6, ""), at(22, 6, 18, 0)},
		recorded{handed, ranked(mirror("LEGION-211", "todo", 7, "", "LEGION-210"), "00011"), at(21, 9, 18, 0)},
		recorded{answered, mirror("LEGION-212", "in_progress", 8, ""), answeredAt},
		recorded{labelOff, mirror("LEGION-214", "todo", 9, ""), at(22, 7, 2, 0)},
		recorded{chained, ranked(mirror("LEGION-215", "todo", 12, "LEGION-217"), "00015"), at(22, 7, 45, 0)},
		recorded{queued, ranked(mirror("LEGION-216", "todo", 13, "", "LEGION-210"), "00016"), at(22, 8, 30, 0)},
		recorded{waiting, mirror("LEGION-218", "needs_review", 10, ""), at(22, 9, 7, 21)},
		recorded{stuck, mirror("LEGION-219", "needs_review", 11, ""), at(20, 16, 42, 58)},
		recorded{childAtWork, mirror("LEGION-220", "in_progress", 15, "LEGION-208"), at(22, 9, 4, 40)},
		recorded{stepAtWork, mirror("LEGION-240", "in_progress", 16, ""), at(22, 8, 36, 9)},
		recorded{stepHeld, mirror("LEGION-241", "in_progress", 17, ""), at(22, 8, 12, 47)},
	)
	for _, run := range []populatedRun{
		{key: "LEGION-208", task: planwords.DefaultTask, steps: record.TodaysSteps, stands: phase.Implementing, entry: 4, started: at(22, 8, 58, 14)},
		{key: "LEGION-211", task: planwords.DefaultTask, steps: record.TodaysSteps, stands: phase.Implementing, entry: 2, started: at(21, 9, 18, 0)},
		{key: "LEGION-218", task: planwords.DefaultTask, steps: record.TodaysSteps, stands: phase.Reviewing, entry: 1, started: at(22, 8, 58, 40)},
		{key: "LEGION-219", task: planwords.DefaultTask, steps: record.TodaysSteps, stands: phase.Reviewing, entry: 2, started: at(20, 14, 5, 33)},
		{key: "LEGION-220", task: planwords.DefaultTask, steps: record.TodaysSteps, stands: phase.Implementing, entry: 1, started: at(22, 8, 20, 5)},
		{key: "LEGION-240", task: "a", steps: populatedStepSteps("LEGION-240"), stands: phase.Step, entry: 1, started: at(22, 8, 36, 9)},
	} {
		run.open(s)
	}
	s.in("the ended review of LEGION-208", func(ctx context.Context, tx pgx.Tx) error {
		_, err := recordtest.SeedEntry(ctx, tx, s.records, "LEGION-208", claim.RoleReviewer, record.RunEntry{Entry: 2}, at(22, 6, 2, 0))
		return err
	})
	s.in("the implementer's entry of LEGION-210", func(ctx context.Context, tx pgx.Tx) error {
		_, err := recordtest.SeedEntry(ctx, tx, s.records, "LEGION-210", claim.RoleImplementer, record.RunEntry{Entry: 1}, at(22, 6, 0, 0))
		return err
	})
	s.in("the implementer's entry of LEGION-218", func(ctx context.Context, tx pgx.Tx) error {
		_, err := recordtest.SeedEntry(ctx, tx, s.records, "LEGION-218", claim.RoleImplementer, record.RunEntry{Entry: 1}, at(22, 8, 20, 0))
		return err
	})
	s.in("the implementer's entry of LEGION-219", func(ctx context.Context, tx pgx.Tx) error {
		_, err := recordtest.SeedEntry(ctx, tx, s.records, "LEGION-219", claim.RoleImplementer, record.RunEntry{Entry: 2}, at(20, 13, 0, 0))
		return err
	})
	s.in("the checker's entry of LEGION-241", func(ctx context.Context, tx pgx.Tx) error {
		_, err := recordtest.SeedEntry(ctx, tx, s.records, "LEGION-241", populatedChecker, record.RunEntry{Entry: 1}, at(22, 7, 58, 30))
		return err
	})
	s.mirrorOnly(mirror("LEGION-217", "backlog", 14, "LEGION-208"))
	s.in("the correction of LEGION-210's repository", func(ctx context.Context, tx pgx.Tx) error {
		corrected, err := s.records.CorrectIssueRepository(ctx, tx, "LEGION-210", "zeta/tools", "release/v7.1", "zeta/tools", at(22, 7, 40, 0))
		if err == nil && !corrected {
			err = errors.New("the record of LEGION-210 took no correction")
		}
		return err
	})
	s.in("the repository change LEGION-212 waits on", func(ctx context.Context, tx pgx.Tx) error {
		return s.records.NoteIssueRepositoryChange(ctx, tx, "LEGION-212", &record.RepositoryChange{
			Pending: "acme/gadgets", Reason: "the review App is not installed on acme/gadgets",
		})
	})
	s.in("the hand-over of LEGION-211", func(ctx context.Context, tx pgx.Tx) error {
		return s.records.PutHandedOverRoot(ctx, tx, record.HandedOverRoot{Issue: "LEGION-211", Generation: 2, GateCarried: true})
	})

	for _, slot := range []record.Slot{
		{Issue: "LEGION-208", Index: 0, AdmittedAt: at(21, 18, 42, 11)},
		{Issue: "LEGION-210", Index: 1, AdmittedAt: at(21, 19, 5, 26)},
		{Issue: "LEGION-212", Index: 2, AdmittedAt: at(22, 8, 1, 30)},
		{Issue: "LEGION-218", Index: 3, AdmittedAt: at(22, 8, 14, 52)},
		{Issue: "LEGION-219", Index: 4, AdmittedAt: at(19, 10, 27, 44)},
		{Issue: "LEGION-220", Index: 5, AdmittedAt: at(22, 7, 52, 18)},
		{Issue: "LEGION-240", Index: 6, AdmittedAt: at(22, 7, 58, 3)},
		{Issue: "LEGION-241", Index: 7, AdmittedAt: at(22, 7, 41, 20)},
	} {
		s.in("the slot of "+slot.Issue, func(ctx context.Context, tx pgx.Tx) error { return s.records.PutSlot(ctx, tx, slot) })
	}
	s.in("the time LEGION-210's hold began", func(ctx context.Context, tx pgx.Tx) error {
		return s.records.MarkHoldBegan(ctx, tx, "LEGION-210", at(22, 8, 55, 0))
	})
	s.openTrees("LEGION", "LEGION-207", "LEGION-208", "LEGION-210", "LEGION-212", "LEGION-218", "LEGION-219", "LEGION-240", "LEGION-241")
	_, err := s.st.OpenOperatorTreeLifecycle(s.ctx, "legion", "LEGION-200", func(context.Context, pgx.Tx) error { return nil })
	s.must("LEGION-200's operator tree", err)
	s.in("LEGION-210's hand-over answers", func(ctx context.Context, tx pgx.Tx) error {
		_, err := s.records.CarryAssignments(ctx, tx, "legion", "LEGION-210", "LEGION-200",
			[]record.DeclaredExperiment{{Experiment: "plan-length", Unit: string(config.ExperimentIssue)}})
		return err
	})
	for key, rows := range map[string][]record.Assignment{
		"LEGION-208": {
			{Experiment: config.MemoryExperimentName, Unit: string(config.ExperimentTree), Variant: config.MemoryVariantMemory, Mode: string(config.ExperimentRandom), DrawnAt: &populatedMemoryDrawnAt},
			{Experiment: "plan-length", Unit: string(config.ExperimentIssue), Variant: "short", Mode: string(config.ExperimentRandom), DrawnAt: &populatedPlanDrawnAt},
		},
		"LEGION-209": {
			{Experiment: "plan-length", Unit: string(config.ExperimentIssue), Variant: "long", Mode: string(config.ExperimentRandom), DrawnAt: &populatedPlanDrawnAt},
			{Experiment: "planning", Unit: string(config.ExperimentIssue), Variant: "b", Mode: string(config.ExperimentRandom), DrawnAt: &populatedPlanDrawnAt, Plan: string(config.PlanGroupDefault)},
		},
		"LEGION-220": {
			{Experiment: "plan-length", Unit: string(config.ExperimentIssue), Variant: "short", Mode: string(config.ExperimentRandom), DrawnAt: &populatedPlanDrawnAt},
			{Experiment: "planning", Unit: string(config.ExperimentIssue), Variant: "a", Mode: string(config.ExperimentRandom), DrawnAt: &populatedPlanDrawnAt},
		},
	} {
		s.in("the draws of "+key, func(ctx context.Context, tx pgx.Tx) error {
			_, err := s.records.PutAssignments(ctx, tx, key, rows)
			return err
		})
	}

	const ancestor, ancestorSpec = "LEGION-200", "f3b8d1a6-5c27-4e90-8a14-6e9c2d7b0f58"
	openOnBasis := record.GateBasis{Issue: ancestor, ArtifactID: ancestorSpec, Version: 5,
		Approval: record.EventMark{At: at(20, 15, 2, 41)}, Approver: "user:alice",
		Reason: "the parent's spec decides this root's design", Session: "ses_architect_207", RegisteredAt: at(20, 15, 30, 0)}
	pendingOnBasis := record.GateBasis{Issue: ancestor, ArtifactID: ancestorSpec, Version: 6,
		Reason: "the parent's spec decides this root's design", Session: "ses_architect_214", RegisteredAt: at(22, 7, 1, 30)}
	for _, gate := range []record.DesignGate{
		record.OpenOnBasis(record.DesignGate{Issue: "LEGION-207", Step: record.DesignStepSpec, ArtifactID: "0c7e5a31-9d84-4b26-a0f3-5e81c2d47b90", LatestVersion: 4, EverOpened: true}, openOnBasis),
		{Issue: "LEGION-208", ArtifactID: "d2f1c6b4-8e07-4a53-9c1d-6b8f2e5a7093", LatestVersion: 7, ApprovedVersion: new(7), EverOpened: true},
		{Issue: "LEGION-210", ArtifactID: "4e8b2a61-7d93-4c05-b1f6-8a3e5c9d2074", LatestVersion: 2, ApprovedVersion: new(1), EverOpened: true},
		{Issue: "LEGION-211", ArtifactID: "e5a2c1d7-3b46-4f82-9e07-2d4a6c8b1f53", LatestVersion: 3, ApprovedVersion: new(3), EverOpened: true},
		{Issue: "LEGION-212", ArtifactID: "b71f0a94-6c3e-4d28-85af-19c7d0e3b462", LatestVersion: 2,
			ToldChangesVersion: new(2), ToldChangesReason: "name the rollback path for the schema change"},
		record.PendOnBasis(record.DesignGate{Issue: "LEGION-214", Step: record.DesignStepSpec, ArtifactID: "a4c9e2f7-1b3d-4e68-9f05-7d2b8c6e1a39", LatestVersion: 2},
			pendingOnBasis, "c81e5d3a-7f42-4b96-a0d8-3e6f9b1c2a75"),
		{Issue: "LEGION-218", ArtifactID: "f3b8d205-7c41-4e69-9a02-5d7e1c6b4f38", LatestVersion: 5, ApprovedVersion: new(5), EverOpened: true},
		{Issue: "LEGION-219", ArtifactID: "a9142c7e-0b63-4d85-8f17-3e6a0d9b2c54", LatestVersion: 2, ApprovedVersion: new(2), EverOpened: true},
		{Issue: "LEGION-240", ArtifactID: "2c6e8a40-5f17-4b93-8d2e-7a1c9f3b5e60", LatestVersion: 1, ApprovedVersion: new(1), EverOpened: true},
		{Issue: "LEGION-241", ArtifactID: "8d0f2b64-1a39-4c75-9e4b-3c7a5d9f1b82", LatestVersion: 1, ApprovedVersion: new(1), EverOpened: true},
	} {
		gate.Step = record.DesignStepSpec
		s.in("the gate of "+gate.Issue, func(ctx context.Context, tx pgx.Tx) error { return s.records.PutGate(ctx, tx, gate) })
	}

	for _, pr := range []record.PullRequest{
		{Issue: "LEGION-207", Repo: "acme/widgets", Number: 1239, HeadSHA: "7d1e4f2a9c3b5e8d0a6f2c4b8e1d3a5f7c9b2e40", State: record.PullRequestMerged},
		{Issue: "LEGION-208", Repo: "acme/widgets", Number: 1247, HeadSHA: "5b3d9e2c8f1a47d06b2e5c9f3a8d1e4b7c0f6a29",
			State: record.PullRequestOpen, MergeState: record.MergeStateBlocked},
		{Issue: "LEGION-210", Repo: "acme/widgets", Number: 1243, HeadSHA: "c4a7f0b36d2e18a95f7b0c43e62d1a8f94b7e305", State: record.PullRequestOpen},
		{Issue: "LEGION-218", Repo: "acme/widgets", Number: 1251, HeadSHA: "6c2f8a0d4b7e13952a8c0f6d3b5e9172c4a8d063",
			State: record.PullRequestOpen, HeadUpdatedAt: at(22, 8, 58, 40)},
		{Issue: "LEGION-219", Repo: "zeta/tools", Number: 642, HeadSHA: "0f5a7c2e9b48d1630a7f2c8e4b6d0915a3c7e284",
			State: record.PullRequestOpen, MergeState: record.MergeStateDraft, HeadUpdatedAt: at(20, 14, 5, 33), StateReadAt: at(22, 9, 16, 12),
			CheckRuns: []record.AttemptRun{
				{Name: "test", ID: 38230245501, Head: "0f5a7c2e9b48d1630a7f2c8e4b6d0915a3c7e284"},
				{Name: "lint", ID: 38230245502, Head: "0f5a7c2e9b48d1630a7f2c8e4b6d0915a3c7e284"},
			}},
	} {
		pr.Branch, pr.Base = claim.IssueBranch(pr.Issue), "main"
		if pr.Repo == "zeta/tools" {
			pr.Base = "release/v7.1"
		}
		s.in("the pull request of "+pr.Issue, func(ctx context.Context, tx pgx.Tx) error { return s.records.PutPullRequest(ctx, tx, pr) })
	}
	s.in("LEGION-207's production check", func(ctx context.Context, tx pgx.Tx) error {
		return s.records.PutProductionCheck(ctx, tx, record.ProductionCheck{
			Issue: "LEGION-207", Project: "LEGION", Tree: "LEGION-207", Repo: "acme/widgets", Number: 1239,
			MergeSHA: "3e9c0a7b5d2f4e8a1c6b9d0f2a4e7c5b8d1f3a60", OpenedAt: at(22, 8, 40, 12), BoundAt: time.Date(2126, 10, 6, 8, 40, 12, 0, time.UTC),
			Role: claim.RoleImplementer, Looks: 2, LookOpen: true,
			LastWakeKind: "issue.deployed", LastWakeDetail: "run 38230245571 completed 2126-09-22T09:10:44Z", LastWakeAt: new(at(22, 9, 10, 51)),
		})
	})
	for _, counted := range []struct {
		key        string
		generation uint64
		counts     record.ReturnCounts
	}{
		{"LEGION-208", 3, record.ReturnCounts{Pass: 3, BackwardMoves: map[string]int{"reviewing-implementing": 1, "testing-implementing": 1}}},
		{"LEGION-210", 1, record.ReturnCounts{Pass: 1}},
		{"LEGION-218", 1, record.ReturnCounts{Pass: 1}},
		{"LEGION-219", 3, record.ReturnCounts{Pass: 2, BackwardMoves: map[string]int{"reviewing-implementing": 1}}},
	} {
		s.in(counted.key+"'s implementer counts", func(ctx context.Context, tx pgx.Tx) error {
			return s.records.PutReturnCounts(ctx, tx, counted.key, counted.generation, planwords.DefaultTask, counted.counts)
		})
	}
}

const populatedChecker claim.Role = "checker"

var populatedStepPlans = map[string]string{
	"LEGION-240": "5e7a9c12-3b4d-4f68-a0c2-9d1e3f5b7a84",
	"LEGION-241": "b3d5f7a9-1c2e-4d46-8f80-6a2c4e6b8d03",
}

func populatedStepSteps(key string) []record.PlanStep {
	return []record.PlanStep{
		{Issue: key, Generation: 1, Task: "a", Position: 1, Role: string(claim.RoleImplementer), Type: "implementation"},
		{Issue: key, Generation: 1, Task: "a", Position: 2, Role: string(populatedChecker), Type: "testing"},
	}
}

type populatedRun struct {
	key     string
	task    string
	steps   []record.PlanStep
	stands  phase.Phase
	entry   int64
	started time.Time
}

func (run populatedRun) open(s *seeding) {
	s.t.Helper()
	place, ok := record.PlaceOn(record.Line(run.steps, true), run.stands)
	if !ok {
		s.t.Fatalf("seed the run of %s: the line of its task %s holds no place of %s", run.key, run.task, run.stands)
	}
	step, _ := record.StepAt(run.steps, place)
	role := record.PlaceRole(place.Kind, step)
	s.in("the open run of "+run.key+" in "+string(run.stands), func(ctx context.Context, tx pgx.Tx) error {
		_, err := recordtest.SeedEntry(ctx, tx, s.records, run.key, role, record.RunEntry{Entry: run.entry}, run.started)
		return err
	})
}

func populatedClaims(s *seeding, rows populatedRows) {
	token := func(issue string, role claim.Role) claim.Token { return s.token("LEGION", issue, role) }
	architect208 := token("LEGION-208", claim.RoleArchitect)
	planner208 := token("LEGION-208", claim.RolePlanner)
	implementer208 := token("LEGION-208", claim.RoleImplementer)

	for _, row := range []record.PhaseRow{
		{Issue: "LEGION-207", Role: claim.RoleImplementer, Claim: token("LEGION-207", claim.RoleImplementer),
			HandoffCommit: "7d1e4f2a9c3b5e8d0a6f2c4b8e1d3a5f7c9b2e40", Pass: 1},
		{Issue: "LEGION-207", Role: claim.RoleReviewer, Pass: 1,
			Decision: &record.ReviewDecision{State: "approved", Head: "7d1e4f2a9c3b5e8d0a6f2c4b8e1d3a5f7c9b2e40"}},
		{Issue: "LEGION-208", Role: claim.RoleArchitect, Claim: architect208, Entry: 2, EntryRaisedAt: at(22, 8, 58, 14)},
		{Issue: "LEGION-208", Role: claim.RolePlanner, Claim: planner208,
			HandoffRecord: "6f1d2c3b-4a5e-4f60-8a7b-9c0d1e2f3a4b", HandoffVersion: 1},
		{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: implementer208},
		{Issue: "LEGION-208", Role: claim.RoleReviewer, Decision: &record.ReviewDecision{State: "changes_requested"}},
		{Issue: "LEGION-210", Role: claim.RoleArchitect, Entry: 1, EntryRaisedAt: at(21, 19, 5, 26)},
		{Issue: "LEGION-210", Role: claim.RoleImplementer, Claim: token("LEGION-210", claim.RoleImplementer)},
		{Issue: "LEGION-211", Role: claim.RoleImplementer, Claim: token("LEGION-211", claim.RoleImplementer)},
		{Issue: "LEGION-220", Role: claim.RoleArchitect, Claim: token("LEGION-220", claim.RoleArchitect), Entry: 1, EntryRaisedAt: at(22, 7, 52, 18)},
		{Issue: "LEGION-220", Role: claim.RoleImplementer, Claim: token("LEGION-220", claim.RoleImplementer)},
		{Issue: "LEGION-218", Role: claim.RoleImplementer, Claim: token("LEGION-218", claim.RoleImplementer),
			HandoffCommit: "6c2f8a0d4b7e13952a8c0f6d3b5e9172c4a8d063"},
		{Issue: "LEGION-218", Role: claim.RoleReviewer, Claim: token("LEGION-218", claim.RoleReviewer), Pass: 1,
			Decision: &record.ReviewDecision{State: "approved", Head: "6c2f8a0d4b7e13952a8c0f6d3b5e9172c4a8d063"}},
		{Issue: "LEGION-219", Role: claim.RoleImplementer, Claim: token("LEGION-219", claim.RoleImplementer),
			HandoffCommit: "0f5a7c2e9b48d1630a7f2c8e4b6d0915a3c7e284"},
		{Issue: "LEGION-219", Role: claim.RoleReviewer, Claim: token("LEGION-219", claim.RoleReviewer), Pass: 2,
			Decision: &record.ReviewDecision{State: "approved", Head: "0f5a7c2e9b48d1630a7f2c8e4b6d0915a3c7e284",
				ToldStuckHead: "0f5a7c2e9b48d1630a7f2c8e4b6d0915a3c7e284", ToldStuckState: record.MergeStateDraft}},
		{Issue: "LEGION-240", Role: populatedChecker},
		{Issue: "LEGION-241", Role: populatedChecker, Claim: token("LEGION-241", populatedChecker)},
	} {
		s.in("the phases row of "+row.Issue+" "+string(row.Role), func(ctx context.Context, tx pgx.Tx) error { return s.records.PutPhase(ctx, tx, row) })
	}

	tasked := at(22, 9, 2, 0)
	round := "pod:" + populatedPods["LEGION-208"]
	implementerLocator := populatedPodLocator(implementer208, "LEGION-208", 5)
	stopped := map[claim.Token]time.Time{
		planner208: at(22, 9, 6, 40),
		token("LEGION-211", claim.RoleImplementer): at(22, 8, 55, 0),
		token("LEGION-212", claim.RoleTester):      at(22, 8, 52, 0),
		token("LEGION-218", claim.RoleArchitect):   at(22, 8, 40, 0),
		token("LEGION-219", claim.RoleArchitect):   at(19, 10, 20, 0),
		token("LEGION-219", claim.RoleImplementer): at(22, 9, 12, 0),
	}
	for _, c := range []supervise.Claim{
		{Token: token("LEGION-207", claim.RoleImplementer), Project: "legion", Tree: "LEGION-207", Issue: "LEGION-207", Role: claim.RoleImplementer,
			Generation: 2, State: supervise.StateWorking, Session: "ses_implementer_207", LastTurnStart: at(22, 9, 14, 0),
			Locator: populatedPodLocator(token("LEGION-207", claim.RoleImplementer), "LEGION-207", 2), PluginContract: api.ServingFloor},
		{Token: architect208, Project: "legion", Tree: "LEGION-208", Issue: "LEGION-208", Role: claim.RoleArchitect, Generation: 3,
			State: supervise.StateReady, Session: "ses_architect_208", Locator: populatedPodLocator(architect208, "LEGION-208", 4), PluginContract: api.ServingFloor,
			GivenEntry: 2, LaunchProfile: "legacy", Handshake: supervise.EntryHandshake{Entry: 2, Generation: 3, QueuedAt: at(22, 8, 58, 14), ConfirmedAt: at(22, 8, 58, 51)},
			Step: supervise.StepRecord{
				At: at(22, 9, 16, 58), TurnStartedAt: at(22, 9, 16, 40), Tool: "read", CallID: "toolu_arch_3",
				ArgsBytes: 74, ArgsHash: "3f7c1a9d62b40e58", StartedAt: at(22, 9, 16, 55), EndedAt: at(22, 9, 16, 58),
			},
			LastTurnStart: at(22, 9, 16, 40), LastTurnEnd: at(22, 9, 16, 58), LastReady: at(22, 9, 15, 44),
			LastDeathCause: "the pod's process was gone at the daemon's read", LastDeathAt: at(22, 9, 15, 21),
			LastStartFailure: "the pod was not ready within the worker boot timeout", LastStartFailureAt: at(22, 9, 15, 50),
			UpdateRound: round, UpdateReasons: podUpdateReasons, UpdateTaskedAt: &tasked},
		{Token: planner208, Project: "legion", Tree: "LEGION-208", Issue: "LEGION-208", Role: claim.RolePlanner, Generation: 3,
			State: supervise.StateQueued, Session: "ses_planner_208", PluginContract: api.ServingFloor,
			UpdateRound: round, UpdateReasons: podUpdateReasons, UpdateTaskedAt: &tasked, UpdateSignalledAt: new(at(22, 9, 6, 30)),
			UpdateHead: "4c1b8e2a6f9d3047b5e1c8a2f6d940b3e7c5a128"},
		{Token: implementer208, Project: "legion", Tree: "LEGION-208", Issue: "LEGION-208", Role: claim.RoleImplementer, Generation: 3,
			State: supervise.StateWorking, Session: "ses_implementer_208", Locator: implementerLocator, PluginContract: api.ServingFloor,
			ServingGeneration: 3, GivenEntry: 4, LaunchProfile: "rebuilt", UpdateRound: round, UpdateReasons: podUpdateReasons, UpdateTaskedAt: &tasked,
			ProviderErrorRun: 2, Pending: &supervise.Delivery{ID: "outbox:" + strconv.FormatInt(rows.running208, 10), Task: populatedTask, Phase: phase.Implementing,
				QueuedAt: at(22, 9, 16, 58), Generation: 3, Entry: 4},
			Step: supervise.StepRecord{
				At: at(22, 9, 17, 12), TurnStartedAt: at(22, 9, 16, 30), Tool: "bash", CallID: "toolu_impl_11",
				ArgsBytes: 128, ArgsHash: "9b2e45c0d1f8a673", StartedAt: at(22, 9, 17, 12),
			}},
		{Token: token("LEGION-210", claim.RoleImplementer), Project: "legion", Tree: "LEGION-210", Issue: "LEGION-210", Role: claim.RoleImplementer,
			Generation: 1, State: supervise.StateFailed, Session: "ses_implementer_210",
			FailureCause: supervise.CauseDied, Failure: "launch failures ran out", FailedAt: at(22, 8, 47, 3),
			Budgets: supervise.Budgets{LaunchFailures: 4, Deaths: 1}, PendingCause: supervise.CauseDied,
			LeakCheckCause: "the shared public leak check could not be installed: GitHub answered the read of example-org/deployment at leak-check-v3 with HTTP 404: Not Found"},
		{Token: token("LEGION-211", claim.RoleImplementer), Project: "legion", Tree: "LEGION-200", Issue: "LEGION-211", Role: claim.RoleImplementer,
			Generation: 2, State: supervise.StateQueued, Session: "ses_implementer_211", GivenEntry: 1,
			Pending: &supervise.Delivery{ID: "outbox:" + strconv.FormatInt(rows.started211, 10), Task: populatedTask, Phase: phase.Implementing, QueuedAt: at(22, 8, 54, 20),
				Generation: 2, Entry: 1, SendFailures: 2, LastSendError: "post the prompt: dial tcp 10.42.0.17:13371: connect: connection refused"}},
		{Token: token("LEGION-220", claim.RoleArchitect), Project: "legion", Tree: "LEGION-208", Issue: "LEGION-220", Role: claim.RoleArchitect,
			Generation: 1, State: supervise.StateFailed, Session: "ses_architect_220",
			FailureCause: supervise.CauseDied, Failure: "launch failures ran out", FailedAt: at(22, 8, 41, 17),
			Budgets: supervise.Budgets{LaunchFailures: 4, Deaths: 1}},
		{Token: token("LEGION-220", claim.RoleImplementer), Project: "legion", Tree: "LEGION-208", Issue: "LEGION-220", Role: claim.RoleImplementer,
			Generation: 1, State: supervise.StateWorking, Session: "ses_implementer_220", GivenEntry: 1,
			Locator: populatedPodLocator(token("LEGION-220", claim.RoleImplementer), "LEGION-220", 1), PluginContract: api.ServingFloor,
			Pending: &supervise.Delivery{ID: "outbox:" + strconv.FormatInt(rows.owed220, 10), Task: populatedTask, Phase: phase.Implementing,
				QueuedAt: at(22, 9, 17, 21), Generation: 1, Entry: 1}},
		{Token: token("LEGION-212", claim.RoleTester), Project: "legion", Tree: "LEGION-212", Issue: "LEGION-212", Role: claim.RoleTester,
			Generation: 1, State: supervise.StateQueued, Session: "ses_tester_212"},
		{Token: token("LEGION-218", claim.RoleArchitect), Project: "legion", Tree: "LEGION-218", Issue: "LEGION-218", Role: claim.RoleArchitect,
			Generation: 1, State: supervise.StateQueued, Session: "ses_architect_218"},
		{Token: token("LEGION-218", claim.RoleImplementer), Project: "legion", Tree: "LEGION-218", Issue: "LEGION-218", Role: claim.RoleImplementer,
			Generation: 1, State: supervise.StateIdle, Session: "ses_implementer_218",
			Locator: populatedPodLocator(token("LEGION-218", claim.RoleImplementer), "LEGION-218", 1), PluginContract: api.ServingFloor},
		{Token: token("LEGION-218", claim.RoleReviewer), Project: "legion", Tree: "LEGION-218", Issue: "LEGION-218", Role: claim.RoleReviewer,
			Generation: 1, State: supervise.StateIdle, Session: "ses_reviewer_218", GivenEntry: 1,
			Locator: populatedPodLocator(token("LEGION-218", claim.RoleReviewer), "LEGION-218", 1), PluginContract: api.ServingFloor},
		{Token: token("LEGION-219", claim.RoleArchitect), Project: "legion", Tree: "LEGION-219", Issue: "LEGION-219", Role: claim.RoleArchitect,
			Generation: 2, State: supervise.StateQueued, Session: "ses_architect_219"},
		{Token: token("LEGION-219", claim.RoleImplementer), Project: "legion", Tree: "LEGION-219", Issue: "LEGION-219", Role: claim.RoleImplementer,
			Generation: 3, State: supervise.StateRegistered, Session: "ses_implementer_219", Budgets: supervise.Budgets{LaunchFailures: 1},
			Locator: populatedPodLocator(token("LEGION-219", claim.RoleImplementer), "LEGION-219", 3), PluginContract: api.ServingFloor},
		{Token: token("LEGION-219", claim.RoleReviewer), Project: "legion", Tree: "LEGION-219", Issue: "LEGION-219", Role: claim.RoleReviewer,
			Generation: 3, State: supervise.StateIdle, Session: "ses_reviewer_219", GivenEntry: 2,
			Locator: populatedPodLocator(token("LEGION-219", claim.RoleReviewer), "LEGION-219", 3), PluginContract: api.ServingFloor},
		{Token: token("LEGION-241", populatedChecker), Project: "legion", Tree: "LEGION-241", Issue: "LEGION-241", Role: populatedChecker,
			Generation: 1, State: supervise.StateFailed, Session: "ses_checker_241", GivenEntry: 1,
			FailureCause: supervise.CauseDied, Failure: "launch failures ran out", FailedAt: at(22, 8, 12, 40),
			Budgets: supervise.Budgets{LaunchFailures: 4, Deaths: 1}},
	} {
		s.claimAt(stopped[c.Token], c)
	}

	report := capabilities.Report{
		Claim: implementer208, Generation: 3, Locator: *implementerLocator,
		MeasuredAt: at(22, 9, 17, 3), ReportedAt: at(22, 9, 17, 4), ElapsedMs: 900,
		Rows: []capabilities.Row{
			{Name: capabilities.Subagents, OK: true, Detail: "6 task agents discovered"},
			{Name: capabilities.DispatchEnvoyTools, OK: true, Detail: "dispatch read LEGION-208 answered; envoy_whoami is active"},
			{Name: capabilities.GitHub, Detail: "gh api user: HTTP 401: Bad credentials"},
		},
	}
	s.must("the capability report of "+string(implementer208), s.st.PutCapabilityReport(s.ctx, report))
}

const populatedTask = "Implement the plan's default task."

type populatedRows struct {
	started211, running208, owed220 int64
	runningLease                    string
}

func populatedOutbox(s *seeding) populatedRows {
	started := s.enqueue("LEGION-211", record.SuperviseRequest{Op: "start", Tree: "LEGION-200", Role: claim.RoleImplementer,
		Generation: 2, Phase: phase.Implementing, Entry: 1, Task: populatedTask}, at(22, 8, 54, 0))
	ran := s.lease(started, at(22, 8, 54, 10), time.Minute)
	s.in("the finish of LEGION-211's start", func(ctx context.Context, tx pgx.Tx) error {
		return s.records.FinishOutbox(ctx, tx, ran.ID, ran.LeaseToken)
	})
	running := s.enqueue("LEGION-208", record.SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleImplementer,
		Generation: 3, Phase: phase.Implementing, Entry: 4, Task: populatedTask}, at(22, 9, 14, 0))
	lease := s.lease(running, at(22, 9, 14, 30), 10*time.Minute)
	s.enqueue("LEGION-208", record.SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleArchitect, Generation: 3, Entry: 2}, at(22, 9, 15, 30))
	s.enqueue("LEGION-208", record.Notice{Kind: "catch-up", Role: claim.RoleArchitect, PacedAt: at(22, 9, 18, 3), PacedFrom: at(22, 9, 16, 58),
		Reason:  "the tree of LEGION-208 at generation 3 as the daemon records it now; start or resume it as your role says",
		CatchUp: &record.CatchUp{Generation: 3, Launch: 4, Gates: []record.CatchUpGate{}, Issues: []record.CatchUpIssue{}}}, at(22, 9, 18, 3))
	checker240 := s.enqueue("LEGION-240", record.SuperviseRequest{Op: "start", Tree: "LEGION-240", Role: populatedChecker,
		Generation: 1, Phase: phase.Step, Entry: 1, Task: "Check the widget. Issue: LEGION-240. Phase: step."}, at(22, 8, 36, 9))
	s.in("the queue of LEGION-240's checker start", func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update outbox set created_at = $1 where id = $2`, at(22, 8, 36, 9), checker240)
		return err
	})
	tried240 := s.lease(checker240, at(22, 8, 36, 10), time.Minute)
	waits240 := fmt.Errorf("%s%s of %s: the pod %s was built before the issue's plan named %s; its update round or its release replaces it: %w",
		pods.StartWaitsForPodPrefix, populatedChecker, "LEGION-240", "legion-legion-legion-240", populatedChecker, runtime.ErrAwaitsPodUpdate)
	waited240 := at(22, 8, 36, 10)
	s.in("the wait of LEGION-240's checker for its pod", func(ctx context.Context, tx pgx.Tx) error {
		return s.records.RetryOutbox(ctx, tx, tried240.ID, tried240.LeaseToken, at(22, 9, 36, 10), waits240.Error(), &waited240)
	})
	checker220 := s.enqueue("LEGION-220", record.SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: "checker", Generation: 1}, at(22, 9, 17, 40))
	tried220 := s.lease(checker220, at(22, 9, 17, 41), time.Minute)
	waits220 := fmt.Errorf("%s%s of %s, in the pod %s: %w", pods.StartWaitsForPodPrefix, "checker", "LEGION-220",
		"legion-legion-legion-220", runtime.ErrAwaitsPodUpdate)
	waited220 := at(22, 9, 17, 41)
	s.in("the wait of LEGION-220's checker for its pod", func(ctx context.Context, tx pgx.Tx) error {
		return s.records.RetryOutbox(ctx, tx, tried220.ID, tried220.LeaseToken, at(22, 9, 18, 41), waits220.Error(), &waited220)
	})
	owed := s.enqueue("LEGION-220", record.SuperviseRequest{Op: "start", Tree: "LEGION-208", Role: claim.RoleImplementer,
		Generation: 1, Phase: phase.Implementing, Entry: 1, Task: populatedTask}, at(22, 9, 17, 20))
	sent := s.lease(owed, at(22, 9, 17, 21), time.Minute)
	s.in("the finish of LEGION-220's implementer start", func(ctx context.Context, tx pgx.Tx) error {
		return s.records.FinishOutbox(ctx, tx, sent.ID, sent.LeaseToken)
	})
	return populatedRows{started211: started, running208: running, owed220: owed, runningLease: lease.LeaseToken}
}

func populatedDeployment(s *seeding) composition {
	cfg := apifixture.LoadSettings(s.t, apifixture.SettingsFile)
	cfg.DispatchTokenBroker, cfg.DispatchTokenFile = true, ""
	cfg.Models = []string{"checker-model"}
	for _, booted := range []time.Time{at(18, 14, 3, 27), at(19, 6, 12, 0), at(21, 2, 44, 9), at(22, 9, 15, 2)} {
		_, err := s.st.RecordBoot(s.ctx, "LEGION", booted)
		s.must("a boot", err)
	}
	generation, err := s.st.MintController(s.ctx, "legion", []byte("controller-capability-hash"))
	s.must("the controller's capability", err)
	registered, err := s.st.RegisterController(s.ctx, "legion", generation, "ses_controller", []byte("controller-secret-hash"), at(22, 9, 16, 40), api.ServingFloor)
	s.must("the controller's registration", err)
	if !registered {
		s.t.Fatal("seed the controller's registration: the store did not register it")
	}
	repos := newRepositories(cfg.Project, cfg.RepositoryRenames)
	installed, missing := appInstallation{answered: true, installed: true}, appInstallation{answered: true}
	for _, read := range []struct {
		name      string
		apps      appInstallations
		readError string
	}{
		{name: "acme/gadgets", apps: appInstallations{implement: installed, review: missing}},
		{name: "acme/widgets", apps: appInstallations{implement: installed, review: installed}},
		{name: "cybermonklabs/legion", apps: appInstallations{implement: installed, review: installed}},
		{name: "sjawhar/legion", apps: appInstallations{implement: missing, review: missing}},
		{name: "zeta/archive", apps: appInstallations{review: installed},
			readError: "the implement App's installation on zeta/archive could not be read: GitHub answered 502; Legion reads it again"},
		{name: "zeta/tools", apps: appInstallations{implement: installed, review: installed}},
	} {
		repos.keepRead(ghrepo.MustParse(read.name), read.apps, read.readError)
	}
	repos.keepWebhookAnswer(ghrepo.MustParse("zeta/tools"),
		"Dispatch's GitHub App is not installed on zeta/tools: GitHub sends Legion none of its events, nothing redelivers them, and no periodic pass makes up for them, so its issues stand still until the App is installed", false)
	return composition{
		cfg: cfg, now: populatedReadAt, startedAt: at(22, 9, 15, 2),
		wakes: []supervise.WaitingWake{
			{Claim: s.token("LEGION", "LEGION-207", claim.RoleImplementer), Issue: "LEGION-207", Role: claim.RoleImplementer, Kind: supervise.WakePluginRefresh, At: at(22, 9, 17, 56)},
			{Claim: s.token("LEGION", "LEGION-208", claim.RolePlanner), Issue: "LEGION-208", Role: claim.RolePlanner, Kind: supervise.WakeLaunch, At: at(22, 9, 18, 11)},
		},
		dispatchTokens: &sandbox.DispatchTokens{TransitionLaunches: 2, LastTransitionLaunch: at(22, 9, 17, 3), LiveLaunches: 3, Complete: true},
		secretsIssued:  true, probed: true,
		image: bootprobe.ImageReport{ModelFallback: "on", CapacityWaits: 2, CapacityReason: "0/3 nodes are available: 3 Insufficient cpu."},
		caches: []sandbox.CacheStatus{
			{Repo: ghrepo.MustParse("acme/widgets"), Sandbox: "legion-legion-cache-acme-widgets-d782c874", State: "ready", Ready: true,
				Address: "http://legion-legion-cache-acme-widgets-d782c874.legion.svc:8418", Claim: "cache-legion-legion-cache-acme-widgets-d782c874",
				Health: &repocache.Health{Ready: true, Repo: "acme/widgets", Head: "34a7ac80e9c3389ffbc1bbeece371ccacc043992",
					LastFetchAt: at(22, 9, 2, 30), Bytes: 6612345678, VolumeBytes: new(uint64(20 << 30)), AvailableBytes: new(uint64(107374182)),
					RepackOutOfSpaceAt: time.Date(2126, 9, 16, 2, 15, 33, 0, time.UTC)}},
			{Repo: ghrepo.MustParse("zeta/tools"), Sandbox: "legion-legion-cache-zeta-tools-1b2c3d4e", State: "failing",
				Reason: "container cache CrashLoopBackOff: back-off 5m0s restarting failed container (restarted 4 times)",
				Claim:  "cache-legion-legion-cache-zeta-tools-1b2c3d4e"},
			{Repo: ghrepo.MustParse("acme/legacy"), Sandbox: "legion-legion-cache-acme-legacy-0a1b2c3d", State: "starting",
				RetainedUntil: time.Date(2126, 9, 29, 9, 0, 0, 0, time.UTC), Claim: "cache-legion-legion-cache-acme-legacy-0a1b2c3d"},
		},
		repositories: repos,
		consumers: []intake.ConsumerLag{
			{Name: "legion-go-LEGION-dispatch", LastHandledAt: at(22, 9, 17, 50)},
			{Name: "legion-go-LEGION-github", Waiting: 412, OldestAt: at(22, 9, 5, 34), OldestAge: 754 * time.Second,
				LastHandledAt: at(22, 9, 16, 41), Stalled: true},
			{Name: "legion-go-LEGION-wake", Unavailable: "read the consumer's info: context deadline exceeded"},
		},
	}
}

func seedPopulatedRecord(s *seeding) (composition, populatedRows) {
	populatedRecord(s)
	rows := populatedOutbox(s)
	populatedClaims(s, rows)
	c := populatedDeployment(s)
	c.armed = true
	populatedIntake(s)
	populatedPodHolds(s)
	s.in("the flow run record", func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `insert into flow_boots (project, first_boot_at) values ($1,$2)`, c.cfg.Project, at(22, 8, 0, 0)); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into flow_legacy_repos (project,repo) values ($1,'acme/widgets')`, c.cfg.Project); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `insert into flow_runs (project,issue,began_at,began_by,ended_at,ended_by,
			delivered_at,delivery_repo,delivery_pr_repo,delivery_pr_number) values
			($1,'LEGION-212',$2,'admission',null,null,null,null,null,null),
			($1,'LEGION-207',$2,'admission',$3,'done',$3,'acme/widgets','acme/widgets',1239)`,
			c.cfg.Project, at(22, 8, 1, 30), at(22, 8, 40, 12))
		return err
	})
	s.in("the live P0 bound", func(ctx context.Context, tx pgx.Tx) error {
		_, err := store.RecordP0BoundChangeTx(ctx, tx, store.P0BoundChange{Project: c.cfg.Project, Mode: store.P0BoundSet, Bound: 3,
			By:     store.PauseActor{Kind: store.PauseByController, Session: "ses_controller"},
			Reason: "the P0 issues outran the gateway", At: at(22, 9, 10, 0)})
		return err
	})
	s.published(c.cfg.Project, at(22, 9, 17, 30))
	s.ranked(c.cfg.Project, at(22, 9, 17, 30), "LEGION-211", []string{"LEGION-211"}, []record.RankHolder{
		{Issue: "LEGION-208", BelowFirst: true},
		{Issue: "LEGION-210"},
		{Issue: "LEGION-212"},
		{Issue: "LEGION-218", BelowFirst: true},
		{Issue: "LEGION-219", BelowFirst: true},
		{Issue: "LEGION-220", BelowFirst: true},
		{Issue: "LEGION-240", BelowFirst: true},
		{Issue: "LEGION-241", BelowFirst: true},
	},
		record.RankBand{Band: "P0", Returned: []string{"LEGION-212"}},
		record.RankBand{Band: "P1", Starting: []string{"LEGION-211"}},
		record.RankBand{Band: "none", Starting: []string{"LEGION-216"}})
	return c, rows
}

func seedPopulated(s *seeding) composition {
	c, _ := seedPopulatedRecord(s)
	return c
}

func populatedPodHolds(s *seeding) {
	for _, pass := range []time.Time{at(21, 22, 4, 0), at(22, 9, 17, 0)} {
		s.must("a pass of the idle rule over LEGION-219's pod", s.st.RecordPodHold(s.ctx, store.PodHold{
			Project: "legion", Issue: "LEGION-219", Reason: workflow.IdleHoldBackgroundWork.String(), Detail: "async-job", At: pass,
		}))
	}
}

func populatedIntake(s *seeding) {
	// A give-up queues no notice: the daemon sends its controller no notice of its own, and the state
	// reads each give-up from its intake record alone.
	noNotice := func(given record.IntakeFailure) {
		s.t.Helper()
<<<<<<< d7f5da718df4ebf940b9d8186597fc4b43019760
		if given.NoticeID == 0 || given.Dropped {
			s.t.Fatalf("seed the give-up of %s's message %d: no notice told its issue's architect of it (dropped %v)", given.Consumer, given.StreamSeq, given.Dropped)
		}
		row := s.lease(given.NoticeID, at, time.Minute)
		s.in("the publish of the give-up notice", func(ctx context.Context, tx pgx.Tx) error {
			return s.records.FinishOutbox(ctx, tx, row.ID, row.LeaseToken)
		})
=======
		if given.NoticeID != 0 {
			s.t.Fatalf("seed the give-up of %s's message %d: notice %d counted it; want none, though a controller is registered", given.Consumer, given.StreamSeq, given.NoticeID)
		}
>>>>>>> 25a2c6a345b4e935f07110a5775d7ee60210e3bb
	}

	bound := record.IntakeMessage{Project: "LEGION", Consumer: "legion-go-LEGION-dispatch",
		Subject: "notifications.dispatch.issue.LEGION-209.issue.updated", StreamSeq: 6044801, StoredAt: at(22, 6, 30, 0),
		Payload: []byte(`{"source":"dispatch","event_id":"dispatch-6044801","key":"LEGION-209"}`), EventSource: "dispatch", EventID: "dispatch-6044801"}
	const boundError = "apply the issue event: read LEGION-209 from Dispatch: context deadline exceeded"
	s.in("the first failed delivery of LEGION-209's event", func(ctx context.Context, tx pgx.Tx) error {
		_, err := s.records.NoteFailure(ctx, tx, bound, 1, boundError, at(22, 6, 30, 4))
		return err
	})
	var boundGiven record.IntakeFailure
	s.in("the give-up of LEGION-209's event at its bound", func(ctx context.Context, tx pgx.Tx) error {
		failure, err := s.records.NoteFailure(ctx, tx, bound, 21, boundError, at(22, 7, 31, 4))
		if err != nil {
			return err
		}
		given, gaveUp, err := s.records.GiveUpIntakeMessage(ctx, tx, "LEGION", failure.ID, record.GiveUpBound, boundError, at(22, 7, 31, 4))
		if err == nil && !gaveUp {
			s.t.Fatalf("seed the give-up of LEGION-209's event: record %d was no open failure", failure.ID)
		}
		boundGiven = given
		return err
	})
	noNotice(boundGiven)

	passed := record.IntakeMessage{Project: "LEGION", Consumer: "legion-go-LEGION-github",
		Subject: "notifications.github.acme.widgets.pr.1247.review", StreamSeq: 812004, StoredAt: at(22, 6, 2, 0),
		Payload: []byte(`{"source":"github","event_id":"github-9b2c71e0","repository":"acme/widgets","number":1247}`), EventSource: "github", EventID: "github-9b2c71e0"}
	const passedError = "apply the review event: read acme/widgets#1247 from GitHub: 502 Bad Gateway"
	for _, failed := range []struct {
		delivered int
		at        time.Time
	}{{1, at(22, 6, 2, 3)}, {3, at(22, 6, 20, 0)}} {
		s.in("a failed delivery of LEGION-208's review event", func(ctx context.Context, tx pgx.Tx) error {
			_, err := s.records.NoteFailure(ctx, tx, passed, failed.delivered, passedError, failed.at)
			return err
		})
	}
	var listed []record.OpenFailure
	s.in("the sweep's pass that listed the review event", func(ctx context.Context, tx pgx.Tx) error {
		var err error
		listed, err = s.records.ListPassedFailures(ctx, tx, "LEGION", passed.Consumer, passed.StreamSeq)
		return err
	})
	if len(listed) != 1 {
		s.t.Fatalf("seed the sweep of the GitHub consumer: it listed %+v, want the one open failure", listed)
	}
	var swept []record.IntakeFailure
	s.in("the sweep's give-up of the review event", func(ctx context.Context, tx pgx.Tx) error {
		var err error
		swept, err = s.records.SweepPassedFailures(ctx, tx, "LEGION", []int64{listed[0].ID}, at(22, 7, 50, 0), at(22, 7, 55, 0))
		return err
	})
	if len(swept) != 1 || swept[0].NoticeID != 0 || swept[0].Dropped {
		s.t.Fatalf("seed the sweep of the GitHub consumer: it gave up %+v, want the one failure it listed, kept for an operator with no notice", swept)
	}
<<<<<<< d7f5da718df4ebf940b9d8186597fc4b43019760
=======
	noNotice(swept[0])
>>>>>>> 25a2c6a345b4e935f07110a5775d7ee60210e3bb

	undecodable := record.IntakeMessage{Project: "LEGION", Consumer: "legion-go-LEGION-dispatch",
		Subject: "notifications.dispatch.issue.LEGION-214.issue.updated", StreamSeq: 6044896, StoredAt: at(22, 8, 40, 12),
		Payload: []byte(`{"source":"dispatch","event_id":`)}
	var undecodableGiven record.IntakeFailure
	s.in("the give-up of LEGION-214's message that did not decode", func(ctx context.Context, tx pgx.Tx) error {
		given, recorded, err := s.records.RecordUndecodable(ctx, tx, undecodable, 1, "decode Envoy envelope: unexpected end of JSON input", at(22, 8, 40, 13))
		if err == nil && !recorded {
			s.t.Fatal("seed the give-up of LEGION-214's message: it was recorded as given up already")
		}
		undecodableGiven = given
		return err
	})
	noNotice(undecodableGiven)
}

func seedPaused(s *seeding) composition {
	c, rows := seedPopulatedRecord(s)
	s.in("the finish of LEGION-208's start", func(ctx context.Context, tx pgx.Tx) error {
		return s.records.FinishOutbox(ctx, tx, rows.running208, rows.runningLease)
	})
	_, err := pauseService(s, c.cfg, populatedReadAt).Pause(s.ctx, store.PauseActor{Kind: store.PauseByController, Session: "ses_controller"},
		"the model provider is refusing every turn")
	s.must("the pause", err)
	c.now = populatedReadAt.Add(10 * time.Second)
	return c
}

func pauseService(s *seeding, cfg config.Config, at time.Time) *pause.Service {
	s.t.Helper()
	pauses, err := pause.New(pause.Options{Store: s.st, Records: s.records, Project: cfg.Project,
		Log: quietLogger(), Now: func() time.Time { return at }})
	s.must("the pause service", err)
	return pauses
}
