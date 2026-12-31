import {
  DISPATCH_TIMING_GET_ROUTES,
  DISPATCH_TIMING_POST_ROUTES,
} from "@legion/contracts/dispatch-api-limits";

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

export const TIMED_READ_ROUTES = {
  ...DISPATCH_TIMING_GET_ROUTES,
  ask: "/api/v2/asks/{id}",
} as const;

export const TIMED_WRITE_ROUTES = {
  [TIMING_MARK.liveSend]: DISPATCH_TIMING_POST_ROUTES.live,
  [TIMING_MARK.askAnswer]: "/api/v2/asks/{id}/state",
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
export const FIRST_LOAD_BYTES_BOUND = 2_000_000;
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

type MeasuredTiming = RenderTiming & { duration_ms: number; over_bound_ms?: never };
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
type JoinedRequest = {
  request_id: string;
  request_ms: number;
  request_route: string;
  request_pending?: never;
  request_replayed?: true;
};
type ReplayedRequest = {
  request_ms: number;
  request_replayed: true;
  request_route: string;
  request_id?: never;
  request_pending?: never;
};
type UnjoinedRequest = {
  request_route: string;
  request_id?: never;
  request_ms?: never;
  request_pending?: never;
  request_replayed?: never;
};
export type AnsweredRequest = JoinedRequest | ReplayedRequest | UnjoinedRequest;
type PendingRequest = {
  request_pending: true;
  request_route: string;
  request_id?: never;
  request_ms?: never;
  request_replayed?: never;
};
export type MeasuredRequest = AnsweredRequest & { request_attempts?: number };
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
type NamedPressTiming<Measured, OverBound> = PressTiming &
  ((MeasuredTiming & Measured) | (OverBoundTiming & OverBound));
type SendTiming = {
  message_id: string;
  request_attempts: number;
  send_view: string;
  duration_ms?: number;
};

export type ModelAid = "rewrite" | "define" | "bar-card";
type ModelAidTiming = { instructions?: boolean } & (
  | { aid: ModelAid; outcome: "shown"; first_word_ms: number; whole_ms: number }
  | {
      aid: ModelAid;
      outcome: "failed" | "abandoned" | "stopped" | "replaced";
      first_word_ms?: never;
      whole_ms?: never;
    }
);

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

export type TimingMarkContexts = Record<
  WritePressName,
  NamedPressTiming<MeasuredRequest, OverBoundRequest>
> & {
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
type Fields<T> = T extends unknown ? keyof T : never;
export type RawTimingContext = Readonly<
  Partial<Record<Fields<TimingMarkContexts[TimingMarkName]> | "web_build", unknown>>
>;

export interface SocketRoundTrip {
  latest(): number | undefined;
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
