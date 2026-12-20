package workflowcore_test

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	composed "github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A review round's obligation request (workflow.EffectRound, LEGION 2026-12-17 23:07Z) sends nothing
// at once: the runner neither carries it as a message nor keeps it, so an approval waiting on GitHub
// stays quiet. The composed route (core/daemon's coreEffect) turns it into the Open of its round
// obligation in the same step, so no round effect reaches the runner from the composed step at all.
func TestARoundIsNotSentAtOnce(t *testing.T) {
	t.Parallel()
	round := workflow.Effect{ID: 7, Kind: workflow.EffectRound, Message: workflow.Message{To: "LEG-7/reviewer", Role: workflow.Reviewer, Body: "b"}}
	if view := (workflowcore.Core{}).Effect(round); view.Carry || view.Keep {
		t.Errorf("the runner's view of round is %+v; want neither carried nor kept", view)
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
		if f.Kind == workflow.EffectRound {
			t.Fatalf("the round effect reached the runner: %+v", got.Effects)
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

// An effect kind the runner has no rule for is not lost: the runner's view carries it, and its
// carry refuses it with an error that names the kind, so the apply fails. The round above is the
// control: a kind the runner drops by name stays uncarried.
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
