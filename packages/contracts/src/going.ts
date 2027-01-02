import type { DisplayTree } from "./dispatch-api-core";

export const GOING_EVENT_TEXT = "text";

export const GOING_EVENT_ITEM = "item";

export const GOING_EVENT_CUT = "cut";

export const GOING_EVENT_CHANGED = "changed";

export const GOING_EVENT_NONE = "none";

export const GOING_EVENT_REPLACE = "replace";

export const GOING_EVENT_WAIT = "wait";

export const GOING_EVENT_END = "end";

export const GOING_EVENT_ERROR = "error";

export const GOING_EVENT_BLOCK = "block";

export const GOING_ERROR_ANSWER_DID_NOT_ARRIVE = "ANSWER_DID_NOT_ARRIVE";

export const GOING_ERROR_NO_MODEL_CONFIGURED = "NO_MODEL_CONFIGURED";

export const GOING_ERROR_AGENT_UNAVAILABLE = "AGENT_UNAVAILABLE";

export const GOING_ERROR_ANSWER_FAILED = "ANSWER_FAILED";
export const GOING_ERROR_ANSWER_STOPPED = "ANSWER_STOPPED";
export const GOING_ERROR_ANSWER_SUPERSEDED = "ANSWER_SUPERSEDED";

export const GOING_ERROR_ANSWER_WITHDRAWN = "ANSWER_WITHDRAWN";

export const GOING_ERROR_ANSWER_WITHDRAWN_BY_RUN = "ANSWER_WITHDRAWN_BY_RUN";

export const GOING_ERROR_SEARCH_FAILED = "SEARCH_FAILED";

export const GOING_ERROR_SERVER_BUSY = "SERVER_BUSY";
export const GOING_ERROR_SERVER_RESTARTED = "SERVER_RESTARTED";

export const GOING_GRANT_END_CODES = [
  "SESSION_ENDED",
  "SIGN_IN_EXPIRED",
  "TOKEN_REVOKED",
  "TOKEN_EXPIRED",
  "MEMBERSHIP_ENDED",
  "SOURCE_LOST",
  "SCOPE_MISSING",
] as const;

export const GOING_ANSWER_WORD_MAX = 120;

export const GOING_HIT_RUNE_MAX = 1000;

export const GOING_REQUEST_RUNE_MAX = 12000;

export const GOING_SEARCH_MAX = 1;

export const GOING_MODEL_CALL_MAX = 2;

export const GOING_WORDS_MAX = 2000;

export const GOING_RUN_MS = 1_200_000;

export const GOING_RUN_HEADER = "Dispatch-Going-Run";

export const GOING_REQUEST_TTL_MS = 3_600_000;

export interface GoingTextEvent {
  readonly event: typeof GOING_EVENT_TEXT;
  readonly data: { readonly text: string };
}

export interface GoingItemEvent {
  readonly event: typeof GOING_EVENT_ITEM;
  readonly data: {
    readonly kind: string;
    readonly id: string;
    readonly href: string;
    readonly title: string;
  };
}

export interface GoingCutEvent {
  readonly event: typeof GOING_EVENT_CUT;
  readonly data: { readonly words: number };
}

export interface GoingChangedEvent {
  readonly event: typeof GOING_EVENT_CHANGED;
  readonly data: { readonly dropped: number };
}

export interface GoingNoneEvent {
  readonly event: typeof GOING_EVENT_NONE;
  readonly data: Record<string, never>;
}

export interface GoingReplaceEvent {
  readonly event: typeof GOING_EVENT_REPLACE;
  readonly data: Record<string, never>;
}

export interface GoingWaitEvent {
  readonly event: typeof GOING_EVENT_WAIT;
  readonly data: { readonly until?: string };
}

export interface GoingEndEvent {
  readonly event: typeof GOING_EVENT_END;
  readonly data: {
    readonly words: number;
    readonly items: number;
    /** How many distinct items the run gave its model to read; absent when it gave none, and from a server older than this field. `items` counts only the ones the answer linked. */
    readonly given?: number;
    readonly text_tree?: DisplayTree;
  };
}

export interface GoingErrorEvent {
  readonly event: typeof GOING_EVENT_ERROR;
  readonly data: { readonly code: string; readonly text_tree?: DisplayTree };
}

export type GoingBlockKind =
  | "chart"
  | "progress"
  | "table"
  | "issue_list"
  | "agent_status"
  | "metric"
  | "timeline";

export interface GoingBlockSource {
  readonly source: string;
  readonly params: Readonly<Record<string, unknown>>;
  readonly table: string;
}

export interface GoingChartSpec extends GoingBlockSource {
  readonly x: string;
  readonly y: string;
  readonly mark: "bar" | "line";
}

export interface GoingTableSpec extends GoingBlockSource {
  readonly columns: readonly string[];
}

export interface GoingMetricSpec extends GoingBlockSource {
  readonly field: string;
  readonly label: string;
  readonly compare?: string;
  readonly compare_label?: string;
}

export interface GoingProgressSpec extends GoingBlockSource {
  readonly label: string;
  readonly done: string;
  readonly total: string;
}

interface GoingBlockFrame<K extends GoingBlockKind, S> {
  readonly kind: K;
  readonly title: string;
  readonly spec: S;
  readonly rows: readonly Readonly<Record<string, unknown>>[];
}

export type GoingBlockData =
  | GoingBlockFrame<"chart", GoingChartSpec>
  | GoingBlockFrame<"table", GoingTableSpec>
  | GoingBlockFrame<"metric", GoingMetricSpec>
  | GoingBlockFrame<"progress", GoingProgressSpec>
  | GoingBlockFrame<"issue_list", GoingBlockSource>
  | GoingBlockFrame<"agent_status", GoingBlockSource>
  | GoingBlockFrame<"timeline", GoingBlockSource>;

export interface GoingBlockEvent {
  readonly event: typeof GOING_EVENT_BLOCK;
  readonly data: GoingBlockData;
}

export type GoingEvent =
  | GoingTextEvent
  | GoingItemEvent
  | GoingCutEvent
  | GoingChangedEvent
  | GoingNoneEvent
  | GoingReplaceEvent
  | GoingWaitEvent
  | GoingBlockEvent
  | GoingEndEvent
  | GoingErrorEvent;
