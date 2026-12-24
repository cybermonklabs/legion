import { type Distribution, type EffectInput, type EffectResponse, methodRules } from "./contract";

type Cohort = { total: number | null; failed: number | null; samples: number[] };

export interface EffectEvidence {
  baseline: Cohort;
  comparison: Cohort;
  destination: EffectResponse["destination"];
  changes: EffectResponse["changes"];
  containment: EffectResponse["containment"];
  criteriaRecord: EffectResponse["criteriaRecord"];
  coverage: EffectResponse["coverage"];
}

function distribution({ total, failed, samples }: Cohort): Distribution {
  if (samples.some((value) => !Number.isFinite(value) || value < 0)) {
    throw new Error("The source returned an invalid duration.");
  }
  if (
    (failed !== null && (!Number.isSafeInteger(failed) || failed < 0)) ||
    (total !== null && (!Number.isSafeInteger(total) || total < samples.length + (failed ?? 0)))
  ) {
    throw new Error("The source returned an invalid sample count.");
  }
  const sorted = samples.toSorted((a, b) => a - b);
  const nearestRank = (p: number) => sorted[Math.ceil(sorted.length * p) - 1] ?? null;
  return {
    total,
    measured: sorted.length,
    failed,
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
    const selected =
      input.changeKind === "merge"
        ? evidence.changes.find((row) => row.number === input.number && row.at !== null)
        : undefined;
    if (selected?.at && Date.parse(selected.at) !== Date.parse(input.changeAt)) {
      reasons.push(
        `The change time is not the recorded merge time of pull request #${selected.number} (${selected.at}).`
      );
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
      const expected = sample.total === null ? null : sample.total - (sample.failed ?? 0);
      if (
        expected !== null &&
        expected > 0 &&
        (expected - sample.measured) * 100 > input.criteria.maxMissingPercent * expected
      ) {
        reasons.push(`The ${name} exceeds the stated missing-data limit.`);
      }
      if (
        sample.total &&
        sample.failed !== null &&
        sample.failed * 100 > methodRules.maxFailedPercent * sample.total
      ) {
        reasons.push(
          `More than ${methodRules.maxFailedPercent}% of the ${name}'s attempts failed (${sample.failed} of ${sample.total}), so its successful runs are not a representative sample.`
        );
      }
    }
    const { containment } = evidence;
    const checked = containment
      ? containment.contains + containment.lacks + containment.unchecked
      : 0;
    if (
      containment &&
      checked > 0 &&
      (containment.lacks + containment.unchecked) * 100 >
        methodRules.maxWithoutChangePercent * checked
    ) {
      reasons.push(
        `${containment.lacks} of ${checked} comparison attempts ran a revision without the change${
          containment.unchecked > 0
            ? ` and ${containment.unchecked} are not yet checked against GitHub; run the comparison again in a few minutes to finish the check`
            : ""
        }. Over ${methodRules.maxWithoutChangePercent}% of attempts are not known to contain the change, so the comparison does not measure it.`
      );
    }
    if (
      baseline.total &&
      comparison.total &&
      baseline.failed !== null &&
      comparison.failed !== null &&
      comparison.failed * baseline.total > baseline.failed * comparison.total
    ) {
      reasons.push(
        `A larger share of attempts failed in the comparison (${comparison.failed} of ${comparison.total}) than in the baseline (${baseline.failed} of ${baseline.total}), so the two windows measure different populations.`
      );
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
    containment: evidence.containment,
    criteriaRecord: evidence.criteriaRecord,
    coverage: evidence.coverage,
  };
}
