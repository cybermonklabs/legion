import { dirname, resolve } from "node:path";
import { type InboxOpenMissedPaint, PRESS_LIMIT_MS } from "../../web/src/lib/timing-contract";
import {
  assetPattern,
  commitPattern,
  DAY,
  fail,
  inWindow,
  isInboxRumView,
  type Mark,
  parseJSON,
  record,
  stamp,
  TimingError,
  text,
  timestamp,
  type Window,
} from "./expert-path-inputs";
import type { Cohort, Figure, Selection } from "./expert-path-schema";

export const INBOX_DIAGNOSTICS = {
  "Press to request start": "requestStart",
  "Press to frame estimate": "estimate",
} as const;
export type InboxVerdict = "pass" | "miss" | "unknown" | "pending";
type Observation =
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
  p90: number | "over the bound" | undefined;
  max: number | "over the bound" | undefined;
}
export interface InboxEvent {
  id: string;
  at: number;
  configured: boolean;
  asset: string;
  provenance: "repaired" | "pre-repair" | "unknown";
  observation: Observation;
  ms?: number | undefined;
  support: "supported" | "unsupported" | "unknown";
  browser: string;
  hasServer: boolean;
  serverPart?: string | undefined;
  /** A missing observation's page record of why its mark ended at an estimate. Only its lower
   *  bound decides anything (`aboveByLowerBound`). */
  missedPaint?: InboxOpenMissedPaint;
}
export interface InboxCohort {
  total: number;
  judged: number;
  native: number;
  bound: number;
  /** Missing observations counted above the target by their lower bound, never as a time. */
  byLowerBound: number;
  /** Eligible opens whose reader scrolled before completion, which keep unknown time. */
  readerScroll: number;
  preRepair: number;
  uncertain: number;
  unknownTime: number;
  missing: number;
  unsupported: number;
  unusable: number;
  withoutServer: number;
  unexplainedBounds: number;
  ownerListReads: number;
  measuredP90?: number | "over the bound" | undefined;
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

export function inboxProvenance(repair: InboxRepair, asset: string): InboxEvent["provenance"] {
  const entry = repair.assets.find(({ browser }) => browser === asset);
  return entry?.containsRepair === true
    ? "repaired"
    : entry?.containsRepair === false
      ? "pre-repair"
      : "unknown";
}

export function exactBoundObservation(proof: BoundEvidence | undefined): boolean {
  return (
    proof?.classification === "missing-observation" &&
    proof.visibleBeforeBound === true &&
    typeof proof.visibleAtMs === "number" &&
    Number.isFinite(proof.visibleAtMs) &&
    proof.visibleAtMs >= 0 &&
    proof.visibleAtMs < PRESS_LIMIT_MS &&
    typeof proof.evidence === "string" &&
    proof.evidence.startsWith("https://")
  );
}

export function validInboxTiming(mark: Mark): boolean {
  const { elapsed, pressToMark, render, renderBound } = mark;
  if (!isInboxRumView(mark.view) || pressToMark === undefined) return false;
  const draw =
    mark.overBound === true
      ? pressToMark >= PRESS_LIMIT_MS
      : elapsed !== undefined &&
        elapsed > 0 &&
        elapsed <= pressToMark &&
        pressToMark < PRESS_LIMIT_MS &&
        (render === "element" ||
          (render === "frame_bound" && (renderBound === undefined || renderBound <= elapsed)));
  const request =
    mark.requestlessInbox === true ||
    (mark.requestRoute !== undefined &&
      (mark.requestPending === true
        ? mark.overBound === true
        : mark.requestMs === undefined || (mark.requestMs > 0 && mark.requestMs <= pressToMark)));
  return draw && request;
}

export function inboxEvent(
  mark: Mark,
  repair: InboxRepair,
  login: string,
  hasServer: boolean,
  serverPart?: string
): InboxEvent {
  const exact = repair.bounds.find(({ event }) => event === mark.id);
  const observation: Observation = !validInboxTiming(mark)
    ? "unusable"
    : mark.overBound
      ? exactBoundObservation(exact)
        ? "visible-before-bound"
        : "bound"
      : mark.render === "element"
        ? "native"
        : mark.elementTiming === "unsupported"
          ? "unsupported"
          : "missing";
  return {
    id: mark.id,
    at: mark.at,
    configured: mark.login === login,
    asset: mark.build,
    provenance: mark.assetIdentityUnknown ? "unknown" : inboxProvenance(repair, mark.build),
    observation,
    ...(observation === "native" ? { ms: mark.elapsed } : {}),
    support: mark.elementTiming ?? "unknown",
    browser: mark.browser ?? "unknown",
    hasServer,
    ...(hasServer && serverPart !== undefined ? { serverPart } : {}),
    ...(observation === "missing" && mark.missedPaint !== undefined
      ? { missedPaint: mark.missedPaint }
      : {}),
  };
}

export function inboxJudged(event: InboxEvent): boolean {
  return (
    event.provenance === "repaired" &&
    (event.observation === "native" || event.observation === "bound")
  );
}

/** Whether a missing observation's page recorded that a hold kept part of its result from being
 *  shown until past `target`: its open is then above the target, though its time stays unknown. */
export function aboveByLowerBound(event: InboxEvent, target: number): boolean {
  const bound = event.missedPaint?.lower_bound;
  return bound?.kept_view === true && bound.ms > target;
}

function time(event: InboxEvent, unknown: number): number {
  return event.observation === "native"
    ? (event.ms ?? unknown)
    : event.observation === "bound"
      ? Infinity
      : unknown;
}
function percentile(values: number[]): number | undefined {
  values.sort((a, b) => a - b);
  return values[Math.ceil(0.9 * values.length) - 1];
}
function reported(value: number | undefined): number | "unbounded" | undefined {
  return value === Infinity ? "unbounded" : value;
}
function measured(events: readonly InboxEvent[], minimum: number): ClientFigures {
  const values = events
    .filter(inboxJudged)
    .map((event) => time(event, Infinity))
    .sort((a, b) => a - b);
  const count = values.length;
  if (count < minimum || count === 0)
    return { count, median: undefined, p90: undefined, max: undefined };
  const lo = values[Math.floor((count - 1) / 2)];
  const hi = values[Math.floor(count / 2)];
  const ranked = values[Math.ceil(0.9 * count) - 1];
  const max = values[count - 1];
  if (lo === undefined || hi === undefined || ranked === undefined || max === undefined)
    fail("Cannot rank Inbox client readings.");
  const meanWithBound = (lo + PRESS_LIMIT_MS) / 2;
  return {
    count,
    median:
      lo === Infinity || (hi === Infinity && meanWithBound >= PRESS_LIMIT_MS)
        ? "over the bound"
        : hi === Infinity
          ? { atLeast: meanWithBound }
          : lo + (hi - lo) / 2,
    p90: ranked === Infinity ? "over the bound" : ranked,
    max: max === Infinity ? "over the bound" : max,
  };
}

function thresholdExtremeP90(
  events: readonly InboxEvent[],
  favourable: boolean,
  target: number
): number | undefined {
  const unknown = favourable ? 0 : Infinity;
  const values: number[] = [];
  for (const event of events) {
    if (event.provenance === "pre-repair") continue;
    // Above the target with no time: only its side of the target reaches the p90.
    const value = aboveByLowerBound(event, target) ? Infinity : time(event, unknown);
    if (event.provenance === "repaired" || value <= target === favourable) values.push(value);
  }
  return percentile(values);
}

export function judgeInboxCohort(
  events: readonly InboxEvent[],
  repair: InboxRepair,
  cohort: Cohort,
  minimum: number,
  target: number
): InboxCohort {
  const eligible = events.filter((event) => event.provenance !== "pre-repair");
  const known = events.filter(inboxJudged);
  const native = known.filter((event) => event.observation === "native").length;
  const lower = thresholdExtremeP90(eligible, true, target);
  const upper = thresholdExtremeP90(eligible, false, target);
  const verdict: InboxVerdict =
    known.length < minimum || native === 0
      ? "pending"
      : upper !== undefined && upper <= target
        ? "pass"
        : lower !== undefined && lower > target
          ? "miss"
          : "unknown";
  const unexplainedBounds = eligible.filter(
    (event) =>
      event.observation === "bound" &&
      !repair.bounds.some((proof) => proof.event === event.id && proof.classification !== "unknown")
  ).length;
  const ownerListReads = eligible.filter(
    (event) =>
      event.hasServer &&
      ["/api/v1/issues/{key}/comments", "/api/v1/artifacts/{id}/comments"].includes(
        event.serverPart?.replace("Server GET ", "") ?? ""
      )
  ).length;
  const external = repair.external.some(
    (cause) => cause.cohort === cohort && cause.kind === "external-latency"
  );
  const speed =
    unexplainedBounds > 0 || ownerListReads > 0
      ? "pending"
      : verdict === "miss" && external
        ? "external"
        : verdict;
  const count = (kind: Observation) =>
    eligible.filter((event) => event.observation === kind).length;
  return {
    total: events.length,
    judged: known.length,
    native,
    bound: known.length - native,
    byLowerBound: eligible.filter((event) => aboveByLowerBound(event, target)).length,
    readerScroll: eligible.filter((event) => event.missedPaint?.reader_scroll !== undefined).length,
    preRepair: events.length - eligible.length,
    uncertain: eligible.filter((event) => event.provenance === "unknown").length,
    unknownTime: eligible.filter(
      (event) => event.observation !== "native" && event.observation !== "bound"
    ).length,
    missing: count("missing"),
    unsupported: count("unsupported"),
    unusable: count("unusable"),
    withoutServer: eligible.filter((event) => event.provenance === "repaired" && !event.hasServer)
      .length,
    unexplainedBounds,
    ownerListReads,
    measuredP90: measured(events, minimum).p90,
    favourableP90: reported(lower),
    unfavourableP90: reported(upper),
    verdict,
    speed,
  };
}

export function summarizeInbox(
  events: readonly InboxEvent[],
  repair: InboxRepair,
  window: Window,
  minimum: number,
  target: number
): InboxReport {
  const inScope = events.filter((event) => inWindow(event.at, window));
  const cohorts = {
    configured: judgeInboxCohort(
      inScope.filter((event) => event.configured),
      repair,
      "configured",
      minimum,
      target
    ),
    all: judgeInboxCohort(inScope, repair, "all", minimum, target),
  };
  const assets = [
    ...new Set(
      inScope.filter((event) => event.provenance === "repaired").map((event) => event.asset)
    ),
  ]
    .sort()
    .map((browser) => {
      const own = inScope.filter((event) => event.asset === browser);
      return {
        browser,
        ...measured(own, minimum),
        cohorts: {
          configured: measured(
            own.filter((event) => event.configured),
            minimum
          ),
          all: measured(own, minimum),
        },
      };
    });
  const browserCounts = new Map<string, { browser: string; support: string; count: number }>();
  for (const event of inScope) {
    const key = `${event.browser}\n${event.support}`;
    const count = browserCounts.get(key);
    if (count === undefined)
      browserCounts.set(key, { browser: event.browser, support: event.support, count: 1 });
    else ++count.count;
  }
  return {
    repair,
    window,
    events: inScope,
    cohorts,
    assets,
    browsers: [...browserCounts.values()],
  };
}

export function inboxWindowEnd(
  events: readonly InboxEvent[],
  window: Window,
  minimum: number
): number {
  for (let end = window.from + DAY; end < window.to; end += DAY) {
    const judged = events.filter(
      (event) => event.at < end && event.at >= window.from && inboxJudged(event)
    );
    if (judged.length >= minimum && judged.filter((event) => event.configured).length >= minimum)
      return end;
  }
  return window.to;
}

export async function readInboxRepair(
  path: string,
  load: (path: string, name: string) => Promise<string>,
  evidence: (url: string) => boolean,
  ancestor: (base: string, commit: string) => Promise<boolean | undefined>
): Promise<InboxRepair> {
  const raw = record(
    parseJSON(await load(path, "the Inbox repair manifest"), "The Inbox repair manifest")
  );
  const url = (value: unknown) =>
    typeof value === "string" && evidence(value)
      ? value
      : fail("Inbox repair evidence needs an HTTPS source link.");
  const description = (value: unknown) =>
    typeof value === "string" && value.trim() !== "" && !/[\r\n]/.test(value)
      ? value
      : fail("Inbox repair evidence needs a nonempty one-line description.");
  const commit = text(raw?.commit, commitPattern) ?? fail("Inbox repair needs its repair commit.");
  const since = timestamp(raw?.since);
  if (since === undefined)
    fail("Inbox repair needs since as its first serving-throughout UTC timestamp.");
  const cause = record(raw?.cause);
  if (
    raw === undefined ||
    !Array.isArray(raw.assets) ||
    !Array.isArray(raw.previous) ||
    !Array.isArray(raw.bounds) ||
    !Array.isArray(raw.external)
  )
    fail("Inbox repair needs assets, previous, bounds and external lists.");
  const seen = new Set<string>();
  const assets: ClientAsset[] = [];
  for (const entry of raw.assets) {
    const asset = record(entry);
    const browser =
      text(asset?.browser, assetPattern) ??
      fail("Inbox client provenance needs an exact browser asset.");
    if (seen.has(browser)) fail("Inbox client provenance names an asset twice.");
    seen.add(browser);
    const buildCommit = text(asset?.commit, commitPattern);
    const buildRecordSha256 = text(asset?.buildRecordSha256, /^[0-9a-f]{64}$/);
    const buildEvidence =
      typeof asset?.buildEvidence === "string" && evidence(asset.buildEvidence)
        ? asset.buildEvidence
        : undefined;
    let containsRepair: boolean | undefined;
    if (
      buildCommit &&
      buildRecordSha256 &&
      buildEvidence &&
      typeof asset?.buildRecord === "string"
    ) {
      try {
        const content = await load(
          resolve(dirname(path), asset.buildRecord),
          "the independent client build record"
        );
        const digest = new Bun.CryptoHasher("sha256").update(content).digest("hex");
        const proof = record(parseJSON(content, "The independent client build record"));
        const members = Array.isArray(proof?.assets) ? proof.assets.map(record) : [];
        const exact = members.filter((item) => item?.path === browser);
        if (
          digest === buildRecordSha256 &&
          proof?.commit === buildCommit &&
          exact.length === 1 &&
          text(exact[0]?.sha256, /^[0-9a-f]{64}$/)
        )
          containsRepair = await ancestor(commit, buildCommit);
      } catch (error) {
        if (!(error instanceof TimingError)) throw error;
      }
    }
    assets.push({ browser, commit: buildCommit, buildRecordSha256, buildEvidence, containsRepair });
  }
  const previous = raw.previous.map((entry): EarlierWindow => {
    const row = record(entry);
    const repair = text(row?.repair, commitPattern);
    const from = timestamp(row?.from);
    const to = timestamp(row?.to);
    if (
      !repair ||
      repair === commit ||
      from === undefined ||
      to === undefined ||
      to <= from ||
      to > since ||
      !["miss", "unknown", "pending"].includes(String(row?.verdict))
    )
      fail(
        "An earlier Inbox window needs a different repair, its original UTC interval and failed or unknown verdict."
      );
    return { repair, from, to, verdict: String(row?.verdict), record: url(row?.record) };
  });
  for (let i = 1; i < previous.length; ++i)
    if ((previous[i - 1]?.to ?? Infinity) > (previous[i]?.from ?? -Infinity))
      fail("Earlier Inbox windows must remain in chronological order.");
  const bounds = raw.bounds.flatMap((entry): BoundEvidence[] => {
    const row = record(entry);
    if (
      !row ||
      !["late-content", "missing-observation", "unknown"].includes(String(row.classification))
    )
      fail(
        "A bound classification needs exact late-content, missing-observation or unknown evidence."
      );
    if (typeof row.evidence !== "string" || !evidence(row.evidence)) return [];
    return [
      {
        event: description(row.event),
        classification: String(row.classification),
        visibleBeforeBound: row.visibleBeforeBound === true,
        visibleAtMs: typeof row.visibleAtMs === "number" ? row.visibleAtMs : undefined,
        evidence: row.evidence,
      },
    ];
  });
  if (new Set(bounds.map((row) => row.event)).size !== bounds.length)
    fail("A bound event has more than one classification.");
  const external = raw.external.map((entry): ExternalCause => {
    const row = record(entry);
    if (
      !row ||
      !["configured", "all"].includes(String(row.cohort)) ||
      row.kind !== "external-latency"
    )
      fail(
        "An external Inbox alternative needs its own cohort and an external latency cause, never a measurement limitation."
      );
    return {
      cohort: String(row.cohort),
      kind: "external-latency",
      cause: description(row.cause),
      owner: description(row.owner),
      evidence: url(row.evidence),
      whyUnchangeable: description(row.whyUnchangeable),
      unchangeableEvidence: url(row.unchangeableEvidence),
    };
  });
  return {
    commit,
    since,
    proof: url(raw.proof),
    cause: {
      record: url(cause?.record),
      cause: description(cause?.cause),
      evidence: url(cause?.evidence),
    },
    assets,
    previous,
    bounds,
    external,
  };
}

export async function qualifyInboxServers(
  repair: InboxRepair,
  selection: Selection,
  window: Window,
  ancestor: (base: string, commit: string) => Promise<boolean | undefined>
): Promise<void> {
  for (const deployment of selection.deployments) {
    if (deployment.since >= window.to || (deployment.until ?? Infinity) <= window.from) continue;
    if ((await ancestor(repair.commit, deployment.server)) !== true)
      fail(
        `Cannot prove server build ${deployment.server} served the Inbox repair throughout ${stamp(window.from)} to ${stamp(window.to)}.`
      );
  }
}
