import type { ScopeTable } from "./keymap-catalogue-entry";

export const DOCUMENT_ACTIONS = {
  "comment-on-selection": {
    label: "Comment on selection",
    keys: ["$mod+Alt+m"],
    palette: false,
    inEditable: true,
    surface: "document",
  },
  "open-link": {
    label: "Open the link at the caret",
    keys: ["Alt+Enter"],
    palette: false,
    inEditable: true,
    surface: "document",
  },
  "leave-editor": {
    label: "Take the focus out of the editor",
    keys: [],
    fixedKeys: ["Escape"],
    palette: false,
    inEditable: true,
    surface: "document",
    waiting: true,
  },
  "define-in-editor": {
    label: "Define the selected words",
    keys: ["$mod+Alt+y"],
    palette: false,
    inEditable: true,
    surface: "document",
  },
  "quote-in-editor": {
    label: "Quote selected document words in a reply",
    keys: ["$mod+Alt+q"],
    palette: false,
    inEditable: true,
    surface: "document",
  },
} as const satisfies ScopeTable;
