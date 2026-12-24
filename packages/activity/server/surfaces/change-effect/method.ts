import type { Distribution, EffectInput, EffectResponse } from "./contract";

export interface EffectEvidence {
  baseline: { total: number | null; samples: number[] };
  comparison: { total: number | null; samples: number[] };
  destination: EffectResponse["destination"];
  changes: EffectResponse["changes"];
  coverage: EffectResponse["coverage"];
}

function distribution({ total, samples }: EffectEvidence["baseline"]): Distribution {
  if (samples.some((value) => !Number.isFinite(value) || value < 0)) {
    throw new Error("The source returned an invalid duration.");
  }
  if (total !== null && (!Number.isSafeInteger(total) || total < samples.length)) {
    throw new Error("The source returned an invalid sample count.");
  }
  const sorted = samples.toSorted((a, b) => a - b);
  const nearestRank = (p: number) => sorted[Math.ceil(sorted.length * p) - 1] ?? null;
  return {
    total,
    measured: sorted.length,
    min: sorted[0] ?? null,
    p25: nearestRank(0.25),
    median: nearestRank(0.5),
    p75: nearestRank(0.75),
    p90: nearestRank(0.9),
    max: sorted.at(-1) ?? null,
  };
}

export function compare(input: EffectInput, evidence: EffectEvidence): EffectResponse {
  const baseline = distribution(evidence.baseline);
  const comparison = distribution(evidence.comparison);
  const reasons: string[] = [];
  let verdict: EffectResponse["verdict"] = "not-verifiable";
  const observed = evidence.destination;
  const destination =
    observed.state === "observed" &&
    observed.revision !== null &&
    observed.revision !== input.revision
      ? { ...observed, state: "mismatch" as const }
      : observed;

  if (destination.state === "mismatch") {
    verdict = "not-met";
    reasons.push("The destination evidence does not match the selected revision and destination.");
  } else {
    if (
      destination.state !== "observed" ||
      destination.at === null ||
      destination.revision === null
    ) {
      reasons.push("No independent observation shows this revision at the intended destination.");
    }
    if (Date.parse(input.baseline.to) > Date.parse(input.changeAt)) {
      reasons.push("The baseline ends after the change.");
    }
    if (Date.parse(input.comparison.from) < Date.parse(input.changeAt)) {
      reasons.push("The comparison starts before the change.");
    }
    if (destination.at !== null) {
      const arrival = Date.parse(destination.at);
      if (arrival > Date.parse(input.cutoff))
        reasons.push("The destination observation is after the cutoff.");
      if (arrival < Date.parse(input.changeAt))
        reasons.push("The destination observation is before the change.");
      if (arrival > Date.parse(input.comparison.from)) {
        reasons.push("The comparison starts before the destination saw the selected revision.");
      }
    }
    for (const [name, sample] of [
      ["baseline", baseline],
      ["comparison", comparison],
    ] as const) {
      if (sample.total === null) reasons.push(`The ${name} population is unknown.`);
      if (sample.measured < input.criteria.minSamples) {
        reasons.push(
          `The ${name} has ${sample.measured} measured results. It needs at least ${input.criteria.minSamples}.`
        );
      }
      if (
        sample.total !== null &&
        sample.total > 0 &&
        (sample.total - sample.measured) * 100 > input.criteria.maxMissingPercent * sample.total
      ) {
        reasons.push(`The ${name} exceeds the stated missing-data limit.`);
      }
    }
    if (
      reasons.length === 0 &&
      baseline.median !== null &&
      comparison.median !== null &&
      baseline.p90 !== null &&
      comparison.p90 !== null
    ) {
      const { medianPercent, medianMinutes, p90Percent, p90Minutes } = input.criteria;
      const relativeMet =
        medianPercent !== null && comparison.median <= (baseline.median * medianPercent) / 100;
      const absoluteMet = medianMinutes !== null && comparison.median <= medianMinutes * 60_000;
      if ((medianPercent !== null || medianMinutes !== null) && !relativeMet && !absoluteMet) {
        reasons.push("The comparison median does not meet the stated limit.");
      }
      if (p90Percent != null && comparison.p90 > (baseline.p90 * p90Percent) / 100) {
        reasons.push("The comparison 90th percentile exceeds the limit relative to the baseline.");
      }
      if (p90Minutes != null && comparison.p90 > p90Minutes * 60_000) {
        reasons.push("The comparison 90th percentile exceeds the stated duration limit.");
      }
      verdict = reasons.length === 0 ? "met" : "not-met";
      if (verdict === "met") reasons.push("The comparison meets the stated duration limits.");
    }
  }
  return {
    input,
    verdict,
    reasons,
    baseline,
    comparison,
    destination,
    changes: evidence.changes,
    coverage: evidence.coverage,
  };
}
