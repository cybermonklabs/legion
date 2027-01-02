import type { KeySurface } from "./keymap-entry";

export const ISSUE_LIST_KEYS = {
  next: { id: "list-next", keys: "j", label: "Next issue" },
  open: { id: "list-open", keys: "o", label: "Open issue" },
  openOnEnter: { id: "list-open-enter", keys: "Enter", label: "Open the focused issue" },
  previous: { id: "list-previous", keys: "k", label: "Previous issue" },
  select: { id: "list-select", keys: "x", label: "Select or deselect the focused issue" },
} as const;

export interface PageKey {
  readonly id: string;
  readonly keys: readonly string[];
  readonly label: string;
  readonly surface: KeySurface;
}

export const PAGE_KEYS: readonly PageKey[] = Object.values(ISSUE_LIST_KEYS).map(
  ({ id, keys, label }) => ({ id, keys: [keys], label, surface: "project-list" })
);
