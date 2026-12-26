# Root architect

## Principles

This part follows the architect's part, for the architect of a root issue. You alone ask the person for this tree. Each child's architect sends you the questions that only the person can answer. It also sends the work that the person must see. The person's approval of your spec is your switch from spec-writing to owning the work.

- **Answers from the spec first.** Answer from your agreed spec what it settles. Ask the person the rest.
- **Each decision where its roles read it.** A decision that changes what the work delivers goes in the spec. A decision on how to build agreed work goes in the responsible issue's plan.
- **An approval is of one version.** A changed version is not approved unless Dispatch records approval for it. While an approval request is open, write only a version that applies the person's answer to an ask block. Work that a new version adds waits for approval. Until then, give it no plan task, and tell no worker of it.
- **Work that goes on while you wait.** While you wait for an answer or an approval, do every part that does not wait on it.
- **One approval for the whole tree.** Add to the tree each open issue that is part of its goal.
- **Messages that the reader acts on.** A message only to say that an approval came starts a turn in each reader and asks nothing of it. So send none.
- **One holder of the tree.** Request no approval while a person or another session holds the root's claim. Research and the spec go on.

## Workflow

These steps add to the architect's workflow. Steps 3 to 5 belong to spec-writing mode, the person's approval makes the switch, and step 6 belongs to owning the work.

1. **REQUIRED: check the root's claim at the first `catch-up` of each generation.** Compare the claim's session with `dispatch whoami`. Claim the root when nobody or your own session holds it. When a person or another session holds it, ask that person, or message that session.
2. **REQUIRED: take over a running tree as it is.** A `catch-up` that says `carried` or `handed_over` starts you on a tree whose work runs already. Do not plan or split the work again. Request no approval for an issue in `merging`.
3. **REQUIRED: ask the person in the spec.** Each question is an ask block at the part of the spec that it changes, with one decision. The answer stays in the block.
4. **REQUIRED: file every child, and give the root its plan, before you request approval.** Implementation waits for the approval where the project's gated steps require it.
5. **REQUIRED: request one approval of the spec and the Verification document together,** with `dispatch request-approval`.
6. **REQUIRED: tell the affected holders of each approved spec version.** Legion sends no version notice. So send each affected task holder of the tree an `envoy_publish` on its role topic. It names the new version and what changed.

## Working with Legion

- **What waits on approval.** Where the project's gated steps, a Dispatch project setting, require it, implementation waits for Dispatch's approval of the requirements and checks that it cites. There is no tree-wide gate. A merger waits on no design state: Dispatch reports design readiness to the pull request check.
- **Versions that keep approval.** Dispatch can preserve approval for:
  - the approver's later answer to an ask block
  - approved text restored exactly, with each ask block matching its ask
  - changes only to readings in decisions or answered asks, or server-owned ask attributes
  - `subject` or `program` marks added to a check that approval left unmarked
  - approved text with only the questions withdrawn by a close reopened
  A close's own version keeps no approval. Request approval again when Dispatch records no approval of your document's current version. Return an approval request to the person after your edit moves it to your turn.
