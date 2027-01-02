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
    This can happen at its hour, on a delivery-mode refusal, at a terminal key conflict, or when the copy that Envoy forwards to a holder is too large for the server.
    The walk logs at ERROR and increments `envoy_role_kept_expired_unaccounted_total`.
    Only the hour-end drop also increments `envoy_role_kept_expired_total`.

- A message sent to a session's agent subject — an Envoy direct message, a person's answer, comment or message that a Dispatch claim routes to that session, or a person's targeted message that Dispatch queued there itself because no store of the listener's held the session — is stored by Envoy or by Dispatch, and reaches the session from its own consumer when it runs again, for 72 hours after it was stored.
  The listener's known-session store holds a stopped session for 30 days, and a person's targeted Dispatch message to such a session is recorded `queued`, as its card says.
  A message that neither stored, such as a direct send that Envoy refused, does not reach it, and its sender must send it again.

- A message published on a topic a stopped session follows reaches the session from its own consumer when it runs again, for as long as the stream keeps the message (72 hours), and Envoy keeps the session's own subscriptions for 30 days after its last registration.

What the daemon's own messages do without `role_service` in its `legion.yaml`:

- The daemon sets `keep: false` on each of its publishes but three, a hook prompt, a phase-ended message and a kept prompt to an agent of a task, which it publishes with `keep: true`.
  A daemon that presents its broker token to the listener names its own session, `legion-daemon:<P>`, as their sender, so Envoy keeps each of them for its hour ([The daemon's own Envoy credential](the-daemons-own-envoy-credential-no-envoy_token_file.md#the-daemons-own-envoy-credential-no-envoy_token_file)).
  The outbox row then waits for Envoy's report of that copy on `notifications.legion.<P>.reports`, which the daemon reads with its consumer `legion-go-<P>-reports`, for 2 hours 5 minutes from that answer (`keptCopyReportBound`, `internal/daemon/kept_role_message.go`): the hour, one more hour, and one 5-minute walk of the listener.
  The row records the answer and that wait in one write, and a report that comes before that write still counts.
  A take receipt ends the row; a dead letter ends it undelivered, as the list below says, with Envoy's cause in its reason.
  The listener sets no end to its report: its walk can drop a copy with a dead letter later than that, whatever the copy's age, as after a stop of the listener or of its NATS server.
  So a row with no report by the end of its wait ends with no word whether it was delivered, with the reason that Envoy sent neither a take receipt nor a dead letter for the copy, and a report that comes after that changes nothing.
  An Envoy listener before `legion-envoy-v40.56.0` stores no report of a daemon's message, so each such message ends this way.
  Where an earlier attempt got no decision, or Envoy's cause is not that it found no live holder after the hour, the ending also says that the daemon does not know whether a session received the message, and which of the two is why.
  While it waits, such a row does not keep the issue's pod from its idle release;

- a daemon with an `envoy_token_file` names no sender session, so Envoy keeps none of those three messages, and each one's outbox row keeps it instead (`publishKeptToRole`, `internal/daemon/kept_role_message.go`).
  Such a row tries again on its backoff, about once a minute, until a session holds the role, for one hour from the later of the row's making and the role's last ready (`keptRoleMessageHoldBound`).
  The daemon tests that hour on the listener's answer: past it, a refusal of the message or no holder of the role ends the row.
  No answer, an answer that cannot be read, or an error that refuses nothing (401, 421, 429 or any 5xx) does not.
  So a row that is past its hour goes out at least once more, and its role gets the message if a session holds it by then.
  The one exception is a role whose claim records a session that the daemon finds not holding it: the daemon sends nothing to it, and past the hour the row ends.
  While the wake pacing holds the role's launch, the row waits for that launch and the hour does not end it.
  The row is kept in the daemon's own database, so a daemon that restarts delivers the message to a session that holds the role after the restart.

  A row ends without a send where its message has nothing left to do:

  - The claim of the role failed to start, or is over.

  - The work of the issue ended: the issue left the workflow, its root closed done, or a stop of its root reached it.
    The work of a root whose tree the operator holds goes on.

  - A new run or a next change of the issue started after the row was made, also where a merge that the daemon learned late dates that run back.

  - A hook prompt: the role finished a run of its step that started after the hook fired, also where the step has started again since and the record still shows that it finished.
    A role that works more than one task of the issue still gets the prompt, since the row does not say which task it is for.

  - A phase-ended message: the parent no longer waits on its children.

  Where the listener has decided nothing about a row that is past its hour, the daemon writes one `LEGION FLEET ALERT` with the case `role_send_overdue` for all such rows, once also after a restart.
  `roles` is how many roles wait, `oldestRole` the one that has waited longest, `waitingSince` since when, and `lastAnswer` what it last got: `no_answer`, `unreadable`, the listener's own word such as `delivery_failed`, or an error such as `error_503`.
  The alert closes once each such row has gone out, has ended, has got a refusal or is held by a project release.
  A new start of the role closes it for no row, though the hour of that row then runs again from the ready of its session.
  Look at the Envoy listener and at its NATS server; for `error_401` at the daemon's token, and for `error_421` at the address the daemon has for the listener.

  A row that a project release holds waits unrun until the release finishes and spends no attempt, and nothing ends it while the release holds it ([Releasing a project's pods](releasing-a-projects-pods.md#releasing-a-projects-pods)).
  From then, a row for a role the release stopped waits for that role's next start, which the finish's read of the task roster or the daemon's next boot gives, until its session holds the role again; the hour cannot end it while that start is coming, and then runs from that session's ready.
  A row for any other role is counted from its making or from the role's last ready, as above, the release's time counting toward its hour, so one whose hour passed during the release goes out after the finish, and ends once an attempt finds no holder or is refused.
  Each attempt that finds no holder costs a `404` from Envoy and a WARN request line naming the outcome `role_no_source_session`;

- a hook prompt that ends undelivered is named in a comment on the issue that says, for each prompt, the hook, the move back the prompt was for, why it ended and its words, and that no session received them.
  Where the daemon does not know whether a session received them, the comment says so and why: an earlier attempt got no decision, Envoy's cause for its dead letter is not that it found no live holder after the hour, or Envoy sent neither a take receipt nor a dead letter for the copy it kept.
  That comment is held for one hour from the first such end, and every prompt to the same role on the same issue that ends in that hour is added to it; the held comment is the outbox row itself, so a restart of the daemon inside the hour adds to the same comment.
  The prompt that opens such a comment also sends the issue's architect a `hook-prompt-undelivered` notice, which names the hook, the role, why, and when the comment posts.
  A prompt that the listener refuses for what it holds (400 or 413) ends at any age with an ERROR line, `outbox row's message is refused for what it holds and dropped`, and with no comment.
  A daemon of an earlier release ends the row at the `404` of a listener that refuses the keep, so the prompt is lost (`scripts/e2e/hook-prompt-two-builds.sh` proves both outcomes).
  Before a listener pin moves to such a listener, use the [daemon release gate](../../packages/envoy/scripts/daemon-release-gate.sh) to check the deployment with the commit that carries the waiting daemon.
  Run with no arguments, the script prints the inputs that it needs.
  Move the pin only when the gate prints `GATE OPEN`.

- a phase-ended message, which tells a parent's worker that the admission pass ended its phase, ends with a log line and with no comment on the issue, since the role's next task from the daemon names its phase anyway.
  The line is `outbox phase-ended message finished undelivered: ` and then `no live session holds the role`, `its last send was refused`, `the work it is about has ended`, `Envoy dropped the copy it kept for the role` or `Envoy sent no report of the copy it kept for the role`, with the reason in `why`.
  Where the daemon does not know whether it was delivered, for a reason of the list above, it says `finished with no word whether it was delivered` in place of `finished undelivered`;

- a kept prompt to an agent of a task goes to the claim of the worker on that agent's step, which can be another role's, as the planner's can work the implementer's step.
  The workflow writes one for an attestation: the attested head of an input task to the implementation task that reads it, and a rejected review to its reviewer or to the implementation tasks it failed.
  It ends with the log line of a phase-ended message, which starts with `outbox cap prompt` here, and with no comment on the issue;

- a merge-conflict notice, which tells a role that its pull request conflicts with its base, waits in its row until the session of the role's current launch holds the role (`deliverHeld`, `internal/daemon/conflict_notice.go`).
  It ends undelivered once the role's claim has failed to start, or once the workflow no longer owes it, as when the conflict is gone;

- the daemon's informational role message (`outbox.roleMessage`: a design gate's move or an approved round stuck on its merge state) finishes undelivered when no live session holds the role, since it reports a moment that has passed by the time anyone claims the role; one that a project's pause held for a role a pause stopped waits for that role instead ([Pausing a project](pausing-a-project.md#pausing-a-project)).

With `role_service: true`, the role service keeps nothing for a role that nobody holds, and the daemon does what the list above says on that service's answers, with that service's alerts in place of `role_send_overdue` ([Sending role messages through the role service](sending-role-messages-through-the-role-service.md)).
