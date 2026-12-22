import { PRESS_LIMIT_MS } from "../../web/src/lib/timing-contract";
import { INBOX_DIAGNOSTICS } from "./expert-path-inbox-open";
import { readInboxRecord, renderInboxReport, validateInboxRows } from "./expert-path-inbox-record";
import { ROUTES, stamp, TimingError, timestamp, type Window } from "./expert-path-inputs";
import {
  BOUND,
  BUILD_UNKNOWN,
  boundRows,
  COHORTS,
  type Cohort,
  type Coverage,
  DATABASE_PART,
  DELIVERY_SPLIT_PARTS,
  DISPLAY_PARTS,
  DRAW_BOUND_PART,
  deploymentSpan,
  type Figure,
  figureRank,
  INBOX_R1_ROUTES,
  MINIMUM,
  OVER_BOUND,
  PER_BUILD_LABEL,
  PRESS_REQUEST_PART,
  PRESS_SERVER_PARTS,
  PRESS_STEPS,
  PRESS_TIMING_FIELDS,
  PRIMARY,
  perBuildLabel,
  REQUEST_PARTS,
  type ReportRow,
  type ReviewedCause,
  rowKey,
  SEND_PARTS,
  type Selection,
  STEP_IDS,
  STEPS,
  type Step,
  type StepKind,
  type Summary,
  stepKind,
  TURN_PART,
  UNATTRIBUTED_BUILD,
} from "./expert-path-schema";

// The cell of a figure at a rank a run over the bound holds, the cell of a median at least a
// number of milliseconds, and the phrase that counts runs over the bound.
const OVER_BOUND_CELL = `over ${BOUND}`;
const NUMBER = String.raw`(?:\d+\.?\d*|\.\d+)(?:e[+-]?\d+)?`;
const NUMBER_CELL = new RegExp(`^${NUMBER}$`);
const AT_LEAST_CELL = new RegExp(`^at least (${NUMBER}) ms$`);
const BOUND_RUNS = `Runs over the ${BOUND} bound:`;
const BOUND_RUNS_PATTERN = new RegExp(` · ${BOUND_RUNS} (\\d+)\\.$`);
const PENDING_PRESS_NOTE = `A mark over the bound whose request had not answered by then needs no request log line, and its browser request reads as press to the ${BOUND} bound.`;
const CLAIMED_PRESS_NOTE =
  "Missing, mismatched or duplicate evidence for a claimed timing ID gives no named timing, and neither does a retry answered with no timing ID and no replay.";
const PRESS_RUNS_NOTE = `In the named press notes, a counted run is a mark that was not excluded. A run that names a retry names more than one request attempt: its whole step runs from the original press, and its browser request and any server part are those of the attempt that answered. A mark at the ${BOUND} bound names no attempt count, so it never counts as a retry. A run answered by a replay with no timing ID counts its whole step and its browser request, and has no server part. An otherwise valid press whose unique timing ID matches a read request line set aside only for an unmapped pod outside the selected window in the join margin keeps its browser timings but no server part. A mark claiming a missing, mismatched or duplicate request line is still excluded. The runs with no server part are requestless Inbox opens, requests still out at the bound, replays with no timing ID, and presses validated only by those set-aside lines. One run can be in more than one of these counts, and each is also one of the observed, estimated or over-the-bound marks.`;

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

export function formatReviewedCause({ cause, evidence }: ReviewedCause): string | undefined {
  if (!validCause(cause, evidence)) return;
  return `${md(cause)} [Reviewed evidence](<${evidence}>)`;
}

function cohortLabel(cohort: Cohort): string {
  return cohort === "configured" ? "Configured login" : "All people";
}

function formatRowSource(row: ReportRow): string {
  let source = row.source;
  if (row.requestCoverage !== undefined) {
    const { database, pool } = row.requestCoverage;
    source += ` · Database time present in ${database} of ${row.count}. Pool wait present in ${pool} of ${row.count}.`;
  }
  if (row.rankedSample !== undefined) {
    source += ` · Ranked sample: ${row.rankedSample
      .map(({ id, url }) => (url === undefined ? id : `[${md(id)}](<${url}>)`))
      .join(", ")}`;
  }
  if (row.overBound !== undefined) source += ` · ${BOUND_RUNS} ${row.overBound}.`;
  return source;
}

function formatCoverage(coverage: Coverage, inboxR1 = false): string[] {
  const notes: string[] = [
    "A monitoring batch the browser accepts on page exit can still be lost depending on how you leave, and the production loss rate is unmeasured.",
  ];
  const { historicalAskAnswers, deliveryLogs, journal, transcript, transcriptHosts } = coverage;
  if (historicalAskAnswers !== undefined) {
    const attributionLimit = historicalAskAnswers.listsRead
      ? "An ask outside the two lists, including a missing or deleted ask, cannot be assigned to either issue. The lists cannot prove which view or press sent a request."
      : "No issue ask lists were read; no answer request can be attributed to either issue.";
    for (const cohort of COHORTS) {
      notes.push(
        `${cohortLabel(cohort)} historical ask answers without a join to either selected issue: ${historicalAskAnswers.counts[cohort].unassigned}. ${attributionLimit}`
      );
    }
  }
  for (const cohort of COHORTS) {
    const count = deliveryLogs[cohort];
    notes.push(
      `${cohortLabel(cohort)} delivery logs: ${count.pairs} matched Send and committed accept pairs. Accept timing absent (both fields): ${count.missingTiming}. Malformed or partial accept timing: ${count.malformedTiming}. Inconsistent timing order: ${count.badOrder}. Missing Send envelope ID: ${count.noEnvelope}. Listener evidence missing for the exact envelope: ${count.missingListener}. Listener target session unmatched: ${count.unmatchedListener}. Ambiguous listener evidence: ${count.ambiguousListener}. Counts can overlap.`
    );
  }
  for (const cohort of COHORTS) {
    const event = journal[cohort];
    const turn = transcript[cohort];
    const label = cohortLabel(cohort);
    notes.push(
      `${label} journal: ${event.sends} person-direct sends. Accepted: ${event.accepted}. At least 60 s without a first-attempt user-turn acceptance in the observed journal: ${event.censored}. Not observed for 60 s: ${event.notObserved}. Unknown attempt 1 mode: ${event.unknownMode}. BTW: ${event.btw}. Conflicting receipts or accepts: ${event.conflicting}. Later attempts or late accepts (may overlap): ${event.late}.`,
      `${label} transcript: matched ${turn.matched}, ambiguous ${turn.ambiguous}, unmatched ${turn.unmatched}, stale ${turn.stale}, coverage unknown ${turn.unknown}. Normal user-turn elapsed time is a session-and-time estimate, not verified delivery of a specific message. No accepted turn is inferred from a missing row.`
    );
  }
  if (transcriptHosts !== undefined) {
    const { stale, unknown, warnedStale, unknownWarning } = transcriptHosts;
    notes.push(
      `Transcript hosts over 30 minutes behind at the window's end: ${[...stale].sort().join(", ") || "none among observed hosts"}. Hosts with no recorded load or unknown coverage: ${[...unknown].sort().join(", ") || "none named"}. A session with no metadata row has unknown coverage.${unknownWarning ? " The tool gave an unrecognized freshness warning. The report excludes unverified matches." : ""}`
    );
    if (warnedStale && warnedStale.size > 0) {
      notes.push(
        `At read time tq warned of stale loads from: ${[...warnedStale].sort().join(", ")}. A later stale warning does not remove a match if the host loaded the earlier candidate row.`
      );
    }
  }
  const { namedPresses, send, display } = coverage;
  if (namedPresses !== undefined) {
    for (const cohort of COHORTS) {
      const { steps, unassigned } = namedPresses[cohort];
      for (const step of PRESS_STEPS) {
        if (inboxR1 && step === "inbox-open") continue;
        const { marks, observed, bounded, overBound, excluded, retried, replayed, withoutServer } =
          steps[step];
        const evidence =
          step === "inbox-open"
            ? `Marks with no request claim contribute browser timing only. ${CLAIMED_PRESS_NOTE} An open whose result stays out of view until the bound, such as a decision block's card below the fold, counts as a run over the bound, since a measured open ends only at a visible draw of its result.`
            : CLAIMED_PRESS_NOTE;
        notes.push(
          `${cohortLabel(cohort)} ${STEPS[step].title}, full selected window: ${marks} named marks, ${observed} with an observed draw, ${bounded} with a draw estimate, ${overBound} over the ${BOUND} bound, ${excluded} excluded. Counted runs that name a retry: ${retried}, answered by a replay: ${replayed}, with no server part: ${withoutServer}. ${evidence} ${PENDING_PRESS_NOTE}`
        );
      }
      notes.push(
        `${cohortLabel(cohort)} issue press marks without a selected issue: ${unassigned}. No issue page receives these marks.`
      );
    }
    notes.push(
      inboxR1 ? `For issue and live-view press steps only: ${PRESS_RUNS_NOTE}` : PRESS_RUNS_NOTE
    );
  }
  if (send !== undefined) {
    notes.push(
      `RUM Send marks with multiple HTTP attempts: ${send.all.multipleAttempts}. No timing uses these marks because the answer does not identify the attempt that wrote the message. Other RUM Send marks excluded from the session-and-time estimate: ${send.all.unmatched}. The message ID, login, session, build and timestamp order must agree. A duplicated ID is not a match.`
    );
  }
  if (display !== undefined) {
    for (const cohort of COHORTS) {
      const count = display[cohort];
      notes.push(
        `${cohortLabel(cohort)} display: missing publish ${count.missingPublish}, missing relay ${count.missingRelay}, missing round trip ${count.missingRoundTrip}, invalid timing ${count.invalid}, unrecognized missing-mark reason ${count.unrecognized}. Clock skew between the host and Dispatch is unknown. No time uses the frame's conversation timestamp.`
      );
    }
  }
  return notes;
}

interface StepRule {
  title: string;
  target: number;
  kind: StepKind;
  serverParts: readonly string[];
  requestParts: readonly string[];
  diagnosticParts: readonly string[];
}

/** The steps a record of one format holds, and whether it splits delivery by its request log. */
interface RecordFormat {
  steps: Readonly<Record<string, StepRule>>;
  deliverySplit: boolean;
}

/** A row as a record holds it, which can name a step of an earlier format. */
type CheckedRow = Omit<ReportRow, "step"> & { step: string };

function currentRule(step: Step): StepRule {
  const pressParts: Readonly<Partial<Record<Step, Readonly<Record<string, string>>>>> =
    PRESS_SERVER_PARTS;
  return {
    ...STEPS[step],
    kind: stepKind(step),
    serverParts: Object.values(pressParts[step] ?? {}),
    requestParts: Object.values(REQUEST_PARTS).flatMap(([first, label]) =>
      first === step ? [label] : []
    ),
    diagnosticParts: step === "inbox-open" ? Object.keys(INBOX_DIAGNOSTICS) : [],
  };
}

/** The Inbox open as a record of an earlier format holds it: without the server parts of
 *  `routes`, reads its Inbox did not time yet, and without diagnostics, which only a read with
 *  the repair manifest writes, in format 7. */
function inboxOpenWithout(routes: readonly string[]): StepRule {
  return {
    ...currentRule("inbox-open"),
    serverParts: Object.entries(PRESS_SERVER_PARTS["inbox-open"])
      .filter(([route]) => !routes.includes(route))
      .map(([, part]) => part),
    diagnosticParts: [],
  };
}

const CURRENT: RecordFormat = {
  steps: {
    ...Object.fromEntries(STEP_IDS.map((step) => [step, currentRule(step)])),
    "inbox-open": inboxOpenWithout(INBOX_R1_ROUTES),
  },
  deliverySplit: true,
};

// Formats 3–5 were published before Inbox started timing the focused comment read.
const previousInboxOpen = inboxOpenWithout([ROUTES.comment, ...INBOX_R1_ROUTES]);
const BEFORE_FOCUSED_COMMENT: RecordFormat = {
  ...CURRENT,
  steps: { ...CURRENT.steps, "inbox-open": previousInboxOpen },
};

/** Format 7: the Inbox open's R1 production record, which times every read an open sends
 *  (`INBOX_R1_ROUTES` among them) and carries its joint event evidence. */
const INBOX_R1: RecordFormat = {
  ...CURRENT,
  steps: Object.fromEntries(STEP_IDS.map((step) => [step, currentRule(step)])),
};

function earlierPress(title: string, serverParts: readonly string[] = []): StepRule {
  return {
    title,
    target: STEPS["inbox-open"].target,
    kind: "press",
    serverParts,
    requestParts: [],
    diagnosticParts: [],
  };
}

const SHARED_STEPS = Object.fromEntries(
  Object.entries(CURRENT.steps).filter(([, { kind }]) => kind !== "press")
);

// Records published before the current format still check, each against the steps it held.
// Format 3 gave one answer row and one comment row for both issues. The first record, which
// carried no format line, timed presses whose result waits for no read, and no delivery split.
const FORMATS = new Map<string | undefined, RecordFormat>([
  [
    undefined,
    {
      steps: {
        ...SHARED_STEPS,
        "inbox-filter": earlierPress("Inbox Filter"),
        "issue-a-details": earlierPress("Issue A Details"),
        "issue-b-details": earlierPress("Issue B Details"),
        "live-help": earlierPress("Agent live Help"),
      },
      deliverySplit: false,
    },
  ],
  [
    "3",
    {
      steps: {
        ...SHARED_STEPS,
        "inbox-open": previousInboxOpen,
        "issue-answer": earlierPress("Issue answer ask", currentRule("issue-a-answer").serverParts),
        "issue-comment": earlierPress(
          "Issue post comment",
          currentRule("issue-a-comment").serverParts
        ),
        "live-send": currentRule("live-send"),
      },
      deliverySplit: true,
    },
  ],
  ["4", BEFORE_FOCUSED_COMMENT],
  ["5", BEFORE_FOCUSED_COMMENT],
  ["6", CURRENT],
  ["7", INBOX_R1],
]);

function formatForRows(rows: readonly CheckedRow[]): RecordFormat {
  const format6Parts = CURRENT.steps["inbox-open"]?.serverParts ?? [];
  return rows.some(
    (row) =>
      row.inboxR1 ||
      (row.step === "inbox-open" &&
        row.part.startsWith("Server GET ") &&
        !format6Parts.includes(row.part))
  )
    ? INBOX_R1
    : CURRENT;
}

function partAllowed(
  { kind, serverParts, requestParts, diagnosticParts }: StepRule,
  part: string
): boolean {
  if (part === PRIMARY) return true;
  switch (kind) {
    case "press":
      return (
        part === DRAW_BOUND_PART ||
        part === PRESS_REQUEST_PART ||
        diagnosticParts.includes(part) ||
        Object.hasOwn(PRESS_TIMING_FIELDS, part) ||
        serverParts.includes(part)
      );
    case "delivery":
      return (
        DELIVERY_SPLIT_PARTS.has(part) ||
        part === DATABASE_PART ||
        part === TURN_PART ||
        Object.values(SEND_PARTS).some((label) => label === part)
      );
    case "display":
      return (
        part === DRAW_BOUND_PART || Object.values(DISPLAY_PARTS).some((label) => label === part)
      );
    case "first":
      return part === DRAW_BOUND_PART || requestParts.includes(part);
  }
}

// A median at least a value is the mean of a measured lower middle run and the bound, read so only
// while that mean stays below the bound, so it lies from half the bound to below the bound. No
// other figure is one.
function validFigure(figure: Figure, median: boolean): boolean {
  if (figure === OVER_BOUND) return true;
  if (typeof figure === "number") return Number.isFinite(figure);
  return median && figure.atLeast >= PRESS_LIMIT_MS / 2 && figure.atLeast < PRESS_LIMIT_MS;
}

function isBuildShare(build: string): boolean {
  return build === UNATTRIBUTED_BUILD || PER_BUILD_LABEL.test(build);
}

// Dispatch's Markdown can escape characters of an asset name; compare the text it stands for.
function unescaped(text: string): string {
  return text.replaceAll(/\\(.)/g, "$1");
}

function namesReviewedCause(cell: string | undefined): boolean {
  const cause = /^(\S.*?) \[Reviewed evidence\]\((?:<([^<>\s]+)>|([^<>\s]+))\)$/.exec(cell ?? "");
  const url = cause?.[2] ?? cause?.[3];
  return cause?.[1] !== undefined && url !== undefined && validCause(cause[1], url);
}

function requiredBuildRows(
  keys: ReadonlySet<string>,
  [step, { title }]: readonly [string, StepRule],
  part: string,
  builds: Iterable<string>
): void {
  for (const cohort of COHORTS) {
    for (const build of builds) {
      if (!keys.has(rowKey({ step, part, cohort, build }))) {
        throw new TimingError(`${title}: missing ${part} row for ${cohortLabel(cohort)}.`);
      }
    }
  }
}

function validateBuildShares(
  rows: readonly CheckedRow[],
  format: RecordFormat,
  listed: readonly string[]
): void {
  const shares = rows.filter((row) => isBuildShare(row.build));
  if (shares.length === 0 && listed.length < 2) return;
  const named =
    listed.length > 0
      ? listed
      : new Set(shares.flatMap(({ build }) => (build === UNATTRIBUTED_BUILD ? [] : [build])));
  const labels = [...named, UNATTRIBUTED_BUILD].map(unescaped);
  if (labels.length < 3) {
    throw new TimingError("Timing table: per-build rows need at least two server builds.");
  }
  const wholes = rows.filter((row) => !isBuildShare(row.build));
  const seen = new Set<string>();
  for (const whole of wholes) {
    const title = format.steps[whole.step]?.title;
    const key = rowKey({ ...whole, build: "" });
    if (seen.has(key)) {
      throw new TimingError(`${title}: two ${whole.part} rows split by build.`);
    }
    seen.add(key);
    const cohort = cohortLabel(whole.cohort);
    const own = shares.filter(
      (row) => row.step === whole.step && row.part === whole.part && row.cohort === whole.cohort
    );
    if (
      own.length !== labels.length ||
      labels.some((label) => !own.some((row) => unescaped(row.build) === label))
    ) {
      throw new TimingError(
        `${title}: the ${whole.part} row for ${cohort} needs one per-build row for each server build and one unattributed row.`
      );
    }
    if (
      own.some(({ window }) => window.from !== whole.window.from || window.to !== whole.window.to)
    ) {
      throw new TimingError(
        `${title}: a per-build ${whole.part} row for ${cohort} names another window than its row.`
      );
    }
    const count = own.reduce((sum, row) => sum + row.count, 0);
    const overBound = own.reduce((sum, row) => sum + (row.overBound ?? 0), 0);
    if (count !== whole.count || overBound !== (whole.overBound ?? 0)) {
      throw new TimingError(
        `${title}: the per-build ${whole.part} rows for ${cohort} do not add up to their row.`
      );
    }
  }
  if (shares.length !== wholes.length * labels.length) {
    throw new TimingError("Timing table: a per-build row splits no row.");
  }
}

export function validateRows(
  rows: readonly CheckedRow[],
  format = formatForRows(rows),
  listed: readonly string[] = []
): void {
  const keys = new Set<string>();
  const splitBuilds = new Set<string>();
  const steps = Object.entries(format.steps);
  for (const row of rows) {
    const rule = format.steps[row.step];
    if (rule === undefined) throw new TimingError("Timing table: invalid row.");
    const { title: name, target } = rule;
    if (!partAllowed(rule, row.part)) {
      throw new TimingError(`${name}: invalid timing part.`);
    }
    const key = rowKey(row);
    if (keys.has(key)) throw new TimingError(`${name}: duplicate timing row.`);
    keys.add(key);
    if (rule.kind === "delivery" && DELIVERY_SPLIT_PARTS.has(row.part)) splitBuilds.add(row.build);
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
    const overBound = row.overBound ?? 0;
    if (!Number.isSafeInteger(overBound) || overBound < 0 || overBound > row.count)
      throw new TimingError(`${name}: invalid count of runs over the ${BOUND} bound.`);
    const { median, p90, max } = row;
    const any = median !== undefined || p90 !== undefined || max !== undefined;
    if (any && row.count < MINIMUM)
      throw new TimingError(
        `${name}: ${row.count} events cannot give figures. At least ${MINIMUM} are required.`
      );
    if (!any && row.count >= MINIMUM)
      throw new TimingError(`${name}: figures are missing for ${row.count} events.`);
    if (any) {
      // A figure over the bound ranks above every number, and a median at least a value ranks
      // with that value.
      if (
        median === undefined ||
        p90 === undefined ||
        max === undefined ||
        !validFigure(median, true) ||
        !validFigure(p90, false) ||
        !validFigure(max, false) ||
        figureRank(median) < 0 ||
        figureRank(p90) < figureRank(median) ||
        figureRank(max) < figureRank(p90)
      )
        throw new TimingError(`${name}: invalid timing figures.`);
      // Sorted ascending with the runs over the bound on top, the run at index `i` is over the
      // bound exactly when `i >= count - overBound`. Only the upper middle run over the bound
      // allows either median kind: its measured lower middle run, or that run's mean with the
      // bound, can also reach the bound.
      const over = (i: number) => i >= row.count - overBound;
      for (const [label, figure, kind] of [
        [
          "median",
          median,
          over(Math.floor((row.count - 1) / 2))
            ? "over"
            : over(Math.floor(row.count / 2))
              ? "at least"
              : "number",
        ],
        ["p90", p90, over(Math.ceil(0.9 * row.count) - 1) ? "over" : "number"],
        ["maximum", max, over(row.count - 1) ? "over" : "number"],
      ] as const) {
        const actual =
          figure === OVER_BOUND ? "over" : typeof figure === "number" ? "number" : "at least";
        if (actual !== kind && !(label === "median" && kind === "at least" && actual === "over"))
          throw new TimingError(
            `${name}: the ${label} disagrees with ${overBound} runs over the ${BOUND} bound.`
          );
      }
    }
    // A per-build row splits a row that names the step's cause, so it names none of its own.
    if (
      p90 !== undefined &&
      !row.inboxR1 &&
      figureRank(p90) > target &&
      !isBuildShare(row.build) &&
      !namesReviewedCause(row.cause)
    ) {
      throw new TimingError(
        `${name}: p90 exceeds ${target} ms without a reviewed cause and evidence link.`
      );
    }
  }
  for (const [step, { title }] of steps) {
    for (const cohort of COHORTS) {
      const whole = rows.filter(
        (row) =>
          row.step === step &&
          row.part === PRIMARY &&
          row.cohort === cohort &&
          !isBuildShare(row.build)
      );
      if (whole.length !== 1) {
        throw new TimingError(
          `${title}: ${whole.length === 0 ? "missing" : "duplicate"} timing row for ${cohortLabel(cohort)}.`
        );
      }
    }
  }
  for (const [step, { title, kind, requestParts }] of steps) {
    const required = kind === "delivery" ? [DATABASE_PART, TURN_PART] : requestParts;
    for (const part of required) {
      for (const cohort of COHORTS) {
        if (!rows.some((row) => row.step === step && row.part === part && row.cohort === cohort)) {
          throw new TimingError(`${title}: missing ${part} row for ${cohortLabel(cohort)}.`);
        }
      }
    }
  }
  for (const entry of steps) {
    const [step, { title, serverParts }] = entry;
    for (const part of serverParts) {
      const builds = new Set(
        rows.filter((row) => row.step === step && row.part === part).map((row) => row.build)
      );
      if (builds.size === 0) {
        throw new TimingError(`${title}: missing ${part} row.`);
      }
      requiredBuildRows(keys, entry, part, builds);
    }
  }
  const delivery = steps.find(([, { kind }]) => kind === "delivery");
  if (format.deliverySplit && delivery !== undefined) {
    for (const part of DELIVERY_SPLIT_PARTS) {
      requiredBuildRows(
        keys,
        delivery,
        part,
        splitBuilds.size === 0 ? [BUILD_UNKNOWN] : splitBuilds
      );
    }
  }
  validateBuildShares(rows, format, listed);
}

const FORMAT_PREFIX = "Timing report format:";
const FORMAT = `${FORMAT_PREFIX} 6.`;
const INBOX_R1_FORMAT = `${FORMAT_PREFIX} 7.`;
const HEADER =
  "| Step | Part | Cohort | Browser asset | UTC window (end exclusive) | Count | Median (ms) | p90 (ms) | Max (ms) | Source | Cause |";
const DASH = "—";
const DEPLOYMENT_PREFIX = "- Server build ";
const DEPLOYMENT_LINE = new RegExp(
  String.raw`^${DEPLOYMENT_PREFIX}([0-9a-f]{40}), browser asset ([^\s:]+): `
);

export function deploymentLines(
  { deployments, listenerImages }: Selection,
  merge: string,
  window: Window
): string[] {
  const now = Date.now();
  return [
    `Each server build below contains merge ${merge}, as \`git merge-base --is-ancestor\` showed on the runner. Each deployment runs from its first serving process to its last one's deregistration, as production's metadata gives them.`,
    "",
    ...deployments.map((deployment) => {
      const { server, browser, since, until, recordedAt, proof, rumEvidence } = deployment;
      const recorded =
        recordedAt === undefined
          ? "Deploy record time unknown."
          : `Deploy recorded at ${stamp(recordedAt)}.`;
      const rum =
        rumEvidence === undefined
          ? "No evidence is given of whether its serving intervals had RUM's settings; this record cannot answer the production-day check."
          : `[Evidence of whether its serving intervals had RUM's settings](<${rumEvidence}>), which names each setting's presence and no value.`;
      const clippedFrom = Math.max(since, window.from);
      const clippedTo = Math.min(until ?? now, window.to);
      const serving =
        clippedFrom < clippedTo
          ? `in the selected window from ${stamp(clippedFrom)} to ${stamp(clippedTo)}`
          : "no serving interval inside the selected window; its pod identities still attribute draining requests";
      return `${DEPLOYMENT_PREFIX}${server}, browser asset ${md(browser)}: served from ${deploymentSpan(deployment)}; ${serving}. ${recorded} [Release and serving proof](<${proof}>). ${rum}`;
    }),
    ...(listenerImages.length === 0
      ? [
          "No listener image provenance is given; this record cannot answer the production-day check.",
        ]
      : [
          "",
          "Listener image metadata is provenance only. Listener lines contribute times, never a listener build's attribution.",
          "The telemetry merges 7aaa708c and 6fcb516f do not change listener code.",
          ...listenerImages.map(
            ({ image, commit, proof }) =>
              `- Listener image ${md(image)}, commit ${commit}. [Listener provenance](<${proof}>).`
          ),
        ]),
    "",
    ...(deployments.length > 1
      ? [
          `Each row is followed by its share for each server build, and by the share of events and lines whose build cannot be read (${UNATTRIBUTED_BUILD}). A RUM event counts for the deployment of its browser asset. A server line counts for the Dispatch build of the pod that wrote it, as the deployment file's pod map gives it. The five delivery-log parts and the Send estimate's whole and server parts count for the Dispatch pod that served the Send. The "${DATABASE_PART}" and "${TURN_PART}" parts count as ${UNATTRIBUTED_BUILD} because their journal and transcript rows name no pod. Listener lines contribute times alone. No row counts by its time alone.`,
        ]
      : []),
  ];
}

export function renderReport(
  summary: Summary,
  context: readonly string[],
  queries: readonly string[]
): string {
  validateRows(summary.rows);
  const lines = [
    "# Dispatch expert-path timing",
    "",
    formatForRows(summary.rows) === CURRENT ? FORMAT : INBOX_R1_FORMAT,
    "",
    ...(summary.inboxOpen === undefined ? [] : ["Inbox open R1 production record.", ""]),
    ...context,
    "",
    `The median averages the two middle values for an even count. The p90 is the value at rank ceil(0.9 × count). A run over the ${BOUND} bound is an event of its step and ranks above every measured run. A figure on such a run reads "${OVER_BOUND_CELL}". The median reads "${OVER_BOUND_CELL}" when its middle run is over the bound, and for an even count when both middle runs are. When only the upper middle run of an even count is over the bound, the median is unknown but at least the mean of the measured lower middle run and ${BOUND}. It reads "${OVER_BOUND_CELL}" when that mean is at least ${BOUND}, and otherwise "at least N ms", where N is that mean. A count below 20 gives no timing figures. An endpoint timing without a browser join is not first-screen or press-to-result time. Draw estimates stay separate from native paints and can fall before or after paint. Draw estimate width is the interval between animation callbacks. It does not bound the paint time or measure the estimate's error. Browser request, server and Event Timing intervals can overlap. Do not add them.`,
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
        ...[row.median, row.p90, row.max].map((figure) =>
          figure === OVER_BOUND
            ? OVER_BOUND_CELL
            : typeof figure === "object"
              ? `at least ${figure.atLeast} ms`
              : (figure ?? DASH)
        ),
        formatRowSource(row),
        row.cause ?? DASH,
      ].join(" | ")} |`
    );
  }
  if (summary.inboxOpen !== undefined) {
    validateInboxRows(summary.rows, summary.inboxOpen);
    lines.push("", ...renderInboxReport(summary.inboxOpen, md));
  }
  lines.push(
    "",
    "## Coverage",
    "",
    ...formatCoverage(summary.coverage, summary.inboxOpen !== undefined).map(
      (note) => `- ${md(note)}`
    ),
    "",
    "## Read-only source queries",
    "",
    ...queries,
    ""
  );
  return lines.join("\n");
}

// Read the same table that renderReport writes, or one of an earlier format that a published
// record holds. The CLI uses this to check a published record.
export function checkRecord(markdown: string): void {
  const lines = markdown.split(/\r?\n/);
  const inbox = readInboxRecord(markdown, validEvidence);
  if (markdown.includes("Inbox open R1 production record.") && inbox === undefined)
    throw new TimingError("Inbox open record lacks its joint event evidence.");
  const header = lines.findIndex(
    (line) => line.replaceAll(/\s*\|\s*/g, "|") === HEADER.replaceAll(/\s*\|\s*/g, "|")
  );
  if (header < 0) throw new TimingError("The record has no expert-path timing table.");
  const prelude = lines.slice(0, header);
  const markers = prelude
    .map((line) => line.trim())
    .filter((line) => line.startsWith(FORMAT_PREFIX));
  const version = /^Timing report format: (\d+)\.$/.exec(markers[0] ?? "")?.[1];
  const format = FORMATS.get(version);
  if (markers.length > 1 || (markers.length === 1 && version === undefined) || !format) {
    throw new TimingError("Unsupported timing report format.");
  }
  if (inbox !== undefined && version !== "7") {
    const named = version === undefined ? "a record with no format line" : `format ${version}`;
    throw new TimingError(`Inbox open R1 evidence belongs to format 7, not ${named}.`);
  }
  const listed = prelude.flatMap((line) => {
    const deployment = DEPLOYMENT_LINE.exec(line.trim());
    const server = deployment?.[1];
    const browser = deployment?.[2];
    return server === undefined || browser === undefined
      ? []
      : [perBuildLabel({ server, browser })];
  });
  const rows: CheckedRow[] = [];
  for (let i = header + 2; lines[i]?.trimStart().startsWith("|"); ++i) {
    const cells =
      lines[i]
        ?.split("|")
        .slice(1, -1)
        .map((value) => value.trim()) ?? [];
    const [title, part, label, build, span, n, median, p90, max, source, cause] = cells;
    const [step, rule] =
      Object.entries(format.steps).find(([, each]) => each.title === title) ?? [];
    const cohort = COHORTS.find((id) => cohortLabel(id) === label);
    const [from, to] = span?.split(" to ").map(timestamp) ?? [];
    if (
      cells.length !== 11 ||
      step === undefined ||
      rule === undefined ||
      cohort === undefined ||
      from === undefined ||
      to === undefined ||
      part === undefined ||
      build === undefined ||
      source === undefined ||
      !/^\d+$/.test(n ?? "")
    ) {
      throw new TimingError(`${rule?.title ?? "Timing table"}: invalid row.`);
    }
    const figure = (cell: string | undefined): Figure | undefined => {
      if (cell === DASH) return undefined;
      if (cell === OVER_BOUND_CELL) return OVER_BOUND;
      const atLeast = AT_LEAST_CELL.exec(cell ?? "")?.[1];
      if (atLeast !== undefined) return { atLeast: Number(atLeast) };
      return NUMBER_CELL.test(cell ?? "") ? Number(cell) : NaN;
    };
    // Only a row that can hold runs over the bound counts them, as a whole number at the end of
    // its source. A row without the phrase counts none.
    const runs = BOUND_RUNS_PATTERN.exec(source)?.[1];
    if (source.includes(BOUND_RUNS)) {
      if (runs === undefined)
        throw new TimingError(`${rule.title}: invalid count of runs over the ${BOUND} bound.`);
      if (!boundRows(rule.kind, part))
        throw new TimingError(
          `${rule.title}: the ${part} row cannot hold runs over the ${BOUND} bound.`
        );
    }
    rows.push({
      step,
      part,
      ...(inbox !== undefined && step === "inbox-open" ? { inboxR1: true as const } : {}),
      cohort,
      build,
      window: { from, to },
      count: Number(n),
      median: figure(median),
      p90: figure(p90),
      max: figure(max),
      overBound: runs === undefined ? undefined : Number(runs),
      source,
      cause: cause === DASH ? undefined : cause,
    });
  }
  validateRows(rows, format, listed);
  if (inbox !== undefined) validateInboxRows(rows as ReportRow[], inbox);
}
