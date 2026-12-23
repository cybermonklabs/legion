import { DISPATCH_TIMING_POST_ROUTES } from "@legion/contracts/dispatch-api-limits";

import { isInboxOpenIdentifier } from "./inbox-open-end";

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
export type ElementTimingSupport = "supported" | "unsupported" | "unknown";
export const INBOX_OPEN_BODY_ATTRIBUTE = "data-inbox-open-body";
/** Stands on a session's byline in an Inbox result while the agent registry has not settled for
 *  that session (`SessionName`), so an open is not complete while a byline in view can still
 *  change what it draws: its name, or its state mark. */
export const INBOX_OPEN_NAMING_ATTRIBUTE = "data-inbox-open-naming";

/** What a missed-paint record names an identifier by: the part after the open's own prefix,
 *  `other-open` for another open's target, whose thread the record does not name, or a page
 *  target's own name. */
export function inboxOpenRecordId(prefix: string, identifier: string): string {
  if (identifier.startsWith(prefix)) return identifier.slice(prefix.length);
  return isInboxOpenIdentifier(identifier) ? "other-open" : identifier;
}

/** The checks an Inbox open's result watch makes of each element entry it is offered, in the
 *  order it makes them; `before_commit` names a paint at or before the press, `other_identifier`
 *  an entry that does not carry the open's prefix, which the end rule never counts,
 *  `before_insertion` a paint from before its element's latest insertion into the page, which
 *  cannot show that element, `not_visible` a paint made out of view, `clipped_earlier` one made
 *  out of view that came before the watch armed, `accepted` a paint the end rule can take, and
 *  `unjudged` an entry received before the watch armed that the watch never judged. */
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
  beforeInsertion: "before_insertion",
  afterNow: "after_now",
  pastBound: "past_bound",
  notVisible: "not_visible",
  clippedEarlier: "clipped_earlier",
  accepted: "accepted",
  unjudged: "unjudged",
} as const;
export type InboxEntryCheck = (typeof INBOX_ENTRY_CHECK)[keyof typeof INBOX_ENTRY_CHECK];
/** The completion checks of an Inbox open's result watch, each one a pass can stop at. A pass
 *  that gets past every hold stops at `target_unpainted` while a demanded element in view has no
 *  valid entry, and at `nothing_in_view` while no demanded element is in view at all. */
export const INBOX_OPEN_INCOMPLETE = {
  pendingMarkdown: "pending_markdown",
  pictureLoading: "picture_loading",
  bodyWithoutTarget: "body_without_target",
  noBody: "no_body",
  laterShown: "later_shown",
  namesPending: "names_pending",
  targetUnpainted: "target_unpainted",
  nothingInView: "nothing_in_view",
} as const;
export type InboxOpenIncomplete =
  (typeof INBOX_OPEN_INCOMPLETE)[keyof typeof INBOX_OPEN_INCOMPLETE];
/** Whether a pass of an Inbox open's watch stopped at each completion check keeps that part of
 *  the result from being shown, rather than only delaying the mark: a body still formatting, a
 *  picture still loading and a stand-in in view show less than the result will; a byline its
 *  registry may still rename, a body with no timed element in view and no body in view show, as
 *  far as the watch can tell, what the result will. A missed paint's `lower_bound.kept_view` is
 *  this for its `hold`. */
export const KEPT_VIEW: Readonly<Record<InboxOpenIncomplete, boolean>> = {
  [INBOX_OPEN_INCOMPLETE.pendingMarkdown]: true,
  [INBOX_OPEN_INCOMPLETE.pictureLoading]: true,
  [INBOX_OPEN_INCOMPLETE.laterShown]: true,
  [INBOX_OPEN_INCOMPLETE.namesPending]: false,
  [INBOX_OPEN_INCOMPLETE.bodyWithoutTarget]: false,
  [INBOX_OPEN_INCOMPLETE.noBody]: false,
  [INBOX_OPEN_INCOMPLETE.targetUnpainted]: false,
  [INBOX_OPEN_INCOMPLETE.nothingInView]: false,
};

export const INBOX_TARGET_CHANGES = ["added", "removed", "tagged", "untagged"] as const;
export type InboxTargetChange = (typeof INBOX_TARGET_CHANGES)[number];
/** Why the watch could not tell a scroll of the reading column, which the page did not write,
 *  from the browser's scroll anchoring: what the column showed moved down its content in the same
 *  frame by another distance than the column scrolled (`mixed_frame`); the box it showed changed
 *  height with its top still, so the browser may have anchored to text inside it
 *  (`text_anchor`); or the watch held nothing the column showed before the scroll, with no
 *  reader's input behind it (`first_scroll`). */
export const INBOX_AMBIGUOUS_SCROLL = {
  mixedFrame: "mixed_frame",
  textAnchor: "text_anchor",
  firstScroll: "first_scroll",
} as const;
export type InboxAmbiguousScrollLimit =
  (typeof INBOX_AMBIGUOUS_SCROLL)[keyof typeof INBOX_AMBIGUOUS_SCROLL];
/** The most items each list of an Inbox open's record keeps: a missed-paint record's, and the
 *  elements an element end credited (`moved_into_view`). */
export const INBOX_OPEN_RECORD_LIMIT = 20;

/** Why an Inbox open's mark ended at a frame estimate where Element Timing is supported, or where
 *  its support is unknown. Times are ms from the press. Each list keeps at most
 *  `INBOX_OPEN_RECORD_LIMIT` items (`unpainted` and `moved_unpainted` in page order, the others in
 *  time order), and its `_more` counts the rest; where a list keeps fewer than it has, it keeps
 *  the first and the latest of the items it ranks first. An `id` is `inboxOpenRecordId`'s. */
export type InboxOpenMissedPaint = {
  /** The commit that armed the watch. */
  commit_ms: number;
  /** The completion check the watch's last pass stopped at, and that pass. */
  incomplete: InboxOpenIncomplete;
  checked_ms: number;
  /** The demanded elements in view that pass found, and those of them with no valid entry. */
  targets: number;
  unpainted: readonly string[];
  unpainted_more?: number;
  /** Those of `unpainted` that Chromium painted out of view and the page's own layout then moved
   *  into view, in a frame that painted no entry of the open (`moved_unpainted`). */
  moved_unpainted?: readonly string[];
  moved_unpainted_more?: number;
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
  /** The reader's latest scroll before completion of a scroller around an element in view that
   *  Chromium had painted out of view: their wheel, touch, scroll key or scrollbar, or any scroll
   *  of the reading column the page did not write (find-in-page, a link to a block, an assistive
   *  tool, another script). Chromium makes no later entry for such an element, so a scroll after
   *  that paint is why the open has no time. Where no scroll came after it, the latest one before
   *  it, which brought nothing into view, carries `before_paint`. */
  reader_scroll?: InboxOpenReaderAct;
  /** The reader's latest resize of the window before completion, where an element in view had
   *  been painted out of view: the page cannot resize the window, and Chromium makes no later
   *  entry for such an element. Where no resize came after that paint, the latest one before it
   *  carries `before_paint`. */
  reader_resize?: InboxOpenReaderAct;
  /** The latest scroll before completion of the reading column around an element in view that
   *  Chromium had painted out of view, which the page did not write and the watch could not tell
   *  from the browser's scroll anchoring, and the limit it hit (`INBOX_AMBIGUOUS_SCROLL`). It is
   *  named in place of `reader_scroll` for that scroll. Where no such scroll came after that
   *  paint, the latest one before it carries `before_paint`. */
  ambiguous_scroll?: InboxOpenReaderAct & { limit: InboxAmbiguousScrollLimit };
  /** The press to the release of the last hold that kept the result from being complete, that
   *  hold, and whether it kept that part of the view from being shown (`kept_view`) rather than
   *  only delaying the mark. */
  lower_bound: { ms: number; hold: InboxOpenIncomplete; kept_view: boolean };
  /** Present where the open ended because it was no longer current (another row pressed, the tab
   *  hidden, a navigation): the reader left it. `holding` says whether a hold still held then:
   *  where one did, the result was not complete when the open was left, and `lower_bound` is the
   *  moment the watch ended the open, at or after the leaving; where none did, the result was
   *  complete but for its native paint. A watch the page stops while the open is still current,
   *  as a selection that moves with no press stops it, names none. */
  left?: { holding: boolean };
  /** The page changes the watch counted after it armed. */
  layout_changes: number;
};

/** When a missed-paint record's act came, ms from the press. `before_paint` marks one made at or
 *  before Chromium painted out of view every element in view it could have brought into view: it
 *  explains no missing paint. An act without it came after such a paint, and is why the open has
 *  no time. */
export type InboxOpenReaderAct = { at_ms: number; before_paint?: true };

/** An element whose end an Inbox open took from the frame that moved it into view, by the end
 *  rule's credit (`inboxOpenEnd`): when it entered the view (`entered_ms`), and the entry painted
 *  in that frame whose presentation the open took, by its id (`paint_id`) and its render time
 *  (`render_ms`). Times are ms from the press; an `id` is `inboxOpenRecordId`'s. */
export type InboxOpenMovedIntoView = {
  id: string;
  entered_ms: number;
  paint_id: string;
  render_ms: number;
};

/** What an Inbox open's result watch adds to its mark: why no native paint ended a frame
 *  estimate, or the elements an element end credited, at most `INBOX_OPEN_RECORD_LIMIT` of them
 *  in page order, with `moved_into_view_more` counting the rest. */
export type InboxOpenWatchRecord =
  | { missed_paint: InboxOpenMissedPaint }
  | { moved_into_view: readonly InboxOpenMovedIntoView[]; moved_into_view_more?: number };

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
    /** On a frame estimate where `element_timing` is `supported` or `unknown`, why the mark ended
     *  at the estimate (`InboxOpenMissedPaint`); never on one where it is `unsupported`. */
    missed_paint?: InboxOpenMissedPaint;
    /** On an element end that took an element's move into view (`InboxOpenWatchRecord`). */
    moved_into_view?: readonly InboxOpenMovedIntoView[];
    moved_into_view_more?: number;
    request_start_ms?: number;
  };
  [TIMING_MARK.firstScreen]: FirstScreenTiming;
  [TIMING_MARK.send]: SendTiming;
  [TIMING_MARK.display]: DisplaySample & RenderTiming;
  [TIMING_MARK.displayMissing]: { count: 1; reason: DisplayMissingReason };
  [TIMING_MARK.firstLoad]: FirstLoadRecord;
  [TIMING_MARK.modelAid]: ModelAidTiming;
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
