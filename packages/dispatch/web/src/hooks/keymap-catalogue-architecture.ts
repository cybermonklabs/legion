import type { ScopeTable } from "./keymap-entry";

export const ARCHITECTURE_ACTIONS = {
  next: {
    label: "Next component",
    keys: ["j"],
    palette: false,
    repeats: true,
    surface: "architecture",
  },
  previous: {
    label: "Previous component",
    keys: ["k"],
    palette: false,
    repeats: true,
    surface: "architecture",
  },
  arrows: {
    label: "Next / previous component while one is focused",
    keys: [],
    fixedKeys: ["ArrowDown", "ArrowUp"],
    palette: false,
    repeats: true,
    surface: "architecture",
  },
  open: {
    label: "Open the focused component: its children, else its details",
    keys: ["o"],
    fixedKeys: ["Enter"],
    palette: true,
    surface: "architecture",
  },
  descend: {
    label: "Into the focused component's children",
    keys: ["l"],
    fixedKeys: ["ArrowRight"],
    palette: false,
    repeats: true,
    surface: "architecture",
  },
  ascend: {
    label: "Up one level",
    keys: ["h"],
    fixedKeys: ["ArrowLeft"],
    palette: true,
    repeats: true,
    surface: "architecture",
  },
  back: {
    label: "Back to the component row, then out",
    keys: [],
    fixedKeys: ["Escape"],
    inEditable: true,
    palette: false,
    surface: "architecture",
  },
} as const satisfies ScopeTable;
