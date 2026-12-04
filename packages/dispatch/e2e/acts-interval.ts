/**
 * The arithmetic of row A30's comparison with the base (`e2e/issue-page-acts.multiprocess.e2e.ts`,
 * check `c-acts`), kept apart from the browser so a unit test reads each rule alone
 * (`e2e/__tests__/acts-interval.test.ts`).
 *
 * Each act is sampled round-robin from two builds, the head's and the base's. The head's change
 * against the base is the head's mean over the base's, less one, and its 95 % interval comes from
 * Welch's t-test on the two builds' means: the difference of the means, its standard error
 * `sqrt(s_h² / n_h + s_b² / n_b)`, the Welch-Satterthwaite degrees of freedom, and the two-sided
 * 95 % quantile of the t distribution at those degrees. The interval and its half-width are then
 * divided by the base's mean, so both read as a share of the base. A set of samples may stop once
 * every act has at least `MIN_SAMPLES` of each build and either every act's half-width is at most
 * `NARROW` or the set holds `MAX_SAMPLES`.
 *
 * A sample that reaches a wait's bound is kept with its round, set and build rather than dropped,
 * since dropping one side of a pair biases the comparison. Intervals take the timed samples alone;
 * an act with a timeout has no pass whatever its interval, so `mayStop` decides over the acts with
 * no timeout once `MIN_SAMPLES` rounds have run, and `problems` lists every act with a timeout.
 *
 * Times are never negative. A base that averages 0 ms has no share to divide by: a change of
 * 0 ms reads as 0, and any other as an infinite share, which is never within `NARROW`.
 */

/** The fewest samples of each build a set takes before it may stop. */
export const MIN_SAMPLES = 10;

/** The most samples of each build a set takes. */
export const MAX_SAMPLES = 40;

/** The half-width of an interval, as a share of the base's mean, at or under which an act has
 *  been sampled enough: 5 % of the base's mean on either side. */
export const NARROW = 0.05;

/** The interval's confidence. */
export const CONFIDENCE = 0.95;

/** The two builds A30 samples: the base, served by the base's web build, and the head. */
export type Build = "base" | "head";

/** The order the builds are sampled in during round `round`: base then head, then head then
 *  base, so neither build always goes first. */
export function buildOrder(round: number): readonly [Build, Build] {
  return round % 2 === 0 ? ["base", "head"] : ["head", "base"];
}

/** A sample of an act that reached a wait's bound instead of returning a time. */
export interface ActTimeout {
  readonly timedOut: string;
}

/** One sample's reading of an act: its time in ms, or the timeout it hit. */
export type ActReading = number | ActTimeout;

/** Whether a sample's reading is a timeout rather than a time in ms. */
export function isTimeout(reading: ActReading): reading is ActTimeout {
  return typeof reading !== "number";
}

/** One sample's timeout of an act, kept with the round, set and build it happened in. */
export interface TimeoutRecord {
  readonly build: Build;
  readonly round: number;
  readonly set: string;
  readonly words: string;
}

/** One set's outcome for an act: its comparison (undefined where fewer than two timed samples of
 *  either build remain after timeouts) and every timeout the act hit in the set. */
export interface SetOutcome {
  readonly comparison?: Comparison;
  readonly timeouts: readonly TimeoutRecord[];
}

// ---------------------------------------------------------------------------------------------
// The t distribution's quantile, from the regularised incomplete beta function.

/** The coefficients of Lanczos's approximation of the gamma function, g = 7, nine terms. */
const LANCZOS = [
  0.99999999999980993, 676.5203681218851, -1259.1392167224028, 771.32342877765313,
  -176.61502916214059, 12.507343278686905, -0.13857109526572012, 9.9843695780195716e-6,
  1.5056327351493116e-7,
];

/** The natural logarithm of the gamma function at `x`, for `x` above 0. */
function lnGamma(x: number): number {
  if (x < 0.5) {
    // The reflection formula takes an argument below one half to one above it.
    return Math.log(Math.PI / Math.sin(Math.PI * x)) - lnGamma(1 - x);
  }
  const z = x - 1;
  let series = LANCZOS[0] ?? 0;
  for (let term = 1; term < LANCZOS.length; term += 1) {
    series += (LANCZOS[term] ?? 0) / (z + term);
  }
  const shifted = z + 7.5;
  return 0.5 * Math.log(2 * Math.PI) + (z + 0.5) * Math.log(shifted) - shifted + Math.log(series);
}

/** The most steps the continued fraction takes. It converges in about the square root of the
 *  larger shape, so this holds shapes of billions. */
const FRACTION_STEPS = 10_000;

/** The continued fraction of the incomplete beta function, evaluated by the modified Lentz
 *  method, as numerical references give it (Press et al., Numerical Recipes, `betacf`). */
function betaFraction(x: number, a: number, b: number): number {
  const tiny = 1e-300;
  const sum = a + b;
  const above = a + 1;
  const below = a - 1;
  let c = 1;
  let d = 1 - (sum * x) / above;
  if (Math.abs(d) < tiny) d = tiny;
  d = 1 / d;
  let fraction = d;
  for (let step = 1; step <= FRACTION_STEPS; step += 1) {
    const double = 2 * step;
    // The even term of the fraction, then the odd one.
    let term = (step * (b - step) * x) / ((below + double) * (a + double));
    d = 1 + term * d;
    if (Math.abs(d) < tiny) d = tiny;
    c = 1 + term / c;
    if (Math.abs(c) < tiny) c = tiny;
    d = 1 / d;
    fraction *= d * c;
    term = (-(a + step) * (sum + step) * x) / ((a + double) * (above + double));
    d = 1 + term * d;
    if (Math.abs(d) < tiny) d = tiny;
    c = 1 + term / c;
    if (Math.abs(c) < tiny) c = tiny;
    d = 1 / d;
    const change = d * c;
    fraction *= change;
    if (Math.abs(change - 1) < 1e-15) return fraction;
  }
  throw new RangeError(
    `the incomplete beta function's fraction at x=${x}, a=${a}, b=${b} did not converge in ${FRACTION_STEPS} steps`
  );
}

/** The regularised incomplete beta function `I_x(a, b)`, for `x` from 0 to 1 and `a` and `b`
 *  above 0. */
function regularisedBeta(x: number, a: number, b: number): number {
  if (x <= 0) return 0;
  if (x >= 1) return 1;
  const front = Math.exp(
    a * Math.log(x) + b * Math.log1p(-x) - (lnGamma(a) + lnGamma(b) - lnGamma(a + b))
  );
  // The fraction converges quickly below the distribution's mean; above it, the other tail does.
  if (x < (a + 1) / (a + b + 2)) return (front * betaFraction(x, a, b)) / a;
  return 1 - (front * betaFraction(1 - x, b, a)) / b;
}

/**
 * The quantile of Student's t distribution at `degrees` degrees of freedom: the `t` below which
 * a share `probability` of the distribution lies. `degrees` need not be whole, as Welch's are
 * not.
 *
 * The share of the distribution within `±t` is `I_y(1/2, degrees / 2)` at `y = t² / (degrees +
 * t²)`, which grows with `y`, so the `y` that holds the share `2 * probability - 1` is found by
 * bisection and read back as `t = sqrt(degrees * y / (1 - y))`.
 */
export function tQuantile(probability: number, degrees: number): number {
  if (!(probability > 0 && probability < 1)) {
    throw new RangeError(`a quantile's probability lies between 0 and 1, not ${probability}`);
  }
  if (!(degrees > 0)) {
    throw new RangeError(`a t distribution has degrees of freedom above 0, not ${degrees}`);
  }
  if (probability === 0.5) return 0;
  if (probability < 0.5) return -tQuantile(1 - probability, degrees);
  const within = 2 * probability - 1;
  let low = 0;
  let high = 1;
  for (let step = 0; step < 200; step += 1) {
    const middle = (low + high) / 2;
    if (regularisedBeta(middle, 0.5, degrees / 2) < within) low = middle;
    else high = middle;
  }
  const y = (low + high) / 2;
  return Math.sqrt((degrees * y) / (1 - y));
}

// ---------------------------------------------------------------------------------------------
// The interval of the head's change against the base.

export function mean(samples: readonly number[]): number {
  return samples.reduce((sum, sample) => sum + sample, 0) / samples.length;
}

/** The sample variance, from `n - 1`. */
function sampleVariance(samples: readonly number[]): number {
  const centre = mean(samples);
  return samples.reduce((sum, sample) => sum + (sample - centre) ** 2, 0) / (samples.length - 1);
}

/** `amount` as a share of the base's mean `baseMean`. */
function shareOf(amount: number, baseMean: number): number {
  if (baseMean === 0) {
    if (amount === 0) return 0;
    return amount > 0 ? Number.POSITIVE_INFINITY : Number.NEGATIVE_INFINITY;
  }
  return amount / baseMean;
}

/** The 95 % interval of the head's mean change against the base's, each as a share of the base's
 *  mean (0.1 is 10 % slower). */
export interface Interval {
  /** The head's mean change: its mean less the base's, over the base's. */
  readonly change: number;
  /** The Welch-Satterthwaite degrees of freedom; null where neither build's samples differ from
   *  one another, so the standard error is 0 and no quantile is read. */
  readonly degrees: number | null;
  /** The head's mean less the base's, in the samples' own unit. */
  readonly difference: number;
  /** Half the interval's width. */
  readonly halfWidth: number;
  /** The interval's upper end. */
  readonly high: number;
  /** The interval's lower end. */
  readonly low: number;
  /** The standard error of the difference, in the samples' own unit. */
  readonly standardError: number;
}

/** Welch's interval of the head's change against the base's, from each build's samples. Each
 *  needs at least two. */
export function welchInterval(head: readonly number[], base: readonly number[]): Interval {
  if (head.length < 2 || base.length < 2) {
    throw new RangeError(
      `Welch's interval needs two samples of each build, not ${head.length} and ${base.length}`
    );
  }
  const baseMean = mean(base);
  const difference = mean(head) - baseMean;
  const headTerm = sampleVariance(head) / head.length;
  const baseTerm = sampleVariance(base) / base.length;
  const standardError = Math.sqrt(headTerm + baseTerm);
  let degrees: number | null = null;
  let reach = 0;
  if (standardError > 0) {
    degrees =
      (headTerm + baseTerm) ** 2 /
      (headTerm ** 2 / (head.length - 1) + baseTerm ** 2 / (base.length - 1));
    reach = tQuantile(1 - (1 - CONFIDENCE) / 2, degrees) * standardError;
  }
  return {
    change: shareOf(difference, baseMean),
    degrees,
    difference,
    halfWidth: shareOf(reach, baseMean),
    high: shareOf(difference + reach, baseMean),
    low: shareOf(difference - reach, baseMean),
    standardError,
  };
}

/** One build's samples of an act, as the row prints them. */
export interface Summary {
  readonly count: number;
  readonly mean: number;
  readonly samples: readonly number[];
}

/** The head's samples of an act against the base's, with the interval of the head's change. */
export interface Comparison {
  readonly base: Summary;
  readonly head: Summary;
  readonly interval: Interval;
}

export function compare(head: readonly number[], base: readonly number[]): Comparison {
  return {
    base: { count: base.length, mean: mean(base), samples: [...base] },
    head: { count: head.length, mean: mean(head), samples: [...head] },
    interval: welchInterval(head, base),
  };
}

/** Whether the interval lies wholly above 0 %: its lower end is above 0, with no margin. */
export function flagged(comparison: Comparison): boolean {
  return comparison.interval.low > 0;
}

/** Whether the interval is within `NARROW` of the base's mean on either side. */
export function narrow(comparison: Comparison): boolean {
  return comparison.interval.halfWidth <= NARROW;
}

// ---------------------------------------------------------------------------------------------
// When a set of samples may stop.

/** The samples of each build for one act. */
export interface ActSamples {
  readonly base: readonly number[];
  readonly head: readonly number[];
  readonly timeouts?: readonly TimeoutRecord[];
}

/** How many rounds of `build` the act has completed: its timed samples plus its timeouts. */
function buildRounds(act: ActSamples, build: Build): number {
  const timedOut = (act.timeouts ?? []).filter((entry) => entry.build === build).length;
  return act[build].length + timedOut;
}

/** Whether a set may stop: every act has completed at least `MIN_SAMPLES` rounds of each build,
 *  and among the acts with no timeout either every act's interval is within `NARROW` or every act
 *  has completed `MAX_SAMPLES` rounds of each build. An act with a timeout has no pass whatever its
 *  interval, so it does not hold the set open past `MIN_SAMPLES`. */
export function mayStop(acts: readonly ActSamples[]): boolean {
  const counts = acts.map((act) => Math.min(buildRounds(act, "head"), buildRounds(act, "base")));
  if (counts.some((count) => count < MIN_SAMPLES)) return false;
  const clean = acts.filter((act) => (act.timeouts?.length ?? 0) === 0);
  if (clean.length === 0) return true;
  const cleanCounts = clean.map((act) => Math.min(act.head.length, act.base.length));
  if (cleanCounts.every((count) => count >= MAX_SAMPLES)) return true;
  return clean.every((act) => narrow(compare(act.head, act.base)));
}

// ---------------------------------------------------------------------------------------------
// What the row decides.

/** An act's first set, its second where the first flagged it with no timeout, and any timeouts its
 *  samples hit. A set is undefined where fewer than two timed samples of either build remain after
 *  timeouts. */
export interface ActResult {
  readonly first?: Comparison;
  readonly second?: Comparison;
  readonly timeouts?: readonly TimeoutRecord[];
}

/** Whether the act fails: its interval lies wholly above 0 % in the first set and again in the
 *  second. */
export function failed(result: ActResult): boolean {
  return (
    result.first !== undefined &&
    flagged(result.first) &&
    result.second !== undefined &&
    flagged(result.second)
  );
}

/** Whether any sample of the act timed out in either set. */
export function timedOut(result: ActResult): boolean {
  return (result.timeouts?.length ?? 0) > 0;
}

/** Whether the act has no pass: an interval wider than `NARROW` in a set that the rule ran, at
 *  `MAX_SAMPLES` of each build, or a flagged first set with no second one. */
export function withoutPass(result: ActResult): boolean {
  if (result.first === undefined) return false;
  if (!narrow(result.first)) return true;
  if (!flagged(result.first)) return false;
  if (result.second === undefined) return !timedOut(result);
  return !narrow(result.second);
}

/** A share of the base as a percentage with its sign, `+12.3%`. */
function percent(share: number): string {
  if (!Number.isFinite(share)) return `${share > 0 ? "+" : "-"}infinite %`;
  return `${share >= 0 ? "+" : ""}${(share * 100).toFixed(1)}%`;
}

/** A set as a failure names it: the means, the change, its interval and its half-width. */
function describe(comparison: Comparison): string {
  const { base, head, interval } = comparison;
  return `head mean ${head.mean.toFixed(1)} ms of ${head.count} samples, base mean ${base.mean.toFixed(1)} ms of ${base.count}, change ${percent(interval.change)}, interval ${percent(interval.low)} to ${percent(interval.high)}, half-width ${percent(interval.halfWidth).replace("+", "")}`;
}

function describeSets(result: ActResult): string {
  const parts: string[] = [];
  if (result.first !== undefined) parts.push(`first set ${describe(result.first)}`);
  if (result.second !== undefined) parts.push(`second set ${describe(result.second)}`);
  return parts.join("; ");
}

function describeTimeouts(timeouts: readonly TimeoutRecord[]): string {
  return timeouts
    .map((entry) => `${entry.set} round ${entry.round} ${entry.build}: ${entry.words}`)
    .join("; ");
}

/** The failure's lines: each failed act, each act with no pass, and each act with a timeout, each
 *  with its timeouts (where any) and its interval and half-width in each set it was sampled in. An
 *  act may stand in more than one list. */
export function problems(results: ReadonlyMap<string, ActResult>): {
  readonly failed: string[];
  readonly timedOut: string[];
  readonly withoutPass: string[];
} {
  const lines = (which: (result: ActResult) => boolean) =>
    [...results]
      .filter(([, result]) => which(result))
      .map(([act, result]) => `${act}: ${describeSets(result)}`);
  const timedOutLines = [...results]
    .filter(([, result]) => timedOut(result))
    .map(([act, result]) => {
      const sets = describeSets(result);
      const entries = describeTimeouts(result.timeouts ?? []);
      return sets === "" ? `${act}: ${entries}` : `${act}: ${entries}; ${sets}`;
    });
  return { failed: lines(failed), timedOut: timedOutLines, withoutPass: lines(withoutPass) };
}

/** An act as the row prints it: each build's samples, the interval and its half-width, whether
 *  the first set flagged it, the second set where it did, and any timeouts its samples hit. */
export interface ActReport {
  readonly base?: Summary;
  readonly flagged: boolean;
  readonly head?: Summary;
  readonly interval?: Interval;
  readonly second?: Comparison;
  readonly timeouts: readonly TimeoutRecord[];
}

export function report(result: ActResult): ActReport {
  return {
    ...(result.first ?? {}),
    flagged: result.first !== undefined && flagged(result.first),
    ...(result.second === undefined ? {} : { second: result.second }),
    timeouts: [...(result.timeouts ?? [])],
  };
}

/** `JSON.stringify` for a report: a number that is not finite (a share of a base of 0 ms) is
 *  written as its word, where JSON would write null. */
export function reportJson(value: unknown): string {
  return JSON.stringify(value, (_key, item: unknown) =>
    typeof item === "number" && !Number.isFinite(item) ? String(item) : item
  );
}
