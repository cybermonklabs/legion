import type { ScopeTable } from "./keymap-catalogue-entry";

export const AGENT_LIVE_ACTIONS = {
  "close-pane": {
    label: "Close active pane",
    keys: ["w"],
    palette: true,
    surface: "agent-live",
  },
  "focus-left": {
    label: "Focus left pane",
    keys: ["h"],
    palette: true,
    surface: "agent-live",
  },
  "focus-right": {
    label: "Focus right pane",
    keys: ["l"],
    palette: true,
    surface: "agent-live",
  },
  "move-left": {
    label: "Move active agent to the left pane",
    keys: ["Shift+H"],
    palette: true,
    surface: "agent-live",
  },
  "move-right": {
    label: "Move active agent to the right pane",
    keys: ["Shift+L"],
    palette: true,
    surface: "agent-live",
  },
  "next-row": {
    label: "Next open agent",
    keys: ["j"],
    palette: false,
    repeats: true,
    surface: "agent-live",
  },
  "previous-row": {
    label: "Previous open agent",
    keys: ["k"],
    palette: false,
    repeats: true,
    surface: "agent-live",
  },
  "open-row": {
    label: "Open selected agent",
    keys: ["o"],
    palette: true,
    surface: "agent-live",
  },
  "row-down": {
    label: "Move selected agent down",
    keys: ["Shift+J"],
    palette: true,
    repeats: true,
    surface: "agent-live",
  },
  "row-up": {
    label: "Move selected agent up",
    keys: ["Shift+K"],
    palette: true,
    repeats: true,
    surface: "agent-live",
  },
  "open-side": {
    label: "Open selected agent to the side",
    keys: ["s"],
    palette: true,
    surface: "agent-live",
  },
} as const satisfies ScopeTable;
