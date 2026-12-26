---
name: legion-plan-review
description: "Use when a finished plan needs review before approval, registration or handoff to the roles that build it."
---

# Plan review

Find faults that would derail the work. Decide each finding yourself.

**Done when:** Both plan reviewers' approvals stand, or you completed step 5 after round three. No blocker makes the work impossible.

## Steps

1. **Freeze the version.** Note its number. Use `mktemp -d` outside the workspace for a copy of the plan. Make no edits while readers work.
2. **Start all four lenses together in round one.** Use fresh readers who did not write the plan. Give each the goal before your own view.

   | Lens | How | What it gets |
   | --- | --- | --- |
   | The document (first round only) | `skill://ce-doc-review` with `mode:non-interactive` | The copy's path. |
   | The goal and each requirement | `task(agent="plan-reviewer")` | The plan version, the agreed spec and its Verification document. The owner's task block, as the scope that it leaves out and the expected `parent` of each block. |
   | The architecture | `task(agent="plan-reviewer")`, asked for the architecture review alone | The plan and the spec's Design. Its cited reference implementations and guides. The components' `ARCHITECTURE.md` files, and the relevant statements of the project's standing product description. |
   | The feedback loop | `task(agent="fresh-reader")`. Tell it to load `skill://legion-fast-feedback` and apply its plan-review lens. | The plan, and how long the repository's CI and each named check run. |

   Ask the architecture lens also whether the code follows the idioms of its language and framework. A dependency cycle is a finding, and so is new code in a package that is already too large.

   Ask each reader to find pairs of agent-written rules that make a step impossible, in the plan or its sources. Ask which rule to change.

   `wait` for each result. Retry a call that failed without an answer.
3. **Decide each finding** against the plan, spec and code.
   - Treat each edit to the copy as a finding. Check later fixes against the document lens's findings yourself.
   - A blocker is a finding with which the work would fail, or miss a requirement or a check. Fix each blocker within the Design boundaries, goal, requirements and non-goals.
   - Leave the plan as it is for every other finding, an approving reviewer's notes included. Write it as a note for the implementer in your handoff, and start no review for it.
   - Answer other findings on your task's block with evidence from the spec, code or a recorded decision.
4. **Choose who reads the revision.** Count rounds across versions. A version written after a step back, or for a changed Design, is a new plan and starts at round one. In rounds two and three, exclude the document lens. Check the edit yourself. Call only reviewers who rejected the plan or whose approval lapsed under "Review approvals" in "In every role". Other approvals stand for the new version. Give each new call the diff since that reviewer last read the plan and the open findings.
5. **Stop when both approvals stand, or after round three.** Do not edit an approved plan to improve it. In the plan, say what the tester or reviewer must check in the code for each blocker still open. Ask the architect on your task only about a blocker that makes the work impossible, or a finding that would cross a boundary of the Design or change a goal, a requirement or a non-goal. Await that decision before handoff. Report the final version and each lens's verdict.
