/**
 * The arithmetic of row A30's comparison with the base (`e2e/issue-page-acts.multiprocess.e2e.ts`,
 * check `c-acts`, Verification version 20), and the rule by which each round serves the two
 * builds, kept apart from the browser so a unit test reads each rule alone
 * (`e2e/__tests__/acts-interval.test.ts`).
 *
 * A round takes one sample of each build, the head's and the base's, in an order that alternates
 * from round to round (`buildOrder`). The head's change against the base is read as a paired
 * measure: in each round, `ln(head / base)` of that round's two samples; over the rounds, the mean
 * `m` of those logs and its 95 % t-interval `m ± r`, with `r = t(0.975, n - 1) · sd / sqrt(n)`,
 * `n` the rounds that are pairs and `sd` the logs' sample standard deviation. Both ends are turned
 * into a share of the base by `exp(x) - 1`: the interval is `[exp(m - r) - 1, exp(m + r) - 1]`
 * around the change `exp(m) - 1`, so every run computes it alike. Its upper side, `high - change`,
 * is the larger of its two sides, so it is the interval's half-width (`Interval.halfWidth`): the
 * interval is within `NARROW` of the change on either side where that is.
 *
 * Whatever else tells the two builds' ways in apart alternates between them every round too
 * (Verification version 22, `servingOf`): the file of the serving process's dist that a build's
 * page is served from, `index.html` or the document file (`index-b.html`), and the document
 * cookie that asks for the document file (`carriesDocumentCookie`).
 *
 * A set of rounds may stop once it has `MIN_ROUNDS` rounds and either every act's half-width is at
 * most `NARROW` or the set holds `MAX_ROUNDS`; the stopping rule is fixed before the run.
 *
 * A sample that reaches a wait's bound is kept with its round, set and build rather than dropped,
 * since dropping one side of a pair biases the comparison. A round is a pair only where both builds
 * read a time in it; the interval takes the rounds that are pairs. An act with a timeout has no
 * pass whatever its interval, so `mayStop` decides over the acts with no timeout once `MIN_ROUNDS`
 * rounds have run, and `problems` lists every act with a timeout.
 *
 * An A/A run, whose two builds are the same commit (`runOf`), is read two-sided: an act is flagged
 * where its interval lies wholly above 0 % or wholly below it, and fails where its second set lies
 * wholly on the same side as its first. An A/B run is read one-sided: a faster head is no failure.
 *
 * Times are never negative. An act's longest task after the view row reads 0 where the page ran
 * no long task after the row, and the browser reports a long task only from 50 ms (the Long Tasks
 * API), so A30 keeps such a sample, of either build, as at least `LONG_TASK_FLOOR_MS`
 * (`longestTaskSample`, Verification version 23), and no act it compares reads 0 ms against a
 * time: a sample of 0 ms against one above 0 would read an infinite log, and its interval would
 * never be within `NARROW`. A set whose rounds all read one log, both builds 50 ms in every round
 * say, has no spread: its interval is its change alone, of width 0 (`pairedInterval`).
 */

/** The fewest rounds a set takes before it may stop. */
export const MIN_ROUNDS = 10;

/** The most rounds a set takes: no run samples past it. */
export const MAX_ROUNDS = 100;

/** The half-width of an interval, as a share of the change, at or under which an act has been
 *  sampled enough: 5 % on either side. */
export const NARROW = 0.05;

/** The interval's confidence. */
export const CONFIDENCE = 0.95;

/** The two builds A30 samples: the base, served by the base's web build, and the head. */
export type Build = "base" | "head";

const BUILDS: readonly Build[] = ["base", "head"];

/** The order the builds are sampled in during round `round`: base then head, then head then
 *  base, so neither build always goes first. */
export function buildOrder(round: number): readonly [Build, Build] {
  return round % 2 === 0 ? ["base", "head"] : ["head", "base"];
}

/** The part each build plays in a round's serving, from the one process that serves every sample:
 *  `index` is the build whose page that process's `index.html` holds, which a navigation is served
 *  where its context carries no document cookie, and `document` the build whose page the document
 *  file (`index-b.html`) holds, which the round-robin proxy asks for in place of a navigation of a
 *  context that carries the document cookie. */
export interface Serving {
  readonly document: Build;
  readonly index: Build;
}

/** How round `round` serves the builds (Verification version 22): in an even round the head's page
 *  is `index.html` and the base's the document file, and in an odd round the other way round, so
 *  over any two rounds in a row each build is served from each file once, and neither the file nor
 *  the cookie stays with one build. Round 0's is the dist as the Job of check `c-acts` leaves it. */
export function servingOf(round: number): Serving {
  return round % 2 === 0
    ? { document: "base", index: "head" }
    : { document: "head", index: "base" };
}

/** Whether a sample of `build` in round `round` carries the document cookie: the build that round
 *  serves from the document file does, and the other carries none. */
export function carriesDocumentCookie(build: Build, round: number): boolean {
  return servingOf(round).document === build;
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

/** The least a longest-task sample reads, in ms (Verification version 23): the browser reports a
 *  `longtask` entry only for a task of 50 ms or more (the W3C Long Tasks API), so a sample with no
 *  such entry after the view row, which reads 0, had no task that long, and no long task is the
 *  shortest longest task a sample can show. */
export const LONG_TASK_FLOOR_MS = 50;

/** The sample A30 keeps of a longest-task reading, of either build: the reading, or
 *  `LONG_TASK_FLOOR_MS` where it is under that (0 where the page ran no long task after the view
 *  row). A timeout is kept as it is. A30 applies it to the longest-task acts alone: a cold load,
 *  Enter and a press are never floored. */
export function longestTaskSample(reading: ActReading): ActReading {
  return isTimeout(reading) ? reading : Math.max(reading, LONG_TASK_FLOOR_MS);
}

/** The names of the two sets of a run: the first, and the second that a flagged act is sampled in
 *  again. */
export const FIRST_SET = "first set";
export const SECOND_SET = "second set";
export type SetName = typeof FIRST_SET | typeof SECOND_SET;

/** One sample's timeout of an act, kept with the round, set and build it happened in. */
export interface TimeoutRecord {
  readonly build: Build;
  readonly round: number;
  readonly set: SetName;
  readonly words: string;
}

/** One round of an act: each build's reading of it, a time in ms or the timeout it hit. */
export interface Round {
  readonly base: ActReading;
  readonly head: ActReading;
}

/** A round in which both builds read a time. */
export interface Pair {
  readonly base: number;
  readonly head: number;
}

/** The rounds that are pairs: those where neither build timed out. */
export function pairsOf(rounds: readonly Round[]): Pair[] {
  return rounds.flatMap(({ base, head }) =>
    isTimeout(base) || isTimeout(head) ? [] : [{ base, head }]
  );
}

/** The side of 0 % an interval lies wholly on. */
export type Side = "above" | "below";

/** The two kinds of run: an A/B run compares the head's build with the base's; an A/A run's two
 *  builds are the same commit. */
export type RunKind = "A/B" | "A/A";

/** The variables that name the commit of each build: `base` the commit of the base's build,
 *  `head` the commit built into the head's dist (`web/dist`), as the Job of check `c-acts` sets
 *  them. */
export const COMMIT_VARIABLES = {
  base: "VIEWS_ACTS_BASE_COMMIT",
  head: "VIEWS_ACTS_HEAD_COMMIT",
} as const;

const COMMIT = /^[0-9a-f]{40}$/;

/** The commit that variable `name` names, in lower case; refuses a value that is missing or is not
 *  40 hexadecimal characters, naming the variable. */
function commitOf(name: string, value: string | undefined): string {
  const commit = (value ?? "").trim().toLowerCase();
  if (commit === "") {
    throw new Error(
      `${name} is unset or empty: the Job of check c-acts names the commit of each build, the base's in ${COMMIT_VARIABLES.base} and the one built into the head's dist in ${COMMIT_VARIABLES.head}`
    );
  }
  if (!COMMIT.test(commit)) {
    throw new Error(`${name} is "${value}", which is not 40 hexadecimal characters`);
  }
  return commit;
}

/** The two commits of a run and its kind. */
export interface RunCommits {
  readonly base: string;
  readonly head: string;
  readonly kind: RunKind;
}

/** The run's commits from `environment` and its kind, which the commits give and no flag does: an
 *  A/A run is one whose head is the base. Refuses a commit that is missing or malformed, naming its
 *  variable. */
export function runOf(environment: Readonly<Record<string, string | undefined>>): RunCommits {
  const base = commitOf(COMMIT_VARIABLES.base, environment[COMMIT_VARIABLES.base]);
  const head = commitOf(COMMIT_VARIABLES.head, environment[COMMIT_VARIABLES.head]);
  return { base, head, kind: head === base ? "A/A" : "A/B" };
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
 * a share `probability` of the distribution lies. `degrees` need not be whole.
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
// The paired interval of the head's change against the base.

export function mean(samples: readonly number[]): number {
  return samples.reduce((sum, sample) => sum + sample, 0) / samples.length;
}

/** The sample variance, from `n - 1`. */
function sampleVariance(samples: readonly number[]): number {
  const centre = mean(samples);
  return samples.reduce((sum, sample) => sum + (sample - centre) ** 2, 0) / (samples.length - 1);
}

/** The natural logarithm of the head's sample over the base's. Two equal samples read 0, two of
 *  0 ms included. A sample of 0 ms against one above 0 has no finite logarithm: -Infinity where the
 *  head's is the 0, Infinity where the base's is. A30 compares no such pair: a longest task, the
 *  one act that read 0 ms, reads at least `LONG_TASK_FLOOR_MS` (`longestTaskSample`). */
function logRatio(pair: Pair): number {
  if (pair.head === pair.base) return 0;
  return Math.log(pair.head / pair.base);
}

/** The 95 % interval of the head's change against the base's, each as a share of the base's
 *  sample (0.1 is 10 % slower), from the pairs' logs. */
export interface Interval {
  /** The head's change: `exp(m) - 1`, `m` the mean of the pairs' logs. */
  readonly change: number;
  /** The t distribution's degrees of freedom: the pairs less one. */
  readonly degrees: number;
  /** The interval's upper side, `high - change`. Of its two sides it is the larger, since `exp`
   *  grows faster above `m` than below it, so an interval is within `NARROW` of the change on
   *  either side where this is. */
  readonly halfWidth: number;
  /** The interval's upper end: `exp(m + r) - 1`. */
  readonly high: number;
  /** The interval's lower end: `exp(m - r) - 1`. */
  readonly low: number;
  /** The mean `m` of the pairs' logs. */
  readonly mean: number;
  /** The standard error of that mean, `sd / sqrt(n)`, in logs; `r` is the t quantile times it. */
  readonly standardError: number;
}

/** The paired interval of the head's change against the base's: the mean `m` of `ln(head / base)`
 *  over the pairs, and its 95 % t-interval `m ± r` with `r = t(0.975, n - 1) · sd / sqrt(n)`, each
 *  end turned into a share by `exp(x) - 1`. Pairs whose logs are all one finite value have no
 *  spread: `m` is that value and the standard error 0, so `low`, `high` and the change are one
 *  number and the half-width is 0. Needs at least two pairs. */
export function pairedInterval(pairs: readonly Pair[]): Interval {
  if (pairs.length < 2) {
    throw new RangeError(`the paired interval needs two pairs, not ${pairs.length}`);
  }
  const logs = pairs.map(logRatio);
  // A set with no spread is read as such, not through a sum that rounds: 25 logs of ln 2 summed
  // and divided by 25 are not ln 2 again, and would leave a standard error of about 1e-17.
  const [first = 0] = logs;
  const flat = Number.isFinite(first) && logs.every((log) => log === first);
  const centre = flat ? first : mean(logs);
  const standardError = flat ? 0 : Math.sqrt(sampleVariance(logs) / logs.length);
  const degrees = logs.length - 1;
  const reach = tQuantile(1 - (1 - CONFIDENCE) / 2, degrees) * standardError;
  const change = Math.exp(centre) - 1;
  const high = Math.exp(centre + reach) - 1;
  return {
    change,
    degrees,
    halfWidth: high - change,
    high,
    low: Math.exp(centre - reach) - 1,
    mean: centre,
    standardError,
  };
}

/** A set's rounds of an act as the interval reads them: the paired interval over the rounds that
 *  are pairs, and how many rounds and pairs it stands on. */
export interface Comparison {
  readonly interval: Interval;
  readonly pairs: number;
  readonly rounds: number;
}

/** The comparison of `rounds`, or undefined where fewer than two of them are pairs. */
export function compare(rounds: readonly Round[]): Comparison | undefined {
  const pairs = pairsOf(rounds);
  if (pairs.length < 2) return undefined;
  return { interval: pairedInterval(pairs), pairs: pairs.length, rounds: rounds.length };
}

/** The side of 0 % that an interval lies wholly on, or undefined where it holds 0: its lower end
 *  above 0, or its upper end below 0, with no margin. */
export function sideOf(interval: Interval): Side | undefined {
  if (interval.low > 0) return "above";
  if (interval.high < 0) return "below";
  return undefined;
}

/** The side on which the comparison flags the act in a run of `kind`: wholly above 0 % in either
 *  kind, and in an A/A run wholly below 0 % too. In an A/B run a head that is faster flags
 *  nothing. Undefined too where fewer than two rounds are pairs. */
export function flaggedSide(comparison: Comparison | undefined, kind: RunKind): Side | undefined {
  if (comparison === undefined) return undefined;
  const side = sideOf(comparison.interval);
  return side === "above" || kind === "A/A" ? side : undefined;
}

/** Whether the interval is within `NARROW` of the change on either side, as its upper side, the
 *  larger, is. A set with fewer than two pairs has no interval, so it is not narrow. */
export function narrow(comparison: Comparison | undefined): boolean {
  return comparison !== undefined && comparison.interval.halfWidth <= NARROW;
}

// ---------------------------------------------------------------------------------------------
// When a set of rounds may stop.

/** Whether a round has a timeout in either build's reading. */
export function hasTimeout(round: Round): boolean {
  return isTimeout(round.base) || isTimeout(round.head);
}

/** Whether a set may stop, from each act's rounds so far: every act has at least `MIN_ROUNDS`
 *  rounds, and either every act has `MAX_ROUNDS` or every act with no timeout has an interval
 *  within `NARROW`. An act with a timeout has no pass whatever its interval, so it does not hold the
 *  set open past `MIN_ROUNDS`. */
export function mayStop(acts: readonly (readonly Round[])[]): boolean {
  if (acts.some((rounds) => rounds.length < MIN_ROUNDS)) return false;
  if (acts.every((rounds) => rounds.length >= MAX_ROUNDS)) return true;
  return acts
    .filter((rounds) => !rounds.some(hasTimeout))
    .every((rounds) => narrow(compare(rounds)));
}

// ---------------------------------------------------------------------------------------------
// What the row decides.

/** An act's rounds of the first set and, where the first flagged it with no timeout, of the
 *  second. Its comparisons and its timeouts are read from them. */
export interface ActResult {
  readonly first: readonly Round[];
  readonly second?: readonly Round[];
}

/** The timeouts of `rounds`, each kept with its round (from 1), `set` and build. */
function timeoutsInSet(rounds: readonly Round[], set: SetName): TimeoutRecord[] {
  return rounds.flatMap((round, at) =>
    BUILDS.flatMap((build) => {
      const reading = round[build];
      return isTimeout(reading) ? [{ build, round: at + 1, set, words: reading.timedOut }] : [];
    })
  );
}

/** Every timeout the act hit, in the first set and in the second. */
export function timeoutsOf(result: ActResult): TimeoutRecord[] {
  return [
    ...timeoutsInSet(result.first, FIRST_SET),
    ...timeoutsInSet(result.second ?? [], SECOND_SET),
  ];
}

/** Whether any sample of the act timed out in either set. */
export function timedOut(result: ActResult): boolean {
  return [...result.first, ...(result.second ?? [])].some(hasTimeout);
}

/** The side on which the second set confirms the first: both flag the act, on the same side of
 *  0 %. An A/A act whose second set lies on the other side of 0 % is not confirmed. */
function confirmedSide(result: ActResult, kind: RunKind): Side | undefined {
  const side = flaggedSide(compare(result.first), kind);
  if (side === undefined || result.second === undefined) return undefined;
  return flaggedSide(compare(result.second), kind) === side ? side : undefined;
}

/** Whether the act fails: its interval lies wholly on one side of 0 % in the first set and again
 *  on that side in the second, the side being above 0 % in an A/B run and either in an A/A run. */
export function failed(result: ActResult, kind: RunKind): boolean {
  return confirmedSide(result, kind) !== undefined;
}

/** Whether the act has no pass: an interval wider than `NARROW` in a set that the rule ran, at
 *  `MAX_ROUNDS`, or a flagged first set with no second one. An act with a timeout is listed apart
 *  (`problems`), so a flagged first set that a timeout kept from a second does not stand here. */
export function withoutPass(result: ActResult, kind: RunKind): boolean {
  const first = compare(result.first);
  if (first === undefined) return false;
  if (!narrow(first)) return true;
  if (flaggedSide(first, kind) === undefined) return false;
  const second = result.second === undefined ? undefined : compare(result.second);
  if (second === undefined) return !timedOut(result);
  return !narrow(second);
}

/** A share of the base as a percentage with its sign, `+12.3%`. */
function percent(share: number): string {
  if (Number.isNaN(share)) return "undefined";
  if (!Number.isFinite(share)) return `${share > 0 ? "+" : "-"}infinite %`;
  return `${share >= 0 ? "+" : ""}${(share * 100).toFixed(1)}%`;
}

/** A set as a failure names it: its rounds and pairs, the change, its interval and its
 *  half-width. */
function describe(set: string, rounds: readonly Round[]): string {
  const comparison = compare(rounds);
  const counts = `${pairsOf(rounds).length} pairs of ${rounds.length} rounds`;
  if (comparison === undefined) return `${set} ${counts}, too few for an interval`;
  const { interval } = comparison;
  return `${set} ${counts}, change ${percent(interval.change)}, interval ${percent(interval.low)} to ${percent(interval.high)}, half-width ${percent(interval.halfWidth).replace("+", "")}`;
}

function describeSets(result: ActResult): string {
  const parts = [describe(FIRST_SET, result.first)];
  if (result.second !== undefined) parts.push(describe(SECOND_SET, result.second));
  return parts.join("; ");
}

function describeTimeouts(timeouts: readonly TimeoutRecord[]): string {
  return timeouts
    .map((entry) => `${entry.set} round ${entry.round} ${entry.build}: ${entry.words}`)
    .join("; ");
}

/** The failure's lines: each failed act with the side of 0 % it lies on, each act with no pass,
 *  and each act with a timeout, each with its timeouts (where any) and its interval and half-width
 *  in each set it was sampled in. An act may stand in more than one list. */
export function problems(
  results: ReadonlyMap<string, ActResult>,
  kind: RunKind
): {
  readonly failed: string[];
  readonly timedOut: string[];
  readonly withoutPass: string[];
} {
  const acts = [...results];
  return {
    failed: acts.flatMap(([act, result]) => {
      const side = confirmedSide(result, kind);
      return side === undefined
        ? []
        : [`${act}: wholly ${side} 0 % in both sets; ${describeSets(result)}`];
    }),
    timedOut: acts
      .filter(([, result]) => timedOut(result))
      .map(
        ([act, result]) =>
          `${act}: ${describeTimeouts(timeoutsOf(result))}; ${describeSets(result)}`
      ),
    withoutPass: acts
      .filter(([, result]) => withoutPass(result, kind))
      .map(([act, result]) => `${act}: ${describeSets(result)}`),
  };
}

/** One set of an act as the row prints it: its rounds and pairs, the change, interval and
 *  half-width where two rounds are pairs, and every round's readings. */
export interface SetReport {
  readonly change?: number;
  readonly halfWidth?: number;
  readonly high?: number;
  readonly low?: number;
  readonly pairs: number;
  readonly rounds: number;
  readonly samples: readonly Round[];
}

function reportSet(rounds: readonly Round[]): SetReport {
  const comparison = compare(rounds);
  return {
    ...(comparison === undefined
      ? {}
      : {
          change: comparison.interval.change,
          halfWidth: comparison.interval.halfWidth,
          high: comparison.interval.high,
          low: comparison.interval.low,
        }),
    pairs: pairsOf(rounds).length,
    rounds: rounds.length,
    samples: [...rounds],
  };
}

/** An act as the row prints it: its first set, whether that flagged it and on which side (in a run
 *  of `kind`), the second set where it ran, and any timeouts its samples hit. */
export interface ActReport extends SetReport {
  readonly flagged: boolean;
  readonly second?: SetReport;
  readonly side?: Side;
  readonly timeouts: readonly TimeoutRecord[];
}

export function report(result: ActResult, kind: RunKind): ActReport {
  const side = flaggedSide(compare(result.first), kind);
  return {
    ...reportSet(result.first),
    flagged: side !== undefined,
    ...(result.second === undefined ? {} : { second: reportSet(result.second) }),
    ...(side === undefined ? {} : { side }),
    timeouts: timeoutsOf(result),
  };
}

/** `JSON.stringify` for a report: a number that is not finite (a share of a sample of 0 ms) is
 *  written as its word, where JSON would write null. */
export function reportJson(value: unknown): string {
  return JSON.stringify(value, (_key, item: unknown) =>
    typeof item === "number" && !Number.isFinite(item) ? String(item) : item
  );
}
