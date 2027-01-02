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
  "list-next": {
    label: "Next issue",
    keys: ["j"],
    palette: false,
    repeats: true,
    surface: "project-list",
  },
  "list-previous": {
    label: "Previous issue",
    keys: ["k"],
    palette: false,
    repeats: true,
    surface: "project-list",
  },
  "list-open": {
    label: "Open issue",
    keys: ["o"],
    palette: true,
    surface: "project-list",
  },
  "list-open-enter": {
    label: "Open the focused issue",
    keys: [],
    fixedKeys: ["Enter"],
    palette: false,
    surface: "project-list",
  },
  "list-select": {
    label: "Select or deselect the focused issue",
    keys: ["x"],
    palette: false,
    surface: "project-list",
  },
  "priorities-next": {
    label: "Next priority",
    keys: ["j"],
    palette: false,
    repeats: true,
    surface: "priorities",
  },
  "priorities-previous": {
    label: "Previous priority",
    keys: ["k"],
    palette: false,
    repeats: true,
    surface: "priorities",
  },
  "priorities-open": {
    label: "Open priority",
    keys: ["o"],
    palette: true,
    surface: "priorities",
  },
  "priorities-open-enter": {
    label: "Open the focused priority",
    keys: [],
    fixedKeys: ["Enter"],
    palette: false,
    surface: "priorities",
  },
} as const satisfies ScopeTable;
