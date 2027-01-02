import type { ScopeTable } from "./keymap-catalogue-entry";

export const PROJECT_ACTIONS = {
  "toggle-view": {
    label: "Toggle List / Board",
    keys: ["v"],
    palette: true,
    surface: "project-page",
  },
  next: {
    label: "Next row",
    keys: ["j"],
    palette: false,
    repeats: true,
    surface: "project-list",
  },
  previous: {
    label: "Previous row",
    keys: ["k"],
    palette: false,
    repeats: true,
    surface: "project-list",
  },
  open: {
    label: "Open",
    keys: ["o"],
    palette: true,
    surface: "project-list",
  },
  "open-enter": {
    label: "Open the focused row",
    keys: [],
    fixedKeys: ["Enter"],
    palette: false,
    surface: "project-list",
  },
  "open-new-tab": {
    label: "Open in a new tab",
    keys: ["Shift+O"],
    palette: true,
    surface: "project-list",
    waiting: true,
  },
  select: {
    label: "Select or deselect the focused row",
    keys: ["x"],
    palette: false,
    surface: "project-list",
  },
  filter: {
    label: "Open the filter panel",
    keys: ["Shift+F"],
    palette: true,
    surface: "project-list",
  },
  display: {
    label: "Open the display menu",
    keys: ["Shift+V"],
    palette: true,
    surface: "project-list",
  },
} as const satisfies ScopeTable;
