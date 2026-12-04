---
title: Agent conversation interface
parent: legion
---
Built (LEGION-232): the live view at `/agents/<session>/live`, `packages/dispatch/web/src/features/agent-view/` in the web app and `@legion/pi-shared/agent-stream` on the session's side. Two decisions settled it: build on **assistant-ui** rather than write a client, and **stream live without storing** — a session's content passes through the Dispatch server to an open page and is never written to its database, leaving the session's own transcript on its host as the record. A session publishes its events to the Envoy listener, which relays them to the Dispatch server, which serves them to the web app; talking back reuses the existing delivery modes. An Oh My Pi session publishes from the `pi-envoy` extension and a Claude Code session from the claude-envoy plugin's own Claude Code mod (INFRA-1026), so both show each prompt, the assistant's text as it is written, its thinking where the host keeps it, and each tool call with its arguments and its result. The targeted exchanges a person sent a session (`btw`, `aside`, `steer`) and its replies are stored as before, and the thread shows them beside the streamed turns. The server's agent view on `GET /ws/live` (`dispatch-api`) queues at most 8 MiB of frames for each viewer whose browser reads slower than the session produces; past that it ends the view as `behind`, and the resubscribe rebuilds from the session's own replay. A page that stops reading meets the socket's own bounds first (#2449): the writer's 10 s write deadline (`liveSocketWriteWait`) ends the socket, which holds at most 16 of the hub's frames (`liveSocketQueue`) and 64 stream frames (`liveSocketStream`); the agent view's 8 MiB bounds only what it buffers while the socket writes slower than the session produces. This component has no paths of its own: its code lives in the Dispatch web and plugin components.

The live view draws stored messages and streamed turns as soon as they arrive.
When the second copy of a user turn arrives and matches the first, the view keeps the runtime message ID from the first copy.
assistant-ui uses that ID as the React key.
If a later read no longer validates the match, the stream returns to its own logical key and loses the stored byline. It keeps a borrowed runtime ID while the turn remains visible, unless a distinct visible stored row needs that ID.
Adding or removing a user byline leaves the painted body under the same parent, so unchanged text stays mounted.

When a later frame changes the Markdown in a turn, `MarkdownBody` builds the new markup off the page and patches the existing body.
Unchanged paragraphs, nested items and portal hosts keep their DOM nodes even if siblings change order.
The painter keeps any `elementtiming` marker added to a retained node to measure its paint.
A large paint applies its changes in batches. If a newer answer interrupts it, the painter undoes only those changes; the last complete body is restored without moving the nodes that never changed.

The logical turn key is `dispatch:<id>` while the match is valid, regardless of which copy arrived first.
Raw stream IDs that start with `dispatch:` or `stream:` gain a `stream:` prefix before display. Other raw stream IDs keep their original form.
