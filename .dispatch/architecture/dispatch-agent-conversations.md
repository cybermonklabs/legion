---
title: Agent conversation interface
parent: legion
---
Built (LEGION-232): the live view at `/agents/<session>/live`, `packages/dispatch/web/src/features/agent-view/` in the web app and `@legion/pi-shared/agent-stream` on the session's side. Two decisions settled it: build on **assistant-ui** rather than write a client, and **stream live without storing** — a session's content passes through the Dispatch server to an open page and is never written to its database, leaving the session's own transcript on its host as the record. A session publishes its events to the Envoy listener, which relays them to the Dispatch server, which serves them to the web app; talking back reuses the existing delivery modes. An Oh My Pi session publishes from the `pi-envoy` extension and a Claude Code session from the claude-envoy plugin's own Claude Code mod (INFRA-1026), so both show each prompt, the assistant's text as it is written, its thinking where the host keeps it, and each tool call with its arguments and its result. The targeted exchanges a person sent a session (`btw`, `aside`, `steer`) and its replies are stored as before, and the thread shows them beside the streamed turns. The server's agent view on `GET /ws/live` (`dispatch-api`) queues at most 8 MiB of frames for each viewer whose browser reads slower than the session produces; past that it ends the view as `behind`, and the resubscribe rebuilds from the session's own replay. A page that stops reading meets the socket's own bounds first (#2449): the writer's 10 s write deadline (`liveSocketWriteWait`) ends the socket, which holds at most 16 of the hub's frames (`liveSocketQueue`) and 64 stream frames (`liveSocketStream`); the agent view's 8 MiB bounds only what it buffers while the socket writes slower than the session produces. This component has no paths of its own: its code lives in the Dispatch web and plugin components.

For Oh My Pi and Claude Code, a replay can name an opaque cursor for turns that came before it.
The browser exchanges that cursor for one page from `GET /api/v1/agents/{session_id}/stream/history`.
Dispatch also mounts the route under `/api/v2`.
The route applies the live view's credential rules, then asks the session on its existing NATS control subject.
It forwards the page with `Cache-Control: private, no-store` and writes nothing to the database.
The host reads from its replay ring and, if needed, from the transcript of the active conversation.
The page uses the replay's frame-count and UTF-8 byte limits.
The browser adds missing turns without replacing a live frame.
The browser keeps the turns in the mounted view across reconnects to the same conversation and discards them when the view sleeps.
If a bounded replay starts after the newest turn the browser kept, the browser requests pages before the replay until they reach the older turns it kept.
The browser remembers the prior run's last turn before the relay can forward live frames that overtake a late replay.
It compares turns in transcript order, not by gaps in stream sequence numbers.
The cursor for the gap is separate from the cursor for prepending one page at the top.
On a failed read, the browser keeps both runs and shows a retry control before the first turn in the newer run.
The follow hook restores the reader's place after insertion, or stays at the latest turn if the reader was following.
When the socket reconnects or the subscription starts a new replay, the browser cancels pending history reads.
If the host switches conversations without changing the session ID, its replay and live notice identify the new conversation.
The browser drops the old streamed turns and cursor, but keeps messages it read from Dispatch and any unsent text.
At the same timestamp, the page cursor and the browser use the same tie order.
If the session misses the first replay deadline, the relay retries on its normal watch interval.
Live frames continue while the relay waits for the retry.
If the host gives no answer, Dispatch returns `AGENT_HISTORY_NO_ANSWER`.
Live conversation and Send do not depend on a history answer.
