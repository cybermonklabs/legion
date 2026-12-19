import { PRESS_LIMIT_MS, TIMING_MARK } from "../../web/src/lib/timing-contract";
import { collectDisplay, collectFirstScreens } from "./expert-path-browser";
import { collectDeliveryLogs, collectJournalDelivery, collectSend } from "./expert-path-delivery";
import { inboxWindowEnd, summarizeInbox } from "./expert-path-inbox-open";
import {
  DAY,
  fail,
  inWindow,
  namedPressLogWindow,
  type RequestRow,
  stamp,
  TimingError,
} from "./expert-path-inputs";
import {
  collectNamedPresses,
  collectRequestParts,
  ensurePressServerParts,
} from "./expert-path-presses";
import { formatReviewedCause, validateRows } from "./expert-path-record";
import {
  boundRows,
  CLOCK_UNKNOWN,
  COHORTS,
  type Cohort,
  type Collect,
  figureRank,
  type HasPart,
  type InboxEvent,
  type Inputs,
  MINIMUM,
  OVER_BOUND,
  PRIMARY,
  perBuildLabel,
  REQUEST_TIMING,
  type ReportRow,
  type RequestDelivery,
  rowKey,
  type Sample,
  type Selection,
  STEP_IDS,
  STEPS,
  type Step,
  type Summary,
  selectionAssets,
  selectionLabel,
  stepKind,
  UNATTRIBUTED_BUILD,
} from "./expert-path-schema";

interface Series {
  step: Step;
  part: string;
  build: string;
  samples: Sample[];
  window: Inputs["window"];
  source: string;
}

interface BuildShare {
  label: string;
  server: string | undefined;
  source: string;
}

function missingStep(step: Step, withRum: boolean): string {
  if (step === "delivery")
    return withRum
      ? "No Send-to-turn session-and-time estimate with matching browser, request and event IDs"
      : `No historical browser-to-accept measurement. The ${TIMING_MARK.send} mark and the Send request's message_id link the press to the request. The accept log's envoy_stored_at and plugin_receipt_to_accept_ms time parts of delivery. The relayedAt stamp measures a stage of reply display, not browser-to-accept.`;
  if (step === "display")
    return withRum
      ? "No valid publish, relay, round-trip and element draw in a RUM action"
      : `No historical publish, relay or draw stamp. The ${TIMING_MARK.display} RUM action adds these parts`;
  if (step.endsWith("first"))
    return withRum
      ? `No exact element draw in a ${TIMING_MARK.firstScreen} action`
      : `No historical navigation-to-draw mark. The ${TIMING_MARK.firstScreen} RUM action adds it`;
  if (withRum && step === "inbox-open") return "No observed draw in a valid Inbox open RUM action";
  return withRum
    ? "No exact request join with an observed draw in the named RUM actions"
    : "No historical browser clock for the press, request or visible result. Named RUM actions add these measurements";
}

// Serving spans prove coverage, not a line's build: draining requests can finish outside them.
// Unmapped margin requests can validate a press's browser timing but cannot supply server samples.
export function admittedRequests(
  input: Pick<Inputs, "requests" | "window" | "unmappedMarginRequests">,
  { deployments, podBuilds }: Selection
): { requests: RequestRow[]; unmappedMarginRequests: RequestRow[] } {
  const { requests, window, unmappedMarginRequests } = input;
  const kept: RequestRow[] = [];
  const marginRequests = [...(unmappedMarginRequests ?? [])];
  const requestWindow = namedPressLogWindow(window);
  for (const row of requests) {
    const { pod, at } = row;
    const server = pod === undefined ? undefined : podBuilds?.get(pod);
    if (
      pod === undefined ||
      podBuilds === undefined ||
      deployments.some((given) => given.server === server)
    ) {
      kept.push(row);
      continue;
    }
    if (!inWindow(at, window)) {
      if (server === undefined && row.requestId !== undefined && inWindow(at, requestWindow)) {
        marginRequests.push(row);
      }
      continue;
    }
    fail(
      server === undefined
        ? `A request at ${stamp(at)} came from pod ${pod}, which the deployment file's podBuilds does not name. Add that pod's server build from production's metadata.`
        : `A request at ${stamp(at)} came from pod ${pod}, which ran server build ${server}. The deployment file gives no deployment of that build.`
    );
  }
  return { requests: kept, unmappedMarginRequests: marginRequests };
}

// A post-roll step's window grows one completed UTC day at a time until the step's Whole step
// holds at least 20 events of each cohort, or the selected window ends. Every row of the step,
// in both cohorts and for each build, reads that one window.
function stepWindowEnd(whole: Series | undefined, input: Inputs): number {
  const { from, to } = whole?.window ?? input.window;
  if (whole === undefined || input.selection === undefined) return to;
  for (let day = from + DAY; day < to; day += DAY) {
    const before = whole.samples.filter((sample) => inWindow(sample.at, { from, to: day }));
    const configured = before.filter((sample) => sample.login === input.login);
    if (before.length >= MINIMUM && configured.length >= MINIMUM) return day;
  }
  return to;
}

function windowSamples(
  series: Series,
  cohort: Cohort,
  input: Inputs,
  stepEnd: number
): { sorted: Sample[]; window: Inputs["window"] } {
  const window = { from: series.window.from, to: Math.min(series.window.to, stepEnd) };
  const sorted = series.samples.filter(
    (sample) => inWindow(sample.at, window) && (cohort === "all" || sample.login === input.login)
  );
  // A run over the bound ranks above every measured one, whatever its `ms`.
  sorted.sort((a, b) => {
    const order = (a.overBound ? 1 : 0) - (b.overBound ? 1 : 0) || a.ms - b.ms || a.at - b.at;
    if (order) return order;
    const aRef = Array.isArray(a.evidence) ? a.evidence[0] : a.evidence;
    const bRef = Array.isArray(b.evidence) ? b.evidence[0] : b.evidence;
    return (aRef?.id ?? "").localeCompare(bRef?.id ?? "");
  });
  return { sorted, window };
}

function rankedRow(
  base: Omit<ReportRow, "count">,
  sorted: readonly Sample[],
  withRum: boolean
): ReportRow {
  const count = sorted.length;
  const row: ReportRow = { ...base, count };
  if (withRum && boundRows(stepKind(row.step), row.part)) {
    row.overBound = sorted.filter((sample) => sample.overBound).length;
  }
  if (sorted[0]?.requestTiming !== undefined) {
    let database = 0;
    let pool = 0;
    for (const { requestTiming = 0 } of sorted) {
      if (requestTiming & REQUEST_TIMING.database) ++database;
      if (requestTiming & REQUEST_TIMING.pool) ++pool;
    }
    row.requestCoverage = { database, pool };
  }
  if (count < MINIMUM) return row;
  const lo = sorted[Math.floor((count - 1) / 2)];
  const hi = sorted[Math.floor(count / 2)];
  const max = sorted[count - 1];
  const ranked = sorted[Math.ceil(0.9 * count) - 1];
  if (lo === undefined || hi === undefined || max === undefined || ranked === undefined) {
    throw new TimingError("Cannot rank timing samples.");
  }
  const meanWithBound = (lo.ms + PRESS_LIMIT_MS) / 2;
  return {
    ...row,
    // Floating-point rounding can make this mean reach the bound even when lo.ms is below it.
    median:
      lo.overBound || (hi.overBound && meanWithBound >= PRESS_LIMIT_MS)
        ? OVER_BOUND
        : hi.overBound
          ? { atLeast: meanWithBound }
          : lo.ms + (hi.ms - lo.ms) / 2,
    p90: ranked.overBound ? OVER_BOUND : ranked.ms,
    max: max.overBound ? OVER_BOUND : max.ms,
    rankedSample: (Array.isArray(ranked.evidence) ? ranked.evidence : [ranked.evidence]).map(
      ({ id, url }) => ({ id, url: url?.() })
    ),
  };
}

function buildShares(selection: Selection | undefined): BuildShare[] {
  if (selection === undefined || selection.deployments.length < 2) return [];
  return [
    ...selection.deployments.map((deployment) => ({
      label: perBuildLabel(deployment),
      server: deployment.server,
      source: "The row above, for the events and lines of this build alone",
    })),
    {
      label: UNATTRIBUTED_BUILD,
      server: undefined,
      source: "The row above, for the events and lines whose build cannot be read",
    },
  ];
}

function slow(row: ReportRow): boolean {
  return row.p90 !== undefined && figureRank(row.p90) > STEPS[row.step].target;
}

function summarize(
  groups: ReadonlyMap<string, Series>,
  input: Inputs,
  inboxEvents: readonly InboxEvent[]
): ReportRow[] {
  const reviewed = new Map(input.reviewed?.map((cause) => [cause.row, cause]));
  const withRum = input.selection !== undefined;
  const shares = buildShares(input.selection);
  const missingCauses: string[] = [];
  const rows: ReportRow[] = [];
  for (const step of STEP_IDS) {
    const { title, target } = STEPS[step];
    const series = [...groups.values()].filter((group) => group.step === step);
    const end =
      step === "inbox-open" && input.inboxRepair !== undefined
        ? inboxWindowEnd(inboxEvents, input.window, MINIMUM)
        : stepWindowEnd(
            series.find((group) => group.part === PRIMARY),
            input
          );
    for (const group of series) {
      for (const cohort of COHORTS) {
        const { sorted, window } = windowSamples(group, cohort, input, end);
        const base = {
          step,
          part: group.part,
          cohort,
          window,
          ...(step === "inbox-open" && input.inboxRepair !== undefined
            ? { inboxR1: true as const }
            : {}),
        };
        const row = rankedRow(
          { ...base, build: group.build, source: group.source },
          sorted,
          withRum
        );
        const split = shares.map(({ label, server, source }) =>
          rankedRow(
            { ...base, build: label, source },
            sorted.filter((sample) => sample.server === server),
            withRum
          )
        );
        rows.push(row, ...split);
        if (row.inboxR1 || row.rankedSample === undefined || !slow(row)) continue;
        const cause = reviewed.get(rowKey(row));
        const sample = row.rankedSample.map((ref) => ref.id).join(",");
        const linkedCause = cause?.sample === sample ? formatReviewedCause(cause) : undefined;
        if (linkedCause !== undefined) {
          row.cause = linkedCause;
          continue;
        }
        missingCauses.push(
          `${title}: p90 exceeds ${target} ms without a reviewed cause for ${rowKey(row)}. Ranked sample: ${sample}. ${row.rankedSample.flatMap((ref) => ref.url ?? []).join(" ")}`.trim()
        );
      }
    }
  }
  if (missingCauses.length > 0) throw new TimingError(missingCauses.join("\n"));
  validateRows(rows);
  return rows;
}

/** Requests must already pass deployment admission. */
export function makeAdmittedReport(input: Inputs, pairs: readonly RequestDelivery[]): Summary {
  const { selection } = input;
  const assets = selection === undefined ? undefined : selectionAssets(selection);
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
  const hasPart: HasPart = (step, part) => {
    for (const row of series.values()) {
      if (row.step === step && row.part === part) return true;
    }
    return false;
  };

  const primaryBuild = selection === undefined ? CLOCK_UNKNOWN : selectionLabel(selection);
  for (const step of STEP_IDS)
    collect(step, PRIMARY, primaryBuild, missingStep(step, selection !== undefined));

  const historicalAskAnswers = collectRequestParts(input, collect, hasPart);
  const deliveryLogs = collectDeliveryLogs(input, pairs, collect);
  const { deliveries, journal, transcript, transcriptHosts } = collectJournalDelivery(
    input,
    collect
  );
  const seenInbox = new Set<string>();
  const marks = input.marks.filter((mark) => {
    if (!inWindow(mark.at, input.window)) return false;
    if (mark.name === TIMING_MARK.inboxOpen && input.inboxRepair !== undefined) {
      if (seenInbox.has(mark.id)) return false;
      seenInbox.add(mark.id);
      return true;
    }
    return assets?.has(mark.build) === true;
  });
  const inboxEvents: InboxEvent[] = [];
  const namedPresses = collectNamedPresses(input, marks, collect, inboxEvents);
  ensurePressServerParts(input, collect, hasPart);
  const send = collectSend(input, marks, deliveries, collect);
  collectFirstScreens(input, marks, collect);
  const display = collectDisplay(input, marks, collect);
  const rows = summarize(series, input, inboxEvents);
  const inboxWindow =
    rows.find((row) => row.step === "inbox-open" && row.part === PRIMARY)?.window ?? input.window;

  return {
    rows,
    ...(input.inboxRepair === undefined
      ? {}
      : {
          inboxOpen: summarizeInbox(
            inboxEvents,
            input.inboxRepair,
            inboxWindow,
            MINIMUM,
            STEPS["inbox-open"].target
          ),
        }),
    coverage: {
      historicalAskAnswers,
      deliveryLogs,
      journal,
      transcript,
      transcriptHosts,
      namedPresses,
      send,
      display,
    },
  };
}
