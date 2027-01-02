export const navigationShortcuts = {
  inbox: "g i",
  agents: "g a",
  settings: "g s",
  peek: "i",
  newIssue: "c",
  hideSidebar: "Shift+S",
  search: /^(?:Ctrl K|⌘K)$/u,
} as const;

export const expectedNavigationTooltips = [
  "search",
  "new issue",
  "hide sidebar",
  "inbox",
  "peek",
  "agents",
  "issues",
  "priorities",
  "settings",
  "project",
  "pinned issue",
  "pinned agent",
  "unpin agent",
  "agent workspace",
] as const;
