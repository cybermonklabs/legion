import type { Database } from "bun:sqlite";
import { type TimeParts, workTimeParts } from "../../../shared/timeline";
import { HttpError } from "../../http";
import { readWork } from "../../model/work-sums";
import { type Bindings, experimentScopeSql, iso, type SelectionRead } from "../../selection";
import type { DeliveredKind, Experiment, ExperimentList } from "./contract";

/** The sessions of each role that the page lists, most agent work first. */
const topSessions = 8;
const dayMs = 86_400_000;
/** A Linux experiment's repository is named for it: `<owner>/linux-exp-…`. */
const repositoryExperiment = /^linux-exp-[a-z0-9-]+$/;

export const deliveredRule =
  'A merged pull request of the experiment\'s repository whose title says "prove" is a delivered proof; one whose title says "link" is a link; any other is another change. This rule reads titles only, and has not yet been tested against the files that each merge changed.';

export function deliveredKind(title: string | null): DeliveredKind {
  if (title !== null && /\bprov(e|es|ed|ing)\b/i.test(title)) return "proof";
  if (title !== null && /\blinks?\b/i.test(title)) return "link";
  return "other";
}

function rounded(parts: TimeParts | null): TimeParts | null {
  if (parts === null) return null;
  return Object.fromEntries(
    Object.entries(parts).map(([part, ms]) => [part, Math.round(ms)])
  ) as TimeParts;
}

/**
 * The selected experiments' delivered proofs beside their agents' time. A session's role and
 * issue come from its Legion membership; a session with none keeps the role its transcript names.
 */
export function readExperiment(db: Database, read: SelectionRead): Experiment {
  const { scope } = read.receipt;
  if (scope.kind !== "experiments")
    throw new HttpError(400, "experiment_scope", "Select one or more experiments.");
  const { members, bindings } = experimentScopeSql(
    db,
    read.receipt.generation,
    scope,
    read.from,
    read.to
  );
  // `memberships` is keyed by issue, so one grouped pass over it gives each session its role and
  // issue; a lookup per member row would scan the whole table each time.
  const sessions = `WITH ${members}, legion AS (
      SELECT host, session_id, min(role) AS role, min(issue_key) AS issue_key FROM memberships
      WHERE (host, session_id) IN (SELECT host, session_id FROM scoped_experiment_members)
      GROUP BY host, session_id
    ), sessions AS (
      SELECT e.host, e.session_id, e.from_at, e.to_at, e.title,
        coalesce(l.role, e.role, 'unknown') AS role, l.issue_key
      FROM scoped_experiment_members e LEFT JOIN legion l USING (host, session_id)
    )`;
  const counts = new Map(
    db
      .query<{ role: string; sessions: number }, Bindings>(
        `${sessions} SELECT role, count(DISTINCT host || char(0) || session_id) AS sessions FROM sessions GROUP BY role`
      )
      .all(bindings)
      .map(({ role, sessions: n }) => [role, n])
  );
  const totalSessions =
    db
      .query<{ n: number }, Bindings>(
        `${sessions} SELECT count(DISTINCT host || char(0) || session_id) AS n FROM sessions`
      )
      .get(bindings)?.n ?? 0;

  // One read of the work of each session, keyed by the session and its role and issue.
  const work = readWork(
    db,
    `${sessions}, population AS (
      SELECT json_array(role, host, session_id, issue_key, title) AS rowKey, host, session_id, from_at, to_at
      FROM sessions
    )`,
    bindings
  );
  type Row = {
    role: string;
    host: string;
    sessionId: string;
    issueKey: string | null;
    title: string | null;
  };
  const bySession = new Map<string, { row: Row; rows: typeof work }>();
  for (const entry of work) {
    const session = bySession.get(entry.rowKey);
    if (session) session.rows.push(entry);
    else {
      const [role, host, sessionId, issueKey, title] = JSON.parse(entry.rowKey) as [
        string,
        string,
        string,
        string | null,
        string | null,
      ];
      bySession.set(entry.rowKey, {
        row: { role, host, sessionId, issueKey, title },
        rows: [entry],
      });
    }
  }
  const roles = new Map<string, { rows: typeof work; top: Experiment["roles"][number]["top"] }>();
  for (const { row, rows } of bySession.values()) {
    const role = roles.get(row.role) ?? { rows: [], top: [] };
    role.rows.push(...rows);
    const parts = workTimeParts(rows);
    role.top.push({ ...row, workMs: Math.round(parts?.work ?? 0), parts: rounded(parts) });
    roles.set(row.role, role);
  }
  for (const role of counts.keys()) if (!roles.has(role)) roles.set(role, { rows: [], top: [] });

  const repositories = scope.ids.filter((id) => repositoryExperiment.test(id));
  const pulls = db
    .query<{ repo: string; number: number; title: string | null; mergedAt: number }, Bindings>(
      `SELECT repo, number, title, merged_at AS mergedAt FROM pulls_pull
       WHERE merged_at >= $from AND merged_at < $to
         AND substr(repo, instr(repo, '/') + 1) IN (SELECT value FROM json_each($repositories))
       ORDER BY merged_at, repo, number`
    )
    .all({ from: read.from, to: read.to, repositories: JSON.stringify(repositories) })
    .map((pull) => ({ ...pull, mergedAt: iso(pull.mergedAt), kind: deliveredKind(pull.title) }));
  const kinds = { proof: 0, link: 0, other: 0 };
  const days = new Map<number, typeof kinds>();
  for (const pull of pulls) {
    kinds[pull.kind]++;
    const day = Math.floor(Date.parse(pull.mergedAt) / dayMs) * dayMs;
    const bucket = days.get(day) ?? { proof: 0, link: 0, other: 0 };
    bucket[pull.kind]++;
    days.set(day, bucket);
  }

  const totalParts = workTimeParts(work);
  const notes = [
    "Model cost is not in the read model yet, so the cost of each role and of each proof is unknown.",
    "Pull requests count only when Legion credits them to an issue.",
    "The time split shows the session states of the pipeline's rule. A split by kind of tool call (builds, Git, GitHub, waits) is not built yet; open a session in the Timeline to see its tool calls.",
  ];
  const withoutRepository = scope.ids.filter((id) => !repositoryExperiment.test(id));
  if (withoutRepository.length > 0)
    notes.push(
      `${withoutRepository.join(", ")} ${withoutRepository.length === 1 ? "has" : "have"} no repository in the read model, so delivered proofs are unknown for ${withoutRepository.length === 1 ? "it" : "them"}.`
    );
  return {
    receipt: read.receipt,
    delivered: {
      rule: deliveredRule,
      repositories,
      counts: kinds,
      days: [...days].sort(([a], [b]) => a - b).map(([day, n]) => ({ day: iso(day), ...n })),
      pulls,
    },
    roles: [...roles]
      .map(([role, { rows, top }]) => {
        const states: Record<string, number> = {};
        for (const { state, ms } of rows) states[state] = Math.round((states[state] ?? 0) + ms);
        return {
          role,
          sessions: counts.get(role) ?? 0,
          parts: rounded(workTimeParts(rows)),
          states,
          top: top.sort((a, b) => b.workMs - a.workMs).slice(0, topSessions),
        };
      })
      .sort((a, b) => (b.parts?.work ?? 0) - (a.parts?.work ?? 0) || a.role.localeCompare(b.role)),
    total: { sessions: totalSessions, parts: rounded(totalParts) },
    workPerProofMs:
      kinds.proof > 0 && totalParts !== null ? Math.round(totalParts.work / kinds.proof) : null,
    cost: null,
    notes,
  };
}

/** The experiments with a member session that overlaps the window, most sessions first. */
export function readExperimentList(db: Database, read: SelectionRead): ExperimentList {
  const rows = db
    .query<{ id: string; sessions: number }, Bindings>(
      `SELECT experiment_id AS id, count(DISTINCT host || char(0) || session_id) AS sessions
       FROM experiment_memberships
       WHERE started_at < $to AND coalesce(ended_at, started_at) >= $from
       GROUP BY experiment_id ORDER BY sessions DESC, id LIMIT 100`
    )
    .all({ from: read.from, to: read.to });
  return {
    receipt: read.receipt,
    experiments: rows.map((row) => ({ ...row, repository: repositoryExperiment.test(row.id) })),
  };
}
