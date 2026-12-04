---
title: Agent conversation interface
parent: legion
---
Built (LEGION-232): the live view at `/agents/<session>/live`, `packages/dispatch/web/src/features/agent-view/` in the web app and `@legion/pi-shared/agent-stream` on the session's side. Two decisions settled it: build on **assistant-ui** rather than write a client, and **stream live without storing** — a session's content passes through the Dispatch server to an open page and is never written to its database, leaving the session's own transcript on its host as the record. A session publishes its events to the Envoy listener, which relays them to the Dispatch server, which serves them to the web app; talking back reuses the existing delivery modes. An Oh My Pi session publishes from the `pi-envoy` extension and a Claude Code session from the claude-envoy plugin's own Claude Code mod (INFRA-1026), so both show each prompt, the assistant's text as it is written, its thinking where the host keeps it, and each tool call with its arguments and its result. The targeted exchanges a person sent a session (`btw`, `aside`, `steer`) and its replies are stored as before, and the thread shows them beside the streamed turns. The server's agent view on `GET /ws/live` (`dispatch-api`) queues at most 8 MiB of frames for each viewer whose browser reads slower than the session produces; past that it ends the view as `behind`, and the resubscribe rebuilds from the session's own replay. A page that stops reading meets the socket's own bounds first (#2449): the writer's 10 s write deadline (`liveSocketWriteWait`) ends the socket, which holds at most 16 of the hub's frames (`liveSocketQueue`) and 64 stream frames (`liveSocketStream`); the agent view's 8 MiB bounds only what it buffers while the socket writes slower than the session produces. This component has no paths of its own: its code lives in the Dispatch web and plugin components.

Runtime announcements (`e:` IDs) and Oh My Pi Envoy cards (`c<timestamp>:` IDs) use version-1 user-shaped messages for older browsers.
The browser shows the source as a heading on a separate event row, not in the viewer's bubble.
It reads the source from the first runtime text part or the card's prefixed heading.
`MarkdownBody` draws the heading and body in the literal host (`ReferenceHostIs` with `host="diff"`).
Neither is a Dispatch record or has a stored tree. Markdown punctuation and link syntax remain literal.
A complete card fence displays its contents as code, without the outer backticks.
Long bodies show a preview, including after reload. A button opens the complete body from the live stream or replay.
The browser sorts by `sortAt` when the publisher supplies it, or by the host timestamp `at` otherwise.
The browser draws `at` even when it sorts by `sortAt`.
The publisher's `order` breaks ties. Version-1 messages without an order break ties by ID, live and on replay.

The thread merges the ordered stream with stored Dispatch messages without changing either list's order.
Stored messages keep their authors, timestamps, and microsecond order relative to one another.
A stream row goes first when it and a stored row sort to the same millisecond.
Matched Dispatch messages and command reports still appear once.

While an assistant turn streams, the browser formats its text and reasoning as Markdown.
Complete Dispatch pictures render at their normal width as the turn streams.
Text references to Dispatch stay inert because their addresses can still change in the next frame.
When the turn settles, the browser resolves text references from the final text, not from the last animation frame.

When the host replaces a conversation under the same session ID, the publisher sends a `conversation-cleared` frame before reannouncing the retained rows.
Its sequence number excludes older messages and tool results, even if they arrive later.
Header state and stored Dispatch messages do not change.
An older browser ignores the clearing frame and can still draw the message frames.
