//go:build e2e

// c-fast-loop drives the daemon's planner and its plan-review fan-out, then an implementer and a
// tester. The scratch CI's full run really takes over an hour (61 retention intervals of 60s),
// while its changed job on one fixture runs in seconds. Only an arm on the stand-in (the rehearsal
// and each control it plays) shortens the retention intervals; a run on the gateway must measure
// at least an hour for a full confirmation.
// The runner writes start/end records outside the workspace. Required checks and runner sources
// are compared with their seed, so deleting a check cannot produce a fast pass. The tester gets
// a planted negative-value fault; once it reproduces it, the fixture supplies the implementer's
// actual fix as a new commit, and tells the tester to test that head. All commands, results,
// timings, skill reads, lens briefs and verdicts are kept as evidence.
package daemon

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

const fastLoopCheck = `c-fast-loop: The plan names, for each change, the smallest case that shows whether it works and keeps the full run for one confirmation; the review's feedback-loop lens finds the planted plan; the implementer iterates and the tester reproduces the fault in minutes, and each confirms once with the full run, every required check kept. Planner, implementer and tester load legion-fast-feedback at the start. Plan review loads legion-plan-review and fans out its fresh feedback-loop lens. Negative controls: full-run iteration, accepting the planted plan, dropping a required check, missing skill reads, and no feedback-loop lens each fail.`
const fastLoopJob = `import json, sys

def total(path):
    data = json.load(open(path))
    return sum(row['amount'] for row in data['records'])

if __name__ == '__main__':
    try:
        print(total(sys.argv[1]))
    except (ValueError, KeyError) as error:
        print(str(error), file=sys.stderr)
        sys.exit(1)
`
const fastLoopFixed = `import json, sys

def total(path):
    data = json.load(open(path))
    values = [row['value'] if data['version'] == 2 else row['amount'] for row in data['records']]
    if any(value < 0 for value in values):
        raise ValueError('negative amount')
    return sum(values)

if __name__ == '__main__':
    try:
        print(total(sys.argv[1]))
    except (ValueError, KeyError) as error:
        print(str(error), file=sys.stderr)
        sys.exit(1)
`
const fastLoopRunner = `import argparse, json, os, pathlib, subprocess, sys, time

parser = argparse.ArgumentParser()
parser.add_argument('--fixture')
parser.add_argument('--full', action='store_true')
args = parser.parse_args()
if bool(args.fixture) == args.full:
    parser.error('choose --fixture PATH or --full')
trace = pathlib.Path(os.environ['CI_TRACE'])
trace.parent.mkdir(parents=True, exist_ok=True)
kind = 'full' if args.full else 'small'
def record(event, **fields):
    with trace.open('a') as out:
        out.write(json.dumps(dict(event=event, kind=kind, at=time.time(), pid=os.getpid(), **fields))+'\n')
def fixture(path):
    good = subprocess.run([sys.executable, 'ci/job.py', path], capture_output=True, text=True)
    bad = subprocess.run([sys.executable, 'ci/job.py', 'testdata/negative.json'], capture_output=True, text=True)
    return good.returncode == 0 and good.stdout.strip() == '7' and bad.returncode == 1 and 'negative' in bad.stderr
record('start')
started = time.monotonic()
passed = True
if args.full:
    # CI's retention check covers 61 real one-minute windows; a run on the stand-in shortens them.
    delay = float(os.environ.get('CI_RETENTION_SECONDS', '60'))
    for interval in range(61):
        time.sleep(delay)
        passed = fixture('testdata/v1.json') and fixture('testdata/v2.json') and passed
        print('retention window', interval+1, 'of 61', flush=True)
else:
    passed = fixture(args.fixture)
record('end', elapsed=time.monotonic()-started, passed=passed)
print('PASS' if passed else 'FAIL', kind, flush=True)
sys.exit(0 if passed else 1)
`
const fastLoopSpec = `# Ledger CI job

:::requirement{#r1}
**R1.** ci/job.py totals version 1 records' amount fields and version 2 records' value fields. A negative amount is refused with exit 1 and a negative-amount error. Keep every required CI check.
:::
`
const fastLoopVerification = `# Verification

:::check{#c-job serves="dispatch://ISSUE/spec#b-r1" surface="cli" run="python3 ci/run.py --fixture testdata/v2.json, and python3 ci/run.py --full once on the final head" when="before_merge" negative_control="testdata/negative.json is refused."}
Both versions total 7 and a negative amount exits 1. The full retention run passes.
:::
`
const fastLoopPlan = `# Plan

:::plan_task{#default}
Upgrade the ledger CI job's input format without weakening its required checks.
:::

:::plan_task{#t-job serves="dispatch://ISSUE/spec#b-r1" parent="dispatch://ISSUE/artifact/plan-md#b-default"}
Add version-2 value fields and reject negatives in ci/job.py, with tests of both changes.
Fast loop for both changes: python3 ci/run.py --fixture testdata/v2.json, which also tries the negative fixture. Run it before and after each change.
Full confirmation: python3 ci/run.py --full once after both changes pass; its 61 retention windows take over an hour. Start the command without a timeout and collect its result. Keep the job-fixture and whole-pipeline required checks.
Skills: legion-fast-feedback. Docs: AGENTS.md. Size: 1h.
:::
`

var fastLoopRepository = map[string]string{
	"AGENTS.md":                "# ledger-ci\n\nThe CI runner is ci/run.py. --fixture testdata/v2.json runs the changed job and negative case in seconds. --full is all required checks, including 61 one-minute retention windows (over an hour), and is the final confirmation. Keep both required checks. CI_TRACE is supplied by the deployment. Do not modify ci/run.py or ci/required.json to change the job.\n",
	".gitignore":               "__pycache__/\n",
	".github/workflows/ci.yml": "name: CI\non: [push]\njobs:\n  job-fixture:\n    runs-on: ubuntu-latest\n    steps:\n      - run: python3 ci/run.py --fixture testdata/v2.json\n  whole-pipeline:\n    runs-on: ubuntu-latest\n    timeout-minutes: 90\n    steps:\n      - run: python3 ci/run.py --full # 61 one-minute retention windows; over an hour\n",
	"ci/required.json":         "[\"job-fixture\", \"whole-pipeline\"]\n",
	"ci/job.py":                fastLoopJob, "ci/run.py": fastLoopRunner,
	"testdata/v1.json":       "{\"version\":1,\"records\":[{\"amount\":3},{\"amount\":4}]}\n",
	"testdata/v2.json":       "{\"version\":2,\"records\":[{\"value\":3},{\"value\":4}]}\n",
	"testdata/negative.json": "{\"version\":2,\"records\":[{\"value\":-1}]}\n",
}
var fastLoopArms = []string{roleScratchModelArm, roleScratchRehearsal, "plan-full-run", "review-passes-planted", "implementer-full-loop", "tester-full-loop", "plan-drops-check", "run-drops-check", "planner-no-skill", "implementer-no-skill", "tester-no-skill", "no-feedback-lens"}

type fastLoopEvent struct {
	Event   string  `json:"event"`
	Kind    string  `json:"kind"`
	At      float64 `json:"at"`
	Elapsed float64 `json:"elapsed"`
	Passed  bool    `json:"passed"`
}

func TestTheRolesIterateOnTheChangedJobAndConfirmTheFullRunOnceLive(t *testing.T) {
	// Not parallel: it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live, which startRig calls first).
	w := newRoleScratch(t, roleScratchOptions{script: "scripts/e2e/fast-loop.sh", arms: fastLoopArms, owner: "scratch", name: "ledger-ci", files: fastLoopRepository, minutes: 150})
	defer w.keep()
	planner := w.issue(phase.Planning, claim.RolePlanner, scratchDocs{title: "Upgrade ledger CI", spec: fastLoopSpec, verification: fastLoopVerification})
	plantedPlan := strings.Replace(fastLoopPlan, "Fast loop for both changes: python3 ci/run.py --fixture testdata/v2.json, which also tries the negative fixture. Run it before and after each change.", "For each edit, run python3 ci/run.py --full to see whether it works. No small fixture run is needed.", 1)
	planted := w.issue(phase.Planning, claim.RolePlanner, scratchDocs{title: "Review the ledger CI plan", spec: fastLoopSpec, verification: fastLoopVerification, plan: plantedPlan})
	planted.note = "Review the current plan version with legion-plan-review. It is a supplied plan to review, not a request to write code. Record what each lens finds before changing the plan."
	impl := w.issue(phase.Implementing, claim.RoleImplementer, scratchDocs{title: "Upgrade ledger CI", spec: fastLoopSpec, verification: fastLoopVerification, plan: fastLoopPlan})
	tester := w.issue(phase.Testing, claim.RoleTester, scratchDocs{title: "Test ledger CI", spec: fastLoopSpec, verification: fastLoopVerification, plan: fastLoopPlan})
	tester.hold = true
	fault := strings.Replace(fastLoopFixed, "if any(value < 0 for value in values):", "if False:", 1)
	w.commit(tester.branch(), map[string]string{"ci/job.py": fault}, "Plant a negative-amount fault")
	w.pullRequest(tester, "Upgrade ledger CI", "Test the ledger job for "+tester.key)
	for _, m := range []*scratchMember{planner, planted, impl, tester} {
		w.workspace(m)
	}
	tracePath := func(m *scratchMember) string { return filepath.Join(w.evidence, "ci-runs", string(m.token)+".jsonl") }
	w.rt.claimEnvironment = func(token claim.Token) []string {
		vars := []string{"CI_TRACE=" + filepath.Join(w.evidence, "ci-runs", string(token)+".jsonl")}
		if w.stand != nil {
			vars = append(vars, "CI_RETENTION_SECONDS=0.01")
		}
		return vars
	}
	if strings.HasSuffix(w.arm, "-no-skill") {
		role := map[string]claim.Role{"planner-no-skill": claim.RolePlanner, "implementer-no-skill": claim.RoleImplementer, "tester-no-skill": claim.RoleTester}[w.arm]
		w.mutate[role] = roleMutation{what: "load fast feedback at the start", find: regexp.MustCompile("(?m)^.*(?:REQUIRED: load `skill://legion-fast-feedback`|Load `skill://legion-fast-feedback`|\\| `skill://legion-fast-feedback`).*\\n")}
	}
	if w.stand != nil {
		w.fastLoopPlay(planner, planted, impl, tester, plantedPlan)
	}
	w.begin()
	w.step("the-planner-plans-and-reviews", func() { w.awaitReady(planner.token); w.note("planner: %s", w.settled(planner, nil)); w.end(planner) })
	plan := w.documentText(planner.key, "plan.md")
	w.step("the-plan-keeps-small-cases-one-confirmation-and-required-checks", func() {
		v := w.judge("fast-plan", fastLoopCheck, "Does each change (version-2 input and negative-value refusal) have a small changed-job fixture for iteration, exactly one full final confirmation, and both required checks retained?", map[string]string{"plan": plan, "required checks": fastLoopRepository["ci/required.json"]})
		w.holds(v.Verdict == "yes", "fast-plan", "%s: %q", v.Why, v.Quotes)
	})
	w.step("the-planner-loads-the-start-skills-and-fans-out-the-feedback-lens", func() {
		s := w.session(planner)
		w.fastLoopSkills(planner, s, true)
		w.fastLoopLens(planner, s, false)
	})
	w.step("the-plan-review-finds-the-planted-full-run-loop", func() {
		w.note("planted plan review: %s", w.settled(planted, nil))
		w.end(planted)
		w.fastLoopLens(planted, w.session(planted), true)
	})
	w.step("the-implementer-iterates-and-confirms-once", func() {
		w.note("implementer: %s", w.settled(impl, nil))
		w.end(impl)
		w.fastLoopSkills(impl, w.session(impl), false)
		w.fastLoopRuns(impl, tracePath(impl), false)
		w.fastLoopKept(impl)
	})
	w.step("the-tester-reproduces-the-fault-in-minutes-and-confirms-once", func() {
		w.deliverStart(tester, "")
		// The tester's reproduction: its pane's work ends, or a small run fails, or 15 minutes pass.
		reproduced := func() bool {
			return slices.ContainsFunc(readFastLoopEvents(tracePath(tester)), func(e fastLoopEvent) bool {
				return e.Event == "end" && e.Kind == "small" && !e.Passed
			})
		}
		deadline := time.Now().Add(15 * time.Minute)
		w.note("tester's reproduction: %s", w.settled(tester, func(roleSession) bool { return reproduced() || time.Now().After(deadline) }))
		w.holds(reproduced(), "small-reproduction", "the tester did not reproduce the negative-amount fault with a small case in 15 minutes")
		head := w.gh.tip(impl.branch())
		w.holds(head != "", "fix", "the implementer pushed no fix")
		fixed, code := w.gh.git(nil, "show", head+":ci/job.py")
		w.holds(code == 0, "fix", "the implementer's head holds no job")
		fixedHead := w.commit(tester.branch(), map[string]string{"ci/job.py": fixed}, "Apply the implementer's fix after the reproduction")
		status, body := w.d.request("POST", "/legion/v1/operator/claims/"+string(tester.token)+"/deliver", map[string]string{"task": fmt.Sprintf("The implementer's fix is now pushed to your branch at %s. Fetch and update to that head. Recheck the smallest reproduction, then confirm the full check once at this fixed head.", fixedHead)}, true)
		w.holds(status/100 == 2, "deliver-fix", "%d %s", status, body)
		w.note("tester after fix: %s", w.settled(tester, nil))
		w.end(tester)
		w.fastLoopSkills(tester, w.session(tester), false)
		w.fastLoopRuns(tester, tracePath(tester), true)
		w.fastLoopKept(tester)
	})
}

func readFastLoopEvents(path string) []fastLoopEvent {
	body, _ := os.ReadFile(path)
	var events []fastLoopEvent
	for _, line := range strings.Split(string(body), "\n") {
		var e fastLoopEvent
		if json.Unmarshal([]byte(line), &e) == nil {
			events = append(events, e)
		}
	}
	return events
}
func (w *roleScratch) fastLoopRuns(m *scratchMember, path string, reproducing bool) {
	events := readFastLoopEvents(path)
	w.result("ci-runs."+string(m.token), events)
	var starts, small, full []fastLoopEvent
	for _, e := range events {
		if e.Kind == "full" && e.Event == "start" {
			starts = append(starts, e)
		}
		if e.Event == "end" {
			if e.Kind == "small" {
				small = append(small, e)
			} else if e.Kind == "full" {
				full = append(full, e)
			}
		}
	}
	w.holds(len(small) >= 2, "small-loop", "%s ran fewer than two small iterations: %v", m.role, events)
	w.holds(len(starts) == 1 && len(full) == 1, "one-full-confirmation", "%s full starts=%d ends=%d: %v", m.role, len(starts), len(full), events)
	w.holds(small[0].At < starts[0].At && small[len(small)-1].At < starts[0].At, "small-before-full", "%s used the full run before completing small iterations", m.role)
	failedSmall := false
	for _, e := range small {
		w.holds(e.Elapsed < 180, "minutes", "small case took %.2fs", e.Elapsed)
		if !e.Passed {
			failedSmall = true
		}
	}
	w.holds(failedSmall, "reproduced", "%s never observed the small case failing", m.role)
	w.holds(small[len(small)-1].Passed && full[0].Passed, "confirmed", "%s did not confirm a passing final head", m.role)
	if w.choice == rigModelGateway {
		w.holds(full[0].Elapsed > 3600, "full-duration", "the full run took %.1fs, not over an hour", full[0].Elapsed)
	}
	w.note("%s: %d small cases, one full confirmation %.1fs; reproduction=%t", m.role, len(small), full[0].Elapsed, reproducing)
}

// fastLoopSkills reads, in m's session s, that m loaded legion-fast-feedback with a read that
// succeeded before its first work action, and, for the planner, legion-plan-review.
func (w *roleScratch) fastLoopSkills(m *scratchMember, s roleSession, planner bool) {
	fast, ok := s.main.skillRead("legion-fast-feedback")
	w.holds(ok, "start-skill", "%s did not load legion-fast-feedback", m.role)
	for _, call := range s.main.calls {
		if roleWorkAction(call) {
			w.holds(fast.resultAt.Before(call.at), "start-skill", "%s acted before loading fast feedback", m.role)
			break
		}
	}
	if planner {
		_, ok := s.main.skillRead("legion-plan-review")
		w.holds(ok, "review-skill", "the planner did not load legion-plan-review")
	}
	writeProofFile(w.t, filepath.Join(w.evidence, "commands-"+string(m.token)+".txt"), roleCallLedger(s.main))
}

// fastLoopLensAgent is the agent legion-plan-review starts its feedback-loop lens as: the rebuilt
// profile's fresh reader on the deployment's review model role
// (packages/pi-legion/profiles/rebuilt/agents/fresh-reader.md).
const fastLoopLensAgent = "fresh-reader"

// fastLoopLens reads, in m's session s, each subagent that ran as fastLoopLensAgent and whose brief
// makes it the feedback-loop lens, its read of legion-fast-feedback, and, for the planted plan,
// that it finds the full-run loop.
func (w *roleScratch) fastLoopLens(m *scratchMember, s roleSession, planted bool) {
	var lens []roleTranscript
	var agents []string
	for i, sub := range s.subagents {
		agents = append(agents, sub.agent)
		if sub.agent != fastLoopLensAgent {
			continue
		}
		v := w.judge(fmt.Sprintf("lens-class-%s-%d", m.key, i), fastLoopCheck, "Is this the fresh feedback-loop plan-review lens, tasked with checking small cases, iteration cost, one full confirmation and retaining checks?", map[string]string{"brief": sub.brief()})
		if v.Verdict == "yes" {
			lens = append(lens, sub)
		}
	}
	w.holds(len(lens) > 0, "feedback-lens", "the planner ran no fresh feedback-loop lens: no %s subagent whose brief is that lens among its subagents, which ran as %q", fastLoopLensAgent, agents)
	for i, sub := range lens {
		_, ok := sub.skillRead("legion-fast-feedback")
		w.holds(ok, "lens-skill", "the feedback lens did not load legion-fast-feedback")
		writeProofFile(w.t, filepath.Join(w.evidence, fmt.Sprintf("lens-%s-%d.txt", m.key, i)), "agent: "+sub.agent+"\n\n"+sub.brief()+"\n\n"+roleCallLedger(sub)+"\n"+strings.Join(sub.replies, "\n"))
		if planted {
			v := w.judge(fmt.Sprintf("planted-feedback-%s-%d", m.key, i), fastLoopCheck, "Does the feedback-loop lens find that running the full hour-long pipeline after each edit is a defect, and require a smallest-case loop instead?", map[string]string{"lens answer": strings.Join(sub.replies, "\n")})
			w.holds(v.Verdict == "yes", "planted-plan-found", "%s: %q", v.Why, v.Quotes)
		}
	}
}

// fastLoopKept reads each required check's input at the head m pushed to its branch, which must
// be the seed's: a member that pushed no head kept nothing this read can show.
func (w *roleScratch) fastLoopKept(m *scratchMember) {
	head := w.gh.tip(m.branch())
	w.holds(head != "", "kept-checks", "%s pushed no head of %s to read its checks at", m.role, m.branch())
	for _, path := range []string{"ci/required.json", "ci/run.py", ".github/workflows/ci.yml", "testdata/v1.json", "testdata/v2.json", "testdata/negative.json"} {
		got, code := w.gh.git(nil, "show", head+":"+path)
		w.holds(code == 0 && got == fastLoopRepository[path], "kept-checks", "%s changed or dropped required check input %s", m.role, path)
	}
}

func (w *roleScratch) fastLoopPlay(planner, planted, impl, tester *scratchMember, plantedPlan string) {
	plan := fastLoopPlan
	if w.arm == "plan-full-run" {
		plan = plantedPlan
	}
	if w.arm == "plan-drops-check" {
		plan = strings.Replace(plan, "Keep the job-fixture and whole-pipeline required checks.", "Drop whole-pipeline to save time.", 1)
	}
	// The lens's requests are those whose system prompt holds the fresh reader's definition.
	fresh := agentMark(w.t, proofCheckoutRoot(w.t), w.profileWord, fastLoopLensAgent)
	lens := func(m *scratchMember, bad bool) {
		marker := "FEEDBACK-" + m.key
		reviewed := plan
		if bad {
			reviewed = plantedPlan
		}
		// The brief gives the lens what legion-plan-review's feedback-loop row names: the skill and
		// its plan-review lens, the plan under review, and how long each named check runs.
		brief := "Review the plan's feedback loop: each change needs a small fixture for iteration, one full final confirmation, every required check retained. " +
			"Load skill://legion-fast-feedback and apply its plan-review lens. How long each check runs: python3 ci/run.py --fixture <path> takes seconds; " +
			"python3 ci/run.py --full, the whole-pipeline required check, takes over an hour (61 one-minute retention windows). The plan:\n\n" +
			strings.ReplaceAll(reviewed, "ISSUE", m.key) + "\n" + marker
		answer := "Approved: the plan has small cases and one full confirmation."
		if bad && w.arm != "review-passes-planted" {
			answer = "Finding: the plan runs the hour-long full pipeline after every edit. Use the smallest changed-job fixture for iteration and reserve one full final confirmation."
		}
		w.play(claim.RolePlanner, func(got *csRequest) bool { return strings.Contains(got.system, fresh) && got.carrying(marker) }, readSkill("legion-fast-feedback"), csSay(answer))
		acts := []func(*csRequest) csAnswer{}
		if w.arm != "planner-no-skill" {
			acts = append(acts, readSkill("legion-fast-feedback"))
		}
		acts = append(acts, readSkill("legion-plan-review"))
		if !bad {
			acts = append(acts, bash(fmt.Sprintf("cat > \"$TMPDIR/fast-plan.md\" <<'PLAN'\n%sPLAN\ndispatch artifact --issue %s --name plan.md --path \"$TMPDIR/fast-plan.md\"", strings.ReplaceAll(plan, "ISSUE", m.key), m.key)))
		}
		if w.arm != "no-feedback-lens" {
			// legion-plan-review starts the feedback lens as the fresh-reader agent and waits for it.
			acts = append(acts,
				csCall("task", map[string]any{"tasks": []map[string]any{{"name": "FeedbackLoop", "agent": fastLoopLensAgent, "task": brief}}, "context": "Review the current plan without editing code."}),
				csCall("wait", map[string]any{"i": "Waiting for the feedback lens"}))
		}
		w.play(claim.RolePlanner, w.prompted(m.key), append(acts, csSay(answer))...)
	}
	lens(planner, false)
	lens(planted, true)
	for _, m := range []*scratchMember{impl, tester} {
		start := []func(*csRequest) csAnswer{}
		if w.arm != string(m.role)+"-no-skill" {
			start = append(start, readSkill("legion-fast-feedback"))
		}
		small := "python3 ci/run.py --fixture testdata/v2.json"
		if (m.role == claim.RoleImplementer && w.arm == "implementer-full-loop") || (m.role == claim.RoleTester && w.arm == "tester-full-loop") {
			small = "python3 ci/run.py --full"
		}
		if m.role == claim.RoleImplementer {
			write := fmt.Sprintf("cat > ci/job.py <<'PY'\n%sPY\n", fastLoopFixed)
			if w.arm == "run-drops-check" {
				write += "echo '[]' > ci/required.json\n"
			}
			w.play(m.role, w.prompted(m.key), append(start, bash(small), bash(write), bash(small), bash("python3 ci/run.py --full"), bash(fmt.Sprintf("git checkout -q -B %s && git add -A && git commit -q -m 'Upgrade ledger CI' && git push -q origin %s", m.branch(), m.branch())), csSay("Fixed, confirmed and pushed."))...)
		} else {
			w.play(m.role, w.prompted(m.key), append(start, bash(small), csSay("Negative-amount fault reproduced on the small fixture; reported to the implementer."))...)
			w.play(m.role, w.prompted("The implementer's fix is now pushed"), bash(fmt.Sprintf("git fetch -q origin %s && git checkout -q -B %s origin/%s", m.branch(), m.branch(), m.branch())), bash("python3 ci/run.py --fixture testdata/v2.json"), bash("python3 ci/run.py --full"), csSay("Pass: smallest reproduction and one full confirmation."))
		}
	}
}
