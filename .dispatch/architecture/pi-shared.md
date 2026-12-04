---
title: Oh My Pi plugin interface
parent: legion
depends_on: [envoy-client]
paths: [packages/pi-shared]
---
The private workspace package both Oh My Pi plugins bundle (`@legion/pi-shared`): the versioned in-process interface the Envoy plugin publishes and the Legion plugin reads, and the modules both entries inline — the role-claim bridge, the injected-user-turn record, the subagent check, the host types, the jj session attribution overlay every harness's pane commits through — with the real-binary test harness and the shared skills-guard and cross-import rules.

`src/agent-stream.ts` keeps a bounded conversation ring in the session process. Runtime adapters
can give it a settled event with a stable source ID, a source label, and optional public content.
The ring sends the label as the first text part and substitutes placeholders for non-text parts.
The 512 KiB limit counts the UTF-8 bytes of the serialized frame and its replay array.
Each retained runtime event owns a bounded prefix of the text.
When replay requires a clearing frame, the publisher counts its bytes too.
The same limit applies to Envoy cards. Only byte overflow adds the `… truncated` marker.
Replay still reserves space for its header frames and sends the newest rows that fit.
If a new event exceeds the replay space left after its header, replay keeps the words that fit instead of dropping the whole event.
The 16,000-character cap still applies to ordinary prose and reasoning.
It does not serialize host details or change the protocol version.
For a journal with out-of-order timestamps, the ring orders committed rows by journal position without changing their display times.
An adapter that reads a journal separately can supply a position or correct an existing snapshot under the same ID.
The same ring replaces a conversation when a host changes its selected history without changing the session ID.
It keeps the latest clearing frame in replay so late frames cannot restore abandoned rows.

`src/startup-turn.ts` defines the journal tag for an operator-launched controller start.
That tag is not a Dispatch message ID.

The handoff record's Dispatch read (`src/handoff-record.ts`) names no program of its own: its caller passes the `User-Agent` it sends, so a harness's `legion` tool names itself. That read still calls `/api/v1`, which is deprecated from the first `legion-envoy` release that carries pull request #4274, the release that first serves `/api/v2`, and which ends at the instant a deployment sets in `DISPATCH_API_V1_END`; the `User-Agent` is how Dispatch's access log tells such a caller apart until it moves.
