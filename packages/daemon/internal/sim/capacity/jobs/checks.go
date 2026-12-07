package jobs

import (
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/sim"
	"github.com/sjawhar/legion/daemon/internal/sim/capacity"
)

// The policies by which a check is reported (sim.CheckRecord.Policy): a job's own check run at the
// job's end; the same at the end of a job whose hold ran, the hold having decided when; and the
// early post a job's last step makes while its group is the front.
const (
	policyJobEnd    = "job_end"
	policyHoldEnd   = "hold_end"
	policyEarlyPost = "early_post"
)

// check is one required check of a group: its observed state, and the one job instance with an
// attempt that reports it, nil where it is missing.
type check struct {
	state sim.RequiredCheckState
	in    *instance
}

// mapChecks maps each required context of version to the group's job instances: the instance of
// the group's runs whose check name is exactly the context, as GitHub renders it with matrix
// values and reusable-workflow prefixes, and whose App is the context's (every job's is GitHub
// Actions'). A context no instance matches, or whose one match has no attempt, is missing until
// the deadline. A context two or more instances match is ambiguous: the group's coverage is
// incomplete, naming the context and the instances, and no instance is chosen.
func (m *Model) mapChecks(g *group, version capacity.RequiredCheckVersion) {
	for _, ctx := range version.Checks {
		c := &check{state: sim.RequiredCheckState{Context: ctx.Context, AppID: ctx.AppID, State: sim.CheckMissing, Report: -1}}
		var matched []*instance
		if ctx.AppID == 0 || ctx.AppID == actionsApp {
			for _, r := range g.runs {
				for _, in := range r.instances {
					if in.job.Name == ctx.Context {
						matched = append(matched, in)
						if !slices.Contains(c.state.Attempts, r.attempt) {
							c.state.Attempts = append(c.state.Attempts, r.attempt)
						}
						c.state.Jobs = append(c.state.Jobs, in.id)
					}
				}
			}
		}
		switch {
		case len(matched) > 1:
			c.state.Ambiguous = true
			m.clock.Incomplete(fmt.Sprintf("group %s: the required context %q matches the job instances %s, so its coverage is incomplete and no instance is chosen",
				g.job.ID, ctx.Context, strings.Join(c.state.Jobs, " and ")))
		case len(matched) == 1 && matched[0].missing == "":
			c.in, c.state.State = matched[0], sim.CheckPending
			matched[0].checks = append(matched[0].checks, c)
		}
		g.checks = append(g.checks, c)
	}
}

// states is each required check's observed state now.
func (g *group) states() []sim.RequiredCheckState {
	states := make([]sim.RequiredCheckState, 0, len(g.checks))
	for _, c := range g.checks {
		state := c.state
		state.Attempts = slices.Clone(c.state.Attempts)
		state.Jobs = slices.Clone(c.state.Jobs)
		states = append(states, state)
	}
	return states
}

// reportOwn reports an ended instance's own check run, caused by its end: to each required check of
// its group it is mapped to, and, for a run a copy's own event started, where its name is a
// required context in force now.
func (m *Model) reportOwn(in *instance) {
	policy := policyJobEnd
	if in.hold != nil && in.hold.begun {
		policy = policyHoldEnd
	}
	if g := in.run.group; g != nil {
		for _, c := range in.checks {
			m.settle(g, c, m.report(in, c.state.Context, in.outcome.Conclusion, policy, in.endPlace), in.outcome.Conclusion)
		}
		return
	}
	if m.cfg.Course == nil {
		return
	}
	version, held := m.cfg.Course.InForce(m.clock.Now())
	if !held {
		return
	}
	for _, ctx := range version.Checks {
		if ctx.Context == in.job.Name && (ctx.AppID == 0 || ctx.AppID == actionsApp) {
			m.report(in, ctx.Context, in.outcome.Conclusion, policy, in.endPlace)
		}
	}
}

// earlyPost makes a failing job's early post, the failing check its last step posts, where its
// group is the front of its queue at the post, caused by the record at cause (its start): it
// concludes each required check of that context the group has not concluded yet. Behind the front
// the step posts nothing.
func (m *Model) earlyPost(in *instance, cause int) {
	g := in.run.group
	if in.state != stateRunning || g == nil || !g.front || g.ended {
		return
	}
	post := in.job.EarlyPost
	report := m.report(in, post.Context, "failure", policyEarlyPost, cause)
	m.scheduleCheckPostRequests(in, report)
	for _, c := range g.checks {
		if c.state.Context == post.Context && (c.state.AppID == 0 || c.state.AppID == actionsApp) {
			m.settle(g, c, report, "failure")
		}
	}
}

// report records a check report of the instance's now, caused by the record at cause, to its
// group at that group's head, and answers its place among the run's records.
func (m *Model) report(in *instance, context, conclusion, policy string, cause int) int {
	record := &sim.CheckRecord{Context: context, AppID: actionsApp, Attempt: in.run.attempt, Instance: in.id, Source: in.work.Source,
		State: "completed", Conclusion: conclusion, Policy: policy}
	if in.run.group != nil {
		record.Group = in.run.group.job.ID
		record.Head = sim.GroupHead(record.Group)
	}
	return m.clock.Emit(sim.CapacityEvent{Kind: sim.EventCheckReported, Repo: in.run.repo, Copy: in.run.copy, Cause: new(cause), Check: record})
}

// settle concludes a required check at the report placed at report, where it has no conclusion
// yet, and resolves the group where that decides it. A later report of a concluded check, or of a
// check of a resolved group, changes nothing.
func (m *Model) settle(g *group, c *check, report int, conclusion string) {
	if c.state.State != sim.CheckConcluded {
		c.state.State, c.state.Conclusion, c.state.ConcludedAt, c.state.Report = sim.CheckConcluded, conclusion, m.clock.Now(), report
	}
	m.evaluate(g, report)
}

// evaluate resolves a group its required checks decide: failed at the first that concluded
// failing (failed, cancelled or any conclusion but success, skipped or neutral), passed once every
// one concluded passing, a skipped one counting as passing. A group whose course is unknown, or one
// already resolved or ended, takes no decision.
func (m *Model) evaluate(g *group, report int) {
	if !g.known || g.resolved || g.ended {
		return
	}
	all := true
	for _, c := range g.checks {
		if c.state.State != sim.CheckConcluded {
			all = false
			continue
		}
		if failing(c.state.Conclusion) {
			m.resolve(g, false, false, report)
			return
		}
	}
	if all {
		m.resolve(g, true, false, report)
	}
}

// resolve gives the group's one resolution through the run's clock, with each required check's
// observed state now, caused by the check report placed at report, or, for -1, by the group's
// creation, which a resolution at the creation and one at the check deadline it set both rest on.
func (m *Model) resolve(g *group, passed, timedOut bool, report int) {
	g.resolved = true
	cause := report
	if report < 0 {
		cause = g.job.Event
	}
	m.clock.Resolve(g.job.ID, sim.GroupResolution{Passed: passed, TimedOut: timedOut, Checks: g.states(), ResolvingEvent: report, Cause: new(cause)})
}
