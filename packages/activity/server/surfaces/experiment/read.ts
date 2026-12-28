import type { Database } from "bun:sqlite";
import { type Selection, SelectionError } from "../../../shared/contract";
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
import { namesRepository, readGraded } from "./graded";
import { gradesSurface } from "./grades";
import { readMerges, time } from "./merges";
import { experimentSurface, hourMs } from "./storage";

/** The Experiment surface's settings, each from its own variable; an empty variable is unset. */
export interface ExperimentConfiguration {
  /** The owner of the experiments' repositories for the grade read, `ACTIVITY_EXPERIMENT_REPOSITORY_OWNER`. */
  owner: string | undefined;
  /** The Dispatch project key that the scoped merge facts read is asked for, `ACTIVITY_EXPERIMENT_PROJECT`. */
  project: string | undefined;
}

const topSessions = 8;
const topClasses = 3;

function rounded(parts: TimeParts | null): TimeParts | null {
  if (parts === null) return null;
  return Object.fromEntries(
    Object.entries(parts).map(([part, ms]) => [part, Math.round(ms)])
  ) as TimeParts;
}

/**
 * Whether the tool time and model cost of the window [from, to), whose bounds are whole UTC
 * hours, are read: `costed` when the calls read holds every hour of it for every host of the
 * window's sessions; `partial` when it holds the hours from `from` only to `through`, because
 * earlier days are still loading or the calls were last read before the window's end; `notRead`
 * while it holds none, or while it holds no call of a host of the window's sessions. `hosts`
 * names those hosts, and is empty when the calls were never read, or when they hold a call of
 * every host and none of the window.
 */
export type CostedHours =
  | { state: "notRead"; hosts: readonly string[] }
  | { state: "partial"; from: number; through: number }
  | { state: "costed" };

/**
 * The costed hours of the window [from, to) by the calls' preparation, given the hosts of the
 * window's sessions that `experiment_read_hosts` does not hold (see `CostedHours`).
 */
export function costedHours(
  from: number,
  to: number,
  preparation: SurfacePreparation | null,
  unreadHosts: readonly string[]
): CostedHours {
  const observed = keptRead(preparation);
  if (preparation === null || observed === null) return { state: "notRead", hosts: [] };
  if (unreadHosts.length > 0) return { state: "notRead", hosts: unreadHosts };
  const start = Math.max(from, Math.ceil((preparation.completeFrom ?? from) / hourMs) * hourMs);
  const through = Math.min(to, observed);
  if (start <= from && through >= to) return { state: "costed" };
  return start < through
    ? { state: "partial", from: start, through }
    : { state: "notRead", hosts: [] };
}

const hostList = new Intl.ListFormat("en", { type: "conjunction" });
const missingHosts = (hosts: readonly string[]) =>
  hosts.length === 1
    ? `a host whose calls were not read: ${hosts[0]}`
    : `hosts whose calls were not read: ${hostList.format(hosts)}`;
const unpricedText = (calls: number) =>
  `unpriced calls (${calls === 1 ? "1 model call" : `${calls.toLocaleString("en-US")} model calls`} with no price)`;
const uncostedText = (sessions: number) =>
  `sessions with tool calls and no model call (${sessions === 1 ? "1 session" : `${sessions.toLocaleString("en-US")} sessions`})`;

function costGap(costed: CostedHours, unpriced: number, uncosted: number): string | null {
  if (costed.state === "notRead" && costed.hosts.length > 0)
    return `tool time and model cost miss ${missingHosts(costed.hosts)}`;
  if (costed.state === "notRead")
    return "tool time and model cost are not read yet for this window";
  if (costed.state === "partial")
    return `tool time and model cost are read only in part, from ${time(costed.from)} to ${time(costed.through)}`;
  if (unpriced > 0) return `the window has ${unpricedText(unpriced)}`;
  if (uncosted > 0) return `the window has ${uncostedText(uncosted)}`;
  return null;
}

/** A total that a figure for each proof divides: its value, or null and why. */
export type Total = { value: number; reason: null } | { value: null; reason: string };

/**
 * Agent work over the window and the model cost of the window, each divided by the delivered
 * proofs merged in the window, `delivered.proofs`. A quotient is null, with why, the count first:
 * the merges' reason while the count is unknown, "no delivered proof in the window" when it is 0,
 * else the reason of its unknown total.
 */
export function perProofOf(
  delivered: Experiment["delivered"],
  work: Total,
  cost: Total
): Experiment["perProof"] {
  const { proofs } = delivered;
  const per = (total: Total): Total => {
    if (proofs === null)
      return { value: null, reason: delivered.reason ?? "the merges are unknown" };
    if (proofs === 0) return { value: null, reason: "no delivered proof in the window" };
    return total.value === null ? total : { value: total.value / proofs, reason: null };
  };
  const workPer = per(work);
  const usdPer = per(cost);
  return {
    workMs: workPer.value === null ? null : Math.round(workPer.value),
    workMsReason: workPer.reason,
    usd: usdPer.value,
    usdReason: usdPer.reason,
    proofs,
  };
}

/**
 * Refuses an Experiment selection whose fixed window has a bound that is not a whole UTC hour,
 * because the model cost is counted in whole UTC hours and the page's figures cover the same
 * hours. A rolling window passes; `wholeHours` sets its bounds.
 */
export function refuseBrokenHours(window: Selection["window"]) {
  if ("hours" in window) return;
  for (const field of ["from", "to"] as const)
    if (Date.parse(window[field]) % hourMs !== 0)
      throw new SelectionError(
        `The Experiment page reads whole UTC hours: each bound a whole UTC hour, which ${field} ${window[field]} is not.`,
        `window.${field}`
      );
}

/**
 * The read with each bound of its window set to a whole UTC hour: the end down to its hour, and
 * the start down to its hour, or up to the next one where the read model's coverage cut the
 * start of the selected window. The receipt states the bounds used. A window with no whole hour
 * left is not available.
 */
export function wholeHours(read: SelectionRead, window: Selection["window"]): SelectionRead {
  const requestedFrom =
    "hours" in window
      ? Date.parse(read.receipt.dataThrough ?? read.receipt.window.to) - window.hours * hourMs
      : Date.parse(window.from);
  const cut = read.from > requestedFrom;
  const from = (cut ? Math.ceil(read.from / hourMs) : Math.floor(read.from / hourMs)) * hourMs;
  const to = Math.floor(read.to / hourMs) * hourMs;
  if (from >= to)
    throw new HttpError(
      416,
      "window_unavailable",
      `The read model holds no whole UTC hour from ${iso(read.from)} to ${iso(read.to)}.`
    );
  return {
    ...read,
    receipt: { ...read.receipt, window: { from: iso(from), to: iso(to) } },
    from,
    to,
    bindings: { ...read.bindings, from, to },
  };
}

const readTables = ["experiment_read_sessions", "experiment_read_ids", "experiment_read_members"];

function dropReadTables(db: Database) {
  for (const table of readTables) db.run(`DROP TABLE IF EXISTS temp.${table}`);
}

/**
 * The selected experiments' delivered proofs beside their agents' time. A session's role and
 * issue come from its Legion membership; a session with none keeps the role its transcript names.
 * `configuration` gives the project of the scoped merge facts read, and the experiments'
 * repository owner for the grades. The read builds its temporary tables once, for the statements
 * that need them: the scoped sessions with their role and issue, each session once with one role,
 * and, when the window's calls are read, the experiments' members on the sessions' hosts. It drops
 * them at its start and its end, so a read that failed midway leaves none in the next read's way.
 */
export function readExperiment(
  db: Database,
  read: SelectionRead,
  configuration: ExperimentConfiguration
): Experiment {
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
  dropReadTables(db);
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
  db.run(
    `CREATE TEMP TABLE experiment_read_ids (
      host TEXT NOT NULL, session_id TEXT NOT NULL, role TEXT NOT NULL,
      PRIMARY KEY (host, session_id)
    ) WITHOUT ROWID`
  );
  db.run(
    `INSERT INTO temp.experiment_read_ids
     SELECT host, session_id, min(role) FROM temp.experiment_read_sessions GROUP BY host, session_id`
  );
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
  const ids = "WITH ids AS (SELECT host, session_id, role FROM temp.experiment_read_ids)";
  const preparation = surfacePreparation(db, experimentSurface);
  const unreadHosts = db
    .query<{ host: string }, Bindings>(
      `${ids} SELECT DISTINCT host FROM ids
       WHERE host NOT IN (SELECT host FROM experiment_read_hosts) ORDER BY host`
    )
    .all(bindings)
    .map(({ host }) => host);
  const costed = costedHours(read.from, read.to, preparation, unreadHosts);
  const classRows =
    costed.state === "costed"
      ? db
          .query<{ role: string; class: string; ms: number; calls: number }, Bindings>(
            `${ids} SELECT i.role, t.class, sum(t.ms) AS ms, sum(t.calls) AS calls
             FROM ids i CROSS JOIN experiment_tool_hours t ON t.host = i.host AND t.session_id = i.session_id
             WHERE t.hour >= $from AND t.hour < $to GROUP BY i.role, t.class`
          )
          .all(bindings)
      : [];
  const costs = new Map<string, { usd: number; unpriced: number }>();
  let unpriced = 0;
  const uncosted = new Set<string>();
  // Each role's cost sums the same per-session cost as the total, with each session in the one
  // role `ids` gives it, so the roles add up to the total; null where one of its sessions is.
  const roleUsd = new Map<string, number | null>();
  if (costed.state === "costed") {
    for (const row of db
      .query<
        { host: string; sessionId: string; role: string; usd: number; unpriced: number },
        Bindings
      >(
        `${ids} SELECT i.host, i.session_id AS sessionId, i.role, sum(c.usd) AS usd, sum(c.unpriced) AS unpriced
         FROM ids i CROSS JOIN experiment_cost_hours c ON c.host = i.host AND c.session_id = i.session_id
         WHERE c.hour >= $from AND c.hour < $to GROUP BY i.host, i.session_id, i.role`
      )
      .all(bindings)) {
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
             AND t.session_id = i.session_id AND t.hour >= $from AND t.hour < $to)
           AND NOT EXISTS (SELECT 1 FROM experiment_cost_hours c WHERE c.host = i.host
             AND c.session_id = i.session_id AND c.hour >= $costFrom AND c.hour < $to)`
      )
      .all({ ...bindings, costFrom: read.from - hourMs })) {
      uncosted.add(`${row.host}\u0000${row.sessionId}`);
      roleUsd.set(row.role, null);
    }
  }
  const sessionUsd = (host: string, sessionId: string) => {
    if (costed.state !== "costed") return null;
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

  const merges = readMerges(
    db,
    scope.ids,
    read.from,
    read.to,
    read.receipt.generation,
    configuration.project
  );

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
        usd:
          costed.state === "costed" ? (roleUsd.get(role) ?? (roleUsd.has(role) ? null : 0)) : null,
        unmeasured: unmeasuredKnown ? (unmeasuredByRole.get(role) ?? 0) : null,
      };
    })
    .sort((a, b) => (b.parts?.work ?? 0) - (a.parts?.work ?? 0) || a.role.localeCompare(b.role));

  // The listed sessions' own classes of tool call, in one read.
  const listed = roleList.flatMap((role) => role.top);
  if (costed.state === "costed" && listed.length > 0) {
    const byListed = new Map<string, { class: string; ms: number }[]>();
    for (const row of db
      .query<{ host: string; sessionId: string; class: string; ms: number }, Bindings>(
        `SELECT host, session_id AS sessionId, class, sum(ms) AS ms FROM experiment_tool_hours
         WHERE (host, session_id) IN (
             SELECT json_extract(value, '$[0]'), json_extract(value, '$[1]') FROM json_each($listed)
           ) AND hour >= $from AND hour < $to
         GROUP BY host, session_id, class`
      )
      .all({
        listed: JSON.stringify(listed.map((session) => [session.host, session.sessionId])),
        from: read.from,
        to: read.to,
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
  const costReason = costGap(costed, unpriced, uncosted.size);
  const costTotal: Total =
    costReason === null
      ? { value: [...costs.values()].reduce((sum, value) => sum + value.usd, 0), reason: null }
      : { value: null, reason: costReason };
  const usd = costTotal.value;
  const graded = readGraded(db, scope.ids, read.from, read.to, configuration.owner);

  // Sessions on the same hosts that belong to no experiment, over the same hours.
  let others: Experiment["others"] = null;
  if (costed.state === "costed") {
    const hosts = db
      .query<{ host: string }, Bindings>(`${ids} SELECT DISTINCT host FROM ids ORDER BY host`)
      .all(bindings)
      .map(({ host }) => host);
    db.run(
      `CREATE TEMP TABLE experiment_read_members (
        host TEXT NOT NULL, session_id TEXT NOT NULL, PRIMARY KEY (host, session_id)
      ) WITHOUT ROWID`
    );
    db.query(
      `INSERT INTO temp.experiment_read_members SELECT DISTINCT host, session_id
       FROM experiment_memberships WHERE host IN (SELECT value FROM json_each($hosts))`
    ).run({ hosts: JSON.stringify(hosts) });
    const outside = (table: string, select: string, rest = "") =>
      `SELECT ${select} FROM ${table} t
       LEFT JOIN temp.experiment_read_members m ON m.host = t.host AND m.session_id = t.session_id
       WHERE m.host IS NULL AND t.host IN (SELECT value FROM json_each($hosts))
         AND t.hour >= $from AND t.hour < $to ${rest}`;
    const outsideBindings = { hosts: JSON.stringify(hosts), from: read.from, to: read.to };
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
  const notes: string[] = [];
  if (kept.some((grade) => grade.functions !== null))
    notes.unshift(
      "Graded functions are the functions whose proof and link both built, counted by the experiment's CI grade."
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
  if (costed.state === "notRead" && costed.hosts.length > 0)
    notes.push(
      `Tool time and model cost are not shown for this window: they miss ${missingHosts(costed.hosts)}.`
    );
  else if (costed.state === "notRead")
    notes.push("Tool time and model cost are not read yet for this window.");
  else if (costed.state === "partial")
    notes.push(
      `Tool time and model cost are read only in part, from ${time(costed.from)} to ${time(costed.through)}, so they are not shown for this window.`
    );
  else {
    notes.push(
      "A nested agent run lasts as long as its subagent's session, and that session is counted too, so tool time can be more than agent work."
    );
    if (unpriced > 0)
      notes.push(`The window has ${unpricedText(unpriced)}, so the model cost is unknown.`);
    if (uncosted.size > 0)
      notes.push(`The window has ${uncostedText(uncosted.size)}, so the model cost is unknown.`);
  }
  read.receipt.coverage.push(
    ...readHostCoverage(
      db,
      { from: read.from, to: read.to },
      { sql: "SELECT host, session_id FROM temp.experiment_read_sessions", bindings }
    )
  );
  dropReadTables(db);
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
      merges.delivered,
      totalParts === null
        ? { value: null, reason: "no work of the window's sessions is recorded" }
        : { value: totalParts.work, reason: null },
      costTotal
    ),
    tools:
      costed.state === "costed"
        ? {
            state: "costed",
            classes: [...classes]
              .map(([name, entry]) => ({ class: name, ...entry }))
              .sort((a, b) => b.ms - a.ms || a.class.localeCompare(b.class)),
          }
        : costed.state === "partial"
          ? { state: "partial", from: iso(costed.from), through: iso(costed.through) }
          : { state: "notRead", hosts: [...costed.hosts] },
    cost: costed.state === "costed" ? { usd, unpriced, uncosted: uncosted.size } : null,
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

/**
 * The experiments with a member session that overlaps the window, most sessions first, each with
 * whether it names a repository of its own for the grades (`namesRepository`).
 */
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
