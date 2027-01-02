import type { ScopeTable } from "./keymap-entry";

export const DOCUMENT_ACTIONS = {
  "comment-on-selection": {
    label: "Comment on selection",
    keys: ["$mod+Alt+m"],
    inEditable: true,
    palette: false,
    surface: "document",
  },
  "open-link": {
    label: "Open the link at the caret",
    keys: [],
    fixedKeys: ["Alt+Enter"],
    inEditable: true,
    palette: false,
    surface: "document",
  },
  "define-selection-in-editor": {
    label: "Define the selected words",
    keys: ["$mod+Alt+y"],
    inEditable: true,
    palette: false,
    surface: "document",
  },
  "define-selection": {
    label: "Define selected words",
    keys: ["d"],
    palette: false,
    surface: "document",
  },
  "quote-reply-in-editor": {
    label: "Quote selected document words in a reply",
    keys: ["$mod+Alt+q"],
    inEditable: true,
    palette: false,
    surface: "document",
  },
  "document-issue-next": {
    label: "Next issue",
    keys: ["j"],
    palette: false,
    repeats: true,
    surface: "document",
  },
  "document-issue-previous": {
    label: "Previous issue",
    keys: ["k"],
    palette: false,
    repeats: true,
    surface: "document",
  },
  "document-issue-open": {
    label: "Open issue",
    keys: ["o"],
    palette: true,
    surface: "document",
  },
  "document-issue-enter": {
    label: "Open the focused issue",
    keys: [],
    fixedKeys: ["Enter"],
    palette: false,
    surface: "document",
  },
} as const satisfies ScopeTable;
