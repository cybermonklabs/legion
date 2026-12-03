import {
  DISPLAY_MISSING_REASON,
  displayDurationMs,
  isInboxRumView,
  LIVE_RUM_VIEW,
  NAMED_PRESS_NAMES,
  PRESS_LIMIT_MS,
  RENDER_SOURCE,
  TIMING_MARK,
} from "../../web/src/lib/timing-contract";
import {
  ACCEPT_WINDOW,
  DAY,
  inWindow,
  type JournalEvent,
  type ListenerRow,
  logElapsed,
  type Mark,
  namedPressLogWindow,
  PRESS_CLOCK_SKEW_MS,
  type RequestRow,
  ROUTES,
  stamp,
  TimingError,
  type Turn,
  timestamp,
  type Window,
} from "./expert-path-inputs";

const STEPS = {
  "inbox-first": { title: "Inbox first screen", target: 2500 },
  "inbox-open": { title: "Inbox open row", target: 200 },
  "issue-a-first": { title: "Issue A first screen", target: 2500 },
  "issue-a-answer": { title: "Issue A answer ask", target: 200 },
  "issue-a-comment": { title: "Issue A post comment", target: 200 },
  "issue-b-first": { title: "Issue B first screen", target: 2500 },
  "issue-b-answer": { title: "Issue B answer ask", target: 200 },
  "issue-b-comment": { title: "Issue B post comment", target: 200 },
  "live-first": { title: "Agent live first screen", target: 2500 },
  "live-send": { title: "Agent live Send", target: 200 },
  delivery: { title: "Message delivery", target: 1000 },
  display: { title: "Reply display", target: 1000 },
} as const;

export type Step = keyof typeof STEPS;
type Cohort = "configured" | "all";
const COHORTS: readonly Cohort[] = ["configured", "all"];
const STEP_IDS = Object.keys(STEPS) as Step[];
const LEGACY_STEPS = {
  "inbox-first": STEPS["inbox-first"],
  "inbox-filter": { title: "Inbox Filter", target: 200 },
  "issue-a-first": STEPS["issue-a-first"],
  "issue-a-details": { title: "Issue A Details", target: 200 },
  "issue-b-first": STEPS["issue-b-first"],
  "issue-b-details": { title: "Issue B Details", target: 200 },
  "live-first": STEPS["live-first"],
  "live-help": { title: "Agent live Help", target: 200 },
  delivery: STEPS.delivery,
  display: STEPS.display,
} as const;
const LEGACY_STEP_IDS = Object.keys(LEGACY_STEPS) as (keyof typeof LEGACY_STEPS)[];
const LEGACY_V3_STEPS = {
  "inbox-first": STEPS["inbox-first"],
  "inbox-open": STEPS["inbox-open"],
  "issue-a-first": STEPS["issue-a-first"],
  "issue-answer": { title: "Issue answer ask", target: 200 },
  "issue-b-first": STEPS["issue-b-first"],
  "issue-comment": { title: "Issue post comment", target: 200 },
  "live-first": STEPS["live-first"],
  "live-send": STEPS["live-send"],
  delivery: STEPS.delivery,
  display: STEPS.display,
} as const;
const LEGACY_V3_STEP_IDS = Object.keys(LEGACY_V3_STEPS) as (keyof typeof LEGACY_V3_STEPS)[];
const ALL_STEPS = { ...STEPS, ...LEGACY_STEPS, ...LEGACY_V3_STEPS };
const ASK_ANSWER_PARTS = { [ROUTES.askAnswer]: `Server POST ${ROUTES.askAnswer}` } as const;
const ISSUE_COMMENT_PARTS = {
  [ROUTES.issueComments]: `Server POST ${ROUTES.issueComments}`,
} as const;
const PRESS_SERVER_PARTS = {
  "inbox-open": {
    [ROUTES.ask]: `Server GET ${ROUTES.ask}`,
    [ROUTES.issueComments]: `Server GET ${ROUTES.issueComments}`,
    [ROUTES.issueMessages]: `Server GET ${ROUTES.issueMessages}`,
    [ROUTES.artifactComments]: `Server GET ${ROUTES.artifactComments}`,
    [ROUTES.live]: `Server GET ${ROUTES.live}`,
  },
  "issue-a-answer": ASK_ANSWER_PARTS,
  "issue-a-comment": ISSUE_COMMENT_PARTS,
  "issue-b-answer": ASK_ANSWER_PARTS,
  "issue-b-comment": ISSUE_COMMENT_PARTS,
  "live-send": { [ROUTES.live]: `Server POST ${ROUTES.live}` },
} as const satisfies Partial<Record<Step, Readonly<Record<string, string>>>>;
type PressStep = keyof typeof PRESS_SERVER_PARTS;
const PRESS_STEPS = Object.keys(PRESS_SERVER_PARTS) as PressStep[];
const PRESS_TIMING_FIELDS = {
  "Draw bound width": "renderBound",
  "Event Timing duration": "eventDuration",
  "Event Timing input delay": "inputDelay",
  "Event Timing processing": "processing",
  "Event Timing presentation": "presentation",
} as const;
const PRESS_TIMING_PARTS = Object.entries(PRESS_TIMING_FIELDS);
const LEGACY_V3_PRESS_SERVER_PARTS = {
  "inbox-open": PRESS_SERVER_PARTS["inbox-open"],
  "issue-answer": ASK_ANSWER_PARTS,
  "issue-comment": ISSUE_COMMENT_PARTS,
  "live-send": PRESS_SERVER_PARTS["live-send"],
} as const;
const HISTORICAL_ANSWER_ATTRIBUTION =
  "The issue comes from the ask ID in the request path and the selected issue's current ask list, not the view or press";
const HISTORICAL_COMMENT_ATTRIBUTION = "The log identifies the issue, not the view or press";
const HISTORICAL_PRESS_ENDPOINT = {
  "inbox-open": "These routes also serve other views and refreshes",
  "issue-a-answer": HISTORICAL_ANSWER_ATTRIBUTION,
  "issue-a-comment": HISTORICAL_COMMENT_ATTRIBUTION,
  "issue-b-answer": HISTORICAL_ANSWER_ATTRIBUTION,
  "issue-b-comment": HISTORICAL_COMMENT_ATTRIBUTION,
  "live-send":
    "The log cannot attribute the request to the live view or determine its visible result",
} as const;
const MINIMUM = 20;
export const HISTORICAL_MODE =
  "Historical mode. No Datadog read. Browser parts not present in these sources are marked as unmeasured.";
const PRIMARY = "Whole step";
const BUILD_UNKNOWN = "Unattributed";
const CLOCK_UNKNOWN = "No asset in this source";
const REQUEST_PARTS = {
  inbox: ["inbox-first", "Server GET /api/v1/inbox"],
  replies: ["inbox-first", "Server GET /api/v1/me/replies"],
  issueA: ["issue-a-first", "Server GET issue A"],
  issueB: ["issue-b-first", "Server GET issue B"],
  live: ["live-first", "Server GET session messages"],
} as const;
const DATABASE_PART = "Database creation to attempt 1 accept";
const TURN_PART = "Accept to transcript user turn";
const DELIVERY_LOG_PARTS = {
  total: [
    "Send request entry to accept request entry",
    "Dispatch request log: accept entry minus Send entry",
  ],
  store: ["Send request entry to stream store", "Dispatch request log and Envoy stream stamp"],
  receipt: [
    "Stream store to estimated plugin receipt",
    "Accept request entry minus the plugin duration and stream store time. Includes accept transport and unknown clock skew",
  ],
  accept: ["Plugin receipt to client accept", "Dispatch accept log: plugin monotonic clock"],
  listener: [
    "Stream store to listener Send completion",
    "Envoy stream stamp and exact accepted listener Send. This interval can overlap the other intervals",
  ],
} as const;
const DELIVERY_SPLIT_PARTS = new Set<string>(
  Object.values(DELIVERY_LOG_PARTS).map(([part]) => part)
);

export interface Evidence {
  id: string;
  url?: () => string;
}

interface EvidenceSources {
  request: (row: RequestRow) => Evidence;
  listener: (row: ListenerRow) => Evidence;
  journal: (event: JournalEvent) => Evidence;
  rum: (mark: Mark) => Evidence;
  transcript: (turn: Turn) => Evidence;
}

export interface Transcript {
  turns: readonly Turn[];
  stale: ReadonlySet<string>;
  unknown: ReadonlySet<string>;
  warnedStale?: ReadonlySet<string>;
  loadedAt?: ReadonlyMap<string, number>;
  unknownWarning: boolean;
}

interface Inputs {
  window: Window;
  requestWindow?: Window;
  login: string;
  issues: readonly [string, string];
  build?: string | undefined;
  requests: readonly RequestRow[];
  askIssues?: ReadonlyMap<string, string> | undefined;
  listeners: readonly ListenerRow[];
  events: readonly JournalEvent[];
  // Censor only when the reader observes the journal past the end of the acceptance window.
  journalObservedThrough?: number | undefined;
  transcript?: Transcript | undefined;
  marks: readonly Mark[];
  sources: EvidenceSources;
  reviewed?: readonly ReviewedCause[];
}

export interface ReviewedCause {
  row: string;
  sample: string;
  cause: string;
  evidence: string;
}

type Send = Extract<JournalEvent, { kind: "send" }>;
type Receipt = Extract<JournalEvent, { kind: "receipt" }>;
type Accept = Extract<JournalEvent, { kind: "accept" }>;
interface Thread {
  sends: Send[];
  receipts: Receipt[];
  accepts: Accept[];
}

function append<K, V>(map: Map<K, V[]>, key: K, value: V): void {
  const previous = map.get(key);
  if (previous === undefined) map.set(key, [value]);
  else previous.push(value);
}

interface RequestDelivery {
  send: RequestRow;
  accept: RequestRow;
  at: number;
}

// Keyed replies carry no Send telemetry. Two distinct original candidates are still ambiguous.
// The accept's message_id, not the 200 or the ID in the URL, proves a new commit.
export function matchDeliveryRequests(
  requests: readonly RequestRow[],
  window: Window,
  build: string | undefined
): RequestDelivery[] {
  const sends = new Map<string, RequestRow[]>();
  const accepts = new Map<string, RequestRow[]>();
  for (const row of requests) {
    if (!row.message || !row.session) continue;
    const key = `${row.message}/${row.session}`;
    if (row.kind === "send") append(sends, key, row);
    else if (row.committed) append(accepts, key, row);
  }
  const pairs: RequestDelivery[] = [];
  for (const [key, list] of sends) {
    const send = list[0];
    const answers = accepts.get(key);
    const accept = answers?.[0];
    if (
      list.length !== 1 ||
      !send ||
      answers?.length !== 1 ||
      !accept ||
      (build !== undefined && send.build !== build) ||
      (send.build !== undefined && accept.build !== undefined && send.build !== accept.build)
    )
      continue;
    const at = send.at - send.elapsed;
    if (inWindow(at, window)) pairs.push({ send, accept, at });
  }
  return pairs;
}

// Use the first row strictly after the accept in that session, unless another accept could
// share it. Include accepts outside the Send cohort. This estimates timing, not message identity.
function matchTurns(accepts: readonly Accept[], transcript?: Transcript) {
  const result = new Map<number, Turn | "unmatched" | "ambiguous" | "stale" | "unknown">();
  if (transcript === undefined) return result;
  const bySession = new Map<string, Turn[]>();
  for (const row of transcript.turns) append(bySession, row.session, row);
  for (const list of bySession.values()) list.sort((a, b) => a.at - b.at || a.seq - b.seq);
  const acceptTimes = new Map<string, Set<number>>();
  for (const { session, at } of accepts) {
    const times = acceptTimes.get(session);
    if (times === undefined) acceptTimes.set(session, new Set([at]));
    else times.add(at);
  }
  const competing = new Map<Turn, Accept[]>();
  for (const accept of accepts) {
    const turns = bySession.get(accept.session);
    // Find the first row strictly after the accept. A same-millisecond turn cannot prove order.
    let low = 0;
    let high = turns?.length ?? 0;
    while (low < high) {
      const mid = Math.floor((low + high) / 2);
      if ((turns?.[mid]?.at ?? Infinity) <= accept.at) low = mid + 1;
      else high = mid;
    }
    const next = turns?.[low];
    const load = next === undefined ? undefined : transcript.loadedAt?.get(next.host);
    if (
      next !== undefined &&
      (load === undefined ? transcript.stale.has(next.host) : load < next.at)
    ) {
      result.set(accept.id, "stale");
    } else if (transcript.unknownWarning || (next && transcript.unknown.has(next.host))) {
      result.set(accept.id, "unknown");
    } else if (
      turns?.[low - 1]?.at === accept.at ||
      (next && (turns?.[low + 1]?.at === next.at || acceptTimes.get(accept.session)?.has(next.at)))
    ) {
      result.set(accept.id, "ambiguous");
    } else if (next !== undefined) {
      append(competing, next, accept);
    } else {
      const known = turns?.[0]?.host;
      result.set(
        accept.id,
        known === undefined || transcript.unknown.has(known)
          ? "unknown"
          : transcript.stale.has(known)
            ? "stale"
            : "unmatched"
      );
    }
  }
  for (const [row, owners] of competing) {
    for (const accept of owners) result.set(accept.id, owners.length === 1 ? row : "ambiguous");
  }
  return result;
}

export function deliveryMatches(
  events: readonly JournalEvent[],
  observedThrough?: number,
  transcript?: Transcript
) {
  const threads = new Map<string, Thread>();
  const accepts: Accept[] = [];
  for (const event of events) {
    let thread = threads.get(event.message);
    if (thread === undefined) {
      thread = { sends: [], receipts: [], accepts: [] };
      threads.set(event.message, thread);
    }
    if (event.kind === "send") thread.sends.push(event);
    else if (event.kind === "receipt") thread.receipts.push(event);
    else {
      accepts.push(event);
      thread.accepts.push(event);
    }
  }
  const turns = matchTurns(accepts, transcript);
  return [...threads.values()].flatMap((thread) => {
    const send = thread.sends[0];
    if (send === undefined || thread.sends.length !== 1) return [];
    const uniqueAccepts = thread.accepts.filter(
      (row) => row.session === send.session && row.at >= send.at
    );
    const accept =
      uniqueAccepts.length === 1 && uniqueAccepts[0]?.attempt === 1 ? uniqueAccepts[0] : undefined;
    const firstReceipts = thread.receipts.filter(
      (row) =>
        row.session === send.session &&
        row.at >= send.at &&
        row.at <= send.at + ACCEPT_WINDOW &&
        row.attempt === 1
    );
    const receipt = firstReceipts.length === 1 ? firstReceipts[0] : undefined;
    const eligible = accept !== undefined || receipt?.mode === "aside" || receipt?.mode === "steer";
    const matched =
      accept !== undefined && accept.at - send.at <= ACCEPT_WINDOW && receipt?.mode !== "btw";
    const late =
      uniqueAccepts.some((row) => row.attempt > 1 || row.at > send.at + ACCEPT_WINDOW) ||
      thread.receipts.some(
        (row) => row.session === send.session && row.attempt > 1 && row.at >= send.at
      );
    const mature = observedThrough !== undefined && send.at + ACCEPT_WINDOW < observedThrough;
    const status = matched
      ? "accepted"
      : uniqueAccepts.length > 1 || (accept && receipt?.mode === "btw")
        ? "conflicting"
        : eligible
          ? mature
            ? "censored"
            : "not observed for 60 s"
          : receipt?.mode === "btw"
            ? "btw"
            : "unknown attempt 1 mode";
    return [
      {
        send,
        accept: matched ? accept : undefined,
        receipt,
        status,
        late,
        turn: matched && accept ? turns.get(accept.id) : undefined,
      },
    ];
  });
}

export function displayMilliseconds(mark: Mark): number | undefined {
  return displayDurationMs(mark.published, mark.relayed, mark.roundTrip, mark.arrivalToDraw);
}

interface Sample {
  at: number;
  login: string;
  ms: number;
  request?: RequestRow;
  evidence: Evidence[];
}

type Collect = (
  step: Step,
  part: string,
  build: string,
  source: string,
  sample?: Sample,
  window?: Window
) => void;

interface Series {
  step: Step;
  part: string;
  build: string;
  samples: Sample[];
  window: Window;
  source: string;
}

export interface ReportRow {
  step: Step;
  part: string;
  cohort: Cohort;
  build: string;
  window: Window;
  count: number;
  median?: number | undefined;
  p90?: number | undefined;
  max?: number | undefined;
  source: string;
  cause?: string | undefined;
}

type RecordRow = Omit<ReportRow, "step"> & { step: keyof typeof ALL_STEPS };

interface Summary {
  rows: ReportRow[];
  notes: string[];
}

function browserStep(mark: Mark, [a, b]: Inputs["issues"]): Step | undefined {
  switch (mark.name) {
    case TIMING_MARK.firstScreen:
      if (isInboxRumView(mark.view)) return "inbox-first";
      if (mark.view === LIVE_RUM_VIEW) return "live-first";
      if (mark.issue === a) return "issue-a-first";
      if (mark.issue === b) return "issue-b-first";
      break;
    case TIMING_MARK.display:
      if (mark.view === LIVE_RUM_VIEW) return "display";
  }
}

function requestReadPart(row: RequestRow, [a, b]: Inputs["issues"]) {
  if (row.kind !== "read") return;
  switch (row.route) {
    case ROUTES.inbox:
      return REQUEST_PARTS.inbox;
    case ROUTES.replies:
      return REQUEST_PARTS.replies;
    case ROUTES.issue: {
      if (row.issue === a) return REQUEST_PARTS.issueA;
      if (row.issue === b) return REQUEST_PARTS.issueB;
      return;
    }
    case ROUTES.live:
      return REQUEST_PARTS.live;
  }
}

function issuePressStep(
  action: "answer" | "comment",
  issue: string | undefined,
  [a, b]: Inputs["issues"]
): PressStep | undefined {
  if (issue === a) return `issue-a-${action}`;
  if (issue === b) return `issue-b-${action}`;
}

function pressStep(mark: Mark, issues: Inputs["issues"]): PressStep | undefined {
  switch (mark.name) {
    case TIMING_MARK.inboxOpen:
      return "inbox-open";
    case TIMING_MARK.askAnswer:
      return issuePressStep("answer", mark.issue, issues);
    case TIMING_MARK.issueComment:
      return issuePressStep("comment", mark.issue, issues);
    case TIMING_MARK.liveSend:
      return "live-send";
  }
}

function pressServerPart(step: PressStep, route: string): string | undefined {
  const parts: Readonly<Record<string, string>> = PRESS_SERVER_PARTS[step];
  return Object.hasOwn(parts, route) ? parts[route] : undefined;
}

function historicalPressStep(
  row: RequestRow,
  issues: Inputs["issues"],
  askIssues: Inputs["askIssues"]
): PressStep | undefined {
  if (row.kind === "read") return "inbox-open";
  if (row.askId !== undefined) return issuePressStep("answer", askIssues?.get(row.askId), issues);
  if (row.route === ROUTES.issueComments && row.kind === "write")
    return issuePressStep("comment", row.issue, issues);
  if (row.route === ROUTES.live && row.kind === "send") return "live-send";
}

function handlerFitsPress(markAt: number, span: number, drawMs: number, row: RequestRow): boolean {
  const pressAt = markAt - span;
  const handlerStart = row.at - row.elapsed;
  // The live result can beat the HTTP answer, but not the start of the write that saved it.
  return (
    handlerStart >= pressAt - PRESS_CLOCK_SKEW_MS &&
    handlerStart <= pressAt + drawMs + PRESS_CLOCK_SKEW_MS &&
    row.at <= markAt + PRESS_CLOCK_SKEW_MS
  );
}

function collectNamedPresses(
  input: Inputs,
  marks: readonly Mark[],
  collect: Collect,
  notes: string[]
): void {
  const { build, issues, window } = input;
  if (build === undefined) return;
  const requestWindow = namedPressLogWindow(window);
  const byRequest = new Map<string, RequestRow | null>();
  for (const row of input.requests) {
    if (row.requestId !== undefined && inWindow(row.at, requestWindow)) {
      byRequest.set(row.requestId, byRequest.has(row.requestId) ? null : row);
    }
  }
  const markIds = new Map<string, number>();
  for (const mark of marks) {
    if (NAMED_PRESS_NAMES.some((name) => name === mark.name) && mark.requestId !== undefined) {
      markIds.set(mark.requestId, (markIds.get(mark.requestId) ?? 0) + 1);
    }
  }
  type Counts = { observed: number; bounded: number; excluded: number };
  const coverage = {
    configured: new Map<PressStep, Counts>(),
    all: new Map<PressStep, Counts>(),
  };
  let unassigned = 0;
  let unassignedConfigured = 0;
  for (const mark of marks) {
    const step = pressStep(mark, issues);
    if (step === undefined) {
      if (mark.name === TIMING_MARK.askAnswer || mark.name === TIMING_MARK.issueComment) {
        ++unassigned;
        if (mark.login === input.login) ++unassignedConfigured;
      }
      continue;
    }
    const { requestId, requestRoute, requestMs, elapsed, render, renderBound } = mark;
    const span = mark.pressToMark === undefined ? elapsed : mark.pressToMark;
    const row = requestId === undefined ? undefined : byRequest.get(requestId);
    const part = requestRoute === undefined ? undefined : pressServerPart(step, requestRoute);
    const issueMatches = mark.name !== TIMING_MARK.issueComment || row?.issue === mark.issue;
    const joined =
      row !== undefined &&
      row !== null &&
      part !== undefined &&
      requestId !== undefined &&
      markIds.get(requestId) === 1 &&
      row.route === requestRoute &&
      row.method === (step === "inbox-open" ? "GET" : "POST") &&
      row.caller === mark.login &&
      row.build === build &&
      issueMatches &&
      elapsed !== undefined &&
      elapsed > 0 &&
      typeof span === "number" &&
      elapsed <= span &&
      span < PRESS_LIMIT_MS &&
      requestMs !== undefined &&
      requestMs > 0 &&
      requestMs <= span &&
      row.elapsed <= requestMs &&
      handlerFitsPress(mark.at, span, elapsed, row) &&
      (render === RENDER_SOURCE.element ||
        (render === RENDER_SOURCE.frameBound &&
          (renderBound === undefined || renderBound <= elapsed)));
    const bucket = !joined ? "excluded" : render === RENDER_SOURCE.element ? "observed" : "bounded";
    for (const cohort of COHORTS) {
      if (cohort === "configured" && mark.login !== input.login) continue;
      let counts = coverage[cohort].get(step);
      if (counts === undefined) {
        counts = { observed: 0, bounded: 0, excluded: 0 };
        coverage[cohort].set(step, counts);
      }
      ++counts[bucket];
    }
    if (!joined) continue;
    const sample = {
      at: mark.at,
      login: mark.login,
      ms: elapsed,
      evidence: [input.sources.rum(mark), input.sources.request(row)],
    };
    collect(
      step,
      render === RENDER_SOURCE.element ? PRIMARY : "Draw upper bound",
      build,
      `RUM ${mark.name}: press to visible result, joined to its exact request log line`,
      sample
    );
    collect(step, part, build, "Request log: handler elapsed milliseconds for the joined press", {
      ...sample,
      ms: row.elapsed,
      request: row,
    });
    collect(step, "Browser request", build, "RUM: request start through response body", {
      ...sample,
      ms: requestMs,
    });
    for (const [label, field] of PRESS_TIMING_PARTS) {
      const timing = mark[field];
      if (timing !== undefined) {
        collect(step, label, build, `RUM ${mark.name}: ${label}`, { ...sample, ms: timing });
      }
    }
  }
  for (const cohort of COHORTS) {
    for (const step of PRESS_STEPS) {
      const { observed, bounded, excluded } = coverage[cohort].get(step) ?? {
        observed: 0,
        bounded: 0,
        excluded: 0,
      };
      notes.push(
        `${cohortLabel(cohort)} ${STEPS[step].title}, full selected window: ${observed + bounded + excluded} named marks, ${observed} joined with an observed draw, ${bounded} joined with a draw upper bound, ${excluded} excluded. Missing, mismatched or duplicate evidence gives no named timing.`
      );
    }
    notes.push(
      `${cohortLabel(cohort)} issue press marks without a selected issue: ${cohort === "configured" ? unassignedConfigured : unassigned}. No issue page receives these marks.`
    );
  }
}

function missingStep(step: Step, withRum: boolean): string {
  if (step === "delivery")
    return withRum
      ? "No Send-to-turn session-and-time estimate with matching browser, request and event IDs"
      : "No historical Send press or verified browser-to-request ID link. See the database and transcript parts";
  if (step === "display")
    return withRum
      ? "No valid publish, relay, round-trip and element draw in a RUM action"
      : `No historical publish, relay or draw stamp. The ${TIMING_MARK.display} RUM action adds these parts`;
  if (step.endsWith("first"))
    return withRum
      ? `No exact element draw in a ${TIMING_MARK.firstScreen} action`
      : `No historical navigation-to-draw mark. The ${TIMING_MARK.firstScreen} RUM action adds it`;
  return withRum
    ? "No exact request join with an observed draw in the named RUM actions"
    : "No historical browser clock for the press, request or visible result. Named RUM actions add these measurements";
}

function summaryRow(
  series: Series,
  cohort: Cohort,
  input: Inputs
): { row: ReportRow; p90Sample?: Sample } {
  const samples = series.samples.filter(
    (sample) =>
      inWindow(sample.at, series.window) && (cohort === "all" || sample.login === input.login)
  );
  const { from, to } = series.window;
  let end = to;
  if (input.build !== undefined) {
    for (let day = from + DAY; day < to; day += DAY) {
      if (samples.filter((sample) => sample.at < day).length >= MINIMUM) {
        end = day;
        break;
      }
    }
  }
  const sorted = samples
    .filter((sample) => sample.at < end)
    .sort(
      (a, b) =>
        a.ms - b.ms ||
        a.at - b.at ||
        (a.evidence[0]?.id ?? "").localeCompare(b.evidence[0]?.id ?? "")
    );
  const count = sorted.length;
  const row = {
    step: series.step,
    part: series.part,
    cohort,
    build: series.build,
    window: { from, to: end },
    count,
    source: series.source,
  };
  if (sorted[0]?.request !== undefined) {
    const database = sorted.filter((sample) => sample.request?.db !== undefined).length;
    const pool = sorted.filter((sample) => sample.request?.dbWait !== undefined).length;
    row.source += ` · Database time present in ${database} of ${count}. Pool wait present in ${pool} of ${count}.`;
  }
  if (count < MINIMUM) return { row };
  const lo = sorted[Math.floor((count - 1) / 2)];
  const hi = sorted[Math.floor(count / 2)];
  const max = sorted[count - 1];
  const ranked = sorted[Math.ceil(0.9 * count) - 1];
  if (lo === undefined || hi === undefined || max === undefined || ranked === undefined) {
    throw new TimingError("Cannot rank timing samples.");
  }
  return {
    row: { ...row, median: lo.ms + (hi.ms - lo.ms) / 2, p90: ranked.ms, max: max.ms },
    p90Sample: ranked,
  };
}

function rowKey(row: Pick<RecordRow, "step" | "part" | "cohort" | "build">): string {
  return `${row.step} / ${row.part} / ${row.cohort} / ${row.build}`;
}

function collectDeliveryLogs(
  input: Inputs,
  pairs: readonly RequestDelivery[],
  collect: (part: string, build: string, source: string, sample?: Sample) => void,
  notes: string[]
): void {
  const byEnvelope = new Map<string, ListenerRow[]>();
  for (const row of input.listeners) append(byEnvelope, row.envelope, row);
  const emptyCoverage = () => ({
    pairs: 0,
    missingTiming: 0,
    malformedTiming: 0,
    badOrder: 0,
    noEnvelope: 0,
    missingListener: 0,
    unmatchedListener: 0,
    ambiguousListener: 0,
  });
  const coverage = { configured: emptyCoverage(), all: emptyCoverage() };
  const builds = new Set(pairs.map(({ send }) => send.build ?? BUILD_UNKNOWN));
  if (pairs.length === 0) builds.add(input.build ?? BUILD_UNKNOWN);
  for (const build of builds) {
    for (const [part, source] of Object.values(DELIVERY_LOG_PARTS)) {
      collect(part, build, `${source}. No usable timing in the selected logs.`);
    }
  }
  for (const { send, accept, at } of pairs) {
    const build = send.build ?? BUILD_UNKNOWN;
    const counts =
      send.caller === input.login ? [coverage.all, coverage.configured] : [coverage.all];
    const { acceptTiming } = accept;
    const sendToAccept =
      logElapsed(accept.handlerTime, send.handlerTime) + send.elapsed - accept.elapsed;
    const candidates = send.envelope === undefined ? undefined : byEnvelope.get(send.envelope);
    let listener: ListenerRow | undefined;
    let ambiguous = false;
    if (candidates !== undefined) {
      for (const candidate of candidates) {
        if (candidate.session !== send.session) continue;
        if (listener !== undefined) {
          ambiguous = true;
          listener = undefined;
          break;
        }
        listener = candidate;
      }
    }
    for (const count of counts) {
      ++count.pairs;
      if (acceptTiming === "missing") ++count.missingTiming;
      if (acceptTiming === "malformed") ++count.malformedTiming;
      if (send.envelope === undefined) ++count.noEnvelope;
      else if (candidates === undefined) ++count.missingListener;
      else if (ambiguous) ++count.ambiguousListener;
      else if (listener === undefined) ++count.unmatchedListener;
    }

    let badOrder = sendToAccept < 0;
    if (!badOrder) {
      const evidence = [input.sources.request(send), input.sources.request(accept)];
      const sample = { at, login: send.caller, evidence };
      const add = ([part, source]: readonly [string, string], ms: number, ref?: ListenerRow) =>
        collect(part, build, source, {
          ...sample,
          ms,
          evidence: ref === undefined ? evidence : [...evidence, input.sources.listener(ref)],
        });
      add(DELIVERY_LOG_PARTS.total, sendToAccept);
      if (typeof acceptTiming === "object") {
        const { storedAt, receiptToAccept } = acceptTiming;
        const storeFromExit = logElapsed(storedAt, send.handlerTime);
        const sendToStore = storeFromExit + send.elapsed;
        const storeWithinSend = sendToStore >= 0 && storeFromExit <= 0;
        const storeToAccept = logElapsed(accept.handlerTime, storedAt) - accept.elapsed;
        const storeToReceipt = storeToAccept - receiptToAccept;
        if (!storeWithinSend || storeToReceipt < 0) badOrder = true;
        else {
          add(DELIVERY_LOG_PARTS.store, sendToStore);
          add(DELIVERY_LOG_PARTS.receipt, storeToReceipt);
          add(DELIVERY_LOG_PARTS.accept, receiptToAccept);
        }
        if (listener !== undefined && storeWithinSend && storeToAccept >= 0) {
          const storeToListener = logElapsed(listener.completedAt, storedAt);
          if (storeToListener < 0) badOrder = true;
          else add(DELIVERY_LOG_PARTS.listener, storeToListener, listener);
        }
      }
    }
    if (badOrder) for (const count of counts) ++count.badOrder;
  }
  for (const cohort of COHORTS) {
    const count = coverage[cohort];
    notes.push(
      `${cohortLabel(cohort)} delivery logs: ${count.pairs} matched Send and committed accept pairs. Accept timing absent (both fields): ${count.missingTiming}. Malformed or partial accept timing: ${count.malformedTiming}. Inconsistent timing order: ${count.badOrder}. Missing Send envelope ID: ${count.noEnvelope}. Listener evidence missing for the exact envelope: ${count.missingListener}. Listener target session unmatched: ${count.unmatchedListener}. Ambiguous listener evidence: ${count.ambiguousListener}. Counts can overlap.`
    );
  }
}

export function makeReport(
  input: Inputs,
  requestDeliveries = matchDeliveryRequests(
    input.requests,
    input.requestWindow ?? input.window,
    input.build
  )
): Summary {
  const series = new Map<string, Series>();
  const collect: Collect = (step, part, build, source, sample, window = input.window) => {
    const key = `${step}\n${part}\n${build}`;
    let group = series.get(key);
    if (!group) {
      group = { step, part, build, source, samples: [], window };
      series.set(key, group);
    } else if (sample && group.samples.length === 0) group.source = source;
    if (sample) group.samples.push(sample);
  };
  const primaryBuild = input.build ?? CLOCK_UNKNOWN;
  for (const step of STEP_IDS)
    collect(step, PRIMARY, primaryBuild, missingStep(step, input.build !== undefined));
  const requestWindow = input.requestWindow ?? input.window;
  const sendRequests = new Map<string, RequestRow[]>();
  const acceptRequests = new Map<string, RequestRow[]>();
  let unjoinedAnswers = 0;
  let unjoinedConfiguredAnswers = 0;
  for (const row of input.requests) {
    if (row.kind === "send" && row.message) append(sendRequests, row.message, row);
    if (row.kind === "accept" && row.message) append(acceptRequests, row.message, row);
    if (
      !inWindow(row.at, requestWindow) ||
      (input.build !== undefined && row.build !== input.build)
    )
      continue;
    const part = requestReadPart(row, input.issues);
    const press =
      input.build === undefined
        ? historicalPressStep(row, input.issues, input.askIssues)
        : undefined;
    if (input.build === undefined && row.askId !== undefined && press === undefined) {
      ++unjoinedAnswers;
      if (row.caller === input.login) ++unjoinedConfiguredAnswers;
    }
    const serverPart = press === undefined ? undefined : pressServerPart(press, row.route);
    if (part === undefined && serverPart === undefined) continue;
    const build = row.build ?? BUILD_UNKNOWN;
    const sample = {
      at: row.at,
      login: row.caller,
      ms: row.elapsed,
      request: row,
      evidence: [input.sources.request(row)],
    };
    if (part) {
      collect(
        part[0],
        part[1],
        build,
        "Request log: handler elapsed milliseconds",
        sample,
        requestWindow
      );
    }
    if (press !== undefined && serverPart !== undefined) {
      collect(
        press,
        serverPart,
        build,
        `Request log: handler elapsed milliseconds, not a press join. ${HISTORICAL_PRESS_ENDPOINT[press]}.`,
        sample,
        requestWindow
      );
    }
  }
  // Keep each historical endpoint visible when it has no rows too.
  for (const [step, part] of Object.values(REQUEST_PARTS)) {
    if (![...series.values()].some((row) => row.step === step && row.part === part)) {
      collect(
        step,
        part,
        input.build ?? BUILD_UNKNOWN,
        "Request log: no matching successful people’s requests",
        undefined,
        requestWindow
      );
    }
  }
  const notes: string[] = [];
  if (input.build === undefined) {
    const attributionLimit =
      input.askIssues === undefined
        ? "No issue ask lists were read; no answer request can be attributed to either issue."
        : "An ask outside the two lists, including a missing or deleted ask, cannot be assigned to either issue. The lists cannot prove which view or press sent a request.";
    for (const cohort of COHORTS) {
      notes.push(
        `${cohortLabel(cohort)} historical ask answers without a join to either selected issue: ${cohort === "configured" ? unjoinedConfiguredAnswers : unjoinedAnswers}. ${attributionLimit}`
      );
    }
  }
  collectDeliveryLogs(
    input,
    requestDeliveries,
    (part, build, source, sample) =>
      collect("delivery", part, build, source, sample, requestWindow),
    notes
  );
  const matches = deliveryMatches(input.events, input.journalObservedThrough, input.transcript);
  const deliveries = new Map<string, (typeof matches)[number]>();
  collect(
    "delivery",
    DATABASE_PART,
    CLOCK_UNKNOWN,
    "Dispatch event log: no matched events in selected input"
  );
  collect(
    "delivery",
    TURN_PART,
    CLOCK_UNKNOWN,
    "Transcript metadata and event log: no user turns for a session-and-time estimate"
  );
  for (const match of matches) {
    const { send, accept, turn } = match;
    deliveries.set(send.message, match);
    if (!accept || !inWindow(send.at, input.window)) continue;
    const evidence = [input.sources.journal(send), input.sources.journal(accept)];
    collect(
      "delivery",
      DATABASE_PART,
      CLOCK_UNKNOWN,
      "Dispatch event log: two timestamps on its database clock",
      {
        at: send.at,
        login: send.login,
        ms: accept.at - send.at,
        evidence,
      }
    );
    if (typeof turn === "object") {
      collect(
        "delivery",
        TURN_PART,
        CLOCK_UNKNOWN,
        "Transcript metadata and event log: session-and-time estimate of elapsed time across clocks",
        {
          at: send.at,
          login: send.login,
          ms: turn.at - accept.at,
          evidence: [...evidence, input.sources.transcript(turn)],
        }
      );
    }
  }
  const observed = matches.filter(({ send }) => inWindow(send.at, input.window));
  for (const cohort of COHORTS) {
    const scoped = observed.filter(({ send }) => cohort === "all" || send.login === input.login);
    const count = (predicate: (match: (typeof matches)[number]) => boolean) =>
      scoped.filter(predicate).length;
    notes.push(
      `${cohortLabel(cohort)} journal: ${scoped.length} person-direct sends. Accepted: ${count((m) => m.status === "accepted")}. At least 60 s without a first-attempt user-turn acceptance in the observed journal: ${count((m) => m.status === "censored")}. Not observed for 60 s: ${count((m) => m.status === "not observed for 60 s")}. Unknown attempt 1 mode: ${count((m) => m.status === "unknown attempt 1 mode")}. BTW: ${count((m) => m.status === "btw")}. Conflicting receipts or accepts: ${count((m) => m.status === "conflicting")}. Later attempts or late accepts (may overlap): ${count((m) => m.late)}.`
    );
    notes.push(
      `${cohortLabel(cohort)} transcript: matched ${count((m) => typeof m.turn === "object")}, ambiguous ${count((m) => m.turn === "ambiguous")}, unmatched ${count((m) => m.turn === "unmatched")}, stale ${count((m) => m.turn === "stale")}, coverage unknown ${count((m) => m.accept !== undefined && (m.turn === "unknown" || m.turn === undefined))}. Normal user-turn elapsed time is a session-and-time estimate, not verified delivery of a specific message. No accepted turn is inferred from a missing row.`
    );
  }
  if (input.transcript !== undefined) {
    const { stale, unknown, warnedStale, unknownWarning } = input.transcript;
    notes.push(
      `Transcript hosts over 30 minutes behind at the window's end: ${[...stale].sort().join(", ") || "none among observed hosts"}. Hosts with no recorded load or unknown coverage: ${[...unknown].sort().join(", ") || "none named"}. A session with no metadata row has unknown coverage.${unknownWarning ? " The tool gave an unrecognized freshness warning. The report excludes unverified matches." : ""}`
    );
    if (warnedStale && warnedStale.size > 0) {
      notes.push(
        `At read time tq warned of stale loads from: ${[...warnedStale].sort().join(", ")}. A later stale warning does not remove a match if the host loaded the earlier candidate row.`
      );
    }
  }
  const rumMarks = input.marks.filter(
    (mark) => mark.build === input.build && inWindow(mark.at, input.window)
  );
  collectNamedPresses(input, rumMarks, collect, notes);
  for (const step of PRESS_STEPS) {
    for (const part of Object.values(PRESS_SERVER_PARTS[step])) {
      if (![...series.values()].some((row) => row.step === step && row.part === part)) {
        const noHistoricalMatch =
          part === ASK_ANSWER_PARTS[ROUTES.askAnswer] && input.askIssues === undefined
            ? "Request log: no issue ask lists to attribute answer requests to this issue"
            : "Request log: no matching successful requests. No historical browser evidence for a press join";
        collect(
          step,
          part,
          input.build ?? BUILD_UNKNOWN,
          input.build === undefined
            ? noHistoricalMatch
            : "Request log: no unique exact request join with a named RUM action",
          undefined,
          input.build === undefined ? requestWindow : input.window
        );
      }
    }
  }
  const sendMarkCount = new Map<string, number>();
  for (const mark of rumMarks) {
    if (mark.name === TIMING_MARK.send && mark.message)
      sendMarkCount.set(mark.message, (sendMarkCount.get(mark.message) ?? 0) + 1);
  }
  let unmatchedSends = 0;
  let multipleAttempts = 0;
  for (const mark of rumMarks) {
    if (mark.name === TIMING_MARK.send) {
      if (mark.view === LIVE_RUM_VIEW && mark.message && (mark.requestAttempts ?? 0) > 1) {
        ++multipleAttempts;
        continue;
      }
      const match = mark.message === undefined ? undefined : deliveries.get(mark.message);
      const { send, accept, turn } = match ?? {};
      const sends = mark.message === undefined ? undefined : sendRequests.get(mark.message);
      const accepts = mark.message === undefined ? undefined : acceptRequests.get(mark.message);
      const request = sends?.length === 1 ? sends[0] : undefined;
      const answer = accepts?.length === 1 ? accepts[0] : undefined;
      if (
        !mark.message ||
        sendMarkCount.get(mark.message) !== 1 ||
        !send ||
        !accept ||
        !request ||
        !answer ||
        request.caller !== mark.login ||
        send.login !== mark.login ||
        request.session !== send.session ||
        answer.session !== send.session ||
        request.build !== mark.build ||
        mark.view !== LIVE_RUM_VIEW ||
        mark.requestAttempts !== 1 ||
        mark.elapsed === undefined ||
        mark.elapsed <= 0 ||
        typeof turn !== "object"
      ) {
        ++unmatchedSends;
        continue;
      }
      // The request line is written on exit, and accept can finish before Send exits. Use the
      // reconstructed Send entry and the acceptance event, not a sum of overlapping handlers.
      const start = request.at - request.elapsed;
      if (
        !inWindow(start, input.window) ||
        send.at < start ||
        send.at > request.at ||
        accept.at < answer.at - answer.elapsed ||
        accept.at > answer.at ||
        Math.abs(mark.at - request.at) > ACCEPT_WINDOW
      ) {
        ++unmatchedSends;
        continue;
      }
      const evidence = [
        input.sources.rum(mark),
        input.sources.request(request),
        input.sources.request(answer),
        input.sources.journal(send),
        input.sources.journal(accept),
        input.sources.transcript(turn),
      ];
      const sample = {
        at: start,
        login: mark.login,
        ms: mark.elapsed + (turn.at - start),
        evidence,
      };
      collect(
        "delivery",
        PRIMARY,
        mark.build,
        "RUM, request and event logs, and transcript: Send-to-turn session-and-time estimate across clocks",
        sample
      );
      collect("delivery", "Browser press to Send request", mark.build, `RUM ${TIMING_MARK.send}`, {
        ...sample,
        ms: mark.elapsed,
      });
      collect(
        "delivery",
        "Send request handler elapsed",
        mark.build,
        "Request log: handler elapsed milliseconds",
        { ...sample, ms: request.elapsed }
      );
      collect(
        "delivery",
        "Send press to recorded accept",
        mark.build,
        "RUM and request/event log: Dispatch acceptance before the session user turn",
        { ...sample, ms: mark.elapsed + (accept.at - start) }
      );
      continue;
    }
    const step = browserStep(mark, input.issues);
    if (step === undefined) continue;
    const ms = step === "display" ? displayMilliseconds(mark) : mark.elapsed;
    if (ms === undefined || mark.render === undefined) continue;
    const sample = { at: mark.at, login: mark.login, ms, evidence: [input.sources.rum(mark)] };
    collect(
      step,
      mark.render === RENDER_SOURCE.frameBound ? "Draw upper bound" : PRIMARY,
      mark.build,
      `RUM ${mark.name}${step === "display" ? ": relay minus publish plus half the round trip plus arrival to draw" : ""}`,
      sample
    );
    if (
      step === "display" &&
      mark.published !== undefined &&
      mark.relayed !== undefined &&
      mark.roundTrip !== undefined &&
      mark.arrivalToDraw !== undefined
    ) {
      collect(
        step,
        "Publish to relay",
        mark.build,
        `RUM ${TIMING_MARK.display}: host and Dispatch clocks`,
        { ...sample, ms: mark.relayed - mark.published }
      );
      collect(
        step,
        "Half socket round trip",
        mark.build,
        `RUM ${TIMING_MARK.display}: estimate of the relay-to-browser interval`,
        { ...sample, ms: mark.roundTrip / 2 }
      );
      collect(
        step,
        mark.render === RENDER_SOURCE.frameBound
          ? "Arrival to draw upper bound"
          : "Arrival to draw",
        mark.build,
        `RUM ${TIMING_MARK.display}: browser monotonic clock`,
        { ...sample, ms: mark.arrivalToDraw }
      );
    }
  }
  if (input.build !== undefined) {
    notes.push(
      `RUM Send marks with multiple HTTP attempts: ${multipleAttempts}. No timing uses these marks because the answer does not identify the attempt that wrote the message. Other RUM Send marks excluded from the session-and-time estimate: ${unmatchedSends}. The message ID, login, session, build and timestamp order must agree. A duplicated ID is not a match.`
    );
    for (const cohort of COHORTS) {
      const scoped = rumMarks.filter(
        (mark) => mark.view === LIVE_RUM_VIEW && (cohort === "all" || mark.login === input.login)
      );
      const count = (reason: Mark["missing"]) =>
        scoped.filter((mark) => mark.name === TIMING_MARK.displayMissing && mark.missing === reason)
          .length;
      const unsigned = scoped.filter(
        (mark) => mark.name === TIMING_MARK.display && mark.publishMissing
      ).length;
      const invalid = scoped.filter(
        (mark) =>
          mark.name === TIMING_MARK.display &&
          !mark.publishMissing &&
          displayMilliseconds(mark) === undefined
      ).length;
      notes.push(
        `${cohortLabel(cohort)} display: missing publish ${count(DISPLAY_MISSING_REASON.publish) + unsigned}, missing relay ${count(DISPLAY_MISSING_REASON.relay)}, legacy missing stamp (publish or relay) ${count("missing_stamp")}, missing round trip ${count(DISPLAY_MISSING_REASON.roundTrip)}, invalid timing ${count(DISPLAY_MISSING_REASON.invalid) + invalid}, unrecognized missing-mark reason ${count(undefined)}. Clock skew between the host and Dispatch is unknown. No time uses the frame's conversation timestamp.`
      );
    }
  }
  const reviewed = new Map(input.reviewed?.map((cause) => [cause.row, cause]));
  const missingCauses: string[] = [];
  const rows = STEP_IDS.flatMap((step) =>
    [...series.values()]
      .filter((group) => group.step === step)
      .flatMap((group) =>
        COHORTS.map((cohort) => {
          const { row, p90Sample } = summaryRow(group, cohort, input);
          if (p90Sample === undefined) return row;
          const ranked = p90Sample.evidence.map(({ id, url }) => ({ id, url: url?.() }));
          row.source += ` · Ranked sample: ${ranked
            .map(({ id, url }) => (url === undefined ? id : `[${md(id)}](<${url}>)`))
            .join(", ")}`;
          if (row.p90 === undefined || row.p90 <= STEPS[step].target) return row;
          const cause = reviewed.get(rowKey(row));
          const sample = ranked.map((ref) => ref.id).join(",");
          if (cause?.sample === sample && validCause(cause.cause, cause.evidence)) {
            row.cause = `${md(cause.cause)} [Reviewed evidence](<${cause.evidence}>)`;
          } else {
            missingCauses.push(
              `${STEPS[step].title}: p90 exceeds ${STEPS[step].target} ms without a reviewed cause for ${rowKey(row)}. Ranked sample: ${sample}. ${ranked.flatMap((ref) => ref.url ?? []).join(" ")}`.trim()
            );
          }
          return row;
        })
      )
  );
  if (missingCauses.length > 0) throw new TimingError(missingCauses.join("\n"));
  validateRows(rows);
  return { rows, notes };
}

export function md(value: string): string {
  return value
    .replaceAll(/\r?\n/g, " ")
    .replaceAll("&", "&amp;")
    .replaceAll("<", "&lt;")
    .replaceAll(">", "&gt;")
    .replaceAll("|", "&#124;")
    .replaceAll(/[[\]`\\]/g, "\\$&");
}

export function validEvidence(url: string): boolean {
  if (!/^https:\/\/[!-~]+$/.test(url) || /[<>|`\\]/.test(url)) return false;
  try {
    const address = new URL(url);
    return (
      address.hostname !== "" &&
      address.username === "" &&
      address.password === "" &&
      ![...address.searchParams.keys()].some((name) =>
        /key|secret|token|password|credential|authorization/i.test(name)
      )
    );
  } catch {
    return false;
  }
}

function validCause(cause: string, evidence: string): boolean {
  return cause.trim().length > 0 && !/[\r\n]/.test(cause) && validEvidence(evidence);
}

function cohortLabel(cohort: Cohort): string {
  return cohort === "configured" ? "Configured login" : "All people";
}

const RECORD_STEP_IDS = {
  current: STEP_IDS,
  "legacy-v1": LEGACY_STEP_IDS,
  "legacy-v3": LEGACY_V3_STEP_IDS,
} as const;
export type RecordFormat = keyof typeof RECORD_STEP_IDS;

function currentPartAllowed(step: RecordRow["step"], part: string): boolean {
  if (part === PRIMARY) return true;
  const pressParts: Readonly<Partial<Record<RecordRow["step"], Readonly<Record<string, string>>>>> =
    PRESS_SERVER_PARTS;
  const serverParts = pressParts[step];
  if (serverParts !== undefined) {
    return (
      part === "Draw upper bound" ||
      part === "Browser request" ||
      Object.hasOwn(PRESS_TIMING_FIELDS, part) ||
      Object.values(serverParts).includes(part)
    );
  }
  if (step === "delivery") {
    return (
      DELIVERY_SPLIT_PARTS.has(part) ||
      part === DATABASE_PART ||
      part === TURN_PART ||
      part === "Browser press to Send request" ||
      part === "Send request handler elapsed" ||
      part === "Send press to recorded accept"
    );
  }
  if (step === "display") {
    return (
      part === "Draw upper bound" ||
      part === "Publish to relay" ||
      part === "Half socket round trip" ||
      part === "Arrival to draw" ||
      part === "Arrival to draw upper bound"
    );
  }
  return (
    (step.endsWith("-first") && part === "Draw upper bound") ||
    Object.values(REQUEST_PARTS).some(([firstStep, label]) => firstStep === step && label === part)
  );
}

function requiredBuildRows(
  keys: ReadonlySet<string>,
  step: RecordRow["step"],
  part: string,
  builds: Iterable<string>
): void {
  for (const cohort of COHORTS) {
    for (const build of builds) {
      if (!keys.has(rowKey({ step, part, cohort, build }))) {
        throw new TimingError(
          `${ALL_STEPS[step].title}: missing ${part} row for ${cohortLabel(cohort)}.`
        );
      }
    }
  }
}

function validateRows(rows: readonly RecordRow[], format: RecordFormat = "current"): void {
  const keys = new Set<string>();
  const splitBuilds = new Set<string>();
  for (const row of rows) {
    const { title: name, target } = ALL_STEPS[row.step];
    if (format === "current" && !currentPartAllowed(row.step, row.part)) {
      throw new TimingError(`${name}: invalid timing part.`);
    }
    const key = rowKey(row);
    if (keys.has(key)) throw new TimingError(`${name}: duplicate timing row.`);
    keys.add(key);
    if (row.step === "delivery" && DELIVERY_SPLIT_PARTS.has(row.part)) splitBuilds.add(row.build);
    if (
      !Number.isSafeInteger(row.count) ||
      row.count < 0 ||
      !Number.isFinite(row.window.from) ||
      !Number.isFinite(row.window.to) ||
      row.window.from >= row.window.to ||
      !row.source.trim() ||
      !row.part.trim() ||
      !row.build.trim()
    )
      throw new TimingError(`${name}: invalid count, window or source.`);
    const any = row.median !== undefined || row.p90 !== undefined || row.max !== undefined;
    if (any && row.count < MINIMUM)
      throw new TimingError(
        `${name}: ${row.count} events cannot give figures. At least 20 are required.`
      );
    if (!any && row.count >= MINIMUM)
      throw new TimingError(`${name}: figures are missing for ${row.count} events.`);
    if (
      any &&
      (row.median === undefined ||
        row.p90 === undefined ||
        row.max === undefined ||
        !Number.isFinite(row.median) ||
        !Number.isFinite(row.p90) ||
        !Number.isFinite(row.max) ||
        row.median < 0 ||
        row.p90 < row.median ||
        row.max < row.p90)
    )
      throw new TimingError(`${name}: invalid timing figures.`);
    if (row.p90 !== undefined && row.p90 > target) {
      const cause = /^(\S.*?) \[Reviewed evidence\]\((?:<([^<>\s]+)>|([^<>\s]+))\)$/.exec(
        row.cause ?? ""
      );
      const url = cause?.[2] ?? cause?.[3];
      if (!cause?.[1] || !url || !validCause(cause[1], url)) {
        throw new TimingError(
          `${name}: p90 exceeds ${target} ms without a reviewed cause and evidence link.`
        );
      }
    }
  }
  for (const step of RECORD_STEP_IDS[format]) {
    for (const cohort of COHORTS) {
      const whole = rows.filter(
        (row) => row.step === step && row.part === PRIMARY && row.cohort === cohort
      );
      if (whole.length !== 1) {
        throw new TimingError(
          `${ALL_STEPS[step].title}: ${whole.length === 0 ? "missing" : "duplicate"} timing row for ${cohortLabel(cohort)}.`
        );
      }
    }
  }
  const requiredParts = [
    ...Object.values(REQUEST_PARTS),
    ["delivery", DATABASE_PART],
    ["delivery", TURN_PART],
  ] as const;
  for (const [step, part] of requiredParts) {
    for (const cohort of COHORTS) {
      if (!rows.some((row) => row.step === step && row.part === part && row.cohort === cohort)) {
        throw new TimingError(
          `${STEPS[step].title}: missing ${part} row for ${cohortLabel(cohort)}.`
        );
      }
    }
  }
  if (format === "legacy-v1") {
    if (splitBuilds.size > 0)
      throw new TimingError("The legacy v1 record predates delivery splits.");
    return;
  }
  const serverParts = format === "legacy-v3" ? LEGACY_V3_PRESS_SERVER_PARTS : PRESS_SERVER_PARTS;
  for (const [id, parts] of Object.entries(serverParts)) {
    const step = id as PressStep | keyof typeof LEGACY_V3_PRESS_SERVER_PARTS;
    for (const part of Object.values(parts)) {
      const builds = new Set(
        rows.filter((row) => row.step === step && row.part === part).map((row) => row.build)
      );
      if (builds.size === 0) {
        throw new TimingError(`${ALL_STEPS[step].title}: missing ${part} row.`);
      }
      requiredBuildRows(keys, step, part, builds);
    }
  }
  for (const part of DELIVERY_SPLIT_PARTS) {
    requiredBuildRows(
      keys,
      "delivery",
      part,
      splitBuilds.size === 0 ? [BUILD_UNKNOWN] : splitBuilds
    );
  }
}

const FORMAT_PREFIX = "Timing report format:";
const FORMAT = `${FORMAT_PREFIX} 4.`;
const LEGACY_V3_FORMAT = `${FORMAT_PREFIX} 3.`;
const HEADER =
  "| Step | Part | Cohort | Browser asset | UTC window (end exclusive) | Count | Median (ms) | p90 (ms) | Max (ms) | Source | Cause |";
const DASH = "—";

export function renderReport(
  summary: Summary,
  context: readonly string[],
  queries: readonly string[]
): string {
  validateRows(summary.rows);
  const lines = [
    "# Dispatch expert-path timing",
    "",
    FORMAT,
    "",
    ...context,
    "",
    "The median averages the two middle values for an even count. The p90 is the value at rank ceil(0.9 × count). A count below 20 gives no timing figures. An endpoint timing without a browser join is not first-screen or press-to-result time. Draw upper bounds are not exact paints. Browser request, server and Event Timing intervals can overlap. Do not add them.",
    "",
    HEADER,
    `|${" --- |".repeat(11)}`,
  ];
  for (const row of summary.rows) {
    lines.push(
      `| ${[
        STEPS[row.step].title,
        row.part,
        cohortLabel(row.cohort),
        row.build,
        `${stamp(row.window.from)} to ${stamp(row.window.to)}`,
        row.count,
        row.median ?? DASH,
        row.p90 ?? DASH,
        row.max ?? DASH,
        row.source,
        row.cause ?? DASH,
      ].join(" | ")} |`
    );
  }
  lines.push(
    "",
    "## Coverage",
    "",
    ...summary.notes.map((note) => `- ${md(note)}`),
    "",
    "## Read-only source queries",
    "",
    ...queries,
    ""
  );
  return lines.join("\n");
}

// Read the same table that renderReport writes. The CLI uses this to check a published record.
export function checkRecord(markdown: string, format: RecordFormat = "current"): void {
  const lines = markdown.split(/\r?\n/);
  const header = lines.findIndex(
    (line) => line.replaceAll(/\s*\|\s*/g, "|") === HEADER.replaceAll(/\s*\|\s*/g, "|")
  );
  if (header < 0) throw new TimingError("The record has no expert-path timing table.");
  const prelude = lines.slice(0, header);
  const markers = prelude
    .map((line) => line.trim())
    .filter((line) => line.startsWith(FORMAT_PREFIX));
  const legacy = format === "legacy-v1";
  const marker = format === "legacy-v3" ? LEGACY_V3_FORMAT : FORMAT;
  // The original stored v1 has no format line. It is accepted only with explicit legacy selection.
  if (
    legacy
      ? markers.length !== 0 ||
        !prelude.some((line) => line.includes(HISTORICAL_MODE)) ||
        prelude.some((line) => line.includes("Post-roll mode."))
      : markers.length !== 1 || markers[0] !== marker
  ) {
    throw new TimingError("Unsupported timing report format.");
  }
  const stepIds = RECORD_STEP_IDS[format];
  const rows: RecordRow[] = [];
  for (let i = header + 2; lines[i]?.trimStart().startsWith("|"); ++i) {
    const cells =
      lines[i]
        ?.split("|")
        .slice(1, -1)
        .map((value) => value.trim()) ?? [];
    const [title, part, label, build, span, n, median, p90, max, source, cause] = cells;
    const step = stepIds.find((id) => ALL_STEPS[id].title === title);
    const cohort = COHORTS.find((id) => cohortLabel(id) === label);
    const [from, to] = span?.split(" to ").map(timestamp) ?? [];
    if (
      cells.length !== 11 ||
      step === undefined ||
      cohort === undefined ||
      from === undefined ||
      to === undefined ||
      part === undefined ||
      build === undefined ||
      source === undefined ||
      !/^\d+$/.test(n ?? "")
    ) {
      throw new TimingError(
        `${step === undefined ? "Timing table" : ALL_STEPS[step].title}: invalid row.`
      );
    }
    const figure = (cell: string | undefined) =>
      cell === DASH
        ? undefined
        : /^(?:\d+\.?\d*|\.\d+)(?:e[+-]?\d+)?$/.test(cell ?? "")
          ? Number(cell)
          : NaN;
    rows.push({
      step,
      part,
      cohort,
      build,
      window: { from, to },
      count: Number(n),
      median: figure(median),
      p90: figure(p90),
      max: figure(max),
      source,
      cause: cause === DASH ? undefined : cause,
    });
  }
  validateRows(rows, format);
}
