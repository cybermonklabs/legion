import type { KeymapScope } from "./keymap";

export const SCOPE_LABELS: Record<KeymapScope, string> = {
  "agent-live": "Agent workspace",
  agents: "Agents",
  answers: "Answered by you",
  architecture: "Architecture",
  ask: "Ask card",
  board: "Board",
  dialog: "Dialog",
  document: "Document",
  global: "Global",
  inbox: "Inbox",
  issue: "Issue",
  project: "Project",
  threads: "Threads",
  tree: "Tree",
};

export const SCOPE_ORDER: readonly KeymapScope[] = [
  "ask",
  "global",
  "project",
  "architecture",
  "board",
  "issue",
  "threads",
  "document",
  "inbox",
  "agents",
  "agent-live",
  "answers",
  "tree",
  "dialog",
];

export const SHORTCUTS_SECTION_ID = "keyboard-shortcuts";
