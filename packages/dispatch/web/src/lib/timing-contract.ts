import { DISPATCH_TIMING_POST_ROUTES } from "@legion/contracts/dispatch-api-limits";

import {
  // biome-ignore lint/style/noRestrictedImports: The timing report compares a visit pattern; it does not build a link.
  AGENT_LIVE_PATH,
  CREDENTIALS_PATH,
  INBOX_PATH,
  ISSUE_PATH,
} from "../app-route-paths";

export function isInboxRumView(view: unknown): view is typeof INBOX_PATH | typeof CREDENTIALS_PATH {
  return view === INBOX_PATH || view === CREDENTIALS_PATH;
}

export const TIMING_MARK = {
  firstScreen: "dispatch.first-screen",
  inboxOpen: "dispatch.inbox.open",
  askAnswer: "dispatch.issue.answer",
  issueComment: "dispatch.issue.comment",
  liveSend: "dispatch.agent-live.send",
  send: "dispatch.send",
  display: "dispatch.display",
  displayMissing: "dispatch.display-missing",
} as const;

export const TIMING_ACTION = {
  askAnswer: "Issue answer",
  issueComment: "Issue comment",
  liveSend: "Agent live send",
} as const;

export const RUM_MARKS = Object.values(TIMING_MARK);
export type TimingMarkName = (typeof RUM_MARKS)[number];

export const TIMED_WRITE_ROUTES = {
  [TIMING_MARK.liveSend]: { route: DISPATCH_TIMING_POST_ROUTES.live, view: AGENT_LIVE_PATH },
  [TIMING_MARK.askAnswer]: { route: DISPATCH_TIMING_POST_ROUTES.askAnswer, view: ISSUE_PATH },
  [TIMING_MARK.issueComment]: {
    route: DISPATCH_TIMING_POST_ROUTES.issueComments,
    view: ISSUE_PATH,
  },
} as const;
export type WritePressName = keyof typeof TIMED_WRITE_ROUTES;

export function isWritePressName(name: TimingMarkName): name is WritePressName {
  return Object.hasOwn(TIMED_WRITE_ROUTES, name);
}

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

type FirstScreenTiming = RenderTiming & { duration_ms: number; issue_key?: string };
type NamedPressTiming = FirstScreenTiming &
  Partial<PressEventTiming> & {
    request_id: string;
    request_ms: number;
    request_route: string;
    press_to_mark_ms: number;
    press_view?: string;
  };
type SendTiming = {
  message_id: string;
  request_attempts: number;
  send_view: string;
  duration_ms?: number;
};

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

export type TimingMarkContexts = Record<NamedPressName, NamedPressTiming> & {
  [TIMING_MARK.firstScreen]: FirstScreenTiming;
  [TIMING_MARK.send]: SendTiming;
  [TIMING_MARK.display]: DisplaySample & RenderTiming;
  [TIMING_MARK.displayMissing]: { count: 1; reason: DisplayMissingReason };
};
type Fields<T> = T extends unknown ? keyof T : never;
/** RUM input is unknown until the report checks the fields it uses. */
export type RawTimingContext = Readonly<
  Partial<Record<Fields<TimingMarkContexts[TimingMarkName]> | "web_build", unknown>>
>;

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
