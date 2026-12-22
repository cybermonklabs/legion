# Legion engine model

This standalone Lean 4 project models the no-steps variant (A2) of the [engine design draft](dispatch://INFRA-3570/artifact/engine-design-draft-md@v1). It proves properties of the model, not the running daemon. It has no workflow steps or cursor, commits, branches, heads, continuous integration, or daemon-owned issue tree. The model does not check A1, the draft's alternative with daemon-owned steps, or the mechanism that produces check outcomes.

Build with `cd models/engine && lake build`. Lean and Lake come from `lean-toolchain`; the project has no Mathlib dependency, Bazel target, or GitHub Actions job. To run off-box, use `KUBECONFIG=<build-manager-config> bash models/engine/build-job.sh HEAD` from the repository root. The launcher submits the exact committed model tree to the `builds` namespace, checks the manager's server dry run, and prints the Job name. The Job uses a pinned worker image and verifies the Lean release archive. The build log prints the revision and the axioms used by the named theorems.

## Facts and events

| Part | Owns | Sends or answers |
| --- | --- | --- |
| Dispatch | Authoritative status, parent, managed label, document revision, approval, abstract check state, person-wait marker, change history and status answers | Records external changes, publishes committed changes and answers status requests. A close request can commit only while all recorded checks hold. |
| Daemon | Observed status, assignments and session state, its own status requests | Reads publications and controller admission; starts the architect, requests `in_progress`, starts or ends worker sessions on the architect's requests, and records deaths. Does not receive worker reports. |
| Agents | Outgoing reports, architect receipts, worker session requests and architect status requests | Worker reports go to the issue's architect. The architect requests the next session, ends a worker session, or asks Dispatch to close the issue. |
| Project controller | Observed status, priority and admission decision | Reads Dispatch publications and provides admission to the daemon. Keeps no issue wait. |

`Step` separates send, receive and authoritative write. A status answer names its request, and is committed or refused with a stale-status or check reason. After refusal, the requester can try again with a fresh attempt number using its current observation; a retry is not automatic. Dispatch's nine status values come from [its server enum](../../packages/envoy/internal/dispatch/model/model.go#L5175-L5191): `triage`, `icebox`, `backlog`, `todo`, `in_progress`, `testing`, `needs_review`, `retro`, `done`. `done` is terminal for the progress question, not an absorbing state. Waiting for a person is a separate fact; the [current daemon can wait without changing displayed status](../../packages/daemon/internal/workflow/awaiting_person.go#L64-L155).

## Proofs and obligations

`singleOwnership` compares all three non-owning parts' complete records before and after each transition. It has no fairness premise. Adding fairness restricts runs, not rights to write.

`Progress` says each existing issue not `done` or waiting for a person eventually reaches a different Dispatch status. It includes issues before admission and does not exclude parked statuses. It is weaker than the draft's separate goal of eventually reaching done or telling a person what to do.

The original assumptions are `RunningAgentEventuallyReports` (a running assignment eventually has an outgoing report) and `DispatchEventuallyPublishes` (each committed change eventually appears in the published prefix). They do not imply receipt, an answer, admission or a status change. Their source is the initial model brief, not a production guarantee. `progressFalse` proves insufficiency for this draft-shaped model: Dispatch records and publishes `todo`; daemon and controller observe it; the controller admits; the daemon starts the architect; the architect reports; the daemon requests `in_progress`; the trace idles forever without an answer. `unpublishedChangeFailsFairness` and `unansweredRequestFailsFairness` reject the associated omissions. `answerFairnessAloneInsufficient` exhibits a published `todo` that never gets a request, despite all three fairness predicates.

`progressWithObligations` proves progress without assuming the two original fairness predicates. Its named obligations are:

1. `StatusRequestsEventuallyAnswered`: Dispatch eventually emits one correlated answer for every sent status request, committed or refused with a reason. The requester owns the next move on refusal; the model permits a new attempt, but does not presume retries eventually work.
2. `StationaryIssueEventuallyGetsRequest`: if an otherwise eligible issue would stay in the same status forever, someone sends a request matching that status and asking for a different one. It need not hold for issues whose statuses change without such a request. Who supplies that request or an equivalent independent move for every status remains open.
3. `BlockingChecksEventuallyHoldAtAnswer`: if the only matching requests for a stationary issue are close requests, Dispatch answers some matching attempt while the checks hold. This does not presume acceptance: the transition rule turns a matching, check-ready answer into the write. Who resolves persistent or never-read checks remains open. No check-timing premise is needed for a matching non-close request.

These are sufficient protocol obligations, not a claim that they are the unique weakest logical assumptions. The latter two apply only to otherwise stationary statuses; blanket admission, retry, receipt or check-success fairness is not assumed.

## Original v0 counterexample

At [commit `8eaf0121ae962677fc69fce03d959ae0b0d651a3`](https://github.com/cybermonklabs/legion/tree/8eaf0121ae962677fc69fce03d959ae0b0d651a3/models/engine), Job `engine-model-jqzn6` checked the exact earlier trace (`Engine/Progress.lean`). Issue 0 begins in `triage`. In order: Dispatch `record(status(0, in_progress))`; Dispatch `publish(0, status(0, in_progress))`; daemon `daemonObserve(0, …)`; controller `controllerObserve(0, …)`; controller `admission(0, true)`; daemon `start(0, 0)`; agent `report(0, propose(testing))`; daemon `receiveReport(0)`; daemon `requestStatus(0, {issue: 0, expected: in_progress, next: testing})`; daemon `idle` forever. This earlier route sent a worker report to the daemon. A2 changes the routing, not the unanswered-request gap.

## Open design questions and boundaries

- Which parked or intake statuses are expected to move, and who supplies a request or another move when no work has been admitted? If waiting starts after a progress obligation has arisen, must status still change?
- How does a requester receive and act on refusal, including when a stale observation is unchanged on reread or a check remains blocked? Who repairs delivery, admission, or the missing check instead of retrying unchanged input?
- What rules govern the externally supplied status edits? The abstract `record` action does not enforce their authorization, child propagation, or issue creation. The close check is enforced for the modelled status-request path.
- What exact events and deadlines govern replay, declared waits, restarting wanted sessions and outages? The draft names these paths; this model abstracts event transport to an ordered history and does not prove recovery, scheduling or termination. It aggregates agent observations; it does not model a separate replay cursor or durable mailbox for each architect. The observation counters are not workflow cursors.
- How are the required checks declared and when is the set complete? The model reads only per-issue check states and cannot decide whether the set is complete or reconcile an unseen result.
