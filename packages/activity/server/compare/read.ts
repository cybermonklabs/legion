import { canonicalCost } from "../../shared/canonical-cost";
import { ExactMs, nanosPerMs, utcNanos } from "../../shared/experiment-window";
import type { IssueSamples } from "./issues";
import {
  type Comparison,
  type ComparisonDurationsNs,
  type ComparisonRequest,
  checkRequest,
  compare,
  type Design,
  design,
  type MeasureResult,
  type Method,
  type NativeCost,
  notFinite,
  quartersOf,
  type RouteNumber,
  reasonOf,
  reasonText,
  requiredParts,
  rfc3339,
  type Selection,
  type SelectionRequest,
  type WindowNumbers,
} from "./method";

/**
 * One source of the item answer (API design, `sources`): when the server read the store for it,
 * the newest publication it read for the window, the instant of that publication, and why it is
 * behind.
 */
export interface ItemSource {
  observed_at: string | null;
  version: string | null;
  published_at: string | null;
  reason: string | null;
}

/**
 * The item answer's sources: the five of its contract, and any other it sends. The comparison reads
 * the session records, the model calls and the experiment's record, and passes each source on as
 * it came.
 */
export interface ItemSources {
  sessions: ItemSource;
  calls: ItemSource;
  merges: ItemSource;
  grades: ItemSource;
  record: ItemSource;
  [source: string]: ItemSource;
}

export interface PartReason {
  part: string;
  reason: string;
}

/**
 * The parts of a time split, in ms, by name. The item route gives the parts of `requiredParts`,
 * each null when it is unknown, with its reason in the `parts_unknown` beside these parts. The
 * answer shows each of these parts, also one that the item route leaves out, and each other part
 * that the route gives.
 */
export interface ItemParts {
  work: number | ExactMs | null;
  [part: string]: number | ExactMs | null;
}

/**
 * One tool class as the item route gives it: `ms` is the open time of its calls; `work_ms` is its
 * share of the tool work, null with `tools_work_unknown` when the session hours do not give it. A
 * null `ms` or `starts` has its reason in `tools_unknown`: the class is listed so that its share
 * measure stays, while its numbers are not known.
 */
export interface ToolTime {
  class: string;
  ms: number | ExactMs | null;
  work_ms: number | ExactMs | null;
  starts: number | null;
}

/**
 * One tool class as the answer shows it: each number as the item route gives it, or null when it
 * is not a finite number, with its reason in `tools_unknown` for `ms` and `starts`, and in
 * `tools_work_unknown` for `work_ms`.
 */
export interface ToolAnswer {
  class: string;
  ms: number | ExactMs | null;
  work_ms: number | ExactMs | null;
  starts: number | null;
}

/**
 * The members of the experiment item route's answer that the comparison reads (API design, "The
 * experiment routes: the agreed contract" and "The comparison").
 */
export interface ItemNumbers {
  /** The grader's counts over the window: each its `added` and the reason it is null. */
  proofs: {
    points: { added: number | null; reason: string | null };
    functions: { added: number | null; reason: string | null };
  };
  /** The merged pull requests of the experiment's repositories over the window, and why unknown. */
  merged_pulls: { merges: number | null; reason: string | null };
  total: {
    open_ms: number | ExactMs | null;
    open_ms_unknown: string | null;
    parts: ItemParts;
    parts_unknown: PartReason[];
    parts_may_include: PartReason[];
    /** `tools_unknown` says when the list misses some sessions' calls. */
    tools: ToolTime[];
    tools_unknown: string | null;
    tools_work_unknown: string | null;
  };
  roles: { role: string; parts: ItemParts; parts_unknown: PartReason[] }[];
  cost: {
    usd: number | null;
    usd_unknown: string | null;
    /** Optional decimal text of the same amount rounded to six places for display. */
    usd_decimal?: string;
    /**
     * The cost as the native Experiment read computed it, from a reader in the same process. The
     * item route never sends it. The measures use its micro-dollars or its reason, and the answer
     * shows `usd` as given.
     */
    canonical?: NativeCost;
  };
  sources: ItemSources;
  /**
   * The window the item route read, as its answer's `window` gives it: the requested window, less
   * any part the read model does not hold.
   */
  window?: { from: string; to: string };
  issues?: IssueSamples;
  /** Internal durations from a reader in this process. The item answer shows milliseconds. */
  durationsNs?: ComparisonDurationsNs;
}

/** Reads the item route for one experiment value (`<KEY>/experiment:<id>` or `<id>`) and window. */
export type ReadItem = (ref: string, from: number, to: number) => Promise<ItemNumbers>;

/**
 * One role's work in a window, from the item route's `roles[]` (API design, "The comparison"):
 * `work_ms` is the role's part `work`, and `work_ms_reason` names why it is unknown or was read
 * short, as `work_ms_reason` does for the window's work.
 */
export interface RoleAnswer {
  role: string;
  work_ms: number | ExactMs | null;
  work_ms_reason: string | null;
}

/**
 * One window's numbers and the inputs of its shares, as the item route gives them for the same
 * experiment and hours, with the window's own sources (API design, "The comparison"). Each
 * `*_reason` beside a number is null when its number is known and its source was read through the
 * window's end; otherwise it holds each reason: first the source's short read, then the item
 * route's reason when the number is null. `open_ms_reason`, `parts_reason` and `tools_reason` name
 * only a source read to an earlier time: the reason of a null agent time, a null part or a null
 * tool number stays in `open_ms_unknown`, `parts_unknown`, `tools_unknown` and
 * `tools_work_unknown`. `parts_unknown` gives each null part of `parts` with its reason.
 * `tools_unknown` gives the route's reason why the tool list is not complete, then the reason of
 * each null `ms` and `starts`, in the order of the tools. `tools_work_unknown` gives the route's
 * reason why the tool work by class is not known, then the reason of each `work_ms` that is not a
 * finite number and, when the route gives no such reason, of each that is null or left out.
 * `roles` gives each role's work.
 */
export interface WindowAnswer {
  from: string;
  to: string;
  points: number | null;
  points_reason: string | null;
  functions: number | null;
  functions_reason: string | null;
  merges: number | null;
  merges_reason: string | null;
  work_ms: number | ExactMs | null;
  work_ms_reason: string | null;
  usd: number | null;
  usd_reason: string | null;
  open_ms: number | ExactMs | null;
  open_ms_unknown: string | null;
  open_ms_reason: string | null;
  parts: ItemParts;
  parts_unknown: PartReason[];
  parts_reason: string | null;
  parts_may_include: PartReason[];
  tools: ToolAnswer[];
  tools_unknown: string | null;
  tools_work_unknown: string | null;
  tools_reason: string | null;
  roles: RoleAnswer[];
  sources: ItemSources;
}

/** A period has the members of its selection's whole window. */
export type PeriodAnswer = WindowAnswer;

export interface SelectionAnswer extends WindowAnswer {
  experiment: string;
  periods: PeriodAnswer[];
}

export interface ComparisonAnswer {
  method: Method;
  form: Comparison["form"];
  change_at: string | null;
  selections: [SelectionAnswer, SelectionAnswer];
  measures: MeasureResult[];
}

/**
 * A reason as the item route gives it: empty text, text of spaces only, and anything other than text
 * are no reason (framework, "The verdict").
 */
const given = (reason: unknown): string | null =>
  typeof reason === "string" && reason.trim() !== "" ? reason : null;

/** A quarter of a millisecond in nanoseconds: each bound of a selection or a period is a multiple. */
const quarterMsNs = nanosPerMs / 4n;

/**
 * Why a source does not cover a window: it was never read, its time of reading is missing or is not
 * a time, or it was read before the window's end. A source read at or after the window's end covers
 * it, however old. The time is read by `utcNanos`, the routes' one parser, so that the comparison
 * accepts exactly the times that the routes accept. The end can fall inside a millisecond, so the
 * two instants are compared in nanoseconds.
 */
function behind(source: ItemSource | undefined, to: number, what: string): string | null {
  const at = source?.observed_at;
  const read = typeof at === "string" ? utcNanos(at) : null;
  if (typeof read === "bigint" && read >= BigInt(4 * to) * quarterMsNs) return null;
  const state =
    at === null
      ? "are never read"
      : at === undefined
        ? "come with no time of reading"
        : typeof read !== "bigint"
          ? `come with a time of reading that is not a time, ${JSON.stringify(at)}`
          : `are read only through ${at}`;
  const note = given(source?.reason);
  return `The ${what} ${state}${note === null ? "" : `: ${note}`}.`;
}

/**
 * A number as the item route gives it, for `what`: known when it is a finite number or an exact
 * duration from a reader in this process; else null. Given as null or left out, its reason is the
 * route's reason, or a fixed text when the route gives none; given as any other value, such as
 * Infinity, a text or true, its reason is `notFinite` (framework, "The verdict").
 */
function routeNumber(n: unknown, reason: string | null | undefined, what: string): RouteNumber {
  if (typeof n === "number" && Number.isFinite(n)) return { value: n, unknown: null };
  if (n instanceof ExactMs) return { value: n.ms, unknown: null };
  if (n !== null && n !== undefined)
    return {
      value: null,
      unknown: notFinite(what, n),
    };
  return {
    value: null,
    unknown: given(reason) ?? `The item route gives no ${what} and no reason.`,
  };
}

/**
 * A known duration as the answer shows it: the item's exact duration where it gave one, so the
 * comparison sends the same decimal as the item route (API design, "Duration numbers").
 */
const shownMs = (sent: unknown, n: RouteNumber) =>
  n.value !== null && sent instanceof ExactMs ? sent : n.value;

/** A tool flag of the item route: null, its reason, or `fixed` when it is set with no reason. */
const flag = (reason: string | null | undefined, fixed: string) =>
  reason === null || reason === undefined ? null : (given(reason) ?? fixed);

/** The texts of `reasons` that are not null, each once, in order, as one text; null if none. */
function joined(reasons: (string | null)[]): string | null {
  const texts = [...new Set(reasons.filter((r): r is string => r !== null))];
  return texts.length === 0 ? null : reasonText(texts);
}

/**
 * One window of the item answer, read once: its numbers for the measures and its numbers as the
 * answer shows them. The cost is rounded once for display and comparison. The native Experiment
 * read supplies the amount for the measures or the reason it is unknown. The comparison shows
 * that cost as the item route gives it. Other finite numbers stay as read. An unknown number is
 * null with the item's reason, or a fixed explanation when the item gives no reason.
 * The comparison also gives a reason when a source was read short. Session records give agent
 * time open, the parts, the tools and each role's work. Model calls give the cost. The
 * experiment's record gives the grader's counts. Each part of `requiredParts` is there, and each
 * other part that the route gives as its own member. A note of the item route beside a known
 * number is not its reason; the answer still shows the agent time's note in `open_ms_unknown`, as
 * the route sends it. Each tool number that is not a finite number is null, never 0: a null `ms`
 * or `starts` makes the tool list unknown, and a class's unknown tool work leaves the classes' sum
 * unknown, so no tool share is known. A tool flag that the route sets with an empty reason gets a
 * fixed text.
 */
function windowOf(answer: ItemNumbers, from: number, to: number) {
  const { proofs, total, cost, sources } = answer;
  // API design, "The comparison": "Each number of a selection or a period is the item route's
  // number for the same experiment and window", so a window the item route read only in part is
  // labelled with the bounds it read, not the requested ones.
  const bound = (read: string | undefined, ms: number) => {
    const ns = read === undefined ? null : utcNanos(read);
    return typeof ns === "bigint" && ns !== BigInt(4 * ms) * quarterMsNs
      ? rfc3339(Number(ns / quarterMsNs) / 4)
      : rfc3339(ms);
  };
  const sessions = behind(sources.sessions, to, "session records");
  const calls = behind(sources.calls, to, "model calls");
  const record = behind(sources.record, to, "record readings");
  const mergeFacts = behind(sources.merges, to, "merge facts");
  const partReason = (part: string) => total.parts_unknown.find((u) => u.part === part)?.reason;
  const partOf = (part: string) =>
    Object.hasOwn(total.parts, part) ? total.parts[part] : undefined;
  const work = routeNumber(partOf("work"), partReason("work"), "agent work");
  const names = [...new Set([...requiredParts, ...Object.keys(total.parts)])];
  const parts = names.map((part): [string, RouteNumber] => [
    part,
    part === "work"
      ? work
      : routeNumber(partOf(part), partReason(part), `time for the part ${part}`),
  ]);
  const roles = answer.roles.map((r): [string, RouteNumber] => [
    r.role,
    routeNumber(
      r.parts.work,
      r.parts_unknown.find((u) => u.part === "work")?.reason,
      `work for the role ${r.role}`
    ),
  ]);
  const tools = total.tools.map((sent) => ({
    sent,
    ms: routeNumber(sent.ms, total.tools_unknown, `tool ms for the class ${sent.class}`),
    starts: routeNumber(
      sent.starts,
      total.tools_unknown,
      `tool starts for the class ${sent.class}`
    ),
    work: routeNumber(sent.work_ms, null, `tool work for the class ${sent.class}`),
  }));
  const toolsUnknown = joined([
    flag(total.tools_unknown, "The item route gives no complete tool list and no reason."),
    ...tools.flatMap((t) => [t.ms.unknown, t.starts.unknown]),
  ]);
  const workUnknown = flag(
    total.tools_work_unknown,
    "The item route gives no tool work by class and no reason."
  );
  // The route's reason covers a `work_ms` that it gives as null or leaves out, not another value.
  const toolWorkUnknown = joined([
    workUnknown,
    ...tools.map(({ sent, work }) => {
      const left = sent.work_ms === null || sent.work_ms === undefined;
      return left && workUnknown !== null ? null : work.unknown;
    }),
  ]);
  const usd = routeNumber(cost.usd, cost.usd_unknown, "model cost");
  const native = cost.canonical;
  const rounded =
    native === undefined && usd.value !== null
      ? canonicalCost(usd.value, cost.usd_decimal)
      : undefined;
  const measuredUsd: RouteNumber =
    native !== undefined && native.micros === null ? { value: null, unknown: native.reason } : usd;
  const measured: WindowNumbers = {
    from,
    to,
    points: {
      ...routeNumber(proofs.points.added, proofs.points.reason, "the grader's point theorems"),
      short: record,
    },
    functions: {
      ...routeNumber(
        proofs.functions.added,
        proofs.functions.reason,
        "the grader's proved functions"
      ),
      short: record,
    },
    merges: {
      ...routeNumber(
        answer.merged_pulls.merges,
        answer.merged_pulls.reason,
        "merged pull requests"
      ),
      short: mergeFacts,
    },
    usd: {
      ...measuredUsd,
      short: calls,
      canonical: native ?? rounded,
    },
    openMs: {
      ...routeNumber(total.open_ms, total.open_ms_unknown, "agent time"),
      short: sessions,
    },
    parts: { ms: new Map(parts), short: sessions },
    tools: {
      ms: new Map(tools.map(({ sent, work }) => [sent.class, work.value ?? 0])),
      unknown: toolsUnknown ?? toolWorkUnknown,
      short: sessions,
    },
    roleWork: { ms: new Map(roles), short: sessions },
    durationsNs: answer.durationsNs,
  };
  const shown: WindowAnswer = {
    from: bound(answer.window?.from, from),
    to: bound(answer.window?.to, to),
    points: measured.points.value,
    points_reason: reasonOf(measured.points, "the grader's point theorems"),
    functions: measured.functions.value,
    functions_reason: reasonOf(measured.functions, "the grader's proved functions"),
    merges: measured.merges.value,
    merges_reason: reasonOf(measured.merges, "merged pull requests"),
    work_ms: shownMs(partOf("work"), work),
    work_ms_reason: reasonOf({ ...work, short: sessions }, "agent work"),
    usd: rounded?.displayed ?? usd.value,
    usd_reason: reasonOf(measured.usd, "model cost"),
    open_ms: shownMs(total.open_ms, measured.openMs),
    open_ms_unknown:
      measured.openMs.value === null ? measured.openMs.unknown : given(total.open_ms_unknown),
    open_ms_reason: sessions,
    parts: {
      work: shownMs(partOf("work"), work),
      ...Object.fromEntries(parts.map(([part, n]) => [part, shownMs(partOf(part), n)])),
    },
    parts_unknown: parts.flatMap(([part, n]) =>
      n.unknown === null ? [] : [{ part, reason: n.unknown }]
    ),
    parts_reason: sessions,
    parts_may_include: total.parts_may_include.filter(
      ({ part }) => typeof measured.parts.ms.get(part)?.value === "number"
    ),
    tools: tools.map(({ sent, ms, work, starts }) => ({
      ...sent,
      ms: shownMs(sent.ms, ms),
      work_ms: shownMs(sent.work_ms, work),
      starts: starts.value,
    })),
    tools_unknown: toolsUnknown,
    tools_work_unknown: toolWorkUnknown,
    tools_reason: sessions,
    roles: roles.map(([role, n], i) => ({
      role,
      work_ms: shownMs(answer.roles[i]?.parts.work, n),
      work_ms_reason: reasonOf({ ...n, short: sessions }, `work for the role ${role}`),
    })),
    sources,
  };
  return { measured, shown };
}

/**
 * Reads both selections from the item route, the whole window and each of its 4 periods, the
 * exact quarters of `quartersOf` (10 reads), and compares them under the design `d`. Every number
 * of a selection or a period is the item route's number for the same experiment and window. A
 * request that `checkRequest` refuses is refused before any read.
 */
export async function readComparison(
  readItem: ReadItem,
  request: ComparisonRequest,
  d: Design = design
): Promise<ComparisonAnswer> {
  checkRequest(request);
  const read = async (s: SelectionRequest) => {
    const wholeWindow = async () => {
      const item = await readItem(s.ref, s.from, s.to);
      return { ...windowOf(item, s.from, s.to), issues: item.issues };
    };
    const [whole, parts] = await Promise.all([
      wholeWindow(),
      Promise.all(
        quartersOf(s.from, s.to).map(async ([from, to]) =>
          windowOf(await readItem(s.ref, from, to), from, to)
        )
      ),
    ]);
    const selection: Selection = {
      ref: s.ref,
      whole: whole.measured,
      periods: parts.map((p) => p.measured),
      ...(whole.issues === undefined ? {} : { issues: whole.issues }),
    };
    const { sources, ...shownWhole } = whole.shown;
    const answer: SelectionAnswer = {
      experiment: s.ref,
      ...shownWhole,
      periods: parts.map((p) => p.shown),
      sources,
    };
    return { selection, answer };
  };
  const [a, b] = await Promise.all([read(request.baseline), read(request.compared)]);
  const result = compare(
    { baseline: a.selection, compared: b.selection, changeAt: request.changeAt },
    d
  );
  return {
    method: result.method,
    form: result.form,
    change_at: request.changeAt === null ? null : rfc3339(request.changeAt),
    selections: [a.answer, b.answer],
    measures: result.measures,
  };
}
