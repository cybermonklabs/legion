import type { DISPATCH_TIMING_GET_ROUTES } from "@legion/contracts/dispatch-api-limits";
import { type InboxOpenMissedPaint, PRESS_LIMIT_MS } from "../../web/src/lib/timing-contract";
import {
  type JournalEvent,
  type ListenerRow,
  type Mark,
  type RequestRow,
  ROUTES,
  stamp,
  TimingError,
  type Turn,
  type Window,
} from "./expert-path-inputs";
import type { MovedIntoView } from "./expert-path-paint-records";

export const STEPS = {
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
export type Cohort = "configured" | "all";
export const COHORTS: readonly Cohort[] = ["configured", "all"];
export const STEP_IDS = Object.keys(STEPS) as Step[];

export const ASK_ANSWER_PARTS = { [ROUTES.askAnswer]: `Server POST ${ROUTES.askAnswer}` } as const;
const ISSUE_COMMENT_PARTS = {
  [ROUTES.issueComments]: `Server POST ${ROUTES.issueComments}`,
} as const;
export const PRESS_SERVER_PARTS = {
  "inbox-open": {
    [ROUTES.ask]: `Server GET ${ROUTES.ask}`,
    [ROUTES.comment]: `Server GET ${ROUTES.comment}`,
    [ROUTES.issueComments]: `Server GET ${ROUTES.issueComments}`,
    [ROUTES.issueMessage]: `Server GET ${ROUTES.issueMessage}`,
    [ROUTES.issueMessages]: `Server GET ${ROUTES.issueMessages}`,
    [ROUTES.artifactComments]: `Server GET ${ROUTES.artifactComments}`,
    [ROUTES.live]: `Server GET ${ROUTES.live}`,
    [ROUTES.readiness]: `Server GET ${ROUTES.readiness}`,
  } satisfies Record<
    (typeof DISPATCH_TIMING_GET_ROUTES)[keyof typeof DISPATCH_TIMING_GET_ROUTES],
    string
  >,
  "issue-a-answer": ASK_ANSWER_PARTS,
  "issue-a-comment": ISSUE_COMMENT_PARTS,
  "issue-b-answer": ASK_ANSWER_PARTS,
  "issue-b-comment": ISSUE_COMMENT_PARTS,
  "live-send": { [ROUTES.live]: `Server POST ${ROUTES.live}` },
} as const satisfies Partial<Record<Step, Readonly<Record<string, string>>>>;

/** The Inbox open's reads a record times from format 7, the R1 production record's, on: the
 *  thread's own issue message, and a decision question's readiness. */
export const INBOX_R1_ROUTES: readonly string[] = [ROUTES.issueMessage, ROUTES.readiness];
export type PressStep = keyof typeof PRESS_SERVER_PARTS;
export const PRESS_STEPS = Object.keys(PRESS_SERVER_PARTS) as PressStep[];
export const PRESS_TIMING_FIELDS = {
  "Draw estimate width": "renderBound",
  "Event Timing duration": "eventDuration",
  "Event Timing input delay": "inputDelay",
  "Event Timing processing": "processing",
  "Event Timing presentation": "presentation",
} as const;
export const PRESS_TIMING_PARTS = Object.entries(PRESS_TIMING_FIELDS);

const HISTORICAL_ANSWER_ATTRIBUTION =
  "The issue comes from the ask ID in the request path and the selected issue's current ask list, not the view or press";
const HISTORICAL_COMMENT_ATTRIBUTION = "The log identifies the issue, not the view or press";
export const HISTORICAL_PRESS_ENDPOINT = {
  "inbox-open": "These routes also serve other views and refreshes",
  "issue-a-answer": HISTORICAL_ANSWER_ATTRIBUTION,
  "issue-a-comment": HISTORICAL_COMMENT_ATTRIBUTION,
  "issue-b-answer": HISTORICAL_ANSWER_ATTRIBUTION,
  "issue-b-comment": HISTORICAL_COMMENT_ATTRIBUTION,
  "live-send":
    "The log cannot attribute the request to the live view or determine its visible result",
} as const;

export const MINIMUM = 20;
export const HISTORICAL_MODE =
  "Historical mode. No Datadog read. Browser parts not present in these sources are marked as unmeasured.";
export const PRIMARY = "Whole step";
export const DRAW_BOUND_PART = "Draw estimate";
export const PRESS_REQUEST_PART = "Browser request";
export const BUILD_UNKNOWN = "Unattributed";
export const CLOCK_UNKNOWN = "No asset in this source";
export const REQUEST_PARTS = {
  inbox: ["inbox-first", "Server GET /api/v1/inbox"],
  replies: ["inbox-first", "Server GET /api/v1/me/replies"],
  issueA: ["issue-a-first", "Server GET issue A"],
  issueB: ["issue-b-first", "Server GET issue B"],
  live: ["live-first", "Server GET session messages"],
} as const;
export const DATABASE_PART = "Database creation to attempt 1 accept";
export const TURN_PART = "Accept to transcript user turn";
export const DELIVERY_LOG_PARTS = {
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
export const DELIVERY_SPLIT_PARTS = new Set<string>(
  Object.values(DELIVERY_LOG_PARTS).map(([part]) => part)
);
export const SEND_PARTS = {
  pressToRequest: "Browser press to Send request",
  handler: "Send request handler elapsed",
  pressToAccept: "Send press to recorded accept",
} as const;
export const DISPLAY_PARTS = {
  publishToRelay: "Publish to relay",
  halfRoundTrip: "Half socket round trip",
  arrivalToDraw: "Arrival to draw",
  arrivalToDrawBound: "Arrival to draw estimate",
} as const;

export interface Evidence {
  id: string;
  url?: () => string;
}

export interface EvidenceSources {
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
  warnedStale?: ReadonlySet<string> | undefined;
  loadedAt?: ReadonlyMap<string, number>;
  unknownWarning: boolean;
}

/** One deployment of production's Dispatch: from its first serving process to its last one's
 *  deregistration, read from production's metadata, with the time `dispatch deploys` recorded
 *  when that is known, and the evidence of whether its serving intervals had RUM's settings.
 *  The single-deployment flags give no such evidence. */
export interface Deployment {
  server: string;
  browser: string;
  since: number;
  until: number | undefined;
  recordedAt: number | undefined;
  proof: string;
  rumEvidence: string | undefined;
}

/** An Envoy listener image that served the window. A record names it as provenance only: a
 *  listener line gives times, and no row counts for a listener build. */
export interface ListenerImage {
  image: string;
  commit: string;
  proof: string;
}

/** The post-roll read's deployments, the server build of each pod that production's metadata
 *  names, and the listener images that served. The single-deployment flags give no pod map. */
export interface Selection {
  deployments: readonly Deployment[];
  podBuilds: ReadonlyMap<string, string> | undefined;
  listenerImages: readonly ListenerImage[];
}

export const UNATTRIBUTED_BUILD = "Unattributed server build";
export const PER_BUILD_LABEL = /^Server [0-9a-f]{40}, asset \S+$/;

export function perBuildLabel({ server, browser }: Pick<Deployment, "server" | "browser">): string {
  return `Server ${server}, asset ${browser}`;
}

/** A deployment's serving span as a record and a refusal name it. */
export function deploymentSpan({ since, until }: Deployment): string {
  return `${stamp(since)} to ${until === undefined ? "the time of the read" : stamp(until)}`;
}

export function selectionAssets({ deployments }: Selection): ReadonlySet<string> {
  return new Set(deployments.map(({ browser }) => browser));
}

/** The Browser asset cell of a post-roll row that counts every selected deployment. */
export function selectionLabel(selection: Selection): string {
  return [...selectionAssets(selection)].join(", ");
}

/** A RUM event counts for the deployment of its browser asset, and for none when two
 *  deployments name that asset. */
export function markServer(selection: Selection | undefined, mark: Mark): string | undefined {
  const named = selection?.deployments.filter(({ browser }) => browser === mark.build) ?? [];
  return named.length === 1 ? named[0]?.server : undefined;
}

export function rowServer(
  selection: Selection | undefined,
  { pod }: Pick<RequestRow, "pod">
): string | undefined {
  return pod === undefined ? undefined : selection?.podBuilds?.get(pod);
}

export interface Inputs {
  window: Window;
  inboxRepair?: InboxRepair | undefined;
  requestWindow?: Window;
  login: string;
  issues: readonly [string, string];
  selection?: Selection | undefined;
  // Collectors may scan requests more than once.
  requests: Iterable<RequestRow>;
  /** Read lines excluded only for an unmapped pod in the join margin; no server samples use them. */
  unmappedMarginRequests?: readonly RequestRow[] | undefined;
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

export interface RequestDelivery {
  send: RequestRow;
  accept: RequestRow;
  at: number;
}

export const REQUEST_TIMING = { database: 1, pool: 2 } as const;

export interface Sample {
  at: number;
  login: string;
  ms: number;
  // A run that reached the bound with no draw measured. It ranks above every measured sample.
  overBound?: true;
  // A zero mask still marks a request sample, just without either measurement.
  requestTiming?: number;
  // The server build whose per-build rows count this sample; none when its build cannot be read.
  server?: string | undefined;
  evidence: Evidence | Evidence[];
}

/** The bound as the record names it. */
export const BOUND = `${PRESS_LIMIT_MS / 1000} s`;
/** The figure at a rank held by a run over the bound: above every measured number. */
export const OVER_BOUND = "over the bound";
/** A median whose upper middle run alone is over the bound: unknown, but at least the mean of the
 *  lower middle run and the bound. */
export interface AtLeast {
  atLeast: number;
}
export type Figure = number | AtLeast | typeof OVER_BOUND;

/** A median at least a value ranks with that value: above every number below it, and below a
 *  figure over the bound. */
export function figureRank(figure: Figure): number {
  if (figure === OVER_BOUND) return Number.POSITIVE_INFINITY;
  return typeof figure === "number" ? figure : figure.atLeast;
}

/** What the ranking reads of a run: its time, or that it ran over the bound, which ranks it above
 *  every measured run whatever its `ms`. */
export interface RankedRun {
  readonly ms: number;
  readonly overBound?: boolean | undefined;
}

/** The median, p90 and max of `sorted`, at least one run in ascending order with the runs over the
 *  bound on top, and the run at the p90's rank. */
export function rankedFigures<T extends RankedRun>(
  sorted: readonly T[]
): {
  median: Figure;
  p90: number | typeof OVER_BOUND;
  max: number | typeof OVER_BOUND;
  ranked: T;
} {
  const count = sorted.length;
  const lo = sorted[Math.floor((count - 1) / 2)];
  const hi = sorted[Math.floor(count / 2)];
  const max = sorted[count - 1];
  const ranked = sorted[Math.ceil(0.9 * count) - 1];
  if (lo === undefined || hi === undefined || max === undefined || ranked === undefined) {
    throw new TimingError("Cannot rank timing samples.");
  }
  const meanWithBound = (lo.ms + PRESS_LIMIT_MS) / 2;
  return {
    // Floating-point rounding can make this mean reach the bound even when lo.ms is below it.
    median:
      lo.overBound || (hi.overBound && meanWithBound >= PRESS_LIMIT_MS)
        ? OVER_BOUND
        : hi.overBound
          ? { atLeast: meanWithBound }
          : lo.ms + (hi.ms - lo.ms) / 2,
    p90: ranked.overBound ? OVER_BOUND : ranked.ms,
    max: max.overBound ? OVER_BOUND : max.ms,
    ranked,
  };
}

export type StepKind = "first" | "press" | "delivery" | "display";

export function stepKind(step: Step): StepKind {
  if (step === "delivery" || step === "display") return step;
  return PRESS_STEPS.some((id) => id === step) ? "press" : "first";
}

/** In a RUM read, the rows a run over the bound can reach: the whole step of a first screen or a
 *  named press, and a named press's browser request. */
export function boundRows(kind: StepKind, part: string): boolean {
  return part === PRIMARY
    ? kind === "press" || kind === "first"
    : part === PRESS_REQUEST_PART && kind === "press";
}

export type Collect = (
  step: Step,
  part: string,
  build: string,
  source: string,
  sample?: Sample,
  window?: Window
) => void;

export type HasPart = (step: Step, part: string) => boolean;

export interface ReportRow {
  step: Step;
  inboxR1?: true;
  part: string;
  cohort: Cohort;
  build: string;
  window: Window;
  count: number;
  median?: Figure | undefined;
  p90?: Figure | undefined;
  max?: Figure | undefined;
  // The runs over the bound among `count`, on a row that can hold them: in a RUM read, the Whole
  // step row of a first-screen or named-press step and the Browser request row of a named press.
  overBound?: number;
  source: string;
  cause?: string | undefined;
  requestCoverage?: { database: number; pool: number };
  rankedSample?: readonly { id: string; url: string | undefined }[];
}

export function rowKey(row: { step: string; part: string; cohort: Cohort; build: string }): string {
  return `${row.step} / ${row.part} / ${row.cohort} / ${row.build}`;
}

/** A named press step's marks. `observed`, `bounded`, `overBound` and `excluded` split `marks`:
 *  each mark is in exactly one of them. The last three count marks that were not excluded, and one
 *  mark can be in several of them: `retried`, a mark that names more than one request attempt;
 *  `replayed`, a mark whose request was answered by a replay; `withoutServer`, a run with no
 *  server part (a requestless Inbox open, a request still out at the bound, a replay with no
 *  timing ID, or an otherwise valid request from an unmapped pod in the join margin). */
export interface PressCounts {
  marks: number;
  observed: number;
  bounded: number;
  overBound: number;
  excluded: number;
  retried: number;
  replayed: number;
  withoutServer: number;
}

export interface PressCoverage {
  steps: Record<PressStep, PressCounts>;
  unassigned: number;
}

export interface HistoricalAskCoverage {
  requests: number;
  unassigned: number;
}

export interface DeliveryLogCoverage {
  pairs: number;
  missingTiming: number;
  malformedTiming: number;
  badOrder: number;
  noEnvelope: number;
  missingListener: number;
  unmatchedListener: number;
  ambiguousListener: number;
}

export interface JournalCoverage {
  sends: number;
  accepted: number;
  censored: number;
  notObserved: number;
  unknownMode: number;
  btw: number;
  conflicting: number;
  late: number;
}

export interface TranscriptCoverage {
  accepts: number;
  matched: number;
  ambiguous: number;
  unmatched: number;
  stale: number;
  unknown: number;
}

export interface SendCoverage {
  marks: number;
  matched: number;
  multipleAttempts: number;
  unmatched: number;
}

export interface DisplayCoverage {
  marks: number;
  observed: number;
  bounded: number;
  excluded: number;
  missingPublish: number;
  missingRelay: number;
  missingRoundTrip: number;
  invalid: number;
  unrecognized: number;
}

export type ByCohort<T> = Record<Cohort, T>;

export function byCohort<T>(create: () => T): ByCohort<T> {
  return { configured: create(), all: create() };
}

export interface Coverage {
  historicalAskAnswers: { listsRead: boolean; counts: ByCohort<HistoricalAskCoverage> } | undefined;
  deliveryLogs: ByCohort<DeliveryLogCoverage>;
  journal: ByCohort<JournalCoverage>;
  transcript: ByCohort<TranscriptCoverage>;
  transcriptHosts:
    | Pick<Transcript, "stale" | "unknown" | "warnedStale" | "unknownWarning">
    | undefined;
  namedPresses: ByCohort<PressCoverage> | undefined;
  send: ByCohort<SendCoverage> | undefined;
  display: ByCohort<DisplayCoverage> | undefined;
}

export interface Summary {
  rows: ReportRow[];
  inboxOpen?: InboxReport | undefined;
  coverage: Coverage;
}

export type InboxVerdict = "pass" | "miss" | "unknown" | "pending";
export type InboxObservation =
  | "native"
  | "bound"
  | "missing"
  | "unsupported"
  | "unusable"
  | "visible-before-bound";
export interface ClientAsset {
  browser: string;
  commit?: string | undefined;
  containsRepair?: boolean | undefined;
  buildEvidence?: string | undefined;
  buildRecordSha256?: string | undefined;
}
export interface EarlierWindow {
  repair: string;
  from: number;
  to: number;
  verdict: string;
  record: string;
}
export interface BoundEvidence {
  event: string;
  classification: string;
  visibleBeforeBound?: boolean | undefined;
  visibleAtMs?: number | undefined;
  evidence: string;
}
export interface ExternalCause {
  cohort: string;
  kind: string;
  cause: string;
  owner: string;
  evidence: string;
  whyUnchangeable: string;
  unchangeableEvidence: string;
}
export interface InboxRepair {
  commit: string;
  since: number;
  proof: string;
  cause: { record: string; cause: string; evidence: string };
  assets: readonly ClientAsset[];
  previous: readonly EarlierWindow[];
  bounds: readonly BoundEvidence[];
  external: readonly ExternalCause[];
}
export interface ClientFigures {
  count: number;
  median: Figure | undefined;
  p90: number | typeof OVER_BOUND | undefined;
  max: number | typeof OVER_BOUND | undefined;
}
export interface InboxEvent {
  id: string;
  at: number;
  configured: boolean;
  asset: string;
  provenance: "repaired" | "pre-repair" | "unknown";
  observation: InboxObservation;
  ms?: number | undefined;
  support: "supported" | "unsupported" | "unknown";
  browser: string;
  hasServer: boolean;
  serverPart?: string | undefined;
  /** A missing observation's page record of why its mark ended at an estimate. Only its lower
   *  bound and whether its reader left it with a hold still holding decide anything
   *  (`aboveByLowerBound`, `leftBeforeTarget`). */
  missedPaint?: InboxOpenMissedPaint;
  /** A native end's page record of the elements its end credited: a native time all the same,
   *  counted apart (`InboxCohort.credited`). */
  movedIntoView?: MovedIntoView;
}
export interface InboxCohort {
  /** The cohort's opens, those left before the target never among them. */
  total: number;
  /** Missing observations whose reader left them while a hold still held, at or before the
   *  target (`leftBeforeTarget`): no opens of the population, so in no other count and no p90. */
  leftBeforeTarget: number;
  judged: number;
  native: number;
  /** Judged native ends whose page credited an element its own layout moved into view. */
  credited: number;
  bound: number;
  /** Missing observations counted above the target by their lower bound, never as a time. */
  byLowerBound: number;
  /** Eligible opens whose reader scrolled before completion and after Chromium painted an element
   *  in view out of view, which keep unknown time; a scroll marked `before_paint` is no cause. */
  readerScroll: number;
  /** Eligible opens whose reader resized the window before completion and after Chromium painted
   *  an element in view out of view, which keep unknown time; a resize marked `before_paint` is no
   *  cause. */
  readerResize: number;
  /** Eligible opens with a scroll before completion and after Chromium painted an element in view
   *  out of view that the page could not tell from its own or the reader's, which keep unknown
   *  time; such a scroll marked `before_paint` is no cause. */
  ambiguousScroll: number;
  preRepair: number;
  uncertain: number;
  unknownTime: number;
  missing: number;
  unsupported: number;
  unusable: number;
  withoutServer: number;
  unexplainedBounds: number;
  ownerListReads: number;
  measuredP90?: number | typeof OVER_BOUND | undefined;
  favourableP90: number | "unbounded" | undefined;
  unfavourableP90: number | "unbounded" | undefined;
  verdict: InboxVerdict;
  speed: InboxVerdict | "external";
}
export interface InboxReport {
  repair: InboxRepair;
  window: Window;
  events: readonly InboxEvent[];
  cohorts: Record<Cohort, InboxCohort>;
  assets: ({ browser: string; cohorts: Record<Cohort, ClientFigures> } & ClientFigures)[];
  browsers: { browser: string; support: string; count: number }[];
}
