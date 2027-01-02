import type { ScopeTable } from "./keymap-entry";

export const GLOBAL_ACTIONS = {
  search: {
    label: "Search and actions",
    keys: ["$mod+k"],
    inEditable: true,
    palette: false,
    surface: "global",
  },
  "search-only": {
    label: "Search",
    keys: ["/"],
    palette: false,
    surface: "global",
  },
  help: {
    label: "Keyboard shortcuts",
    keys: ["?"],
    palette: true,
    surface: "global",
  },
  create: {
    label: "Create issue",
    keys: ["c"],
    palette: true,
    surface: "global",
  },
  "go-inbox": {
    label: "Go to Inbox",
    keys: ["g i"],
    palette: true,
    surface: "global",
  },
  "go-agents": {
    label: "Go to Agents",
    keys: ["g a"],
    palette: true,
    surface: "global",
  },
  "go-settings": {
    label: "Go to Settings",
    keys: ["g s"],
    palette: true,
    surface: "global",
  },
  "go-documents": {
    label: "Go to Documents",
    keys: ["g d"],
    palette: true,
    surface: "global",
  },
  "go-project": {
    label: "Go to project…",
    keys: ["g p"],
    palette: false,
    surface: "global",
  },
  "inbox-drawer": {
    label: "Open the inbox",
    keys: ["i"],
    palette: true,
    surface: "global",
  },
  "toggle-sidebar": {
    label: "Toggle sidebar",
    keys: ["Shift+S"],
    palette: true,
    surface: "global",
  },
  "toggle-margin": {
    label: "Toggle margin",
    keys: ["Shift+M"],
    palette: true,
    surface: "margin",
  },
  "toggle-details": {
    label: "Open or close Details",
    keys: ["Shift+M"],
    palette: true,
    surface: "details",
  },
  "dialog.close": {
    label: "Close dialog",
    keys: [],
    fixedKeys: ["Escape"],
    inEditable: true,
    palette: false,
    surface: "global",
  },
  "quote-reply": {
    label: "Quote selected words in a reply",
    keys: ["q"],
    palette: false,
    surface: "global",
  },
  "define-selected-ask-words": {
    label: "Define selected words of an ask",
    keys: ["d"],
    palette: false,
    surface: "global",
  },
} as const satisfies ScopeTable;
