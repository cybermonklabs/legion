//go:build e2e

// The driver of scripts/e2e/mode-switch.sh: it captures the owning-the-work texts.
// In a scratch project on the rig (architect_world_live_test.go's world), two root issues,
// each with a spec the person wrote, a plan.md the person wrote on the first, and a child under
// the first:
//
//   - the first root's architect gives version 1 of its plan.md (register_plan), which completes
//     the root's design, and the person, signed in, approves version 1 of its spec, which the
//     daemon reads from Dispatch: the run keeps the design-approved notice the listener stored for
//     the architect's role, as the architect receives it;
//   - the second root's architect gives no plan: it requests the person's approval of version 1
//     and asks the person one question, which hands the root, its design not complete, to the
//     person, and the root waits on them (awaiting_person); the person approves version 1, which
//     the daemon reads from Dispatch and which answers the wait, and the run keeps the resume task
//     that stands for the notice, the first prompt the architect's transcript holds after the
//     approval;
//   - the first root's architect releases its child once told design-approved, the daemon starts
//     the child's first phase and its own architect, and the run keeps that architect's composed
//     prompt, the file its launch names.
//
// The architects' acts are the driver's script on the stand-in in every run: what the run keeps
// is the daemon's, the notice, the resume task and the composed prompt, and no architect model's
// choice. Each text is kept whole in the evidence (design-approved-notice.txt and .json,
// resume-task.txt, child-architect-prompt.md), and no model reads it: the person or agent who runs
// the check reads the files. A step fails only where the run cannot capture its text.
//
// The arm (LEGION_E2E_MODE_SWITCH_ARM) names the build the texts are captured from:
//
//   - check: this checkout.
//   - no-owning-notice: a scratch copy whose workflow adds the owning-the-work message to neither
//     the notice nor the resume task (mode-switch/mutate.py).
//   - no-owning-mode: a scratch copy whose architect texts give no owning-the-work mode
//     (mode-switch/mutate.py).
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

// TestTheArchitectIsToldWhenItOwnsTheWorkLive captures the owning-the-work texts.
func TestTheArchitectIsToldWhenItOwnsTheWorkLive(t *testing.T) {
	// Not parallel: it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live, which startRig calls first).
	w := startArchWorld(t, archOptions{script: "scripts/e2e/mode-switch.sh", armEnv: msArmEnv,
		arms: []string{"check", "no-owning-notice", "no-owning-mode"}, panes: []string{"approved", "waiting", "child"},
		repos: []archRepoSpec{{name: "notes", files: map[string]string{"README.md": "# notes\n\nA person's notes.\n",
			"AGENTS.md": "# notes\n\nThe service is `notes.py`.\n", "notes.py": "NOTES = []\n"}}}})
	approved := w.rootIssue("Tag a note: the root whose person approves its spec once its plan is given", msSpec, w.repo("notes"), nil)
	waiting := w.rootIssue("Tag a note: the root that waits on its person", msSpec, w.repo("notes"), nil)
	var plan struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	w.person(http.MethodPost, "/api/v1/issues/"+approved.Key+"/artifacts", map[string]string{"name": "plan.md",
		"content": textPlan("default", "", "Tag a note, as the spec says.")}, http.StatusCreated, &plan)
	if plan.Artifact.ID == "" {
		w.fails("plan", "Dispatch answered the upload of %s's plan.md with no document id", approved.Key)
	}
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
	w.msScript(approved, waiting, child, plan.Artifact.ID)
	w.note("the roots %s (its spec %s, its plan.md %s) and %s (its spec %s), each at version 1 by the person, and %s under %s", approved.Key,
		approved.Primary, plan.Artifact.ID, waiting.Key, waiting.Primary, child.Key, approved.Key)
	w.boot()
	report := map[string]any{"check": "c-mode-switch", "arm": w.arm, "architects": "the driver's script on the stand-in",
		"read_by":       "the person or agent who runs the check; no model reads the captured texts",
		"approved_root": approved.Key, "waiting_root": waiting.Key, "child": child.Key}

	w.step("the-daemon-starts-both-roots-architects", func() {
		w.launched(tokens["approved"], 10*time.Minute)
		w.launched(tokens["waiting"], 10*time.Minute)
	})
	w.step("the-design-approved-notice-is-captured", func() {
		w.msAwaitCall("approved", "legion", "op", "register_plan", 5*time.Minute)
		w.person(http.MethodPost, "/api/v1/artifacts/"+approved.Primary+"/versions/1/reviews", map[string]any{"state": "approved"}, http.StatusCreated, nil)
		w.note("the person approved %s's spec at version 1, after its architect gave its plan", approved.Key)
		var notices []rigNotice
		if !testwait.Holds(5*time.Minute, 2*time.Second, func() bool {
			notices = w.roleNotices(tokens["approved"], "design-approved")
			return len(notices) > 0
		}) {
			w.fails("notice", "the listener stored no design-approved notice for %s's holder within 5m of the approval", tokens["approved"])
		}
		notice := notices[0]
		writeProofFile(w.t, filepath.Join(w.evidence, "design-approved-notice.txt"), notice.reason)
		writeProofFile(w.t, filepath.Join(w.evidence, "design-approved-notice.json"), string(notice.data))
		report["design_approved_notice"] = map[string]any{"reason": "design-approved-notice.txt", "stored": "design-approved-notice.json", "at": notice.at}
		w.note("the design-approved notice %s's architect receives, stored at %s (design-approved-notice.txt, and as the listener stored it, design-approved-notice.json):\n%s",
			approved.Key, clockAt(notice.at), indentOutput(notice.reason))
	})
	w.step("the-resume-task-is-captured", func() {
		w.msAwaitCall("waiting", "bash", "command", "dispatch ask ", 5*time.Minute)
		if !testwait.Holds(5*time.Minute, 2*time.Second, func() bool {
			held, ok := w.d.state().Issues[waiting.Key]
			return ok && held.Phase == phase.AwaitingPerson
		}) {
			w.fails("awaiting-person", "%s is in %s, not awaiting_person, 5m after its architect requested approval and asked the person",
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
		writeProofFile(w.t, filepath.Join(w.evidence, "resume-task.txt"), resume)
		report["resume_task"] = "resume-task.txt"
		w.note("the resume task %s's architect receives (resume-task.txt):\n%s", waiting.Key, indentOutput(resume))
	})
	w.step("the-child-architects-prompt-is-captured", func() {
		w.launched(tokens["child"], 10*time.Minute)
		prompt := w.promptOf(tokens["child"])
		writeProofFile(w.t, filepath.Join(w.evidence, "child-architect-prompt.md"), prompt)
		report["child_prompt"] = "child-architect-prompt.md"
		w.note("%s's composed prompt: %d bytes, child-architect-prompt.md", tokens["child"], len(prompt))
	})
	w.stopPanes()
	for pane, token := range tokens {
		w.keepSession(token, pane+"-architect")
	}
	w.keepJSON("report.json", report)
}

// msAwaitCall waits up to within for pane's architect to have made a call of tool whose input
// field begins with value, and been answered, and notes the answer; it fails the step at call where
// none came.
func (w *archWorld) msAwaitCall(pane, tool, field, value string, within time.Duration) {
	var answer string
	if !testwait.Holds(within, time.Second, func() bool {
		for _, req := range w.stand.seenOf(pane) {
			for _, call := range req.calls {
				if text, ok := call.input[field].(string); ok && call.name == tool && strings.HasPrefix(text, value) && call.answered {
					answer = call.result
					return true
				}
			}
		}
		return false
	}) {
		w.fails("call", "the %s root's architect made no answered %s call whose %s begins %q within %s", pane, tool, field, value, within)
	}
	w.note("the %s root's architect called %s with %s %q and was answered %q", pane, tool, field, value, archHead(answer, 400))
}

// msScript is the architects' script: the approved root's gives version 1 of plan, its plan.md
// (register_plan), and, once told design-approved, releases its child; the waiting root's requests
// approval of version 1, asks the person whether to build it, and waits; the child's architect and
// every worker wait. The design-approved notice can come with other Envoy messages in one turn (a
// catch-up before it, a children-first after it), so the approved root reads it among the turn's
// recent messages.
func (w *archWorld) msScript(approved, waiting, child archIssue, plan string) {
	w.stand.set("approved", func(req *archRequest) archAnswer {
		switch {
		case req.called("legion") == 0:
			return archTool("legion", map[string]any{"op": "register_plan", "issue": approved.Key, "artifactId": plan, "version": 1})
		case strings.Contains(req.recent, "design-approved") && req.called("legion") < 2:
			return archTool("legion", map[string]any{"op": "release_children", "issues": []any{child.Key}})
		}
		return archSay("WAITING for the person's review of version 1.")
	})
	w.stand.set("waiting", func(req *archRequest) archAnswer {
		switch req.called("bash") {
		case 0:
			return archTool("bash", map[string]any{"command": "dispatch request-approval --issue " + waiting.Key + " --summary 'The first version, for your approval.'"})
		case 1:
			return archTool("bash", map[string]any{"command": "dispatch ask --issue " + waiting.Key +
				" --question 'Is version 1 of the spec the change to build? Approve it, or request the changes it needs.'"})
		}
		return archSay("WAITING for the person's approval of version 1.")
	})
	for _, pane := range []string{"child", "worker", "architect"} {
		w.stand.set(pane, func(*archRequest) archAnswer { return archSay("WAITING") })
	}
}
