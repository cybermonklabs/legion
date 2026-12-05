---
title: Oh My Pi plugin interface
parent: legion
depends_on: [envoy-client]
paths: [packages/pi-shared]
---
The private workspace package both Oh My Pi plugins bundle (`@legion/pi-shared`): the versioned in-process interface the Envoy plugin publishes and the Legion plugin reads, and the modules both entries inline — the role-claim bridge, the injected-user-turn record, the subagent check, the host types, the jj session attribution overlay every harness's pane commits through — with the real-binary test harness and the shared skills-guard and cross-import rules.

`src/approval-message.ts` (`@legion/pi-shared/approval-message`) names the approval message's custom type (`APPROVAL_MESSAGE_TYPE`), which pi-legion places and pi-envoy puts its answers message before. It says which message is the approval message (`isApprovalMessage`) and cuts a request before its trailing run of approval messages (`splitTrailingApproval`). `src/custom-entry.ts` holds the readers of a session's custom entries: every entry of one type (`customEntries`), and the newest one this build can read (`lastCustomEntry`).

`src/context-request.ts` (`@legion/pi-shared/context-request`) holds how both plugins' `context` handlers read one model request. It tells a side turn (`isSideTurn`), the handoff prompt (`isHandoffPrompt`) and a compaction in progress (`sessionCompacting`, read off the live session that `liveAgentSession` finds in the host's `AgentRegistry`) from a request of the conversation's own loop. It says where a request ends on the session's branch (`branchPosition`) and what the request is among its session's conversions (`nextConversion`). `nextConversion` reads the request without the answers messages pi-envoy added after its last message, so both plugins read a request the same way whichever handler runs first. It tells such a message by one predicate that pi-envoy uses too (`isAddedAnswersMessage`): a user message whose first text block is the answers list or its failure line (`isSessionAnswersMessage`), with the stamp that pi-envoy puts on each user message it adds (`ADDED_MESSAGE_TIMESTAMP`, which pi-envoy's `userTextMessage` writes). The module also reads a message's role and timestamp (`roleOf`, `timestampOf`), the key a message is matched by (`messageKey`), and a message's first text (`leadingText`). It cuts a request before a trailing run of messages that match a test (`splitTrailing`), which `splitTrailingApproval` and `nextConversion` both use. A caller passes the host's `AgentRegistry` in, so the module imports host types only and loads where the host package does not resolve, as in each plugin's unit tests.

The daemon client (`src/daemon-client.ts`) reads `POST /legion/v1/claims/approval` as `approval`, under an abort signal the caller passes, so pi-legion's 800 ms deadline leaves no request open. The host types (`src/pi-types.ts`) carry the context's `model`, whose `compat.supportsMidConversationSystem` says whether the model takes a `system` message inside the conversation, and the `before_provider_request` event, whose result replaces the wire body.

The handoff record's Dispatch read (`src/handoff-record.ts`) names no program of its own: its caller passes the `User-Agent` it sends, so a harness's `legion` tool names itself. That read still calls `/api/v1`, which is deprecated from the first `legion-envoy` release that carries pull request #4274, the release that first serves `/api/v2`, and which ends at the instant a deployment sets in `DISPATCH_API_V1_END`; the `User-Agent` is how Dispatch's access log tells such a caller apart until it moves.

`AgentStreamPublisher` keeps the latest `turn` frame in one slot, separate from message history.
`setTurn` numbers a changed state and publishes it only while a viewer is attached.
`publishState` sends the retained frame when the caller arms a previously unwatched publisher.
Replays put it after message history and before settings, context and commands.
The publisher measures the UTF-8 JSON bytes of each command prefix when it normalizes the list.
When the replay tail changes size, it uses those totals to shorten or restore the prefix without
serializing the commands again. Fitting publishes a new command frame only if the prefix changes.
`reset` clears the slot without resetting the sequence counter.
A publisher whose owner never calls `setTurn` sends no turn frames.

`acceptUserTurn` records the handled attempt before it asks Dispatch to accept. Oh My Pi, Claude Code and Codex supply the recipient check.
The shared step checks the recipient around configuration and passes the check to `DispatchClient` for the first accept POST after authentication is ready.
Dispatch decides whether to accept and supplies the stored body for the turn.
The host can use the same candidate check to prepare a reply, but only Dispatch's acceptance authorizes a user turn.
The host plugins share the reply text for an accepted message returned before handoff, a slash command refused before it runs, and a side question refused after closure.
