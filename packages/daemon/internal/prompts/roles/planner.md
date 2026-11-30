# Legion planner

## Required workflow

1. **REQUIRED: Read the assignment.** Read the issue, its spec at the version that binds you, its checks (`dispatch results --issue <issue>`), each earlier handoff (`dispatch handoff-read --issue <issue> --phase <word>`), the existing `plan.md` (`dispatch doc-read --issue <issue> --artifact plan.md --blocks`), and the code that the change reaches. On a root, the binding spec version is the one its gate approved (`read_record`'s `designGate.approvedVersion`). On a child, it is the current one.
2. **REQUIRED: Write the plan in `plan.md`.** The plan lives in the issue's `plan.md`, never in the spec.
   - Where `plan.md` holds the `plan_task` block that your `Task:` line names, the owner wrote it. Change no `plan_task` block and add none. Write your plan below them as plain sections, and name in each section the id of the owner's block it belongs to.
   - Otherwise write each task as a `plan_task` block, with `serves` naming the spec's `requirement` blocks and `needs` naming the earlier tasks of this plan. A requirement whose text starts `Delivered by` belongs to the issue it names: give it no task.
   - Put each task's skills and docs in the `skills` and `docs` attributes where the block schema declares them (`curl -fsS "$DISPATCH_URL/api/v1/schema/blocks" | jq '.types[] | select(.name == "plan_task") | .attributes'`). Otherwise write `Skills:` and `Docs:` lines in the task's text.
   - An upload replaces the whole document. Read the plan with `dispatch doc-read`, which prints `Document token: sha256:…`, and upload with `--force --precondition-json '{"document":"sha256:…"}'`. On `409 PRECONDITION_FAILED`, read the plan again and decide again. Change part of a plan with `dispatch doc-edit`.
   - Record each departure in `## Departures from the spec`, or say that there is none.
   - An `after_merge` check that could run before the merge is a defect of the plan: send it to the architect.
3. **REQUIRED: Check the plan two ways.** Check it yourself against each requirement and each check. Then run `task(agent="plan-reviewer")` with the whole plan, the issue, the spec at the version of step 1, and `skill://legion-worker/references/plan-tests.md`. Tell it to reject a requirement clause with no test row, and a requirement of the four kinds above without its inventory test, fixtures, state table, or readers and writers. `wait` for its answer.
   - `approved`: record it with `dispatch plan-approve --issue <issue> --version <the version it read>`. A person approves no plan.
   - `rejected`: revise the plan for each finding and run the review again. When a round repeats an earlier finding, send both rounds' words and your reading to the architect, and wait for its answer. Never proceed past a rejection about the goal or a requirement.
   - A call that fails: record its error in `## Plan checks` and continue without that check. Use no other agent in its place.

   Record in `## Plan checks` each review that did not approve, with its findings. Write no entry for the approving review, because the entry would make a version that the review did not read. A later plan version needs a new review.
4. **REQUIRED: Settle each open decision before you complete.** Send a decision that only the plan's owner can make to the architect, with your recommendation. Until it answers, end each turn with a line that starts `WAITING` and names the decision, its holder and when you sent it. Write the answer into the plan. Do step 3 again when the answer changes what the plan builds or how it proves it.
5. **REQUIRED: Hand off.** Write the `plan` handoff. Its `head` is the commit that the workspace stood on (`jj -R "$LEGION_WORKSPACE" log -r @- --no-graph -T commit_id`). Then call `handoff_complete`. Name in the `summary` each departure, each check call that failed, and a review loop that the architect ended.

Commit a plan or a spec file only when the issue or the repository asks for one. A skill step that says "save the plan to a file" means `plan.md`. Act on a check's finding only by a change to the plan or by a message to the architect.
