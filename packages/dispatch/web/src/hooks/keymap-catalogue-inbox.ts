import { listPaneActions } from "./keymap-catalogue-list";
import type { ScopeTable } from "./keymap-entry";

export const INBOX_ACTIONS = {
  ...listPaneActions("inbox", {
    open: "Open its document at this item, or its issue",
    search: "Search asks",
  }),
  compose: {
    label: "Write a message to one or more agents",
    keys: ["n"],
    palette: true,
    surface: "inbox",
  },
  select: {
    label: "Select or deselect the focused row",
    keys: ["x"],
    palette: false,
    surface: "inbox",
  },
  "select-range": {
    label:
      "Select or deselect the rows from the last one marked or unmarked without Shift to the focused row",
    keys: ["Shift+X"],
    palette: false,
    surface: "inbox",
  },
  "next-in-range": {
    label: "Next row, taking the range to it",
    keys: ["Shift+J"],
    palette: false,
    repeats: true,
    surface: "inbox",
  },
  "previous-in-range": {
    label: "Previous row, taking the range to it",
    keys: ["Shift+K"],
    palette: false,
    repeats: true,
    surface: "inbox",
  },
  dismiss: {
    label: "Dismiss the focused thread",
    keys: ["e"],
    palette: true,
    surface: "inbox",
  },
  mute: {
    label: "Mute the focused thread",
    keys: ["m"],
    palette: true,
    surface: "inbox",
  },
  agree: {
    label: "Agree with the focused row's answer, or take the mark off",
    keys: ["a"],
    palette: true,
    surface: "inbox",
  },
  "change-answer": {
    label: "Change the focused row's answer",
    keys: ["r"],
    palette: true,
    surface: "inbox",
  },
  snooze: {
    label: "Open the snooze menu of the focused ask, or of every selected ask",
    keys: ["h"],
    palette: true,
    surface: "inbox",
  },
  priority: {
    label: "Open the priority menu of the focused ask's issue",
    keys: ["p"],
    palette: true,
    surface: "inbox",
  },
  approve: {
    label: "Approve the focused approval request",
    keys: ["a"],
    palette: true,
    surface: "inbox",
  },
  "request-changes": {
    label: "Request changes to the focused approval request",
    keys: ["Shift+R"],
    palette: true,
    surface: "inbox",
  },
  "open-new-tab": {
    label: "Open its document at this item, or its issue, in a new tab",
    keys: ["Shift+O"],
    palette: true,
    surface: "inbox",
  },
  "back-from-bulk": {
    label: "Back to the list from the bulk snooze picker",
    keys: [],
    fixedKeys: ["Escape"],
    inEditable: true,
    palette: false,
    surface: "inbox",
  },
  "clear-selection": {
    label: "Clear the selection",
    keys: [],
    fixedKeys: ["Escape"],
    palette: false,
    surface: "inbox",
  },
  "inbox.filter": {
    label: "Open the filter panel",
    keys: ["Shift+F"],
    palette: true,
    surface: "inbox",
  },
  "inbox.display": {
    label: "Open the display menu",
    keys: ["Shift+V"],
    palette: true,
    surface: "inbox",
  },
} as const satisfies ScopeTable;
