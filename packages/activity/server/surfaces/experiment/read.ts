import type { Database } from "bun:sqlite";
import { replicaStatusUnavailable } from "../../../shared/contract";
import { type TimeParts, workTimeParts } from "../../../shared/timeline";
import { HttpError } from "../../http";
import {
  readSessionCutCoverage,
  sessionRowsDetail,
  surfacePreparation,
  unknownSessionsSource,
} from "../../model";
import { experimentRefusals } from "../../model/experiment-refusals";
import { readWork } from "../../model/work-sums";
import { type Bindings, experimentScopeSql, iso, type SelectionRead } from "../../selection";
import { openLoadReason } from "../../sources/store";
import {
  type DeliveredKind,
  type Experiment,
  type ExperimentList,
  toolCostCoverageSource,
  toolDayCutLimit,
  toolDaySource,
} from "./contract";
import { readGraded } from "./graded";
import { experimentSurface, hourMs } from "./storage";

/** The sessions of each role that the page lists, most agent work first. */
const topSessions = 8;
/** The classes of tool call each listed session shows. */
const topClasses = 3;
const dayMs = 86_400_000;
/** A Linux experiment's repository is named for it: `<owner>/linux-exp-…`. */
const repositoryExperiment = /^linux-exp-[a-z0-9-]+$/;
export const deliveredRule =
  'A merged pull request whose title says "prove" is listed as a proof, one whose title says "link" as a link, and any other as another change. On 30 random merges of one experiment (27 December), this agreed with the files each merge changed on 19 only: some "link" merges add proofs, and some "prove" merges add only helpers or boot-path proofs. So the page counts what the experiment delivered from its CI grades, and lists merges by title only as a guide.';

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
  // Tool time and model cost count whole UTC hours inside the window, as far as the step read them.
  const preparation = surfacePreparation(db, experimentSurface);
  const firstHour = Math.ceil(read.from / hourMs) * hourMs;
  const keptWindow = db
    .query<{ from: number; to: number }, []>(
      `SELECT read_from AS "from", read_to AS "to" FROM experiment_read_window WHERE id = 1`
    )
    .get();
  const coveredFrom = Math.max(
    read.from,
    keptWindow?.from ?? read.from,
    preparation?.completeFrom ?? read.from
  );
  const toolFrom = Math.ceil(coveredFrom / hourMs) * hourMs;
  const observed = preparation?.generation == null ? null : preparation.observedAt;
  // Whole hours inside the window. A window that ends after the last read keeps its last hour,
  // which holds only the time read so far.
  const requestedToolTo =
    observed !== null && observed < read.to ? read.to : Math.floor(read.to / hourMs) * hourMs;
  const toolThrough =
    observed === null ? null : Math.min(requestedToolTo, observed, keptWindow?.to ?? observed);
  const toolTo = toolThrough ?? requestedToolTo;
  const hosts = db
    .query<{ host: string }, []>(
      "SELECT DISTINCT host FROM temp.experiment_read_sessions ORDER BY host"
    )
    .all()
    .map(({ host }) => host);
  const selectedHosts = new Set(hosts);
  const refusals = experimentRefusals(db, preparation);
  const selectedOpenLoads = [...refusals.values()]
    .flat()
    .filter(({ host, status }) => status === "open_load" && selectedHosts.has(host));
  const legacyOpenLoad =
    hosts.length > 0 &&
    ((!refusals.has("core") && read.receipt.refreshError?.includes(openLoadReason)) ||
      (!refusals.has("foreground") && preparation?.reason?.includes(openLoadReason)) ||
      (!refusals.has("history") && preparation?.historyError?.includes(openLoadReason)));
  const openToolLoad =
    legacyOpenLoad ||
    (toolThrough !== null &&
      toolFrom < toolThrough &&
      selectedOpenLoads.some(({ from, to }) => from < toolThrough && toolFrom < to));
  const historyHeld = (refusals.get("history") ?? []).some(
    ({ host, status, from, to }) =>
      selectedHosts.has(host) &&
      status === "open_load" &&
      from < Math.min(toolFrom, read.to) &&
      read.from < to
  );
  const unknownCount =
    totalSessions === 0 &&
    read.receipt.coverage.some(({ source }) => source === unknownSessionsSource);
  const toolsRead =
    !openToolLoad && !unknownCount && toolThrough !== null && toolFrom < toolThrough;
  const toolHoldDetail = openToolLoad
    ? `Tool time and model cost are unknown because ${openLoadReason}.`
    : historyHeld
      ? `Earlier tool time and model cost are waiting because ${openLoadReason}.`
      : null;
  const ids = `${sessions}, ids AS (
      SELECT host, session_id, min(role) AS role FROM sessions GROUP BY host, session_id
    )`;
  const hourBindings = { ...bindings, toolFrom, toolTo };
  const classRows = toolsRead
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
  if (toolsRead) {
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
      .all({ ...hourBindings, costFrom: toolFrom - hourMs })) {
      uncosted.add(`${row.host}\u0000${row.sessionId}`);
      roleUsd.set(row.role, null);
    }
  }
  const sessionUsd = (host: string, sessionId: string) => {
    if (!toolsRead) return null;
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
    const cutCoverage = readSessionCutCoverage(
      db,
      read.receipt.generation,
      row.host,
      row.sessionId
    );
    role.top.push({
      ...row,
      ...(cutCoverage && { cutCoverage }),
      workMs: Math.round(parts?.work ?? 0),
      parts: rounded(parts),
      usd: sessionUsd(row.host, row.sessionId),
      tools: [],
    });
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
        usd: toolsRead ? (roleUsd.get(role) ?? (roleUsd.has(role) ? null : 0)) : null,
      };
    })
    .sort((a, b) => (b.parts?.work ?? 0) - (a.parts?.work ?? 0) || a.role.localeCompare(b.role));

  // The listed sessions' own classes of tool call, in one read.
  const listed = roleList.flatMap((role) => role.top);
  if (toolsRead && listed.length > 0) {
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
        toolFrom,
        toolTo,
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
  // A cost per graded function needs cost read over the same window as the grades.
  const wholeWindow = toolsRead && toolFrom === firstHour && toolThrough === requestedToolTo;
  const gradeReplicaUnavailable = read.receipt.coverage.some(
    ({ source, state, detail }) =>
      source === "events.graded_runs" && state === "unknown" && detail === replicaStatusUnavailable
  );
  const graded = readGraded(db, repositories, read.from, read.to, gradeReplicaUnavailable);
  // Work and cost per graded function need the change to cover the window they are summed over.
  const added = graded.coversWindow ? graded.functionsAdded : null;

  // Sessions on the same hosts that belong to no experiment, over the same hours.
  let others: Experiment["others"] = null;
  if (toolsRead) {
    // A join against the members, which SQLite indexes on its own, not a row-value NOT IN.
    const outside = (table: string, select: string, rest = "") =>
      `WITH members AS (SELECT DISTINCT host, session_id FROM experiment_memberships)
       SELECT ${select} FROM ${table} t
       LEFT JOIN members m ON m.host = t.host AND m.session_id = t.session_id
       WHERE m.host IS NULL AND t.host IN (SELECT value FROM json_each($hosts))
         AND t.hour >= $toolFrom AND t.hour < $toolTo ${rest}`;
    const outsideBindings = { hosts: JSON.stringify(hosts), toolFrom, toolTo };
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
      "No grade from before the window is kept, so the graded change runs from the window's first grade and the work and cost per graded function are not shown."
    );
  if ((totalParts?.outsideClassifier ?? 0) > 0)
    notes.push(
      "“Outside its records” is time a session was open before its first or after its last classified entry; it is not work. A Legion session's record ends at the newest entry of its source, which comes 7 minutes after its last message, so most of this time is that tail."
    );
  if (toolHoldDetail !== null) notes.push(toolHoldDetail);
  if (!openToolLoad && !toolsRead)
    notes.push("Tool time and model cost have not been read for this window yet.");
  else if (toolsRead) {
    if (!wholeWindow)
      notes.push(
        `Tool time and model cost cover ${iso(toolFrom)} to ${iso(toolTo)}. Cost per graded function requires the full window.`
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
  db.run("DROP TABLE temp.experiment_read_sessions");
  return {
    receipt: {
      ...read.receipt,
      coverage: [
        ...read.receipt.coverage,
        ...(toolsRead && toolThrough !== null
          ? [
              {
                source: toolDaySource,
                host: null,
                through: iso(toolThrough),
                state: "partial" as const,
                detail: `${toolDayCutLimit} This affects totals by class and role, session tool times, and model cost coverage and cost per graded function.`,
              },
            ]
          : []),
        ...(toolHoldDetail !== null
          ? [
              {
                source: toolCostCoverageSource,
                host: null,
                through: toolThrough === null ? null : iso(toolThrough),
                state: openToolLoad ? ("unknown" as const) : ("partial" as const),
                detail: toolHoldDetail,
              },
            ]
          : []),
      ],
    },
    graded,
    delivered: {
      rule: deliveredRule,
      repositories,
      counts: kinds,
      days: [...days].sort(([a], [b]) => a - b).map(([day, n]) => ({ day: iso(day), ...n })),
      pulls,
    },
    roles: roleList,
    total: { sessions: totalSessions, parts: rounded(totalParts) },
    workPerFunctionMs:
      added !== null && added > 0 && totalParts !== null
        ? Math.round(totalParts.work / added)
        : null,
    tools:
      toolsRead && toolThrough !== null
        ? {
            from: iso(toolFrom),
            through: iso(toolThrough),
            classes: [...classes]
              .map(([name, entry]) => ({ class: name, ...entry }))
              .sort((a, b) => b.ms - a.ms || a.class.localeCompare(b.class)),
          }
        : null,
    cost: toolsRead
      ? {
          usd,
          unpriced,
          uncosted: uncosted.size,
          perFunctionUsd:
            usd !== null && wholeWindow && added !== null && added > 0 ? usd / added : null,
        }
      : null,
    others,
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
  const coverage = read.receipt.coverage.filter(({ source }) => source !== unknownSessionsSource);
  const hasCandidateNotes =
    db.query("SELECT 1 FROM sqlite_schema WHERE name = 'experiment_cut_notes'").get() !== null &&
    db.query("SELECT 1 FROM generation WHERE experiment_cut_notes_generation_id = id").get() !==
      null;
  if (hasCandidateNotes || coverage.length !== read.receipt.coverage.length) {
    const notes = hasCandidateNotes
      ? "SELECT host, reason, session_id FROM experiment_cut_notes"
      : `SELECT host, reason, session_id FROM session_cut_notes note
         WHERE generation_id = ? AND state = 'unknown' AND reason NOT GLOB 'linked_*' AND (
           reason = 'unknown_membership' OR (
             host IN (
               SELECT host FROM coverage
               WHERE source IN ('experiment membership', 'legacy trial membership')
             ) AND NOT EXISTS (
               SELECT 1 FROM experiment_memberships member
               WHERE member.host = note.host AND member.session_id = note.session_id
                 AND member.started_at < ? AND coalesce(member.ended_at, member.started_at) >= ?
             )
           )
         )`;
    const unknown = db
      .query<
        { host: string; reason: Parameters<typeof sessionRowsDetail>[0]; sessions: string },
        (string | number)[]
      >(
        `SELECT host, reason, json_group_array(session_id ORDER BY session_id) AS sessions
         FROM (${notes})
         GROUP BY host, reason ORDER BY host, reason`
      )
      .all(...(hasCandidateNotes ? [] : [read.receipt.generation, read.to, read.from]));
    for (const { host, reason, sessions } of unknown)
      coverage.push({
        source: unknownSessionsSource,
        host,
        through: null,
        state: "unknown",
        detail: sessionRowsDetail(reason, host, JSON.parse(sessions) as string[]),
      });
  }
  return {
    receipt: { ...read.receipt, coverage },
    experiments: rows.map((row) => ({ ...row, repository: repositoryExperiment.test(row.id) })),
  };
}
