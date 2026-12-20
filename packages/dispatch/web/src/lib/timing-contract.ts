import { DISPATCH_TIMING_POST_ROUTES } from "@legion/contracts/dispatch-api-limits";
import type { DeliberateDeleteCase } from "@legion/proof-editor";

export const TIMING_MARK = {
  firstScreen: "dispatch.first-screen",
  inboxOpen: "dispatch.inbox.open",
  askAnswer: "dispatch.issue.answer",
  issueComment: "dispatch.issue.comment",
  liveSend: "dispatch.agent-live.send",
  send: "dispatch.send",
  display: "dispatch.display",
  displayMissing: "dispatch.display-missing",
  firstLoad: "dispatch.first-load",
  modelAid: "dispatch.model-aid",
} as const;

export const TIMING_ACTION = {
  askAnswer: "Issue answer",
  issueComment: "Issue comment",
  liveSend: "Agent live send",
} as const;

export const RUM_MARKS = Object.values(TIMING_MARK);
export type TimingMarkName = (typeof RUM_MARKS)[number];

/** This action counts the editor's deliberate deletes of another writer's content, the replaced
 *  elements it aligns by the fallback above the alignment's size bound, and each reading it makes
 *  with no carry (at the answer bound, of an answer with no answer-start marker, and where the
 *  relay-race guard withholds), rather than measuring time. Keep it outside `RUM_MARKS`, which
 *  expert-path uses both to query Datadog and to project timing events. */
export const DELIBERATE_DELETE_MARK = "dispatch.editor.deliberate-delete";

export const TIMED_WRITE_ROUTES = {
  [TIMING_MARK.liveSend]: DISPATCH_TIMING_POST_ROUTES.live,
  [TIMING_MARK.askAnswer]: DISPATCH_TIMING_POST_ROUTES.askAnswer,
  [TIMING_MARK.issueComment]: DISPATCH_TIMING_POST_ROUTES.issueComments,
} as const;
export type WritePressName = keyof typeof TIMED_WRITE_ROUTES;

const SAVED_WRITE_ID = /^[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}$/i;

export function isSavedWriteId(value: unknown): value is string {
  return typeof value === "string" && SAVED_WRITE_ID.test(value);
}
export type NamedPressName = typeof TIMING_MARK.inboxOpen | WritePressName;
export const NAMED_PRESS_NAMES = [
  TIMING_MARK.inboxOpen,
  TIMING_MARK.askAnswer,
  TIMING_MARK.issueComment,
  TIMING_MARK.liveSend,
] as const;
export const PRESS_LIMIT_MS = 15_000;
/** The most bytes one view's first load may receive (`dispatch.first-load`'s `total_bytes`). */
export const FIRST_LOAD_BYTES_BOUND = 2_000_000;
/** The latest a view's first screen may be drawn, from its navigation or its press. */
export const FIRST_SCREEN_BOUND_MS = 2_500;

export const RENDER_SOURCE = { element: "element", frameBound: "frame_bound" } as const;
export type RenderSource = (typeof RENDER_SOURCE)[keyof typeof RENDER_SOURCE];
export type RenderTiming =
  | { render_source: typeof RENDER_SOURCE.element }
  | { render_source: typeof RENDER_SOURCE.frameBound; render_bound_ms: number };

export type PressEventTiming = {
  readonly event_duration_ms: number;
  readonly input_delay_ms: number;
  readonly presentation_ms: number;
  readonly processing_ms: number;
};

/** A step's draw, measured before the step reached `PRESS_LIMIT_MS`. */
type MeasuredTiming = RenderTiming & { duration_ms: number; over_bound_ms?: never };
/** A step that reached `PRESS_LIMIT_MS` from its start with no draw measured: the mark carries the
 *  bound and no duration. */
type OverBoundTiming = {
  over_bound_ms: typeof PRESS_LIMIT_MS;
  duration_ms?: never;
  render_bound_ms?: never;
  render_source?: never;
};
type FirstScreenTiming = (MeasuredTiming | OverBoundTiming) & { issue_key?: string };
type PressTiming = Partial<PressEventTiming> & {
  issue_key?: string;
  press_to_mark_ms: number;
  press_view?: string;
};
/** The press's request, answered with its timing ID, which names the answering attempt's log
 *  line: `request_ms` is that attempt's own time, from its start to its answer. */
type JoinedRequest = {
  request_id: string;
  request_ms: number;
  request_route: string;
  request_pending?: never;
  request_replayed?: true;
};
/** The press's write, answered with Dispatch's replay of the answer it keeps for the write's key
 *  (`Idempotency-Replayed`) and no timing ID: no log line holds a run of its own to join, and
 *  `request_ms` is the answering attempt's own time. A replay with a timing ID is a
 *  `JoinedRequest` with `request_replayed`. */
type ReplayedRequest = {
  request_ms: number;
  request_replayed: true;
  request_route: string;
  request_id?: never;
  request_pending?: never;
};
/** The press's request, answered on a retry with no timing ID and no replay: its route names the
 *  request the result waited for, though no log line can be joined to it. A first attempt
 *  answered so names none. */
type UnjoinedRequest = {
  request_route: string;
  request_id?: never;
  request_ms?: never;
  request_pending?: never;
  request_replayed?: never;
};
/** The request that answered a named press, as its mark names it. */
export type AnsweredRequest = JoinedRequest | ReplayedRequest | UnjoinedRequest;
/** The press's request had not answered at the bound: an attempt of it was still out, or none
 *  was yet sent. */
type PendingRequest = {
  request_pending: true;
  request_route: string;
  request_id?: never;
  request_ms?: never;
  request_replayed?: never;
};
/** A measured mark's request, with `request_attempts`: how many attempts of it went out, the
 *  answering one included, given from 2 and on every replay. A mark without it was answered on
 *  its first attempt. */
export type MeasuredRequest = AnsweredRequest & { request_attempts?: number };
/** An over-bound mark's request, which counts no attempts. */
type OverBoundRequest = (AnsweredRequest | PendingRequest) & { request_attempts?: never };
export const PRESS_REQUEST_FIELDS = {
  request_id: true,
  request_route: true,
  request_ms: true,
  request_pending: true,
  request_attempts: true,
  request_replayed: true,
} satisfies Record<Fields<MeasuredRequest | PendingRequest>, true>;
type NoPressRequest = { [Field in Fields<MeasuredRequest | PendingRequest>]?: never };
/** `Measured` names the request fields a measured press mark may carry, `OverBound` those an
 *  over-bound one may carry. */
type NamedPressTiming<Measured, OverBound> = PressTiming &
  ((MeasuredTiming & Measured) | (OverBoundTiming & OverBound));
type SendTiming = {
  message_id: string;
  request_attempts: number;
  send_view: string;
  duration_ms?: number;
};

/** The model aids a person presses: Rewrite and Define. */
export type ModelAid = "rewrite" | "define";
/** One press of a model aid as the page drew it: `shown` with the milliseconds from the press to
 *  the render that first drew its words and to the render that drew the whole answer, `failed`
 *  when its failure was drawn first, `abandoned` when the person left it first. Only a `shown`
 *  press carries times, so no failed or left press reads as a fast one. */
type ModelAidTiming =
  | { aid: ModelAid; outcome: "shown"; first_word_ms: number; whole_ms: number }
  | { aid: ModelAid; outcome: "failed" | "abandoned"; first_word_ms?: never; whole_ms?: never };

export const DISPLAY_MISSING_REASON = {
  publish: "missing_publish",
  relay: "missing_relay",
  roundTrip: "missing_rtt",
  invalid: "invalid_timing",
} as const;
export type DisplayMissingReason =
  (typeof DISPLAY_MISSING_REASON)[keyof typeof DISPLAY_MISSING_REASON];
const displayMissingReasons = Object.values(DISPLAY_MISSING_REASON);

export function isDisplayMissingReason(value: unknown): value is DisplayMissingReason {
  return displayMissingReasons.some((reason) => reason === value);
}

type DisplaySample = {
  arrival_to_draw_ms: number;
  duration_ms: number;
  published_at_ms: number;
  relayed_at_ms: number;
  round_trip_ms: number;
};

/** One first load of a view (`lib/first-load.ts`): a tab of today's issue page, or the Board.
 *  Each answer and live frame it received until its reads ended (`settled_ms`, R1's end) counts,
 *  a repeated path each time it answered; `refetch_bytes` is the part of `json_bytes` that
 *  answered a path already answered in it. `project_list_reads` counts its reads of a whole
 *  project's issue list (`GET /api/v1/issues?project=`). With `first_screen_readable` false (no
 *  Element Timing, or a page hidden during the load) no first screen could be read, and the load
 *  is neither drawn nor missing. `ended` says how it ended: its reads quiet and its first screen
 *  drawn or unreadable, the 15 s cap, or the reader leaving it. */
export type FirstLoadRecord = {
  view: "issue" | "board";
  tab?: string;
  lanes?: boolean;
  project?: string;
  issue_key?: string;
  trigger: "navigation" | "press" | "push";
  ended: "settled" | "cap" | "left";
  total_bytes: number;
  json_bytes: number;
  socket_bytes: number;
  refetch_bytes: number;
  reads: number;
  project_list_reads: number;
  first_screen_ms: number | null;
  first_screen_missing: boolean;
  first_screen_readable: boolean;
  lcp_ms: number | null;
  settled_ms: number;
};

type TimingMarkContexts = Record<
  WritePressName,
  NamedPressTiming<MeasuredRequest, OverBoundRequest>
> & {
  // A measured open with no timed read of its own, or whose read's first attempt answered with no
  // timing ID, carries no request field. An open at the bound with no answered request of its own
  // names its thread's own read (the ask, comment list, message list or session messages), timed
  // or already out before its press, by route and `request_pending` while that read is out. It
  // names no other read its result waits on, such as a document read, and carries no request
  // field when its own read is not out.
  [TIMING_MARK.inboxOpen]: NamedPressTiming<
    MeasuredRequest | NoPressRequest,
    OverBoundRequest | NoPressRequest
  >;
  [TIMING_MARK.firstScreen]: FirstScreenTiming;
  [TIMING_MARK.send]: SendTiming;
  [TIMING_MARK.display]: DisplaySample & RenderTiming;
  [TIMING_MARK.displayMissing]: { count: 1; reason: DisplayMissingReason };
  [TIMING_MARK.firstLoad]: FirstLoadRecord;
  [TIMING_MARK.modelAid]: ModelAidTiming;
};
/** The deliberate-delete mark's context, typed by the editor's own cases: the case alone, and for
 *  a fallback above the alignment's size bound the characters of the whole element and of its
 *  target's. No document text, no block ID, no item ID and no person or session. */
type DeliberateDeleteContext =
  | { case: Exclude<DeliberateDeleteCase, "alignment-fallback"> }
  | {
      case: Extract<DeliberateDeleteCase, "alignment-fallback">;
      element_length: number;
      target_length: number;
    };
type CountMarkContexts = {
  [DELIBERATE_DELETE_MARK]: DeliberateDeleteContext;
};
/** Every mark `rumMark` sends, with its context. */
export type RumMarkContexts = TimingMarkContexts & CountMarkContexts;
export type RumMarkName = keyof RumMarkContexts;
type Fields<T> = T extends unknown ? keyof T : never;
/** RUM input is unknown until the report checks the fields it uses. */
export type RawTimingContext = Readonly<
  Partial<Record<Fields<TimingMarkContexts[TimingMarkName]> | "web_build", unknown>>
>;

/** Measurements belong to one connection, even after the page replaces it. */
export interface SocketRoundTrip {
  latest(): number | undefined;
  /** Unless canceled, waitForFirst calls done once:
   *  - If the socket ended, it calls immediately with undefined, even after an earlier RTT.
   *  - If the live socket has a measurement, it calls immediately with the latest RTT.
   *  - Otherwise, it waits, then calls with the first RTT or with undefined if the socket ends first.
   *  The returned function cancels the wait.
   *  Callers bound their pending samples and cancel this wait when a sample is released. */
  waitForFirst(done: (roundTripMs: number | undefined) => void): () => void;
}

export interface LiveOutput {
  readonly receivedAt: number;
  readonly publishedAt?: number | undefined;
  readonly relayedAt?: number | undefined;
  readonly roundTripMs?: number | undefined;
}

export function displayDurationMs(
  publishedAt: number | undefined,
  relayedAt: number | undefined,
  roundTripMs: number | undefined,
  arrivalToDraw: number | undefined
): number | undefined {
  if (
    publishedAt === undefined ||
    !Number.isSafeInteger(publishedAt) ||
    publishedAt <= 0 ||
    relayedAt === undefined ||
    !Number.isSafeInteger(relayedAt) ||
    relayedAt < publishedAt ||
    roundTripMs === undefined ||
    roundTripMs <= 0 ||
    arrivalToDraw === undefined ||
    arrivalToDraw <= 0
  )
    return;
  const duration = relayedAt - publishedAt + roundTripMs / 2 + arrivalToDraw;
  if (Number.isFinite(duration)) return duration;
}

export function displayTiming(
  { publishedAt, relayedAt, roundTripMs, receivedAt }: LiveOutput,
  drawAt: number
): DisplaySample | { reason: DisplayMissingReason } {
  if (publishedAt === undefined) return { reason: DISPLAY_MISSING_REASON.publish };
  if (relayedAt === undefined) return { reason: DISPLAY_MISSING_REASON.relay };
  if (roundTripMs === undefined) return { reason: DISPLAY_MISSING_REASON.roundTrip };
  const arrivalToDraw = drawAt - receivedAt;
  const duration = displayDurationMs(publishedAt, relayedAt, roundTripMs, arrivalToDraw);
  if (duration === undefined) return { reason: DISPLAY_MISSING_REASON.invalid };
  return {
    arrival_to_draw_ms: arrivalToDraw,
    duration_ms: duration,
    published_at_ms: publishedAt,
    relayed_at_ms: relayedAt,
    round_trip_ms: roundTripMs,
  };
}
