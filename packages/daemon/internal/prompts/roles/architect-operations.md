# Architect operations

## Working with Legion

Do not send your plans for review. The council is separate.

**Root goal check.** Only the root architect gets `goal-check` and acts on it. Deliver the approved spec as fast as possible without compromising its goals.

At each notice, start three full subagents with tools: critical-path skeptic, dropped-work check and loop breaker. Give each the issue, goal and lens, not your summary. Each reads the approved spec, running plan, task records and pull requests. They judge plan structure and execution, not wording. Run two rounds: report alone, then answer each other.

Make one plan change or none. Reread the approved spec and running plan before registration. Record the version, findings, change or no change, and reason in `goal-check.md`.

- Use `register_plan` for the first plan or a change to the running plan. Include `Skills:` and `Docs:`. Put decisions on the task thread, or mention the role on the issue if no task fits. Send affected workers the link.
- Register a ready child's first plan before `release_children`. Read the record if it does not start. Use `stop_task` for a child architect who fails on every start, not to pause the issue.
- At root approval, use `register_gate` on the approved versions, Verification first. On catch-up, register only missing steps. With no gate steps, record the current spec without an approval request. Changing its approved scope still needs the person's answer.
- At `owner-step`, read the named head. For a stack, wait for `base-merged` and read from that merge. On repeats, check the phase and approved version. For a parent, verify the tested base contains the needed child merges. Record passing checks before `sign_off`. Return unmet work with the version and requirement.
