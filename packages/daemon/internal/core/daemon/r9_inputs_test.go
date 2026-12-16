package daemon_test

import (
	"cmp"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
)

// r9RoutedInputs are the inputs of R9's list that the composed step takes through the workflow core,
// each as the routed comparison's fixed cases and seeds must reach it (INFRA-6532 spec R9 and R10):
// each event the core takes (a Dispatch issue event's settle, a session that starts or stops as the
// agent's word, a backlog move or project pause as a lifecycle fact, a pod loss as the core's
// restart, GitHub's pull request events), the closes and withdrawals those core events make reach
// the table ("close started ends its entry" is the agent's word that a start began, not the start's
// own work point), and late or repeated results and points.
var r9RoutedInputs = []string{
	"core event report", "core event delivered", "core event pull_request", "core event work_point",
	"core event restart", "core event settle", "core event settle_start", "core event agent_available",
	"core event agent_waits_withdrawn", "core event await_agent",
	"open start makes its entry", "close started ends its entry",
	"moot run_end ends its entry", "moot backlog ends its entry", "moot project_pause ends its entry",
	"moot no_longer_wanted ends its entry", "moot task_withdrawn ends its entry",
	"pull request event of a merged pull request",
	"core restart while an entry of the issue is open",
	"delivered of a task already delivered",
	"work point of a start obligation",
	"work point event after the deadline", "outage point event after the deadline",
}

func r9RoutedReach(seen map[string]bool, delivered map[core.EffectID]bool, before daemon.WorkflowState, e daemon.WorkflowEvent,
	after daemon.WorkflowState) {
	switch e.Part {
	case daemon.PartWorkflow:
		i, held := slices.BinarySearchFunc(before.Issues, e.Issue, func(s workflow.State, k string) int { return cmp.Compare(s.Issue, k) })
		if !held {
			return
		}
		seen["core event "+string(e.Workflow.Kind)] = true
		is := before.Issues[i]
		_, effects := workflow.Step(is, e.Workflow)
		for _, f := range effects {
			var id daemon.ID
			var name string
			switch f.Kind {
			case workflow.EffectOpen:
				id, name = daemon.ID{Kind: f.Open.Kind, Subject: f.Open.Subject, Episode: f.Open.Episode}, "open "+f.Open.Kind+" makes its entry"
				if _, made := wfFind(after.Table, id); made {
					seen[name] = true
				}
				continue
			case workflow.EffectClose:
				id, name = daemon.ID{Kind: f.Close.Kind, Subject: f.Close.Subject, Episode: f.Close.Episode}, "close "+string(f.Close.Outcome)+" ends its entry"
			case workflow.EffectMoot:
				id, name = daemon.ID{Kind: f.Moot.Kind, Subject: f.Moot.Subject, Episode: f.Moot.Episode}, "moot "+string(f.Moot.By)+" ends its entry"
			default:
				continue
			}
			if _, was := wfFind(before.Table, id); was {
				if _, still := wfFind(after.Table, id); !still {
					seen[name] = true
				}
			}
		}
		switch e.Workflow.Kind {
		case workflow.EventPullRequest:
			if p := e.Workflow.PullRequest.PullRequest; is.PullRequest.State != "" && p.Repo == is.PullRequest.Repo &&
				p.Number == is.PullRequest.Number && p.State == workflow.PullRequestMerged {
				seen["pull request event of a merged pull request"] = true
			}
		case workflow.EventRestart:
			for _, o := range is.Owed {
				id := daemon.ID{Kind: workflow.ObligationStep, Subject: wfSubject(is.Issue, o.Task, o.Place, o.Role, o.Entry),
					Episode: int64(o.Effect)}
				if _, open := wfFind(before.Table, id); open {
					seen["core restart while an entry of the issue is open"] = true
				}
			}
		case workflow.EventDelivered:
			if delivered[e.Workflow.Effect] {
				seen["delivered of a task already delivered"] = true
			}
			for _, f := range effects {
				if f.Kind == workflow.EffectClose && f.Close.Outcome == core.Delivered {
					delivered[e.Workflow.Effect] = true
				}
			}
		}
	case daemon.PartTable:
		if e.Table.Kind != daemon.TablePoint {
			return
		}
		entry, held := wfFind(before.Table, e.Table.Ref)
		if !held {
			return
		}
		if e.Table.Point == daemon.PointWork && !entry.WorkDue && e.Table.At >= entry.WorkPoint && entry.ID.Kind == "start" {
			seen["work point of a start obligation"] = true
		}
		if e.Table.At > entry.Deadline {
			switch e.Table.Point {
			case daemon.PointWork:
				seen["work point event after the deadline"] = true
			case daemon.PointOutage:
				seen["outage point event after the deadline"] = true
			}
		}
	}
}

// The routed comparison's fixed cases and seeds (TestWorkflowStepAgreesWithLean) reach each input
// of R9 that the composed step takes through the workflow core.
func TestFixedSeedsReachEveryRoutedR9Input(t *testing.T) {
	t.Parallel()
	seen := map[string]bool{}
	walk := func(l daemon.Limits, start daemon.WorkflowState, evs []daemon.WorkflowEvent) {
		delivered := map[core.EffectID]bool{}
		s := start
		for _, e := range evs {
			next, _ := daemon.StepWorkflow(l, s, e)
			r9RoutedReach(seen, delivered, s, e, next)
			s = next
		}
	}
	for _, run := range []func() (daemon.Limits, daemon.WorkflowState, []daemon.WorkflowEvent){
		wfFaultRun, wfRunAgainRun,
		func() (daemon.Limits, daemon.WorkflowState, []daemon.WorkflowEvent) { return wfStartPointRun(false) },
		func() (daemon.Limits, daemon.WorkflowState, []daemon.WorkflowEvent) { return wfStartPointRun(true) },
	} {
		walk(run())
	}
	for i := range uint64(wfSeedCount) {
		walk(generateWorkflow(wfSeedBase + i))
	}
	var missed []string
	for _, input := range r9RoutedInputs {
		if !seen[input] {
			missed = append(missed, input)
		}
	}
	if len(missed) > 0 {
		t.Errorf("no fixed case or seed reaches these inputs of R9: %q", missed)
	}
}

// r9TableInputs are the table's inputs of R9's list beyond everyInput: a close and a withdrawal of a
// start obligation (the kind the workflow core opens for a busy agent, R7's "an issue is ready to
// start"), each point's event exactly at its point, late past the deadline (a point that passed
// while the runner was down, R8's recovery) and repeated after its act (a retry after a refused
// commit), and a controller or outage point's event before its point.
var r9TableInputs = []string{
	"close of an open start entry", "moot of an open start entry",
	"work point event at its point", "controller point event at its point", "outage point event at its point",
	"work point event after the deadline", "controller point event after the deadline",
	"controller point event before its point", "outage point event before its point",
	"work point event repeated after its act", "controller point event repeated after its act",
	"outage point event repeated after its act",
}

func TestFixedSeedsReachEveryTableR9Input(t *testing.T) {
	t.Parallel()
	seen := map[string]bool{}
	for _, start := range starts {
		for _, seed := range comparisonSeeds {
			l, evs := sequence(seed, start)
			tab := start
			for _, e := range evs {
				id := refOf(e)
				entry, held := find(tab, id)
				switch e.Kind {
				case daemon.TableClose:
					if held && id.Kind == "start" && core.ValidOutcome(id.Kind, e.Close.Outcome) {
						seen["close of an open start entry"] = true
					}
				case daemon.TableMoot:
					if held && id.Kind == "start" && withdrawingBy(e.Moot.By) {
						seen["moot of an open start entry"] = true
					}
				case daemon.TablePoint:
					if !held {
						break
					}
					point := map[daemon.Point]core.Time{daemon.PointWork: entry.WorkPoint,
						daemon.PointController: entry.ControllerPoint, daemon.PointOutage: entry.OutagePoint}
					when, named := point[e.Point]
					if !named {
						break
					}
					name := map[daemon.Point]string{daemon.PointWork: "work", daemon.PointController: "controller",
						daemon.PointOutage: "outage"}[e.Point]
					switch {
					case e.At == when:
						seen[name+" point event at its point"] = true
					case e.At < when:
						seen[name+" point event before its point"] = true
					}
					if e.At > entry.Deadline {
						seen[name+" point event after the deadline"] = true
					}
					if e.Point == daemon.PointWork && entry.WorkDue || e.Point == daemon.PointController && entry.ControllerTold ||
						e.Point == daemon.PointOutage && entry.Outage != 0 {
						seen[name+" point event repeated after its act"] = true
					}
				}
				tab, _ = daemon.StepTable(l, tab, e)
			}
		}
	}
	var missed []string
	for _, input := range r9TableInputs {
		if !seen[input] {
			missed = append(missed, input)
		}
	}
	if len(missed) > 0 {
		t.Errorf("no fixed sequence reaches these inputs of R9: %q", missed)
	}
}
