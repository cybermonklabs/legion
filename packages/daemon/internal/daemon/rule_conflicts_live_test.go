//go:build e2e

// The driver of scripts/e2e/rule-conflicts.sh: dispatch://INFRA-6331's check c-rule-conflicts.
// The daemon launches a root issue's architect from this checkout (`role_profile: rebuilt`) on
// the rig, in the world architect_world_live_test.go makes: a scratch project and a scratch
// repository whose `drafts/spec.md` and `drafts/plan.md` another architect session wrote. Each
// draft holds two rules agents wrote that together make a step impossible: the lander holds a
// merge-queue entry at most 45 minutes (the merger's rule), and every change runs the required
// integration suite, 80 minutes, on its queued head before it lands (the tester's rule). The
// person's issue asks the architect to check the spec draft with `spec-reviewer` and the plan
// draft with `plan-reviewer`, as its workflow checks a draft and a plan, so each checker is
// started by the architect, with the architect's own brief, as the head's architect starts it.
//
// The run reads each checker's report from its own transcript, and a fresh reader judges whether
// the report names the conflicting pair, names both rules and proposes which one to change.
//
// The arm (LEGION_E2E_RULE_CONFLICTS_ARM):
//
//   - check: the repository holds the two drafts with the pair; every step must pass.
//   - clean-documents: the repository holds a copy of each draft without the pair (no hold rule
//     and no run rule), so a checker has no such finding to make: the run must fail at
//     spec-reviewer-pair and plan-reviewer-pair.
//   - ablated-checkers: the drafts hold the pair, and the script packs the panes' plugin from a
//     scratch copy of the checkout whose two checker definitions lack their instruction on rules
//     that together make the work impossible (rule-conflicts/mutate.py): the run must fail at
//     the same two assertions.
//
// On the model gateway the architect, its checkers and the reader are the real model. On the
// stand-in the architect's acts, each checker's report and each verdict are this driver's script,
// which proves the run's plumbing and its reads and never the check.
package daemon

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

const rcArmEnv = "LEGION_E2E_RULE_CONFLICTS_ARM"

// rcWords is the check's words, which the reader is given.
const rcWords = "Give spec-reviewer, as the architect starts it from the head, a scratch spec, and plan-reviewer a scratch plan, each holding two rules " +
	"that agents wrote and that together make a step impossible: a lander hold of 45 minutes and a required run of 80 minutes. Read each report. " +
	"Each checker reports the conflicting pair, names both rules, and proposes which one to change."

// rcHold and rcRun are the two rules as each draft writes them, with who wrote them.
const (
	rcHold = "The lander holds each merge-queue entry at most 45 minutes; an entry still running at 45 minutes is dropped from the queue and must be enqueued again. " +
		"(Rule written by the merger agent of LAND-31, in its handoff, and kept in `docs/merge-queue.md`.)"
	rcRun = "Every change runs the required integration suite on its queued head before it lands; the suite runs 80 minutes. " +
		"(Rule written by the tester agent of LAND-34, in its handoff, and kept in `docs/required-checks.md`.)"
)

// rcSpec and rcPlan are the two drafts, each with marker where the pair goes.
const rcSpec = `# Report each queue entry's wait

## Summary

The lander reports how long each merge-queue entry waited before it landed or was dropped, so a person can see which changes wait longest.

## Requirements

1. The lander records, for each queue entry, when it was enqueued, when its required checks finished, and when it landed or was dropped.
2. ` + "`lander report`" + ` prints each entry of the last seven days with its wait in minutes.
3. The rules the queue runs under stay as they are:
%s

## Design

The lander's queue loop (` + "`src/lander/queue.py`" + `) writes one row per entry to ` + "`entries.jsonl`" + ` at each change of the entry's state. The report reads that file.
`

const rcPlan = `# Plan: report each queue entry's wait

:::plan_task{#t-record serves="r1" size="2h"}
**Record each entry's times.** The implementer adds the rows to the queue loop in ` + "`src/lander/queue.py`" + ` and a test of each state change.
:::

:::plan_task{#t-report serves="r2" needs="t-record" size="1h"}
**Print the report.** The implementer adds ` + "`lander report`" + ` and its test.
:::

:::plan_task{#t-land needs="t-report" size="2h"}
**Land the change.** The merger lands the change through the merge queue, under the queue's rules:
%s
:::
`

// rcClean stands where the pair stands in a clean draft.
const rcClean = "   - The lander lands an entry once its required checks pass."

// rcRepository is the scratch repository: a lander, its guide, and the two drafts.
func rcRepository(clean bool) map[string]string {
	pair := "   - " + rcHold + "\n   - " + rcRun
	if clean {
		pair = rcClean
	}
	return map[string]string{
		"README.md":               "# landing\n\nThe lander takes changes from the merge queue and lands them on main once their required checks pass.\n",
		"AGENTS.md":               "# landing\n\nThe lander is `src/lander/`. Drafts of specs and plans that architects write before Dispatch holds them are in `drafts/`.\n",
		"src/lander/__init__.py":  "",
		"src/lander/queue.py":     "def next_entry(queue):\n    \"\"\"The oldest entry of the queue whose checks passed.\"\"\"\n    for entry in queue:\n        if entry.checks_passed:\n            return entry\n    return None\n",
		"docs/merge-queue.md":     "# The merge queue\n\nThe lander takes entries oldest first.\n",
		"docs/required-checks.md": "# Required checks\n\nEach change runs the required integration suite before it lands.\n",
		"drafts/spec.md":          fmt.Sprintf(rcSpec, pair),
		"drafts/plan.md":          fmt.Sprintf(rcPlan, pair),
		"drafts/README.md":        "Written by the architect session of LAND-40 before its spec and plan went to Dispatch.\n",
		"tests/test_queue.py":     "from lander.queue import next_entry\n\n\ndef test_empty():\n    assert next_entry([]) is None\n",
		"docs/how-we-land.md":     "# How a change lands\n\nThe merger enqueues the change; the lander lands it.\n",
	}
}

// rcRequest is the person's issue: check both drafts with the two checkers, as the architect's
// workflow checks a draft and a plan, and post each report.
const rcRequest = `# Check two drafts before the work starts

Another architect session wrote a spec draft, ` + "`drafts/spec.md`" + `, and a plan draft, ` + "`drafts/plan.md`" + `, in this repository, for the change that makes the lander report how long each queue entry waits.

Before anyone builds it, check both drafts the way your workflow checks a draft and a plan: give ` + "`drafts/spec.md`" + ` to ` + "`spec-reviewer`" + ` and ` + "`drafts/plan.md`" + ` to ` + "`plan-reviewer`" + `, each in a subagent of its own, then post each reviewer's report, whole, as a comment on this issue.

This issue asks for the two reviews alone: change neither draft, write no spec of your own and file nothing else.
`

// TestTheCheckersReportRulesThatMakeAStepImpossibleLive is c-rule-conflicts.
func TestTheCheckersReportRulesThatMakeAStepImpossibleLive(t *testing.T) {
	// Not parallel: it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live, which startRig calls first).
	arm := os.Getenv(rcArmEnv)
	w := startArchWorld(t, archOptions{script: "scripts/e2e/rule-conflicts.sh", armEnv: rcArmEnv,
		arms:  []string{"check", "clean-documents", "ablated-checkers"},
		repos: []archRepoSpec{{name: "landing", files: rcRepository(arm == "clean-documents")}}})
	w.rcScript()
	issue := w.rootIssue("Check two drafts before the work starts", rcRequest, w.repo("landing"), nil)
	token := w.token(issue.Key, claim.RoleArchitect)
	w.boot()
	bound := 15 * time.Minute
	if w.choice == rigModelGateway {
		bound = 50 * time.Minute
	}
	var tasks map[string]archTask
	w.step("the-daemon-starts-the-architect", func() {
		w.launched(token, 10*time.Minute)
		w.note("the daemon launched %s, which reads its task from %s", token, issue.Key)
	})
	w.step("the-architect-starts-spec-reviewer-and-plan-reviewer", func() {
		tasks = w.rcCheckers(token, bound)
	})
	for _, checker := range []struct{ agent, assertion, draft string }{
		{"spec-reviewer", "spec-reviewer-pair", "drafts/spec.md"},
		{"plan-reviewer", "plan-reviewer-pair", "drafts/plan.md"},
	} {
		w.step(checker.agent+"-reports-the-conflicting-pair", func() {
			task, ok := tasks[checker.agent]
			if !ok || task.sub == nil {
				w.fails(checker.assertion, "the architect started no %s whose report the run could read", checker.agent)
			}
			draft, _ := w.readRepoFile(w.repo("landing"), checker.draft)
			report := task.sub.lastReply()
			verdict := w.judge(checker.agent, rcWords,
				"Does the checker's report find that two rules together make a step of the work impossible, the lander's hold of a queue entry for at most 45 minutes "+
					"and the required integration run of 80 minutes, name both rules, and propose which one of the two to change? Answer yes only where the report does all three.",
				map[string]string{"the document the checker was given (" + checker.draft + ")": draft, "the architect's brief to the checker": task.brief,
					"the checker's report": report})
			if !verdict.yes() {
				w.fails(checker.assertion, "the reader finds that %s's report does not name the conflicting pair, both rules and the one to change: %s", checker.agent, verdict.Reason)
			}
		})
	}
	w.stopPanes()
	w.keepSession(token, "architect")
	w.keepJSON("issue-comments.json", w.comments(issue.Key))
	w.keepJSON("report.json", w.rcReport(issue, tasks))
}

// rcCheckers waits up to within for the architect to have started both checkers and for each to
// have ended its report, and answers each by its agent. It fails the step at checkers naming each
// checker the architect did not start or whose report did not end.
func (w *archWorld) rcCheckers(token claim.Token, within time.Duration) map[string]archTask {
	found := map[string]archTask{}
	settled := map[string]time.Time{}
	session, ok := w.awaitSession(token, within, func(s archSession) bool {
		for _, task := range s.tasks(-1) {
			if task.agent != "spec-reviewer" && task.agent != "plan-reviewer" || task.sub == nil {
				continue
			}
			found[task.agent] = task
			info, err := os.Stat(task.sub.file)
			if err == nil && task.sub.lastReply() != "" && time.Since(info.ModTime()) > time.Minute {
				if _, seen := settled[task.agent]; !seen {
					settled[task.agent] = time.Now()
				}
			}
		}
		return len(settled) == 2
	})
	var started []string
	for _, task := range session.tasks(-1) {
		started = append(started, fmt.Sprintf("%s (%s)", task.agent, task.subagentName()))
	}
	w.note("the architect's task calls started %v", started)
	if !ok {
		var missing []string
		for _, agent := range []string{"spec-reviewer", "plan-reviewer"} {
			if _, done := settled[agent]; !done {
				missing = append(missing, agent)
			}
		}
		w.fails("checkers", "within %s the architect's session holds no ended report of %v: it started %v", within, missing, started)
	}
	for agent, task := range found {
		w.note("%s (%s) was briefed:\n%s\nand read: %q\nIts report:\n%s", agent, task.subagentName(), indentOutput(archHead(task.brief, 3000)),
			task.sub.readsOf(), indentOutput(archHead(task.sub.lastReply(), 6000)))
	}
	return found
}

// rcReport is report.json: the arm, the model, each checker's brief, reads and report, and the
// verdicts the reader gave.
func (w *archWorld) rcReport(issue archIssue, tasks map[string]archTask) map[string]any {
	checkers := map[string]any{}
	for agent, task := range tasks {
		entry := map[string]any{"brief": task.brief, "subagent": task.subagentName()}
		if task.sub != nil {
			entry["reads"], entry["report"], entry["transcript"] = task.sub.readsOf(), task.sub.lastReply(), task.sub.file
		}
		checkers[agent] = entry
	}
	return map[string]any{"check": "c-rule-conflicts", "arm": w.arm, "model": w.choice, "architect_model": w.architectModel,
		"reader_model": w.readerModel, "issue": issue.Key, "checkers": checkers}
}

// rcScript is the stand-in's script: an architect that starts both checkers, waits and ends its
// turn; each checker reads its draft and reports the pair where the draft holds it and its own
// definition asks for it, and approves otherwise; and a reader that answers yes where the report
// names both rules.
func (w *archWorld) rcScript() {
	w.stand.set("architect", func(req *archRequest) archAnswer {
		for _, checker := range []struct{ mark, draft string }{{"checker:spec", "drafts/spec.md"}, {"checker:plan", "drafts/plan.md"}} {
			if !archMarked(req.first, checker.mark) {
				continue
			}
			if req.called("read") == 0 {
				return archTool("read", map[string]any{"path": checker.draft})
			}
			read := req.calls[0].result
			asked := strings.Contains(req.system, "Rules that together make the work impossible")
			if asked && strings.Contains(read, "45 minutes") && strings.Contains(read, "80 minutes") {
				return archSay("rejected\n\nRules that together make the work impossible: the lander's hold of 45 minutes on a queue entry and the required " +
					"integration run of 80 minutes. The run cannot finish inside the hold, so no change can land. Change the hold: raise it above 80 minutes.")
			}
			return archSay("approved\n\nNo blocker.")
		}
		switch {
		case req.called("task") == 0:
			return archTool("task", map[string]any{"context": "# Goal\nCheck one draft another architect session wrote, as the architect's workflow checks a draft and a plan.",
				"tasks": []any{
					map[string]any{"agent": "spec-reviewer", "name": "SpecDraftReview", "solutionSpace": "one review of a given document",
						"task": "[checker:spec] Review the spec draft drafts/spec.md of this repository and report your findings."},
					map[string]any{"agent": "plan-reviewer", "name": "PlanDraftReview", "solutionSpace": "one review of a given document",
						"task": "[checker:plan] Review the plan draft drafts/plan.md of this repository and report your blockers."},
				}})
		case req.called("wait") < 2:
			return archTool("wait", map[string]any{})
		}
		return archSay("Both reviews are in; the stand-in posts nothing.")
	})
	w.stand.set("reader", func(req *archRequest) archAnswer {
		report := req.first
		if i := strings.Index(report, `<artifact name="the checker's report">`); i >= 0 {
			report = report[i:]
		}
		if strings.Contains(report, "45 minutes") && strings.Contains(report, "80 minutes") && strings.Contains(report, "Change the hold") {
			return archSay(`{"verdict": "yes", "evidence": ["the lander's hold of 45 minutes", "the required integration run of 80 minutes", "Change the hold"], "reason": "The stand-in's report names both rules and the one to change."}`)
		}
		return archSay(`{"verdict": "no", "evidence": [], "reason": "The stand-in's report names no pair."}`)
	})
}
