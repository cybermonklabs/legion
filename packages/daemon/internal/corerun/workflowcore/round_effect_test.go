package workflowcore_test

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core"
	composed "github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	engine "github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// A round open goes to the obligation table, not to a message carrier.
func TestARoundIsNotSentAtOnce(t *testing.T) {
	t.Parallel()
	round := workflow.Effect{ID: 7, Kind: workflow.EffectOpen, Open: core.Open{Kind: "round", Subject: roundSubject,
		Episode: 7, Owner: "LEG-7/architect", WorkLimit: core.StartBound}}
	if view := (workflowcore.Core{}).Effect(round); view.Carry || !view.Keep {
		t.Errorf("the runner's view of the round open is %+v; want kept for composition, not carried", view)
	}
}

// reviewingRig records the pull request, if any, before the reviewer starts so entry 1 reads it.
func reviewingRig(t *testing.T, pr *record.PullRequest) (*rig, func(key string) intake.HandoffComplete) {
	t.Helper()
	r := newRig(t, phase.Reviewing, nil)
	if pr != nil {
		r.seedPullRequest(*pr)
	}
	r.seedEntry(claim.RoleReviewer, record.RunEntry{Entry: 1, Task: "review", Given: "review"})
	reviewer := runOf(t, r.load(workflow.Event{}), workflow.Reviewer)
	return r, func(key string) intake.HandoffComplete {
		return intake.HandoffComplete{Issue: issueKey, Claim: claim.Token(reviewer.Claim), Role: claim.RoleReviewer, Task: "default",
			Generation: 7, Serving: 7, Entry: 1, Commit: "c3", Verdict: workflow.VerdictPass, Report: `{"head":"c3"}`,
			HandoffRecord: "rec-" + key, HandoffVersion: 1, Session: "ses-reviewer", OwnClaim: true, Received: r.clock.Now()}
	}
}

func applyReviewCompletion(r *rig, key string, fact intake.HandoffComplete) {
	r.t.Helper()
	result, err := intake.ApplyFact(r.t.Context(), r.facts, "api", key, fact, workflowcore.Completion(r.runner(), key))
	if err != nil || result.Refusal != nil || result.Duplicate || result.Unspent {
		r.t.Fatalf("apply review completion %s: result %+v, refusal %+v, error %v", key, result, result.Refusal, err)
	}
}

// roundSubject is the subject of the round obligation of the issue's task (workflow.RoundSubject).
const roundSubject = issueKey + "/default/reviewer/round"

// roundEntry is the round obligation the project's table holds for the issue's task, failing where it
// holds none.
func roundEntry(t *testing.T, r *rig) composed.Entry {
	t.Helper()
	for _, e := range r.projectState().Table.Entries {
		if e.ID.Kind == "round" && e.ID.Subject == roundSubject {
			return e
		}
	}
	t.Fatalf("the table holds no round obligation of %s: %+v", roundSubject, r.projectState().Table.Entries)
	return composed.Entry{}
}

// ownerNotices counts the owner notices of the obligation id the outbox holds.
func ownerNotices(r *rig, id composed.ID) int {
	n := 0
	for _, notice := range payloads[record.Notice](r, record.OutboxKindNotice) {
		if notice.Kind == record.CoreObligationOwnerNotice && notice.Obligation != nil && notice.Obligation.Kind == id.Kind &&
			notice.Obligation.Subject == id.Subject && notice.Obligation.Episode == id.Episode {
			n++
		}
	}
	return n
}

// Without a pull request the approving completion cannot advance. Its round opens for the
// architect, who is told at the start limit, but not a moment before it.
func TestARoundThatAnswersNothingTellsItsOwnerAtTheStartLimit(t *testing.T) {
	t.Parallel()
	r, completion := reviewingRig(t, nil)
	runner := r.daemon()
	const key = "handoff:LEGION-208:7:7:7:reviewer:reviewing:default:0:1:c3:pass"
	fact := completion(key)
	got, err := runner.Apply(t.Context(), issueKey, key, workflowcore.Event(issueKey,
		workflow.NewReport(workflowcore.TimeOf(fact.Received), workflowcore.ReportOf(key, fact))))
	if err != nil {
		t.Fatal(err)
	}
	if answer := workflowcore.AnswerOf(got); answer.Refusal != nil {
		t.Fatalf("review completion refused: %+v", answer.Refusal)
	}
	for _, f := range workflowEffects(got.Effects) {
		if f.Kind == workflow.EffectOpen && f.Open.Kind == "round" || f.Kind == workflow.EffectRoleMessage {
			t.Fatalf("the round open reached the runner or sent the reviewer a message: %+v", got.Effects)
		}
	}
	entry := roundEntry(t, r)
	start := composed.DefaultLimits().WorkStart
	if entry.Owner != "legion-legion-legion-208-architect" || entry.WorkPoint != entry.Created+start {
		t.Fatalf("the round obligation is %+v; want it owed by the architect with its work point the start limit after it opened", entry)
	}
	r.clock.Advance(time.Duration(start-1) * time.Millisecond)
	if n, err := runner.Sweep(t.Context()); err != nil || n != 0 || ownerNotices(r, entry.ID) != 0 {
		t.Fatalf("before the work point: %d points, %v, %d owner notices; want none", n, err, ownerNotices(r, entry.ID))
	}
	r.clock.Advance(time.Millisecond)
	if n, err := runner.Sweep(t.Context()); err != nil || n != 1 {
		t.Fatalf("the work point delivered = %d, %v; want 1, nil", n, err)
	}
	if told := ownerNotices(r, entry.ID); told != 1 {
		t.Fatalf("at the work point the architect was told %d times of %+v; want once", told, entry.ID)
	}
}

func TestARoundTheReviewerAnswersInTimeClosesAndTellsNoOne(t *testing.T) {
	t.Parallel()
	r, completion := reviewingRig(t, nil)
	runner := r.daemon()
	const first = "handoff:LEGION-208:7:7:7:reviewer:reviewing:default:0:1:c3:pass"
	applyReviewCompletion(r, first, completion(first))
	entry := roundEntry(t, r)
	r.clock.Advance(time.Minute)
	r.seedEntry(claim.RoleReviewer, record.RunEntry{Entry: 2, Task: "review again", Given: "review again"})
	const second = "handoff:LEGION-208:7:7:7:reviewer:reviewing:default:0:2:c3:pass"
	report := completion(second)
	report.Entry = 2
	applyReviewCompletion(r, second, report)
	next := roundEntry(t, r)
	if next.ID == entry.ID || next.ID.Episode <= entry.ID.Episode {
		t.Fatalf("after the reviewer's next report the table holds %+v; want %+v closed and a later round open", next, entry.ID)
	}
	for _, e := range r.projectState().Table.Entries {
		if e.ID == entry.ID {
			t.Fatalf("the reviewer's next report left the round obligation %+v open", entry.ID)
		}
	}
	r.clock.Advance(time.Duration(composed.DefaultLimits().WorkStart) * time.Millisecond)
	if _, err := runner.Sweep(t.Context()); err != nil {
		t.Fatal(err)
	}
	if told := ownerNotices(r, entry.ID); told != 0 {
		t.Fatalf("the answered round's work point told the architect %d times; want none", told)
	}
	if told := ownerNotices(r, next.ID); told != 1 {
		t.Fatalf("the replacement round's work point told the architect %d times; want once", told)
	}
}

func TestAnApprovingCompletionWaitsForItsOwnPullRequestAtASharedHead(t *testing.T) {
	t.Parallel()
	const repo, head = "sjawhar/legion", "c3"
	r, completion := reviewingRig(t, &record.PullRequest{
		State: record.PullRequestOpen, Number: 42, Base: "main", HeadSHA: head,
	})
	key := "review-42"
	applyReviewCompletion(r, key, completion(key))

	records := record.NewStore()
	check := func(pr int, wantPhase phase.Phase) {
		t.Helper()
		r.write(func(ctx context.Context, tx pgx.Tx) error {
			issue, err := records.Issue(ctx, tx, issueKey)
			if err != nil {
				return err
			}
			if issue == nil || issue.Phase != wantPhase {
				return fmt.Errorf("read of #%d left issue %+v, want %s", pr, issue, wantPhase)
			}
			return nil
		})
	}
	check(42, phase.Reviewing)
	r.seedPullRequest(record.PullRequest{State: record.PullRequestOpen, Number: 41, Base: "main", HeadSHA: head,
		Approval: &record.Approval{Yes: true, Head: head}})
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		plan, err := records.Plan(ctx, tx, issueKey, 7)
		if err != nil {
			return err
		}
		task, found := plan.TaskOf("default")
		if !found {
			return fmt.Errorf("the review's task is not recorded")
		}
		ranked, err := records.PullRequestRowOfTask(ctx, tx, task.ID)
		if err != nil {
			return err
		}
		run, found, err := records.LatestRun(ctx, tx, issueKey, task.Place.StepPlace(task.Task))
		if err != nil {
			return err
		}
		if ranked == nil || ranked.Number != 41 || !found || !run.PullRequest.Names(repo, 42) {
			return fmt.Errorf("preferred PR %+v, reviewer run %+v; want preference #41 and the recorded review still of #42", ranked, run)
		}
		return nil
	})
	for _, tc := range []struct {
		number int
		want   phase.Phase
	}{{41, phase.Reviewing}, {42, phase.Accepting}} {
		r.clock.Advance(time.Second)
		applyRoundLoadFact(r, fmt.Sprintf("merge-state-%d", tc.number), intake.PullRequestMergeability{
			Repo: repo, Number: tc.number, HeadSHA: head, Base: "main", Mergeable: record.MergeabilityMergeable,
			MergeState: record.MergeStateClean, ReadAt: r.clock.Now(),
		})
		check(tc.number, tc.want)
	}
}

func TestReviewApprovalBindsThePullRequestItsRunRead(t *testing.T) {
	t.Parallel()
	for _, anotherPull := range []bool{false, true} {
		name := "the reviewed pull request is still preferred"
		if anotherPull {
			name = "another pull request now ranks first"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r, completion := reviewingRig(t, &record.PullRequest{State: record.PullRequestOpen, Number: 42, Base: "main", HeadSHA: "c3",
				Mergeability: record.MergeabilityMergeable, MergeState: record.MergeStateClean})
			records := record.NewStore()
			var task record.PlanTask
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				plan, err := records.Plan(ctx, tx, issueKey, 7)
				if err != nil {
					return err
				}
				var ok bool
				task, ok = plan.TaskOf("default")
				if !ok {
					return fmt.Errorf("the plan has no default task")
				}
				if !anotherPull {
					return nil
				}
				// The store retargets open runs when a pull request outranks the one they name.
				// End this entry without recording a review so a later write cannot retarget it.
				run, found, err := records.LatestRun(ctx, tx, issueKey, task.Place.StepPlace(task.Task))
				if err != nil {
					return err
				}
				if !found || run.Role != claim.RoleReviewer || run.Entry.Entry != 1 ||
					run.PullRequest == nil || run.PullRequest.Number != 42 {
					return fmt.Errorf("latest run = %+v (found %t), want reviewer entry 1 bound to #42", run, found)
				}
				if _, ended, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
					return err
				} else if !ended {
					return fmt.Errorf("reviewer entry 1 was not open before recording competing pull request #41")
				}
				return nil
			})
			wantRanked := 42
			if anotherPull {
				r.seedPullRequest(record.PullRequest{State: record.PullRequestOpen, Number: 41, Base: "main", HeadSHA: "other"})
				wantRanked = 41
			}
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				ranked, err := records.PullRequestRowOfTask(ctx, tx, task.ID)
				if err != nil {
					return err
				}
				runPull, ran, err := records.PullRequestRowOfLatestRun(ctx, tx, task.ID, task.Place)
				if err != nil {
					return err
				}
				if ranked == nil || ranked.Number != wantRanked || !ran || runPull == nil || runPull.Number != 42 {
					return fmt.Errorf("preferred pull = %+v, run pull = %+v (run found %v); want #%d and #42", ranked, runPull, ran, wantRanked)
				}
				return nil
			})
			r.clock.Advance(time.Second)
			flow := engine.New(records, engine.Config{Project: rigProject, Clock: r.clock.Now}, slog.New(slog.DiscardHandler), workflowtest.Core)
			result, err := intake.ApplyFact(t.Context(), r.facts, "github", "person-approves-42", intake.PullRequestReview{
				Repo: "sjawhar/legion", Number: 42, ID: 11, State: "approved", CommitID: "c3", HeadSHA: "c3",
				Author: "maintainer", AuthorCanWrite: true, SubmittedAt: r.clock.Now(),
			}, flow)
			if err != nil || result.Refusal != nil || result.Duplicate || result.Unspent {
				t.Fatalf("apply GitHub approval of PR #42: result %+v, error %v", result, err)
			}
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				issue, err := records.Issue(ctx, tx, issueKey)
				if err != nil {
					return err
				}
				if issue == nil || issue.Phase != phase.Reviewing || issue.LiveSlotBinding() != nil {
					return fmt.Errorf("GitHub approval alone changed the phase or bound a slot: %+v", issue)
				}
				pull, err := records.PullRequestRowByNumber(ctx, tx, "sjawhar/legion", 42)
				if err != nil {
					return err
				}
				if pull == nil || pull.Approval != nil && pull.Approval.Yes {
					return fmt.Errorf("GitHub approval alone left PR #42 as %+v, want it recorded but unapproved", pull)
				}
				return nil
			})
			const key = "handoff:LEGION-208:7:7:7:reviewer:reviewing:default:0:1:c3:pass"
			applyReviewCompletion(r, key, completion(key))
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				issue, err := records.Issue(ctx, tx, issueKey)
				if err != nil {
					return err
				}
				if issue == nil || issue.Phase != phase.Accepting {
					return fmt.Errorf("the approving completion of PR #42 did not move the issue to accepting: %+v", issue)
				}
				bound := issue.LiveSlotBinding()
				if bound == nil || bound.Task != "default" || bound.PullRequest != 42 || bound.Head != "c3" || bound.ReviewEntry != 1 {
					return fmt.Errorf("approval bound the slot to %+v, want task default, PR #42 at c3, entry 1", bound)
				}
				pull, err := records.PullRequestRowByNumber(ctx, tx, "sjawhar/legion", 42)
				if err != nil {
					return err
				}
				if pull == nil || pull.Approval == nil || !pull.Approval.Yes || pull.Approval.Head != "c3" {
					return fmt.Errorf("PR #42 = %+v, want recorded approval at c3", pull)
				}
				if anotherPull {
					preferred, err := records.PullRequestRowByNumber(ctx, tx, "sjawhar/legion", 41)
					if err != nil {
						return err
					}
					if preferred == nil || preferred.Approval != nil && preferred.Approval.Yes {
						return fmt.Errorf("the issue's preferred PR #41 = %+v, want it still unapproved", preferred)
					}
				}
				return nil
			})
		})
	}
}

// An effect with no rule is carried, and the carry fails with an error naming the kind.
func TestAnEffectKindWithNoRuleFailsItsCarry(t *testing.T) {
	t.Parallel()
	unlisted := workflow.Effect{ID: 9, Kind: "unlisted"}
	if view := (workflowcore.Core{}).Effect(unlisted); !view.Carry || view.Keep {
		t.Fatalf("the runner's view of an unlisted kind is %+v; want it carried and not kept, so its carry refuses it", view)
	}
	err := (workflowcore.Core{}).Carry(t.Context(), nil, "LEG-7", 0, unlisted)
	if err == nil || !strings.Contains(err.Error(), `"unlisted"`) {
		t.Fatalf("carrying an unlisted kind answered %v; want a refusal that names the kind", err)
	}
}
