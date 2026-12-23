export interface RoundReceipt {
  repo: string;
  number: number;
  id: string;
  kind: "check" | "review";
  label: string;
  verdict: string;
  revision: string;
  workflow: string;
  run_id: string | null;
  attempt: number | null;
  at: number;
  started_at_ms: number | null;
  ended_at_ms: number | null;
  source: string;
}

export interface RoundGap {
  afterId: string;
  beforeId: string;
  gapMs: number;
}

export function comparableGaps(rows: readonly RoundReceipt[]): RoundGap[] {
  const series = new Map<string, Map<number, RoundReceipt | null>>();
  for (const row of rows) {
    if (row.kind !== "check" || !row.attempt || !row.run_id || !row.revision || !row.label)
      continue;
    const key = JSON.stringify([row.repo, row.number, row.run_id, row.revision, row.label]);
    let attempts = series.get(key);
    if (!attempts) {
      attempts = new Map();
      series.set(key, attempts);
    }
    attempts.set(row.attempt, attempts.has(row.attempt) ? null : row);
  }
  const gaps: RoundGap[] = [];
  for (const attempts of series.values()) {
    for (const [attempt, current] of attempts) {
      const previous = attempts.get(attempt - 1);
      if (
        previous?.started_at_ms == null ||
        previous.ended_at_ms == null ||
        current?.started_at_ms == null ||
        previous.started_at_ms > previous.ended_at_ms ||
        previous.ended_at_ms > current.started_at_ms
      )
        continue;
      gaps.push({
        afterId: previous.id,
        beforeId: current.id,
        gapMs: current.started_at_ms - previous.ended_at_ms,
      });
    }
  }
  return gaps;
}
