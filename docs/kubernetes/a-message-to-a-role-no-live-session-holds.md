# A message to a role no live session holds

No message starts again a role whose session ended: its session takes what was kept for it when a start brings it back.
The exceptions are each a tree root's architect.
In a tree that runs, a message published to its role topic, a message to its session or on a topic it follows, and a notice the daemon holds for it queue one start of that architect in the session it kept, whatever ended the session: its own exit, a stop, or the daemon's end of it (`sessionWake`, `internal/workflow/wake.go`; `wakeRootForNotice`, `internal/daemon/notice_exceptions.go`).
A start already queued takes the message.
A person keeps such an architect off by moving its root out of the workflow, and a project's pause holds the start in the outbox until the pause ends.
After a close, a message to its role queues the start of the architect the close stopped while its tree takes the wake of a retro's finding (`retroWake`, `internal/workflow/retro.go`).
The Envoy listener still reports each message it holds for a role, an agent or a followed topic, and the daemon marks the claim the report names, so a launch of that claim that waits in the wake pacing goes ahead of the launches that carry no message (`listenerWake`, `internal/workflow/wake.go`).

What Envoy keeps:

- A message published to a role's topic while no live session holds the role is kept for one hour, until the `kept_until` its publish answers with, and reaches the next session that holds the role in that hour.
  If no session takes it in that hour, Envoy drops it, and where the publish named a sender session, Envoy sends that session a message that names it, unless it dropped it more than an hour late.
  Until the listener's reaper frees the role claim, 5 to 10 minutes after the session stopped, such a message is answered `202`, kept with `kept_reason: holder_lapsed` and `holder_state: gone`; after that, it is answered `202` and kept with `kept_reason: unclaimed`.
  A publish through Envoy's API (`POST /v1/messages/publish`) that names no sender session is not kept: Envoy answers it `404`, since nothing could tell its sender if the copy expired.
  Envoy can also keep a copy without a sender session from a direct role-subject publish, a takeover of unread messages, or a Dispatch message or comment mention sent as the role moves to a new live holder.
  A message sent with `keep: false` is not kept: it is answered `404` with `holder_lapsed` while the claim stands and with `unclaimed` once the reaper has freed it, and its sender must send it again.

  - A role-marked send with no sender session can find no live holder and no Legion daemon that takes it.
    Envoy keeps nothing and returns `404 role_not_kept`.
    The corresponding publish refusal does not carry the code.
    Dispatch retries a refused message or comment mention under its original key within an hour of the attempt's creation.
    Later events on the kept lane can arrive first, and separate retries can arrive out of order.
    After the hour, a refusal records the listener's reason on the failed attempt.

  - A kept copy that names no sender session and that Dispatch does not answer for can end without notice.
    This can happen at its hour, on a delivery-mode refusal, or at a terminal key conflict.
    The walk logs at ERROR and increments `envoy_role_kept_expired_unaccounted_total`.
    Only the hour-end drop also increments `envoy_role_kept_expired_total`.

- A message sent to a session's agent subject — an Envoy direct message, a person's answer, comment or message that a Dispatch claim routes to that session, or a person's targeted message that Dispatch queued there itself because no store of the listener's held the session — is stored by Envoy or by Dispatch, and reaches the session from its own consumer when it runs again, for 72 hours after it was stored.
  The listener's known-session store holds a stopped session for 30 days, and a person's targeted Dispatch message to such a session is recorded `queued`, as its card says.
  A message that neither stored, such as a direct send that Envoy refused, does not reach it, and its sender must send it again.

- A message published on a topic a stopped session follows reaches the session from its own consumer when it runs again, for as long as the stream keeps the message (72 hours), and Envoy keeps the session's own subscriptions for 30 days after its last registration.

What the daemon's own messages do on a stack whose listener serves the roles:

- The daemon sets `keep: false` on each of its publishes but three, a hook prompt, a phase-ended message and a kept prompt to an agent of a task, which it publishes with `keep: true` and no sender session, so Envoy keeps none of them and each one's outbox row keeps it instead (`publishKeptToRole`, `internal/daemon/kept_role_message.go`).
  Such a row tries again on its backoff, about once a minute, until a session holds the role, for one hour from the later of the row's making and the role's last ready (`keptRoleMessageHoldBound`); while the wake pacing holds the role's launch, the row waits for that launch and the hour does not end it.
  A role whose claim failed to start is never published to, and the row ends at once.
  The row is kept in the daemon's own database, so a daemon that restarts inside the hour delivers the message to a session that holds the role after the restart.
  A row that a project release holds waits unrun until the daemon's next boot and spends no attempt, and nothing ends it while the release holds it ([Releasing a project's pods](releasing-a-projects-pods.md#releasing-a-projects-pods)).
  At that boot, a row for a role the release stopped and the boot starts again waits for that start until its session holds the role again; the hour cannot end it while that start is coming, and then runs from that session's ready.
  A row for any other role is counted from its making or from the role's last ready, as above, the release's time counting toward its hour, so one whose hour passed during the release ends at its first attempt after the boot.
  Each attempt that finds no holder costs a `404` from Envoy and a WARN request line naming the outcome `role_no_source_session`;

- a hook prompt that ends undelivered is named in a message on the issue that says, for each prompt, the hook, the move back the prompt was for, why it was not delivered and its words, and that no session received them.
  That message is held for one hour from the first such end, and every prompt to the same role on the same issue that ends in that hour is added to it; the held message is the outbox row itself, so a restart of the daemon inside the hour adds to the same message.
  The prompt that opens such a message also sends the issue's architect a `hook-prompt-undelivered` notice, which names the hook, the role, why, and when the message posts.
  A daemon of an earlier release ends the row at the `404` of a listener that refuses the keep, so the prompt is lost (`scripts/e2e/hook-prompt-two-builds.sh` proves both outcomes).
  Before a listener pin moves to such a listener, use the [daemon release gate instructions](../../packages/envoy/scripts/README.md#daemon-release-gatesh) to check the deployment with the commit that carries the waiting daemon.
  Move the pin only when the gate prints `GATE OPEN`.

- a phase-ended message, which tells a parent's worker that the admission pass ended its phase, ends with the log line `outbox phase-ended message finished undelivered: no live session holds the role` and a reason, and with no message on the issue, since the role's next task from the daemon names its phase anyway;

- a kept prompt to an agent of a task goes to the claim of the worker on that agent's step, which can be another role's, as the planner's can work the implementer's step.
  The workflow writes one for the review round cap, which asks an agent of a task's planning, implementation, testing or review step to stop the rounds, agree one new plan at the root cause and work through it with the task's other agents in one pass on Envoy, and one for an attestation: the attested head of an input task to the implementation task that reads it, and a rejected review to its reviewer or to the implementation tasks it failed.
  It ends with the log line `outbox cap prompt finished undelivered: no live session holds the role` and a reason, and with no message on the issue; for the review round cap, the cap's message there names each agent the prompt was for;

- a merge-queue removal message, which tells a merger that GitHub took its pull request out of the merge queue at the head the record holds and that the daemon's read found no merge or could not be made, and a merge forward's message wait in their rows until the session of the role's current launch holds the role (`deliverHeld`, `internal/daemon/merge_queue_removal.go`), and end undelivered once the role's claim has failed to start.
  The merge-queue removal message also ends once the issue has left `merging` at that head, and a merge forward's message once the merge forward no longer stands at the row's head;

- the daemon's informational role message (`outbox.roleMessage`: a head's `CI settled` message, a design gate's move, an approved round stuck on its merge state) finishes undelivered when no live session holds the role, since it reports a moment that has passed by the time anyone claims the role; one that a project's pause held for a role a pause stopped waits for that role instead ([Pausing a project](pausing-a-project.md#pausing-a-project)).

With `role_service: true`, the role service keeps a message for a suspended agent (`stored`), whatever the message is, and starts the agent for it.
The daemon's row then ends, and no record says that the agent has the message.
For a role that nobody holds, the service keeps nothing, and the daemon does what the list above says.
The hour of a hook prompt, a phase-ended message and a kept prompt then ends the row only on an answer that refuses the message, so a service that does not answer drops none ([Sending role messages through the role service](sending-role-messages-through-the-role-service.md)).
