import { DISPATCH_TIMING_POST_ROUTES } from "@legion/contracts/dispatch-api-limits";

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

export const RENDER_SOURCE = { element: "element", frameBound: "frame_bound" } as const;
export type RenderSource = (typeof RENDER_SOURCE)[keyof typeof RENDER_SOURCE];
export type ElementTimingSupport = "supported" | "unsupported" | "unknown";
export const INBOX_OPEN_BODY_ATTRIBUTE = "data-inbox-open-body";
/** Stands in the result for the part of it the page draws after its first frames, so an open is
 *  not complete while it is in view. */
export const INBOX_OPEN_LATER_ATTRIBUTE = "data-inbox-open-later";
/** Stands on a session's byline in an Inbox open's result while the agent registry has not
 *  settled for that session (`useInboxOpenByline`), so an open is not complete while a byline in
 *  view can still change what it draws: its name, or its state mark. */
export const INBOX_OPEN_NAMING_ATTRIBUTE = "data-inbox-open-naming";

const INBOX_OPEN_TIMING = "inbox-open:";

export function inboxOpenElementTiming(threadId: string, bodyOrControlId: string): string {
  return `${INBOX_OPEN_TIMING}${threadId}:${bodyOrControlId}`;
}

/** What a missed-paint record names an identifier by: the part after the open's own prefix,
 *  `other-open` for another open's target, whose thread the record does not name, or a page
 *  target's own name. */
export function inboxOpenRecordId(prefix: string, identifier: string): string {
  if (identifier.startsWith(prefix)) return identifier.slice(prefix.length);
  return identifier.startsWith(INBOX_OPEN_TIMING) ? "other-open" : identifier;
}

/** The checks an Inbox open's result watch makes of each element entry it is offered, in the
 *  order it makes them; `before_renewal` names a paint from a frame before the last renewal in
 *  place under its identifier, `accepted` a paint it kept, `clipped_earlier` an entry of an
 *  element whose paint had already come clipped, and `unjudged` an entry received before the
 *  watch armed that the watch never judged. */
export const INBOX_ENTRY_CHECK = {
  notCurrent: "not_current",
  noRenderTime: "no_render_time",
  beforeCommit: "before_commit",
  noElement: "no_element",
  disconnected: "disconnected",
  outsideRoot: "outside_root",
  outsideResult: "outside_result",
  otherIdentifier: "other_identifier",
  identifierChanged: "identifier_changed",
  beforeRenewal: "before_renewal",
  afterNow: "after_now",
  pastBound: "past_bound",
  notVisible: "not_visible",
  clippedEarlier: "clipped_earlier",
  accepted: "accepted",
  unjudged: "unjudged",
} as const;
export type InboxEntryCheck = (typeof INBOX_ENTRY_CHECK)[keyof typeof INBOX_ENTRY_CHECK];
/** The completion checks of an Inbox open's result watch, each one a pass can stop at. */
export const INBOX_OPEN_INCOMPLETE = {
  pendingMarkdown: "pending_markdown",
  pictureLoading: "picture_loading",
  bodyWithoutTarget: "body_without_target",
  noBody: "no_body",
  laterShown: "later_shown",
  namesPending: "names_pending",
  targetUnpainted: "target_unpainted",
} as const;
export type InboxOpenIncomplete =
  (typeof INBOX_OPEN_INCOMPLETE)[keyof typeof INBOX_OPEN_INCOMPLETE];
/** Why a body was renewed: its completion, a readiness change, a visible target whose paint came
 *  clipped, a visible target with no accepted paint of its own from a reported frame painted after
 *  the target's renewal, or a watch's rescan of a shown body without a visible target. */
export const INBOX_RENEWAL_REASONS = [
  "complete",
  "ready",
  "clipped",
  "unreported",
  "rescan",
] as const;
export type InboxRenewalReason = (typeof INBOX_RENEWAL_REASONS)[number];
/** What a renewal did: the target it moved, kept in place or wrapped; no usable holder; a rescan
 *  that found the holder its last decision found; or none, its body off the page or no longer
 *  current. */
export const INBOX_RENEWAL_OUTCOME = {
  moved: "moved",
  retained: "retained",
  wrapped: "wrapped",
  noTarget: "no_target",
  unchanged: "unchanged",
  detached: "detached",
  notCurrent: "not_current",
} as const;
export type InboxRenewalOutcome =
  (typeof INBOX_RENEWAL_OUTCOME)[keyof typeof INBOX_RENEWAL_OUTCOME];
export const INBOX_TARGET_CHANGES = ["added", "removed", "tagged", "untagged"] as const;
export type InboxTargetChange = (typeof INBOX_TARGET_CHANGES)[number];
/** The most items each list of a missed-paint record keeps. */
export const INBOX_OPEN_RECORD_LIMIT = 20;

/** Why an Inbox open's mark ended at a frame estimate where Element Timing is supported. Times
 *  are ms from the press. Each list keeps at most `INBOX_OPEN_RECORD_LIMIT` items (`unpainted` in
 *  page order, the others in time order), and its `_more` counts the rest; where a list keeps
 *  fewer than it has, it keeps the first and the latest of the items it ranks first. An `id` is
 *  `inboxOpenRecordId`'s. */
export type InboxOpenMissedPaint = {
  /** The commit that armed the watch: a paint at or before it is an earlier stage's. */
  commit_ms: number;
  /** The completion check the watch's last pass stopped at, and that pass. */
  incomplete: InboxOpenIncomplete;
  checked_ms: number;
  /** The visible timed targets that pass found, and those of them with no accepted paint. */
  targets: number;
  unpainted: readonly string[];
  unpainted_more?: number;
  /** Each element entry the page received from the press, ranking the open's own rejected
   *  entries first, then its accepted ones; `before_watch` marks one received before the watch
   *  armed. `checks` counts every entry by its check. */
  entries: readonly {
    id: string;
    /** Absent where the entry had no render time (`no_render_time`). */
    render_ms?: number;
    check: InboxEntryCheck;
    before_watch?: true;
  }[];
  entries_more?: number;
  checks: Partial<Record<InboxEntryCheck, number>>;
  /** The open's timed targets the watch saw put in or taken out of the page, or gain or lose
   *  their identifier. */
  changes: readonly { at_ms: number; change: InboxTargetChange; id: string }[];
  changes_more?: number;
  /** Each renewal of a body from the press, ranking the open's own first. */
  renewals: readonly {
    at_ms: number;
    reason: InboxRenewalReason;
    outcome: InboxRenewalOutcome;
    id: string;
  }[];
  renewals_more?: number;
  /** What the watch asked to renew: shown bodies with no visible target, one count per body each
   *  pass; and visible targets whose paint came clipped, or with no accepted paint from a
   *  reported frame painted after their renewal, one count per target each pass. */
  recover: { bodies: number; clipped: number; unreported: number };
  /** The page changes the watch counted after it armed. */
  layout_changes: number;
};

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

export type TimingMarkContexts = Record<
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
  > & {
    element_timing?: ElementTimingSupport;
    estimate_ms?: number;
    /** Only on a frame estimate where `element_timing` is `supported`. */
    missed_paint?: InboxOpenMissedPaint;
    request_start_ms?: number;
  };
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
