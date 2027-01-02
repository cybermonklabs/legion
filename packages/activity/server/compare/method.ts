/**
 * The comparison of two selections (spec R3; the framework's section "The comparison"; API design,
 * "The comparison"). A selection is one experiment over a window of whole milliseconds in UTC.
 * Each selection comes with its numbers for the whole window and for each of its 4 periods, each
 * an exact quarter of the window, all read from the experiment item route, so every number here
 * equals that route's. The module computes share, proof and merge ratios, their four-period spreads
 * and verdicts: a share's from the calibration of the compared issues, the merge rate's from the
 * calibration of a multiple of its spread.
 */

import { canonicalCost, microDollars } from "../../shared/canonical-cost";
import {
  type Calibration,
  type Counts,
  calibrationHourMs,
  type UnjudgedExperiment,
} from "./calibration";
import calibrationRecords from "./calibration-records.json";
import { absentShareSample } from "./issue-samples";
import { type IssueSamples, issueComparison } from "./issues";

/** Each selection is cut into this many equal periods (see `quartersOf`). */
export const periods = 4;

/**
 * The parts of the time split that the item route gives for each window, in the order of the API
 * design (`total.parts`). Each window has each of these parts: a part that a window leaves out is
 * null with a reason, so the comparison always has its share.
 */
export const requiredParts: readonly string[] = [
  "work",
  "model_work",
  "failed_request_in_model",
  "waiting",
  "stalled",
  "interrupted",
  "outside_classifier",
  "residual_gap",
  "unknown",
  "build_wait",
  "ci_wait",
  "merge_queue_wait",
  "person_wait",
  "refused_model_call",
  "failed_model_request",
  "agent_wait",
  "command_wait",
  "idle",
  "interrupted_other",
  "cause_unknown",
];

/** Before and after a change time, or two selections with no change time. */
export type Form = "before_after" | "two_selections";

/** A time-split measure: the share of a part, of a tool class or of a role. */
export type TimeSplitMeasure =
  | `part_share:${string}`
  | `tool_share:${string}`
  | `role_share:${string}`;

export interface Design {
  calibration?: readonly Calibration[];
  /** @internal Value supplied for the API's `method.margin` field during migration. */
  margin: number;
  /**
   * For each form, the observed open session hours a selection needs for each time-split measure
   * with a sample minimum.
   */
  smallestOpenHours: Record<Form, Partial<Record<TimeSplitMeasure, number>>>;
}

/** The design that the comparison applies unless it is given another. */
export const design: Design = {
  margin: 1,
  smallestOpenHours: { before_after: {}, two_selections: { "part_share:waiting": 4096 } },
};

const hourMs = 3_600_000;

const formNames: Record<Form, string> = {
  before_after: "before and after",
  two_selections: "two-selection",
};

export type Verdict = "real" | "too_small_to_tell" | "not_verifiable";

/**
 * A number as the item route gives it for one window: known, or null with the route's reason, a
 * text that is not empty. A note that the route sends beside a known number is not a reason, so it
 * has no place here.
 */
export type RouteNumber = { value: number; unknown: null } | { value: null; unknown: string };

/**
 * A number that one source of the item route backs, for one window: as the route gives it, and
 * `short`, why that source does not cover the window (it was read only to a time before the
 * window's end), or null when it does. Case 3 takes the number as read; case 4 and the answer take
 * each of its reasons (see `reasonOf`).
 */
export type SourceNumber = RouteNumber & { short: string | null };

/**
 * Milliseconds by name (a part or a role), each as the route gives it, all from the session
 * records, whose short read is `short`. The names come from the item route, so they are keys of a
 * `Map`: a name such as `constructor` is a name like any other, never a member that every
 * JavaScript object inherits.
 */
export interface Split {
  ms: ReadonlyMap<string, RouteNumber>;
  short: string | null;
}

/**
 * Each tool class's share of the tool work, in ms, from the session records, whose short read is
 * `short`. A class that is not listed has none while `unknown` is null; `unknown` is the route's
 * reason why the tool work by class is not known for every session.
 */
export interface ToolWork {
  ms: ReadonlyMap<string, number>;
  unknown: string | null;
  short: string | null;
}

/** Known durations before the native reader converts them to the item's millisecond numbers. */
export interface ComparisonDurationsNs {
  readonly open?: bigint;
  readonly parts?: ReadonlyMap<string, bigint>;
  readonly toolWork?: ReadonlyMap<string, bigint>;
  readonly roleWork?: ReadonlyMap<string, bigint>;
}

/** The numbers of one window, as the experiment item route gives them, each with its source. */
export interface WindowNumbers {
  from: number;
  to: number;
  /**
   * The grader's point theorems added over the window, from the experiment's own record. A count
   * can be negative: the grader may count fewer at the window's end.
   */
  points: SourceNumber;
  /** The grader's proved functions added over the window, from the experiment's own record. */
  functions: SourceNumber;
  /**
   * The model cost in USD, with its canonical amount when a reader has one: the amount the
   * comparison rounded from the item route's cost, or the one the native Experiment read computed.
   * The measures divide by its micro-dollars.
   */
  usd: SourceNumber & { canonical?: NativeCost };
  /**
   * The merged pull requests of the experiment's repositories over the window, from the item
   * route's `merged_pulls.merges`, whose source is the merge facts (`sources.merges`).
   */
  merges: SourceNumber;
  /**
   * The agent time that the sessions were open, in ms, from the session records: the divisor of
   * each part and tool share.
   */
  openMs: SourceNumber;
  /**
   * The parts of the time split. Its `work` is the whole working time: the one input for the
   * divisor of each proof rate per agent hour and of each role share.
   */
  parts: Split;
  tools: ToolWork;
  /** Working time by role. A role that is not listed has none. */
  roleWork: Split;
  durationsNs?: ComparisonDurationsNs;
}

export interface Selection {
  ref: string;
  whole: WindowNumbers;
  periods: WindowNumbers[];
  issues?: IssueSamples;
}

export interface ComparisonInput {
  baseline: Selection;
  compared: Selection;
  /** The change's time in UTC ms; null compares two selections with no change. */
  changeAt: number | null;
}

/**
 * One measure's numbers and verdict (API design, "The comparison"). Each `*_reason` is null when
 * its number is known, and names why when the number is null, also when another reason decides the
 * verdict; `reason` is the one reason for the verdict.
 */
export interface MeasureResult {
  measure: string;
  baseline: number | null;
  baseline_reason: string | null;
  compared: number | null;
  compared_reason: string | null;
  /** Compared less baseline; null when either is null, whose reason says why. */
  difference: number | null;
  spread: number | null;
  spread_reason: string | null;
  issue_difference: number | null;
  issue_threshold: number | null;
  /**
   * The merge rate's threshold: the calibrated multiplier times the spread. Its difference is real
   * when the difference's absolute value is above it. Null for the other measures, and while the
   * calibration or the spread gives no threshold.
   */
  spread_threshold: number | null;
  false_alarm_rate: number | null;
  false_alarm_rate_reason: string | null;
  detection_rate: number | null;
  detection_rate_reason: string | null;
  /**
   * Each held-out experiment of the calibration that could not be judged, with its judged pairs, so
   * that rates from a record never hide an experiment without a measured rate. Empty when the
   * measure has no calibration record or every held-out experiment was judged.
   */
  unjudged_experiments: UnjudgedExperiment[];
  verdict: Verdict;
  /** Why the verdict is "not verifiable"; null for the other verdicts. */
  reason: string | null;
}

/**
 * The method that a comparison applies, for its form (API design, "The comparison", `method`):
 * `smallest_open_hours` gives the sample minima in open session hours. `rule` describes the
 * calibrated verdict.
 */
export interface Method {
  periods: typeof periods;
  /** @deprecated The per-measure `issue_threshold` is the bound for the verdict. */
  margin: number;
  smallest_open_hours: Partial<Record<TimeSplitMeasure, number | null>>;
  rule: string;
}

export interface Comparison {
  form: Form;
  method: Method;
  measures: MeasureResult[];
}

/**
 * The reason for a number, `what`, that the item route gives as `n`, anything other than a finite
 * number (framework, "The verdict"): it names the number and the value as given, a value that is
 * not a number in JSON. read.ts gives the same text.
 */
export const notFinite = (what: string, n: unknown) =>
  `The item route gives ${what} as ${typeof n === "number" ? n : JSON.stringify(n)}, which is not a finite number.`;

/**
 * Why the number `what` has no value: the route's reason when it gives the number as null, or that
 * the number is not finite (`notFinite`); null when it has a value.
 */
function noValue(n: RouteNumber, what: string): string | null {
  if (n.value === null) return n.unknown;
  return Number.isFinite(n.value) ? null : notFinite(what, n.value);
}

/** Each text of `lists` once, as whole texts, in the order of first appearance. */
const once = (...lists: readonly (readonly string[])[]) => [...new Set(lists.flat())];

/**
 * Every reason that the number `what` gives, each text once: its source's short read, then why it
 * has no value (framework, "The verdict": for one number, the short read comes first). Empty when
 * the number is known and its source covers the window.
 */
function reasonsOf(n: SourceNumber, what: string): string[] {
  const missing = noValue(n, what);
  return once(n.short === null ? [] : [n.short], missing === null ? [] : [missing]);
}

/**
 * `texts` as one reason, in their order. A reason of the item route is a clause with no full stop,
 * so the next reason follows it after "; " and does not run into it; a text that ends its own
 * sentence is followed by a space.
 */
export function reasonText(texts: readonly string[]): string {
  return texts.reduce(
    (text, next) => (text === "" ? next : `${text}${/[.!?]$/.test(text) ? " " : "; "}${next}`),
    ""
  );
}

/** The reasons of the number `what` as one text (`reasonsOf`); null when it has none. */
export function reasonOf(n: SourceNumber, what: string): string | null {
  const reasons = reasonsOf(n, what);
  return reasons.length === 0 ? null : reasonText(reasons);
}

/**
 * An exact rational number n/d, with d > 0 and in lowest terms. The range of periods at one
 * rate is exactly zero. The answer converts the resulting values to doubles (see `nearest`).
 */
interface Ratio {
  n: bigint;
  d: bigint;
}

const zero: Ratio = { n: 0n, d: 1n };

function ratio(n: bigint, d: bigint): Ratio {
  let a = n < 0n ? -n : n;
  let b = d < 0n ? -d : d;
  while (b !== 0n) [a, b] = [b, a % b];
  const g = d < 0n ? -a : a;
  return g === 0n ? zero : { n: n / g, d: d / g };
}

/** The exact value of a finite double: doubling a double never rounds, so `x` is m / 2^k exactly. */
function exact(x: number): Ratio {
  if (!Number.isFinite(x)) throw new RangeError(`${x} is not a finite number.`);
  let m = x;
  let d = 1n;
  while (!Number.isInteger(m)) {
    m *= 2;
    d *= 2n;
  }
  return ratio(BigInt(m), d);
}

/** The shortest decimal that gives back `x`, as used for durations in the item answer. */
function decimal(x: number): Ratio {
  const parts = /^(-?\d+)(?:\.(\d+))?(?:e([+-]\d+))?$/.exec(String(x));
  if (parts === null) throw new RangeError(`${x} is not a finite number.`);
  const [, whole, fraction = "", power = "0"] = parts;
  const scale = fraction.length - Number(power);
  const digits = BigInt(`${whole}${fraction}`);
  return scale >= 0
    ? ratio(digits, 10n ** BigInt(scale))
    : ratio(digits * 10n ** BigInt(-scale), 1n);
}

const minus = (a: Ratio, b: Ratio) => ratio(a.n * b.d - b.n * a.d, a.d * b.d);
const less = (a: Ratio, b: Ratio) => a.n * b.d < b.n * a.d;
/**
 * `a` as the answer shows it: the double quotient of its numerator and denominator. With each at
 * most 2^53 that is the nearest double; past it each rounds first, so it can be a double step off.
 */
const nearest = (a: Ratio) => Number(a.n) / Number(a.d);

/** A measure's input or value: exact, or unknown with each of its reasons, each a whole text. */
type Value = { value: Ratio; reasons: null } | { value: null; reasons: readonly string[] };

/** The reasons of a value as one text, in their order; null when the value is known. */
const said = (v: Value) => (v.value === null ? reasonText(v.reasons) : null);

/**
 * The number `what` as a measure's input: unknown, with each of its reasons (`reasonsOf`), when the route
 * gives it as null, when it is not finite, or when its source was read short (case 4).
 */
function operand(n: SourceNumber, what: string, toRatio: (value: number) => Ratio): Value {
  const reasons = reasonsOf(n, what);
  if (reasons.length > 0 || n.value === null) return { value: null, reasons };
  return { value: toRatio(n.value), reasons: null };
}

/** Milliseconds as a ratio, using the native count when the item reader supplies it. */
const durationMs = (ms: number, ns?: bigint) =>
  ns === undefined ? decimal(ms) : ratio(ns, 1_000_000n);

const durationOperand = (n: SourceNumber, what: string, ns?: bigint) =>
  operand(n, what, (ms) => durationMs(ms, ns));

/**
 * The model cost of a window as the native Experiment read computed it with `canonicalCost`, or
 * with no amount and the reason when that read had no cost to convert. It stays inside the server:
 * the measures take its micro-dollars and reason, and the answer takes `usd` from the item.
 */
export type NativeCost =
  | ReturnType<typeof canonicalCost>
  | { displayed: null; micros: null; reason: string };

function costOperand(cost: WindowNumbers["usd"]): Value {
  const reasons = reasonsOf(cost, "model cost");
  if (cost.value === null || reasons.length > 0) return { value: null, reasons };
  const amount = cost.canonical ?? canonicalCost(cost.value);
  return amount.micros === null
    ? { value: null, reasons: [amount.reason] }
    : { value: ratio(amount.micros, microDollars), reasons: null };
}

/** `name`'s number in `split`, with the split's short read; `absent` when the split has no `name`. */
function entry(split: Split, name: string, absent: RouteNumber): SourceNumber {
  return { ...(split.ms.get(name) ?? absent), short: split.short };
}

/** A window with the inputs that its measures share, each converted once. */
interface Operands {
  window: WindowNumbers;
  points: Value;
  functions: Value;
  merges: Value;
  usd: Value;
  openMs: Value;
  work: Value;
  workHours: Value;
}

/**
 * The reason for a part that a window's parts leave out: the item route gives no time for it and
 * no reason (read.ts gives a part that is not a number the same text).
 */
const noPart = (part: string) => `The item route gives no time for the part ${part} and no reason.`;

/**
 * The reason for a window whose parts leave out the work: the item route gives no agent work. The
 * share of the part work reads the same input as the measures that divide by the work.
 */
const noWorkGiven = "The item route gives no agent work and no reason.";

function operandsOf(w: WindowNumbers): Operands {
  const durations = w.durationsNs;
  const work = durationOperand(
    entry(w.parts, "work", { value: null, unknown: noWorkGiven }),
    "agent work",
    durations?.parts?.get("work")
  );
  return {
    window: w,
    points: operand(w.points, "the grader's point theorems", exact),
    functions: operand(w.functions, "the grader's proved functions", exact),
    merges: operand(w.merges, "merged pull requests", exact),
    usd: costOperand(w.usd),
    openMs: durationOperand(w.openMs, "agent time", durations?.open),
    work,
    workHours:
      work.value === null
        ? work
        : { value: ratio(work.value.n, work.value.d * BigInt(hourMs)), reasons: null },
  };
}

/** A selection with each window's inputs converted once. */
interface Prepared {
  whole: Operands;
  periods: Operands[];
}

/** The two selections, each prepared. */
interface PreparedInput {
  baseline: Prepared;
  compared: Prepared;
}

type Measure = { name: string; of: (o: Operands) => Value };
type Share = Measure & { name: TimeSplitMeasure };

/**
 * `part` divided by `whole`; unknown when either is unknown or when `whole` is 0. A null `whole`
 * keeps its reasons. When `part` is unknown too, the value names both: `part`'s reasons first, then
 * each of `whole`'s that is not already there, compared as whole texts. So a short read of the
 * source that gives both, and a reason that both give in the same words, appear once.
 */
function over(part: Value, whole: Value, zeroReason: string): Value {
  if (whole.value === null)
    return { value: null, reasons: once(part.reasons ?? [], whole.reasons) };
  if (part.value === null) return part;
  if (whole.value.n === 0n) return { value: null, reasons: [zeroReason] };
  return {
    value: ratio(part.value.n * whole.value.d, part.value.d * whole.value.n),
    reasons: null,
  };
}

const noWork = "The agent work in the window is 0, and the measure divides by it.";
const noTime = "The agent time in the window is 0, and the measure divides by it.";

/**
 * The proof rates: each grader count per agent hour and per dollar. The merge rate (`merges`) is
 * the one other rate; every other measure is a share of the time split.
 */
const rates: Measure[] = (["points", "functions"] as const).flatMap((count) => [
  { name: `${count}_per_agent_hour`, of: (o: Operands) => over(o[count], o.workHours, noWork) },
  {
    name: `${count}_per_dollar`,
    of: (o: Operands) =>
      over(o[count], o.usd, "The model cost in the window is 0, and the measure divides by it."),
  },
]);

/**
 * The merge rate: merged pull requests per agent hour. A merged pull request is not a proof. Its
 * verdict compares the difference with a calibrated multiple of its spread.
 */
export const mergeRate = "merged_pulls_per_agent_hour";
const merges: Measure = { name: mergeRate, of: (o) => over(o.merges, o.workHours, noWork) };

/**
 * A share for each part of `requiredParts`, and for each part, tool class and role that one of
 * `windows` lists, each kind by name.
 */
function sharesOf(windows: WindowNumbers[]): Share[] {
  const names = (keys: (w: WindowNumbers) => Iterable<string>, always: readonly string[] = []) =>
    [...new Set([...always, ...windows.flatMap((w) => [...keys(w)])])].sort();
  return [
    ...names((w) => w.parts.ms.keys(), requiredParts).map(
      (part): Share => ({
        name: `part_share:${part}`,
        of: (o) =>
          over(
            part === "work"
              ? o.work
              : durationOperand(
                  entry(o.window.parts, part, { value: null, unknown: noPart(part) }),
                  `time for the part ${part}`,
                  o.window.durationsNs?.parts?.get(part)
                ),
            o.openMs,
            noTime
          ),
      })
    ),
    ...names((w) => w.tools.ms.keys()).map(
      (tool): Share => ({
        name: `tool_share:${tool}`,
        of: ({ window: { tools, durationsNs }, openMs }) =>
          over(
            durationOperand(
              tools.unknown === null
                ? { value: tools.ms.get(tool) ?? 0, unknown: null, short: tools.short }
                : { value: null, unknown: tools.unknown, short: tools.short },
              `tool work for the class ${tool}`,
              durationsNs?.toolWork?.get(tool)
            ),
            openMs,
            noTime
          ),
      })
    ),
    ...names((w) => w.roleWork.ms.keys()).map(
      (role): Share => ({
        name: `role_share:${role}`,
        of: (o) =>
          over(
            durationOperand(
              entry(o.window.roleWork, role, { value: 0, unknown: null }),
              `work for the role ${role}`,
              o.window.durationsNs?.roleWork?.get(role)
            ),
            o.work,
            noWork
          ),
      })
    ),
  ];
}

/** The digits after the 3 millisecond digits of a time, by its quarter of a millisecond. */
const quarterDigits = ["", "25", "5", "75"];

/**
 * A time in UTC ms as RFC 3339 in UTC: no fraction at a whole second, else 3 millisecond digits,
 * and inside a millisecond the digits of its quarter (`.00025Z`). Each bound of a selection and of
 * its periods is a whole millisecond or a quarter of one, so no bound loses a digit; any other time
 * is refused with a RangeError.
 */
export function rfc3339(ms: number): string {
  const whole = Math.floor(ms);
  const digits = quarterDigits[(ms - whole) * 4];
  if (digits === undefined)
    throw new RangeError(`The time ${ms} is not a quarter of a millisecond.`);
  const text = new Date(whole).toISOString();
  return digits === "" ? text.replace(".000Z", "Z") : text.replace("Z", `${digits}Z`);
}

/** The first and the last millisecond of the four-digit years of RFC 3339, in UTC ms. */
const earliest = -62_167_219_200_000;
const latest = 253_402_300_799_999;

/** A time that a request can name: a whole millisecond from `earliest` to `latest`. */
const inRange = (ms: number) => Number.isInteger(ms) && earliest <= ms && ms <= latest;

/** The refusal of a bound that a request cannot name, or of an end that is not after the start. */
const boundRule = `A selection must start and end at whole milliseconds from ${rfc3339(earliest)} to ${rfc3339(latest)}, and end after it starts.`;

/** The refusal of two selections of different lengths. */
const unequalLengths = "The two selections must be of equal length.";

/** The refusal of a change time that a request cannot name. */
const changeTimeRule = `The change time must be a whole millisecond from ${rfc3339(earliest)} to ${rfc3339(latest)}.`;

/** The longest window of a selection, in ms: 7 days (framework, "The comparison"). */
const longestWindowMs = 168 * hourMs;

/** The refusal of a selection longer than 7 days. */
const windowLimit = "A selection must be at most 168 hours (7 days) long.";

/**
 * The refusal of two experiments with a change time. An experiment value names one experiment as
 * written, so values compare as strings.
 */
const oneExperiment =
  "Before and after compares one experiment: with a change time, the compared selection's experiment must be the baseline's.";

/** A selection as a request names it: one experiment value over a window, in UTC ms. */
export interface SelectionRequest {
  ref: string;
  from: number;
  to: number;
}

/** A comparison as a request names it: two selections and the change time, or null. */
export interface ComparisonRequest {
  baseline: SelectionRequest;
  compared: SelectionRequest;
  changeAt: number | null;
}

/**
 * Refuses, with a RangeError whose text names the rule, a request that breaks a rule the request
 * alone decides (API design, "The comparison"): each selection starts and ends at whole
 * milliseconds of the four-digit years of RFC 3339 (0000 to 9999), ends after it starts, and is at
 * most 7 days long; the two selections are of equal length; a change time is a whole millisecond of
 * the same years; and before and after compares one experiment. No other length is refused. This
 * is the one check of these rules: the route applies it before any read, and `compare` to the
 * selections it is given.
 */
export function checkRequest(request: ComparisonRequest) {
  const { baseline, compared, changeAt } = request;
  for (const s of [baseline, compared]) {
    if (!inRange(s.from) || !inRange(s.to) || s.to <= s.from) throw new RangeError(boundRule);
    if (s.to - s.from > longestWindowMs) throw new RangeError(windowLimit);
  }
  if (baseline.to - baseline.from !== compared.to - compared.from)
    throw new RangeError(unequalLengths);
  if (changeAt !== null && !inRange(changeAt)) throw new RangeError(changeTimeRule);
  if (changeAt !== null && baseline.ref !== compared.ref) throw new RangeError(oneExperiment);
}

/**
 * The 4 periods of the window `from` to `to`, in time order, each as its bounds: period k is from
 * `from + k * L / 4` to `from + (k + 1) * L / 4`, for the length L. Each is an exact quarter of the
 * window, so a bound can fall inside a millisecond; for a window that `checkRequest` accepts, each
 * bound is exact in a double. The read of the periods and their check both take them from here.
 */
export function quartersOf(from: number, to: number): [number, number][] {
  const bound = (k: number) => from + (k * (to - from)) / periods;
  return Array.from({ length: periods }, (_, k) => [bound(k), bound(k + 1)]);
}

/**
 * Refuses a selection whose periods are not its 4 exact quarters (`quartersOf`), in order. Each of
 * the 4 places must hold its period: an array with a hole lacks one.
 */
function checkPeriods(name: string, s: Selection) {
  const quarters = quartersOf(s.whole.from, s.whole.to);
  const covered =
    s.periods.length === periods &&
    Array.from({ length: periods }, (_, i) => s.periods[i]).every(
      (p, i) => p !== undefined && p.from === quarters[i]?.[0] && p.to === quarters[i]?.[1]
    );
  if (!covered)
    throw new RangeError(
      `The ${name} selection must come with ${periods} equal periods, in order, that cover it.`
    );
}

/** Cases 1 and 2 of "not verifiable", which block every measure: the change time; null if neither. */
function changeReason(input: ComparisonInput): string | null {
  const { baseline, compared, changeAt } = input;
  if (changeAt !== null && compared.whole.from < changeAt)
    return `The compared selection starts before the change: it starts at ${rfc3339(compared.whole.from)}, and the change is at ${rfc3339(changeAt)}.`;
  if (changeAt !== null && baseline.whole.to > changeAt)
    return `The before selection ends after the change: it ends at ${rfc3339(baseline.whole.to)}, and the change is at ${rfc3339(changeAt)}.`;
  return null;
}

/** The first reason a selection gives, the baseline's before the compared selection's; null if none. */
function firstReason(
  input: ComparisonInput,
  reasonOfSelection: (name: "baseline" | "compared", w: WindowNumbers) => string | null
): string | null {
  for (const [name, s] of [
    ["baseline", input.baseline],
    ["compared", input.compared],
  ] as const) {
    const reason = reasonOfSelection(name, s.whole);
    if (reason !== null) return reason;
  }
  return null;
}

/** `ms` in hours, rounded down to 2 places, exactly: so a time under a number never shows as it. */
const hoursDown = (ms: Ratio) => Number((ms.n * 100n) / (ms.d * BigInt(hourMs))) / 100;

/**
 * A time-split measure's minimum time open and each selection's agent time as read. An
 * absent minimum or enough time in both selections gives no reason.
 * The hours shown round down to two decimal places (`hoursDown`).
 */
function hoursReason(
  input: ComparisonInput,
  form: Form,
  d: Design,
  measure: TimeSplitMeasure
): string | null {
  const smallest = d.smallestOpenHours[form][measure];
  if (smallest === undefined) return null;
  if (!Number.isFinite(smallest) || smallest < 0)
    throw new RangeError(`${smallest} is not a finite number of 0 or more.`);
  const least = decimal(smallest);
  const leastMs = ratio(least.n * BigInt(hourMs), least.d);
  return firstReason(input, (name, w) => {
    const open = w.openMs.value;
    if (open === null || !Number.isFinite(open))
      return `The ${name} selection's agent time is unknown: ${reasonOf(w.openMs, "agent time")}`;
    const openMs = durationMs(open, w.durationsNs?.open);
    if (!less(openMs, leastMs)) return null;
    return `The ${name} selection has ${hoursDown(openMs)} hours of agent time, fewer than ${smallest}, the smallest number for ${measure} in the ${formNames[form]} form.`;
  });
}

function ruleOf(form: Form): string {
  const spread =
    form === "two_selections"
      ? "The spread is the larger of the two within-selection ranges over four equal periods."
      : "The spread is the range over the four equal periods of the before selection.";
  return `${spread} A difference in issue-assigned shares is real when its absolute value exceeds the threshold from the issues in the two selections. A difference in merged pull requests per agent hour is real when its absolute value exceeds the calibrated multiplier times the spread. The threshold must meet the 5% false-alarm limit in every held-out experiment and detect at least half of the doubled values. Comparisons with incomplete inputs, a spread of 0, or no qualifying calibration are not verifiable. A selection that crosses the change also blocks the verdict.`;
}

/**
 * The spread of a measure over the selections `from`: the larger of their ranges, each the largest
 * period value less the smallest. Unknown at the first period that has no value: the selections in
 * the order given, and each selection's periods in time order.
 */
function spreadOf(from: Prepared[], m: Measure): Value {
  let spread = zero;
  for (const s of from) {
    const values: Ratio[] = [];
    for (const p of s.periods) {
      const v = m.of(p);
      if (v.value === null)
        return {
          value: null,
          reasons: [
            `The spread is unknown: the period from ${rfc3339(p.window.from)} to ${rfc3339(p.window.to)} has no value (${said(v)}).`,
          ],
        };
      values.push(v.value);
    }
    const low = values.reduce((x, y) => (less(y, x) ? y : x));
    const high = values.reduce((x, y) => (less(x, y) ? y : x));
    const range = minus(high, low);
    if (less(spread, range)) spread = range;
  }
  return { value: spread, reasons: null };
}

/**
 * Why every proof rate is not verifiable: grader counts change in steps, once per graded commit,
 * and can fall, so the minimum sample that merge counts had does not describe them, and none is
 * measured for them yet.
 */
const noGraderMinimum = "There is no measured minimum for grader counts.";
const noCalibration =
  "False alarms and detection have not been measured for this measure, form and period length.";
const rateOf = (counts: Counts | null | undefined) =>
  counts && counts.total > 0 ? counts.events / counts.total : null;
const shippedCalibration = calibrationRecords as readonly Calibration[];

type VerdictEvidence = Pick<
  MeasureResult,
  | "issue_difference"
  | "issue_threshold"
  | "false_alarm_rate"
  | "false_alarm_rate_reason"
  | "detection_rate"
  | "detection_rate_reason"
  | "unjudged_experiments"
  | "reason"
> & {
  /** The merge rate's calibrated multiplier of the spread; null for every other measure. */
  spreadMultiplier: number | null;
};

function verdictEvidence(
  m: string,
  form: Form,
  input: ComparisonInput,
  d: Design
): VerdictEvidence {
  const { baseline, compared } = input;
  const a = baseline.whole;
  const b = compared.whole;
  const hours = (a.to - a.from) / calibrationHourMs;
  const calibration = (d.calibration ?? shippedCalibration).find(
    (record) => record.measure === m && record.form === form && record.hours === hours
  );
  const falseAlarm = rateOf(calibration?.false_alarm);
  const detection = rateOf(calibration?.detection);
  let reason: string | null = null;
  let issueDifference: number | null = null;
  let issueThreshold: number | null = null;
  let spreadMultiplier: number | null = null;
  if (rates.some((rate) => rate.name === m)) {
    reason = noGraderMinimum;
  } else if (calibration === undefined) {
    reason = noCalibration;
  } else if (calibration.reason !== null || calibration.multiplier === null) {
    reason = calibration.reason ?? noCalibration;
  } else if (falseAlarm === null || falseAlarm > 0.05 || detection === null || detection < 0.5) {
    reason = "The calibration does not meet both the false-alarm limit and the detection target.";
  } else if (
    a.from % calibrationHourMs !== 0 ||
    b.from % calibrationHourMs !== 0 ||
    (form === "before_after" ? a.to !== b.from : a.to > b.from && b.to > a.from)
  ) {
    reason =
      "The calibration covers distinct, nonoverlapping periods that start on whole hours and adjacent periods before and after a change.";
  } else if (m === mergeRate) {
    spreadMultiplier = calibration.multiplier;
  } else {
    const first =
      baseline.issues?.[m] ?? absentShareSample(baseline.issues, m, baseline.whole.tools.unknown);
    const second =
      compared.issues?.[m] ?? absentShareSample(compared.issues, m, compared.whole.tools.unknown);
    if (!first || !second) {
      reason = "The issue contributions for one or both selections are unavailable.";
    } else if ("reason" in first) {
      reason = `Baseline: ${first.reason}`;
    } else if ("reason" in second) {
      reason = `Compared: ${second.reason}`;
    } else {
      const evidence = issueComparison(first, second);
      if (evidence.reason !== undefined) {
        reason = evidence.reason;
      } else {
        issueDifference = evidence.difference;
        issueThreshold = evidence.baseThreshold * calibration.multiplier;
      }
    }
  }
  return {
    issue_difference: issueDifference,
    issue_threshold: issueThreshold,
    false_alarm_rate: falseAlarm,
    false_alarm_rate_reason:
      falseAlarm === null ? "The false-alarm rate has not been measured." : null,
    detection_rate: detection,
    detection_rate_reason: detection === null ? "The detection rate has not been measured." : null,
    unjudged_experiments: calibration?.unjudged_experiments ?? [],
    reason,
    spreadMultiplier,
  };
}

function judge(
  input: PreparedInput,
  form: Form,
  m: Measure,
  blocked: string | null,
  evidence: VerdictEvidence
): MeasureResult {
  const a = m.of(input.baseline.whole);
  const b = m.of(input.compared.whole);
  const difference = a.value === null || b.value === null ? null : minus(b.value, a.value);
  const spread = spreadOf(
    form === "two_selections" ? [input.baseline, input.compared] : [input.baseline],
    m
  );
  const [baselineReason, comparedReason, spreadReason] = [said(a), said(b), said(spread)];
  const reason =
    blocked ??
    baselineReason ??
    comparedReason ??
    spreadReason ??
    (spread.value?.n === 0n ? "The spread is 0." : evidence.reason);
  const {
    issue_difference: delta,
    issue_threshold: threshold,
    spreadMultiplier,
    ...shown
  } = evidence;
  const spreadThreshold =
    spreadMultiplier === null || spread.value === null
      ? null
      : ratio(
          spread.value.n * exact(spreadMultiplier).n,
          spread.value.d * exact(spreadMultiplier).d
        );
  let verdict: Verdict = "not_verifiable";
  if (reason === null && spreadThreshold !== null && difference !== null) {
    const size = difference.n < 0n ? { n: -difference.n, d: difference.d } : difference;
    verdict = less(spreadThreshold, size) ? "real" : "too_small_to_tell";
  } else if (reason === null && delta !== null && threshold !== null) {
    verdict = Math.abs(delta) > threshold ? "real" : "too_small_to_tell";
  }
  return {
    measure: m.name,
    baseline: a.value === null ? null : nearest(a.value),
    baseline_reason: baselineReason,
    compared: b.value === null ? null : nearest(b.value),
    compared_reason: comparedReason,
    difference: difference === null ? null : nearest(difference),
    spread: spread.value === null ? null : nearest(spread.value),
    spread_reason: spreadReason,
    issue_difference: delta,
    issue_threshold: threshold,
    spread_threshold: spreadThreshold === null ? null : nearest(spreadThreshold),
    ...shown,
    verdict,
    reason,
  };
}

/** @internal */
export function compare(input: ComparisonInput, d: Design = design): Comparison {
  const { baseline, compared } = input;
  checkRequest({
    baseline: { ref: baseline.ref, from: baseline.whole.from, to: baseline.whole.to },
    compared: { ref: compared.ref, from: compared.whole.from, to: compared.whole.to },
    changeAt: input.changeAt,
  });
  checkPeriods("baseline", baseline);
  checkPeriods("compared", compared);
  const form: Form = input.changeAt === null ? "two_selections" : "before_after";
  const prepared: PreparedInput = {
    baseline: { whole: operandsOf(baseline.whole), periods: baseline.periods.map(operandsOf) },
    compared: { whole: operandsOf(compared.whole), periods: compared.periods.map(operandsOf) },
  };
  const shares = sharesOf([baseline, compared].flatMap((s) => [s.whole, ...s.periods]));
  const changed = changeReason(input);
  const hours = d.smallestOpenHours[form];
  return {
    form,
    method: {
      periods,
      margin: d.margin,
      smallest_open_hours: Object.fromEntries(shares.map((m) => [m.name, hours[m.name] ?? null])),
      rule: ruleOf(form),
    },
    measures: [
      ...rates.map((m) => {
        const evidence = verdictEvidence(m.name, form, input, d);
        return judge(prepared, form, m, changed ?? noGraderMinimum, evidence);
      }),
      judge(prepared, form, merges, changed, verdictEvidence(mergeRate, form, input, d)),
      ...shares.map((m) =>
        judge(
          prepared,
          form,
          m,
          changed ?? hoursReason(input, form, d, m.name),
          verdictEvidence(m.name, form, input, d)
        )
      ),
    ],
  };
}
