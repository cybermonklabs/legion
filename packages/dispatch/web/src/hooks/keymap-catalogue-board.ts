import type { ScopeTable } from "./keymap-entry";

export const BOARD_ACTIONS = {
  "board.filter": {
    label: "Open the filter panel",
    keys: ["Shift+F"],
    palette: true,
    surface: "board",
  },
} as const satisfies ScopeTable;
