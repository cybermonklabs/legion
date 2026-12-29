export interface IssueContribution {
  numerator: number;
  denominator: number;
}

export type IssueSample = readonly IssueContribution[] | { reason: string };
export type IssueSamples = Readonly<Partial<Record<string, IssueSample>>>;

const t975 = [
  4.302652729696, 3.182446305284, 2.776445105198, 2.570581835636, 2.446911848792, 2.364624251593,
  2.306004135204, 2.262157162798, 2.228138851965, 2.200985160083, 2.178812829663, 2.160368656462,
  2.144786687917, 2.131449545559, 2.119905299222, 2.109815577833, 2.100922040241, 2.093024054408,
  2.085963447266, 2.079613844728, 2.073873067904, 2.068657610419, 2.063898561628, 2.059538552753,
  2.055529438643, 2.05183051648, 2.048407141795, 2.045229642133, 2.042272456301,
];

function studentFactor(degrees: number) {
  const tabulated = t975[degrees - 2];
  if (tabulated !== undefined) return tabulated;
  const z = 1.959963984540054;
  const d = 1 / degrees;
  return (
    z +
    (z ** 3 + z) * (d / 4) +
    (5 * z ** 5 + 16 * z ** 3 + 3 * z) * (d ** 2 / 96) +
    (3 * z ** 7 + 19 * z ** 5 + 17 * z ** 3 - 15 * z) * (d ** 3 / 384)
  );
}

function issueArm(rows: readonly IssueContribution[]) {
  if (
    rows.some(
      ({ numerator, denominator }) =>
        !Number.isFinite(numerator) ||
        !Number.isFinite(denominator) ||
        numerator < 0 ||
        denominator < 0 ||
        numerator > denominator * (1 + 1e-12)
    )
  ) {
    return { reason: "Issue contributions contain invalid share operands." };
  }
  const contributing = rows.filter((row) => row.denominator > 0);
  const n = contributing.length;
  if (n < 2) return { reason: "Fewer than two issues have a positive denominator." };
  const denominator = contributing.reduce((sum, row) => sum + row.denominator, 0);
  const numerator = contributing.reduce((sum, row) => sum + row.numerator, 0);
  const share = numerator / denominator;
  const variance =
    contributing.reduce((sum, row) => {
      const residual = (row.numerator - share * row.denominator) / denominator;
      return sum + residual ** 2;
    }, 0) *
    (n / (n - 1));
  if (!Number.isFinite(denominator) || !Number.isFinite(share) || !Number.isFinite(variance)) {
    return { reason: "Issue contributions are too large to compute a threshold." };
  }
  return { n, share, variance };
}

export function issueComparison(a: readonly IssueContribution[], b: readonly IssueContribution[]) {
  const baseline = issueArm(a);
  if ("reason" in baseline) return { reason: `Baseline: ${baseline.reason}` };
  const compared = issueArm(b);
  if ("reason" in compared) return { reason: `Compared: ${compared.reason}` };
  const error = Math.sqrt(baseline.variance + compared.variance);
  if (error <= 1e-12 * Math.max(baseline.share, compared.share, 1e-300)) {
    return { reason: "The issue contributions have no measurable variance." };
  }
  return {
    difference: compared.share - baseline.share,
    baseThreshold: studentFactor(baseline.n + compared.n - 2) * error,
  };
}
