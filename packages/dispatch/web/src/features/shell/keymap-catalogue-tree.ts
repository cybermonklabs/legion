import type { ScopeTable } from "./keymap-catalogue";

/** The `tree` scope's actions, by id (`keymap-catalogue.ts` names each `tree.<id>`): the
 *  Conversation tab's tree, `conversation-tree/useTreeKeys.ts`. Its scope stands above the issue
 *  page's while the focus is in the tree, and there its letters fallback keeps every letter it
 *  does not use, so its keys meet only the shell's. Its keys that are no person's to change stay
 *  written out there: Tab and Shift+Tab, the arrows that fold, Enter, and the option digits. */
export const TREE_ACTIONS = {
  "zoom-in": {
    label: "Zoom into the row",
    keys: ["."],
    palette: false,
    surface: "tree",
  },
  "zoom-out": {
    label: "Zoom back out one level",
    keys: [","],
    palette: true,
    surface: "tree",
  },
  "next-waiting": {
    label: "Next proposal that waits for you",
    keys: ["n"],
    palette: true,
    surface: "tree",
  },
  "next-question": {
    label: "Next open question",
    keys: ["q"],
    palette: true,
    surface: "tree",
  },
  // Moving the selection by row is no row of the command bar, for the Inbox's `j` and `k`'s
  // reason, and it steps, so a held key repeats it.
  next: {
    label: "Next row",
    keys: ["j"],
    fixedKeys: ["ArrowDown"],
    palette: false,
    repeats: true,
    surface: "tree",
  },
  previous: {
    label: "Row above",
    keys: ["k"],
    fixedKeys: ["ArrowUp"],
    palette: false,
    repeats: true,
    surface: "tree",
  },
  first: {
    label: "First row",
    keys: ["Home"],
    palette: true,
    surface: "tree",
  },
  last: {
    label: "Last row",
    keys: ["End"],
    palette: true,
    surface: "tree",
  },
  accept: {
    label: "Accept the proposal",
    keys: ["a"],
    palette: true,
    surface: "tree",
  },
  edit: {
    label: "Edit the proposal's words",
    keys: ["e"],
    palette: true,
    surface: "tree",
  },
  reject: {
    label: "Reject the proposal",
    keys: ["r"],
    palette: true,
    surface: "tree",
  },
  undo: {
    label: "Undo the last act",
    keys: ["$mod+z", "u"],
    palette: false,
    surface: "tree",
  },
  "leave-editor": {
    label: "Save the words and stop editing",
    keys: ["$mod+Enter"],
    fixedKeys: ["Escape"],
    inEditable: true,
    palette: false,
    surface: "tree",
  },
} as const satisfies ScopeTable;
