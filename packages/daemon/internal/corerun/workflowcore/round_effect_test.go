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

// roundRig is the issue at its review, the reviewer given entry 1, its pull request open at c3, and
// the reviewer's completion under key at c3 with no decision: the round it leaves answers nothing.
func roundRig(t *testing.T) (*rig, func(key string) workflow.Report) {
	t.Helper()
	r := newRig(t, phase.Reviewing, nil)
	r.seedEntry(claim.RoleReviewer, record.RunEntry{Entry: 1, Task: "review", Given: "review"})
	r.seedPullRequest(record.PullRequest{State: record.PullRequestOpen, HeadSHA: "c3"})
	reviewer := runOf(t, r.load(workflow.Event{}), string(claim.RoleReviewer))
	return r, func(key string) workflow.Report {
		return workflow.Report{Key: key, Claim: reviewer.Claim, Role: string(claim.RoleReviewer), Task: "default", Generation: 7,
			Serving: 7, Entry: 1, Commit: "c3", Body: `{"head":"c3"}`, Record: "rec-" + key,
			Version: 1, Session: "ses-reviewer"}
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

// The reviewer gone: a round that answers nothing opens its obligation at the completion, owed by the
// issue's architect with the start limit (R7's "s + 1 minute, the start limit"), and at its work point,
// the completion plus that limit, the runner delivers the point and the architect is told; a moment
// before it nobody is.
func TestARoundThatAnswersNothingTellsItsOwnerAtTheStartLimit(t *testing.T) {
	t.Parallel()
	r, report := roundRig(t)
	runner := r.daemon()
	completed := report("handoff:LEGION-208:7:7:7:reviewer:reviewing:default:0:1:c3:")
	got, err := runner.Apply(t.Context(), issueKey, completed.Key, workflowcore.Event(issueKey, workflow.NewReport(0, completed)))
	if err != nil {
		t.Fatal(err)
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

// The control: the reviewer reports again before the work point. The report closes the round
// obligation answered (the runner loads the task's round from the table's entry, which the core
// clears at the report), the round, answering nothing again, opens the next, and the first's work
// point tells nobody.
func TestARoundTheReviewerAnswersInTimeClosesAndTellsNoOne(t *testing.T) {
	t.Parallel()
	r, report := roundRig(t)
	runner := r.daemon()
	first := report("handoff:LEGION-208:7:7:7:reviewer:reviewing:default:0:1:c3:")
	if _, err := runner.Apply(t.Context(), issueKey, first.Key, workflowcore.Event(issueKey, workflow.NewReport(0, first))); err != nil {
		t.Fatal(err)
	}
	entry := roundEntry(t, r)
	r.clock.Advance(time.Minute)
	again := report("handoff:LEGION-208:7:7:7:reviewer:reviewing:default:0:1:c3:again")
	if _, err := runner.Apply(t.Context(), issueKey, again.Key, workflowcore.Event(issueKey, workflow.NewReport(0, again))); err != nil {
		t.Fatal(err)
	}
	if next := roundEntry(t, r); next.ID == entry.ID || next.ID.Episode <= entry.ID.Episode {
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
			r, report := roundRig(t)
			r.seedPullRequest(record.PullRequest{State: record.PullRequestOpen, Number: 42, Base: "main", HeadSHA: "c3",
				Mergeability: record.MergeabilityMergeable, MergeState: record.MergeStateClean})
			completed := report("handoff:LEGION-208:7:7:7:reviewer:reviewing:default:0:1:c3:")
			r.apply(completed.Key, workflow.NewReport(0, completed))
			records := record.NewStore()
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				// Ended runs keep their pull request when the task's preferred row changes.
				tag, err := tx.Exec(ctx, `update step_starts set run = 'ended', end_commit = 'c3'
					where issue = $1 and generation = 7 and task = 'default' and role = 'reviewer' and pr_number = 42`, issueKey)
				if err != nil {
					return err
				}
				if tag.RowsAffected() != 1 {
					return fmt.Errorf("ended %d review runs naming PR #42, want one", tag.RowsAffected())
				}
				return nil
			})
			wantRanked := 42
			if anotherPull {
				r.seedPullRequest(record.PullRequest{State: record.PullRequestOpen, Number: 41, Base: "main", HeadSHA: "other"})
				wantRanked = 41
			}
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				plan, err := records.Plan(ctx, tx, issueKey, 7)
				if err != nil {
					return err
				}
				task, ok := plan.TaskOf("default")
				if !ok {
					return fmt.Errorf("the plan has no default task")
				}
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
			if err != nil || result.Refusal != nil {
				t.Fatalf("apply approval of PR #42: result %+v, error %v", result, err)
			}
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				issue, err := records.Issue(ctx, tx, issueKey)
				if err != nil {
					return err
				}
				if issue == nil || issue.Phase != phase.Accepting {
					return fmt.Errorf("approval of PR #42 did not move the issue to accepting: %+v", issue)
				}
				bound := issue.LiveSlotBinding()
				if bound == nil || bound.Task != "default" || bound.PullRequest != 42 || bound.Head != "c3" || bound.ReviewEntry != 1 {
					return fmt.Errorf("approval bound the slot to %+v, want task default, PR #42 at c3, entry 1", bound)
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
