import type { KeyBinding } from "../shell/keymap";

/** The Issues scope's keys. The page supplies each run/availability when it registers them;
 *  importing this declaration alone registers nothing. Focus keys stay out of the palette. */
export const ISSUES_KEYS = {
  next: {
    effect: "moves the reader",
    id: "next",
    keys: "j",
    label: "Next issue",
    palette: false,
  },
  previous: {
    effect: "moves the reader",
    id: "previous",
    keys: "k",
    label: "Previous issue",
    palette: false,
  },
  moveDown: {
    effect: "moves the reader",
    id: "move-down",
    keys: "Shift+J",
    label: "Move issue down",
  },
  moveUp: {
    effect: "moves the reader",
    id: "move-up",
    keys: "Shift+K",
    label: "Move issue up",
  },
} as const satisfies Record<string, Omit<KeyBinding, "run">>;
