import type { ScopeTable } from "./keymap-entry";

export const PROJECT_ACTIONS = {
  "project.filter": {
    label: "Open the filter panel",
    keys: ["Shift+F"],
    palette: true,
    surface: "project-list",
  },
  "project.display": {
    label: "Open the display menu",
    keys: ["Shift+V"],
    palette: true,
    surface: "project-list",
  },
  "toggle-view": {
    label: "Toggle List / Board",
    keys: ["v"],
    palette: true,
    surface: "project-page",
  },
} as const satisfies ScopeTable;
