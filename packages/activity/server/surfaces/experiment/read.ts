import type { Database } from "bun:sqlite";
import { type TimeParts, workTimeParts } from "../../../shared/timeline";
import { HttpError } from "../../http";
import { type SurfacePreparation, surfacePreparation } from "../../model";
import { readWork } from "../../model/work-sums";
import {
  type Bindings,
  experimentScopeSql,
  iso,
  keptRead,
  readHostCoverage,
  type SelectionRead,
  surfaceSource,
  workNotMeasuredKnownSql,
  workNotMeasuredSql,
} from "../../selection";
import type { Experiment, ExperimentList } from "./contract";
import { readGraded } from "./graded";
import { gradesSurface } from "./grades";
import { type MergesRead, namesRepository, proofsMergedIn, readMerges } from "./merges";
import { experimentSurface, hourMs } from "./storage";

/** The sessions of each role that the page lists, most agent work first. */
const topSessions = 8;
/** The classes of tool call each listed session shows. */
const topClasses = 3;

function rounded(parts: TimeParts | null): TimeParts | null {
  if (parts === null) return null;
  return Object.fromEntries(
    Object.entries(parts).map(([part, ms]) => [part, Math.round(ms)])
  ) as TimeParts;
}

/**
 * The state of the tool time and model cost of the window [from, to): `costed` with the whole UTC
 * hours whose cost the calls read holds, `noWholeHour` when the calls were read past the window's
 * end and the window holds no whole UTC hour, else `notRead`. The costed hours start at the
 * window's first whole hour, or at the first whole hour of complete data when the calls are
 * loaded only from later; the reads take hours from `from` up to `to`, and the data reaches
 * `through`. A window that ends after the last read keeps its last hour, which holds only the
 * time read so far, so `through` is that read.
 */
export type CostedHours =
  | { state: "notRead" }
  | { state: "noWholeHour" }
  | { state: "costed"; from: number; to: number; through: number };

/** The costed hours of the window [from, to) by the calls' preparation (see `CostedHours`). */
export function costedHours(
  from: number,
  to: number,
  preparation: SurfacePreparation | null
): CostedHours {
  const observed = keptRead(preparation);
  if (preparation === null || observed === null) return { state: "notRead" };
  const firstHour = Math.ceil(from / hourMs) * hourMs;
  const lastHour = Math.floor(to / hourMs) * hourMs;
  if (observed >= to && lastHour <= firstHour) return { state: "noWholeHour" };
  const start =
    preparation.completeFrom === null
      ? firstHour
      : Math.max(firstHour, Math.ceil(preparation.completeFrom / hourMs) * hourMs);
  const end = observed < to ? to : lastHour;
  const through = Math.min(end, observed);
  return start < through
    ? { state: "costed", from: start, to: end, through }
    : { state: "notRead" };
}

/**
 * Agent work over the window divided by the delivered proofs merged in it, and the model cost of
 * the costed hours divided by the delivered proofs merged in those hours, with each count of
 * proofs and, while a count is unknown, why (`proofsMergedIn`). The cost's count is null without
 * costed hours. Each quotient is null while its total or its count is unknown, or with no proof.
 */
export function perProofOf(
  db: Database,
  merges: MergesRead,
  window: { from: number; to: number },
  workMs: number | null,
  usd: number | null,
  hours: CostedHours
): Experiment["perProof"] {
  const per = (total: number | null, proofs: number | null) =>
    total === null || proofs === null || proofs === 0 ? null : total / proofs;
  const inWindow = proofsMergedIn(db, merges, window.from, window.to);
  const inHours =
    hours.state === "costed"
      ? proofsMergedIn(db, merges, hours.from, hours.through)
      : { proofs: null, reason: null };
  const work = per(workMs, inWindow.proofs);
  return {
    workMs: work === null ? null : Math.round(work),
    usd: per(usd, inHours.proofs),
    proofs: inWindow.proofs,
    costedProofs: inHours.proofs,
    proofsReason: inWindow.reason,
    costedProofsReason: inHours.reason,
  };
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
  // The scoped sessions, each with its Legion role and issue, are built once into a temporary
  // table for every statement of this read; as a CTE, each statement derived them again (about
  // 90 ms each, ten times a read). `memberships` is keyed by issue, so one grouped pass over it
  // gives each session its role and issue. A read that failed midway leaves the table, so the
  // next read drops it first.
  db.run("DROP TABLE IF EXISTS temp.experiment_read_sessions");
  db.query(
    `CREATE TEMP TABLE experiment_read_sessions AS WITH ${members}, legion AS (
      SELECT host, session_id, min(role) AS role, min(issue_key) AS issue_key FROM memberships
      WHERE (host, session_id) IN (SELECT host, session_id FROM scoped_experiment_members)
      GROUP BY host, session_id
    )
    SELECT e.host, e.session_id, e.from_at, e.to_at, e.title,
      coalesce(l.role, e.role, 'unknown') AS role, l.issue_key
    FROM scoped_experiment_members e LEFT JOIN legion l USING (host, session_id)`
  ).run(bindings);
  const sessions = "WITH sessions AS (SELECT * FROM temp.experiment_read_sessions)";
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
  const unmeasuredKnown =
    db.query<{ known: number }, []>(`SELECT ${workNotMeasuredKnownSql} AS known`).get()?.known ===
    1;
  const unmeasured = db
    .query<{ role: string; host: string; sessionId: string }, Bindings>(
      `${sessions} SELECT DISTINCT s.role, s.host, s.session_id AS sessionId
       FROM sessions s WHERE ${workNotMeasuredSql("s")}`
    )
    .all(bindings);
  const unmeasuredByRole = new Map<string, number>();
  for (const { role } of unmeasured)
    unmeasuredByRole.set(role, (unmeasuredByRole.get(role) ?? 0) + 1);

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
  const preparation = surfacePreparation(db, experimentSurface);
  const costed = costedHours(read.from, read.to, preparation);
  const hours = costed.state === "costed" ? costed : null;
  const ids = `${sessions}, ids AS (
      SELECT host, session_id, min(role) AS role FROM sessions GROUP BY host, session_id
    )`;
  const hourBindings = hours && { ...bindings, toolFrom: hours.from, toolTo: hours.to };
  const classRows = hourBindings
    ? db
        .query<{ role: string; class: string; ms: number; calls: number }, Bindings>(
          `${ids} SELECT i.role, t.class, sum(t.ms) AS ms, sum(t.calls) AS calls
           FROM ids i JOIN experiment_tool_hours t ON t.host = i.host AND t.session_id = i.session_id
           WHERE t.hour >= $toolFrom AND t.hour < $toolTo GROUP BY i.role, t.class`
        )
        .all(hourBindings)
    : [];
  const costs = new Map<string, { usd: number; unpriced: number }>();
  let unpriced = 0;
  const uncosted = new Set<string>();
  // Each role's cost sums the same per-session cost as the total, with each session in the one
  // role `ids` gives it, so the roles add up to the total; null where one of its sessions is.
  const roleUsd = new Map<string, number | null>();
  if (hourBindings) {
    for (const row of db
      .query<
        { host: string; sessionId: string; role: string; usd: number; unpriced: number },
        Bindings
      >(
        `${ids} SELECT i.host, i.session_id AS sessionId, i.role, sum(c.usd) AS usd, sum(c.unpriced) AS unpriced
         FROM ids i JOIN experiment_cost_hours c ON c.host = i.host AND c.session_id = i.session_id
         WHERE c.hour >= $toolFrom AND c.hour < $toolTo GROUP BY i.host, i.session_id, i.role`
      )
      .all(hourBindings)) {
      costs.set(`${row.host}\u0000${row.sessionId}`, { usd: row.usd, unpriced: row.unpriced });
      unpriced += row.unpriced;
      const prior = roleUsd.get(row.role);
      roleUsd.set(row.role, prior === null || row.unpriced > 0 ? null : (prior ?? 0) + row.usd);
    }
    // A session that made tool calls in the hours but has no model call there or in the hour
    // before (a call's model turn can fall just before the window): the store lacks its model
    // calls, so its cost is unknown, not zero.
    for (const row of db
      .query<{ host: string; sessionId: string; role: string }, Bindings>(
        `${ids} SELECT i.host, i.session_id AS sessionId, i.role FROM ids i
         WHERE EXISTS (SELECT 1 FROM experiment_tool_hours t WHERE t.host = i.host
             AND t.session_id = i.session_id AND t.hour >= $toolFrom AND t.hour < $toolTo)
           AND NOT EXISTS (SELECT 1 FROM experiment_cost_hours c WHERE c.host = i.host
             AND c.session_id = i.session_id AND c.hour >= $costFrom AND c.hour < $toolTo)`
      )
      .all({ ...hourBindings, costFrom: hourBindings.toolFrom - hourMs })) {
      uncosted.add(`${row.host}\u0000${row.sessionId}`);
      roleUsd.set(row.role, null);
    }
  }
  const sessionUsd = (host: string, sessionId: string) => {
    if (hours === null) return null;
    const key = `${host}\u0000${sessionId}`;
    if (uncosted.has(key)) return null;
    const cost = costs.get(key);
    if (cost === undefined) return 0;
    return cost.unpriced > 0 ? null : cost.usd;
  };

  const roles = new Map<string, { rows: typeof work; top: Experiment["roles"][number]["top"] }>();
  for (const { row, rows } of bySession.values()) {
    const role = roles.get(row.role) ?? { rows: [], top: [] };
    role.rows.push(...rows);
    const parts = workTimeParts(rows);
    role.top.push({
      ...row,
      workMs: Math.round(parts?.work ?? 0),
      parts: rounded(parts),
      usd: sessionUsd(row.host, row.sessionId),
      tools: [],
    });
    roles.set(row.role, role);
  }
  for (const role of counts.keys()) if (!roles.has(role)) roles.set(role, { rows: [], top: [] });

  const merges = readMerges(db, scope.ids, read.from, read.to, read.receipt.generation);

  const totalParts = workTimeParts(work);
  const roleList = [...roles]
    .map(([role, { rows, top }]) => {
      const states: Record<string, number> = {};
      for (const { state, ms } of rows) states[state] = Math.round((states[state] ?? 0) + ms);
      return {
        role,
        sessions: counts.get(role) ?? 0,
        parts: rounded(workTimeParts(rows)),
        states,
        top: top.sort((a, b) => b.workMs - a.workMs).slice(0, topSessions),
        usd: hours ? (roleUsd.get(role) ?? (roleUsd.has(role) ? null : 0)) : null,
        unmeasured: unmeasuredKnown ? (unmeasuredByRole.get(role) ?? 0) : null,
      };
    })
    .sort((a, b) => (b.parts?.work ?? 0) - (a.parts?.work ?? 0) || a.role.localeCompare(b.role));

  // The listed sessions' own classes of tool call, in one read.
  const listed = roleList.flatMap((role) => role.top);
  if (hours && listed.length > 0) {
    const byListed = new Map<string, { class: string; ms: number }[]>();
    for (const row of db
      .query<{ host: string; sessionId: string; class: string; ms: number }, Bindings>(
        `SELECT host, session_id AS sessionId, class, sum(ms) AS ms FROM experiment_tool_hours
         WHERE (host, session_id) IN (
             SELECT json_extract(value, '$[0]'), json_extract(value, '$[1]') FROM json_each($listed)
           ) AND hour >= $toolFrom AND hour < $toolTo
         GROUP BY host, session_id, class`
      )
      .all({
        listed: JSON.stringify(listed.map((session) => [session.host, session.sessionId])),
        toolFrom: hours.from,
        toolTo: hours.to,
      })) {
      const key = `${row.host}\u0000${row.sessionId}`;
      const list = byListed.get(key) ?? [];
      list.push({ class: row.class, ms: row.ms });
      byListed.set(key, list);
    }
    for (const session of listed)
      session.tools = (byListed.get(`${session.host}\u0000${session.sessionId}`) ?? [])
        .sort((a, b) => b.ms - a.ms)
        .slice(0, topClasses);
  }

  const classes = new Map<string, { ms: number; calls: number; byRole: Record<string, number> }>();
  for (const row of classRows) {
    const entry = classes.get(row.class) ?? { ms: 0, calls: 0, byRole: {} };
    entry.ms += row.ms;
    entry.calls += row.calls;
    entry.byRole[row.role] = (entry.byRole[row.role] ?? 0) + row.ms;
    classes.set(row.class, entry);
  }
  const usd =
    uncosted.size > 0 || unpriced > 0
      ? null
      : [...costs.values()].reduce((sum, value) => sum + value.usd, 0);
  const graded = readGraded(db, scope.ids, read.from, read.to);

  // Sessions on the same hosts that belong to no experiment, over the same hours.
  let others: Experiment["others"] = null;
  if (hours) {
    const hosts = db
      .query<{ host: string }, Bindings>(`${ids} SELECT DISTINCT host FROM ids ORDER BY host`)
      .all(bindings)
      .map(({ host }) => host);
    // A join against the members, which SQLite indexes on its own, not a row-value NOT IN.
    const outside = (table: string, select: string, rest = "") =>
      `WITH members AS (SELECT DISTINCT host, session_id FROM experiment_memberships)
       SELECT ${select} FROM ${table} t
       LEFT JOIN members m ON m.host = t.host AND m.session_id = t.session_id
       WHERE m.host IS NULL AND t.host IN (SELECT value FROM json_each($hosts))
         AND t.hour >= $toolFrom AND t.hour < $toolTo ${rest}`;
    const outsideBindings = {
      hosts: JSON.stringify(hosts),
      toolFrom: hours.from,
      toolTo: hours.to,
    };
    const spent = db
      .query<{ sessions: number; usd: number | null }, Bindings>(
        outside(
          "experiment_cost_hours",
          "count(DISTINCT t.host || char(0) || t.session_id) AS sessions, sum(t.usd) AS usd"
        )
      )
      .get(outsideBindings);
    others = {
      hosts,
      sessions: spent?.sessions ?? 0,
      usd: spent?.usd ?? 0,
      tools: db
        .query<{ class: string; ms: number }, Bindings>(
          outside(
            "experiment_tool_hours",
            "t.class AS class, sum(t.ms) AS ms",
            "GROUP BY t.class ORDER BY ms DESC, t.class LIMIT 5"
          )
        )
        .all(outsideBindings),
    };
  }

  const kept = graded.repositories.flatMap((repository) => [
    ...(repository.before ? [repository.before] : []),
    ...repository.grades,
  ]);
  const notes = ["Pull requests count only when Legion credits them to an issue."];
  if (kept.some((grade) => grade.functions !== null))
    notes.unshift(
      "Graded functions are the functions whose proof and link both built, counted by the experiment's CI grade of main."
    );
  if (graded.reason !== null) notes.push(`Graded output is unknown: ${graded.reason}.`);
  else if (!graded.coversWindow)
    notes.push(
      "No grade from before the window is kept, so the graded change runs from the window's first grade."
    );
  if ((totalParts?.outsideClassifier ?? 0) > 0)
    notes.push(
      "“Outside its records” is time a session was open before its first or after its last classified entry; it is not work. A Legion session's record ends at the newest entry of its source, which comes 7 minutes after its last message, so most of this time is that tail."
    );
  if (costed.state === "notRead")
    notes.push("Tool time and model cost have not been read for this window yet.");
  else if (costed.state === "noWholeHour")
    notes.push(
      "The window holds no whole UTC hour, and tool time and model cost are read by whole hours, so they are not shown."
    );
  else {
    if (costed.from > Math.ceil(read.from / hourMs) * hourMs)
      notes.push(
        `Tool time and model cost are read only from ${iso(costed.from)} so far; the earlier days are still loading.`
      );
    notes.push(
      "A nested agent run lasts as long as its subagent's session, and that session is counted too, so tool time can be more than agent work."
    );
    if (unpriced > 0)
      notes.push(
        `${unpriced.toLocaleString("en-US")} model calls had no price, so the model cost is unknown.`
      );
    if (uncosted.size > 0)
      notes.push(
        `${uncosted.size.toLocaleString("en-US")} sessions made tool calls but have no model call in the store, so the model cost is unknown.`
      );
  }
  read.receipt.coverage.push(
    ...readHostCoverage(
      db,
      { from: read.from, to: read.to },
      { sql: "SELECT host, session_id FROM temp.experiment_read_sessions", bindings }
    )
  );
  db.run("DROP TABLE temp.experiment_read_sessions");
  return {
    receipt: read.receipt,
    graded,
    delivered: merges.delivered,
    roles: roleList,
    total: {
      sessions: totalSessions,
      parts: rounded(totalParts),
      unmeasured: unmeasuredKnown
        ? new Set(unmeasured.map((row) => `${row.host}\u0000${row.sessionId}`)).size
        : null,
    },
    perProof: perProofOf(
      db,
      merges,
      read,
      totalParts === null ? null : totalParts.work,
      usd,
      costed
    ),
    tools:
      costed.state === "costed"
        ? {
            state: "costed",
            from: iso(costed.from),
            through: iso(costed.through),
            classes: [...classes]
              .map(([name, entry]) => ({ class: name, ...entry }))
              .sort((a, b) => b.ms - a.ms || a.class.localeCompare(b.class)),
          }
        : { state: costed.state },
    cost: hours ? { usd, unpriced, uncosted: uncosted.size } : null,
    others,
    sources: {
      sessions: {
        observedAt: read.receipt.dataThrough ?? read.receipt.publishedAt,
        reason: read.receipt.refreshError,
      },
      calls: surfaceSource(preparation, read.receipt.generation),
      merges: merges.source,
      grades: surfaceSource(surfacePreparation(db, gradesSurface), read.receipt.generation),
    },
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
    experiments: rows.map((row) => ({ ...row, repository: namesRepository(row.id) })),
  };
}
