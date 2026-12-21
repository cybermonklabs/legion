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
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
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
		voteOnly           bool
		materialized       bool
		want               record.Approval
		reruns             []int64
		role               claim.Role
	}{
		{name: "forward_from_the_approved_head", decisionHead: before,
			want: record.Approval{Yes: true, Head: before, MergerTold: "merge@" + after}},
		{name: "forward_with_only_the_destination_approved", decisionHead: after,
			want: record.Approval{ResetWhy: "no recorded approval names the prior head", MergerTold: "hold@" + after}, reruns: []int64{4}, role: claim.RoleReviewer},
		{name: "forward_with_only_a_github_vote_at_the_prior_head", decisionHead: before, voteOnly: true,
			want: record.Approval{ResetWhy: "no recorded approval names the prior head", MergerTold: "hold@" + after}, reruns: []int64{4}, role: claim.RoleReviewer},
		{name: "forward_with_a_materialized_github_approval_at_the_prior_head", decisionHead: before, voteOnly: true, materialized: true,
			want: record.Approval{ResetWhy: "no recorded approval names the prior head", MergerTold: "hold@" + after}, reruns: []int64{4}, role: claim.RoleReviewer},
		{name: "forward_with_a_materialized_completion_approval_at_the_prior_head", decisionHead: before, materialized: true,
			want: record.Approval{Yes: true, Head: before, MergerTold: "merge@" + after}},
		{name: "new_work_from_the_approved_head", decisionHead: before, newWork: true,
			want: record.Approval{ResetWhy: "the head changed without a forward merge of main", MergerTold: "hold@" + after}, reruns: []int64{3, 4}, role: claim.RoleTester},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, phase.Merging, nil)
			pr := record.PullRequest{State: record.PullRequestOpen, HeadSHA: before, Base: "main"}
			if tc.materialized {
				pr.Approval = &record.Approval{Yes: true, Head: before, MergerTold: "merge@" + before}
			}
			r.seedPullRequest(pr)
			records := record.NewStore()
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				const body = `{"review":"approved"}`
				row := record.PhaseRow{Issue: issueKey, StepTask: "default", StepPlace: 4,
					Role: claim.RoleReviewer, Claim: "legion-legion-legion-208-reviewer",
					Decision: &record.ReviewDecision{State: workflow.DecisionApproved, Head: tc.decisionHead, Body: body, Entry: 1}}
				if tc.voteOnly {
					row.Decision.Review = 11
				} else {
					row.HandoffCommit, row.Verdict, row.CompletedAt = tc.decisionHead, workflow.VerdictPass, r.clock.Now().Add(-time.Second)
					row.HandoffReport, row.HandoffRecord, row.HandoffVersion, row.HandoffSession = body, "rec-review", 1, "ses-reviewer"
				}
				return records.PutPhase(ctx, tx, row)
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

func TestARetryOfAReviewRoundReadsOnlyItsOwnPullRequest(t *testing.T) {
	t.Parallel()
	const repo, key = "sjawhar/legion", "handoff:LEGION-208:7:7:7:reviewer:reviewing:default:0:1:c3:pass"
	const linkRejection = "fix only the linked pull request"
	for _, tc := range []struct {
		name string
		own  *record.PullRequest
	}{
		{name: "linked pull request alone"},
		{name: "own pull request waiting on GitHub", own: &record.PullRequest{
			Number: 42, State: record.PullRequestOpen, HeadSHA: "c3", Base: "main", MergeState: record.MergeStateBehind,
			Mergeability: record.MergeabilityMergeable, CheckedHead: "c3",
			CheckRuns: []record.AttemptRun{{Name: "unit", ID: 1, Head: "c3", Conclusion: record.RunSucceeded}},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, completion := reviewingRig(t, tc.own)
			r.seedPullRequest(record.PullRequest{Number: 43, Branch: "docs-fix", State: record.PullRequestOpen, HeadSHA: "linked-head",
				ReviewDecision: &record.ReviewDecision{State: workflow.DecisionChangesRequested, Head: "linked-head", Body: linkRejection, Review: 11}})
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				return record.NewStore().ReplacePullRequestLinks(ctx, tx, issueKey, []record.PullRequestLink{{Repo: repo, Number: 43}})
			})
			fact := completion(key)
			before := r.load(workflow.NewReport(0, workflowcore.ReportOf(key, fact)))
			var ownNumber int64
			if tc.own != nil {
				ownNumber = 42
			}
			if before.PullRequest.Number != ownNumber || len(before.Linked) != 1 || before.Linked[0].Number != 43 ||
				before.Linked[0].Decision.State != workflow.DecisionChangesRequested {
				t.Fatalf("round loaded own pull request %+v and links %+v, want own number %d and the rejection on link #43",
					before.PullRequest, before.Linked, ownNumber)
			}
			if tc.own != nil && (before.PullRequest.MergeState != string(record.MergeStateBehind) || before.PullRequest.Checks == "") {
				t.Fatalf("round loaded pull request #42 with merge state %q and check summary %q, want behind with a check from c3",
					before.PullRequest.MergeState, before.PullRequest.Checks)
			}
			applyReviewCompletion(r, key, fact)

			wantNotices := 0
			var reason string
			for _, notice := range payloads[record.Notice](r, record.OutboxKindNotice) {
				if notice.Kind == "review-stuck" {
					reason = notice.Reason
				}
			}
			if tc.own == nil {
				roundEntry(t, r)
				if reason != "" {
					t.Fatalf("the linked-only round told the owner it was stuck: %q", reason)
				}
			} else {
				wantNotices = 1
				if !strings.Contains(reason, repo+"#42") || strings.Contains(reason, repo+"#43") {
					t.Fatalf("the completed round's stuck notice = %q, want it to name only its own pull request #42", reason)
				}
			}
			r.clock.Advance(time.Second)
			applyRoundLoadFact(r, "fail-reviewer", intake.ClaimFailed{Issue: issueKey, Role: claim.RoleReviewer})
			applyRoundLoadFact(r, "retry-reviewer", intake.RetryOrEscalate{Issue: issueKey, Decision: intake.RetryDecision})
			starts := r.starts()
			if len(starts) != 1 || starts[0].Role != claim.RoleReviewer || starts[0].Phase != phase.Reviewing ||
				(reason != "" && !strings.Contains(starts[0].Task, reason)) || strings.Contains(starts[0].Task, linkRejection) {
				t.Fatalf("retry starts = %+v, want one reviewer in reviewing with only its own stuck reason %q", starts, reason)
			}
			if n := r.count(`select count(*) from outbox where issue = $1 and kind = 'notice' and payload->>'kind' = 'review-stuck'`, issueKey); n != wantNotices {
				t.Errorf("owner's review-stuck notices = %d, want %d; retry must send none", n, wantNotices)
			}
		})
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
