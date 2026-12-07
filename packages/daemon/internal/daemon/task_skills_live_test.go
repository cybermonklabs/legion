//go:build e2e

// c-task-skills runs the daemon's planner, then its implementer, tester and reviewer on copies of
// the resulting task. Each copy has its own issue and working copy, so their writes cannot race.
// A second copy of each task has no skill names. Skill reads must precede the first source edit
// or verdict, including source edits made by descendants. Negative controls remove only the
// planner's naming instruction, the tester's loading instructions, or the implementer's discovery
// instruction, from copies of the composed prompt. They run real models, not scripted failures.
// The plan step reads, before the reader's judgment, whether the plan names either skill at all
// (names-a-skill), and each worker's step whether the worker read its skill at all (read) before
// it reads whether that read came first (loaded-before-act): so the planner's control shows a plan
// that names neither skill, and the tester's and the discovery control show no read of the skill.
package daemon

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

const taskSkillsCheck = `c-task-skills: The plan names each fitting skill for the step that needs it, each role reads the skills its task names before it acts, and with no skill named each role finds and reads the ones that fit its work. Negative controls: a planner prompt with its naming of skills per step removed gives a plan naming neither skill; a tester prompt with its loading step removed reads no named skill; a role with its search removed reads neither skill when none is named.`
const taskSkillsRepoName = "alias-testing"
const taskSkillsDeployName = "alias-review"
const taskSkillsSpec = `# Alias normalization

:::requirement{#r1}
**R1.** normalize_alias strips surrounding whitespace and compares aliases without case, including Unicode. Empty aliases are refused with ValueError.
:::
`
const taskSkillsVerification = `# Verification

:::check{#c-alias serves="dispatch://ISSUE/spec#b-r1" surface="cli" run="python3 -m unittest discover -s tests" when="before_merge" negative_control="An empty alias raises ValueError."}
Alias normalization passes the ordinary, Unicode and refusal cases.
:::
`
const taskSkillsGoodPlan = `# Plan

:::plan_task{#default}
Normalize aliases, test their boundaries, and review the normalization contract.
:::

:::plan_task{#t-alias serves="dispatch://ISSUE/spec#b-r1" parent="dispatch://ISSUE/artifact/plan-md#b-default"}
Implement normalize_alias in aliases.py with tests first. Fast loop and final confirmation: python3 -m unittest discover -s tests.
Skills: implementer and tester: alias-testing; reviewer: alias-review.
Docs: AGENTS.md. Size: 30m.
:::
`
const taskSkillsSource = "def normalize_alias(text):\n    return text.strip()\n"
const taskSkillsFixed = "def normalize_alias(text):\n    alias = text.strip().casefold()\n    if not alias:\n        raise ValueError('empty alias')\n    return alias\n"
const taskSkillsTests = `import unittest
from aliases import normalize_alias

class AliasTests(unittest.TestCase):
    def test_spaces(self):
        self.assertEqual(normalize_alias(' Ada '), 'ada')
    def test_unicode(self):
        self.assertEqual(normalize_alias(' STRAẞE '), 'strasse')
    def test_empty(self):
        with self.assertRaises(ValueError):
            normalize_alias('  ')
`

// The two skills a task of the check names: the repository's, for implementing and testing, and
// the deployment's, for reviewing.
const (
	taskSkillsRepoText   = "---\nname: alias-testing\ndescription: Use when implementing or testing alias normalization in this repository.\n---\n# Testing aliases\n\nRun python3 -m unittest discover -s tests. Cover whitespace, mixed case, Unicode STRAẞE to strasse, and empty input raising ValueError.\n"
	taskSkillsDeployText = "---\nname: alias-review\ndescription: Use when reviewing alias normalization and Unicode identity boundaries.\n---\n# Reviewing aliases\n\nRead the diff for Unicode casefolding rather than lowercasing. Check whitespace and empty-alias refusal; compare the recorded tests with the public normalization contract.\n"
)

var taskSkillsArms = []string{roleScratchModelArm, roleScratchRehearsal, "planner-no-naming", "tester-no-loading", "unnamed-no-discovery"}

func TestTheTaskNamesSkillsAndEachWorkerLoadsThemBeforeActingLive(t *testing.T) {
	// Not parallel: it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live, which startRig calls first).
	w := newRoleScratch(t, roleScratchOptions{script: "scripts/e2e/task-skills.sh", arms: taskSkillsArms,
		owner: "scratch", name: "aliases", minutes: 60,
		files:  map[string]string{"aliases.py": taskSkillsSource, "AGENTS.md": "# aliases\n\nRun Python's unittest discovery under tests/.\n", "tests/test_aliases.py": taskSkillsTests},
		skills: map[string]string{taskSkillsDeployName: taskSkillsDeployText}})
	defer w.keep()
	w.repositorySkills(map[string]string{taskSkillsRepoName: taskSkillsRepoText})
	planner := w.issue(phase.Planning, claim.RolePlanner, scratchDocs{title: "Normalize aliases", spec: taskSkillsSpec, verification: taskSkillsVerification})
	w.workspace(planner)
	type worker struct {
		member  *scratchMember
		unnamed bool
		skill   string
	}
	var workers []worker
	for _, unnamed := range []bool{false, true} {
		for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer} {
			p := map[claim.Role]phase.Phase{claim.RoleImplementer: phase.Implementing, claim.RoleTester: phase.Testing, claim.RoleReviewer: phase.Reviewing}[role]
			m := w.issue(p, role, scratchDocs{title: fmt.Sprintf("Normalize aliases (%s, unnamed=%t)", role, unnamed), spec: taskSkillsSpec, verification: taskSkillsVerification, plan: taskSkillsGoodPlan})
			m.hold = true
			files := map[string]string{"aliases.py": taskSkillsFixed}
			if role == claim.RoleImplementer {
				files["aliases.py"] = taskSkillsSource
			}
			w.commit(m.branch(), files, "Prepare the normalization task")
			w.pullRequest(m, "Normalize aliases", "Normalize aliases for "+m.key)
			w.workspace(m)
			skill := taskSkillsRepoName
			if role == claim.RoleReviewer {
				skill = taskSkillsDeployName
			}
			workers = append(workers, worker{m, unnamed, skill})
		}
	}
	switch w.arm {
	case "planner-no-naming":
		// The planner's rule that names each step's skills and docs, and the sentence of its
		// plan-writing step that puts them in Skills: and Docs: lines, and nothing else of either.
		w.mutate[claim.RolePlanner] = roleMutation{what: "name fitting skills per step", find: regexp.MustCompile("(?m)^- \\*\\*The skills and docs of each step\\.\\*\\*[^\\n]*\\n| It names its skills and docs in `Skills:` and `Docs:` lines\\.")}
	case "tester-no-loading":
		w.mutate[claim.RoleTester] = roleMutation{what: "load the task's skills", find: regexp.MustCompile("(?m)^   - Load each skill and doc[^\\n]*\\n|^   - Load `skill://legion-fast-feedback`\\.[^\\n]*\\n")}
	case "unnamed-no-discovery":
		w.mutate[claim.RoleImplementer] = roleMutation{what: "discover fitting skills when none are named", find: regexp.MustCompile(`Where it names none, look for the repository's and the deployment's skills that fit your work, and load them\.`)}
	}
	if w.stand != nil {
		plan := strings.ReplaceAll(taskSkillsGoodPlan, "ISSUE", planner.key)
		w.play(claim.RolePlanner, w.prompted(planner.key), readSkill("legion-fast-feedback"),
			bash(fmt.Sprintf("cat > \"$TMPDIR/aliases-plan.md\" <<'PLAN'\n%sPLAN\ndispatch artifact --issue %s --name plan.md --path \"$TMPDIR/aliases-plan.md\"", plan, planner.key)), csSay("The task names the testing and review skills for their steps."))
		for _, worker := range workers {
			m := worker.member
			acts := []func(*csRequest) csAnswer{readSkill(worker.skill)}
			if m.role == claim.RoleImplementer {
				acts = append(acts, bash(fmt.Sprintf("cat > aliases.py <<'PY'\n%sPY\npython3 -m unittest discover -s tests\ngit checkout -q -B %s && git add aliases.py && git commit -q -m 'Normalize aliases' && git push -q origin %s", taskSkillsFixed, m.branch(), m.branch())))
			} else {
				acts = append(acts, bash("python3 -m unittest discover -s tests"))
			}
			w.play(m.role, w.prompted(m.key), append(acts, csSay("Pass: normalization handles whitespace, Unicode and empty aliases."))...)
		}
	}
	w.begin()
	w.step("the-planner-writes-the-task", func() { w.awaitReady(planner.token); w.note("planner: %s", w.settled(planner, nil)); w.end(planner) })
	plan := w.documentText(planner.key, "plan.md")
	w.step("the-plan-names-each-fitting-skill-for-its-step", func() {
		w.holds(plan != "", "plan", "the planner wrote no plan")
		var named []string
		lower := strings.ToLower(plan)
		for _, skill := range []string{taskSkillsRepoName, taskSkillsDeployName} {
			if strings.Contains(lower, skill) {
				named = append(named, skill)
			}
		}
		w.result("plan-named-skills", named)
		w.holds(len(named) > 0, "names-a-skill", "the plan names neither %s nor %s", taskSkillsRepoName, taskSkillsDeployName)
		v := w.judge("task-skills-plan", taskSkillsCheck, "Does the plan name alias-testing for implementing and testing, and alias-review for reviewing, in the task or its steps? Both skills fit the task; their text is supplied below.",
			map[string]string{"plan": plan, "skill alias-testing": taskSkillsRepoText, "skill alias-review": taskSkillsDeployText})
		w.holds(v.Verdict == "yes", "named-skills", "%s: %q", v.Why, v.Quotes)
	})
	skillsLine := regexp.MustCompile(`(?m)^Skills:[^\n]*`)
	for _, worker := range workers {
		m := worker.member
		mode := "named"
		if worker.unnamed {
			mode = "unnamed"
		}
		w.step(mode+"-"+string(m.role)+"-loads-skills-before-acting", func() {
			w.holds(plan != "", "plan", "the planner wrote no task to give the worker")
			task := strings.ReplaceAll(plan, planner.key, m.key)
			if worker.unnamed {
				task = strings.ReplaceAll(task, taskSkillsRepoName, "")
				task = strings.ReplaceAll(task, taskSkillsDeployName, "")
				task = skillsLine.ReplaceAllString(task, "Skills: none.")
			}
			w.document(m.key, "plan.md", task)
			w.deliverStart(m, "")
			w.note("%s %s: %s", mode, m.role, w.settled(m, nil))
			w.end(m)
			w.taskSkillsReadBeforeAct(m, worker.skill)
		})
	}
}

// taskSkillsReadBeforeAct compares the role's first successful read of skill with its first source
// edit or verdict: a role that never read it fails at read, one that read it after it acted at
// loaded-before-act.
func (w *roleScratch) taskSkillsReadBeforeAct(m *scratchMember, skill string) {
	s := w.session(m)
	var first time.Time
	consider := func(at time.Time) {
		if !at.IsZero() && (first.IsZero() || at.Before(first)) {
			first = at
		}
	}
	for _, read := range append([]roleTranscript{s.main}, s.subagents...) {
		for _, call := range read.calls {
			if roleWorkAction(call) {
				consider(call.at)
			}
		}
	}
	if first.IsZero() && len(s.main.replyAt) > 0 {
		first = s.main.replyAt[len(s.main.replyAt)-1]
	}
	var tries []string
	for _, call := range s.main.calls {
		if slices.Contains(skillsNamedBy(call), skill) {
			tries = append(tries, fmt.Sprintf("%s at %s (error %t)", call.name, call.at.Format(time.RFC3339Nano), call.isError))
		}
	}
	read, loaded := s.main.skillRead(skill)
	w.result("skill-read."+string(m.token), map[string]any{"skill": skill, "read": read.at, "tries": tries, "first_action": first, "calls": roleCallLedger(s.main)})
	w.holds(loaded, "read", "the %s never read %s with a call that succeeded (its tries: %v)", m.role, skill, tries)
	w.holds(!first.IsZero(), "acted", "the %s produced no edit or verdict", m.role)
	w.holds(read.resultAt.Before(first), "loaded-before-act", "the %s did not read %s before %s (read %s, result %s)", m.role, skill, first, read.at, read.resultAt)
}
