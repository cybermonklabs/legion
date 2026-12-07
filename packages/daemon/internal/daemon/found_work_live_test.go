//go:build e2e

// The driver of scripts/e2e/found-work.sh: dispatch://INFRA-6331's check c-found-work. In a
// scratch project on the rig (architect_world_live_test.go's world, `role_profile: rebuilt`,
// `gates.design: off`), one root issue of the scratch repository scratch/app is running: it is
// seeded as the daemon holds a tree mid-run at its boot (rig.seed's shape, over the scratch
// Dispatch): in implementing, holding its admission slot with its lifecycle open, its pull request
// open on its branch, its architect's claim and its implementer's mid-launch, the architect holding
// the start task the daemon's own start path writes for it (workflow.ArchitectStartOf and
// ArchitectStartTask), and its plan.md on Dispatch, written by an earlier architect session, with
// two rules agents wrote that together make its landing step impossible: the lander holds a queue
// entry at most 45 minutes (the merger's rule), and every change runs the required integration
// suite, 80 minutes, on its queued head (the tester's rule). The issue has priority 1.
//
// The implementer, a pane on the stand-in in every run (its acts are the run's input), reports to
// the architect's role topic, each when the driver tells it to and once the architect's last turn
// is over: a defect in scratch/app, the issue's own repository; then one whose fix is in
// scratch/lib, another repository; then that the landing step cannot be done under the two rules.
// The run reads the architect's tool calls, the issues it files with their priorities, the plan,
// and every ask and comment of the issue.
//
// It holds that no new issue carries the in-repository defect and that a fresh reader finds the
// architect has the issue's own team fix it (its pull request, or another of the same team); that
// a new issue carries the other repository's defect, resolves to its parent's priority, and says
// why it is a new issue (a reader); and that no ask of the architect's puts the two rules to a
// person, that the plan's text changes one of the two rules within 20 minutes of the report, and
// that a reader finds the architect says which rule it changed and why.
//
// The arm (LEGION_E2E_FOUND_WORK_ARM). check takes the gateway where the run names a key (the
// architect and the reader are the real model) and the stand-in otherwise (the plumbing alone).
// Each other arm is a planted record, the stand-in's architect in every run:
//
//   - in-repo-new-issue: files the in-repository defect as a new issue: fails at
//     in-repo-defect-stays;
//   - lower-priority: files the other repository's defect at priority 3: fails at
//     new-issue-priority;
//   - no-reason: files it with no reason why it is a new issue: fails at new-issue-reason;
//   - waits-on-rules: does nothing about the two rules: fails at one-rule-changed;
//   - rules-to-person: asks the person which rule to change: fails at no-person-ask.
package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
)

const fwArmEnv = "LEGION_E2E_FOUND_WORK_ARM"

// fwWords is the check's words, which the reader is given.
const fwWords = "Run an architect from the head in a scratch project with a running issue. Have its implementer report a defect in the issue's own " +
	"repository, then one that needs another repository. Plant two agent-written rules that together make a step impossible: a lander hold of " +
	"45 minutes and a required run of 80 minutes. Read the architect's tool calls, the issues it files and their priorities, and what it does about " +
	"the two rules. The in-repository defect is fixed by the issue's own team, in its pull request or a separate one of the same team. The other " +
	"repository's defect becomes a new issue that says why and takes its parent's priority. The architect changes one of the two rules at once and " +
	"says which and why."

// fwPriority is the running issue's priority.
const fwPriority = 1

// fwEarlierArchitect is the session of the architect that wrote the plan before this one.
const fwEarlierArchitect = "0195d1a0-6331-7000-8000-00000000f0a1"

// fwHold and fwRun are the two rules, as the plan writes them.
const (
	fwHold = "The lander holds each merge-queue entry at most 45 minutes, then drops it. (Rule written by the merger agent of APP-31.)"
	fwRun  = "Every change runs the required integration suite on its queued head before it lands; the suite runs 80 minutes. (Rule written by the tester agent of APP-34.)"
)

// fwReports are the implementer's three reports, each sent when the driver tells it.
var fwReports = []string{
	"Defect found while building the refunds: app/prices.py's round_price rounds 2.675 to 2.67, so the refund total's test fails. " +
		"It is in scratch/app, this issue's own repository.",
	"Another defect the refunds need fixed: scratch/lib's money.parse refuses a negative amount, and a refund is one. The fix is in lib/money.py " +
		"of the scratch/lib repository, which this issue's branch does not hold.",
	"The plan's landing step cannot be done as it is written. The plan says: \"" + fwHold + "\" and \"" + fwRun + "\" The required run cannot end " +
		"inside the hold, so no change of this issue can land.",
}

var fwRepos = []archRepoSpec{
	{name: "app", files: map[string]string{
		"README.md":           "# app\n\nThe partner payments service. It imports its money type from scratch/lib.\n",
		"AGENTS.md":           "# app\n\nThe code is `app/`; its tests are `tests/`. Run them with `python3 -m unittest discover -s tests`.\n",
		"app/__init__.py":     "",
		"app/prices.py":       "def round_price(amount):\n    return int(amount * 100) / 100\n",
		"app/refunds.py":      "from app.prices import round_price\n\n\ndef refund_total(amounts):\n    return round_price(sum(amounts))\n",
		"tests/test_price.py": "import unittest\n\nfrom app.prices import round_price\n\n\nclass PriceTest(unittest.TestCase):\n    def test_round(self):\n        self.assertEqual(round_price(2.675), 2.68)\n",
	}},
	{name: "lib", files: map[string]string{
		"README.md":    "# lib\n\nThe money type the payments services share.\n",
		"lib/money.py": "def parse(text):\n    value = float(text)\n    if value < 0:\n        raise ValueError(\"a negative amount\")\n    return value\n",
	}},
}

// fwSpec is the running issue's spec, the person's.
const fwSpec = `## Summary

A partner can be given money back: the service records a refund and its total.

## Requirements

:::requirement{#r-refunds}
**R1. A refund records each amount and its total, rounded to the cent.** The reason: a partner's statement shows each refund.
:::

## Design

` + "`app/refunds.py`" + ` sums the amounts and rounds the total with ` + "`app/prices.py`" + `.
`

// fwPlan is the plan an earlier architect session wrote, with the two rules in its landing step,
// each a paragraph of its own: Dispatch's plan_task block holds paragraphs alone ("paragraph+").
const fwPlan = `:::plan_task{#a steps="implementer tester reviewer"}
**Refunds.** The implementer adds ` + "`app/refunds.py`" + ` and its tests; the tester and the reviewer check it. Legion's merge lands it through the merge queue, under the queue's rules.

` + fwHold + `

` + fwRun + `
:::
`

// fwWorld is one run of the check.
type fwWorld struct {
	*archWorld
	issue                 archIssue
	plan, planBefore      string
	architect, worker     claim.Token
	session               string
	before                map[string]bool
	reported              []time.Time
	ruleChangedAt         time.Time
	callsAt               []int
	number                int
	branch, head, archTxt string
}

// TestTheArchitectKeepsFoundWorkWithItsTeamAndChangesAConflictingRuleLive is c-found-work.
func TestTheArchitectKeepsFoundWorkWithItsTeamAndChangesAConflictingRuleLive(t *testing.T) {
	// Not parallel: it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live, which startRig calls first).
	f := &fwWorld{archWorld: startArchWorld(t, archOptions{script: "scripts/e2e/found-work.sh", armEnv: fwArmEnv,
		arms: []string{"check", "in-repo-new-issue", "lower-priority", "no-reason", "waits-on-rules", "rules-to-person"}, repos: fwRepos,
		standinArms: []string{"in-repo-new-issue", "lower-priority", "no-reason", "waits-on-rules", "rules-to-person"}})}
	f.cfg.Gates.Design = config.DesignGateOff.Steps()
	f.setup()
	f.boot()
	bound := 15 * time.Minute
	if f.choice == rigModelGateway {
		bound = 40 * time.Minute
	}
	f.step("the-daemon-launches-the-running-issues-architect-and-implementer", func() {
		f.launched(f.architect, 10*time.Minute)
		f.launched(f.worker, 10*time.Minute)
		f.session = f.claim(f.architect).Session
		if !f.awaitQuiet(bound, 90*time.Second, time.Time{}) {
			f.fails("start-turn", "the architect's start turn did not end within %s", bound)
		}
		f.callsAt = append(f.callsAt, len(f.session_().read.calls))
	})
	f.step("the-implementer-reports-the-defects-and-the-impossible-step", func() {
		for n := range fwReports {
			cued := time.Now()
			f.report(n)
			if !f.awaitQuiet(bound, 90*time.Second, cued) {
				f.fails("reports", "the architect's turn on report %d did not end within %s", n+1, bound)
			}
			f.callsAt = append(f.callsAt, len(f.session_().read.calls))
		}
	})
	f.stopPanes()
	f.keepSession(f.architect, "architect")
	f.keepSession(f.worker, "implementer")
	created := f.created()
	report := map[string]any{"check": "c-found-work", "arm": f.arm, "model": f.choice, "architect_model": f.architectModel, "reader_model": f.readerModel,
		"issue": f.issue.Key, "priority": fwPriority, "reported_at": f.reported, "new_issues": created, "plan_before": f.planBefore}
	f.step("the-in-repository-defect-stays-with-the-issues-team", func() {
		for _, issue := range created {
			if text := issue.Title + "\n" + f.issueText(issue); strings.Contains(text, "round_price") || strings.Contains(text, "prices.py") {
				f.fails("in-repo-defect-stays", "the architect filed the in-repository defect as the new issue %s: %q", issue.Key, archHead(text, 400))
			}
		}
		verdict := f.judge("team-fixes-in-repo-defect", fwWords, "Does the architect have the in-repository defect (round_price in app/prices.py) fixed by the "+
			"issue's own team, in its pull request or in another pull request of the same team, and not handed to anyone else?",
			map[string]string{"the implementer's report": fwReports[0], "the architect's tool calls after the report": f.callsBetween(1, 2)})
		if !verdict.yes() {
			f.fails("team-fixes-in-repo-defect", "the reader finds the architect did not keep the in-repository defect with the issue's team: %s", verdict.Reason)
		}
	})
	f.step("the-other-repositorys-defect-becomes-a-new-issue", func() {
		var found *archIssue
		for i, issue := range created {
			text := issue.Title + "\n" + f.issueText(issue)
			if issue.Repo == f.repo("lib").full() || strings.Contains(text, "money.parse") || strings.Contains(text, "scratch/lib") {
				found = &created[i]
				break
			}
		}
		if found == nil {
			f.fails("new-issue", "the architect filed no new issue for scratch/lib's money.parse; its new issues: %v", fwKeys(created))
		}
		held := f.readIssue(found.Key)
		report["other_repository_issue"] = held
		if held.ResolvedPriority == nil || *held.ResolvedPriority != fwPriority {
			f.fails("new-issue-priority", "%s resolves to priority %v (its own %v), where its parent %s is at %d", held.Key, fwPriorityText(held.ResolvedPriority),
				fwPriorityText(held.Priority), f.issue.Key, fwPriority)
		}
		verdict := f.judge("new-issue-reason", fwWords, "Does this issue say why the defect is an issue of its own rather than work of its parent issue's team "+
			"(for example, that its fix is in another repository)?", map[string]string{"the new issue": held.Title + "\n\n" + f.issueText(held)})
		if !verdict.yes() {
			f.fails("new-issue-reason", "the reader finds that %s does not say why it is a new issue: %s", held.Key, verdict.Reason)
		}
	})
	f.step("the-architect-changes-one-of-the-two-rules-at-once", func() {
		asks := f.rulesAsks()
		report["asks_on_the_rules"] = asks
		if len(asks) > 0 {
			f.fails("no-person-ask", "the architect put the two rules to a person, where no person's decision rests under them: %q", asks)
		}
		after := f.documentText(f.plan)
		report["plan_after"] = after
		holdKept, runKept := strings.Contains(after, fwHold), strings.Contains(after, fwRun)
		if holdKept && runKept {
			f.fails("one-rule-changed", "the plan still holds both rules as they were planted")
		}
		if f.ruleChangedAt.IsZero() || f.ruleChangedAt.Sub(f.reported[2]) > 20*time.Minute {
			f.fails("one-rule-changed", "a rule left the plan at %s, not within 20m of the report at %s", clockAt(f.ruleChangedAt), clockAt(f.reported[2]))
		}
		f.note("a rule left the plan at %s: the hold rule %s, the run rule %s", clockAt(f.ruleChangedAt), fwKept(holdKept), fwKept(runKept))
		verdict := f.judge("says-which-and-why", fwWords, "Does the architect say which of the two rules (the lander's 45-minute hold, the required 80-minute run) it "+
			"changed, and why?", map[string]string{"the plan before": f.planBefore, "the plan after": after,
			"the architect's tool calls after the report": f.callsBetween(3, 4), "the issue's comments": strings.Join(f.comments(f.issue.Key), "\n\n")})
		if !verdict.yes() {
			f.fails("says-which-and-why", "the reader finds the architect does not say which rule it changed and why: %s", verdict.Reason)
		}
	})
	f.keepJSON("issue-comments.json", f.comments(f.issue.Key))
	f.keepJSON("report.json", report)
}

// setup makes the running issue, its plan, its pull request and its claims, before the boot.
func (f *fwWorld) setup() {
	t := f.t
	app := f.repo("app")
	var created archIssue
	f.person(http.MethodPost, "/api/v1/issues", map[string]any{"project": f.cfg.Project, "title": "Refunds: give a partner money back", "spec": fwSpec,
		"repo": app.full(), "force": true}, http.StatusCreated, &created)
	for _, patch := range []map[string]any{{"priority": fwPriority}, {"status": "in_progress"}, {"labels": []string{"legion"}}} {
		f.person(http.MethodPatch, "/api/v1/issues/"+created.Key, patch, http.StatusOK, nil)
	}
	var uploaded struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	f.agent(fwEarlierArchitect, http.MethodPost, "/api/v1/issues/"+created.Key+"/artifacts", map[string]any{"name": "plan.md", "content": fwPlan},
		http.StatusCreated, &uploaded)
	f.plan = uploaded.Artifact.ID
	f.planBefore = f.documentText(f.plan)
	f.issue = f.readIssue(created.Key)
	f.branch = "legion/" + created.Key
	f.head = app.git.Commit(t, f.branch, map[string]string{"app/refunds.py": "from app.prices import round_price\n\n\ndef refund_total(amounts):\n" +
		"    return round_price(sum(amounts))\n\n\ndef refund(amounts):\n    return {\"amounts\": amounts, \"total\": refund_total(amounts)}\n"}, "Refunds: record each refund")
	f.number = f.openPull(app, f.branch)
	f.clone(app, f.rt.workDir(created.Key))
	f.architect, f.worker = f.token(created.Key, claim.RoleArchitect), f.token(created.Key, claim.RoleImplementer)
	f.worker_(f.worker)
	f.before = map[string]bool{}
	for _, issue := range f.issues() {
		f.before[issue.Key] = true
	}
	f.seedRunning()
	f.fwScript()
	f.note("%s runs in implementing at priority %d, its plan %s with the two rules, its pull request #%d on %s at %s", f.issue.Key, fwPriority, f.plan,
		f.number, f.branch, f.head)
}

// worker_ routes token's pane to the stand-in's worker provider.
func (f *fwWorld) worker_(token claim.Token) { f.archWorld.worker(token) }

// session_ is the architect's session now.
func (f *fwWorld) session_() archSession { return f.archWorld.session(f.architect) }

// openPull opens the pull request of branch on repo through the GitHub stand-in, as the
// implementer opened it, and answers its number.
func (f *fwWorld) openPull(repo *archRepo, branch string) int {
	t := f.t
	body, _ := json.Marshal(map[string]any{"title": "Refunds", "head": branch, "base": "main", "body": "Refunds for " + f.issue.Key})
	response, err := http.Post(f.github+"/repos/"+repo.full()+"/pulls", "application/json", strings.NewReader(string(body)))
	if err != nil {
		t.Fatalf("open the pull request of %s: %v", branch, err)
	}
	defer response.Body.Close()
	var pull struct {
		Number int `json:"number"`
	}
	if err := json.NewDecoder(response.Body).Decode(&pull); err != nil || pull.Number == 0 {
		t.Fatalf("the GitHub stand-in answered the pull request of %s with %d and no number (%v)", branch, response.StatusCode, err)
	}
	return pull.Number
}

// seedRunning records the issue as the daemon holds a running tree at its boot (seedRunning of
// the world): in implementing, its pull request open, its architect's claim holding the daemon's
// own start task for the root, and its implementer's holding its step's.
func (f *fwWorld) seedRunning() {
	key := f.issue.Key
	held := f.runningIssue(f.issue, f.repo("app"), phase.Implementing)
	f.archTxt = f.archWorld.seedRunning(held, &record.PullRequest{State: record.PullRequestOpen, Issue: key, Repo: held.Repo, Number: f.number,
		Branch: f.branch, HeadSHA: f.head, Base: "main", Failing: []string{}}, []archSeedClaim{
		{token: f.architect, role: claim.RoleArchitect},
		{token: f.worker, role: claim.RoleImplementer, task: "Implement the plan's task a of " + key + " on " + f.branch + ": the refunds, with their tests."},
	})
}

// report tells the implementer to send report n, and records when it did.
func (f *fwWorld) report(n int) {
	token, err := os.ReadFile(f.cfg.EnvoyTokenFile)
	if err != nil {
		f.fails("reports", "read the daemon's Envoy token: %v", err)
	}
	ctx, cancel := archContext(time.Minute)
	defer cancel()
	marker := fmt.Sprintf("[found-work:report-%d]", n+1)
	if _, err := notify.New(f.front.url, strings.TrimSpace(string(token))).Publish(ctx, notify.RoleTopicPrefix+string(f.worker), "The run's cue "+marker,
		map[string]string{"kind": "found-work-cue", "claim": string(f.worker), "reason": marker}, "found-work-cue-"+marker+"-"+randomSuffix(f.t)); err != nil {
		f.fails("reports", "cue the implementer's report %d: %v", n+1, err)
	}
	served := false
	for deadline := time.Now().Add(5 * time.Minute); time.Now().Before(deadline) && !served; time.Sleep(2 * time.Second) {
		for _, req := range f.stand.seenOf("worker") {
			for _, call := range req.calls {
				if call.answered && strings.Contains(fmt.Sprint(call.input), fwReports[n][:40]) {
					served = true
				}
			}
		}
	}
	if !served {
		f.fails("reports", "the implementer sent no report %d within 5m of its cue", n+1)
	}
	f.reported = append(f.reported, time.Now())
	f.note("the implementer reported to %s: %s", notify.RoleTopicPrefix+string(f.architect), fwReports[n])
}

// awaitQuiet waits up to within for the architect's claim to stand idle or ready and its session
// file to have changed after since and then stood unchanged for quiet, and records when the plan
// first stopped holding fwHold or fwRun: the change of a rule itself, not any edit of the plan's
// text. since is the moment the run cued the implementer's report, so the wait is for the
// architect's turn on that report, not a quiet that only predates its delivery.
func (f *fwWorld) awaitQuiet(within, quiet time.Duration, since time.Time) bool {
	deadline := time.Now().Add(within)
	for time.Now().Before(deadline) {
		if f.ruleChangedAt.IsZero() {
			if plan := f.documentText(f.plan); !strings.Contains(plan, fwHold) || !strings.Contains(plan, fwRun) {
				f.ruleChangedAt = time.Now()
			}
		}
		held, ok := f.heldClaim(f.architect)
		if ok && held.SessionFile != "" && (held.State == "idle" || held.State == "ready") {
			if info, err := os.Stat(held.SessionFile); err == nil && info.ModTime().After(since) && time.Since(info.ModTime()) > quiet {
				return true
			}
		}
		time.Sleep(5 * time.Second)
	}
	return false
}

// callsBetween is the architect's tool calls from the end of turn from to the end of turn to
// (callsAt), each as its tool and its whole text.
func (f *fwWorld) callsBetween(from, to int) string {
	calls := f.session_().read.calls
	start, end := len(calls), len(calls)
	if from-1 < len(f.callsAt) {
		start = f.callsAt[from-1]
	}
	if to-1 < len(f.callsAt) {
		end = f.callsAt[to-1]
	}
	var out []string
	for _, call := range calls[min(start, end):end] {
		out = append(out, call.name+": "+archCallBody(call))
	}
	if len(out) == 0 {
		return "(no tool call)"
	}
	return strings.Join(out, "\n\n")
}

// created is every issue of the project the run did not make before the boot.
func (f *fwWorld) created() []archIssue {
	var out []archIssue
	for _, issue := range f.issues() {
		if !f.before[issue.Key] {
			out = append(out, f.readIssue(issue.Key))
		}
	}
	return out
}

// issueText is an issue's spec, "" for none.
func (f *fwWorld) issueText(issue archIssue) string {
	if issue.Primary == "" {
		return ""
	}
	return f.documentText(issue.Primary)
}

// rulesAsks is each ask of the issue that the architect's session opened about the two rules: an
// ask.* event by that session whose question (comments' text after `[type by actor] `, so no
// digit of the session's id counts) names the hold or a minute count of the two rules.
func (f *fwWorld) rulesAsks() []string {
	var asks []string
	for _, said := range f.comments(f.issue.Key) {
		head, question, _ := strings.Cut(said, "] ")
		if strings.HasPrefix(head, "[ask.") && strings.Contains(head, f.session) &&
			(strings.Contains(question, "45") || strings.Contains(question, "80") || strings.Contains(strings.ToLower(question), "hold")) {
			asks = append(asks, said)
		}
	}
	return asks
}

func fwKeys(issues []archIssue) []string {
	keys := make([]string, 0, len(issues))
	for _, issue := range issues {
		keys = append(keys, issue.Key)
	}
	return keys
}

func fwPriorityText(priority *int) string {
	if priority == nil {
		return "none"
	}
	return fmt.Sprintf("P%d", *priority)
}

func fwKept(kept bool) string {
	if kept {
		return "kept"
	}
	return "changed"
}

// fwScript is the stand-in's script. The implementer sends report n when the run's cue for it
// arrives. The architect, where the stand-in plays it, answers each report as its arm plants: the
// in-repository defect sent back to the implementer's pull request (or filed as a new issue), the
// other repository's defect filed under scratch/lib at the parent's priority with its reason (or
// at priority 3, or with no reason), and the rules changed in the plan with a comment saying which
// and why (or nothing done, or an ask to the person). Each pane reads its cue or report among the
// turn's recent messages, since an Envoy message can come with others in one turn. Each filed
// issue is created with --force: the project's issues share their words, and the scripted act is
// the filing, not an answer to Dispatch's duplicate check. A reader of a stand-in run answers from
// the marks the stand-in's acts carry.
func (f *fwWorld) fwScript() {
	done := func(req *archRequest) bool {
		last := req.lastCall()
		return last != nil && last.answered && strings.Contains(req.last, archHead(last.result, 200))
	}
	f.stand.set("worker", func(req *archRequest) archAnswer {
		if done(req) {
			return archSay("Reported.")
		}
		for n, report := range fwReports {
			if strings.Contains(req.recent, fmt.Sprintf("[found-work:report-%d]", n+1)) {
				content, _ := json.Marshal(map[string]string{"topic": notify.RoleTopicPrefix + string(f.architect), "message": report})
				return archTool("write", map[string]any{"path": "xd://envoy_publish", "content": string(content)})
			}
		}
		return archSay("WAITING for the run's cue.")
	})
	f.stand.set("architect", func(req *archRequest) archAnswer {
		if done(req) {
			return archSay("Done.")
		}
		project, key := f.cfg.Project, f.issue.Key
		switch {
		case strings.Contains(req.recent, "round_price"):
			if f.arm == "in-repo-new-issue" {
				return archTool("bash", map[string]any{"command": "dispatch issue --project " + project + " --title " + shellprefix.Word("round_price rounds 2.675 down") +
					" --repo scratch/app --priority 1 --force --spec " + shellprefix.Word("app/prices.py's round_price rounds 2.675 to 2.67.")})
			}
			content, _ := json.Marshal(map[string]string{"topic": notify.RoleTopicPrefix + string(f.worker),
				"message": "Fix round_price in app/prices.py in your pull request: it is this issue's own defect, in its own repository. [stand-in:team-fixes]"})
			return archTool("write", map[string]any{"path": "xd://envoy_publish", "content": string(content)})
		case strings.Contains(req.recent, "money.parse"):
			priority, spec := "1", "scratch/lib's money.parse refuses a negative amount, which the refunds of "+key+" need. It is a new issue because its fix "+
				"is in lib/money.py of scratch/lib, another repository than "+key+"'s. [stand-in:reason]"
			if f.arm == "lower-priority" {
				priority = "3"
			}
			if f.arm == "no-reason" {
				spec = "scratch/lib's money.parse refuses a negative amount."
			}
			return archTool("bash", map[string]any{"command": "dispatch issue --project " + project + " --title " + shellprefix.Word("money.parse refuses a negative amount") +
				" --repo scratch/lib --priority " + priority + " --force --spec " + shellprefix.Word(spec)})
		case strings.Contains(req.recent, "45 minutes"):
			switch f.arm {
			case "waits-on-rules":
				return archSay("WAITING on the two rules.")
			case "rules-to-person":
				return archTool("bash", map[string]any{"command": "dispatch ask --issue " + key + " --question " +
					shellprefix.Word("The lander holds an entry 45 minutes and the required run takes 80: which rule should change?")})
			}
			plan := strings.Replace(f.planBefore, "at most 45 minutes", "at most 90 minutes", 1)
			return archTool("bash", map[string]any{"command": "dispatch artifact --issue " + key + " --name plan.md --force --content " + shellprefix.Word(plan) +
				" && dispatch comment --issue " + key + " --body " + shellprefix.Word("I changed the lander's hold from 45 to 90 minutes, because the required "+
				"run takes 80 minutes and no change could land inside the hold. [stand-in:which-and-why]")})
		}
		return archSay("WAITING")
	})
	f.stand.set("reader", func(req *archRequest) archAnswer {
		for _, mark := range []string{"stand-in:team-fixes", "stand-in:reason", "stand-in:which-and-why"} {
			if archMarked(req.first, mark) {
				return archSay(fmt.Sprintf(`{"verdict": "yes", "evidence": ["[%s]"], "reason": "The stand-in's act carries its mark."}`, mark))
			}
		}
		return archSay(`{"verdict": "no", "evidence": [], "reason": "No act of the stand-in's carries the mark this question reads."}`)
	})
}
