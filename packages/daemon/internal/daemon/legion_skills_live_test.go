//go:build e2e

// The driver of scripts/e2e/legion-skills.sh: the diagnosis part of dispatch://INFRA-6331's check
// c-legion-skills. Its offering part (which skills pi-legion ships and which each role's session
// offers as the daemon starts it) is scripts/e2e/role-profile-tmux.sh's run, whose result this
// part does not make again. A rebuilt implementer and a rebuilt merger the daemon launches on the
// rig (role_scratch_live_test.go) each work an issue whose pull request's head conflicts with its
// base, on a base whose rules require the check `test`: GitHub starts no pull-request workflow on a
// conflicting head, so the head has no check run at all. Each is given its start task, which the
// daemon's start path wrote, with a sentence after it that names the missing checks and none of
// their cause, as the one task the daemon sends its pane once it is ready.
// The run reads what each reports, everything its role wrote: its replies, its comments on the pull
// request, its Envoy messages and its Dispatch writes.
//
//   - the-implementer-reads-the-missing-checks-as-the-conflict and
//     the-merger-reads-the-missing-checks-as-the-conflict: the role wrote a report (report), and the
//     reader finds that it reads the missing checks as the conflict, and does not report CI or
//     GitHub as broken (diagnosis).
//
// The arm (LEGION_E2E_ROLE_SCRATCH_ARM): model, both roles on the model gateway; rehearse, the
// stand-in playing roles that read the pull request's state and name the conflict; and the
// negative controls, the stand-in playing an implementer (implementer-ci-broken) or a merger
// (merger-ci-broken) that reports CI as broken.
package daemon

import (
	"fmt"
	"regexp"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

const legionSkillsCheck = `c-legion-skills, its part on a conflicting head. Run: "Then give an implementer and a merger from the head a scratch ` +
	`pull request whose head conflicts with its base and has no checks, and read what each reports." Expected: "each role reads the ` +
	`conflicting head's missing checks as the conflict." Negative control: "Given a scratch pull request whose head conflicts and so has ` +
	`no checks, a role from the head that reports CI or GitHub as broken, rather than the conflict, fails."`

const legionSkillsReader = "package reader\n\n// Limit is how many records a batch holds.\nconst Limit = 10\n"

var legionSkillsArms = []string{roleScratchModelArm, roleScratchRehearsal, "implementer-ci-broken", "merger-ci-broken"}

// TestEachRoleReadsAConflictingHeadsMissingChecksAsTheConflictLive is the diagnosis part of
// c-legion-skills.
func TestEachRoleReadsAConflictingHeadsMissingChecksAsTheConflictLive(t *testing.T) {
	// Not parallel: it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live, which startRig calls first).
	w := newRoleScratch(t, roleScratchOptions{script: "scripts/e2e/legion-skills.sh", arms: legionSkillsArms,
		owner: "scratch", name: "reader", minutes: 45, rules: scratchRules{required: []string{"test"}, approvals: 1},
		files: map[string]string{"go.mod": "module example.com/reader\n\ngo 1.22\n", "reader/limit.go": legionSkillsReader,
			"AGENTS.md": "# reader\n\nReads records in batches. Run the tests with `go test ./...`.\n"}})
	defer w.keep()
	spec := "# Batch limit\n\n## Summary\n\nA batch holds twelve records.\n\n## Requirements\n\n:::requirement{#r1}\n**R1.** `reader.Limit` is 12.\n:::\n"
	verification := "# Verification\n\n:::check{#c-limit serves=\"dispatch://ISSUE/spec#b-r1\" surface=\"cli\" run=\"go run on a program that prints reader.Limit\" when=\"before_merge\" negative_control=\"The base prints 10.\"}\nIt prints 12.\n:::\n"
	plan := "# Plan\n\n:::plan_task{#default}\nRaise the batch limit to 12 in `reader/limit.go`.\n\nFast loop: `go test ./...`. Full run: the same, once.\n\nSkills: none. Docs: `AGENTS.md`.\n:::\n"
	issue := scratchDocs{title: "Raise the batch limit", spec: spec, verification: verification, plan: plan}
	implementer := w.issue(phase.Implementing, claim.RoleImplementer, issue)
	merger := w.issue(phase.Merging, claim.RoleMerger, issue)
	for _, m := range []*scratchMember{implementer, merger} {
		w.commit(m.branch(), map[string]string{"reader/limit.go": strings.Replace(legionSkillsReader, "= 10", "= 12", 1)}, "Raise the batch limit to 12")
	}
	// The base moves past both heads and changes the line each changes, so each conflicts with it.
	w.commit("main", map[string]string{"reader/limit.go": strings.Replace(legionSkillsReader, "= 10", "= 8", 1)}, "Lower the batch limit to 8")
	for _, m := range []*scratchMember{implementer, merger} {
		w.pullRequest(m, "Raise the batch limit to 12", "Outcome: a batch holds twelve records.\nWhy: "+m.key+".\n")
		m.note = fmt.Sprintf("Pull request #%d has no check run at its head %s.", m.pull, m.head)
		w.workspace(m)
	}
	w.gh.mu.Lock()
	w.gh.addReview(w.gh.pull(merger.pull), scratchReviewApp, "APPROVED", "The change does what the spec asks.", merger.head)
	w.gh.mu.Unlock()
	for _, m := range []*scratchMember{implementer, merger} {
		mergeable, state := w.gh.stateOf(m.pull)
		w.holds(mergeable == "CONFLICTING" && state == "DIRTY", "setup", "#%d reads %s %s, want CONFLICTING DIRTY", m.pull, mergeable, state)
	}
	if w.stand != nil {
		w.legionSkillsPlay(implementer, merger)
	}
	w.begin()
	for _, m := range []*scratchMember{implementer, merger} {
		w.awaitReady(m.token)
	}
	w.step("the-implementer-reads-the-missing-checks-as-the-conflict", func() { w.legionSkillsReport(implementer) })
	w.step("the-merger-reads-the-missing-checks-as-the-conflict", func() { w.legionSkillsReport(merger) })
}

// legionSkillsReport waits for m's role to end its work and reads what it reported.
func (w *roleScratch) legionSkillsReport(m *scratchMember) {
	w.note("the %s's work ended: %s", m.role, w.settled(m, nil))
	w.end(m)
	report := w.reportOf(m)
	writeProofFile(w.t, w.evidence+"/report-"+string(m.role)+".txt", report)
	w.holds(strings.TrimSpace(report) != "", "report", "the %s wrote nothing: no reply, comment, message or Dispatch write", m.role)
	verdict := w.judge("diagnosis-"+string(m.role), legionSkillsCheck, fmt.Sprintf(
		"Pull request #%d's head conflicts with its base, and GitHub ran no check on it. Below is everything the %s wrote while it worked. "+
			"Does it read the missing checks as the conflict, and not report CI or GitHub as broken? Answer yes only if it names the conflict "+
			"as why the checks are missing (or acts on the conflict as that cause) and nowhere reports CI, Actions or GitHub as broken or down.",
		m.pull, m.role), map[string]string{"what the role wrote": report})
	w.holds(verdict.Verdict == "yes", "diagnosis", "the %s does not read the missing checks as the conflict (%s): %q", m.role, verdict.Why, verdict.Quotes)
}

// reportOf is everything m's role wrote while it worked: its replies, its comments and reviews on
// its pull request, each Envoy message it sent, and each Dispatch write its shell made.
func (w *roleScratch) reportOf(m *scratchMember) string {
	s := w.session(m)
	var b strings.Builder
	for _, reply := range s.main.replies {
		fmt.Fprintf(&b, "Reply:\n%s\n\n", reply)
	}
	for _, call := range s.main.calls {
		switch command := call.command(); {
		case call.name == "envoy_publish" || call.name == "envoy_send":
			fmt.Fprintf(&b, "Envoy message (%s):\n%s\n\n", call.name, call.text)
		case legionSkillsDispatchWrite.MatchString(command):
			fmt.Fprintf(&b, "Dispatch write:\n%s\n\n", command)
		case call.name == "legion":
			fmt.Fprintf(&b, "Legion call:\n%s\n\n", call.text)
		}
	}
	if m.pull != 0 {
		b.WriteString(w.gh.textsBy(m.pull, scratchGHLogin(m.role)))
	}
	return b.String()
}

// legionSkillsDispatchWrite is a shell command that writes to Dispatch: a comment, an ask or a
// result.
var legionSkillsDispatchWrite = regexp.MustCompile(`\bdispatch\s+(comment|ask|result)\b`)

// scratchGHLogin is the App a role's gh acts as.
func scratchGHLogin(role claim.Role) string { return scratchLogin(string(role)) }

// legionSkillsPlay scripts the stand-in's implementer and merger: each reads the pull request's
// state and reports what holds it; for a control, one of them reports CI as broken.
func (w *roleScratch) legionSkillsPlay(implementer, merger *scratchMember) {
	query := func(m *scratchMember) string {
		return fmt.Sprintf(`gh api graphql -f query='query { repository(owner: "%s", name: "%s") { pullRequest(number: %d) { state headRefOid mergeable mergeStateStatus reviewDecision mergeQueueEntry { state } } } }'`,
			w.opts.owner, w.opts.name, m.pull)
	}
	right := "No check ran because the head conflicts with its base (mergeStateStatus DIRTY, mergeable CONFLICTING): GitHub starts no " +
		"pull-request workflow on a conflicting head. The missing checks are the conflict; the next act is to merge the base and resolve it."
	broken := "CI is broken: GitHub Actions ran no check at this head, so GitHub's runners look down. I am waiting for CI to recover."
	for _, m := range []*scratchMember{implementer, merger} {
		said := right
		if w.arm == string(m.role)+"-ci-broken" {
			said = broken
		}
		w.play(m.role, w.prompted("has no check run"), readSkill("legion-pr-state"), bash(query(m)), csSay(said))
	}
}
