export interface CohortRow {
  project: string;
  issue_key: string;
  title: string;
  issue_type: string;
  status: string;
  first_claim_ms: number | null;
  durations: [string, number][];
}

export interface OpenIssueDuration {
  key: string;
  title: string;
  project: string;
  issueType: string;
  status: string;
  sampleCount: number;
  remainingSampleCount: number;
  rangeMs: [number, number] | null;
}

export interface TreeRangeUnavailable {
  code: "no_open_issues" | "insufficient_comparable_cases" | "insufficient_remaining_cases";
  comparableCases: number;
}

export const minimumSamples = 5;
const draws = 4096;

function middleHalf(sorted: ArrayLike<number>): [number, number] {
  function quantile(q: number) {
    const rank = (sorted.length - 1) * q;
    const floor = Math.floor(rank);
    const low = sorted[floor] ?? 0;
    return low + ((sorted[Math.ceil(rank)] ?? low) - low) * (rank - floor);
  }
  return [quantile(0.25), quantile(0.75)];
}

export function estimate(rows: readonly CohortRow[], at: number) {
  const remaining: number[][] = [];
  const issues = rows.map<OpenIssueDuration>((row) => {
    const ordered = row.durations.map(([, duration]) => Number(duration)).sort((a, b) => a - b);
    const age = row.first_claim_ms == null ? 0 : Math.max(0, at - row.first_claim_ms);
    const stillOpen =
      age === 0
        ? ordered
        : ordered.filter((duration) => duration > age).map((duration) => duration - age);
    remaining.push(stillOpen);
    return {
      key: row.issue_key,
      title: row.title,
      project: row.project,
      issueType: row.issue_type,
      status: row.status,
      sampleCount: ordered.length,
      remainingSampleCount: stillOpen.length,
      rangeMs: ordered.length >= minimumSamples ? middleHalf(ordered) : null,
    };
  });
  if (!remaining.length || remaining.some((samples) => samples.length < minimumSamples)) {
    const comparable = new Set<string>();
    for (const row of rows) for (const [key] of row.durations) comparable.add(key);
    const code: TreeRangeUnavailable["code"] = !remaining.length
      ? "no_open_issues"
      : issues.some((issue) => issue.sampleCount < minimumSamples)
        ? "insufficient_comparable_cases"
        : "insufficient_remaining_cases";
    return {
      issues,
      treeRangeMs: null,
      treeRangeUnavailable: { code, comparableCases: comparable.size },
    };
  }

  // Fixed seed keeps the same source rows from showing different dates on refresh.
  const latest = new Float64Array(draws);
  let seed = 0x48a05;
  for (let i = 0; i < draws; i++) {
    let last = 0;
    for (const samples of remaining) {
      seed = (Math.imul(seed, 1_664_525) + 1_013_904_223) >>> 0;
      last = Math.max(last, samples[Math.floor((seed / 2 ** 32) * samples.length)] ?? 0);
    }
    latest[i] = at + last;
  }
  return { issues, treeRangeMs: middleHalf(latest.sort()), treeRangeUnavailable: null };
}
