---
title: Agent conversation interface
parent: legion
---
Built (LEGION-232): the live view at `/agents/<session>/live`, `packages/dispatch/web/src/features/agent-view/` in the web app and `@legion/pi-shared/agent-stream` on the session's side. Two decisions settled it: build on **assistant-ui** rather than write a client, and **stream live without storing** — a session's content passes through the Dispatch server to an open page and is never written to its database, leaving the session's own transcript on its host as the record. The session publishes frames on core NATS. Dispatch relays them to the browser. Messages to the session reuse the existing delivery modes. An Oh My Pi session publishes from the `pi-envoy` extension and a Claude Code session from the claude-envoy plugin's own Claude Code mod (INFRA-1026), so both show each prompt, the assistant's text as it is written, its thinking where the host keeps it, and each tool call with its arguments and its result. The targeted exchanges a person sent a session (`btw`, `aside`, `steer`) and its replies are stored as before, and the thread shows them beside the streamed turns. The server's agent view on `GET /ws/live` (`dispatch-api`) queues at most 8 MiB of frames for each viewer whose browser reads slower than the session produces; past that it ends the view as `behind`, and the resubscribe rebuilds from the session's own replay. A page that stops reading meets the socket's own bounds first (#2449): the writer's 10 s write deadline (`liveSocketWriteWait`) ends the socket, which holds at most 16 of the hub's frames (`liveSocketQueue`) and 64 stream frames (`liveSocketStream`); the agent view's 8 MiB bounds only what it buffers while the socket writes slower than the session produces. This component has no paths of its own: its code lives in the Dispatch web and plugin components.

## Stopping a turn

The session publishes `AgentStreamTurnFrame`, `{v: 1, kind: "turn", seq, running, turnId?, stoppable, reason?}`, at session start, at each turn's start and end, and when its stop ability changes.
`isAgentStreamTurnFrame` checks the fields. The live view takes the highest `seq`, a positive safe integer.
The replay's tail puts the latest turn state first, then settings, the context slot and commands last.
The live view offers Stop only when the latest frame says `running` and `stoppable`.
`turnId` is present exactly while `running` is true, and `reason` exactly when `stoppable` is false.
Both strings must contain 1 to 200 Unicode code points. The live view shows the session's reason when it cannot stop.

`POST /api/v1/agents/{session_id}/interrupts` and `POST /api/v2/agents/{session_id}/interrupts` take `{turn_id}` and use the same caller rules as sending a message to the session.
Dispatch sends `AgentStreamInterrupt`, `{v: 1, type: "interrupt", turnId}`, on `agentstream.<session>.control` and gives it a reply subject under the session's grant.
The session reads it with `parseAgentStreamInterrupt`. It answers on that reply subject without arming a viewer.
The stop can affect only the named turn, not a new turn that starts before the request reaches the session.
`parseAgentStreamInterruptAnswer` reads `AgentStreamInterruptAnswer`, a v1 reply with `outcome`: `stopped` with `withdrawn` (0 to 100 Dispatch message ids), `nothing_to_stop`, or `cannot_stop` with `reason`.
Dispatch returns `{turn_id, outcome, withdrawn?, reason?}` with the fields for that outcome.
If an unkeyed client disconnects, Dispatch continues waiting within the same deadline.
If no valid reply arrives within `AGENT_STREAM_INTERRUPT_ANSWER_MS` (5,000 ms), Dispatch returns `409 AGENT_NO_ANSWER`.
The connection lock and reply subscription cleanup do not delay Stop or replay past their waits.
Dispatch skips a send if it detects a timeout before publication. A publish already in progress may still reach the session.
The timeout warns that the turn may still stop. The live view does not retry and reports when a later frame shows the turn ended.
See [Contracts](contracts.md#agent-stream-stop-protocol) for the wire limits and fixture.

The session's transcript stays on its host. Dispatch stores only the withdrawal on its own delivery record.
For each reported withdrawal, it sets `message_deliveries.withdrawn_at` on the latest attempt that names the stopped session or, when the message's target is a role that session holds, is queued and names no session, never on an attempt to another session.
The database column is null on attempts a stop did not withdraw. An attempt already marked withdrawn produces no new write or event.
Dispatch commits the marks before answering `200`.
While serving, Dispatch accepts a valid late answer for up to one minute after the initial wait.
Shutdown cancels late collection and recording.
Dispatch records withdrawals and logs a late answer separately, without changing the HTTP reply.
Each new mark appends a quiet `message.withdrawn` event with `{message_id, attempt, session_id, target, turn_id}`.
Dispatch keeps the event in the log and the browser feed. Envoy does not deliver it.
HTTP delivery responses omit `withdrawn_at` on attempts a stop did not withdraw and include the withdrawal time on attempts it withdrew.
The bus decoder accepts absence or `null` as no withdrawal.
The live view reads the newest attempt that names the viewed session or, for a message to a role, names no session and is queued or carries a withdrawal. A second viewer or a reload shows the same mark.
