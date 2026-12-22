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
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	engine "github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// A task that stood at its merge before the upgrade holds no saved approval. A move of its own pull
// request from the head its reviewer's decision approved gives it that approval at the prior head, and
// the move is then Dispatch's to answer (the read the core asks, read_forward, which the engine queues
// and whose answer, ForwardMergeComputed, it hands the core): a merge of main carries the approval, and
// the merger may merge; a commit that is no merge of main resets it, and the stale steps run again. A
// decision of another head proves no approval of the move, which no read then carries: it resets as
// an unread move.
func TestALegacyMergeCarriesOnlyAnApprovalOfThePreMoveHead(t *testing.T) {
	t.Parallel()
	const repo, before, after = "sjawhar/legion", "h2", "h3"
	carries, newWork := true, false
	for _, tc := range []struct {
		name, decisionHead string
		answer             *bool
		want               record.Approval
		reruns             []int64
		role               claim.Role
	}{
		{name: "forward_from_the_approved_head", decisionHead: before, answer: &carries,
			want: record.Approval{Yes: true, Head: before, MergerTold: "merge@" + after}},
		{name: "forward_with_only_the_destination_approved", decisionHead: after,
			want:   record.Approval{ResetWhy: "the head changed, and no read of Dispatch carried an approval to it", MergerTold: "hold@" + after},
			reruns: []int64{3, 4}, role: claim.RoleTester},
		{name: "new_work_from_the_approved_head", decisionHead: before, answer: &newWork,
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
				Before: before, HeadSHA: after, Base: "main", UpdatedAt: r.clock.Now()})
			reads := payloads[record.ForwardMergeRead](r, record.OutboxKindForwardMergeRead)
			if tc.answer == nil {
				if len(reads) != 0 {
					t.Fatalf("a move no approval reads queued the reads %+v, want none", reads)
				}
			} else {
				if len(reads) != 1 || reads[0].From != before || reads[0].Head != after || !reads[0].Carry {
					t.Fatalf("the move queued the reads %+v, want one Carry read of %s to %s", reads, before, after)
				}
				if told := payloads[record.RoleMessage](r, record.OutboxKindRoleMessage); slices.ContainsFunc(told, func(m record.RoleMessage) bool {
					return strings.Contains(m.Body, ": merge that head only")
				}) {
					t.Fatalf("the merger was told to merge before Dispatch answered: %+v", told)
				}
				baseMergesOnly := *tc.answer
				applyRoundLoadFact(r, "forward-merge-read", intake.ForwardMergeComputed{Issue: issueKey, Read: reads[0],
					Answer: dispatch.ForwardMergeAnswer{Read: true, Base: "base-main", From: before, To: after, BaseMergesOnly: &baseMergesOnly,
						ConflictMerges: []string{}}})
			}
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
	r := newRig(t, phase.Reviewing, nil)
	reason := linkedOnlyRound(r, true)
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

// The operator's retry of the reviewer (`legion claims retry`, intake.RestartPhase) is the core's
// retry event, on a state the loader reads the restarted task's pull request and links into
// (workflow.RestartTask): the reviewer of a stuck round is told the operator's reason, then why the
// round stands stuck (the core's restartWhy), and the owner is told nothing again. Without that read
// the core reads no round on a restart and tells the operator's reason alone. The control retries
// the reviewer before it completed its round, which stands open, not stuck: the operator's reason
// alone, and no review-stuck notice.
func TestAnOperatorRetryOfALinkedOnlyStuckRoundTellsTheReviewerWhy(t *testing.T) {
	t.Parallel()
	const operator, stuckWords = "the operator retried this phase's worker", "the reviewer completed its round on pull request"
	for _, c := range []struct {
		name      string
		completed bool
		notices   int
	}{
		{name: "the reviewer completed its round", completed: true, notices: 1},
		{name: "control: the reviewer has not completed its round", completed: false, notices: 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, phase.Reviewing, nil)
			reason := linkedOnlyRound(r, c.completed)
			r.clock.Advance(time.Second)
			applyRoundLoadFact(r, "restart-reviewer", intake.RestartPhase{Issue: issueKey, Role: claim.RoleReviewer})
			starts := r.starts()
			if len(starts) != 1 || starts[0].Role != claim.RoleReviewer || starts[0].Phase != phase.Reviewing ||
				!strings.Contains(starts[0].Task, operator) {
				t.Fatalf("restart starts = %+v, want one reviewer in reviewing told %q", starts, operator)
			}
			want := operator
			if c.completed {
				want += ": " + reason
			}
			if told := strings.Contains(starts[0].Task, stuckWords); told != c.completed || !strings.Contains(starts[0].Task, want) {
				t.Fatalf("restart task = %q, tells the stuck round %v; want %v, told %q", starts[0].Task, told, c.completed, want)
			}
			if n := r.count(`select count(*) from outbox where issue = $1 and kind = 'notice' and payload->>'kind' = 'review-stuck'`, issueKey); n != c.notices {
				t.Errorf("owner's review-stuck notices = %d, want %d", n, c.notices)
			}
		})
	}
}

// linkedOnlyRound seeds the reviewer at entry 1 of the issue in reviewing, whose round reads only
// the issue's linked open pull request sjawhar/legion#43 at c3 (no pull request of its own), and,
// where completed, applies the reviewer's completion at c3 with no review that decides #43, so the
// round stands stuck. It answers the reason the completion's review-stuck notice told the owner,
// which names #43, and "" where the reviewer did not complete.
func linkedOnlyRound(r *rig, completed bool) string {
	r.t.Helper()
	const repo, head = "sjawhar/legion", "c3"
	r.seedEntry(claim.RoleReviewer, record.RunEntry{Entry: 1, Task: "review", Given: "review"})
	r.seedPullRequest(record.PullRequest{Number: 43, Branch: "docs-fix", State: record.PullRequestOpen, HeadSHA: head})
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().ReplacePullRequestLinks(ctx, tx, issueKey, []record.PullRequestLink{{Repo: repo, Number: 43}})
	})
	if !completed {
		return ""
	}
	reviewer := runOf(r.t, r.load(workflow.Event{}), workflow.Reviewer)
	const key = "handoff:LEGION-208:7:7:7:reviewer:reviewing:default:0:1:c3:"
	event := workflow.NewReport(0, workflow.Report{Key: key, Claim: reviewer.Claim, Role: workflow.Reviewer, Task: "default",
		Generation: 7, Serving: 7, Entry: 1, Commit: head, Body: `{"head":"c3"}`, Record: "rec-" + key, Version: 1, Session: "ses-reviewer"})
	before := r.load(event)
	if before.PullRequest.Number != 0 || len(before.Linked) != 1 || before.Linked[0].Number != 43 {
		r.t.Fatalf("round loaded own PR %+v and links %+v; want only linked PR #43", before.PullRequest, before.Linked)
	}
	r.apply(key, event)
	var reason string
	for _, notice := range payloads[record.Notice](r, record.OutboxKindNotice) {
		if notice.Kind == "review-stuck" {
			reason = notice.Reason
		}
	}
	if !strings.Contains(reason, repo+"#43") {
		r.t.Fatalf("the completed round's stuck notice = %q, want it to name the linked PR #43", reason)
	}
	return reason
}

func applyRoundLoadFact(r *rig, key string, fact intake.Fact) {
	r.t.Helper()
	flow := engine.New(record.NewStore(), engine.Config{Project: "LEGION", Clock: r.clock.Now}, slog.New(slog.DiscardHandler), workflowtest.Core)
	result, err := intake.ApplyFact(r.t.Context(), r.facts, "test", key, fact, flow)
	if err != nil || result.Refusal != nil || result.Unspent || result.Duplicate {
		r.t.Fatalf("apply %s (%T): %+v, %v", key, fact, result, err)
	}
}
