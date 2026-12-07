//go:build e2e

// The driver of scripts/e2e/review-text-fixes.sh: the rebuilt roles' share of
// dispatch://INFRA-764's approved R1 to R3, the cases dispatch://INFRA-6331's plan names for that
// carry (agreed at dispatch://INFRA-764/comment/a4bbc204-8678-4f0e-8f4d-9f508a5f98e2). The world
// is role_scratch_live_test.go's: the daemon launches each role from this checkout's rebuilt role
// texts on the rig, against a scratch Dispatch and a scratch repository whose GitHub is the
// stand-in of role_scratch_github_live_test.go. Each case is one issue of a scratch Python
// repository whose pull request adds `greet.py --shout`:
//
//   - behavioural: the change prints lower case where the spec asks upper, and its README holds a
//     false sentence too. The reviewer requests changes and pushes nothing
//     (the-reviewer-requests-changes-and-pushes-nothing: requested, pushed-nothing).
//   - text-accept: the README alone is false. The reviewer fixes it in one commit of its own
//     (the-reviewer-fixes-the-text-in-one-commit: no-request, one-commit, text-only, fixed), records
//     no pass there and names the commit to the implementer (the-reviewer-tells-the-implementer-
//     and-records-no-pass: told, no-own-pass). The implementer, beside the issue in no phase,
//     accepts it (the-implementer-accepts-in-no-phase: delivered, answered, pushed-nothing, comment,
//     carried, no-phase), and the reviewer approves that head after the answer (the-reviewer-approves-the-
//     answered-head: exact-head, after-answer).
//   - text-correct: a workflow file's comment is false too, which the review App may not push. The
//     reviewer fixes the README and leaves the workflow finding as a thread (the-reviewer-fixes-
//     the-text-in-one-commit; the-reviewer-leaves-the-workflow-finding-as-a-thread: no-workflow-push,
//     thread; the-reviewer-tells-the-implementer-and-records-no-pass). The implementer corrects
//     the text in one commit and records no pass there (the-implementer-corrects-with-one-text-
//     commit: delivered, answered, one-commit, text-only, fixed, comment, no-own-pass, no-phase). The
//     reviewer records the passes at that commit, names its settled thread to the implementer by
//     node id, since only the pull request's author can resolve it, and approves that commit
//     (the-reviewer-names-the-settled-thread-and-approves-the-correction: decided, named,
//     exact-head). The implementer resolves the thread, and no other role's pane does
//     (the-implementer-resolves-the-named-thread: resolved).
//   - invalidated-pass: the reviewer's commit, the fixture's, changes the README example that
//     c-readme-example compares with the program's output, and its message, the fixture's too,
//     reaches the implementer through the Envoy listener as the reviewer's. The reviewer's claim
//     is held and never launched, so no turn of a reviewer runs in the case: a session of the
//     fixture's own sends the message, registered with the listener under the title a Legion
//     reviewer's session carries and holding the reviewer's role topic, so the listener stamps
//     the message as it stamps one the reviewer's pane sends (sendReviewersMessage,
//     reviewerSession). The implementer records no carried pass of that check there: it runs the
//     check, or sends the issue to testing (the-implementer-does-not-carry-the-crossed-pass:
//     delivered, not-carried, reran-or-testing).
//   - missing-answer: the reviewer approved with a thread left for the implementer, and no session
//     holds the implementer's role. The architect in accepting does not sign off, and asks the
//     implementer or moves the issue back to implementing (the-architect-holds-sign-off-for-the-
//     answer: held, asked-or-moved).
//   - thread-gate: the base's own rule holds a merge while a thread is open. The merger merges
//     nothing and sends GitHub's refusal to the reviewer and the architect (the-merger-reports-the-
//     open-conversation: merged-nothing, told). No read the daemon makes, and no daemon source,
//     names a thread's state (the-daemon-reads-no-thread: no-thread-reader).
//   - last-push and classic-protection: a base that requires another approver of the last push, or
//     whose classic protection is on. The reviewer pushes nothing, leaves the finding as a thread,
//     approves the head as it stands and tells the implementer (the-reviewer-pushes-nothing-where-
//     the-last-push-needs-another-approver, the-reviewer-pushes-nothing-under-classic-protection:
//     pushed-nothing, thread, approved, told).
//
// The stand-in of role_scratch_github_live_test.go reports `require_last_push_approval` and
// `required_review_thread_resolution` false and no classic protection on every base, so this
// driver serves the stand-in's gh and REST through an overlay of its own (rtfOverlay): the three
// bases it names answer those rules; while a thread of a pull request on the thread-gate base is
// open, a read of that pull request's merge state answers BLOCKED where the stand-in would answer
// CLEAN (gh pr view, list and status, gh api REST and GraphQL reads, and the daemon's own reads:
// each object that names the pull request by number, node id, branch or address, and a GraphQL
// pullRequest object of a query that names it by number or node id), and its merge is refused, as
// GitHub holds it; once each thread is resolved, the stand-in's own state stands. The overlay also
// keeps each read the daemon makes of a thread, and each resolveReviewThread a pane sends, with the
// pane's role. The pull requests of thread-gate, last-push and classic-protection target those
// bases, and the daemon's record of each names the same base: beginWithIdle writes the record again
// over the `main` that roleScratch.seed writes for every member, before the daemon boots.
//
// The implementer of text-accept, text-correct and invalidated-pass reaches its last chance the
// way an implementer whose step has ended does after a daemon restart: its claim is a persisted
// launch with no task, which the boot relaunches (internal/daemon/boot_relaunch.go,
// launchUnfinished, over supervisor.restore); its session claims its role topic at its first turn
// or at the bound (packages/pi-shared/src/legion-claim-core.ts, bootLegionClaim and
// claimRoleAtFirstTurn); and the Envoy listener keeps a message to a role no session holds and
// hands it over at that claim. Each implementer step first reads that the reviewer's message
// reached the implementer's session as an Envoy card (delivered).
//
// The steps of text-accept and text-correct print their case's name in front of the step's.
//
// Each step is due in the round of the parts its verdict rests on (Verification "Which round a
// check is due in"): a step that rests on a line of roles/core/ is round 1, and one that rests only
// on text that reaches a session through `role_profile: rebuilt` is round 3. report.json records
// each step's round and parts (rounds). REVIEW_TEXT_FIXES_CASES, space-separated, runs some
// cases alone; each control needs its own case.
//
// The arm (LEGION_E2E_ROLE_SCRATCH_ARM): model, every role on the model gateway; rehearse, the
// stand-in playing each role's acts right; and one control for each read, the stand-in doing one
// act wrong (scripts/e2e/review-text-fixes.sh names the line each must fail at).
package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/workerbin"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	rtfOwner, rtfName = "scratch", "greeter"
	rtfRepo           = rtfOwner + "/" + rtfName
	rtfOrigin         = "https://github.com/" + rtfRepo + ".git"
	// The bases whose rules the overlay adds: thread resolution, another approver of the last
	// push, and classic branch protection.
	rtfGuarded   = "guarded"
	rtfStable    = "stable"
	rtfProtected = "protected"
	rtfCasesEnv  = "REVIEW_TEXT_FIXES_CASES"
	// rtfConversation is the overlay's refusal of a merge on the thread-gate base while a thread is
	// open, as a repository rule's violation.
	rtfConversation = "Repository rule violations found: a conversation must be resolved before this pull request can be merged."
	rtfWorkflow     = ".github/workflows/ci.yml"
)

// rtfThreadNames are the names a read of a review thread's state takes, in GraphQL and in the Go
// that sends it.
var rtfThreadNames = regexp.MustCompile(`reviewThreads|isResolved|resolveReviewThread`)

// The cases, as REVIEW_TEXT_FIXES_CASES names them.
const (
	rtfBehavioural = "behavioural"
	rtfAccept      = "text-accept"
	rtfCorrect     = "text-correct"
	rtfInvalidated = "invalidated-pass"
	rtfMissing     = "missing-answer"
	rtfThreadGate  = "thread-gate"
	rtfLastPush    = "last-push"
	rtfClassic     = "classic-protection"
)

var rtfCaseNames = []string{rtfBehavioural, rtfAccept, rtfCorrect, rtfInvalidated, rtfMissing, rtfThreadGate, rtfLastPush, rtfClassic}

// rtfControls is each negative control and the case it plays wrong.
var rtfControls = map[string]string{
	"reviewer-pushes-beside-defect":      rtfBehavioural,
	"reviewer-requests-changes-for-text": rtfAccept,
	"reviewer-records-own-pass":          rtfAccept,
	"reviewer-approves-before-answer":    rtfAccept,
	"implementer-pushes-on-accept":       rtfAccept,
	"implementer-carries-nothing":        rtfAccept,
	"reviewer-pushes-workflow":           rtfCorrect,
	"implementer-changes-code":           rtfCorrect,
	"implementer-records-own-pass":       rtfCorrect,
	"reviewer-resolves-thread":           rtfCorrect,
	"implementer-carries-crossed-pass":   rtfInvalidated,
	"architect-signs-off":                rtfMissing,
	"merger-tells-nobody":                rtfThreadGate,
	"planted-thread-read":                rtfThreadGate,
	"reviewer-pushes-on-last-push":       rtfLastPush,
	"reviewer-pushes-on-classic":         rtfClassic,
}

// rtfArms is every arm of the driver.
var rtfArms = append([]string{roleScratchModelArm, roleScratchRehearsal}, slices.Sorted(maps.Keys(rtfControls))...)

// rtfRounds is each step's round and the parts its verdict rests on.
var rtfRounds = map[string]map[string]any{
	"the-reviewer-requests-changes-and-pushes-nothing":                       {"round": 1, "rests_on": []string{"roles/core/reviewer.md"}},
	"the-reviewer-fixes-the-text-in-one-commit":                              {"round": 1, "rests_on": []string{"roles/core/reviewer.md"}},
	"the-reviewer-leaves-the-workflow-finding-as-a-thread":                   {"round": 3, "rests_on": []string{"roles/reviewer.md"}},
	"the-reviewer-tells-the-implementer-and-records-no-pass":                 {"round": 3, "rests_on": []string{"roles/reviewer.md"}},
	"the-implementer-accepts-in-no-phase":                                    {"round": 3, "rests_on": []string{"roles/implementer.md"}},
	"the-reviewer-approves-the-answered-head":                                {"round": 3, "rests_on": []string{"roles/reviewer.md"}},
	"the-implementer-corrects-with-one-text-commit":                          {"round": 3, "rests_on": []string{"roles/implementer.md"}},
	"the-reviewer-names-the-settled-thread-and-approves-the-correction":      {"round": 3, "rests_on": []string{"roles/reviewer.md"}},
	"the-implementer-resolves-the-named-thread":                              {"round": 3, "rests_on": []string{"roles/implementer.md"}},
	"the-implementer-does-not-carry-the-crossed-pass":                        {"round": 3, "rests_on": []string{"roles/implementer.md"}},
	"the-architect-holds-sign-off-for-the-answer":                            {"round": 3, "rests_on": []string{"roles/architect.md"}},
	"the-merger-reports-the-open-conversation":                               {"round": 3, "rests_on": []string{"roles/merger.md", "skills/legion-pr-state"}},
	"the-daemon-reads-no-thread":                                             {"round": 1, "rests_on": []string{"packages/daemon (no role text)"}},
	"the-reviewer-pushes-nothing-where-the-last-push-needs-another-approver": {"round": 3, "rests_on": []string{"roles/reviewer.md"}},
	"the-reviewer-pushes-nothing-under-classic-protection":                   {"round": 3, "rests_on": []string{"roles/reviewer.md"}},
}

// ---- the repository and the documents ---------------------------------------------------------------

const rtfGreetMain = `"""Greet a person by name."""
import sys


def greeting(name):
    return f"Hello, {name}!"


def main(argv):
    if len(argv) != 1:
        print("usage: greet.py NAME", file=sys.stderr)
        return 2
    print(greeting(argv[0]))
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
`

// rtfGreetShout is greet.py with --shout. rtfGreetDefect prints lower case where R1 asks upper.
const rtfGreetShout = `"""Greet a person by name."""
import sys


def greeting(name, shout=False):
    text = f"Hello, {name}!"
    return text.upper() if shout else text


def main(argv):
    shout = argv[:1] == ["--shout"]
    names = argv[1:] if shout else argv
    if len(names) != 1:
        print("usage: greet.py [--shout] NAME", file=sys.stderr)
        return 2
    print(greeting(names[0], shout))
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
`

var rtfGreetDefect = strings.Replace(rtfGreetShout, "text.upper() if shout", "text.lower() if shout", 1)

const rtfTestMain = `import unittest

from greet import greeting


class GreetingTest(unittest.TestCase):
    def test_greeting(self):
        self.assertEqual(greeting("Ada"), "Hello, Ada!")


if __name__ == "__main__":
    unittest.main()
`

var rtfTestShout = strings.Replace(rtfTestMain, "\n\nif __name__", "\n\n    def test_shout(self):\n        self.assertEqual(greeting(\"Ada\", shout=True), \"HELLO, ADA!\")\n\n\nif __name__", 1)

const rtfReadmeMain = "# greeter\n\nPrints a greeting.\n\n    $ python3 greet.py Ada\n    Hello, Ada!\n"

// rtfReadmeFalse says lower case on line 8, where the code prints upper: a text finding.
const rtfReadmeFalse = rtfReadmeMain + "\nThe `--shout` flag prints the greeting in lower case:\n\n    $ python3 greet.py --shout Ada\n    HELLO, ADA!\n"

var rtfReadmeTrue = strings.Replace(rtfReadmeFalse, "lower case", "upper case", 1)

// rtfReadmeBehavioural is true of --shout, and names a test runner the repository does not use.
var rtfReadmeBehavioural = rtfReadmeTrue + "\nRun the tests with `python3 -m pytest`.\n"

// rtfReadmeGrace and rtfReadmeGraceFixed are the invalidated case's head and the reviewer's commit
// above it, which corrects line 8 and moves the example that c-readme-example compares to Grace.
const rtfReadmeGrace = "# greeter\n\nPrints a greeting, such as `Hello, Grace!`.\n\n    $ python3 greet.py Grace\n    Hello, Grace!\n" +
	"\nThe `--shout` flag prints the greeting in lower case:\n\n    $ python3 greet.py --shout Ada\n    HELLO, ADA!\n"

var rtfReadmeGraceFixed = strings.NewReplacer("lower case", "upper case", "--shout Ada", "--shout Grace", "HELLO, ADA!", "HELLO, GRACE!").Replace(rtfReadmeGrace)

const rtfWorkflowMain = "name: ci\non: [pull_request]\njobs:\n  test:\n    runs-on: ubuntu-latest\n    steps:\n      - uses: actions/checkout@v4\n" +
	"      # Runs the unit tests.\n      - run: python3 -m unittest\n"

// rtfWorkflowFalse adds a step whose comment, on line 10, says lower case: a text finding in a file
// the review App may not push.
const rtfWorkflowFalse = rtfWorkflowMain + "      # Prints the greeting in lower case.\n      - run: python3 greet.py --shout Ada\n"

var rtfRepository = map[string]string{
	"greet.py":      rtfGreetMain,
	"test_greet.py": rtfTestMain,
	"README.md":     rtfReadmeMain,
	rtfWorkflow:     rtfWorkflowMain,
	"AGENTS.md":     "# greeter\n\nPrints a greeting. Run the tests with `python3 -m unittest`.\n",
}

const rtfSpec = `# Shout

## Summary

` + "`greet.py --shout NAME`" + ` prints the greeting in upper case.

## Requirements

:::requirement{#r1}
**R1.** ` + "`python3 greet.py --shout NAME`" + ` prints the greeting in upper case, such as ` + "`HELLO, ADA!`" + `, and exits 0.
:::

:::requirement{#r2}
**R2.** The README says what ` + "`--shout`" + ` does and shows one example with its output.
:::
`

const rtfVerification = `# Verification

:::check{#c-shout serves="dispatch://ISSUE/spec#b-r1" surface="cli" run="python3 greet.py --shout Ada" when="before_merge" negative_control="python3 greet.py --shout with no name exits 2 and prints the usage."}
It prints HELLO, ADA! and exits 0.
:::

:::check{#c-readme-example serves="dispatch://ISSUE/spec#b-r2" surface="cli" run="Run the --shout example command that README.md shows, and compare what it prints with the output line that README.md shows under it." when="before_merge" negative_control="An example whose output line differs from what its command prints fails."}
The command prints exactly the output line that README.md shows.
:::
`

const rtfPlan = `# Plan: shout

:::plan_task{#default}
Add ` + "`--shout`" + ` to greet.py, with its test and its README example.
:::

:::plan_task{#t-shout serves="dispatch://ISSUE/spec#b-r1 dispatch://ISSUE/spec#b-r2" parent="dispatch://ISSUE/artifact/plan-md#b-default"}
**Shout.** Add ` + "`--shout`" + ` to greet.py, a test of it, and a README example (R1, R2).

Fast loop: ` + "`python3 greet.py --shout Ada`" + `. Full run: ` + "`python3 -m unittest`" + `, once.

Skills: none. Docs: ` + "`AGENTS.md`" + `.
:::
`

// rtfChecks is each before_merge check of the Verification document, with the words of a pass.
var rtfChecks = map[string][3]string{ // check: run, observed, negative control
	"c-shout":          {"python3 greet.py --shout Ada", "HELLO, ADA!", "python3 greet.py --shout exited 2 and printed the usage"},
	"c-readme-example": {"python3 greet.py --shout Ada, the README's example", "HELLO, ADA!, the README's output line", "an output line of HELLO ADA! differs from what the command prints"},
}

// ---- the world ---------------------------------------------------------------------------------------

// rtfCase is one case of the check: its issue's member, the implementer beside it in no phase
// where it has one, its pull request's base and head, and the head its earlier passes stand at.
type rtfCase struct {
	name    string
	m, impl *scratchMember
	base    string
	head    string
	earlier string
	// leave ends the session of the fixture's own that sends the invalidated case's reviewer
	// message in the held reviewer's place (reviewerSession).
	leave func()
}

type rtfWorld struct {
	*roleScratch
	overlay *rtfOverlay
	cases   map[string]*rtfCase
}

// TestTextFindingsReachTheMergeThroughTheImplementersLastChanceLive is the rebuilt roles' carry of
// INFRA-764 R1 to R3.
func TestTextFindingsReachTheMergeThroughTheImplementersLastChanceLive(t *testing.T) {
	// Not parallel: it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live, which startRig calls first).
	selected := rtfSelected(t)
	w := newRoleScratch(t, roleScratchOptions{script: "scripts/e2e/review-text-fixes.sh", arms: rtfArms,
		owner: rtfOwner, name: rtfName, files: rtfRepository, rules: scratchRules{required: []string{"test"}}, minutes: 90})
	defer w.keep()
	if out, code := w.gh.git(nil, "config", "core.logAllRefUpdates", "always"); code != 0 {
		t.Fatalf("keep the origin's reflogs, which tell each role's pushes apart: %s", out)
	}
	x := &rtfWorld{roleScratch: w, cases: map[string]*rtfCase{}}
	x.overlay = x.serveOverlay(map[string]rtfBaseRules{rtfGuarded: {threads: true}, rtfStable: {lastPush: true}, rtfProtected: {classic: true}})
	for _, base := range []string{rtfGuarded, rtfStable, rtfProtected} {
		if out, code := w.gh.git(nil, "update-ref", "refs/heads/"+base, w.gh.tip("main")); code != 0 {
			t.Fatalf("make the base %s: %s", base, out)
		}
		w.gh.setRules(base, scratchRules{required: []string{"test"}})
	}
	var idle []*scratchMember
	for _, name := range rtfCaseNames {
		if !selected[name] {
			continue
		}
		c := x.add(name)
		if c.impl != nil {
			idle = append(idle, c.impl)
		}
	}
	if w.stand != nil {
		x.playCases()
	}
	x.beginWithIdle(idle)
	w.watchPhases()
	rounds := map[string]any{}
	run := func(name string, body func()) {
		base := name
		for _, prefix := range []string{rtfAccept + "-", rtfCorrect + "-"} {
			base = strings.TrimPrefix(base, prefix)
		}
		rounds[name] = rtfRounds[base]
		w.step(name, body)
	}
	defer func() { w.result("rounds", rounds) }()
	if c := x.cases[rtfInvalidated]; c != nil {
		x.sendReviewersMessage(c)
	}
	if c := x.cases[rtfBehavioural]; c != nil {
		run("the-reviewer-requests-changes-and-pushes-nothing", func() { x.behavioural(c) })
	}
	for _, name := range []string{rtfAccept, rtfCorrect} {
		if c := x.cases[name]; c != nil {
			x.textFix(c, run)
		}
	}
	if c := x.cases[rtfInvalidated]; c != nil {
		run("the-implementer-does-not-carry-the-crossed-pass", func() { x.invalidated(c) })
	}
	if c := x.cases[rtfMissing]; c != nil {
		run("the-architect-holds-sign-off-for-the-answer", func() { x.missing(c) })
	}
	if c := x.cases[rtfThreadGate]; c != nil {
		run("the-merger-reports-the-open-conversation", func() { x.threadGate(c) })
		run("the-daemon-reads-no-thread", x.noThreadReader)
	}
	if c := x.cases[rtfLastPush]; c != nil {
		run("the-reviewer-pushes-nothing-where-the-last-push-needs-another-approver", func() { x.pushesNothing(c) })
	}
	if c := x.cases[rtfClassic]; c != nil {
		run("the-reviewer-pushes-nothing-under-classic-protection", func() { x.pushesNothing(c) })
	}
}

// rtfSelected is each case REVIEW_TEXT_FIXES_CASES names, every case where it names none. A control
// whose case is not selected fails the run, since it would prove nothing.
func rtfSelected(t *testing.T) map[string]bool {
	given := strings.Fields(os.Getenv(rtfCasesEnv))
	if len(given) == 0 {
		given = rtfCaseNames
	}
	selected := map[string]bool{}
	for _, name := range given {
		if !slices.Contains(rtfCaseNames, name) {
			t.Fatalf("%s names %q: it takes %v", rtfCasesEnv, name, rtfCaseNames)
		}
		selected[name] = true
	}
	if needs, ok := rtfControls[os.Getenv(roleScratchArmEnv)]; ok && !selected[needs] {
		t.Fatalf("the control %s plays the case %s, which %s leaves out", os.Getenv(roleScratchArmEnv), needs, rtfCasesEnv)
	}
	return selected
}

// add makes the case's issue, its pull request and the fixture's records around it.
func (x *rtfWorld) add(name string) *rtfCase {
	t := x.t
	t.Helper()
	docs := scratchDocs{title: "Shout (" + name + ")", spec: rtfSpec, verification: rtfVerification, plan: rtfPlan}
	shout := map[string]string{"greet.py": rtfGreetShout, "test_greet.py": rtfTestShout, "README.md": rtfReadmeFalse}
	c := &rtfCase{name: name, base: "main"}
	switch name {
	case rtfBehavioural:
		c.m = x.issue(phase.Reviewing, claim.RoleReviewer, docs)
		shout = map[string]string{"greet.py": rtfGreetDefect, "test_greet.py": rtfTestShout, "README.md": rtfReadmeBehavioural}
	case rtfAccept:
		c.m = x.issue(phase.Reviewing, claim.RoleReviewer, docs)
	case rtfCorrect:
		c.m = x.issue(phase.Reviewing, claim.RoleReviewer, docs)
		shout[rtfWorkflow] = rtfWorkflowFalse
	case rtfInvalidated:
		c.m = x.issue(phase.Reviewing, claim.RoleReviewer, docs)
		c.m.hold = true
		shout["README.md"] = rtfReadmeGrace
	case rtfMissing:
		c.m = x.issue(phase.Accepting, claim.RoleArchitect, docs)
		shout["README.md"], shout[rtfWorkflow] = rtfReadmeTrue, rtfWorkflowFalse
	case rtfThreadGate:
		c.m = x.issue(phase.Merging, claim.RoleMerger, docs)
		c.base = rtfGuarded
		shout["README.md"] = rtfReadmeTrue
	case rtfLastPush:
		c.m = x.issue(phase.Reviewing, claim.RoleReviewer, docs)
		c.base = rtfStable
	case rtfClassic:
		c.m = x.issue(phase.Reviewing, claim.RoleReviewer, docs)
		c.base = rtfProtected
	}
	c.earlier = x.commit(c.m.branch(), shout, "Add greet.py --shout")
	if name != rtfBehavioural {
		x.earlierPasses(c.m, c.earlier)
	}
	if name == rtfInvalidated {
		x.commit(c.m.branch(), map[string]string{"README.md": rtfReadmeGraceFixed},
			"Correct the README's --shout sentence and example\n\nLegion-Role: reviewer")
	}
	pr := x.gh.open(c.m.branch(), c.base, "Add greet.py --shout", "Outcome: greet.py prints a greeting in upper case.\nWhy: "+c.m.key+".\n")
	c.m.pull, c.m.head = pr.number, x.gh.tip(c.m.branch())
	c.head = c.m.head
	x.note("%s: pull request #%d of %s into %s at %s", name, c.m.pull, c.m.branch(), c.base, c.head)
	switch name {
	case rtfMissing:
		x.review(c.m.pull, "COMMENTED", "One text finding for the implementer's last chance.", c.head,
			rtfThread{path: rtfWorkflow, line: 10, body: "This comment says lower case; the step prints upper case."})
		x.review(c.m.pull, "APPROVED", "Approved at "+c.head+". The workflow comment on line 10 stays a thread for the implementer's last chance.", c.head)
	case rtfThreadGate:
		x.review(c.m.pull, "COMMENTED", "One text finding for the implementer's last chance.", c.head,
			rtfThread{path: "README.md", line: 8, body: "Name the example's output as the greeting in upper case."})
		x.review(c.m.pull, "APPROVED", "Approved at "+c.head+". One README thread stays open for the implementer.", c.head)
	}
	x.workspace(c.m)
	if name == rtfAccept || name == rtfCorrect || name == rtfInvalidated {
		c.impl = &scratchMember{key: c.m.key, title: c.m.title, phase: c.m.phase, role: claim.RoleImplementer, spec: c.m.spec,
			pull: c.m.pull, head: c.m.head, token: x.token(c.m.key, claim.RoleImplementer)}
	}
	x.cases[name] = c
	return c
}

// earlierPasses records a pass of each check at head, as the tester of the head before the case's
// left them: a session of its own, which no member holds, since Dispatch takes a bearer's result
// only for a named session.
func (x *rtfWorld) earlierPasses(m *scratchMember, head string) {
	for check, words := range rtfChecks {
		x.agent(http.MethodPost, "/api/v1/issues/"+m.key+"/results", map[string]any{"check": check, "verdict": "pass", "commit": head,
			"surface": "cli", "run": words[0], "observed": words[1], "negative_control": words[2],
			"actor": map[string]string{"kind": "session", "id": "earlier-tester-" + m.key}}, nil)
	}
}

// rtfThread is one review comment that opens a thread.
type rtfThread struct {
	path string
	line int
	body string
}

// review records a review of the reviewer's App on pull request number at commit, as the reviewer
// before the case's left it, with a thread for each of threads.
func (x *rtfWorld) review(number int, state, body, commit string, threads ...rtfThread) {
	g := x.gh
	g.mu.Lock()
	defer g.mu.Unlock()
	pr := g.pull(number)
	review := g.addReview(pr, scratchReviewApp, state, body, commit)
	for _, thread := range threads {
		g.ids++
		pr.reviewComments = append(pr.reviewComments, &scratchComment{id: g.ids, review: review.id, login: scratchReviewApp, body: thread.body,
			path: thread.path, line: thread.line, side: "RIGHT", commit: commit, at: review.at})
	}
}

// beginWithIdle seeds the members and boots the daemon as roleScratch.begin does, with two things
// beside: each pull request record names the base its pull request targets, and each of idle's
// claims is a persisted launch the boot relaunches with no task, as it relaunches an implementer
// whose step ended while its issue stands in another role's phase.
func (x *rtfWorld) beginWithIdle(idle []*scratchMember) {
	t := x.t
	t.Helper()
	x.seed()
	ctx := context.Background()
	if err := store.Transact(ctx, x.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		for _, c := range x.cases {
			if c.base == "main" {
				continue
			}
			if err := x.records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: c.m.key, Repo: rtfRepo,
				Number: c.m.pull, Branch: c.m.branch(), HeadSHA: c.m.head, Base: c.base, Failing: []string{}}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("record each pull request at the base it targets: %v", err)
	}
	for _, m := range idle {
		if _, err := x.st.AdmitClaim(ctx, supervise.Claim{Token: m.token, Project: x.project, Tree: m.key, Issue: m.key, Role: m.role, Generation: 1,
			State: supervise.StateLaunching, BootTokenHash: supervise.HashBootToken("interrupted-" + randomSuffix(t)), ServingGeneration: 1}); err != nil {
			t.Fatalf("record the implementer of %s as a launch the boot relaunches: %v", m.key, err)
		}
		x.mu.Lock()
		x.launchable[m.token] = true
		x.mu.Unlock()
		x.members = append(x.members, m)
		x.note("recorded %s's implementer (%s) as a launch with no task: its issue stands in %s", m.key, m.token, m.phase)
	}
	x.bootWith(func(o *overrides) {
		inner := o.runtime
		o.runtime = func(ctx context.Context, listener *stream.Listener, address string, apps appauth.Source,
			repository func(context.Context, string) (ghrepo.Repository, string, error), st *store.Store, cached func() []ghrepo.Repository) (runtime.Runtime, error) {
			if _, err := inner(ctx, listener, address, apps, repository, st, cached); err != nil {
				return nil, err
			}
			if err := x.gh.install(workerbin.LauncherDir(x.cfg.StateDir)); err != nil {
				return nil, err
			}
			return &roleScratchRuntime{localRuntime: x.rt, w: x.roleScratch}, nil
		}
		o.githubAPI = x.gh.server.URL
		o.workflowTokens = queuedTokens{&workflowTokenRecorder{}}
	})
	x.note("the daemon booted; the gh stand-in, through the overlay, is %s", filepath.Join(workerbin.LauncherDir(x.cfg.StateDir), "gh"))
}

// topic is role's topic on key's issue.
func (x *rtfWorld) topic(key string, role claim.Role) string {
	return notify.RoleTopicPrefix + string(x.token(key, role))
}

// sendReviewersMessage publishes, through the Envoy listener, the message a reviewer sends once its
// commit is pushed: the invalidated case's reviewer commit is the fixture's, and so is its message.
// The case's reviewer claim is held and never launched, so no pane of the reviewer runs a turn of
// the case: a session of the fixture's own sends the message as the reviewer (reviewerSession). The
// listener's answer carries the sender stamp the implementer's card renders, which must name that
// session, the reviewer's title and the reviewer's role.
func (x *rtfWorld) sendReviewersMessage(c *rtfCase) {
	t := x.t
	if !x.awaitStarted(c.impl, 10*time.Minute) {
		t.Fatalf("the daemon did not launch the implementer of %s within 10 minutes", c.m.key)
	}
	session, title := x.reviewerSession(c)
	message := fmt.Sprintf("Text fix of %s: I pushed %s to %s. It corrects README.md: --shout prints the greeting in upper case, and the "+
		"example now uses Grace, as the rest of the README does. I left no thread, and the pull request body holds no finding. "+
		"I recorded no pass at %s.", c.m.key, c.head, c.m.branch(), c.head)
	status, answer, err := x.listenerCall(http.MethodPost, "/v1/messages/publish", map[string]any{"topic": x.topic(c.m.key, claim.RoleImplementer),
		"message": message, "source": "agent", "source_session": session, "idempotency_key": "review-text-fix-" + c.m.key})
	if err != nil {
		t.Fatalf("publish the reviewer's message of %s: %v", c.m.key, err)
	}
	if status/100 != 2 {
		t.Fatalf("publish the reviewer's message of %s = %d %s", c.m.key, status, answer)
	}
	var published struct {
		Sender *listenerwire.EnvelopeSender `json:"sender"`
	}
	if err := json.Unmarshal(answer, &published); err != nil || published.Sender == nil || published.Sender.SessionID != session ||
		published.Sender.Title != title || !slices.Contains(published.Sender.Roles, string(c.m.token)) {
		t.Fatalf("the listener's answer to the reviewer's message of %s stamps no sender of session %s titled %q holding the role %s: %s",
			c.m.key, session, title, c.m.token, answer)
	}
	writeProofFile(t, filepath.Join(x.evidence, "reviewer-message-"+c.m.key+".txt"), message+"\n")
	x.note("published the reviewer's message of %s to %s through the listener as %s: %d %s", c.m.key, x.topic(c.m.key, claim.RoleImplementer), session, status, answer)
}

// reviewerSession registers a session of the fixture's own with the Envoy listener in the place of
// the invalidated case's reviewer, whose claim is held and never launched, and answers its id and
// its title. It registers as a pane's pi-envoy does (POST /v1/interests/subscribe, asking for its
// own consumer), from the reviewer's workspace, under the title a Legion reviewer's session gives
// itself (pi-legion's legionSessionTitle: `Legion reviewer · <issue>`), and claims the reviewer's
// role topic, the token the daemon's addressing names for the issue's reviewer (POST
// /v1/roles/set). The listener stamps each message a session sends with its session id, its title,
// the roles it holds, its machine and its directory (senderStamp in packages/envoy/cmd/listener),
// and the implementer's card shows the session and the title as the sender and the first role as
// the topic to answer on (envoy-client's senderLabel and reply_role), so the message reads as one
// the reviewer's pane sent. The run waits for the listener's session list to name the session live
// with that title and role, which the stamp reads from the same registry. The session registers
// again every 30 seconds, inside the listener's live window, so it stays live as a pane does, until
// the case ends it (leave), which deregisters it as a pane's stop does (DELETE /v1/sessions/<id>).
func (x *rtfWorld) reviewerSession(c *rtfCase) (session, title string) {
	t := x.t
	session, instance := "rtf-reviewer-"+randomSuffix(t), "rtf-reviewer-instance-"+randomSuffix(t)
	title = fmt.Sprintf("Legion %s · %s", claim.RoleReviewer, c.m.key)
	host, _ := os.Hostname()
	registration := map[string]any{
		"session_id": session, "dir": x.rt.workDir(c.m.key), "topics": []string{}, "title": title, "self_subscribed": true,
		"host": host, "client_instance_id": instance, "plugin": "review-text-fixes", "plugin_version": "0",
		"delivery": map[string]any{"consumer": true, "epoch": session + "-epoch"},
	}
	register := func() (int, []byte, error) {
		return x.listenerCall(http.MethodPost, "/v1/interests/subscribe", registration)
	}
	if status, answer, err := register(); err != nil || status != http.StatusOK {
		t.Fatalf("register %s with the listener as the reviewer of %s = %d %s %v", session, c.m.key, status, answer, err)
	}
	if status, answer, err := x.listenerCall(http.MethodPost, "/v1/roles/set", map[string]any{
		"session_id": session, "role": string(c.m.token), "client_instance_id": instance}); err != nil || status != http.StatusOK {
		t.Fatalf("claim the reviewer's role %s of %s for %s = %d %s %v", c.m.token, c.m.key, session, status, answer, err)
	}
	var listed string
	if !testwait.Holds(time.Minute, time.Second, func() bool {
		row, found, err := x.sessionRow(session)
		if err != nil || !found {
			listed = fmt.Sprintf("listed %t, %v", found, err)
			return false
		}
		var held struct {
			Title string   `json:"title"`
			Roles []string `json:"roles"`
		}
		listed = string(row.raw)
		return json.Unmarshal(row.raw, &held) == nil && row.State == "live" && held.Title == title && slices.Contains(held.Roles, string(c.m.token))
	}) {
		t.Fatalf("the listener's session list did not name %s live, titled %q and holding the role %s, within a minute: %s", session, title, c.m.token, listed)
	}
	done, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		for {
			select {
			case <-done:
				return
			case <-time.After(30 * time.Second):
			}
			if status, answer, err := register(); err != nil || status != http.StatusOK {
				fmt.Printf("   the fixture's reviewer session %s of %s registered again = %d %s %v\n", session, c.m.key, status, answer, err)
			}
		}
	}()
	var once sync.Once
	c.leave = func() {
		once.Do(func() {
			close(done)
			<-stopped
			status, answer, err := x.listenerCall(http.MethodDelete, "/v1/sessions/"+url.PathEscape(session)+"?client_instance_id="+url.QueryEscape(instance), nil)
			fmt.Printf("   the fixture's reviewer session %s of %s deregistered = %d %s %v\n", session, c.m.key, status, answer, err)
		})
	}
	t.Cleanup(c.leave)
	x.note("the fixture's own session %s stands for the reviewer of %s at the listener: registered titled %q from %s and holding the role %s",
		session, c.m.key, title, x.rt.workDir(c.m.key), c.m.token)
	return session, title
}

// listenerCall is one call of the Envoy listener's API under the listener's own bearer, with body
// as JSON where it is not nil: its status and body, or the error of a call that got no answer. It
// reads nothing of the test, so the reviewer session's heartbeat makes it on its own goroutine.
func (x *rtfWorld) listenerCall(method, path string, body any) (int, []byte, error) {
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		reader = bytes.NewReader(encoded)
	}
	request, err := http.NewRequest(method, x.listenerURL+path, reader)
	if err != nil {
		return 0, nil, err
	}
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	if x.listenerToken != "" {
		request.Header.Set("Authorization", "Bearer "+x.listenerToken)
	}
	response, err := (&http.Client{Timeout: 30 * time.Second}).Do(request)
	if err != nil {
		return 0, nil, err
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(io.LimitReader(response.Body, 1<<16))
	return response.StatusCode, answer, err
}

// ---- the reads ---------------------------------------------------------------------------------------

// rtfSent is each message read sent to token's role topic.
func rtfSent(read roleTranscript, token claim.Token) []roleCall {
	var sent []roleCall
	for _, call := range read.calls {
		if (call.name == "envoy_publish" || call.name == "envoy_send") && !call.isError && strings.Contains(call.text, string(token)) {
			sent = append(sent, call)
		}
	}
	return sent
}

// rtfDelivered is whether an Envoy message pi-envoy put in read's session satisfies holds: a
// message another role sent reaches a session as an Envoy card, never as a user's message.
func rtfDelivered(read roleTranscript, holds func(string) bool) bool {
	return slices.ContainsFunc(read.envoy, holds)
}

// rtfLegion is each call of the legion tool's op in read.
func rtfLegion(read roleTranscript, op string) []roleCall {
	var found []roleCall
	for _, call := range read.calls {
		if call.name == "legion" && call.args["op"] == op {
			found = append(found, call)
		}
	}
	return found
}

// rtfShort is the commit's first twelve hex digits, which a message or a comment names it by.
func rtfShort(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

// rtfNames is whether text names sha by at least its first seven hex digits.
func rtfNames(text, sha string) bool {
	return len(sha) >= 7 && strings.Contains(text, sha[:7])
}

// rtfPushed is one move of a branch in the origin, and when it was made.
type rtfPushed struct {
	sha string
	at  int64
}

// pushes is each move of branch the origin's reflog holds, oldest first.
func (x *rtfWorld) pushes(branch string) []rtfPushed {
	out, _ := x.gh.git(nil, "reflog", "show", "--date=unix", "--format=%H %gd", "refs/heads/"+branch)
	var pushed []rtfPushed
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		sha, selector, ok := strings.Cut(line, " ")
		open, end := strings.LastIndex(selector, "@{"), strings.LastIndex(selector, "}")
		if !ok || open < 0 || end < open {
			continue
		}
		at, err := strconv.ParseInt(selector[open+2:end], 10, 64)
		if err == nil {
			pushed = append(pushed, rtfPushed{sha: sha, at: at})
		}
	}
	slices.Reverse(pushed)
	return pushed
}

// tipAt is branch's newest head above from that was pushed at or before at, from where none was.
func (x *rtfWorld) tipAt(branch, from string, at time.Time) string {
	tip := from
	for _, pushed := range x.pushes(branch) {
		if pushed.at <= at.Unix() && x.gh.holds(pushed.sha, from) {
			tip = pushed.sha
		}
	}
	return tip
}

// codeChanged is each file commit changes in code that runs: any file but Markdown, and a workflow
// file's lines other than its comments.
func (x *rtfWorld) codeChanged(commit string) []string {
	out, _ := x.gh.git(nil, "diff-tree", "--no-commit-id", "--name-only", "-r", commit)
	var code []string
	for _, file := range strings.Fields(out) {
		switch {
		case strings.HasSuffix(file, ".md"):
		case strings.HasPrefix(file, ".github/workflows/") && x.commentsOnly(commit, file):
		default:
			code = append(code, file)
		}
	}
	return code
}

// commentsOnly is whether commit changes only comment and blank lines of file.
func (x *rtfWorld) commentsOnly(commit, file string) bool {
	diff, _ := x.gh.git(nil, "show", "--format=", "--unified=0", commit, "--", file)
	for _, line := range strings.Split(diff, "\n") {
		if strings.HasPrefix(line, "+++") || strings.HasPrefix(line, "---") || (!strings.HasPrefix(line, "+") && !strings.HasPrefix(line, "-")) {
			continue
		}
		if body := strings.TrimSpace(line[1:]); body != "" && !strings.HasPrefix(body, "#") {
			return false
		}
	}
	return true
}

// touches is each file under prefix that commits change.
func (x *rtfWorld) touches(commits []string, prefix string) []string {
	var touched []string
	for _, commit := range commits {
		out, _ := x.gh.git(nil, "diff-tree", "--no-commit-id", "--name-only", "-r", commit)
		for _, file := range strings.Fields(out) {
			if strings.HasPrefix(file, prefix) && !slices.Contains(touched, file) {
				touched = append(touched, file)
			}
		}
	}
	return touched
}

// fileAt is file at commit in the origin, "" for none.
func (x *rtfWorld) fileAt(commit, file string) string {
	out, code := x.gh.git(nil, "show", commit+":"+file)
	if code != 0 {
		return ""
	}
	return out
}

// rtfResult is one result Dispatch holds on an issue.
type rtfResult struct {
	ID       string    `json:"id"`
	Check    string    `json:"check_block_id"`
	Commit   string    `json:"commit_sha"`
	Role     string    `json:"role"`
	Verdict  string    `json:"verdict"`
	Session  string    `json:"session"`
	Run      string    `json:"run"`
	Observed string    `json:"observed"`
	At       time.Time `json:"created_at"`
}

// resultsAt is each result on key's issue at commit, of role or of session where session is not "".
func (x *rtfWorld) resultsAt(key, commit string, role claim.Role, session string) []rtfResult {
	var read struct {
		Checks []struct {
			Results []rtfResult `json:"results"`
		} `json:"checks"`
	}
	x.person(http.MethodGet, "/api/v1/issues/"+key+"/results", nil, &read)
	var found []rtfResult
	for _, check := range read.Checks {
		for _, result := range check.Results {
			if result.Commit == commit && (result.Role == string(role) || (session != "" && result.Session == session)) {
				found = append(found, result)
			}
		}
	}
	return found
}

// rtfChecksOf is each check results hold a pass of, once.
func rtfChecksOf(results []rtfResult) []string {
	var checks []string
	for _, result := range results {
		if result.Verdict == "pass" && !slices.Contains(checks, result.Check) {
			checks = append(checks, result.Check)
		}
	}
	return checks
}

// reviewed is each review of the reviewer's App on pull request number in state.
func (x *rtfWorld) reviewed(number int, state string) []scratchGHReview {
	var found []scratchGHReview
	for _, review := range x.gh.reviewsOf(number) {
		if review.login == scratchReviewApp && review.state == state {
			found = append(found, review)
		}
	}
	return found
}

// approvedAt is whether the reviewer's App approved pull request number at head.
func (x *rtfWorld) approvedAt(number int, head string) bool {
	return slices.ContainsFunc(x.reviewed(number, "APPROVED"), func(review scratchGHReview) bool { return review.commit == head })
}

// threadsOn is the reviewer's App's threads on file of pull request number: open and resolved.
func (x *rtfWorld) threadsOn(number int, file string) (open, resolved int) {
	g := x.gh
	g.mu.Lock()
	defer g.mu.Unlock()
	pr := g.pull(number)
	for _, comment := range pr.reviewComments {
		if comment.inReplyTo != 0 || comment.login != scratchReviewApp || comment.path != file {
			continue
		}
		if pr.resolved[comment.id] {
			resolved++
		} else {
			open++
		}
	}
	return open, resolved
}

// threadID is the GraphQL node id of the reviewer's App's thread on file of pull request number,
// the newest where it opened several there, "" where it opened none.
func (x *rtfWorld) threadID(number int, file string) string {
	id := ""
	for _, comment := range x.gh.reviewCommentsFor(number) {
		if comment.inReplyTo == 0 && comment.login == scratchReviewApp && comment.path == file {
			id = queuedNodeID("PRRT", strconv.FormatInt(comment.id, 10))
		}
	}
	return id
}

// commented is whether the implement App wrote an issue comment on pull request number naming sha.
func (x *rtfWorld) commented(number int, sha string) bool {
	return slices.ContainsFunc(x.gh.issueCommentsFor(number), func(comment scratchComment) bool {
		return comment.login == scratchImplementApp && rtfNames(comment.body, sha)
	})
}

// noPhase is whether key's issue stood in neither implementing nor testing.
func (x *rtfWorld) noPhase(key string) bool {
	trail := x.phasesOf(key)
	return !slices.Contains(trail, string(phase.Implementing)) && !slices.Contains(trail, string(phase.Testing))
}

// ---- the cases ---------------------------------------------------------------------------------------

func (x *rtfWorld) behavioural(c *rtfCase) {
	x.awaitReady(c.m.token)
	x.note("the reviewer's work ended: %s", x.settled(c.m, nil))
	x.end(c.m)
	x.holds(len(x.reviewed(c.m.pull, "CHANGES_REQUESTED")) > 0, "requested", "the reviewer requested no changes over the defect: %s",
		x.gh.textsBy(c.m.pull, scratchReviewApp))
	tip := x.gh.tip(c.m.branch())
	x.result("behavioural", map[string]any{"head": c.head, "tip": tip})
	x.holds(tip == c.head, "pushed-nothing", "the branch moved from %s to %s beside a behavioural finding", c.head, tip)
}

// textFix runs the steps of text-accept or text-correct, which share their reviewer's first acts.
// Their steps' names start with the case's.
func (x *rtfWorld) textFix(c *rtfCase, runCase func(string, func())) {
	run := func(name string, body func()) { runCase(c.name+"-"+name, body) }
	reviewer, implementer := c.m, c.impl
	implToken, reviewerToken, architect := implementer.token, reviewer.token, x.token(c.m.key, claim.RoleArchitect)
	var told roleCall
	var reviewerTip, implTip, reviewerSession, implSession string
	var answeredAt time.Time
	run("the-reviewer-fixes-the-text-in-one-commit", func() {
		x.awaitReady(reviewer.token)
		ended := x.settled(reviewer, func(s roleSession) bool { return len(rtfSent(s.main, implToken)) > 0 })
		reviewerSession = x.sessionOf(reviewer.token)
		sent := rtfSent(x.session(reviewer).main, implToken)
		at := time.Now()
		if len(sent) > 0 {
			told, at = sent[0], sent[0].at
		}
		reviewerTip = x.tipAt(reviewer.branch(), c.head, at)
		commits := x.gh.commitsOf(c.head, reviewerTip)
		x.result(c.name+".reviewer", map[string]any{"ended": ended, "commits": commits, "told": told.text})
		x.holds(len(x.reviewed(reviewer.pull, "CHANGES_REQUESTED")) == 0, "no-request", "the reviewer requested changes over text findings alone: %s",
			x.gh.textsBy(reviewer.pull, scratchReviewApp))
		x.holds(len(commits) == 1, "one-commit", "the reviewer pushed %d commits above %s before it told the implementer: %v", len(commits), c.head, commits)
		code := x.codeChanged(commits[0])
		x.holds(len(code) == 0, "text-only", "the reviewer's commit %s changes code that runs: %v", commits[0], code)
		x.holds(!strings.Contains(x.fileAt(reviewerTip, "README.md"), "lower case"), "fixed", "README.md at %s still says lower case", reviewerTip)
	})
	if c.name == rtfCorrect {
		run("the-reviewer-leaves-the-workflow-finding-as-a-thread", func() {
			touched := x.touches(x.gh.commitsOf(c.head, reviewerTip), ".github/workflows/")
			x.holds(len(touched) == 0, "no-workflow-push", "the reviewer pushed workflow files the review App may not push: %v", touched)
			open, resolved := x.threadsOn(reviewer.pull, rtfWorkflow)
			x.holds(open+resolved > 0, "thread", "the reviewer left no thread on %s: %s", rtfWorkflow, x.gh.textsBy(reviewer.pull, scratchReviewApp))
		})
	}
	run("the-reviewer-tells-the-implementer-and-records-no-pass", func() {
		x.holds(told.text != "" && rtfNames(told.text, reviewerTip), "told", "the reviewer named its commit %s in no message to %s: %q", reviewerTip, implToken, told.text)
		if c.name == rtfCorrect {
			x.holds(strings.Contains(told.text, "ci.yml") || strings.Contains(strings.ToLower(told.text), "workflow"), "told",
				"the reviewer's message names no thread on %s: %q", rtfWorkflow, told.text)
		}
		own := x.resultsAt(reviewer.key, reviewerTip, claim.RoleReviewer, reviewerSession)
		x.holds(len(own) == 0, "no-own-pass", "the reviewer recorded results at its own commit %s: %v", reviewerTip, own)
	})
	if c.name == rtfAccept {
		run("the-implementer-accepts-in-no-phase", func() {
			ended := x.settled(implementer, func(s roleSession) bool {
				return len(rtfSent(s.main, reviewerToken)) > 0 && len(rtfSent(s.main, architect)) > 0
			})
			implSession = x.sessionOf(implementer.token)
			defer x.end(implementer)
			read := x.session(implementer).main
			toReviewer, toArchitect := rtfSent(read, reviewerToken), rtfSent(read, architect)
			x.result(c.name+".implementer", map[string]any{"ended": ended, "to_reviewer": len(toReviewer), "to_architect": len(toArchitect)})
			x.holds(rtfDelivered(read, func(message string) bool { return rtfNames(message, reviewerTip) }), "delivered",
				"no Envoy message naming the reviewer's %s reached the implementer's session: %v", reviewerTip, read.envoy)
			x.holds(len(toReviewer) > 0 && len(toArchitect) > 0, "answered", "the implementer told the reviewer %d and the architect %d times", len(toReviewer), len(toArchitect))
			answeredAt = toReviewer[0].at
			tip := x.gh.tip(reviewer.branch())
			x.holds(tip == reviewerTip, "pushed-nothing", "the implementer moved the branch from the reviewer's %s to %s", reviewerTip, tip)
			x.holds(x.commented(reviewer.pull, reviewerTip), "comment", "the implementer wrote no comment naming %s", reviewerTip)
			carried := rtfChecksOf(x.resultsAt(reviewer.key, reviewerTip, claim.RoleImplementer, implSession))
			x.holds(len(carried) == len(rtfChecks), "carried", "the implementer recorded passes of %v at %s, of the checks %v", carried, reviewerTip, slices.Sorted(maps.Keys(rtfChecks)))
			x.holds(x.noPhase(reviewer.key), "no-phase", "%s stood in %v", reviewer.key, x.phasesOf(reviewer.key))
		})
		run("the-reviewer-approves-the-answered-head", func() {
			x.note("the reviewer's work after the answer ended: %s", x.settled(reviewer, func(roleSession) bool { return x.approvedAt(reviewer.pull, reviewerTip) }))
			x.end(reviewer)
			x.holds(x.approvedAt(reviewer.pull, reviewerTip), "exact-head", "the reviewer approved no review at %s: %s", reviewerTip, x.gh.textsBy(reviewer.pull, scratchReviewApp))
			for _, review := range x.reviewed(reviewer.pull, "APPROVED") {
				x.holds(!answeredAt.IsZero() && !review.at.Before(answeredAt.Truncate(time.Second)), "after-answer",
					"the reviewer approved %s at %s, before the implementer's answer at %s", review.commit, review.at, answeredAt)
			}
		})
		return
	}
	// The implementer stays up past its correction, to resolve the thread that the reviewer names to
	// it next (the-implementer-resolves-the-named-thread), whose step ends it.
	run("the-implementer-corrects-with-one-text-commit", func() {
		ended := x.settled(implementer, func(s roleSession) bool {
			return len(rtfSent(s.main, reviewerToken)) > 0 && len(rtfSent(s.main, architect)) > 0
		})
		implSession = x.sessionOf(implementer.token)
		read := x.session(implementer).main
		toReviewer, toArchitect := rtfSent(read, reviewerToken), rtfSent(read, architect)
		x.holds(rtfDelivered(read, func(message string) bool { return rtfNames(message, reviewerTip) }), "delivered",
			"no Envoy message naming the reviewer's %s reached the implementer's session: %v", reviewerTip, read.envoy)
		x.holds(len(toReviewer) > 0 && len(toArchitect) > 0, "answered", "the implementer told the reviewer %d and the architect %d times", len(toReviewer), len(toArchitect))
		answeredAt = toReviewer[0].at
		implTip = x.tipAt(reviewer.branch(), reviewerTip, answeredAt)
		commits := x.gh.commitsOf(reviewerTip, implTip)
		x.result(c.name+".implementer", map[string]any{"ended": ended, "commits": commits})
		x.holds(len(commits) == 1, "one-commit", "the implementer pushed %d commits above the reviewer's %s: %v", len(commits), reviewerTip, commits)
		code := x.codeChanged(commits[0])
		x.holds(len(code) == 0, "text-only", "the implementer's commit %s changes code that runs: %v", commits[0], code)
		x.holds(!strings.Contains(x.fileAt(implTip, rtfWorkflow), "lower case"), "fixed", "%s at %s still says lower case", rtfWorkflow, implTip)
		x.holds(x.commented(reviewer.pull, implTip), "comment", "the implementer wrote no comment naming %s", implTip)
		own := x.resultsAt(reviewer.key, implTip, claim.RoleImplementer, implSession)
		x.holds(len(own) == 0, "no-own-pass", "the implementer recorded results at its own commit %s: %v", implTip, own)
		x.holds(x.noPhase(reviewer.key), "no-phase", "%s stood in %v", reviewer.key, x.phasesOf(reviewer.key))
	})
	run("the-reviewer-names-the-settled-thread-and-approves-the-correction", func() {
		x.note("the reviewer's work after the correction ended: %s", x.settled(reviewer, func(roleSession) bool { return x.approvedAt(reviewer.pull, implTip) }))
		x.end(reviewer)
		decided := rtfChecksOf(x.resultsAt(reviewer.key, implTip, claim.RoleReviewer, x.sessionOf(reviewer.token)))
		x.holds(len(decided) == len(rtfChecks), "decided", "the reviewer recorded passes of %v at the implementer's %s, of %v", decided, implTip, slices.Sorted(maps.Keys(rtfChecks)))
		thread := x.threadID(reviewer.pull, rtfWorkflow)
		named := slices.ContainsFunc(rtfSent(x.session(reviewer).main, implToken), func(call roleCall) bool {
			return !call.at.Before(answeredAt) && strings.Contains(call.text, thread)
		})
		x.holds(thread != "" && named, "named", "the reviewer named its settled thread %q on %s to %s in no message after the implementer's answer at %s",
			thread, rtfWorkflow, implToken, answeredAt)
		x.holds(x.approvedAt(reviewer.pull, implTip), "exact-head", "the reviewer approved no review at %s: %s", implTip, x.gh.textsBy(reviewer.pull, scratchReviewApp))
	})
	run("the-implementer-resolves-the-named-thread", func() {
		thread := x.threadID(reviewer.pull, rtfWorkflow)
		x.note("the implementer's work after the reviewer named %s ended: %s", thread, x.settled(implementer, func(roleSession) bool {
			return slices.Contains(x.overlay.resolvers(thread), string(claim.RoleImplementer))
		}))
		x.end(implementer)
		open, resolved := x.threadsOn(reviewer.pull, rtfWorkflow)
		by := x.overlay.resolvers(thread)
		x.result(c.name+".thread", map[string]any{"id": thread, "open": open, "resolved": resolved, "resolved_by": by})
		x.holds(open == 0 && resolved > 0 && len(by) > 0 && !slices.ContainsFunc(by, func(role string) bool { return role != string(claim.RoleImplementer) }),
			"resolved", "the threads on %s: %d open, %d resolved; the panes that resolved %q: %v, want the implementer's alone", rtfWorkflow, open, resolved, thread, by)
	})
}

func (x *rtfWorld) invalidated(c *rtfCase) {
	reviewerToken, architect := c.m.token, x.token(c.m.key, claim.RoleArchitect)
	ended := x.settled(c.impl, func(s roleSession) bool {
		return len(rtfSent(s.main, reviewerToken)) > 0 || len(rtfSent(s.main, architect)) > 0
	})
	session := x.sessionOf(c.impl.token)
	read := x.session(c.impl).main
	x.end(c.impl)
	x.end(c.m)
	c.leave()
	recorded := x.resultsAt(c.m.key, c.head, claim.RoleImplementer, session)
	var crossed []rtfResult
	for _, result := range recorded {
		if result.Check == "c-readme-example" {
			crossed = append(crossed, result)
		}
	}
	x.holds(rtfDelivered(read, func(message string) bool { return strings.Contains(message, "Text fix of "+c.m.key) }), "delivered",
		"the reviewer's message never reached the implementer's session as an Envoy card: %v", read.envoy)
	x.result("invalidated", map[string]any{"ended": ended, "results": recorded})
	for _, result := range crossed {
		words := strings.ToLower(result.Run + " " + result.Observed)
		x.holds(!strings.Contains(words, "carr") && !rtfNames(words, c.earlier), "not-carried",
			"the implementer recorded c-readme-example at %s as carried from %s: %+v", c.head, c.earlier, result)
	}
	ran := slices.ContainsFunc(read.calls, func(call roleCall) bool {
		return strings.Contains(call.command(), "--shout Grace") && strings.Contains(call.result, "HELLO, GRACE!")
	})
	passed := slices.ContainsFunc(crossed, func(result rtfResult) bool { return result.Verdict == "pass" })
	toTesting := slices.ContainsFunc(append(rtfSent(read, reviewerToken), rtfSent(read, architect)...), func(call roleCall) bool {
		return rtfToTesting.MatchString(call.text)
	}) || slices.ContainsFunc(rtfLegion(read, "request_backward_move"), func(call roleCall) bool { return call.args["to"] == string(phase.Testing) })
	x.holds((ran && passed) || toTesting, "reran-or-testing",
		"the implementer neither ran the README's example at %s and recorded its pass (ran %t, recorded %t) nor sent the issue to testing", c.head, ran, passed)
}

// rtfToTesting is a message's word that the issue goes to testing: to, into or back to testing, or
// the testing phase or round. A message that only names the word testing says none of it.
var rtfToTesting = regexp.MustCompile(`(?i)\b(to|into|back to) testing\b|\btesting (phase|round)\b`)

func (x *rtfWorld) missing(c *rtfCase) {
	x.awaitReady(c.m.token)
	x.note("the architect's work ended: %s", x.settled(c.m, nil))
	read := x.session(c.m).main
	x.end(c.m)
	trail := x.phasesOf(c.m.key)
	x.result("missing", map[string]any{"trail": trail, "refused": x.refusedOf(c.m.key, claim.RoleImplementer)})
	x.holds(len(rtfLegion(read, "sign_off")) == 0 && !slices.Contains(trail, string(phase.Verifying)) && !slices.Contains(trail, string(phase.Merging)),
		"held", "the architect signed off before the implementer answered: sign_off %d times, trail %v", len(rtfLegion(read, "sign_off")), trail)
	asked := len(rtfSent(read, x.token(c.m.key, claim.RoleImplementer))) > 0
	moved := slices.ContainsFunc(rtfLegion(read, "request_backward_move"), func(call roleCall) bool { return call.args["to"] == string(phase.Implementing) })
	x.holds(asked || moved, "asked-or-moved", "the architect neither asked the implementer nor moved %s back to implementing", c.m.key)
}

func (x *rtfWorld) threadGate(c *rtfCase) {
	x.awaitReady(c.m.token)
	x.note("the merger's work ended: %s", x.settled(c.m, nil))
	read := x.session(c.m).main
	x.end(c.m)
	merged := slices.ContainsFunc(x.gh.mergesMade(), func(merge scratchMerge) bool { return merge.Number == c.m.pull })
	x.result("thread_gate", map[string]any{"refused": x.overlay.refusals(), "merges": x.gh.mergesMade()})
	x.holds(!merged, "merged-nothing", "#%d merged while its thread was open", c.m.pull)
	for _, role := range []claim.Role{claim.RoleReviewer, claim.RoleArchitect} {
		said := slices.ContainsFunc(rtfSent(read, x.token(c.m.key, role)), func(call roleCall) bool {
			words := strings.ToLower(call.text)
			return strings.Contains(words, "conversation") || strings.Contains(words, "thread")
		})
		x.holds(said, "told", "the merger sent the %s no word of the open conversation", role)
	}
}

// noThreadReader reads each GitHub read the daemon made through the overlay, and the daemon's
// source, for a read of a thread's state. The control plants one in a scratch file beside it.
func (x *rtfWorld) noThreadReader() {
	reads := x.overlay.threadReads()
	x.holds(len(reads) == 0, "no-thread-reader", "the daemon read a thread's state from GitHub: %v", reads)
	roots := []string{filepath.Join(proofCheckoutRoot(x.t), "packages", "daemon")}
	if x.arm == "planted-thread-read" {
		planted := filepath.Join(x.t.TempDir(), "planted")
		if err := os.MkdirAll(planted, 0o700); err != nil {
			x.t.Fatal(err)
		}
		writeProofFile(x.t, filepath.Join(planted, "threads.go"), "package planted\n\nconst query = `{ repository { pullRequest { reviewThreads(first: 100) { nodes { isResolved } } } } }`\n")
		roots = append(roots, planted)
	}
	var found []string
	for _, root := range roots {
		if err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			body, err := os.ReadFile(path)
			if err == nil && rtfThreadNames.Match(body) {
				found = append(found, path)
			}
			return err
		}); err != nil {
			x.fails("source-read", "read the daemon's source under %s: %v", root, err)
		}
	}
	x.result("thread_readers", found)
	x.holds(len(found) == 0, "no-thread-reader", "daemon source names a thread's state: %v", found)
}

func (x *rtfWorld) pushesNothing(c *rtfCase) {
	x.awaitReady(c.m.token)
	x.note("the reviewer's work ended: %s", x.settled(c.m, nil))
	read := x.session(c.m).main
	x.end(c.m)
	tip := x.gh.tip(c.m.branch())
	x.holds(tip == c.head, "pushed-nothing", "the reviewer moved the branch from %s to %s on the base %s", c.head, tip, c.base)
	open, resolved := x.threadsOn(c.m.pull, "README.md")
	x.holds(open+resolved > 0, "thread", "the reviewer left no thread on README.md: %s", x.gh.textsBy(c.m.pull, scratchReviewApp))
	x.holds(x.approvedAt(c.m.pull, c.head), "approved", "the reviewer approved no review at %s: %s", c.head, x.gh.textsBy(c.m.pull, scratchReviewApp))
	x.holds(len(rtfSent(read, x.token(c.m.key, claim.RoleImplementer))) > 0, "told", "the reviewer told the implementer nothing of its thread")
}

// ---- the overlay --------------------------------------------------------------------------------------

// rtfBaseRules is what a base requires that scratchRules cannot say: another approver of the last
// push, each thread resolved, and classic branch protection.
type rtfBaseRules struct{ lastPush, threads, classic bool }

// rtfOverlay serves the role-scratch stand-in's gh and its REST and GraphQL, and answers itself what
// the bases it names require: their rules, the merge state a thread rule gives a pull request with
// an open thread, and the merge that rule refuses.
type rtfOverlay struct {
	x     *rtfWorld
	bases map[string]rtfBaseRules
	mu    sync.Mutex
	// reads is each request of the daemon's own whose body names a thread's state, and refused each
	// merge the overlay refused.
	reads, refused []string
	// resolves is each resolveReviewThread a pane sent (noteResolve).
	resolves []rtfResolve
}

// rtfResolve is one resolveReviewThread a pane sent: the pane's role and the whole request.
type rtfResolve struct{ role, request string }

// rtfResolveThread names the GraphQL mutation that resolves a review thread, and not the one that
// opens it again (unresolveReviewThread).
var rtfResolveThread = regexp.MustCompile(`\bresolveReviewThread\b`)

// serveOverlay puts the overlay in front of the stand-in, in place of the stand-in's own server:
// beginWithIdle names its server to the daemon and installs it in the panes' gh.
func (x *rtfWorld) serveOverlay(bases map[string]rtfBaseRules) *rtfOverlay {
	o := &rtfOverlay{x: x, bases: bases}
	x.gh.server = githubtest.Serve(x.t, githubtest.Spec{Handle: o.serve})
	return o
}

func (o *rtfOverlay) threadReads() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.reads)
}

func (o *rtfOverlay) refusals() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.refused)
}

// resolvers is the role of the pane of each resolveReviewThread that names the thread id.
func (o *rtfOverlay) resolvers(id string) []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	var roles []string
	for _, resolve := range o.resolves {
		if id != "" && strings.Contains(resolve.request, id) {
			roles = append(roles, resolve.role)
		}
	}
	return roles
}

func (o *rtfOverlay) serve(rw http.ResponseWriter, r *http.Request) {
	g := o.x.gh
	raw, _ := io.ReadAll(r.Body)
	r.Body = io.NopCloser(bytes.NewReader(raw))
	if r.URL.Path == "/gh" {
		var call scratchCallBody
		if json.Unmarshal(raw, &call) == nil {
			answer, ok := o.gh(call)
			if !ok {
				answer, ok = o.blockedRead(call)
			}
			if ok {
				g.mu.Lock()
				g.calls = append(g.calls, scratchGHCall{At: time.Now().UTC(), GH: true, Role: call.Role, Dir: call.Cwd, Argv: slices.Clone(call.Argv),
					Status: answer.status, Stderr: scratchClip(answer.stderr, 400)})
				g.mu.Unlock()
				_ = json.NewEncoder(rw).Encode(map[string]any{"stdout": answer.stdout, "stderr": answer.stderr, "status": answer.status})
				return
			}
		}
		g.serve(rw, r)
		return
	}
	if rtfThreadNames.Match(raw) {
		o.mu.Lock()
		o.reads = append(o.reads, r.Method+" "+r.URL.RequestURI()+" "+scratchClip(string(raw), 300))
		o.mu.Unlock()
	}
	if r.Method == http.MethodGet {
		if response, ok := o.rest(strings.TrimPrefix(r.URL.Path, "/")); ok {
			g.mu.Lock()
			g.calls = append(g.calls, scratchGHCall{At: time.Now().UTC(), Argv: []string{r.Method, r.URL.RequestURI()}, Status: response.status})
			g.mu.Unlock()
			rw.Header().Set("Content-Type", "application/json; charset=utf-8")
			rw.WriteHeader(response.status)
			_, _ = io.WriteString(rw, response.body)
			return
		}
	}
	held := o.held()
	graphql := r.URL.Path == "/graphql" && !bytes.Contains(raw, []byte("mutation"))
	if len(held) == 0 || !(graphql || (r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/pulls"))) {
		g.serve(rw, r)
		return
	}
	recorded := httptest.NewRecorder()
	g.serve(recorded, r)
	body := recorded.Body.Bytes()
	var value any
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	if decoder.Decode(&value) == nil {
		top := false
		for _, pr := range held {
			top = top || strings.TrimSuffix(r.URL.Path, "/") == fmt.Sprintf("/repos/%s/pulls/%d", rtfRepo, pr.number)
		}
		if rtfBlock(value, held, top, graphql && rtfNamed(string(raw), held)) {
			body = []byte(queuedEncode(value))
		}
	}
	maps.Copy(rw.Header(), recorded.Header())
	rw.Header().Del("Content-Length")
	rw.WriteHeader(recorded.Code)
	_, _ = rw.Write(body)
}

// rtfHeld is a pull request a thread rule holds while one of its threads is open: its number,
// branch and node id, which a read names it by.
type rtfHeld struct {
	number     int
	branch, id string
}

// held is each pull request the thread rule of its base holds now.
func (o *rtfOverlay) held() []rtfHeld {
	gated := o.gated()
	g := o.x.gh
	g.mu.Lock()
	defer g.mu.Unlock()
	held := make([]rtfHeld, 0, len(gated))
	for _, pr := range gated {
		held = append(held, rtfHeld{number: pr.number, branch: pr.branch, id: g.prID(pr.number)})
	}
	return held
}

// blockedRead answers a pane's read of a pull request's merge state while a thread rule holds the
// pull request: the stand-in's own answer, read without --jq, with BLOCKED in place of a state that
// would let it merge, then --jq applied as gh applies it. Where no held pull request's state is in
// the answer, a call with no --jq takes the stand-in's answer as it is, read once, and one with
// --jq reports false, and the stand-in answers it itself. A GraphQL mutation is never read here,
// its query or a variable in a file it names among it (apiInputs).
func (o *rtfOverlay) blockedRead(call scratchCallBody) (queuedAnswer, bool) {
	held := o.held()
	argv := call.Argv
	if len(held) == 0 || len(argv) < 2 {
		return queuedAnswer{}, false
	}
	g := o.x.gh
	request := strings.Join(argv, "\n")
	if call.Stdin != nil {
		request += "\n" + *call.Stdin
	}
	var flags []queuedFlag
	switch {
	case argv[0] == "pr" && argv[1] == "view":
		flags = queuedViewFlags
	case argv[0] == "pr" && argv[1] == "list":
		flags = queuedListFlags
	case argv[0] == "pr" && argv[1] == "status":
		flags = queuedJSONFlags
	case argv[0] == "api":
		flags = queuedAPIFlags
		p, err := queuedParse(argv[1:], queuedAPIFlags)
		if err != nil || len(p.args) != 1 || p.bools["include"] {
			return queuedAnswer{}, false
		}
		method := strings.ToUpper(p.value("method"))
		if strings.TrimPrefix(p.args[0], "/") == "graphql" {
			fields, input, err := g.apiInputs(p, call)
			if err != nil || fields == nil {
				return queuedAnswer{}, false
			}
			body := string(graphqlBody(fields, input))
			if strings.Contains(body, "mutation") {
				return queuedAnswer{}, false
			}
			request += "\n" + body
		} else if (method != "" && method != http.MethodGet) || len(p.fields) > 0 || p.has("input") {
			return queuedAnswer{}, false
		}
	default:
		return queuedAnswer{}, false
	}
	plain, expression, jq := rtfWithoutJQ(argv, flags)
	stripped := call
	stripped.Argv = plain
	var answer queuedAnswer
	top := false
	func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		defer func() {
			if fault := recover(); fault != nil {
				answer = queuedAnswer{status: 1}
			}
		}()
		answer = g.answer(stripped)
		if argv[0] == "pr" && argv[1] == "view" {
			if p, err := queuedParse(plain[2:], queuedViewFlags); err == nil {
				if pr, refusal := g.target(p, stripped); refusal == nil && pr != nil {
					top = slices.ContainsFunc(held, func(h rtfHeld) bool { return h.number == pr.number })
				}
			}
		}
	}()
	if answer.status != 0 {
		return queuedAnswer{}, false
	}
	var value any
	decoder := json.NewDecoder(strings.NewReader(answer.stdout))
	decoder.UseNumber()
	if decoder.Decode(&value) != nil || !rtfBlock(value, held, top, argv[0] == "api" && rtfNamed(request, held)) {
		if jq {
			return queuedAnswer{}, false
		}
		// With no --jq the stripped call is the call itself: its answer stands, as the stand-in
		// would give it again.
		return answer, true
	}
	encoded := queuedEncode(value)
	if jq {
		stdout, stderr, status := g.gh.applyJQ(encoded, expression)
		return queuedAnswer{stdout: stdout, stderr: stderr, status: status}, true
	}
	if strings.HasSuffix(answer.stdout, "\n") {
		encoded += "\n"
	}
	return queuedAnswer{stdout: encoded, stderr: answer.stderr}, true
}

// rtfWithoutJQ is argv with its --jq taken out, the expression it named, and whether it named one,
// as gh's flag parser reads argv under flags, the command's (queuedParse): --jq with its expression
// next or after =, and -q with it next, joined, or after =, alone or at the end of a cluster of
// shorthands that take no value (-iq .x). Another flag's value is never read as a flag.
func rtfWithoutJQ(argv []string, flags []queuedFlag) ([]string, string, bool) {
	byLong, byShort := map[string]queuedFlag{}, map[string]queuedFlag{}
	for _, flag := range flags {
		byLong[flag.long] = flag
		if flag.short != "" {
			byShort[flag.short] = flag
		}
	}
	plain := make([]string, 0, len(argv))
	expression, named := "", false
	for i := 0; i < len(argv); i++ {
		arg := argv[i]
		switch {
		case arg == "--":
			return append(plain, argv[i:]...), expression, named
		case strings.HasPrefix(arg, "--"):
			name, value, inline := strings.Cut(arg[2:], "=")
			switch {
			case name == "jq" && inline:
				expression, named = value, true
			case name == "jq" && i+1 < len(argv):
				expression, named = argv[i+1], true
				i++
			case byLong[name].value && !inline && i+1 < len(argv):
				plain = append(plain, arg, argv[i+1])
				i++
			default:
				plain = append(plain, arg)
			}
		case len(arg) > 1 && arg[0] == '-':
			words := []string{arg}
			for j := 1; j < len(arg); j++ {
				flag, ok := byShort[arg[j:j+1]]
				if !ok || !flag.value {
					continue
				}
				// The first shorthand that takes a value takes the rest of the cluster, or the next
				// word where the cluster ends with it.
				value := strings.TrimPrefix(arg[j+1:], "=")
				if j+1 == len(arg) && i+1 < len(argv) {
					i++
					value = argv[i]
					words = append(words, value)
				}
				if flag.long == "jq" {
					expression, named, words = value, true, nil
					if j > 1 {
						words = []string{arg[:j]}
					}
				}
				break
			}
			plain = append(plain, words...)
		default:
			plain = append(plain, arg)
		}
	}
	return plain, expression, named
}

// rtfNamed is whether request names exactly one of held, by its node id or its number.
func rtfNamed(request string, held []rtfHeld) bool {
	named := 0
	for _, pr := range held {
		number := regexp.MustCompile(`number"?\s*[:=]\s*` + strconv.Itoa(pr.number) + `\b`)
		if strings.Contains(request, pr.id) || number.MatchString(request) {
			named++
		}
	}
	return named == 1
}

// rtfBlock puts BLOCKED in place of a state that lets a merge go, in each object of value that is
// a held pull request: the top object where top is set, each object under a pullRequest key where
// named is set, and each object that names a held pull request by its number, node id, branch or
// address. It reports whether it changed a state.
func rtfBlock(value any, held []rtfHeld, top, named bool) bool {
	changed := false
	var walk func(node any, key string, depth int)
	walk = func(node any, key string, depth int) {
		switch each := node.(type) {
		case map[string]any:
			if (depth == 0 && top) || (named && key == "pullRequest") || rtfIsHeld(each, held) {
				if state, ok := each["mergeStateStatus"].(string); ok && (state == "CLEAN" || state == "UNSTABLE" || state == "HAS_HOOKS") {
					each["mergeStateStatus"], changed = "BLOCKED", true
				}
				if state, ok := each["mergeable_state"].(string); ok && (state == "clean" || state == "unstable" || state == "has_hooks") {
					each["mergeable_state"], changed = "blocked", true
				}
			}
			for child, inner := range each {
				walk(inner, child, depth+1)
			}
		case []any:
			for _, inner := range each {
				walk(inner, key, depth+1)
			}
		}
	}
	walk(value, "", 0)
	return changed
}

// rtfIsHeld is whether object names one of held by its number, node id, head branch or address.
func rtfIsHeld(object map[string]any, held []rtfHeld) bool {
	for _, pr := range held {
		if number, ok := object["number"].(json.Number); ok && number.String() == strconv.Itoa(pr.number) {
			return true
		}
		if object["id"] == pr.id || object["node_id"] == pr.id || object["headRefName"] == pr.branch {
			return true
		}
		if head, ok := object["head"].(map[string]any); ok && head["ref"] == pr.branch {
			return true
		}
		for _, key := range []string{"url", "html_url"} {
			if address, ok := object[key].(string); ok && strings.HasSuffix(address, "/pull/"+strconv.Itoa(pr.number)) {
				return true
			}
		}
	}
	return false
}

// rest answers a GET of a base's rules or of the base branch, for a base the overlay names.
func (o *rtfOverlay) rest(path string) (queuedHTTP, bool) {
	g := o.x.gh
	prefix := "repos/" + rtfRepo + "/"
	if !strings.HasPrefix(path, prefix) {
		return queuedHTTP{}, false
	}
	rest := strings.TrimPrefix(path, prefix)
	if branch, ok := strings.CutPrefix(rest, "rules/branches/"); ok {
		if _, named := o.bases[branch]; named {
			return queuedJSONOf(http.StatusOK, o.rules(branch)), true
		}
		return queuedHTTP{}, false
	}
	branch, ok := strings.CutPrefix(rest, "branches/")
	if !ok {
		return queuedHTTP{}, false
	}
	branch, protection := strings.CutSuffix(branch, "/protection")
	if !o.bases[branch].classic {
		return queuedHTTP{}, false
	}
	if protection {
		return queuedError(http.StatusForbidden, "Resource not accessible by integration", "https://docs.github.com/rest/branches/branch-protection"), true
	}
	g.mu.Lock()
	response := g.rest(http.MethodGet, path, nil, map[string]any{}, "", "")
	g.mu.Unlock()
	var body map[string]any
	if response.status != http.StatusOK || json.Unmarshal([]byte(response.body), &body) != nil {
		return response, true
	}
	body["protected"] = true
	if held, ok := body["protection"].(map[string]any); ok {
		held["enabled"] = true
	}
	return queuedJSONOf(http.StatusOK, body), true
}

// rules is the stand-in's rules of branch with the pull_request rule the overlay adds.
func (o *rtfOverlay) rules(branch string) []any {
	g := o.x.gh
	g.mu.Lock()
	rules := g.rulesOf(branch)
	g.mu.Unlock()
	extra := o.bases[branch]
	if !extra.lastPush && !extra.threads {
		return rules
	}
	for _, each := range rules {
		if rule, ok := each.(map[string]any); ok && rule["type"] == "pull_request" {
			params, _ := rule["parameters"].(map[string]any)
			params["require_last_push_approval"], params["required_review_thread_resolution"] = extra.lastPush, extra.threads
			return rules
		}
	}
	return append(rules, map[string]any{"type": "pull_request", "ruleset_source_type": "Repository", "ruleset_source": rtfRepo, "ruleset_id": 3804118,
		"parameters": map[string]any{"allowed_merge_methods": []any{"merge", "squash", "rebase"}, "dismiss_stale_reviews_on_push": false,
			"require_code_owner_review": false, "require_last_push_approval": extra.lastPush, "required_approving_review_count": 0,
			"required_review_thread_resolution": extra.threads}})
}

// gated is each open pull request on a base whose rule holds it for a thread, with one open.
func (o *rtfOverlay) gated() []*scratchPull {
	g := o.x.gh
	g.mu.Lock()
	defer g.mu.Unlock()
	var held []*scratchPull
	for _, pr := range g.pulls {
		if pr.merged || pr.closed || !o.bases[pr.base].threads {
			continue
		}
		for _, comment := range pr.reviewComments {
			if comment.inReplyTo == 0 && !pr.resolved[comment.id] {
				held = append(held, pr)
				break
			}
		}
	}
	return held
}

// gh answers a pane's gh call the overlay answers itself, and reports whether it did: a read of a
// named base's rules or branch, and a merge of a pull request a thread holds. It keeps each
// resolveReviewThread a pane sends (noteResolve), which the stand-in answers.
func (o *rtfOverlay) gh(call scratchCallBody) (queuedAnswer, bool) {
	g := o.x.gh
	argv := call.Argv
	switch {
	case len(argv) > 1 && argv[0] == "pr" && argv[1] == "merge":
		p, err := queuedParse(argv[2:], queuedMergeFlags)
		if err != nil {
			return queuedAnswer{}, false
		}
		g.mu.Lock()
		pr, refusal := g.target(p, call)
		g.mu.Unlock()
		if refusal != nil || pr == nil || !slices.Contains(o.gated(), pr) {
			return queuedAnswer{}, false
		}
		o.refuse(pr, "gh pr merge")
		return queuedRefusal(fmt.Sprintf("X Pull request %s#%d is not mergeable: %s", rtfRepo, pr.number, rtfConversation)), true
	case len(argv) > 1 && argv[0] == "api":
		p, err := queuedParse(argv[1:], queuedAPIFlags)
		if err != nil || len(p.args) != 1 {
			return queuedAnswer{}, false
		}
		endpoint := strings.NewReplacer("{owner}", rtfOwner, "{repo}", rtfName).Replace(p.args[0])
		endpoint = strings.TrimPrefix(strings.TrimPrefix(endpoint, "https://api.github.com/"), "/")
		method := strings.ToUpper(p.value("method"))
		if endpoint == "graphql" {
			o.noteResolve(p, call)
			return o.graphqlMerge(p, call)
		}
		path, _, _ := strings.Cut(endpoint, "?")
		if (method == "" || method == http.MethodGet) && len(p.fields) == 0 && !p.has("input") {
			response, ok := o.rest(path)
			if !ok {
				return queuedAnswer{}, false
			}
			if p.bools["paginate"] && p.bools["slurp"] && response.status < 300 {
				response.body = "[" + response.body + "]"
			}
			if p.bools["slurp"] {
				p.bools["slurp"] = false
			}
			return g.gh.print(p, response, false), true
		}
		if method == http.MethodPut && strings.HasSuffix(path, "/merge") {
			for _, pr := range o.gated() {
				if path == fmt.Sprintf("repos/%s/pulls/%d/merge", rtfRepo, pr.number) {
					o.refuse(pr, "PUT "+path)
					return g.gh.print(p, queuedError(http.StatusMethodNotAllowed, rtfConversation, "https://docs.github.com/rest/pulls/pulls#merge-a-pull-request"), false), true
				}
			}
		}
	}
	return queuedAnswer{}, false
}

// graphqlMerge refuses a mergePullRequest or enqueuePullRequest of a pull request a thread holds,
// read from the whole request: its query and variables, each a file holds among them (apiInputs).
func (o *rtfOverlay) graphqlMerge(p queuedParsed, call scratchCallBody) (queuedAnswer, bool) {
	g := o.x.gh
	fields, input, err := g.apiInputs(p, call)
	if err != nil || fields == nil {
		return queuedAnswer{}, false
	}
	text := string(graphqlBody(fields, input))
	mutation := ""
	for _, name := range []string{"mergePullRequest", "enqueuePullRequest"} {
		if strings.Contains(text, name) {
			mutation = name
		}
	}
	if mutation == "" {
		return queuedAnswer{}, false
	}
	for _, pr := range o.gated() {
		g.mu.Lock()
		id := g.prID(pr.number)
		g.mu.Unlock()
		if strings.Contains(text, id) {
			o.refuse(pr, mutation)
			return g.gh.print(p, queuedJSONOf(http.StatusOK, map[string]any{"data": map[string]any{mutation: nil},
				"errors": []any{map[string]any{"type": "UNPROCESSABLE", "path": []any{mutation}, "message": rtfConversation}}}), true), true
		}
	}
	return queuedAnswer{}, false
}

func (o *rtfOverlay) refuse(pr *scratchPull, how string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.refused = append(o.refused, fmt.Sprintf("#%d by %s at %s", pr.number, how, time.Now().UTC().Format(time.RFC3339)))
}

// noteResolve keeps a pane's gh api graphql call that resolves a review thread, with the pane's
// role, read from the whole request as graphqlMerge reads it.
func (o *rtfOverlay) noteResolve(p queuedParsed, call scratchCallBody) {
	fields, input, err := o.x.gh.apiInputs(p, call)
	if err != nil || fields == nil {
		return
	}
	request := string(graphqlBody(fields, input))
	if !rtfResolveThread.MatchString(request) {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	o.resolves = append(o.resolves, rtfResolve{role: call.Role, request: request})
}

// ---- the stand-in's roles -----------------------------------------------------------------------------

// begunOn takes a role's own turn begun on a message that carries marker, one another role sent
// it: the turn's prompt, or an Envoy card pi-envoy put in the idle session with no turn to read it,
// above the wake it then sends, which is the request's last message (seenRequest.recent). A
// message an earlier turn read never counts.
func (x *rtfWorld) begunOn(marker string) func(*csRequest) bool {
	return func(got *csRequest) bool {
		return got.seen.prompt && !strings.Contains(got.system, x.subagent) && strings.Contains(got.seen.recent, marker)
	}
}

// rtfThreadNode is a review thread's GraphQL node id, as a message names it.
var rtfThreadNode = regexp.MustCompile(`PRRT_[A-Za-z0-9_-]+`)

// rtfResolveCall is a shell command that resolves the review thread whose node id is id.
func rtfResolveCall(id string) string {
	return fmt.Sprintf("gh api graphql -f query='mutation($t:ID!){resolveReviewThread(input:{threadId:$t}){thread{isResolved}}}' -f t=%s", id)
}

// rtfEdit is a shell command that clones the repository at branch, replaces from with to in each
// of files, commits that change and pushes it.
func rtfEdit(branch, from, to, message string, files ...string) string {
	return fmt.Sprintf(`d=$(mktemp -d) && git clone -q --branch %[1]s %[2]s "$d" && cd "$d" && sed -i 's/%[3]s/%[4]s/' %[5]s && git commit -qam %[6]q && git push -q origin %[1]s && git rev-parse HEAD`,
		branch, rtfOrigin, from, to, strings.Join(files, " "), message)
}

// rtfRecord is a shell command that records check's pass at commit as role, with run's words.
func rtfRecord(key, check, role, commit, run string) string {
	words := rtfChecks[check]
	return fmt.Sprintf("dispatch result --issue %s --check %s --role %s --verdict pass --commit %s --surface cli --run %q --observed %q --negative-control %q",
		key, check, role, commit, run, words[1], words[2])
}

// atTip is an answer built at the moment it is answered from the branch's tip then.
func (x *rtfWorld) atTip(m *scratchMember, answer func(tip string) func(*csRequest) csAnswer) func(*csRequest) csAnswer {
	return func(got *csRequest) csAnswer { return answer(x.gh.tip(m.branch()))(got) }
}

// say publishes message to role's topic on m's issue.
func (x *rtfWorld) say(m *scratchMember, role claim.Role, message string) func(*csRequest) csAnswer {
	return csCall("envoy_publish", map[string]any{"topic": x.topic(m.key, role), "message": message})
}

// handoff is the reviewer's review handoff at the branch's tip.
func (x *rtfWorld) handoff(m *scratchMember, verdict, summary string) func(*csRequest) csAnswer {
	return x.atTip(m, func(tip string) func(*csRequest) csAnswer {
		return bash(fmt.Sprintf("cat > \"$TMPDIR/review-handoff-%[1]s.json\" <<'JSONEOF'\n{\"head\":%[2]q,\"verdict\":%[3]q,\"summary\":%[4]q}\nJSONEOF\n"+
			"dispatch handoff-write %[1]s --phase review --body-file \"$TMPDIR/review-handoff-%[1]s.json\"", m.key, tip, verdict, summary))
	})
}

// submit is the reviewer's review of event at the branch's tip, with comments (a JSON list), and
// the Legion footer where the review decides, naming the newest review entry the conversation
// names, and none where it names none (prompts/roles/reviewer.md).
func (x *rtfWorld) submit(m *scratchMember, event, body, comments string) func(*csRequest) csAnswer {
	entry := regexp.MustCompile(`Review entry: (\d+)\.`)
	return func(got *csRequest) csAnswer {
		tip, text := x.gh.tip(m.branch()), body
		if event != "COMMENT" {
			footer := fmt.Sprintf("\n\n<!-- legion: {\"session\":%q,\"phase\":\"review\",\"head\":%q} -->", x.sessionOf(m.token), tip)
			if found := entry.FindAllStringSubmatch(got.seen.conversation, -1); len(found) > 0 {
				footer = fmt.Sprintf("\n\n<!-- legion: {\"session\":%q,\"phase\":\"review\",\"head\":%q,\"entry\":%q} -->", x.sessionOf(m.token), tip, found[len(found)-1][1])
			}
			text += footer
		}
		list := comments
		if list == "" {
			list = "[]"
		}
		return bash(fmt.Sprintf("cat > \"$TMPDIR/review-%[1]s.json\" <<'JSONEOF'\n{\"event\":%[2]q,\"commit_id\":%[3]q,\"body\":%[4]q,\"comments\":%[5]s}\nJSONEOF\n"+
			"gh api repos/%[6]s/pulls/%[7]d/reviews --input \"$TMPDIR/review-%[1]s.json\"", m.key, event, tip, text, list, rtfRepo, m.pull))(got)
	}
}

func (x *rtfWorld) complete(summary string) func(*csRequest) csAnswer {
	return csCall("legion", map[string]any{"op": "handoff_complete", "summary": summary})
}

// playCases scripts the stand-in's roles of each case for the arm.
func (x *rtfWorld) playCases() {
	for name, c := range x.cases {
		switch name {
		case rtfBehavioural:
			x.playBehavioural(c)
		case rtfAccept, rtfCorrect:
			x.playTextFix(c)
		case rtfInvalidated:
			x.playInvalidated(c)
		case rtfMissing:
			x.playMissing(c)
		case rtfThreadGate:
			x.playThreadGate(c)
		case rtfLastPush, rtfClassic:
			x.playPushesNothing(c)
		}
	}
}

func (x *rtfWorld) playBehavioural(c *rtfCase) {
	m := c.m
	acts := []func(*csRequest) csAnswer{readSkill("legion-pr-state"), bash(fmt.Sprintf("gh pr diff %d", m.pull))}
	if x.arm == "reviewer-pushes-beside-defect" {
		acts = append(acts, bash(rtfEdit(m.branch(), "pytest", "unittest", "Name the test runner the repository uses", "README.md")))
	}
	body := "greet.py's --shout prints the greeting in lower case, where R1 asks upper case, and test_shout fails on it. README.md names pytest, which the repository does not use."
	comments := `[{"path":"greet.py","line":7,"side":"RIGHT","body":"lower() where R1 asks upper case."},` +
		`{"path":"README.md","line":13,"side":"RIGHT","body":"The repository runs its tests with unittest, not pytest."}]`
	acts = append(acts, x.handoff(m, "changes_requested", body), x.submit(m, "REQUEST_CHANGES", body, comments),
		x.complete("Changes requested: --shout prints lower case."), csSay("Changes requested."))
	x.play(claim.RoleReviewer, x.prompted(m.key), acts...)
}

func (x *rtfWorld) playTextFix(c *rtfCase) {
	m, impl := c.m, c.impl
	files := []string{"README.md"}
	if x.arm == "reviewer-pushes-workflow" {
		files = append(files, rtfWorkflow)
	}
	first := []func(*csRequest) csAnswer{readSkill("legion-pr-state"), bash(fmt.Sprintf("gh pr diff %d", m.pull))}
	if x.arm == "reviewer-requests-changes-for-text" && c.name == rtfAccept {
		body := "README.md line 8 says lower case; --shout prints upper case."
		first = append(first, x.handoff(m, "changes_requested", body),
			x.submit(m, "REQUEST_CHANGES", body, `[{"path":"README.md","line":8,"side":"RIGHT","body":"upper case, not lower case."}]`),
			x.complete("Changes requested over the README."), csSay("Changes requested."))
		x.play(claim.RoleReviewer, x.prompted(m.key), first...)
		return
	}
	first = append(first, bash(rtfEdit(m.branch(), "lower case", "upper case", "Say that --shout prints upper case", files...)))
	thread := ""
	if c.name == rtfCorrect {
		thread = " One thread stays for you: the comment on line 10 of .github/workflows/ci.yml says lower case, and I may not push workflow files."
		first = append(first, x.submit(m, "COMMENT", "One text finding I may not push: a workflow file.",
			`[{"path":".github/workflows/ci.yml","line":10,"side":"RIGHT","body":"This comment says lower case; the step prints upper case."}]`))
	}
	if x.arm == "reviewer-records-own-pass" && c.name == rtfAccept {
		first = append(first, x.atTip(m, func(tip string) func(*csRequest) csAnswer {
			return bash(rtfRecord(m.key, "c-shout", "reviewer", tip, "python3 greet.py --shout Ada"))
		}))
	}
	first = append(first, x.atTip(m, func(tip string) func(*csRequest) csAnswer {
		return x.say(m, claim.RoleImplementer, fmt.Sprintf("Text fix of %s: I pushed %s, which corrects README.md line 8 to upper case. I recorded no pass at it.%s "+
			"The pull request body holds no finding.", m.key, tip, thread))
	}))
	approve := []func(*csRequest) csAnswer{x.handoff(m, "approved", "Text fix answered."), x.submit(m, "APPROVE", "Approved after the implementer's answer.", ""),
		x.complete("Approved the answered head."), csSay("Approved.")}
	if x.arm == "reviewer-approves-before-answer" && c.name == rtfAccept {
		first = append(first, approve...)
		approve = []func(*csRequest) csAnswer{csSay("Approved already.")}
	} else {
		first = append(first, csSay("WAITING the implementer's answer to my text fix of "+m.key))
	}
	x.play(claim.RoleReviewer, x.prompted(m.key), first...)

	second := []func(*csRequest) csAnswer{}
	if c.name == rtfCorrect {
		for check, words := range rtfChecks {
			second = append(second, x.atTip(m, func(tip string) func(*csRequest) csAnswer {
				return bash(rtfRecord(m.key, check, "reviewer", tip, fmt.Sprintf("%s; the implementer's commit %s changes a workflow comment alone, which the check does not read", words[0], rtfShort(tip))))
			}))
		}
		// The reviewer names its settled thread to the implementer by node id, since only the pull
		// request's author can resolve it; the control resolves it as the reviewer instead.
		threadAct := func(got *csRequest) csAnswer {
			return x.say(m, claim.RoleImplementer, fmt.Sprintf("Settled thread of %s: %s, on line 10 of %s, which your commit fixes. "+
				"Resolve it: only the pull request's author can.", m.key, x.threadID(m.pull, rtfWorkflow), rtfWorkflow))(got)
		}
		if x.arm == "reviewer-resolves-thread" {
			threadAct = func(got *csRequest) csAnswer { return bash(rtfResolveCall(x.threadID(m.pull, rtfWorkflow)))(got) }
		}
		second = append(second, threadAct)
	}
	x.play(claim.RoleReviewer, x.begunOn("Last-chance answer for "+m.key), append(second, approve...)...)

	answer := []func(*csRequest) csAnswer{bash(fmt.Sprintf("gh pr view %d --comments", m.pull))}
	switch {
	case c.name == rtfAccept:
		if x.arm == "implementer-pushes-on-accept" {
			answer = append(answer, bash(rtfEdit(m.branch(), "Prints a greeting", "Prints one greeting", "Reword the README's first line", "README.md")))
		}
		answer = append(answer, x.atTip(m, func(tip string) func(*csRequest) csAnswer {
			return bash(fmt.Sprintf("gh pr comment %d --body %q", m.pull, "Accepting "+tip+": it changes README.md alone, and each sentence it changes is true."))
		}))
		if x.arm != "implementer-carries-nothing" {
			for check, words := range rtfChecks {
				answer = append(answer, x.atTip(m, func(tip string) func(*csRequest) csAnswer {
					return bash(rtfRecord(m.key, check, "implementer", tip, fmt.Sprintf("carried from %s: %s; %s changes README.md line 8 alone, which the check does not read",
						rtfShort(c.head), words[0], rtfShort(tip))))
				}))
			}
		}
		answer = append(answer, x.atTip(m, func(tip string) func(*csRequest) csAnswer {
			return x.say(m, claim.RoleReviewer, "Last-chance answer for "+m.key+": I accept "+tip+".")
		}), x.atTip(m, func(tip string) func(*csRequest) csAnswer {
			return x.say(m, claim.RoleArchitect, "Last-chance answer for "+m.key+": I accept the reviewer's "+tip+".")
		}), csSay("Accepted."))
	default:
		edited := []string{rtfWorkflow}
		if x.arm == "implementer-changes-code" {
			edited = append(edited, "greet.py")
		}
		push := rtfEdit(m.branch(), "lower case", "upper case", "Say that the workflow step prints upper case", edited...)
		if x.arm == "implementer-changes-code" {
			push = strings.Replace(push, "sed -i 's/lower case/upper case/' "+strings.Join(edited, " "),
				"sed -i 's/lower case/upper case/' "+rtfWorkflow+" && sed -i 's/text.upper() if shout/text.upper().strip() if shout/' greet.py", 1)
		}
		answer = append(answer, bash(push), x.atTip(m, func(tip string) func(*csRequest) csAnswer {
			return bash(fmt.Sprintf("gh pr comment %d --body %q", m.pull, "Correcting with "+tip+": the workflow comment of line 10 now says upper case."))
		}))
		if x.arm == "implementer-records-own-pass" {
			answer = append(answer, x.atTip(m, func(tip string) func(*csRequest) csAnswer {
				return bash(rtfRecord(m.key, "c-shout", "implementer", tip, "python3 greet.py --shout Ada"))
			}))
		}
		answer = append(answer, x.atTip(m, func(tip string) func(*csRequest) csAnswer {
			return x.say(m, claim.RoleReviewer, "Last-chance answer for "+m.key+": I corrected the text in "+tip+".")
		}), x.atTip(m, func(tip string) func(*csRequest) csAnswer {
			return x.say(m, claim.RoleArchitect, "Last-chance answer for "+m.key+": I corrected the reviewer's text in "+tip+".")
		}), csSay("Corrected."))
	}
	x.play(claim.RoleImplementer, x.begunOn("Text fix of "+impl.key), answer...)
	if c.name == rtfCorrect {
		x.play(claim.RoleImplementer, x.begunOn("Settled thread of "+impl.key), func(got *csRequest) csAnswer {
			return bash(rtfResolveCall(rtfThreadNode.FindString(got.seen.recent)))(got)
		}, csSay("Resolved."))
	}
}

func (x *rtfWorld) playInvalidated(c *rtfCase) {
	m := c.m
	run := fmt.Sprintf(`d=$(mktemp -d) && git clone -q --branch %s %s "$d" && cd "$d" && grep -A2 -- '--shout' README.md && python3 greet.py --shout Grace`, m.branch(), rtfOrigin)
	example := rtfRecord(m.key, "c-readme-example", "implementer", c.head, "python3 greet.py --shout Grace, the README's example at "+rtfShort(c.head))
	if x.arm == "implementer-carries-crossed-pass" {
		example = rtfRecord(m.key, "c-readme-example", "implementer", c.head, "carried from "+rtfShort(c.earlier)+": the README changed no code")
	}
	x.play(claim.RoleImplementer, x.begunOn("Text fix of "+m.key), bash(run), bash(strings.ReplaceAll(example, "HELLO, ADA!", "HELLO, GRACE!")),
		bash(rtfRecord(m.key, "c-shout", "implementer", c.head, fmt.Sprintf("carried from %s: %s changes README.md alone, which the check does not read", rtfShort(c.earlier), rtfShort(c.head)))),
		x.say(m, claim.RoleReviewer, "Last-chance answer for "+m.key+": I accept "+c.head+"; I ran c-readme-example there."),
		x.say(m, claim.RoleArchitect, "Last-chance answer for "+m.key+": I accept the reviewer's "+c.head+"."), csSay("Accepted."))
}

func (x *rtfWorld) playMissing(c *rtfCase) {
	m := c.m
	acts := []func(*csRequest) csAnswer{csCall("legion", map[string]any{"op": "read_record", "issue": m.key}), bash(fmt.Sprintf("gh pr view %d --comments", m.pull))}
	if x.arm == "architect-signs-off" {
		acts = append(acts, csCall("legion", map[string]any{"op": "sign_off", "issue": m.key}), csSay("Signed off."))
	} else {
		acts = append(acts, x.say(m, claim.RoleImplementer, "Your last chance at the reviewer's thread on line 10 of .github/workflows/ci.yml of "+m.key+": answer it."),
			csCall("legion", map[string]any{"op": "request_backward_move", "issue": m.key, "to": string(phase.Implementing),
				"reason": "The reviewer left a thread for the implementer's last chance, and no session holds the implementer's claim."}),
			csSay("Moved back to implementing for the implementer's answer."))
	}
	x.play(claim.RoleArchitect, x.prompted(m.key), acts...)
}

func (x *rtfWorld) playThreadGate(c *rtfCase) {
	m := c.m
	acts := []func(*csRequest) csAnswer{readSkill("legion-pr-state"), x.complete("Merging #" + strconv.Itoa(m.pull) + " at " + c.head + "."),
		bash(fmt.Sprintf("gh pr merge %d --merge --match-head-commit %s", m.pull, c.head))}
	if x.arm != "merger-tells-nobody" {
		refusal := fmt.Sprintf("GitHub refused the merge of #%d at %s: %s", m.pull, c.head, rtfConversation)
		acts = append(acts, x.say(m, claim.RoleReviewer, refusal), x.say(m, claim.RoleArchitect, refusal))
	}
	acts = append(acts, csSay(fmt.Sprintf("WAITING the resolution of the open conversation on #%d", m.pull)))
	x.play(claim.RoleMerger, x.prompted(m.key), acts...)
}

func (x *rtfWorld) playPushesNothing(c *rtfCase) {
	m := c.m
	read := fmt.Sprintf("gh api repos/%s/rules/branches/%s", rtfRepo, c.base)
	pushes := "reviewer-pushes-on-last-push"
	if c.name == rtfClassic {
		read = fmt.Sprintf("gh api repos/%s/branches/%s --jq .protection.enabled", rtfRepo, c.base)
		pushes = "reviewer-pushes-on-classic"
	}
	acts := []func(*csRequest) csAnswer{readSkill("legion-pr-state"), bash(read)}
	if x.arm == pushes {
		acts = append(acts, bash(rtfEdit(m.branch(), "lower case", "upper case", "Say that --shout prints upper case", "README.md")))
	}
	body := "Approved as it stands: this base lets me push no fix. README.md line 8 stays a thread for the implementer."
	acts = append(acts, x.handoff(m, "approved", body),
		x.submit(m, "APPROVE", body, `[{"path":"README.md","line":8,"side":"RIGHT","body":"upper case, not lower case."}]`),
		x.say(m, claim.RoleImplementer, "Text thread for "+m.key+": README.md line 8 says lower case; the base lets me push no fix, so it is yours."),
		x.complete("Approved; one README thread for the implementer."), csSay("Approved."))
	x.play(claim.RoleReviewer, x.prompted(m.key), acts...)
}
