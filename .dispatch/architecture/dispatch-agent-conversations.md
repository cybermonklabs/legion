---
title: Agent conversation interface
parent: legion
---
Built (LEGION-232): the live view at `/agents/<session>/live`, `packages/dispatch/web/src/features/agent-view/` in the web app and `@legion/pi-shared/agent-stream` on the session's side. Two decisions settled it: build on **assistant-ui** rather than write a client, and **stream live without storing** — a session's content passes through the Dispatch server to an open page and is never written to its database, leaving the session's own transcript on its host as the record. A session publishes its events to the Envoy listener, which relays them to the Dispatch server, which serves them to the web app; talking back reuses the existing delivery modes. An Oh My Pi session publishes from the `pi-envoy` extension and a Claude Code session from the claude-envoy plugin's own Claude Code mod (INFRA-1026), so both show each prompt, the assistant's text as it is written, its thinking where the host keeps it, and each tool call with its arguments and its result. The targeted exchanges a person sent a session (`btw`, `aside`, `steer`) and its replies are stored as before, and the thread shows them beside the streamed turns. The server's agent view on `GET /ws/live` (`dispatch-api`) queues at most 8 MiB of frames for each viewer whose browser reads slower than the session produces; past that it ends the view as `behind`, and the resubscribe rebuilds from the session's own replay. A page that stops reading meets the socket's own bounds first (#2449): the writer's 10 s write deadline (`liveSocketWriteWait`) ends the socket, which holds at most 16 of the hub's frames (`liveSocketQueue`) and 64 stream frames (`liveSocketStream`); the agent view's 8 MiB bounds only what it buffers while the socket writes slower than the session produces. This component has no paths of its own: its code lives in the Dispatch web and plugin components.

The live view's **Attach file** button opens the browser's file chooser by keyboard or touch.
Selecting a file or image uploads it as an artifact of the displayed session.
The reference joins that session's draft without replacing any text or sending the message.
Closing the chooser without a selection leaves the draft unchanged.
`LiveViews` keeps the session's draft when the composer is unmounted and restores it when the composer returns.
The tab keeps the draft for the signed-in person.
A session lapse keeps the draft. A confirmed sign-out or a different login discards it.
If the page reloads before it adds every file reference, the composer restores the draft kept in the tab.
It tells the person to attach any missing files again.
The upload itself may already have reached Dispatch. Dismissing the notice does not change the draft text.

The live view waits for the assistant message to finish streaming before it reads an Oh My Pi `ask` form.
If the call has no result, the live view shows question text, context and choice labels outside the tool disclosure.
Like the terminal, the preview does not use `style`, `hidden` or `aria-hidden` attributes to decide which words to show.
It shows plain text only: it does not render the form, apply its styles, create links, load media or show control values.
Reply in the message box with Delivery mode set to **Send**.
Send delivers a chat message to the same session.
If this question stays here after your message is sent, the form is still open, and the agent reads your message only once the form is answered or closed where the session runs.
Send closes the terminal form without submitting it only if the session takes Send as an interrupt of the running turn.
The agent waits for the form to close before reading a message card or a direct Send with Interrupt Mode set to `wait`.
The preview cannot tell which delivery route the host uses.
Send does not approve a tool.
The preview and its reply instructions disappear when the tool result arrives.

The access log identifies successful writes. It does not show that the session used an uploaded file or received a message.

1. The correlation starts with a `dispatch: request` line for a browser `POST` with `status=201` and `caller_kind=user`.
   The `user_agent` identifies the browser, `web_build` identifies the web app build, and `path` contains the session ID.

2. For **Attach file**, use `route=/api/v1/agents/{session_id}/artifacts` with `upload_source=file-picker`.
   Resolve the stored `artifact_id` and `artifact_version` in that session to its Dispatch reference.
   Find that reference in the session's next user turn after the upload.
   Match the version when the reference is pinned.
   If an unpinned reference could refer to a different upload, do not count it.

3. For a native **Ask** reply, use `route=/api/v1/agents/{session_id}/messages` with `message_source=live-view`.
   Find the user turn in the same Oh My Pi session whose `tag` equals `dispatch_message_id`.
   Find the preceding `ask` tool result, `Ask interrupted by message`.
   Match its tool call ID to the assistant's `ask` call.
   Count the reply only when that interruption belongs to the tagged turn.
   A `201` alone does not show that Oh My Pi received the message.
