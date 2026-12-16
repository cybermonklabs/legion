package leancopy_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
)

// r9WorkflowInputs are the inputs of R9's list that the workflow core takes, each as the generator's
// fixed seeds must reach it (INFRA-6532 spec R9 and R10: "A generator makes sequences that reach
// every input of R9"): Dispatch issue events and statuses, late (a lifecycle fact of a generation
// that ended, the withdrawals backlog and project pause, a wait withdrawn because a plan change left
// its agent unwanted or its task gone), GitHub merges late or never (a merged pull request, one
// merged into another issue's base, one that comes after its task left implementing), a restart
// (pod loss) while the core owes a task or holds a wait, and reports and results late or repeated (a
// delivery of a task already delivered, a work point after its obligation closed). The hand cases
// of TestAgentWaitAgreesWithLean compare the withdrawals no_longer_wanted and task_withdrawn once
// each; no generated sequence, and so no fuzz input, reaches them.
var r9WorkflowInputs = []string{
	"agent waits withdrawn by backlog withdraws a wait",
	"agent waits withdrawn by project pause withdraws a wait",
	"agent waits withdrawn by run end withdraws a wait",
	"agent waits withdrawn of an ended generation changes nothing",
	"agent available of an ended generation changes nothing",
	"settle withdraws an owed task as run end",
	"moot backlog", "moot run_end", "moot no_longer_wanted", "moot task_withdrawn",
	"pull request event of a merged pull request",
	"pull request event merged into another issue's base",
	"pull request event after its task left implementing",
	"restart while a task is owed",
	"restart while an agent wait is held",
	"delivered of a task already delivered",
	"work point after its obligation closed",
}

// r9Reach marks the inputs of r9WorkflowInputs that e, applied to before, is; closed holds the owed
// effects closed earlier in the run.
func r9Reach(seen map[string]bool, closed map[core.EffectID]bool, before workflow.State, e workflow.Event,
	effects []workflow.Effect) {
	moots := func(kind string, by core.Withdrawal) bool {
		return slices.ContainsFunc(effects, func(f workflow.Effect) bool {
			return f.Kind == workflow.EffectMoot && f.Moot.By == by && (kind == "" || f.Moot.Kind == kind)
		})
	}
	for _, f := range effects {
		if f.Kind == workflow.EffectMoot {
			seen["moot "+string(f.Moot.By)] = true
		}
	}
	waiting := slices.ContainsFunc(before.AgentWaiters, func(w workflow.AgentWaiter) bool { return w.Episode != 0 })
	switch e.Kind {
	case workflow.EventAgentWaitsWithdrawn:
		switch {
		case e.AgentWithdrawal == core.Backlog && moots("start", core.Backlog):
			seen["agent waits withdrawn by backlog withdraws a wait"] = true
		case e.AgentWithdrawal == core.ProjectPause && moots("start", core.ProjectPause):
			seen["agent waits withdrawn by project pause withdraws a wait"] = true
		case e.AgentWithdrawal == core.RunEnd && moots("start", core.RunEnd):
			seen["agent waits withdrawn by run end withdraws a wait"] = true
		}
		if waiting && e.AgentGeneration < before.Generation && len(effects) == 0 {
			seen["agent waits withdrawn of an ended generation changes nothing"] = true
		}
	case workflow.EventAgentAvailable:
		if waiting && e.AgentGeneration < before.Generation && len(effects) == 0 {
			seen["agent available of an ended generation changes nothing"] = true
		}
	case workflow.EventSettle, workflow.EventSettleStart:
		if moots(workflow.ObligationStep, core.RunEnd) {
			seen["settle withdraws an owed task as run end"] = true
		}
	case workflow.EventPullRequest:
		p := e.PullRequest
		if ownPullRequest(before, p.PullRequest) && p.PullRequest.State == workflow.PullRequestMerged {
			seen["pull request event of a merged pull request"] = true
			if p.PullRequest.MergedIntoIssueBase {
				seen["pull request event merged into another issue's base"] = true
			}
		}
		if i := slices.IndexFunc(before.Tasks, func(t workflow.Task) bool { return t.ID == p.Task }); ownPullRequest(before, p.PullRequest) && i >= 0 {
			t := before.Tasks[i]
			if t.At >= 1 && t.At <= int64(len(t.Line)) && t.Line[t.At-1].Phase != workflow.Implementing &&
				slices.ContainsFunc(before.Rows, func(r workflow.Row) bool {
					return r.Task == t.ID && r.Role == workflow.Implementer && r.Commit != ""
				}) {
				seen["pull request event after its task left implementing"] = true
			}
		}
	case workflow.EventRestart:
		if len(before.Owed) > 0 {
			seen["restart while a task is owed"] = true
		}
		if waiting {
			seen["restart while an agent wait is held"] = true
		}
	case workflow.EventDelivered:
		if closed[e.Effect] {
			seen["delivered of a task already delivered"] = true
		}
	case workflow.EventWorkPoint:
		if e.Point.Kind == workflow.ObligationStep && closed[core.EffectID(e.Point.Episode)] {
			seen["work point after its obligation closed"] = true
		}
	}
	for _, f := range effects {
		if f.Kind == workflow.EffectClose && f.Close.Kind == workflow.ObligationStep {
			closed[core.EffectID(f.Close.Episode)] = true
		}
	}
}

// The fixed seeds and the fixed cases that TestStepAgreesWithLean compares reach each input of R9 the
// workflow core takes; an input none of them reaches is one the comparison never compares the copy
// on.
func TestFixedSeedsReachEveryR9Input(t *testing.T) {
	t.Parallel()
	seen := map[string]bool{}
	walk := func(start workflow.State, events []workflow.Event) {
		closed := map[core.EffectID]bool{}
		s := start
		for _, e := range events {
			next, effects := workflow.Step(s, e)
			r9Reach(seen, closed, s, e, effects)
			s = next
		}
	}
	for seed := stepSeedBase; seed < stepSeedBase+stepSeedCount; seed++ {
		for _, run := range seedRuns(seed) {
			walk(run.start, run.events)
		}
	}
	for _, c := range stepCases() {
		walk(c.start, c.events)
	}
	var missed []string
	for _, input := range r9WorkflowInputs {
		if !seen[input] {
			missed = append(missed, input)
		}
	}
	if len(missed) > 0 {
		t.Errorf("no fixed seed or case reaches these inputs of R9: %q", missed)
	}
}
