# Legion engine model

This standalone Lean 4 project models the no-steps variant (A2) of the [engine design draft](dispatch://INFRA-3570/artifact/engine-design-draft-md@v2). It proves properties of the model, not the running daemon. It has no workflow steps or cursor, commits, branches, heads, continuous integration, or daemon-owned issue tree. The model does not check A1 or the mechanism that produces check outcomes.

Build with `cd models/engine && lake build`. Lean and Lake come from `lean-toolchain`; the project has no Mathlib dependency, Bazel target, or GitHub Actions job. To run off-box, use `KUBECONFIG=<build-manager-config> bash models/engine/build-job.sh HEAD` from the repository root. The launcher submits the exact committed model tree to the `builds` namespace, checks the manager's server dry run, and prints the Job name. The Job uses a pinned worker image and verifies the Lean release archive. Its log names the revision and the axioms used by the theorems.

## Facts and events

| Part | Owns | Sends or answers |
| --- | --- | --- |
| Dispatch | Status, parent, managed label, documents, version approvals, check states, told-person ask, publication history and status answers | Records external changes, publishes committed changes, records a transport retention gap, and answers status requests. A close request can commit only while all recorded checks hold. |
| Daemon | Session assignment, holder and liveness, issue slots, its own status requests and its replay position | Starts the architect, requests `in_progress`, starts or ends workers on architect requests, records deaths, releases slots and reads current state after a gap. |
| Agents | Outgoing reports, architect receipts, selected plan version, permission to start work, stop and wait declarations, and architect requests | Worker reports go to the architect. The architect requests or ends sessions and asks Dispatch for legal status moves. A person wait requires a told-person ask. |
| Project controller | Admission rank and its replay position | Publishes rank. Keeps no issue wait and does not allocate slots. |

A status request has an idempotency key: requester, session and attempt. Dispatch answers that key once, either committed or refused with a reason; it can replay its saved answer without another write. An unanswered request can be resent with the same key; a requester can make a fresh attempt after refusal. A publication identifies a key to read, not an old status to apply. A reader that falls behind retention can read current state once and advance its cursor; the daemon never reconstructs a parent tree. Admission uses held slots and the latest rank, with creation order (issue identity in this model) as fallback. The theorem's eligibility predicate requires a working status and the `legion` label, following decision 2. Allowed status values come from [the Dispatch server](../../packages/envoy/internal/dispatch/model/model.go#L5175-L5191): `triage`, `icebox`, `backlog`, `todo`, `in_progress`, `testing`, `needs_review`, `retro`, `done`.

## Proofs and obligations

- `singleOwnership` proves that every labelled transition leaves all three other parts' full records unchanged. Fairness assumptions restrict runs, not write authority.
- `Progress` says that every eligible issue not waiting on a told person eventually changes status. `DoneOrToldPerson` is the draft's stronger goal: reach `done` or wait on a told person.
- The first two assumptions, from the original model brief, are `RunningAgentEventuallyReports` (a running assignment eventually has an outgoing report) and `DispatchEventuallyPublishes` (each committed change eventually appears in the published prefix). The [draft's decision 1](dispatch://INFRA-3570/artifact/engine-design-draft-md@v2) adds `StatusRequestsEventuallyAnswered`: each sent status request eventually has a correlated committed or reasoned refusal answer. This model tests that rule on status requests, not every other request type.
- `progressFalse` and `stalledRunNeverDoneOrTold` refute progress and the stronger goal even with all three assumptions. The only request in the witness succeeds. Follow the exact trace below.
- `progressWithObligations` proves status change if two additional conditions hold: `StationaryIssueEventuallyGetsRequest` (otherwise-stationary eligible work that is not waiting on a told person gets a matching status-changing request), and `BlockingChecksEventuallyHoldAtAnswer` (if only close requests can supply a move, at least one matching close request is answered while the checks hold). Neither assumes the answer is a commit; that follows from the receiver rule. These are sufficient conditions, not a claim of unique logical minimality or a proof of eventual done. The design must still say who owes the next request and who clears a persistently blocked check.

### Exact draft v2 counterexample

Issue 0 starts in `backlog` with `legion`; no rank event, ask, or competing issue. In order, the `stalledRun` events are:

1. Dispatch records `status(0, todo)` and publishes it at index 0. The daemon, controller and architect each read index 0.
2. The daemon starts architect session 0, taking the sole slot by creation order. The session connects and goes `running`. Session 0 reports `stillWorking`.
3. The daemon sends request `(daemon, 0, 0)` to change `todo` to `in_progress`. Dispatch answers `committed`, writes `in_progress`, and publishes it at index 1. The daemon, controller and architect each read index 1.
4. The state repeats forever. Session 0 remains live, no next request is sent, no person wait is declared, and issue 0 stays `in_progress`.

Decision 1 is exercised, not vacuous. Neither a lost event, a start failure, an unanswered request, a dead agent nor a full admission queue accounts for this stall. The live architect need not issue another request under the stated fairness. The trace does not rely on any unmodeled refusal or timer behavior.

### What happened to the inventory's five stalls?

From the [protocol inventory](dispatch://INFRA-3570/artifact/protocol-inventory-md), which describes the current daemon rather than the model:

| Stall | Model result |
| --- | --- |
| Missing fresh rank blocks admission | Creation order is enough with no rank event (`creationOrderAllowsAdmission`). This removes the fresh-answer prerequisite, not scheduler starvation or capacity exhaustion. |
| Current status matches after a missed edge | A same-status read can coexist with unread publishes. The declared-gap read restores current status without consuming the old edge (`matchingStatusCanHideUnreadEvent`, `gapReadRecoversCurrentStatus`). Nothing here forces prompt gap detection or any later actor to run. |
| Live role misses its next start | A live architect can send a worker request without the daemon starting that worker (`wantedWorkerCanStayUnstarted`). Status-answer fairness does not rule it out; a session-specific receipt and retry obligation is needed. |
| Unchanged stopped plan | An approved but unchanged stopped version still prevents a new worker request (`unchangedPlanCanHoldWorker`). The architect needs a revised, authorized plan or another disposition; none of the three fairness assumptions supplies one. |
| Parent waits on an open child | This can still prevent a worker request (`openChildCanHoldParent`). The architect, not the daemon, holds the child wait. A deadline and a required action when it expires would be a separate obligation. |

The five duplicated facts are represented without duplicating authority: Dispatch status vs. reader observations; Dispatch parent links vs. the architect's child wait; Dispatch document version vs. the architect's plan and worker reports; version approval vs. the architect's work permission; and daemon holder vs. daemon liveness, with reports kept by agents. A2 has no task cursor.

## Original v0 counterexample

At [commit `8eaf0121ae962677fc69fce03d959ae0b0d651a3`](https://github.com/cybermonklabs/legion/tree/8eaf0121ae962677fc69fce03d959ae0b0d651a3/models/engine), Job `engine-model-jqzn6` checked the earlier trace. Issue 0 begins in `triage`. Dispatch records and publishes `in_progress`; daemon and controller read it; controller admits; daemon starts session 0; agent reports `propose(testing)`; daemon receives it and requests `{issue: 0, expected: in_progress, next: testing}`; daemon idles forever. Dispatch never answers. That earlier report-to-daemon route is not A2.

## Open design boundaries

- What action or outcome is owed by a live but silent architect after all existing requests are answered? Does a report that does not move the issue discharge any obligation? How do persistent check failures get resolved or surfaced to a person?
- Which exact replies, deadlines, retry budgets, release, and relaunch transitions rule out lost work-session starts or an architect that dies? This model covers status request answers, current-state replay and slot rules, but does not encode every session transport or timer event named in the draft.
- Who acts on a stopped plan or an open child at the time limit, and what happens if that action also cannot get an answer? When rankings mix issues with and without rank entries, how are the two compared?
- The issue statuses and closure checks are modeled. External `record` events abstract the other writers' authorization and tree-wide cascade; no proof of those rules or of check completeness is claimed.
