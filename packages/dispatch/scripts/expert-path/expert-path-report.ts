import { PRESS_LIMIT_MS, TIMING_MARK } from "../../web/src/lib/timing-contract";
import { collectDisplay, collectFirstScreens } from "./expert-path-browser";
import {
  collectDeliveryLogs,
  collectJournalDelivery,
  collectSend,
  matchDeliveryRequests,
} from "./expert-path-delivery";
import { DAY, fail, inWindow, type RequestRow, stamp, TimingError } from "./expert-path-inputs";
import {
  collectNamedPresses,
  collectRequestParts,
  ensurePressServerParts,
} from "./expert-path-presses";
import { formatReviewedCause, validateRows } from "./expert-path-record";
import {
  CLOCK_UNKNOWN,
  COHORTS,
  type Cohort,
  type Collect,
  figureRank,
  type HasPart,
  holdsBoundRuns,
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
  selectionLabel,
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

// The serving spans prove coverage, not a line's build: requests draining at the boundary can
// finish outside them. A request from a pod whose build is missing refuses the record inside
// the selected window and is left out outside it. Single-deployment flags give no pod map.
function admittedRequests(input: Inputs, { deployments, podBuilds }: Selection): RequestRow[] {
  const kept: RequestRow[] = [];
  for (const row of input.requests) {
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
    if (!inWindow(at, input.window)) continue;
    fail(
      server === undefined
        ? `A request at ${stamp(at)} came from pod ${pod}, which the deployment file's podBuilds does not name. Add that pod's server build from production's metadata.`
        : `A request at ${stamp(at)} came from pod ${pod}, which ran server build ${server}. The deployment file gives no deployment of that build.`
    );
  }
  return kept;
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
): { row: ReportRow; p90Sample?: Sample } {
  const count = sorted.length;
  const row: ReportRow = { ...base, count };
  if (withRum && holdsBoundRuns(row.step, row.part)) {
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
  if (count < MINIMUM) return { row };
  const lo = sorted[Math.floor((count - 1) / 2)];
  const hi = sorted[Math.floor(count / 2)];
  const max = sorted[count - 1];
  const ranked = sorted[Math.ceil(0.9 * count) - 1];
  if (lo === undefined || hi === undefined || max === undefined || ranked === undefined) {
    throw new TimingError("Cannot rank timing samples.");
  }
  const meanWithBound = (lo.ms + PRESS_LIMIT_MS) / 2;
  return {
    row: {
      ...row,
      // A lower middle run over the bound makes the median over it. When only the upper middle
      // run is over the bound, the median is at least the mean of the measured lower middle run
      // and the bound, and it reads over the bound when that mean, as computed, is at least the
      // bound: a lower middle run at or above the bound, or one so close below it that the mean
      // rounds to the bound.
      median:
        lo.overBound || (hi.overBound && meanWithBound >= PRESS_LIMIT_MS)
          ? OVER_BOUND
          : hi.overBound
            ? { atLeast: meanWithBound }
            : lo.ms + (hi.ms - lo.ms) / 2,
      p90: ranked.overBound ? OVER_BOUND : ranked.ms,
      max: max.overBound ? OVER_BOUND : max.ms,
    },
    p90Sample: ranked,
  };
}

// With several deployments, each row is followed by its share of each build, and by the share
// whose build cannot be read: those rows split the row's samples, in its window. A step's cause
// is named once, on the row they split, also where only one build's share is over its target.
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

function ranked({ row, p90Sample }: { row: ReportRow; p90Sample?: Sample }): ReportRow {
  if (p90Sample !== undefined) {
    const { evidence } = p90Sample;
    row.rankedSample = (Array.isArray(evidence) ? evidence : [evidence]).map(({ id, url }) => ({
      id,
      url: url?.(),
    }));
  }
  return row;
}

function slow(row: ReportRow): boolean {
  return row.p90 !== undefined && figureRank(row.p90) > STEPS[row.step].target;
}

function summarize(groups: ReadonlyMap<string, Series>, input: Inputs): ReportRow[] {
  const reviewed = new Map(input.reviewed?.map((cause) => [cause.row, cause]));
  const withRum = input.selection !== undefined;
  const shares = buildShares(input.selection);
  const missingCauses: string[] = [];
  const rows: ReportRow[] = [];
  for (const step of STEP_IDS) {
    const { title, target } = STEPS[step];
    const series = [...groups.values()].filter((group) => group.step === step);
    const end = stepWindowEnd(
      series.find((group) => group.part === PRIMARY),
      input
    );
    for (const group of series) {
      for (const cohort of COHORTS) {
        const { sorted, window } = windowSamples(group, cohort, input, end);
        const base = { step, part: group.part, cohort, window };
        const row = ranked(
          rankedRow({ ...base, build: group.build, source: group.source }, sorted, withRum)
        );
        const split = shares.map(({ label, server, source }) =>
          ranked(
            rankedRow(
              { ...base, build: label, source },
              sorted.filter((sample) => sample.server === server),
              withRum
            )
          )
        );
        rows.push(row, ...split);
        const slowShares = split.filter(slow);
        if (row.rankedSample === undefined || (!slow(row) && slowShares.length === 0)) continue;
        const cause = reviewed.get(rowKey(row));
        const sample = row.rankedSample.map((ref) => ref.id).join(",");
        const linkedCause = cause?.sample === sample ? formatReviewedCause(cause) : undefined;
        if (linkedCause !== undefined) {
          row.cause = linkedCause;
          continue;
        }
        const over = slow(row)
          ? `p90 exceeds ${target} ms`
          : `the p90 of ${slowShares.map(({ build }) => build).join("; ")} exceeds ${target} ms`;
        const links = [row, ...slowShares].flatMap(({ rankedSample = [] }) =>
          rankedSample.flatMap((ref) => ref.url ?? [])
        );
        missingCauses.push(
          `${title}: ${over} without a reviewed cause for ${rowKey(row)}. Ranked sample: ${sample}. ${links.join(" ")}`.trim()
        );
      }
    }
  }
  if (missingCauses.length > 0) throw new TimingError(missingCauses.join("\n"));
  validateRows(rows);
  return rows;
}

/** `requestDeliveries` lets a historical read pass the pairs it matched while it scanned its log
 *  file. A post-roll read matches them here, from the lines left once lines of builds not given
 *  are refused. */
export function makeReport(input: Inputs, requestDeliveries?: readonly RequestDelivery[]): Summary {
  const { selection } = input;
  const scoped: Inputs =
    selection === undefined ? input : { ...input, requests: admittedRequests(input, selection) };
  const assets =
    selection === undefined
      ? undefined
      : new Set(selection.deployments.map(({ browser }) => browser));
  const pairs =
    requestDeliveries ??
    matchDeliveryRequests(scoped.requests, scoped.requestWindow ?? scoped.window, assets);
  const series = new Map<string, Series>();
  const collect: Collect = (step, part, build, source, sample, window = scoped.window) => {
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

  const historicalAskAnswers = collectRequestParts(scoped, collect, hasPart);
  const deliveryLogs = collectDeliveryLogs(scoped, pairs, collect);
  const { deliveries, journal, transcript, transcriptHosts } = collectJournalDelivery(
    scoped,
    collect
  );
  const marks = scoped.marks.filter(
    (mark) => assets?.has(mark.build) === true && inWindow(mark.at, scoped.window)
  );
  const namedPresses = collectNamedPresses(scoped, marks, collect);
  ensurePressServerParts(scoped, collect, hasPart);
  const send = collectSend(scoped, marks, deliveries, collect);
  collectFirstScreens(scoped, marks, collect);
  const display = collectDisplay(scoped, marks, collect);

  return {
    rows: summarize(series, scoped),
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
