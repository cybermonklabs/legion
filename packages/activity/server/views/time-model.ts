export interface HostCoverageRow {
  host: string;
  sessions: number;
  pending: number | null;
  hasCut: 0 | 1;
}

export interface Seconds {
  workingSeconds: number;
  waitingSeconds: number;
  missingSeconds: number;
}

export interface SplitRow extends Seconds {
  host: string;
  issue: string;
  role: string;
  day: string;
  attribution: "visit" | "claim" | "inherited" | "shared" | "unattributed";
}

export interface SessionTimeRow {
  host: string;
  sessionId: string;
  role: string;
  workingSeconds: number;
  waitingSeconds: number;
}

export interface TimeSummary {
  coverage: {
    hosts: { host: string; sessions: number; pending: number | null; complete: boolean }[];
    eligibleSessions: number;
    excludedSessions: number;
  };
  rows: SplitRow[];
  direct: Seconds | null;
  other: { inherited: Seconds; shared: Seconds; unattributed: Seconds } | null;
  sessionRows: SessionTimeRow[];
}

export function isComplete(row: HostCoverageRow) {
  return row.pending !== null && Number(row.pending) === 0 && Number(row.hasCut) === 1;
}

export function summarizeTime(
  hosts: readonly HostCoverageRow[],
  split: readonly SplitRow[],
  sessions: readonly SessionTimeRow[]
): TimeSummary {
  const covered = new Set<string>();
  let eligibleSessions = 0;
  let excludedSessions = 0;
  const hostRows = hosts.map((row) => {
    const complete = isComplete(row);
    const count = Number(row.sessions);
    if (complete) {
      covered.add(row.host);
      eligibleSessions += count;
    } else excludedSessions += count;
    return {
      host: row.host,
      sessions: count,
      pending: row.pending === null ? null : Number(row.pending),
      complete,
    };
  });
  const rows = split.filter((row) => covered.has(row.host));
  const direct: Seconds = { workingSeconds: 0, waitingSeconds: 0, missingSeconds: 0 };
  const other = {
    inherited: { workingSeconds: 0, waitingSeconds: 0, missingSeconds: 0 },
    shared: { workingSeconds: 0, waitingSeconds: 0, missingSeconds: 0 },
    unattributed: { workingSeconds: 0, waitingSeconds: 0, missingSeconds: 0 },
  } satisfies Record<string, Seconds>;
  for (const row of rows) {
    const target =
      row.attribution === "visit" || row.attribution === "claim" ? direct : other[row.attribution];
    target.workingSeconds += Number(row.workingSeconds);
    target.waitingSeconds += Number(row.waitingSeconds);
    target.missingSeconds += Number(row.missingSeconds);
  }
  return {
    coverage: { hosts: hostRows, eligibleSessions, excludedSessions },
    rows,
    direct: rows.length ? direct : null,
    other: rows.length ? other : null,
    sessionRows: sessions.filter((row) => covered.has(row.host)),
  };
}
