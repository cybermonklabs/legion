---
title: Agent conversation interface
parent: legion
---
Built (LEGION-232): the live view at `/agents/<session>/live`, `packages/dispatch/web/src/features/agent-view/` in the web app and `@legion/pi-shared/agent-stream` on the session's side. Two decisions settled it: build on **assistant-ui** rather than write a client, and **stream live without storing** — a session's content passes through the Dispatch server to an open page and is never written to its database, leaving the session's own transcript on its host as the record. A session publishes its events to the Envoy listener, which relays them to the Dispatch server, which serves them to the web app; talking back reuses the existing delivery modes. An Oh My Pi session publishes from the `pi-envoy` extension and a Claude Code session from the claude-envoy plugin's own Claude Code mod (INFRA-1026), so both show each prompt, the assistant's text as it is written, its thinking where the host keeps it, and each tool call with its arguments and its result. The targeted exchanges a person sent a session (`btw`, `aside`, `steer`) and its replies are stored as before, and the thread shows them beside the streamed turns. The server's agent view on `GET /ws/live` (`dispatch-api`) queues at most 8 MiB of frames for each viewer whose browser reads slower than the session produces; past that it ends the view as `behind`, and the resubscribe rebuilds from the session's own replay. A page that stops reading meets the socket's own bounds first (#2449): the writer's 10 s write deadline (`liveSocketWriteWait`) ends the socket, which holds at most 16 of the hub's frames (`liveSocketQueue`) and 64 stream frames (`liveSocketStream`); the agent view's 8 MiB bounds only what it buffers while the socket writes slower than the session produces. This component has no paths of its own: its code lives in the Dispatch web and plugin components.

A browser Send holds one transcript row from the press through storage and any matching live turn.
The view gives the press a place in the transcript and uses its request key for the row, not as the stored message's ID.
The sender's conversation read associates that key with the stored message as soon as the write commits.
If the Send answers first, its stored message fills the row until the list provides it.

The live stream still names the stored ID, and a tagged turn takes the row only after the existing content checks pass.
A new tagged turn with an unknown ID waits while the current Send is in flight.
The stream can arrive before either the read or the Send answer names the record.
The view releases the turn when the stored ID is known or that Send settles or stops.
It does not withdraw already visible turns.
A refusal keeps its row with Retry and Discard and does not hide a separately stored record.

The browser check runs against the local stack from `bash scripts/e2e/envoy-session-delivery.sh --serve`.
Set `SEND_ROW_ORIGIN`, `SEND_ROW_OMP`, and `SEND_ROW_CLAUDE` to the Dispatch URL and the two session IDs the stack prints.
From `packages/dispatch`, run `bunx playwright test e2e/acceptance/send-row.spec.ts --workers=1`.
