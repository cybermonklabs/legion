package daemon_test

import (
	"fmt"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
)

// The round obligation through the composed step (LEGION 2026-12-19 07:21:25Z; INFRA-6532 spec R7's row "A
// reviewer's completion leaves a review round that answers nothing", the copy's Cores/Daemon/WorkflowRound.lean). Task
// a stands at its review (implement, review, merge), its own pull request open at h2, GitHub's merge state of it clean.
// The reviewer's completion at 200 with no decision answers nothing: the core asks the round effect, and the route
// opens the entry (kind round, subject LEG-7/a/reviewer/round, episode the effect's id, owed by the issue's owner,
// with the start limit, R7's "s + 1 minute, the start limit"). The reviewer's next report closes it answered; an
// approval at the head ends it by the core's round moot.

const wfRoundSubject = wfIssue + "/a/" + workflow.Reviewer + "/round"

func wfRoundPull(mergeState string) workflow.PullRequest {
	return workflow.PullRequest{State: workflow.PullRequestOpen, Head: "h2", Repo: "acme/app", Number: 7, MergeState: mergeState}
}

// wfRoundIssue is task a at its review, holding no round, its reviewer given entry 1.
func wfRoundIssue() workflow.State {
	line := []workflow.LineStep{
		{Phase: workflow.Implementing, Role: workflow.Implementer, Claim: wfClaim(workflow.Implementer), Implements: true,
			Type: workflow.TypeImplementation},
		{Phase: workflow.Reviewing, Role: workflow.Reviewer, Claim: wfClaim(workflow.Reviewer), Type: workflow.TypeReview},
		{Phase: workflow.Merging, Role: workflow.Merger, Claim: wfClaim(workflow.Merger)},
	}
	return workflow.State{Issue: wfIssue, Tree: wfIssue, Generation: 3, Owner: wfOwner, PullRequest: wfRoundPull("clean"),
		Tasks: []workflow.Task{{ID: "a", Line: line, At: 2, State: workflow.TaskRunning}},
		Runs: []workflow.Run{
			{Task: "a", Place: 1, Role: workflow.Implementer, Claim: wfClaim(workflow.Implementer), Entry: 1, Given: true},
			{Task: "a", Place: 2, Role: workflow.Reviewer, Claim: wfClaim(workflow.Reviewer), Entry: 1, Given: true},
		}}
}

// wfReviewed is the reviewer's completion of entry 1 at h2 under key, with no decision, at at.
func wfReviewed(at core.Time, key string) daemon.WorkflowEvent {
	return daemon.WorkflowCoreEvent(wfIssue, workflow.NewReport(at, workflow.Report{Key: key, Claim: wfClaim(workflow.Reviewer),
		Role: workflow.Reviewer, Task: "a", Generation: 3, Serving: 3, Entry: 1, Commit: "h2", Body: "{}",
		Write: workflow.WriteWritten, Record: "rec-" + key, Version: 1, Session: "s"}))
}

// wfApproved is the review App's approval of h2 for the reviewer's entry 1, at at.
func wfApproved(at core.Time) daemon.WorkflowEvent {
	return daemon.WorkflowCoreEvent(wfIssue, workflow.NewPullRequest(at, workflow.PullRequestEvent{Task: "a",
		PullRequest: wfRoundPull(""), Cause: workflow.CauseReview,
		Review: workflow.Review{Repo: "acme/app", Number: 7, ID: 11, State: workflow.DecisionApproved, Head: "h2", ByApp: true,
			Claim: wfClaim(workflow.Reviewer), Entry: 1, Submitted: 100}}))
}

// wfRoundOpened runs the reviewer's completion at 200 and answers the state after it and the round's key: the
// entry the route opened on the core's round effect, or an error where the core asked no round or the route opened
// no entry of it.
func wfRoundOpened(l daemon.Limits, step wfStepFunc) (daemon.WorkflowState, daemon.ID, error) {
	start := daemon.WorkflowState{Issues: []workflow.State{wfRoundIssue()}}
	_, answer := workflow.Step(start.Issues[0], workflow.NewReport(200, wfReviewed(200, "reviewer-1").Workflow.Report))
	at := slices.IndexFunc(answer, func(f workflow.Effect) bool { return f.Kind == workflow.EffectRound })
	if at < 0 {
		return start, daemon.ID{}, fmt.Errorf("the case does not stand: the core asked no round at the completion, %+v", answer)
	}
	ref := daemon.ID{Kind: "round", Subject: wfRoundSubject, Episode: int64(answer[at].ID)}
	s, out := step(l, start, wfReviewed(200, "reviewer-1"))
	entry, held := wfFind(s.Table, ref)
	if !held || entry.Owner != wfOwner || entry.Created != 200 || entry.WorkPoint != 200+l.WorkStart ||
		s.Issues[0].Tasks[0].Round != ref.Episode {
		return s, ref, fmt.Errorf("the completion opened no round entry %+v owed by %s with the start limit: entry %+v (held %v), round %d, effects %v",
			ref, wfOwner, entry, held, s.Issues[0].Tasks[0].Round, wfKinds(out))
	}
	if slices.ContainsFunc(out, func(f daemon.WorkflowEffect) bool {
		return f.Part == daemon.PartWorkflow && f.Workflow.Kind == workflow.EffectRound
	}) {
		return s, ref, fmt.Errorf("the route passed the round effect on: %v", wfKinds(out))
	}
	return s, ref, nil
}

// wfToldAt applies the work point of ref at at and answers whether the step told the issue's owner of ref.
func wfToldAt(l daemon.Limits, step wfStepFunc, s daemon.WorkflowState, ref daemon.ID, at core.Time) (daemon.WorkflowState, bool) {
	s, out := step(l, s, daemon.WorkflowTableEvent(daemon.PointEvent(at, ref, daemon.PointWork)))
	return s, slices.ContainsFunc(out, func(f daemon.WorkflowEffect) bool {
		return f.Part == daemon.PartTable && f.Table.Kind == daemon.OwnerNotice && f.Table.Ref == ref && f.Table.To == wfOwner
	})
}

// wfRoundGone: the reviewer gone, nothing answers the round, and at its work point, the completion plus the start
// limit, the issue's owner is told.
func wfRoundGone(step wfStepFunc) error {
	l := daemon.DefaultLimits()
	s, ref, err := wfRoundOpened(l, step)
	if err != nil {
		return err
	}
	s, told := wfToldAt(l, step, s, ref, 200+l.WorkStart)
	if entry, held := wfFind(s.Table, ref); !told || !held || !entry.OwnerTold {
		return fmt.Errorf("at the round's work point the owner was told %v; entry %+v (held %v)", told, entry, held)
	}
	return nil
}

// wfRoundAnswered: the reviewer reports again at 300, before the work point. The route closes the entry answered
// and opens the next round's; at the first entry's work point nobody is told.
func wfRoundAnswered(step wfStepFunc) error {
	l := daemon.DefaultLimits()
	s, ref, err := wfRoundOpened(l, step)
	if err != nil {
		return err
	}
	s, out := step(l, s, wfReviewed(300, "reviewer-2"))
	if _, held := wfFind(s.Table, ref); held {
		return fmt.Errorf("the reviewer's next report left the round entry %+v open: effects %v", ref, wfKinds(out))
	}
	next := s.Issues[0].Tasks[0].Round
	if _, held := wfFind(s.Table, daemon.ID{Kind: "round", Subject: wfRoundSubject, Episode: next}); next == 0 || !held {
		return fmt.Errorf("the next round (episode %d) holds no entry: effects %v", next, wfKinds(out))
	}
	if _, told := wfToldAt(l, step, s, ref, 200+l.WorkStart); told {
		return fmt.Errorf("the answered round's work point told the owner")
	}
	return nil
}

// wfRoundApproved: an approval of the head at 300 ends the round; the core moots its episode and the route ends the
// entry by that moot; at its work point nobody is told.
func wfRoundApproved(step wfStepFunc) error {
	l := daemon.DefaultLimits()
	s, ref, err := wfRoundOpened(l, step)
	if err != nil {
		return err
	}
	_, answer := workflow.Step(s.Issues[0], wfApproved(300).Workflow)
	if !slices.ContainsFunc(answer, func(f workflow.Effect) bool {
		return f.Kind == workflow.EffectMoot && f.Moot.Kind == "round" && f.Moot.Subject == ref.Subject && f.Moot.Episode == ref.Episode
	}) {
		return fmt.Errorf("the case does not stand: the core mooted no round at the approval, %+v", answer)
	}
	s, out := step(l, s, wfApproved(300))
	if _, held := wfFind(s.Table, ref); held {
		return fmt.Errorf("the approval left the round entry %+v open: effects %v", ref, wfKinds(out))
	}
	if slices.ContainsFunc(out, func(f daemon.WorkflowEffect) bool {
		return f.Part == daemon.PartWorkflow && f.Workflow.Kind == workflow.EffectMoot
	}) {
		return fmt.Errorf("the route passed the round's moot on: %v", wfKinds(out))
	}
	if _, told := wfToldAt(l, step, s, ref, 200+l.WorkStart); told {
		return fmt.Errorf("the mooted round's work point told the owner")
	}
	return nil
}

func TestWorkflowRoundObligation(t *testing.T) {
	t.Parallel()
	for name, run := range map[string]func(wfStepFunc) error{
		"the reviewer gone, the owner is told at the work point": wfRoundGone,
		"the reviewer's next report closes it, nobody told":      wfRoundAnswered,
		"an approval at the head moots it, nobody told":          wfRoundApproved,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if err := run(daemon.StepWorkflow); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// wfRoundDropped is the route before this step: the round effect and the round moot pass on, and no report closes
// a round.
func wfRoundDropped(l daemon.Limits, s daemon.WorkflowState, e daemon.WorkflowEvent) (daemon.WorkflowState, []daemon.WorkflowEffect) {
	if e.Part != daemon.PartWorkflow {
		return daemon.StepWorkflow(l, s, e)
	}
	before := s.Table
	next, answer := workflow.Step(s.Issues[0], e.Workflow)
	var out []daemon.WorkflowEffect
	for _, f := range answer {
		switch {
		case f.Kind == workflow.EffectOpen:
			before, _ = daemon.StepTable(l, before, daemon.OpenEvent(e.Workflow.At, f.Open))
		case f.Kind == workflow.EffectClose:
			before, _ = daemon.StepTable(l, before, daemon.CloseEvent(e.Workflow.At, f.Close))
		case f.Kind == workflow.EffectMoot && f.Moot.Kind != "round":
			before, _ = daemon.StepTable(l, before, daemon.MootEvent(e.Workflow.At, f.Moot))
		default:
			out = append(out, daemon.WorkflowEffect{Part: daemon.PartWorkflow, Issue: e.Issue, Workflow: f})
		}
	}
	return daemon.WorkflowState{Table: before, Issues: []workflow.State{next}}, out
}

// The fault the route had: a round that answers nothing, the reviewer gone, makes no entry and tells nobody. Each
// case fails under it, and passes under the route.
func TestWorkflowRoundObligationFaultControls(t *testing.T) {
	t.Parallel()
	for name, run := range map[string]func(wfStepFunc) error{
		"gone": wfRoundGone, "answered": wfRoundAnswered, "approved": wfRoundApproved,
	} {
		if err := run(wfRoundDropped); err == nil {
			t.Errorf("%s: the dropped round passed; the case cannot see the fault", name)
		}
	}
}
