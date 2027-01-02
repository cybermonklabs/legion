import { expect, test } from "bun:test";
import { boundMultiplier, fitCalibration, type ObservedPair, ownLimit } from "./calibration";

// Controls of the fit rule on simulated experiments that share one score distribution. A held-out
// experiment has more than 5% false alarms exactly when its own limit is above the multiplier, so
// a rule that bounds a new experiment's false alarms lets a held-out experiment with the same noise
// exceed 5% in about 5% of folds. The simulations apply the rule to each experiment's own limit
// (`boundMultiplier`, `ownLimit`), which is what `fitCalibration` does in each fold; the last test
// checks that it does. They use 100 pairs per experiment; the README also gives the rates at 21-42
// pairs, near the smallest counted held-out experiments (the recorded ones have 20-909 judged pairs),
// where heavy tails and ties exceed more.

function random(seed: number) {
  let a = seed >>> 0;
  return () => {
    a = (a + 0x6d2b79f5) >>> 0;
    let t = a;
    t = Math.imul(t ^ (t >>> 15), t | 1);
    t ^= t + Math.imul(t ^ (t >>> 7), t | 61);
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
}

type Draw = (next: () => number) => number;

const halfNormal =
  (scale: number): Draw =>
  (next) =>
    Math.abs(Math.sqrt(-2 * Math.log(1 - next())) * Math.cos(2 * Math.PI * next())) * scale;

// |Cauchy| / 10: heavy tails, with own limits on both sides of 1.
const heavyTailed: Draw = (next) => Math.abs(Math.tan(Math.PI * (next() - 0.5))) / 10;

const experiment = (next: () => number, draw: Draw, n: number) =>
  Array.from({ length: n }, () => draw(next));

const exceeds = (held: readonly number[], multiplier: number) =>
  held.filter((s) => s > multiplier).length * 20 > held.length;

/**
 * For 3 to 9 experiments of 100 scores each, the share of held-out folds over 5%, as the mean over
 * repetitions of each repetition's share, with the standard error of that mean. The repetitions
 * are independent; the folds within one are not, so the error comes from the repetitions.
 */
function heldOutExceedance(seed: number, draw: Draw, reps: number) {
  const next = random(seed);
  const shares: number[] = [];
  for (let training = 2; training <= 8; training++) {
    for (let rep = 0; rep < reps; rep++) {
      const experiments = Array.from({ length: training + 1 }, () => experiment(next, draw, 100));
      const limits = experiments.map((scores) => ownLimit([...scores]) ?? 0);
      let failed = 0;
      for (const [i, held] of experiments.entries()) {
        const multiplier = boundMultiplier(limits.filter((_, j) => j !== i));
        if (multiplier === null) throw new Error("Two or more training experiments give a bound.");
        if (exceeds(held, multiplier)) failed++;
      }
      shares.push(failed / experiments.length);
    }
  }
  const mean = shares.reduce((a, b) => a + b, 0) / shares.length;
  const variance = shares.reduce((a, b) => a + (b - mean) ** 2, 0) / (shares.length - 1);
  return { mean, standardError: Math.sqrt(variance / shares.length) };
}

// Each bound is the rate the rule gives plus four standard errors of the simulated mean, so no
// seed fails it by chance (about 3 in 100,000). The seed is arbitrary.
test.each([
  ["own limits well above 1 (|N| times 3)", halfNormal(3)],
  // The rule before this one floored each own limit at 1 before the log; here own limits sit on
  // both sides of 1, the floor shrank their spread, and 11.1-16.6% of folds exceeded 5% (10,000
  // simulated studies for each number of experiments).
  ["own limits on both sides of 1 (|N| times 0.5)", halfNormal(0.5)],
])(
  "with the same noise in every experiment and %s, about one held-out fold in twenty goes over the limit",
  (_, draw) => {
    const { mean, standardError } = heldOutExceedance(20270101, draw, 200);
    expect(mean).toBeLessThanOrEqual(0.05 + 4 * standardError);
    expect(mean).toBeGreaterThan(0.02);
  }
);

test("with heavy-tailed scores, held-out folds exceed 5% a little more often, and far less than under a floor of 1", () => {
  // The log of a heavy-tailed own limit is skewed to the right, so at this scale the normal
  // prediction bound lets 5.4-6.4% of folds through at 100 pairs (5.2-7.3% at 21-42 pairs; 10,000
  // simulated studies for each number of experiments). The floor of 1 before the log let 9.7-14.2%
  // through at 100 pairs.
  const { mean, standardError } = heldOutExceedance(20270102, heavyTailed, 200);
  expect(mean).toBeLessThanOrEqual(0.065 + 4 * standardError);
});

function pairs(name: string, unchanged: readonly number[]): ObservedPair[] {
  return unchanged.map((score, i) => ({
    experiment: name,
    measure: "part_share:work",
    form: "before_after",
    baseline: [i * 28_800_000, i * 28_800_000 + 14_400_000],
    compared: [i * 28_800_000 + 14_400_000, (i + 1) * 28_800_000],
    unchanged: score,
    doubled: score + 100,
    unchanged_reason: null,
    doubled_reason: null,
  }));
}

test("a planted experiment with twice the noise fails its held-out fold", () => {
  const next = random(7);
  let noisyFails = 0;
  for (let rep = 0; rep < 100; rep++) {
    const quiet = Array.from({ length: 4 }, () => experiment(next, halfNormal(3), 100));
    const noisy = experiment(next, halfNormal(6), 100);
    const limits = quiet.map((scores) => ownLimit([...scores]) ?? 0);
    if (exceeds(noisy, boundMultiplier(limits) ?? Number.POSITIVE_INFINITY)) noisyFails++;
  }
  // The noisier experiment fails in about 99.9% of repetitions at 100 pairs; with 20 pairs in every
  // experiment, in about 77%.
  expect(noisyFails).toBeGreaterThanOrEqual(95);
});

test("each fold of the fit is the bound of the other experiments' own limits", () => {
  const next = random(11);
  const experiments = Array.from({ length: 5 }, (_, i) => experiment(next, halfNormal(i + 1), 40));
  experiments.push(experiment(next, halfNormal(6), 41));
  const [cell] = fitCalibration(experiments.flatMap((scores, i) => pairs(`e${i}`, scores)));
  const limits = experiments.map((scores) => ownLimit([...scores]) ?? 0);
  expect(cell?.folds.map((fold) => fold.multiplier)).toEqual(
    limits.map((_, i) => boundMultiplier(limits.filter((__, j) => j !== i)))
  );
  const noisy = cell?.folds.find((fold) => fold.experiment === "e5");
  if (noisy?.multiplier == null) throw new Error("The noisy fold has no multiplier.");
  expect(noisy.false_alarm?.events).toBe(
    experiments[5]?.filter((s) => s > (noisy.multiplier ?? 0)).length
  );
  expect(cell?.multiplier).toBe(cell?.reason === null ? boundMultiplier(limits) : null);
});
