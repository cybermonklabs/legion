---
title: Oh My Pi plugin interface
parent: legion
depends_on: [envoy-client]
paths: [packages/pi-shared]
---
The private workspace package both Oh My Pi plugins bundle (`@legion/pi-shared`): the versioned in-process interface the Envoy plugin publishes and the Legion plugin reads, and the modules both entries inline — the role-claim bridge, the injected-user-turn record, the subagent check, the host types, the jj session attribution overlay every harness's pane commits through — with the real-binary test harness and the shared skills-guard and cross-import rules.

Since interface version 9, the role-claim bridge also carries the controller's `controllerProcess` flag and its `readControllerNotice` read (`src/role-claim-bridge.ts`).
pi-envoy, pi-legion and claude-envoy read the launch's role profile from `LEGION_ROLE_PROFILE` through `src/role-profile.ts`, which also names the legacy-only agents.
`src/legacy-skills.json` and `src/role-skills.json` name the two Legion skill catalogs, which `src/role-skills.ts` reads and checks once as it loads.
`src/daemon-launched.ts` distinguishes daemon-launched roles from operator-started controllers.
Its `withholdsDispatchFirst` suppresses the injected `dispatch-first` text only for daemon-launched roles under `rebuilt`.
`src/context-request.ts` and `src/custom-entry.ts` read a provider request and a session's custom entries.
pi-envoy's per-request context and pi-legion's controller re-read both use those last two modules.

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
