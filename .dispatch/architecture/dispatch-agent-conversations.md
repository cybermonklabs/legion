---
title: Agent conversation interface
parent: legion
---
Built (LEGION-232): the live view at `/agents/<session>/live`, `packages/dispatch/web/src/features/agent-view/` in the web app and `@legion/pi-shared/agent-stream` on the session's side. Two decisions settled it: build on **assistant-ui** rather than write a client, and **stream live without storing** — a session's content passes through the Dispatch server to an open page and is never written to its database, leaving the session's own transcript on its host as the record. A session publishes its events to the Envoy listener, which relays them to the Dispatch server, which serves them to the web app; talking back reuses the existing delivery modes. An Oh My Pi session publishes from the `pi-envoy` extension and a Claude Code session from the claude-envoy plugin's own Claude Code mod (INFRA-1026), so both show each prompt, the assistant's text as it is written, its thinking where the host keeps it, and each tool call with its arguments and its result. The targeted exchanges a person sent a session (`btw`, `aside`, `steer`) and its replies are stored as before, and the thread shows them beside the streamed turns. The server's agent view on `GET /ws/live` (`dispatch-api`) queues at most 8 MiB of frames for each viewer whose browser reads slower than the session produces; past that it ends the view as `behind`, and the resubscribe rebuilds from the session's own replay. A page that stops reading meets the socket's own bounds first (#2449): the writer's 10 s write deadline (`liveSocketWriteWait`) ends the socket, which holds at most 16 of the hub's frames (`liveSocketQueue`) and 64 stream frames (`liveSocketStream`); the agent view's 8 MiB bounds only what it buffers while the socket writes slower than the session produces. This component has no paths of its own: its code lives in the Dispatch web and plugin components.

`LiveViews` (`web/src/features/agent-view/live-views.ts`) owns each open session's draft and reading place and the set of mounted conversations.
It mounts at most two conversations.
When both panes are visible, only those panes are mounted.
When a single pane is replaced or left, the last view can linger for its 30-second watch window.
Leaving a split starts one watch window for both views.
Returning to one of them keeps the other's original deadline.
Opening a third view alone during that window sleeps the pane that did not last hold keyboard focus.
Replacing a visible pane sleeps the replaced view immediately.
Close removes the row, draft, reading place and subscription.
Only visible conversations mark replies read.
Lingering views remain mounted, hidden and inert until they sleep.
Moving a session between panes keeps its keyed React subtree (`MountedLiveViews.tsx`).

`AgentConversationPage` offers shell input for a Send or Aside only when the agent's registered capabilities include `shell-input`.
This changes the message box and its help, not what Dispatch sends.
