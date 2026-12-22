# Legion engine model (v0)

This standalone Lean 4 model asks who may change each fact and whether an issue must move. It does not model or verify the running daemon. It has no workflow steps, step cursor, commits, branches, heads, continuous integration state, or daemon-owned issue tree. Dispatch alone keeps parent links. See the [engine design discussion](dispatch://INFRA-3570/comment/2cdcd198-3c51-4e18-80ac-cb7de078a025) and [the boundary for the daemon](dispatch://INFRA-3570/comment/c01a1842-89dd-4905-8a25-ad68e178f8a2).

Build with `cd models/engine && lake build`. Lean and Lake come from `lean-toolchain`; there is no Mathlib dependency or Bazel target. To run off-box, use `KUBECONFIG=<build-manager-config> bash models/engine/build-job.sh HEAD` from the repository root. The launcher submits the exact committed model tree to the `formal-models` build namespace, checks the manager's server dry run, and prints the Job name. The Job pins the worker image and checks the Lean release archive before building. Read the named Job's result and build log on the build route. The Job is not registered in GitHub Actions or the merge-group checks.

## Facts and events

| Part | Owns | Sends or answers |
| --- | --- | --- |
| Dispatch | Authoritative status, parent link, document revision, approval, check result, person-wait, and publication log | Records external writes, publishes each committed change; answers daemon status requests, accepting only against the expected status in v0. |
| Daemon | Observed status, session assignment and liveness, received reports, sent status requests | Reads Dispatch publications and controller admission; starts and stops sessions, receives agent reports, asks Dispatch to change status. |
| Agent | Outgoing report for its session | Reads its start/liveness from the daemon and sends a report, with or without a proposed status. The evidence behind the report is outside the model. |
| Project controller | Observed status, priority, admission decision | Reads Dispatch publications and records admission for the daemon. Keeps no issue wait. |

The nine status values come from [the Dispatch server's `IssueStatuses`](../../packages/envoy/internal/dispatch/model/model.go#L5175-L5191): `triage`, `icebox`, `backlog`, `todo`, `in_progress`, `testing`, `needs_review`, `retro`, `done`. `done` is terminal for the progress question, not an absorbing state. Waiting for a person is a separate fact, not a tenth status; the current daemon can [wait without changing the displayed status](../../packages/daemon/internal/workflow/awaiting_person.go#L64-L155). The two parked statuses are not silently excluded from the claim.

## Properties and assumptions

- `singleOwnership` proves that every labelled transition leaves all three other parts' complete records unchanged. No fairness or initial-state assumption.
- `Progress` asks that every present issue not done or waiting for a person eventually reach a different Dispatch status. It quantifies over every position in an infinite run, including positions after an issue enters work. There is no assumption that an issue has been admitted.
- `RunningAgentEventuallyReports` assumes that at every position with a live session, some position at or after it contains the session's outgoing report. `DispatchEventuallyPublishes` assumes every committed change index eventually lies in the published prefix. Both come from the model assignment; neither is claimed of production. The [report receiver](../../packages/daemon/internal/api/handoff.go#L79-L154) and [Dispatch event fields](../../packages/envoy/internal/dispatch/api/issue_event_fields.go#L104-L130) ground the two channels, not the timing assumptions. Neither hypothesis promises that a recipient acts or that an issued request commits.
- `progressFalse` checks a trace with both assumptions: issue 0 starts in `triage`; Dispatch records and publishes `in_progress`; daemon and controller read it; controller admits it; daemon starts session 0; the agent reports `testing`; the daemon receives the report and sends the status request. Dispatch never answers it. The trace repeats the last state forever, with the issue still `in_progress`, not waiting for a person. The Dispatch publication case is not empty: the `in_progress` change was actually committed and published. `unpublishedChangeFailsFairness` checks that freezing before publication fails that premise.

## Open design questions

- Which statuses or wait facts remove the obligation to move? In particular, who is responsible for `triage`, parked issues, and `todo` that the controller has not admitted?
- Who owes the next action once a request is sent, and what makes an unanswered, rejected or stale request get another action? Should the protocol require retries, an explicit transfer of responsibility, or another outcome? The v0 model does not pick one to make progress true.
- Does an agent propose the next status, tell another agent to act, or only report evidence? Who chooses and validates legal status changes? The v0 status comparison is an abstraction, not a decision about the real write guard, sequence numbers, or rejection policy.
- What replaces v0's reliable, ordered, append-only publication history: replay, reread, or both? Which document, approval, check and parent-link changes must elicit an action? V0 records them and exposes publication but does not assign reactions to them.
- Who records a person wait and proves it is over? V0 treats it as a Dispatch fact; the current daemon derives waits from more evidence.
- Does admission give permission once, prioritize without granting permission, or expire? Who starts another session after a lost or stopped one? The model does not settle priority ordering, capacity, freshness, unique active sessions per issue, or liveness authority outside the four parts. Each session has one report and at most one status request in this abstraction.
- Can the final design omit a step cursor? No cursor is included here; the observation counters are only positions in the Dispatch change history.
