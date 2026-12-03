---
title: Oh My Pi plugin interface
parent: legion
depends_on: [envoy-client]
paths: [packages/pi-shared]
---
The private workspace package both Oh My Pi plugins bundle (`@legion/pi-shared`): the versioned in-process interface the Envoy plugin publishes and the Legion plugin reads, and the modules both entries inline — the role-claim bridge, the injected-user-turn record, the subagent check, the host types, the jj session attribution overlay every harness's pane commits through — with the real-binary test harness and the shared skills-guard and cross-import rules.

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
