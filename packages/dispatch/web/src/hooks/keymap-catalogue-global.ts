import type { ScopeTable } from "./keymap-catalogue-entry";

export const GLOBAL_ACTIONS = {
  search: {
    label: "Search and actions",
    keys: ["$mod+k"],
    palette: false,
    inEditable: true,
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
  "go-priorities": {
    label: "Go to Priorities",
    keys: [],
    palette: true,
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
    surface: "issue-outline",
  },
  quote: {
    label: "Quote selected words in a reply",
    keys: ["q"],
    palette: false,
    surface: "global",
  },
  define: {
    label: "Define selected words",
    keys: ["d"],
    palette: false,
    surface: "global",
  },
} as const satisfies ScopeTable;
