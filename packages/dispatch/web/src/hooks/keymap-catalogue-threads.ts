import { listPaneActions } from "./keymap-catalogue-list";
import type { ScopeTable } from "./keymap-entry";

export const THREADS_ACTIONS = {
  ...listPaneActions("threads", {
    open: "Open its document at this item",
    search: "Search threads",
  }),
  snooze: {
    label: "Snooze the focused question",
    keys: ["h"],
    palette: true,
    surface: "threads",
  },
} as const satisfies ScopeTable;
