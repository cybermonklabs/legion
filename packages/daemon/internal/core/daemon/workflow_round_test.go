package daemon_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
)

// The workflow core opens an obligation when a completed review leaves the round unanswered.
// The next report closes it as answered; a decision at the head can instead moot it.

const wfRoundSubject = wfIssue + "/a/" + workflow.Reviewer + "/round"

func wfRoundPull() workflow.PullRequest {
	return workflow.PullRequest{State: workflow.PullRequestOpen, Head: "h2", Repo: "acme/app", Number: 7, Task: "a", MergeState: workflow.MergeStateClean}
}

// wfRoundIssue is task a at its review, holding no round, its reviewer given entry 1.
func wfRoundIssue() workflow.State {
	line := []workflow.LineStep{
		{Phase: workflow.Implementing, Role: workflow.Implementer, Claim: wfClaim(workflow.Implementer), Implements: true,
			Type: workflow.TypeImplementation},
		{Phase: workflow.Reviewing, Role: workflow.Reviewer, Claim: wfClaim(workflow.Reviewer), Type: workflow.TypeReview},
		{Phase: workflow.Merging, Role: workflow.Merger, Claim: wfClaim(workflow.Merger)},
	}
	return workflow.State{Issue: wfIssue, Tree: wfIssue, Generation: 3, Owner: wfOwner,
		Tasks: []workflow.Task{{ID: "a", Line: line, At: 2, State: workflow.TaskRunning}},
		Runs: []workflow.Run{
			{Task: "a", Place: 1, Role: workflow.Implementer, Claim: wfClaim(workflow.Implementer), Entry: 1, Given: true},
			{Task: "a", Place: 2, Role: workflow.Reviewer, Claim: wfClaim(workflow.Reviewer), Entry: 1, Given: true},
		}}
}

func wfReviewed(at core.Time, key string, entry int64) daemon.WorkflowEvent {
	return daemon.WorkflowCoreEvent(wfIssue, workflow.NewReport(at, workflow.Report{Key: key, Claim: wfClaim(workflow.Reviewer),
		Role: workflow.Reviewer, Task: "a", Generation: 3, Serving: 3, Entry: entry, Commit: "h2", Verdict: workflow.VerdictPass,
		Body: `{"head":"h2"}`, Record: "rec-" + key, Version: 1, Session: "s"}))
}

// wfRoundOpened completes the review and verifies that its requested episode reached the table.
func wfRoundOpened(l daemon.Limits, step wfStepFunc) (daemon.WorkflowState, daemon.ID, error) {
	start := daemon.WorkflowState{Issues: []workflow.State{wfRoundIssue()}}
	event := wfReviewed(200, "reviewer-1", 1)
	_, answer := workflow.Step(start.Issues[0], event.Workflow)
	at := slices.IndexFunc(answer, func(f workflow.Effect) bool {
		return f.Kind == workflow.EffectOpen && f.Open.Kind == "round"
	})
	if at < 0 {
		return start, daemon.ID{}, fmt.Errorf("the case does not stand: the core asked no round at the completion, %+v", answer)
	}
	ref := daemon.ID{Kind: "round", Subject: wfRoundSubject, Episode: int64(answer[at].ID)}
	s, out := step(l, start, event)
	entry, held := wfFind(s.Table, ref)
	if !held || entry.Owner != wfOwner || entry.Created != 200 || entry.WorkPoint != 200+l.WorkStart ||
		s.Issues[0].Tasks[0].Round != ref.Episode {
		return s, ref, fmt.Errorf("the completion opened no round entry %+v owed by %s with the start limit: entry %+v (held %v), round %d, effects %v",
			ref, wfOwner, entry, held, s.Issues[0].Tasks[0].Round, wfKinds(out))
	}
	if slices.ContainsFunc(out, func(f daemon.WorkflowEffect) bool {
		return f.Part == daemon.PartWorkflow && f.Workflow.Kind == workflow.EffectOpen && f.Workflow.Open.Kind == "round"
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

// The next report opens a new round and closes the old episode before its work point can tell anyone.
func wfRoundAnswered(step wfStepFunc) error {
	l := daemon.DefaultLimits()
	s, ref, err := wfRoundOpened(l, step)
	if err != nil {
		return err
	}
	s.Issues[0].Runs[1].Entry = 2
	s, out := step(l, s, wfReviewed(300, "reviewer-2", 2))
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

func wfRoundOutageAnswered(step wfStepFunc) error {
	l := daemon.DefaultLimits()
	s, ref, err := wfRoundOpened(l, step)
	if err != nil {
		return err
	}
	entry, _ := wfFind(s.Table, ref)
	s, _ = step(l, s, daemon.WorkflowTableEvent(daemon.PointEvent(entry.OutagePoint, ref, daemon.PointOutage)))
	item := s.Table.Outage
	if item == 0 {
		return fmt.Errorf("the first episode did not join an outage item")
	}

	s.Issues[0].Runs[1].Entry = 2
	s, out := step(l, s, wfReviewed(entry.OutagePoint+1, "reviewer-2", 2))
	next := daemon.ID{Kind: "round", Subject: ref.Subject, Episode: s.Issues[0].Tasks[0].Round}
	var got []daemon.TableEffectKind
	for _, f := range out {
		if f.Part == daemon.PartTable && (f.Table.Ref == next || f.Table.Kind == daemon.OutageEnd && f.Table.Item == item) {
			got = append(got, f.Table.Kind)
		}
	}
	if want := []daemon.TableEffectKind{daemon.AskPoint, daemon.AskPoint, daemon.AskPoint, daemon.OutageEnd}; !slices.Equal(got, want) {
		return fmt.Errorf("the next round's points must precede ending the prior round's outage; got %v, want %v", got, want)
	}
	return nil
}

// A merge-state read can moot the round once the approving completion's head can move.
// At the episode's old work point nobody is told.
func wfRoundApproved(step wfStepFunc) error {
	l := daemon.DefaultLimits()
	s, ref, err := wfRoundOpened(l, step)
	if err != nil {
		return err
	}
	issue := &s.Issues[0]
	i := slices.IndexFunc(issue.Rows, func(row workflow.Row) bool { return row.Role == workflow.Reviewer })
	if i < 0 {
		return fmt.Errorf("the completion did not write the reviewer row")
	}
	issue.Rows[i].Verdict = workflow.VerdictPass
	issue.Rows[i].Decision = workflow.ReviewDecision{State: workflow.DecisionApproved, Head: "h2", Entry: 1}
	issue.PullRequest = wfRoundPull()
	issue.PullRequest.Approval = workflow.Approval{Yes: true, Head: "h2"}
	event := daemon.WorkflowCoreEvent(wfIssue, workflow.NewPullRequest(300, workflow.PullRequestEvent{
		Task: "a", Cause: workflow.CauseMergeState, PullRequest: issue.PullRequest,
	}))
	_, answer := workflow.Step(*issue, event.Workflow)
	if !slices.ContainsFunc(answer, func(f workflow.Effect) bool {
		return f.Kind == workflow.EffectMoot && f.Moot.Kind == "round" && f.Moot.Subject == ref.Subject && f.Moot.Episode == ref.Episode
	}) {
		return fmt.Errorf("the case does not stand: the core mooted no round at the approval, %+v", answer)
	}
	s, out := step(l, s, event)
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
		"the next round opens before the prior outage ends":      wfRoundOutageAnswered,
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

// Drop just one obligation effect so losing a close or moot cannot fail at the opening instead.
func wfRoundDropped(drop workflow.EffectKind) wfStepFunc {
	return func(l daemon.Limits, s daemon.WorkflowState, e daemon.WorkflowEvent) (daemon.WorkflowState, []daemon.WorkflowEffect) {
		if e.Part != daemon.PartWorkflow {
			return daemon.StepWorkflow(l, s, e)
		}
		next, answer := workflow.Step(s.Issues[0], e.Workflow)
		var out []daemon.WorkflowEffect
		for _, f := range answer {
			var tableEvent daemon.TableEvent
			var kind string
			switch f.Kind {
			case workflow.EffectOpen:
				tableEvent, kind = daemon.OpenEvent(e.Workflow.At, f.Open), f.Open.Kind
			case workflow.EffectClose:
				tableEvent, kind = daemon.CloseEvent(e.Workflow.At, f.Close), f.Close.Kind
			case workflow.EffectMoot:
				tableEvent, kind = daemon.MootEvent(e.Workflow.At, f.Moot), f.Moot.Kind
			default:
				out = append(out, daemon.WorkflowEffect{Part: daemon.PartWorkflow, Issue: e.Issue, Workflow: f})
				continue
			}
			if f.Kind == drop && kind == "round" {
				continue
			}
			var applied []daemon.TableEffect
			s.Table, applied = daemon.StepTable(l, s.Table, tableEvent)
			for _, effect := range applied {
				out = append(out, daemon.WorkflowEffect{Part: daemon.PartTable, Table: effect})
			}
		}
		s.Issues = []workflow.State{next}
		return s, out
	}
}

func TestWorkflowRoundObligationFaultControls(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		drop workflow.EffectKind
		run  func(wfStepFunc) error
		want string
	}{
		{workflow.EffectOpen, wfRoundGone, "opened no round entry"},
		{workflow.EffectClose, wfRoundAnswered, "next report left the round entry"},
		{workflow.EffectMoot, wfRoundApproved, "approval left the round entry"},
	} {
		if err := c.run(wfRoundDropped(c.drop)); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("dropping the round %s gave %v, want a failure containing %q", c.drop, err, c.want)
		}
	}
}
