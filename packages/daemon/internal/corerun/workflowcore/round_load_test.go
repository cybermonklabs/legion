package workflowcore_test

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	engine "github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func TestALegacyMergeCarriesOnlyAnApprovalOfThePreMoveHead(t *testing.T) {
	t.Parallel()
	const repo, before, after = "sjawhar/legion", "h2", "h3"
	for _, tc := range []struct {
		name, decisionHead string
		newWork            bool
		want               record.Approval
		reruns             []int64
		role               claim.Role
	}{
		{name: "forward_from_the_approved_head", decisionHead: before,
			want: record.Approval{Yes: true, Head: before, MergerTold: "merge@" + after}},
		{name: "forward_with_only_the_destination_approved", decisionHead: after,
			want: record.Approval{ResetWhy: "no recorded approval names the prior head", MergerTold: "hold@" + after}, reruns: []int64{4}, role: claim.RoleReviewer},
		{name: "new_work_from_the_approved_head", decisionHead: before, newWork: true,
			want: record.Approval{ResetWhy: "the head changed without a forward merge of main", MergerTold: "hold@" + after}, reruns: []int64{3, 4}, role: claim.RoleTester},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, phase.Merging, nil)
			r.seedPullRequest(record.PullRequest{State: record.PullRequestOpen, HeadSHA: before, Base: "main"})
			records := record.NewStore()
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				return records.PutPhase(ctx, tx, record.PhaseRow{Issue: issueKey, StepTask: "default", StepPlace: 4,
					Role: claim.RoleReviewer, Claim: "legion-legion-legion-208-reviewer",
					Decision: &record.ReviewDecision{State: workflow.DecisionApproved, Head: tc.decisionHead}})
			})
			applyRoundLoadFact(r, "synchronize", intake.PullRequestSynchronized{Repo: repo, Number: 42,
				Before: before, HeadSHA: after, Base: "main", UpdatedAt: r.clock.Now(),
				Commits: &intake.HeadCommits{From: before, To: after, NewWork: tc.newWork}})
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				pr, err := records.PullRequestByNumber(ctx, tx, repo, 42)
				if err != nil {
					return err
				}
				if pr == nil || pr.HeadSHA != after || pr.Approval == nil || *pr.Approval != tc.want {
					t.Fatalf("pull request = %+v, want head %s and approval %+v", pr, after, tc.want)
				}
				stored, err := records.Plan(ctx, tx, issueKey, 7)
				if err != nil {
					return err
				}
				if task, ok := stored.TaskOf("default"); !ok || task.Place.Kind != record.PlaceMerge || !slices.Equal(task.Reruns, tc.reruns) {
					t.Fatalf("task = %+v, want default staying at its merge with reruns %v", task, tc.reruns)
				}
				return nil
			})
			wantMessage := "Do not merge pull request " + repo + "#42"
			if tc.want.Yes {
				wantMessage = "reads yes at head " + after + ": merge that head only"
			}
			messages := payloads[record.RoleMessage](r, record.OutboxKindRoleMessage)
			if !slices.ContainsFunc(messages, func(m record.RoleMessage) bool {
				return m.Role == "legion-legion-legion-208-merger" && strings.Contains(m.Body, wantMessage)
			}) {
				t.Fatalf("role messages = %+v, want the merger told %q", messages, wantMessage)
			}
			starts := r.starts()
			if tc.role == "" && len(starts) != 0 || tc.role != "" && (len(starts) != 1 || starts[0].Role != tc.role) {
				t.Fatalf("worker starts = %+v, want only %q (empty means none)", starts, tc.role)
			}
		})
	}
}

func TestARetryOfALinkedOnlyStuckRoundTellsTheReviewerWhy(t *testing.T) {
	t.Parallel()
	const repo, head = "sjawhar/legion", "c3"
	r := newRig(t, phase.Reviewing, nil)
	r.seedEntry(claim.RoleReviewer, record.RunEntry{Entry: 1, Task: "review", Given: "review"})
	r.seedPullRequest(record.PullRequest{Number: 43, Branch: "docs-fix", State: record.PullRequestOpen, HeadSHA: head})
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().ReplacePullRequestLinks(ctx, tx, issueKey, []record.PullRequestLink{{Repo: repo, Number: 43}})
	})
	reviewer := runOf(t, r.load(workflow.Event{}), workflow.Reviewer)
	const key = "handoff:LEGION-208:7:7:7:reviewer:reviewing:default:0:1:c3:"
	event := workflow.NewReport(0, workflow.Report{Key: key, Claim: reviewer.Claim, Role: workflow.Reviewer, Task: "default",
		Generation: 7, Serving: 7, Entry: 1, Commit: head, Body: `{"head":"c3"}`, Record: "rec-" + key, Version: 1, Session: "ses-reviewer"})
	before := r.load(event)
	if before.PullRequest.Number != 0 || len(before.Linked) != 1 || before.Linked[0].Number != 43 {
		t.Fatalf("round loaded own PR %+v and links %+v; want only linked PR #43", before.PullRequest, before.Linked)
	}
	r.apply(key, event)
	var reason string
	for _, notice := range payloads[record.Notice](r, record.OutboxKindNotice) {
		if notice.Kind == "review-stuck" {
			reason = notice.Reason
		}
	}
	if !strings.Contains(reason, repo+"#43") {
		t.Fatalf("the completed round's stuck notice = %q, want it to name the linked PR #43", reason)
	}
	r.clock.Advance(time.Second)
	applyRoundLoadFact(r, "fail-reviewer", intake.ClaimFailed{Issue: issueKey, Role: claim.RoleReviewer})
	applyRoundLoadFact(r, "retry-reviewer", intake.RetryOrEscalate{Issue: issueKey, Decision: intake.RetryDecision})
	if starts := r.starts(); len(starts) != 1 || starts[0].Role != claim.RoleReviewer ||
		starts[0].Phase != phase.Reviewing || !strings.Contains(starts[0].Task, reason) {
		t.Fatalf("retry starts = %+v, want one reviewer in reviewing told %q", starts, reason)
	}
	if n := r.count(`select count(*) from outbox where issue = $1 and kind = 'notice' and payload->>'kind' = 'review-stuck'`, issueKey); n != 1 {
		t.Errorf("owner's review-stuck notices = %d, want only the completion's notice", n)
	}
}

func applyRoundLoadFact(r *rig, key string, fact intake.Fact) {
	r.t.Helper()
	flow := engine.New(record.NewStore(), engine.Config{Project: "LEGION", Clock: r.clock.Now}, slog.New(slog.DiscardHandler), workflowtest.Core)
	result, err := intake.ApplyFact(r.t.Context(), r.facts, "test", key, fact, flow)
	if err != nil || result.Refusal != nil || result.Unspent || result.Duplicate {
		r.t.Fatalf("apply %s (%T): %+v, %v", key, fact, result, err)
	}
}
