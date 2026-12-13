import { join } from "node:path";
import { fileURLToPath } from "node:url";
import type { TooltipCallerEntry } from "@legion/design/checks/design-app";

const source = fileURLToPath(new URL("../src/", import.meta.url));

export const AGENTS_TOOLTIP_CALLERS: readonly TooltipCallerEntry[] = [
  {
    component: "ContextRing",
    file: join(source, "components/ContextRing.tsx"),
    cases: [{ id: "agent-live-context-ring", route: "agent-live", context: "page" }],
  },
  {
    component: "AgentConversationPage",
    file: join(source, "features/agent-view/AgentConversationPage.tsx"),
    cases: [
      { id: "agent-live-presence", route: "agent-live", context: "page" },
      { id: "agent-live-footer-machine", route: "agent-live", context: "page" },
    ],
  },
  {
    component: "AssistantMessage",
    file: join(source, "features/agent-view/AgentThread.tsx"),
    cases: [{ id: "agent-live-assistant-model", route: "agent-live", context: "page" }],
  },
  {
    component: "AgentThread",
    file: join(source, "features/agent-view/AgentThread.tsx"),
    cases: [
      { id: "agent-live-composer-hint", route: "agent-live", context: "page" },
      { id: "agent-live-attach-file", route: "agent-live", context: "page" },
      { id: "agent-live-phone-keyboard", route: "agent-live", context: "page" },
    ],
  },
  {
    component: "MessageBoxHelp",
    file: join(source, "features/agent-view/MessageBoxHelp.tsx"),
    cases: [{ id: "agent-live-message-box-help", route: "agent-live", context: "page" }],
  },
  {
    component: "PaneControls",
    file: join(source, "features/agent-view/MountedLiveViews.tsx"),
    cases: [{ id: "agent-live-pane-open-next-unavailable", route: "agent-live", context: "page" }],
  },
  {
    component: "OpenAgentRow",
    file: join(source, "features/agent-view/OpenAgentsColumn.tsx"),
    cases: [
      { id: "agent-live-open-row-name", route: "agent-live", context: "page" },
      { id: "agent-live-open-row-untitled-name", route: "agent-live", context: "page" },
      { id: "agent-live-open-row-unread", route: "agent-live", context: "page" },
      { id: "agent-live-open-row-side-unavailable", route: "agent-live", context: "page" },
    ],
  },
  {
    component: "RefRow",
    file: join(source, "features/agent-view/ReferenceTriggers.tsx"),
    cases: [{ id: "agent-live-picker-session-id", route: "agent-live", context: "page" }],
  },
  {
    component: "SessionPicker",
    file: join(source, "features/agent-view/SessionSettings.tsx"),
    cases: [
      { id: "agent-live-model-picker", route: "agent-live", context: "page" },
      { id: "agent-live-thinking-picker", route: "agent-live", context: "page" },
    ],
  },
  {
    component: "ThinkingControl",
    file: join(source, "features/agent-view/SessionSettings.tsx"),
    cases: [{ id: "agent-live-thinking-pill", route: "agent-live", context: "page" }],
  },
  {
    component: "AskCountPill",
    file: join(source, "features/agents/AgentsPage.tsx"),
    cases: [
      { id: "agents-needs-you-count", route: "agents", context: "page" },
      { id: "agents-waiting-on-agent-count", route: "agents", context: "page" },
    ],
  },
  {
    component: "AgentRow",
    file: join(source, "features/agents/AgentsPage.tsx"),
    cases: [
      { id: "agents-row-name", route: "agents", context: "page" },
      { id: "agents-row-machine", route: "agents", context: "page" },
      { id: "agents-row-unread", route: "agents", context: "page" },
    ],
  },
  {
    component: "BroadcastComposer",
    file: join(source, "features/agents/BroadcastComposer.tsx"),
    cases: [
      { id: "agents-broadcast-heading", route: "agents", context: "page" },
      { id: "inbox-compose-broadcast-heading", route: "inbox", context: "page" },
      { id: "issue-shell-compose-broadcast-heading", route: "issue", context: "shell" },
    ],
  },
  {
    component: "PinnedAgentRow",
    file: join(source, "features/sidebar/Sidebar.tsx"),
    cases: [
      { id: "inbox-shell-pinned-unread", route: "inbox", context: "shell" },
      { id: "issue-shell-pinned-unread", route: "issue", context: "shell" },
    ],
  },
];
