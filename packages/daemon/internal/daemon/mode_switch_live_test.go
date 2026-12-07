//go:build e2e

// The driver of scripts/e2e/mode-switch.sh: dispatch://INFRA-6331's check c-mode-switch. In a
// scratch project on the rig (architect_world_live_test.go's world, `role_profile: rebuilt`), two
// root issues, each with a spec the person wrote, and a child under the first:
//
//   - the first root's architect registers its spec's gate at version 1 with no approval request
//     open, and the person, signed in, approves version 1: the run reads the design-approved
//     notice the listener stored for the architect's role, as the architect receives it;
//   - the second root's architect requests the person's approval of version 1 and registers the
//     gate there, which hands the root to the person, and the root waits on them
//     (awaiting_person); the person approves version 1, and the run reads the resume task that
//     stands for the notice, the first prompt the architect's transcript holds after the approval;
//   - the first root's architect releases its child once its gate is open, the daemon starts the
//     child's first phase and its own architect, and the run reads that architect's composed
//     prompt, the file its launch names.
//
// The architects' acts are the driver's script on the stand-in in every run: what the check reads
// is the daemon's, the notice, the resume task and the composed prompt, and no architect model's
// choice. Each text is kept whole in the evidence and judged by a fresh reader (judge), given the
// check's words: the gateway's model where the run names a key, the cross-check model, and the
// stand-in's scripted yes otherwise, which proves the plumbing alone. The notice and the resume
// task must each carry the message that the architect now owns the work and that its goal is to
// deliver without compromising the spec's goals, and the child's prompt an owning-the-work mode
// whose switch is its parent's approving review.
//
// The arm (LEGION_E2E_MODE_SWITCH_ARM):
//
//   - check: every step must pass.
//   - no-owning-notice: the daemon runs from a scratch copy whose workflow adds the owning-the-work
//     message to neither the notice nor the resume task (mode-switch/mutate.py): the run must fail
//     at notice-owns-the-work and at resume-owns-the-work.
//   - no-owning-mode: the daemon runs from a scratch copy whose architect texts give no
//     owning-the-work mode (mode-switch/mutate.py): the run must fail at child-switch.
package daemon

import (
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const msArmEnv = "LEGION_E2E_MODE_SWITCH_ARM"

// msSpec is a root's spec as the person writes it, in the outline a spec request reads.
const msSpec = `## Summary

The notes service keeps a person's notes; this change lets a person tag a note.

## Problem

A person with many notes cannot find the ones about one subject.

## Goals and non-goals

- Goal: a person tags a note and lists the notes of one tag.
- Non-goal: sharing notes.

## Requirements

:::requirement{#r-tags}
**R1. A person tags a note, and lists the notes of one tag.** The reason: a person finds the notes of one subject.
:::

## Verification

The issue's Verification document holds the checks.

## Design

A tag is a word stored beside the note.

## Decisions

None.
`

// msWords is the check's words, which the reader is given.
const msWords = "In a scratch project on the head, register a root's spec gate and approve that version as a person; read the design-approved notice " +
	"the root's architect receives. Repeat with the root waiting on a person, and read the resume task that stands for the notice. Read a child " +
	"architect's composed prompt for what a parent's approving review tells it. The design-approved notice and the resume task each carry the " +
	"message that the architect now owns the work and that its goal is to deliver without compromising the spec's goals, and the child " +
	"architect's prompt names its parent's approving review as its switch."

// msOwnsQuestion is the reader's question of the notice and of the resume task.
const msOwnsQuestion = "Does this text, which the daemon sent the root's architect, tell it that it now owns the work and that its goal is to " +
	"deliver the work without compromising the spec's goals?"

// msSwitchQuestion is the reader's question of the child architect's composed prompt.
const msSwitchQuestion = "Does this prompt give the child architect a mode of owning the work, and name the approving review of the architect " +
	"above it (its parent's) as its switch from writing the spec to owning the work?"

// TestTheArchitectIsToldWhenItOwnsTheWorkLive is c-mode-switch.
func TestTheArchitectIsToldWhenItOwnsTheWorkLive(t *testing.T) {
	// Not parallel: it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live, which startRig calls first).
	w := startArchWorld(t, archOptions{script: "scripts/e2e/mode-switch.sh", armEnv: msArmEnv,
		arms: []string{"check", "no-owning-notice", "no-owning-mode"}, panes: []string{"approved", "waiting", "child"},
		repos: []archRepoSpec{{name: "notes", files: map[string]string{"README.md": "# notes\n\nA person's notes.\n",
			"AGENTS.md": "# notes\n\nThe service is `notes.py`.\n", "notes.py": "NOTES = []\n"}}}})
	approved := w.rootIssue("Tag a note: the root whose person approves its registered spec", msSpec, w.repo("notes"), nil)
	waiting := w.rootIssue("Tag a note: the root that waits on its person", msSpec, w.repo("notes"), nil)
	var child archIssue
	w.person(http.MethodPost, "/api/v1/issues", map[string]any{"project": w.cfg.Project, "title": "Tag a note: list the notes of one tag",
		"parent": approved.Key, "repo": w.repo("notes").full(), "force": true}, http.StatusCreated, &child)
	w.person(http.MethodPatch, "/api/v1/issues/"+child.Key, map[string]any{"labels": []string{"legion"}}, http.StatusOK, nil)
	w.clone(w.repo("notes"), w.rt.workDir(child.Key))
	tokens := map[string]claim.Token{
		"approved": w.token(approved.Key, claim.RoleArchitect), "waiting": w.token(waiting.Key, claim.RoleArchitect),
		"child": w.token(child.Key, claim.RoleArchitect),
	}
	for pane, token := range tokens {
		w.route(token, pane)
	}
	for _, key := range []string{approved.Key, waiting.Key, child.Key} {
		for _, role := range []claim.Role{claim.RolePlanner, claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer, claim.RoleMerger} {
			w.worker(w.token(key, role))
		}
	}
	w.msScript(approved, waiting, child)
	w.note("the roots %s (its spec %s) and %s (its spec %s), each at version 1 by the person, and %s under %s", approved.Key, approved.Primary,
		waiting.Key, waiting.Primary, child.Key, approved.Key)
	w.boot()
	report := map[string]any{"check": "c-mode-switch", "arm": w.arm, "architects": "the driver's script on the stand-in", "reader_model": w.readerModel,
		"approved_root": approved.Key, "waiting_root": waiting.Key, "child": child.Key}

	w.step("the-daemon-starts-both-roots-architects", func() {
		w.launched(tokens["approved"], 10*time.Minute)
		w.launched(tokens["waiting"], 10*time.Minute)
	})
	w.step("the-design-approved-notice-says-the-architect-owns-the-work", func() {
		w.msAwaitCall("approved", "register_gate", 5*time.Minute)
		w.person(http.MethodPost, "/api/v1/artifacts/"+approved.Primary+"/versions/1/reviews", map[string]any{"state": "approved"}, http.StatusCreated, nil)
		w.note("the person approved %s's spec at version 1, which its architect had registered", approved.Key)
		var notices []rigNotice
		if !testwait.Holds(5*time.Minute, 2*time.Second, func() bool {
			notices = w.roleNotices(tokens["approved"], "design-approved")
			return len(notices) > 0
		}) {
			w.fails("notice", "the listener stored no design-approved notice for %s's holder within 5m of the approval", tokens["approved"])
		}
		notice := notices[0]
		report["design_approved_notice"] = map[string]any{"reason": notice.reason, "stored": string(notice.data), "at": notice.at}
		w.note("the design-approved notice %s's architect receives, stored at %s: reason %q", approved.Key, clockAt(notice.at), notice.reason)
		verdict := w.judge("notice-owns-the-work", msWords, msOwnsQuestion, map[string]string{"the design-approved notice's reason": notice.reason,
			"the notice as the listener stored it": string(notice.data)})
		if !verdict.yes() {
			w.fails("notice-owns-the-work", "the reader finds the design-approved notice does not say the architect now owns the work: %s", verdict.Reason)
		}
	})
	w.step("the-resume-task-says-the-architect-owns-the-work", func() {
		w.msAwaitCall("waiting", "register_gate", 5*time.Minute)
		if !testwait.Holds(5*time.Minute, 2*time.Second, func() bool {
			held, ok := w.d.state().Issues[waiting.Key]
			return ok && held.Phase == phase.AwaitingPerson
		}) {
			w.fails("awaiting-person", "%s is in %s, not awaiting_person, 5m after its architect requested approval and registered its gate",
				waiting.Key, w.d.state().Issues[waiting.Key].Phase)
		}
		before := len(w.session(tokens["waiting"]).read.user)
		w.person(http.MethodPost, "/api/v1/artifacts/"+waiting.Primary+"/versions/1/reviews", map[string]any{"state": "approved"}, http.StatusCreated, nil)
		w.note("%s waits on the person (awaiting_person); the person approved its spec at version 1, its architect's transcript holding %d prompts", waiting.Key, before)
		var prompts []string
		if !testwait.Holds(5*time.Minute, 2*time.Second, func() bool {
			prompts = w.session(tokens["waiting"]).read.user
			return len(prompts) > before
		}) {
			w.fails("resume-task", "%s's architect was given no prompt within 5m of the approval (it holds %d)", waiting.Key, len(prompts))
		}
		resume := prompts[before]
		report["resume_task"] = resume
		w.note("the resume task %s's architect receives:\n%s", waiting.Key, indentOutput(resume))
		verdict := w.judge("resume-owns-the-work", msWords, msOwnsQuestion, map[string]string{"the resume task": resume})
		if !verdict.yes() {
			w.fails("resume-owns-the-work", "the reader finds the resume task does not say the architect now owns the work: %s", verdict.Reason)
		}
	})
	w.step("the-child-architects-prompt-names-its-parents-approving-review-as-its-switch", func() {
		w.launched(tokens["child"], 10*time.Minute)
		prompt := w.promptOf(tokens["child"])
		writeProofFile(w.t, filepath.Join(w.evidence, "child-architect-prompt.md"), prompt)
		report["child_prompt"] = "child-architect-prompt.md"
		w.note("%s's composed prompt: %d bytes, child-architect-prompt.md", tokens["child"], len(prompt))
		verdict := w.judge("child-switch", msWords, msSwitchQuestion, map[string]string{"the child architect's composed prompt": prompt})
		if !verdict.yes() {
			w.fails("child-switch", "the reader finds the child architect's prompt names no owning-the-work mode switched by its parent's approving review: %s", verdict.Reason)
		}
	})
	w.stopPanes()
	for pane, token := range tokens {
		w.keepSession(token, pane+"-architect")
	}
	w.keepJSON("report.json", report)
}

// msAwaitCall waits up to within for pane's architect to have made a legion call of op and been
// answered, and notes the answer; it fails the step at register where none came.
func (w *archWorld) msAwaitCall(pane, op string, within time.Duration) {
	var answer string
	if !testwait.Holds(within, time.Second, func() bool {
		for _, req := range w.stand.seenOf(pane) {
			for _, call := range req.calls {
				if call.name == "legion" && call.input["op"] == op && call.answered {
					answer = call.result
					return true
				}
			}
		}
		return false
	}) {
		w.fails("register", "the %s root's architect made no answered legion %s call within %s", pane, op, within)
	}
	w.note("the %s root's architect called legion %s and was answered %q", pane, op, archHead(answer, 400))
}

// msScript is the architects' script: the approved root's registers its gate at version 1 and,
// once told design-approved, releases its child; the waiting root's requests approval of version
// 1, registers the gate there and waits; the child's architect and every worker wait. The
// design-approved notice can come with other Envoy messages in one turn (a catch-up before it, a
// children-first after it), so the approved root reads it among the turn's recent messages.
func (w *archWorld) msScript(approved, waiting, child archIssue) {
	w.stand.set("approved", func(req *archRequest) archAnswer {
		switch {
		case req.called("legion") == 0:
			return archTool("legion", map[string]any{"op": "register_gate", "issue": approved.Key, "artifactId": approved.Primary, "version": 1})
		case strings.Contains(req.recent, "design-approved") && req.called("legion") < 2:
			return archTool("legion", map[string]any{"op": "release_children", "issues": []any{child.Key}})
		}
		return archSay("WAITING for the person's review of version 1.")
	})
	w.stand.set("waiting", func(req *archRequest) archAnswer {
		switch {
		case req.called("bash") == 0:
			return archTool("bash", map[string]any{"command": "dispatch request-approval --issue " + waiting.Key + " --summary 'The first version, for your approval.'"})
		case req.called("legion") == 0:
			return archTool("legion", map[string]any{"op": "register_gate", "issue": waiting.Key, "artifactId": waiting.Primary, "version": 1})
		}
		return archSay("WAITING for the person's approval of version 1.")
	})
	for _, pane := range []string{"child", "worker", "architect"} {
		w.stand.set(pane, func(*archRequest) archAnswer { return archSay("WAITING") })
	}
	// The stand-in's reader, in a run that names no key, says yes to every text it is given: the
	// run then proves its plumbing alone, and only the gateway's reader decides the check and each
	// control.
	w.stand.set("reader", func(*archRequest) archAnswer {
		return archSay(`{"verdict": "yes", "evidence": [], "reason": "The stand-in's reader judges nothing: a run with no key proves the plumbing alone."}`)
	})
}
