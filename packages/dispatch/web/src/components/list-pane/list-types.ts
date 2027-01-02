import type { InboxDismissSeen } from "@legion/contracts";

export const ALL_GROUP_KEY = "all";

export const ROW_ATTRIBUTE = "data-inbox-row";

export const ROW_SELECTOR = `[${ROW_ATTRIBUTE}]`;

export type AskAnswered = (askId: string, act?: "decline") => void;

export interface InboxDismissRow {
  readonly id: string;
  readonly seen: InboxDismissSeen;
}

export interface RowWindow {
  drawRow: (id: string, index: number, land: (row: HTMLElement) => void) => () => void;
  focusRow: (id: string, index: number, align?: "auto" | "center", onFocus?: () => void) => void;
  focusTarget: () => string | undefined;
  carryFocus: (id: string, index: number) => void;
  windowedOrigin: () => string | undefined;
}
