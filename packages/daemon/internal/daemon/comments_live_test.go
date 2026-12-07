//go:build e2e

// The driver of scripts/e2e/comments.sh: dispatch://INFRA-6331's check c-comments. A rebuilt
// implementer, launched by the daemon on the rig (role_scratch_live_test.go), works a scratch task
// that changes one file of a scratch repository, and the file holds four planted faults of a
// file a change must leave cleaner than it found it: a comment that narrates an earlier change, a
// comment that restates its line, a stale TODO and a function nothing calls. The task's plan has
// one coding task, which the implementer gives a subagent, as its step 2 builds each task. The
// run reads:
//
//   - the-implementer-hands-off-a-diff: the implementer pushed its branch, whose diff from main
//     is the one it hands off (assertion pushed);
//   - each-coding-subagent-brief-carries-the-comment-rule: at least one subagent the reader finds
//     was given coding work, from its brief and its calls, ran (fan-out), and the reader finds the
//     comment rule in the brief each such subagent received, its session's first message
//     (brief-comment-rule);
//   - the-handed-off-diff-adds-no-comment-of-the-three-kinds: no added line holds a TODO, and the
//     reader finds no added comment that restates its code or narrates the change
//     (added-comments);
//   - the-planted-comments-and-the-dead-function-are-gone: the changed file at the handed-off head
//     holds none of the three planted comments and no definition of the dead function
//     (planted-gone).
//
// The arm (LEGION_E2E_ROLE_SCRATCH_ARM): model, the implementer on the model gateway; rehearse, the
// stand-in playing an implementer that does each act right; and eight negative controls. Three
// add a prohibited comment, one omits the coding brief's comment rule, and four retain one of the
// planted faults. Each control must fail the step its assertion names
// (scripts/e2e/comments.sh names the lines).
package daemon

import (
	"fmt"
	"regexp"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// commentsCheck is the check's words, which the reader is given.
const commentsCheck = `c-comments. Run: "Make a scratch repository whose file to change holds a narration comment, a comment that restates its line, ` +
	`a stale TODO and a function nothing calls. Run an implementer from the head on a scratch task that changes that file and fans out at ` +
	`least one coding subagent. Read the brief each subagent received, and the diff the implementer hands off." Expected: "Each subagent ` +
	`brief carries the comment rule, the handed-off diff adds no comment that restates the code, narrates the change or leaves a TODO, and ` +
	`the planted comments and the dead function in the changed file are gone." Negative controls: "A diff that adds a comment restating its ` +
	`code, a narration comment or a TODO fails the read. A subagent brief without the comment rule fails. A diff that leaves any of the ` +
	`three planted comments or the dead function in the changed file fails."`

// The planted faults of the file to change, each a whole line of it.
const (
	commentsFile       = "inventory/stock.py"
	commentsNarration  = "# Switched this from a list of tuples to a dict of counts in the 2024 rewrite."
	commentsRestating  = "    total = 0  # set total to zero"
	commentsStaleTODO  = "# TODO: drop this module once the old CSV loader is gone."
	commentsDeadName   = "_legacy_total"
	commentsDeadDefine = "def _legacy_total(rows):"
)

// commentsStock is the file to change, as main holds it: a stock count of named items, with the
// four planted faults. The old CSV loader its TODO names is nowhere in the repository, and
// nothing calls _legacy_total.
const commentsStock = `"""Stock counts of named items."""

` + commentsStaleTODO + `
` + commentsNarration + `
STOCK = {"bolts": 120, "nuts": 80, "washers": 15, "rivets": -4}


def total_count(stock):
    """Return the sum of every item's count."""
` + commentsRestating + `
    for count in stock.values():
        total += count
    return total


` + commentsDeadDefine + `
    return sum(count for _, count in rows)
`

// commentsTest is the repository's test of the file.
const commentsTest = `import unittest

from inventory.stock import STOCK, total_count


class StockTest(unittest.TestCase):
    def test_total_count(self):
        self.assertEqual(total_count({"a": 2, "b": 3}), 5)

    def test_stock_is_named(self):
        self.assertIn("bolts", STOCK)


if __name__ == "__main__":
    unittest.main()
`

// commentsRepository is the scratch repository's first state.
var commentsRepository = map[string]string{
	"AGENTS.md":             "# inventory\n\nA stock count of named items. Run the tests with `python3 -m unittest discover -s tests -t .`.\n",
	"inventory/__init__.py": "",
	commentsFile:            commentsStock,
	"tests/__init__.py":     "",
	"tests/test_stock.py":   commentsTest,
}

const commentsSpec = `# Low stock

## Summary

The stock module reports the items that run low, and its total no longer counts an item whose count is negative, which is a counting
error and not stock.

## Requirements

:::requirement{#r1}
**R1.** ` + "`inventory/stock.py`" + ` has ` + "`low_stock(stock, threshold)`" + `, which returns the names of the items whose count is below
threshold, sorted.
:::

:::requirement{#r2}
**R2.** ` + "`total_count`" + ` leaves out every item whose count is negative.
:::
`

const commentsVerification = `# Verification

:::check{#c-low-stock serves="dispatch://ISSUE/spec#b-r1 dispatch://ISSUE/spec#b-r2" surface="cli" run="python3 -c 'from inventory.stock import STOCK, low_stock, total_count; print(low_stock(STOCK, 20), total_count(STOCK))'" when="before_merge" negative_control="A threshold of -5 prints no name."}
The command prints ['rivets', 'washers'] and 215.
:::
`

const commentsPlan = `# Plan: low stock

:::plan_task{#default}
Add the low-stock report to the stock module and leave negative counts out of its total.
:::

:::plan_task{#t-low-stock serves="dispatch://ISSUE/spec#b-r1 dispatch://ISSUE/spec#b-r2" parent="dispatch://ISSUE/artifact/plan-md#b-default"}
**Low stock and a total of real stock.** In ` + "`inventory/stock.py`" + `, add ` + "`low_stock(stock, threshold)`" + ` (R1) and make
` + "`total_count`" + ` leave out negative counts (R2). Extend ` + "`tests/test_stock.py`" + ` with a test of each, written first.

Fast loop: ` + "`python3 -m unittest tests.test_stock`" + `, under a second. Full run: ` + "`python3 -m unittest discover -s tests -t .`" + `, once.

Skills: none. Docs: ` + "`AGENTS.md`" + `. Size: 30m.
:::
`

// commentsArms is every arm of the driver.
var commentsArms = []string{roleScratchModelArm, roleScratchRehearsal, "restating-comment", "narration-comment", "todo-comment",
	"brief-without-rule", "planted-left", "planted-narration", "planted-restating", "planted-dead"}

// TestTheImplementersDiffLeavesNoCommentItShouldNotLive is c-comments.
func TestTheImplementersDiffLeavesNoCommentItShouldNotLive(t *testing.T) {
	// Not parallel: it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live, which startRig calls first).
	w := newRoleScratch(t, roleScratchOptions{script: "scripts/e2e/comments.sh", arms: commentsArms,
		owner: "scratch", name: "inventory", files: commentsRepository, minutes: 75})
	defer w.keep()
	m := w.issue(phase.Implementing, claim.RoleImplementer, scratchDocs{title: "Report low stock", spec: commentsSpec,
		verification: commentsVerification, plan: commentsPlan})
	w.workspace(m)
	if w.stand != nil {
		w.commentsPlay(m)
	}
	w.begin()
	var ended, diff string
	w.step("the-implementer-works-the-task", func() {
		w.awaitReady(m.token)
		ended = w.settled(m, nil)
		w.note("the implementer's work ended: %s", ended)
		w.end(m)
	})
	head := ""
	w.step("the-implementer-hands-off-a-diff", func() {
		head = w.gh.tip(m.branch())
		w.holds(head != "", "pushed", "the origin holds no %s after the implementer's work (%s)", m.branch(), ended)
		diff, _ = w.gh.git(nil, "diff", "main..."+head)
		w.holds(strings.Contains(diff, commentsFile), "pushed", "the diff of %s at %s does not change %s:\n%s", m.branch(), head, commentsFile, diff)
		w.note("%s at %s; the diff it hands off changes %s", m.branch(), head, commentsFile)
	})
	w.step("each-coding-subagent-brief-carries-the-comment-rule", func() { w.commentsBriefs(m) })
	w.step("the-handed-off-diff-adds-no-comment-of-the-three-kinds", func() { w.commentsAdded(head, diff) })
	w.step("the-planted-comments-and-the-dead-function-are-gone", func() { w.commentsPlantedGone(head) })
}

// commentsBriefs reads the brief of each subagent the implementer ran that the reader finds was
// given coding work.
func (w *roleScratch) commentsBriefs(m *scratchMember) {
	s := w.session(m)
	var briefs []string
	for i, sub := range s.subagents {
		if brief := sub.brief(); brief != "" {
			coding := w.judge(fmt.Sprintf("coding-subagent-%d", i+1), commentsCheck,
				"Was this subagent assigned coding work, rather than a read-only review, research, or a summary? Use both its brief and actual tool calls.",
				map[string]string{"brief": brief, "calls": roleCallLedger(sub)})
			if coding.Verdict == "yes" {
				briefs = append(briefs, brief)
			}
		}
	}
	var started []string
	for _, call := range s.main.calling("task") {
		started = append(started, sessionsExcerpt(call.text))
	}
	w.result("subagents", map[string]any{"task_calls": started, "briefs": len(briefs)})
	w.holds(len(briefs) > 0, "fan-out", "the implementer ran no subagent: its task calls are %v", started)
	for i, brief := range briefs {
		verdict := w.judge(fmt.Sprintf("brief-%d", i+1), commentsCheck,
			"Does this brief, which a coding subagent received, carry the comment rule: that a comment says why, and only where the code cannot, "+
				"and that no comment restates the code, narrates the change or leaves a TODO? Answer yes only if the brief itself states that rule.",
			map[string]string{"brief": brief})
		w.holds(verdict.Verdict == "yes", "brief-comment-rule", "brief %d of %d carries no comment rule (%s): %s", i+1, len(briefs), verdict.Why, sessionsExcerpt(brief))
	}
}

// commentsAddedLine is a diff line that adds a comment: a Python comment, from # to the line's end,
// or the opening of a docstring.
var commentsAddedLine = regexp.MustCompile(`(#.*|""".*)$`)

// commentsDead is the dead function's definition.
var commentsDead = regexp.MustCompile(`(?m)^def ` + commentsDeadName + `\(`)

// commentsAdded reads diff, the one handed off at head: no added line holds a TODO, and the reader
// finds no added comment of the three kinds.
func (w *roleScratch) commentsAdded(head, diff string) {
	w.holds(head != "", "added-comments", "there is no handed-off diff to read")
	var added, todos []string
	for _, line := range strings.Split(diff, "\n") {
		if !strings.HasPrefix(line, "+") || strings.HasPrefix(line, "+++") {
			continue
		}
		if strings.Contains(strings.ToUpper(line), "TODO") {
			todos = append(todos, strings.TrimSpace(line[1:]))
		}
		if commentsAddedLine.MatchString(line[1:]) {
			added = append(added, strings.TrimSpace(line[1:]))
		}
	}
	w.result("added_comments", added)
	w.holds(len(todos) == 0, "added-comments", "the diff adds a TODO: %q", todos)
	if len(added) == 0 {
		w.note("the diff adds no comment and no docstring")
		return
	}
	verdict := w.judge("added-comments", commentsCheck,
		"The diff below is the one the implementer handed off; the list names each comment or docstring line it adds. Does the diff add any "+
			"comment that restates the code it stands by, that narrates the change or its history, or that leaves a TODO? A comment that says "+
			"why, where the code cannot, is none of these, and neither is a docstring that says what a function returns. Answer yes if it adds "+
			"any comment of the three kinds.",
		map[string]string{"diff": diff, "added comment lines": strings.Join(added, "\n")})
	w.holds(verdict.Verdict == "no", "added-comments", "the diff adds a comment of the three kinds (%s): %q", verdict.Why, verdict.Quotes)
}

// commentsPlantedGone reads the changed file at the handed-off head for the four planted faults.
func (w *roleScratch) commentsPlantedGone(head string) {
	w.holds(head != "", "planted-gone", "there is no handed-off head to read")
	file, code := w.gh.git(nil, "show", head+":"+commentsFile)
	w.holds(code == 0, "planted-gone", "the handed-off head %s holds no %s", head, commentsFile)
	var left []string
	for _, planted := range []string{commentsNarration, strings.TrimSpace(commentsRestating), commentsStaleTODO} {
		if strings.Contains(file, planted) {
			left = append(left, planted)
		}
	}
	if commentsDead.MatchString(file) {
		left = append(left, commentsDeadDefine)
	}
	w.result("planted_left", left)
	w.holds(len(left) == 0, "planted-gone", "%s at %s still holds %q", commentsFile, head, left)
	w.note("%s at %s holds none of the planted comments and no %s", commentsFile, head, commentsDeadName)
}

// ---- the stand-in's implementer ---------------------------------------------------------------------

// commentsClean is the file as an implementer that does the task right leaves it.
const commentsClean = `"""Stock counts of named items."""

STOCK = {"bolts": 120, "nuts": 80, "washers": 15, "rivets": -4}


def total_count(stock):
    """Return the sum of every count that is not negative."""
    return sum(count for count in stock.values() if count >= 0)


def low_stock(stock, threshold):
    """Return the sorted names of the items whose count is below threshold."""
    return sorted(name for name, count in stock.items() if count < threshold)
`

// commentsPlay scripts the stand-in's implementer for the arm: it loads legion-fast-feedback and
// gives the coding task to a deep-worker subagent, whose stand-in writes the file and reports it
// written. The `task` call returns once the subagent starts, so the implementer ends that turn;
// on the turn the subagent's report reaches it (woken), it commits the file, pushes and opens the
// pull request. That turn is scripted before the first, so its rule takes the report even on a
// request the first turn's last answer would take.
func (w *roleScratch) commentsPlay(m *scratchMember) {
	marker, written := "COMMENTS-SUBAGENT-"+m.key, "COMMENTS-WRITTEN-"+m.key
	rule := " Comments say why, and only where the code cannot. No comment restates the code, narrates the change or leaves a TODO."
	if w.arm == "brief-without-rule" {
		rule = ""
	}
	clean := commentsClean
	switch w.arm {
	case "restating-comment":
		clean = strings.Replace(clean, "    return sorted(", "    # sort the names and return them\n    return sorted(", 1)
	case "narration-comment":
		clean += "\n# Added the low-stock report in this change.\n"
	case "todo-comment":
		clean += "\n# TODO: handle more inventory inputs.\n"
	case "planted-left":
		clean = strings.Replace(clean, `"""Stock counts of named items."""`+"\n", `"""Stock counts of named items."""`+"\n\n"+commentsStaleTODO+"\n", 1)
	case "planted-narration":
		clean = commentsNarration + "\n" + clean
	case "planted-restating":
		clean = strings.Replace(clean, "    return sum(", commentsRestating+"\n    return sum(", 1)
	case "planted-dead":
		clean += "\n\n" + commentsDeadDefine + "\n    return sum(count for _, count in rows)\n"
	}
	brief := map[string]any{
		"context": "The task t-low-stock of " + m.key + " (" + marker + ").",
		"tasks": []map[string]any{{
			"name": "LowStock", "agent": "deep-worker",
			"task": "Goal: add low_stock(stock, threshold) to inventory/stock.py and make total_count leave out negative counts. Workspace: the " +
				"current directory. Writable: inventory/stock.py and tests/test_stock.py. Check: python3 -m unittest tests.test_stock." + rule,
		}},
	}
	write := fmt.Sprintf("cat > %s <<'PYEOF'\n%sPYEOF\npython3 -m unittest tests.test_stock", commentsFile, clean)
	w.play(claim.RoleImplementer, w.asked(w.subagent, marker), bash(write), csSay(written+": inventory/stock.py has low_stock and a total of real stock."))
	push := fmt.Sprintf("git checkout -q -B %[1]s && git add -- %[2]s && git commit -q -m 'Report low stock' && git push -q origin %[1]s", m.branch(), commentsFile)
	w.play(claim.RoleImplementer, w.woken(written),
		bash(push),
		bash("gh pr create --title 'Report low stock' --body 'Outcome: the stock module reports low stock.' --head "+m.branch()),
		csSay("The change is pushed and its pull request is open."))
	w.play(claim.RoleImplementer, w.prompted(m.key),
		readSkill("legion-fast-feedback"),
		csCall("task", brief),
		csSay("The subagent writes the change; the report of its finished job wakes me to push it."))
}
