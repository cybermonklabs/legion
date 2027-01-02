import type { ScopeTable } from "./keymap-entry";

export const AGENTS_ACTIONS = {
  "agents.filter": {
    label: "Open the filter panel",
    keys: ["Shift+F"],
    palette: true,
    surface: "agents",
  },
} as const satisfies ScopeTable;
