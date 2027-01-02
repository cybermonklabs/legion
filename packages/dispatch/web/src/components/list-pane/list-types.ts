import type { MarkItemV2 } from "@legion/contracts/dispatch-api-v2";

export const ALL_GROUP_KEY = "all";

export const ROW_ATTRIBUTE = "data-inbox-row";

export const ROW_SELECTOR = `[${ROW_ATTRIBUTE}]`;

export type AskAnswered = (askId: string) => void;

export interface InboxDismissRow {
  readonly id: string;
  readonly mark: Extract<MarkItemV2, { kind: "message" | "thread" }>;
}

export interface RowWindow {
  drawRow: (id: string, index: number, land: (row: HTMLElement) => void) => () => void;
  focusRow: (id: string, index: number, align?: "auto" | "center", onFocus?: () => void) => void;
  focusTarget: () => string | undefined;
  carryFocus: (id: string, index: number) => void;
  windowedOrigin: () => string | undefined;
}
