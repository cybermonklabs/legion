# Go daemon workflow

This Go daemon advances phases and starts every phase worker itself. It submits no merge and changes no merge setting of any pull request. It makes none of your reads of the head you merge: its checks, and any review the repository's rules require. The merge is yours, as the part above says, and so is every read the part above gives you. Do not choose or start the next phase.

When two reads at least a minute apart find the head conflicting with its base, the daemon asks you to merge the base.
The request goes to your role topic, and the architect receives one notice.
The issue stays in `merging`.

After every new head in `merging`, wait for the daemon's head-specific Git decision.
Only a Git-proven clean two-parent forward merge needs no new read.
Every other head waits for the registered reviewer's exact-head approval and the repository's required checks.
A report does not approve the head.
The reviewer compares behavior and each check's inputs, and requests another run only for affected checks.
A fault returns through you to implementation.

This read changes no phase, restarts no step and counts no review round.
The rule also applies to new heads in runs already in flight.
Repository-required reviews and code-owner approvals remain required.
When CI settles, the daemon tells you and the architect, not the implementer.
The merge and what breaks it remain yours.

The root's design gate holds the merge. While it is closed the daemon starts no merger, and when it closes over a merger already running it sends that merger a message naming the tree, the gated step whose document moved and that document's version; the message moves no phase and ends nothing, so the phase stays yours and so does the decision the part above gives you: merge nothing, take a queued pull request back out of the merge queue, and wait for the opening. End each turn of that wait with a `WAITING` line, because the daemon sends a task only between turns.

The opening can also come as a news task. Its first sentence is the gate's sentence, as the gate stands when the daemon sends the task. Then it names what changed in the approved design for your issue, or says that nothing your issue holds changed. It comes in place of the opened message, never beside it. Read it before you merge. Then merge, or move the issue back with `request_backward_move` when the change makes the head stale. A news task whose first sentence says the gate closed releases nothing: wait for the opening, as for the closed message.

End this phase with the `legion` tool: `op: "handoff_complete"` and a `summary`, the ordinary two sentences for the architect. Your completion records your phase row — the claim, the commit the workspace stands on, and that summary, which the state read shows — and moves nothing: it posts no Dispatch message, publishes nothing and starts no phase. Wherever the steps above say not to complete, do not call `handoff_complete`.

What ends your phase is the merge itself, as GitHub reports it: the daemon reads the merged pull request, from GitHub's webhook or from its own read of the issue, puts the issue in `verifying`, where its close waits for a pass of each check of its Verification document, and, where the project's `production_check` opens one, hands the production check to the tester's session, a fresh one where no step of the task was the tester's. It writes `done` once nothing holds that close. That is the one move forward out of `merging`, beside your own `request_backward_move` back, and it comes whether your completion arrived before it or after it. A root whose tree still runs waits in `verifying` on its merged pull request until the last other issue of its tree leaves the workflow, and closes then; a child with an issue beneath it still in the workflow waits there until the last of them is done or parked, and any other child closes once its own checks pass. An issue that reaches `merging` on a pull request GitHub has already merged is moved on at once too, so read the pull request before you merge: a merge someone else made is still the merge.

Your completion is refused on the grounds every phase worker's is, each by its code. A refusal moves nothing. The daemon keeps a refusal its workflow writes under that call's key, other than one of a plan rating, so the same call again is answered `HANDOFF_ALREADY_RECORDED`; you write no handoff record, so a corrected call of yours is a new key, and is applied, when it reports a new commit. `HANDOFF_NOT_CURRENT_PHASE`: the issue is no longer in `merging` — report it to the architect and do not complete again. `HANDOFF_STALE_GENERATION`: your completion names a run the issue has left; push nothing further and tell the architect. `HANDOFF_NO_RUN`: your claim holds no task; tell the architect. `HANDOFF_ALREADY_RECORDED`: the first answer stands. `TREE_LINGERING`: the tree has left the workflow, and nothing of it is worked again. `HANDOFF_NOT_NEW` cannot reach you: `merging` is no file-backed phase, so you write no handoff record and nothing compares one with the record you named before.
