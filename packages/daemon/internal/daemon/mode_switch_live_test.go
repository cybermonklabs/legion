//go:build e2e

// The live driver checks owner design completion and release of a child architect on one
// root, and the resume from a person's answer to an ordinary question on another.
package daemon

import (
	"net/http"
	"path/filepath"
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

// TestTheArchitectIsToldWhenItOwnsTheWorkLive checks design completion, release and an ordinary resume.
func TestTheArchitectIsToldWhenItOwnsTheWorkLive(t *testing.T) {
	// Not parallel: it gives the process back the operator's own environment, as t.Setenv does (fixtureenv.Live, which startRig calls first).
	w := startArchWorld(t, archOptions{script: "scripts/e2e/mode-switch.sh", armEnv: msArmEnv,
		arms: []string{"check"}, panes: []string{"approved", "waiting", "child"},
		repos: []archRepoSpec{{name: "notes", files: map[string]string{"README.md": "# notes\n\nA person's notes.\n",
			"AGENTS.md": "# notes\n\nThe service is `notes.py`.\n", "notes.py": "NOTES = []\n"}}}})
	approved := w.rootIssue("Tag a note: the root whose person approves the design", msSpec, w.repo("notes"), nil)
	waiting := w.rootIssue("Tag a note: the root that waits on its person", msSpec, w.repo("notes"), nil)
	var verification struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	w.person(http.MethodPost, "/api/v1/issues/"+approved.Key+"/artifacts",
		map[string]string{"name": "verification.md", "content": "# Verification\n\nConfirm that a saved note can be found by its tag.\n"}, http.StatusCreated, &verification)
	if verification.Artifact.ID == "" {
		w.fails("verification", "Dispatch created no Verification document for %s", approved.Key)
	}
	for _, id := range []string{approved.Primary, verification.Artifact.ID} {
		w.person(http.MethodPost, "/api/v1/artifacts/"+id+"/reviews", map[string]any{"state": "approved"}, http.StatusCreated, nil)
	}
	var child archIssue
	w.person(http.MethodPost, "/api/v1/issues", map[string]any{"project": w.cfg.Project, "title": "Tag a note: list the notes of one tag",
		"parent": approved.Key, "repo": w.repo("notes").full(), "force": true}, http.StatusCreated, &child)
	w.person(http.MethodPatch, "/api/v1/issues/"+child.Key, map[string]any{"labels": []string{"legion"}}, http.StatusOK, nil)
	w.person(http.MethodPatch, "/api/v1/issues/"+child.Key, map[string]any{"status": "backlog"}, http.StatusOK, nil)
	w.clone(w.repo("notes"), w.rt.workDir(w.repo("notes").full(), child.Key))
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
	w.note("the approved root %s, the root %s that asks a question, and child %s under %s", approved.Key, waiting.Key, child.Key, approved.Key)
	w.boot()
	report := map[string]any{"check": "c-mode-switch", "arm": w.arm, "architects": "the driver's script on the stand-in",
		"read_by":       "the person or agent who runs the check; no model reads the captured texts",
		"approved_root": approved.Key, "waiting_root": waiting.Key, "child": child.Key}

	w.step("the-daemon-starts-both-roots-architects", func() {
		w.launched(tokens["approved"], 10*time.Minute)
		w.launched(tokens["waiting"], 10*time.Minute)
	})
	w.step("the-owner-completes-the-approved-design", func() {
		w.msAwaitCall("approved", "handoff_complete", 5*time.Minute)
		var started bool
		if err := w.st.Pool().QueryRow(t.Context(), `select work_start is not null from issues where key = $1`, approved.Key).Scan(&started); err != nil || !started {
			w.fails("design-completion", "%s holds work start %t, %v; want the owner's completed design", approved.Key, started, err)
		}
	})
	w.step("the-resume-task-is-captured", func() {
		var ask string
		if !testwait.Holds(5*time.Minute, 2*time.Second, func() bool {
			held := w.d.state().Issues[waiting.Key]
			if held.Phase != phase.AwaitingPerson || held.WaitingOn == nil || held.WaitingOn.Kind != "ask" {
				return false
			}
			ask = held.WaitingOn.Ask
			return ask != ""
		}) {
			w.fails("awaiting-person", "%s did not wait on its architect's question", waiting.Key)
		}
		before := len(w.session(tokens["waiting"]).read.user)
		w.person(http.MethodPost, "/api/v1/asks/"+ask+"/answer", map[string]any{"selected": []string{"Keep"}, "expected_edited_at": nil}, http.StatusOK, nil)
		w.note("%s waited on question %s; the person answered Keep", waiting.Key, ask)
		var prompts []string
		if !testwait.Holds(5*time.Minute, 2*time.Second, func() bool {
			prompts = w.session(tokens["waiting"]).read.user
			return len(prompts) > before
		}) {
			w.fails("resume-task", "%s's architect was given no prompt within 5m of the person's answer (it holds %d)", waiting.Key, len(prompts))
		}
		resume := prompts[before]
		writeProofFile(w.t, filepath.Join(w.evidence, "resume-task.txt"), resume)
		report["resume_task"] = "resume-task.txt"
		w.note("the resume task %s's architect receives (resume-task.txt):\n%s", waiting.Key, indentOutput(resume))
	})
	w.step("the-child-architects-prompt-is-captured", func() {
		w.msAwaitCall("approved", "release_children", 5*time.Minute)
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

// msAwaitCall waits for the tool response in the architect pane's conversation.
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
		w.fails("tool-call", "the %s root's architect made no answered legion %s call within %s", pane, op, within)
	}
	w.note("the %s root's architect called legion %s and was answered %q", pane, op, archHead(answer, 400))
}

// Each root's owner acts through its usual tools: design completion and release on one,
// an ordinary question and a wait for the person's answer on the other.
func (w *archWorld) msScript(approved, waiting, child archIssue) {
	w.stand.set("approved", func(req *archRequest) archAnswer {
		switch {
		case req.called("legion") == 0:
			return archTool("legion", map[string]any{"op": "handoff_complete", "design_complete": true,
				"summary": "Design complete", "report": `{"summary":"The tag design is ready."}`})
		case req.called("legion") == 1:
			return archTool("legion", map[string]any{"op": "release_children", "issues": []any{child.Key}})
		}
		return archSay("The design is complete and the child is released.")
	})
	w.stand.set("waiting", func(req *archRequest) archAnswer {
		if req.called("bash") == 0 {
			return archTool("bash", map[string]any{"command": "dispatch ask --issue " + waiting.Key +
				" --question 'Keep existing tags when a note is edited?' --option 'Keep: Retain existing tags.' --option 'Remove: Clear existing tags.'"})
		}
		return archSay("Waiting for the person's answer.")
	})
	for _, pane := range []string{"child", "worker", "architect"} {
		w.stand.set(pane, func(*archRequest) archAnswer { return archSay("Standing by.") })
	}
}
