import type { ScopeTable } from "./keymap-catalogue-entry";

export const AGENTS_ACTIONS = {
  search: {
    label: "Search agents",
    keys: ["/"],
    palette: true,
    surface: "agents",
  },
  next: {
    label: "Next agent",
    keys: ["j"],
    palette: false,
    repeats: true,
    surface: "agents",
  },
  previous: {
    label: "Previous agent",
    keys: ["k"],
    palette: false,
    repeats: true,
    surface: "agents",
  },
  compose: {
    label: "Message the focused agent",
    keys: [],
    fixedKeys: ["Enter"],
    palette: true,
    surface: "agents",
  },
  "issue-picker": {
    label: "Pick an issue for the message",
    keys: ["i"],
    palette: true,
    surface: "agents",
  },
  pin: {
    label: "Pin or unpin the focused agent",
    keys: ["Shift+P"],
    palette: true,
    surface: "agents",
  },
  select: {
    label: "Select or deselect the focused agent",
    keys: ["x"],
    palette: false,
    surface: "agents",
  },
  back: {
    label: "Close the issue picker, or go back to the agent row",
    keys: [],
    fixedKeys: ["Escape"],
    palette: false,
    inEditable: true,
    surface: "agents",
  },
  filter: {
    label: "Open the filter panel",
    keys: ["Shift+F"],
    palette: true,
    surface: "agents",
  },
} as const satisfies ScopeTable;
