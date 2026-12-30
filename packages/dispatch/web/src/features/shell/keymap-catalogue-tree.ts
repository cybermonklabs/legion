import type { ScopeTable } from "./keymap-catalogue";

/** The `tree` scope's actions, by id (`keymap-catalogue.ts` names each `tree.<id>`): the
 *  Conversation tab's tree, `conversation-tree/useTreeKeys.ts`. Its scope stands above the issue
 *  page's while the focus is in the tree, and there its letters fallback keeps every letter it
 *  does not use; another key it shares with the issue page runs the tree's action there and the
 *  issue page's elsewhere (`ABOVE_WHILE_FOCUSED`, `keymap-refusal.ts`). Its keys that are no
 *  person's to change stay written out there: Tab and Shift+Tab, the arrows that fold, Enter, and
 *  the option digits. Each action repeats while its key is held, as each of the tree's keys did
 *  before this table held them: a held `q` moves on through the open questions, a held `n`
 *  through the proposals that wait. */
export const TREE_ACTIONS = {
  "zoom-in": {
    label: "Zoom into the row",
    keys: ["."],
    palette: false,
    repeats: true,
    surface: "tree",
  },
  "zoom-out": {
    label: "Zoom back out one level",
    keys: [","],
    palette: true,
    repeats: true,
    surface: "tree",
  },
  "next-waiting": {
    label: "Next proposal that waits for you",
    keys: ["n"],
    palette: true,
    repeats: true,
    surface: "tree",
  },
  "next-question": {
    label: "Next open question",
    keys: ["q"],
    palette: true,
    repeats: true,
    surface: "tree",
  },
  // Moving the selection by row is no row of the command bar, for the Inbox's `j` and `k`'s
  // reason.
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
    repeats: true,
    surface: "tree",
  },
  last: {
    label: "Last row",
    keys: ["End"],
    palette: true,
    repeats: true,
    surface: "tree",
  },
  accept: {
    label: "Accept the proposal",
    keys: ["a"],
    palette: true,
    repeats: true,
    surface: "tree",
  },
  edit: {
    label: "Edit the proposal's words",
    keys: ["e"],
    palette: true,
    repeats: true,
    surface: "tree",
  },
  reject: {
    label: "Reject the proposal",
    keys: ["r"],
    palette: true,
    repeats: true,
    surface: "tree",
  },
  undo: {
    label: "Undo the last act",
    keys: ["$mod+z", "u"],
    palette: false,
    repeats: true,
    surface: "tree",
  },
  "leave-editor": {
    label: "Save the words and stop editing",
    keys: ["$mod+Enter"],
    fixedKeys: ["Escape"],
    inEditable: true,
    palette: false,
    repeats: true,
    surface: "tree",
  },
} as const satisfies ScopeTable;
