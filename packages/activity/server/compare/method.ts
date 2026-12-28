/**
 * The comparison of two selections (spec R3; the framework's section "The comparison"; API design,
 * "The comparison"). A selection is one experiment over a window of whole UTC hours. Each selection
 * comes with its numbers for the whole window and for each of its 4 equal periods, all read from
 * the experiment item route, so every number here equals that route's. This module computes no
 * number the route gives; it divides them and judges the differences under a design: the margin
 * over the spread, and the smallest sample each kind of measure needs.
 */

/** Each selection is cut into this many equal periods of whole hours. */
export const periods = 4;

/** Before and after a change time, or two selections with no change time. */
export type Form = "before_after" | "two_selections";

/** A time-split measure: the share of a part, of a tool class or of a role. */
export type TimeSplitMeasure =
  | `part_share:${string}`
  | `tool_share:${string}`
  | `role_share:${string}`;

/** The numbers of the verdict rule: the margin over the spread, and each minimum by form. */
export interface Design {
  /** A difference is real only when its absolute value is larger than margin x spread (margin >= 1). */
  margin: number;
  /** The delivered proofs a selection needs for a verdict on a proof rate, by form. */
  smallestProofs: Record<Form, number>;
  /**
   * For each form, the observed open session hours a selection needs for each time-split measure,
   * keyed by measure name. A measure with no entry has no minimum and is not verifiable.
   */
  smallestOpenHours: Record<Form, Partial<Record<TimeSplitMeasure, number>>>;
}

/** The design that the comparison applies unless it is given another. */
export const design: Design = {
  margin: 1,
  /**
   * The smallest number of delivered proofs a selection needs before a verdict on a proof rate, by
   * form: the smallest multiple of 4 at which a doubling of the proof rate reads "real" in at least
   * half of the cases, for random arrivals (exact: 0.5625 at 20 before and after, 0.5022 at 40 with
   * two selections).
   */
  smallestProofs: { before_after: 20, two_selections: 40 },
  /**
   * The calibration on production clock hours (plan, "A minimum for each kind of measure"; its
   * figures are in the framework's section "The comparison") gives a measure its entry only where
   * one margin lets it meet both targets: an unchanged share reads "real" at most 5% of the time,
   * and a feasible change at least half the time. With margin 1 and 4 periods, only the share of
   * waiting qualifies, with two selections, from 4,096 observed open hours in each. No measure
   * qualifies before and after.
   */
  smallestOpenHours: { before_after: {}, two_selections: { "part_share:waiting": 4096 } },
};

const hourMs = 3_600_000;

const formNames: Record<Form, string> = {
  before_after: "before and after",
  two_selections: "two-selection",
};

export type Verdict = "real" | "too_small_to_tell" | "not_verifiable";

/**
 * A number as the item route gives it for one window: known, or null with the route's reason. A
 * note that the route sends beside a known number is not a reason, so it has no place here.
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

/** The numbers of one window, as the experiment item route gives them, each with its source. */
export interface WindowNumbers {
  from: number;
  to: number;
  /** The delivered proofs, from the merge facts. */
  proofs: SourceNumber;
  /** The model cost in USD, from the model calls. */
  usd: SourceNumber;
  /**
   * The agent time that the sessions were open, in ms, from the session records: the divisor of
   * each part and tool share.
   */
  openMs: SourceNumber;
  /**
   * The parts of the time split. Its `work` is the whole working time: the one input for the
   * divisor of the proofs per agent hour and of each role share.
   */
  parts: Split;
  tools: ToolWork;
  /** Working time by role. A role that is not listed has none. */
  roleWork: Split;
}

export interface Selection {
  ref: string;
  whole: WindowNumbers;
  periods: WindowNumbers[];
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
  verdict: Verdict;
  /** Why the verdict is "not verifiable"; null for the other verdicts. */
  reason: string | null;
}

/**
 * The method that a comparison applies, for its form (API design, "The comparison", `method`):
 * `margin` is the design's margin as a number; `smallest_proofs` is the proof minimum of the form;
 * `smallest_open_hours` has one key for each time-split measure of the comparison, its hours
 * minimum for the form, in observed open session hours, or null when it has none; and `rule` is
 * the verdict rule in words, each case in its order.
 */
export interface Method {
  periods: number;
  margin: number;
  smallest_proofs: number;
  smallest_open_hours: Partial<Record<TimeSplitMeasure, number | null>>;
  rule: string;
}

export interface Comparison {
  form: Form;
  method: Method;
  measures: MeasureResult[];
}

/**
 * Every reason that a number gives: its source's short read, then the route's reason when the
 * number is null (framework, "The verdict": for one number, the short read comes first); null when
 * the number is known and its source covers the window.
 */
export function reasonOf(n: SourceNumber): string | null {
  if (n.short === null) return n.unknown;
  return n.unknown === null ? n.short : `${n.short} ${n.unknown}`;
}

/**
 * An exact rational number n/d, with d > 0 and in lowest terms. Each measure is a quotient of whole
 * numbers (delivered proofs, milliseconds, micro-dollars), and each verdict compares these
 * quotients exactly: a difference of exactly margin x spread is "too small to tell", and periods at
 * one rate give a spread of 0. In doubles each quotient rounds, so such a tie can land on either
 * side of its boundary; a tolerance would only move that boundary. Only the answer shows each
 * number as a double (see `nearest`).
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

/**
 * A number of the design (the margin, an hours minimum) as the decimal a person writes for it (1,
 * 1.1, 1.25), read from the shortest decimal that gives back the same double. The double itself is
 * not that decimal: 1.2 as a double is a little less than 6/5, so a difference of exactly 1.2 times
 * the spread would read "real"; 1.1 as a double is a little more than 11/10, so exactly 1.1 hours
 * would read as under a minimum of 1.1 hours.
 */
function decimal(x: number): Ratio {
  const parts = /^(\d+)(?:\.(\d+))?(?:e([+-]\d+))?$/.exec(String(x));
  if (parts === null) throw new RangeError(`${x} is not a finite number of 0 or more.`);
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

type Value = { value: Ratio; reason: null } | { value: null; reason: string };

/**
 * A number as a measure's input: unknown, with each of its reasons (`reasonOf`), when the route
 * gives it as null or its source was read short (case 4), and unknown too when it is not finite;
 * else its exact value, by `exactly`.
 */
function operand(n: SourceNumber, exactly: (x: number) => Ratio = exact): Value {
  const reason = reasonOf(n);
  if (reason === null && n.value !== null && Number.isFinite(n.value))
    return { value: exactly(n.value), reason: null };
  return { value: null, reason: reason ?? `The number ${n.value} is not finite.` };
}

/** `name`'s number in `split`, with the split's short read; `absent` when the split has no `name`. */
function entry(split: Split, name: string, absent: RouteNumber): SourceNumber {
  return { ...(split.ms.get(name) ?? absent), short: split.short };
}

/**
 * A window with the inputs that its measures share, each converted once. The route rounds each
 * cost to 6 decimal places, so the cost is a whole number of micro-dollars; the double for a
 * decimal such as 0.14 is not that decimal.
 */
interface Operands {
  window: WindowNumbers;
  proofs: Value;
  usd: Value;
  openMs: Value;
  work: Value;
  workHours: Value;
}

function operandsOf(w: WindowNumbers): Operands {
  const work = operand(
    entry(w.parts, "work", { value: null, unknown: "The agent work is unknown." })
  );
  return {
    window: w,
    proofs: operand(w.proofs),
    usd: operand(w.usd, (usd) => ratio(BigInt(Math.round(usd * 1e6)), 1_000_000n)),
    openMs: operand(w.openMs),
    work,
    workHours:
      work.value === null
        ? work
        : { value: ratio(work.value.n, work.value.d * BigInt(hourMs)), reason: null },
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
 * keeps its reason. When `part` is unknown too, the reason names both, `part`'s first, and each
 * text once: `whole`'s alone when it holds `part`'s, `part`'s alone when it holds `whole`'s, and a
 * short read (`short`) that both reasons begin with only at the start.
 */
function over(part: Value, whole: Value, zeroReason: string, short: string | null = null): Value {
  if (whole.value === null) {
    if (part.value !== null || whole.reason.includes(part.reason)) return whole;
    if (part.reason.includes(whole.reason)) return part;
    const lead = `${short} `;
    const rest =
      short !== null && part.reason.startsWith(lead) && whole.reason.startsWith(lead)
        ? whole.reason.slice(lead.length)
        : whole.reason;
    return { value: null, reason: `${part.reason} ${rest}` };
  }
  if (part.value === null) return part;
  if (whole.value.n === 0n) return { value: null, reason: zeroReason };
  return {
    value: ratio(part.value.n * whole.value.d, part.value.d * whole.value.n),
    reason: null,
  };
}

const noWork = "The agent work in the window is 0, and the measure divides by it.";
const noTime = "The agent time in the window is 0, and the measure divides by it.";

/** The two proof rates; every other measure is a share of the time split. */
const rates: Measure[] = [
  { name: "proofs_per_agent_hour", of: (o) => over(o.proofs, o.workHours, noWork) },
  {
    name: "proofs_per_dollar",
    of: (o) =>
      over(o.proofs, o.usd, "The model cost in the window is 0, and the measure divides by it."),
  },
];

/** A share for each part, tool class and role that one of `windows` lists, each kind by name. */
function sharesOf(windows: WindowNumbers[]): Share[] {
  const names = (keys: (w: WindowNumbers) => Iterable<string>) =>
    [...new Set(windows.flatMap((w) => [...keys(w)]))].sort();
  return [
    ...names((w) => w.parts.ms.keys()).map(
      (part): Share => ({
        name: `part_share:${part}`,
        of: (o) =>
          over(
            operand(
              entry(o.window.parts, part, {
                value: null,
                unknown: `The time of the part ${part} is unknown.`,
              })
            ),
            o.openMs,
            noTime,
            o.window.parts.short
          ),
      })
    ),
    ...names((w) => w.tools.ms.keys()).map(
      (tool): Share => ({
        name: `tool_share:${tool}`,
        of: ({ window: { tools }, openMs }) =>
          over(
            operand(
              tools.unknown === null
                ? { value: tools.ms.get(tool) ?? 0, unknown: null, short: tools.short }
                : { value: null, unknown: tools.unknown, short: tools.short }
            ),
            openMs,
            noTime,
            tools.short
          ),
      })
    ),
    ...names((w) => w.roleWork.ms.keys()).map(
      (role): Share => ({
        name: `role_share:${role}`,
        of: (o) =>
          over(
            operand(entry(o.window.roleWork, role, { value: 0, unknown: null })),
            o.work,
            noWork,
            o.window.roleWork.short
          ),
      })
    ),
  ];
}

const iso = (ms: number) => new Date(ms).toISOString().replace(".000Z", "Z");

/**
 * The largest distance from 1970, in ms, of a time that a JavaScript Date holds (a whole number of
 * hours). A time past it has no UTC form, so the comparison refuses it before it reads anything.
 */
const dateLimit = 8.64e15;

/** The refusal of two selections of different lengths. */
const unequalLengths = "The two selections must be of equal length.";

/** The refusal of a change time that is not a time a Date holds. */
const changeTimeRule = `The change time must be a time from ${iso(-dateLimit)} to ${iso(dateLimit)}.`;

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
 * alone decides (API design, "The comparison"): each selection starts and ends on whole UTC hours
 * that a Date holds, ends after it starts, and has a length that is a multiple of 4 hours and at
 * most 7 days; the two selections are of equal length; a change time is a time a Date holds; and
 * before and after compares one experiment. This is the one check of these rules: the route
 * applies it before any read, and `compare` to the selections it is given.
 */
export function checkRequest(request: ComparisonRequest) {
  const { baseline, compared, changeAt } = request;
  for (const s of [baseline, compared]) {
    const step = (s.to - s.from) / periods;
    const dated = Math.abs(s.from) <= dateLimit && Math.abs(s.to) <= dateLimit;
    if (!dated || s.from % hourMs !== 0 || !Number.isInteger(step / hourMs) || step <= 0)
      throw new RangeError(
        `A selection must start and end on whole UTC hours from ${iso(-dateLimit)} to ${iso(dateLimit)}, end after it starts, and have a length that is a multiple of ${periods} hours.`
      );
    if (s.to - s.from > longestWindowMs) throw new RangeError(windowLimit);
  }
  if (baseline.to - baseline.from !== compared.to - compared.from)
    throw new RangeError(unequalLengths);
  if (changeAt !== null && !(Math.abs(changeAt) <= dateLimit)) throw new RangeError(changeTimeRule);
  if (changeAt !== null && baseline.ref !== compared.ref) throw new RangeError(oneExperiment);
}

/**
 * Refuses a selection whose periods are not its 4 equal periods, in order, that cover it. Each of
 * the 4 places must hold its period: an array with a hole lacks one.
 */
function checkPeriods(name: string, s: Selection) {
  const step = (s.whole.to - s.whole.from) / periods;
  const covered =
    s.periods.length === periods &&
    Array.from({ length: periods }, (_, i) => s.periods[i]).every(
      (p, i) => p !== undefined && p.from === s.whole.from + i * step && p.to === p.from + step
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
    return `The compared selection starts before the change: it starts at ${iso(compared.whole.from)}, and the change is at ${iso(changeAt)}.`;
  if (changeAt !== null && baseline.whole.to > changeAt)
    return `The before selection ends after the change: it ends at ${iso(baseline.whole.to)}, and the change is at ${iso(changeAt)}.`;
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

/**
 * Case 3 for a proof rate: each selection's delivered proofs, as read; null if both have enough.
 * Unknown proofs give each of their reasons.
 */
function proofReason(input: ComparisonInput, form: Form, d: Design): string | null {
  const smallest = d.smallestProofs[form];
  return firstReason(input, (name, w) => {
    if (w.proofs.value === null)
      return `The ${name} selection's delivered proofs are unknown: ${reasonOf(w.proofs)}`;
    if (w.proofs.value < smallest)
      return `The ${name} selection has ${w.proofs.value} delivered proofs, fewer than ${smallest}, the smallest number for the ${formNames[form]} form.`;
    return null;
  });
}

/** `ms` in hours, rounded down to 2 places, exactly: so a time under a number never shows as it. */
const hoursDown = (ms: Ratio) => Number((ms.n * 100n) / (ms.d * BigInt(hourMs))) / 100;

/**
 * Case 3 for a time-split measure: the measure's smallest agent time open for the form
 * (with none, the measure is not verifiable), then each selection's agent time, as read; null if
 * both have enough. Unknown agent time gives each of its reasons, and an agent time that is not a
 * finite number is unknown, as in `operand`. The hours shown are rounded down to 2 places
 * (`hoursDown`), so a time just under the smallest number never shows as that number.
 */
function hoursReason(
  input: ComparisonInput,
  form: Form,
  d: Design,
  measure: TimeSplitMeasure
): string | null {
  const smallest = d.smallestOpenHours[form][measure];
  if (smallest === undefined)
    return `The measure ${measure} has no smallest agent time open for the ${formNames[form]} form in the design that this comparison applies.`;
  const least = decimal(smallest);
  const leastMs = ratio(least.n * BigInt(hourMs), least.d);
  return firstReason(input, (name, w) => {
    const open = w.openMs.value;
    if (open === null)
      return `The ${name} selection's agent time is unknown: ${reasonOf(w.openMs)}`;
    if (!Number.isFinite(open))
      return `The ${name} selection's agent time is unknown: The number ${open} is not finite.`;
    if (!less(exact(open), leastMs)) return null;
    return `The ${name} selection has ${hoursDown(exact(open))} hours of agent time, fewer than ${smallest}, the smallest number for ${measure} in the ${formNames[form]} form.`;
  });
}

/**
 * The verdict rule in words, for the form and from the design's numbers: the periods, the spread,
 * the margin, and each case of "not verifiable" in the framework's order ("The verdict").
 */
function ruleOf(d: Design, form: Form): string {
  const bound = d.margin === 1 ? "the spread" : `${d.margin} times the spread`;
  const twoSelections = form === "two_selections";
  const spread = twoSelections
    ? "The spread of a measure is the larger of the two selections' spreads, each the largest value of that selection's periods less the smallest."
    : "The spread of a measure is the largest value of the before selection's periods less the smallest.";
  const change = twoSelections
    ? "(1) and (2), the two cases of the change time, apply only to the before and after form;"
    : "(1) the compared selection starts before the change; (2) the before selection ends after the change;";
  const spreadPeriods = twoSelections
    ? "the baseline's periods, then the compared selection's"
    : "the before selection's periods";
  return `Each selection starts and ends on whole UTC hours and is cut into ${periods} equal periods of whole hours. ${spread} A difference is real only when its absolute value is larger than ${bound}; otherwise it is too small to tell. Not verifiable, with the reason of the first case that applies: ${change} (3) for a proof rate, the baseline selection's delivered proofs, as read, are unknown or fewer than ${d.smallestProofs[form]}, then the same for the compared selection; for a time-split measure, the measure has no smallest agent time open in smallest_open_hours, else the baseline selection's agent time open, as read, is unknown or under that number, then the same for the compared selection; (4) a number that the measure needs is unknown, or its source was read only to a time before the end of the window, or the number that it divides by is 0, looked at in the baseline, then the compared selection, then ${spreadPeriods}, each in time order; (5) the spread is 0: in each selection that gives the spread, the measure has the same value in each of its periods.`;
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
          reason: `The spread is unknown: the period from ${iso(p.window.from)} to ${iso(p.window.to)} has no value (${v.reason}).`,
        };
      values.push(v.value);
    }
    const low = values.reduce((x, y) => (less(y, x) ? y : x));
    const high = values.reduce((x, y) => (less(x, y) ? y : x));
    const range = minus(high, low);
    if (less(spread, range)) spread = range;
  }
  return { value: spread, reason: null };
}

/**
 * Cases 4 and 5 for one measure, then its verdict: real only above `margin` times the spread. A
 * spread of 0 means that in each selection that gives the spread, the measure has the same value in
 * each of its periods: such periods give no size for chance, and would make any difference at all
 * read real.
 */
function judge(
  input: PreparedInput,
  form: Form,
  margin: Ratio,
  m: Measure,
  blocked: string | null
): MeasureResult {
  const a = m.of(input.baseline.whole);
  const b = m.of(input.compared.whole);
  const difference = a.value === null || b.value === null ? null : minus(b.value, a.value);
  const spread = spreadOf(
    form === "two_selections" ? [input.baseline, input.compared] : [input.baseline],
    m
  );
  const flatReason =
    spread.value?.n === 0n
      ? "The spread is 0: in each selection that gives the spread, the measure has the same value in each of its periods, so the periods give no size for chance."
      : null;
  const reason = blocked ?? a.reason ?? b.reason ?? spread.reason ?? flatReason;
  let verdict: Verdict = "not_verifiable";
  if (reason === null && difference !== null && spread.value !== null) {
    const size = difference.n < 0n ? { n: -difference.n, d: difference.d } : difference;
    const bound = ratio(margin.n * spread.value.n, margin.d * spread.value.d);
    verdict = less(bound, size) ? "real" : "too_small_to_tell";
  }
  return {
    measure: m.name,
    baseline: a.value === null ? null : nearest(a.value),
    baseline_reason: a.reason,
    compared: b.value === null ? null : nearest(b.value),
    compared_reason: b.reason,
    difference: difference === null ? null : nearest(difference),
    spread: spread.value === null ? null : nearest(spread.value),
    spread_reason: spread.reason,
    verdict,
    reason,
  };
}

/**
 * Compares the same measures over two selections of equal length, each of at most 7 days, under
 * the design `d`, and gives the method it applied. It refuses a request that `checkRequest`
 * refuses, and a selection whose periods do not cover it. A difference is real only when its
 * absolute value is larger than the margin times the spread: the largest period value less the
 * smallest, over the before selection's periods, or the larger of the two selections' ranges with
 * no change time. The change time blocks every measure; otherwise the proof rates need the proof
 * minimum, and each time-split measure its own hours minimum.
 */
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
  const margin = decimal(d.margin);
  const prepared: PreparedInput = {
    baseline: { whole: operandsOf(baseline.whole), periods: baseline.periods.map(operandsOf) },
    compared: { whole: operandsOf(compared.whole), periods: compared.periods.map(operandsOf) },
  };
  const shares = sharesOf([baseline, compared].flatMap((s) => [s.whole, ...s.periods]));
  const changed = changeReason(input);
  const proofs = proofReason(input, form, d);
  const hours = d.smallestOpenHours[form];
  return {
    form,
    method: {
      periods,
      margin: d.margin,
      smallest_proofs: d.smallestProofs[form],
      smallest_open_hours: Object.fromEntries(shares.map((m) => [m.name, hours[m.name] ?? null])),
      rule: ruleOf(d, form),
    },
    measures: [
      ...rates.map((m) => judge(prepared, form, margin, m, changed ?? proofs)),
      ...shares.map((m) =>
        judge(prepared, form, margin, m, changed ?? hoursReason(input, form, d, m.name))
      ),
    ],
  };
}
