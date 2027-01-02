import type { KeySurface, ScopeTable } from "./keymap-entry";

export const OPTION_KEYS = ["1", "2", "3", "4", "5", "6", "7", "8", "9", "0"] as const;

export function listPaneActions(
  surface: KeySurface,
  words: { readonly open: string; readonly search: string }
) {
  return {
    next: {
      label: "Next row",
      keys: ["j"],
      palette: false,
      repeats: true,
      surface,
    },
    previous: {
      label: "Previous row",
      keys: ["k"],
      palette: false,
      repeats: true,
      surface,
    },
    arrows: {
      label: "Next / previous row while the focus is in the list",
      keys: [],
      fixedKeys: ["ArrowDown", "ArrowUp"],
      palette: false,
      repeats: true,
      surface,
    },
    "scroll-down": {
      label: "Scroll the reading pane down",
      keys: [],
      fixedKeys: ["Space"],
      palette: false,
      repeats: true,
      surface,
    },
    "scroll-up": {
      label: "Scroll the reading pane up",
      keys: [],
      fixedKeys: ["Shift+Space"],
      palette: false,
      repeats: true,
      surface,
    },
    "scroll-top": {
      label: "Scroll to the start of the reading pane",
      keys: ["g g"],
      palette: false,
      surface,
    },
    "scroll-end": {
      label: "Scroll to the end of the reading pane",
      keys: ["Shift+G"],
      palette: false,
      repeats: true,
      surface,
    },
    "open-row": {
      label: "Open the focused row",
      keys: [],
      fixedKeys: ["Enter"],
      palette: true,
      surface,
    },
    reply: {
      label: "Put the cursor in the thread's reply box",
      keys: ["r"],
      palette: true,
      surface,
    },
    open: {
      label: words.open,
      keys: ["o"],
      palette: true,
      surface,
    },
    "copy-ref": {
      label: "Copy the focused row's reference",
      keys: ["y"],
      palette: true,
      surface,
    },
    back: {
      label: "Back to the row, then clear the focused row",
      keys: [],
      fixedKeys: ["Escape"],
      inEditable: true,
      palette: false,
      surface,
    },
    "leave-reading": {
      label: "Back to the list",
      keys: [],
      fixedKeys: ["Escape"],
      inEditable: true,
      palette: false,
      surface,
    },
    "read-pane": {
      label: "Move the focus into the reading pane",
      keys: ["l"],
      palette: true,
      surface,
    },
    search: {
      label: words.search,
      keys: ["f"],
      palette: true,
      surface,
    },
    "leave-search": {
      label: "Back to the list from the search box",
      keys: [],
      fixedKeys: ["Escape"],
      inEditable: true,
      palette: false,
      surface,
    },
    "open-option": {
      label: "Pick an option of the focused ask",
      keys: [],
      fixedKeys: OPTION_KEYS,
      palette: false,
      surface,
    },
    "option-reach": {
      label: "Pick an option of the open question",
      keys: [],
      fixedKeys: OPTION_KEYS,
      palette: false,
      surface,
    },
  } as const satisfies ScopeTable;
}
