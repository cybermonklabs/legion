import type { Database } from "bun:sqlite";
import { pageSize } from "../../../../shared/contract";
import { type Bindings, iso, type SelectionRead } from "../../../selection";
import type { Work } from "./contract";
import {
  decideForecast,
  experimentForecast,
  type ForecastInterval,
  rangesAtCut,
  type StudyRow,
  scoreStudy,
} from "./forecast";

type Issue = Work["prerequisiteChain"][number];
type WorkIssue = Work["issues"]["rows"][number];
type Prerequisite = WorkIssue["prerequisites"][number];
type StatusRow = Omit<Issue, "href">;
type OpenRow = StatusRow & { owner: string | null };
type EdgeRow = StatusRow & {
  issueKey: string;
  eventId: number;
  recordedAt: number;
  inScope: number;
  state: Prerequisite["state"];
};
type CountsRow = Work["counts"] & {
  firstBlocked: string | null;
  firstUnresolved: string | null;
  openKeys: string;
};

/** One page of open issues, and the key of its last row when another page follows. */
export type IssuePage = { rows: WorkIssue[]; last: string | null };
/** A read of open work at the selection's cut, as of the receipts up to `observedAt`. */
export type WorkRead = {
  db: Database;
  read: SelectionRead;
  observedAt: number;
  dispatchOrigin: string | undefined;
};

function snapshotAt(key: string, at = "$to") {
  return `(SELECT s.rowid FROM overview_work_snapshot s
    WHERE s.issue_key = ${key} AND s.at <= ${at} AND s.observed_at <= $observedAt
    ORDER BY s.at DESC, s.event_id DESC, s.observed_at DESC LIMIT 1)`;
}

function holdsLink(snapshot: string, blocker: string) {
  return `EXISTS (SELECT 1 FROM overview_work_edge x
    WHERE (x.issue_key, x.at, x.event_id, x.observed_at, x.blocker)
      = (${snapshot}.issue_key, ${snapshot}.at, ${snapshot}.event_id, ${snapshot}.observed_at, ${blocker}))`;
}

function linkStart(issue: string, blocker: string) {
  return `(SELECT f.rowid FROM overview_work_snapshot f
    WHERE f.issue_key = ${issue} AND f.at <= $to AND f.observed_at <= $observedAt
      AND ${holdsLink("f", blocker)}
      AND NOT EXISTS (SELECT 1 FROM overview_work_snapshot g
        WHERE g.issue_key = ${issue} AND g.at <= $to AND g.observed_at <= $observedAt
          AND (g.at, g.event_id, g.observed_at) > (f.at, f.event_id, f.observed_at)
          AND NOT ${holdsLink("g", blocker)})
    ORDER BY f.at, f.event_id, f.observed_at LIMIT 1)`;
}

const links = `JOIN overview_work_edge e ON (e.issue_key, e.at, e.event_id, e.observed_at)
    = (i.issue_key, i.at, i.event_id, i.observed_at)`;
const lookupBlocker = `LEFT JOIN overview_work_snapshot b ON b.rowid = ${snapshotAt("e.blocker")}`;
const withinPage = "SELECT value FROM json_each($pageKeys)";

/** The first open prerequisite of a waiting issue, and how many open prerequisites it has. */
export type OpenPrerequisite = {
  issueKey: string;
  blocker: string;
  open: number;
  linkedAt: number;
  linkObservedAt: number;
};

/**
 * The first open prerequisite, by blocker key, of each named issue that is open in its own
 * snapshot at the cut. A prerequisite is a link in that snapshot whose blocker is open in the
 * blocker's own snapshot at the cut. `linkedAt` and `linkObservedAt` are the event time and the
 * receipt time of the first snapshot at or before the cut that holds the link since the issue last
 * held no such link, so a later edit of the issue does not move them.
 */
export function openPrerequisites(
  db: Database,
  keys: readonly string[],
  to: number,
  observedAt: number
): Map<string, OpenPrerequisite> {
  if (keys.length === 0) return new Map();
  const rows = db
    .query<OpenPrerequisite, [Bindings]>(`WITH waiting AS MATERIALIZED (
      SELECT i.* FROM json_each($keys) k
      JOIN overview_work_snapshot i ON i.rowid = ${snapshotAt("k.value")}
      WHERE i.state = 'open'
    ), open_edges AS (
      SELECT i.issue_key, e.blocker, count(*) OVER (PARTITION BY i.issue_key) AS open,
        row_number() OVER (PARTITION BY i.issue_key ORDER BY e.blocker) AS n
      FROM waiting i ${links} ${lookupBlocker}
      WHERE b.state = 'open'
    )
    SELECT o.issue_key AS issueKey, o.blocker, o.open, l.at AS linkedAt,
      l.observed_at AS linkObservedAt
    FROM open_edges o JOIN overview_work_snapshot l ON l.rowid = ${linkStart("o.issue_key", "o.blocker")}
    WHERE o.n = 1`)
    .all({ keys: JSON.stringify(keys), to, observedAt });
  return new Map(rows.map((row) => [row.issueKey, row]));
}

function studySql(filter: string) {
  return `WITH starts AS (
    SELECT issue_key, at, observed_at, kind, row_number() OVER (
      PARTITION BY issue_key ORDER BY observed_at, event_id, at) AS n
    FROM overview_work_snapshot
    WHERE state = 'open' AND at <= $to AND observed_at <= $observedAt ${filter}
  ), finishes AS (
    SELECT issue_key, at, observed_at, row_number() OVER (
      PARTITION BY issue_key ORDER BY at, event_id, observed_at) AS n
    FROM overview_work_snapshot
    WHERE state = 'done' AND at <= $to AND observed_at <= $observedAt ${filter}
  )
  SELECT s.issue_key AS key, json_array(k.project, s.kind) AS stratum, s.at AS startAt,
    s.observed_at AS forecastAt, f.at AS finishAt, f.observed_at AS finishObservedAt
  FROM starts s JOIN overview_work_key k USING (issue_key)
  LEFT JOIN finishes f ON f.issue_key = s.issue_key AND f.n = 1
  WHERE s.n = 1`;
}
const allStudy = studySql("");
const projectStudy = studySql(`AND issue_key IN (SELECT issue_key FROM overview_work_key
      WHERE project IN (SELECT project FROM overview_work_key
        WHERE issue_key IN (SELECT value FROM json_each($keys))))`);

/**
 * The study rows at the cut: each issue's first open record by arrival, when a forecast can
 * start, and its first done record by event time. With `keys`, only the issues of those keys'
 * projects, which hold every finish their ranges train on.
 */
export function readStudy(
  db: Database,
  to: number,
  observedAt: number,
  keys?: readonly string[]
): StudyRow[] {
  if (keys === undefined) return db.query<StudyRow, [Bindings]>(allStudy).all({ to, observedAt });
  return db
    .query<StudyRow, [Bindings]>(projectStudy)
    .all({ to, observedAt, keys: JSON.stringify(keys) });
}

const forecastStatuses = new WeakMap<Database, Map<string, Work["forecast"]["status"]>>();

function statusKey(read: SelectionRead, observedAt: number) {
  return JSON.stringify([read.receipt.generation, read.receipt.scope, read.to, observedAt]);
}

/** The forecast of a selection at its cut, with the ranges of its open issues when it is available. */
function selectionForecast(
  db: Database,
  read: SelectionRead,
  observedAt: number,
  openKeys: readonly string[],
  study: readonly StudyRow[] = readStudy(db, read.to, observedAt)
) {
  const ranges = rangesAtCut(study, openKeys);
  const forecast = decideForecast(scoreStudy(study, read.to), ranges.size);
  if (forecast.status !== "available") ranges.clear();
  const statuses = forecastStatuses.get(db) ?? new Map<string, Work["forecast"]["status"]>();
  forecastStatuses.set(db, statuses);
  statuses.set(statusKey(read, observedAt), forecast.status);
  if (statuses.size > 32) statuses.delete(statuses.keys().next().value as string);
  return { forecast, ranges };
}

/**
 * The forecast status that the first page of this selection showed. Each process keeps the last
 * few for each read model, so a later page neither runs the test again nor trusts a status that a
 * client sent back. On a miss it decides the status as the first page does.
 */
function forecastStatus({ db, read, observedAt }: WorkRead): Work["forecast"]["status"] {
  if (read.receipt.scope.kind === "experiments") return experimentForecast.status;
  const known = forecastStatuses.get(db)?.get(statusKey(read, observedAt));
  if (known !== undefined) return known;
  const openKeys = db
    .query<{ keys: string }, [Bindings]>(`${scopedWork(read)}
    SELECT json_group_array(issue_key) AS keys FROM work WHERE state = 'open'`)
    .get({ ...read.bindings, observedAt });
  return selectionForecast(db, read, observedAt, JSON.parse(openKeys?.keys ?? "[]")).forecast
    .status;
}

/** The scoped issues with their snapshot at the cut. A scoped issue without one is unknown. */
function scopedWork(read: SelectionRead) {
  return `WITH ${read.scoped}, work AS MATERIALIZED (
    SELECT c.issue_key, i.at, i.event_id, i.observed_at, i.title, i.status, i.owner,
      coalesce(i.state, 'unknown') AS state, i.created, i.ancestors, i.kind
    FROM scoped c LEFT JOIN overview_work_snapshot i ON i.rowid = ${snapshotAt("c.issue_key")}
  )`;
}

function dispatchHref(origin: string | undefined, key: string, comment?: string) {
  if (!origin) return `dispatch://${key}${comment ? `/comment/${comment}` : ""}`;
  return new URL(`/issues/${key}${comment ? `/comments/${comment}` : ""}`, origin).href;
}

function readIssuePage(
  { db, read, observedAt, dispatchOrigin }: WorkRead,
  after: string | null,
  rangesFor: (keys: string[]) => Map<string, ForecastInterval>
): IssuePage {
  const scope = scopedWork(read);
  const bindings: Bindings = { ...read.bindings, observedAt };
  const page = db
    .query<OpenRow & { state: string }, [Bindings]>(`${scope}
    SELECT issue_key AS key, title, status, owner, state FROM work
    WHERE state IN ('open', 'unknown') AND ($after IS NULL OR issue_key > $after)
    ORDER BY issue_key LIMIT $limit`)
    .all({ ...bindings, after, limit: pageSize + 1 });
  const last = page.length > pageSize ? (page[pageSize - 1]?.key ?? null) : null;
  if (last !== null) page.pop();
  if (page.length === 0) return { rows: [], last };
  const keys = page.map(({ key }) => key);
  const href = (key: string, comment?: string) => dispatchHref(dispatchOrigin, key, comment);
  const pageBindings = { ...bindings, pageKeys: JSON.stringify(keys) };
  const prerequisites = new Map<string, Prerequisite[]>();
  const witnessed = db
    .query<EdgeRow, [Bindings]>(`${scope}
    SELECT i.issue_key AS issueKey, e.blocker AS key, b.title, b.status, l.event_id AS eventId,
      l.at AS recordedAt, EXISTS (SELECT 1 FROM scoped WHERE issue_key = e.blocker) AS inScope,
      CASE WHEN b.state = 'open' THEN 'open' WHEN b.state = 'done' THEN 'cleared' ELSE 'unknown' END AS state
    FROM work i ${links} ${lookupBlocker}
    JOIN overview_work_snapshot l ON l.rowid = ${linkStart("i.issue_key", "e.blocker")}
    WHERE i.issue_key IN (${withinPage})
    ORDER BY i.issue_key, b.state IS 'done', e.blocker`)
    .all(pageBindings);
  for (const { issueKey, inScope, eventId, recordedAt, ...row } of witnessed) {
    const item = {
      ...row,
      eventId: String(eventId),
      recordedAt: iso(recordedAt),
      href: href(row.key),
      evidenceHref: href(issueKey),
      outsideScope: !inScope,
    };
    const items = prerequisites.get(issueKey);
    if (items) items.push(item);
    else prerequisites.set(issueKey, [item]);
  }
  const estimates = new Map<string, NonNullable<WorkIssue["ownerEstimate"]>>();
  const ownerComments = db
    .query<
      { key: string; id: string; at: number; owner: string; text: string },
      [Bindings]
    >(`${scope},
    versions AS (
      SELECT c.*, row_number() OVER (PARTITION BY c.issue_key, c.id
        ORDER BY c.at DESC, c.event_id DESC, c.observed_at DESC) AS revision
      FROM overview_work_comment c
      WHERE c.issue_key IN (${withinPage}) AND c.at <= $to AND c.observed_at <= $observedAt
    )
    SELECT c.issue_key AS key, c.id, c.at, c.author AS owner, c.estimate AS text
    FROM versions c JOIN work i ON i.issue_key = c.issue_key
    JOIN overview_work_snapshot owner_at_comment ON owner_at_comment.rowid = ${snapshotAt("c.issue_key", "c.at")}
    WHERE c.revision = 1 AND c.estimate IS NOT NULL AND c.author = i.owner AND c.author = owner_at_comment.owner
    ORDER BY c.at DESC, c.event_id DESC, c.observed_at DESC`)
    .all(pageBindings);
  for (const { key, id, at, ...row } of ownerComments) {
    if (!estimates.has(key)) estimates.set(key, { ...row, at: iso(at), href: href(key, id) });
  }
  const ranges = rangesFor(page.filter(({ state }) => state === "open").map(({ key }) => key));
  const rows = page.map(({ state: _state, ...row }) => {
    const range = ranges.get(row.key);
    return {
      ...row,
      href: href(row.key),
      ownerEstimate: estimates.get(row.key) ?? null,
      range: range ? { from: iso(range.from), to: iso(range.to) } : null,
      prerequisites: prerequisites.get(row.key) ?? [],
    };
  });
  return { rows, last };
}

/**
 * Open work in the selection's scope at its cut: the counts, the forecast and its test, the first
 * page of open issues, one recorded prerequisite chain and the completion series. The scope is the
 * shared one of `scopeFilter`, and each issue's state comes from its own snapshot at the cut.
 */
export function readWorkFirst(work: WorkRead) {
  const { db, read, observedAt, dispatchOrigin } = work;
  const { to, from } = read;
  const scope = scopedWork(read);
  const bindings: Bindings = { ...read.bindings, observedAt };
  const countsRow = db
    .query<CountsRow, [Bindings]>(`${scope}, prerequisites AS (
    SELECT i.issue_key, max(b.state IS 'open') AS blocked,
      max(b.state IS NOT 'open' AND b.state IS NOT 'done') AS unresolved
    FROM work i ${links} ${lookupBlocker} WHERE i.state = 'open' GROUP BY i.issue_key
  ) SELECT count(*) AS total, count(*) FILTER (WHERE state = 'open') AS open,
    count(*) FILTER (WHERE state = 'done') AS done, count(*) FILTER (WHERE state = 'closedOther') AS closedOther,
    count(*) FILTER (WHERE state = 'unknown') AS unknown,
    count(*) FILTER (WHERE p.blocked) AS blocked, count(*) FILTER (WHERE p.unresolved) AS unresolved,
    min(i.issue_key) FILTER (WHERE p.blocked) AS firstBlocked,
    min(i.issue_key) FILTER (WHERE p.unresolved) AS firstUnresolved,
    json_group_array(i.issue_key) FILTER (WHERE i.state = 'open') AS openKeys
  FROM work i LEFT JOIN prerequisites p USING (issue_key)`)
    .get(bindings);
  if (countsRow === null) throw new Error("The open work counts returned no row.");
  const { firstBlocked, firstUnresolved, openKeys, ...counts } = countsRow;
  let forecast = experimentForecast;
  let ranges = new Map<string, ForecastInterval>();
  if (read.receipt.scope.kind !== "experiments")
    ({ forecast, ranges } = selectionForecast(db, read, observedAt, JSON.parse(openKeys)));
  const issues = readIssuePage(work, null, () => ranges);
  const href = (key: string) => dispatchHref(dispatchOrigin, key);

  const chain: Issue[] = [];
  const first = firstBlocked ?? firstUnresolved;
  if (first !== null) {
    const cut = { to, observedAt };
    const current = db.query<StatusRow, [Bindings]>(`SELECT issue_key AS key, title, status
      FROM overview_work_snapshot WHERE rowid = ${snapshotAt("$key")}`);
    const next = db.query<StatusRow, [Bindings]>(`SELECT e.blocker AS key, b.title, b.status
      FROM overview_work_snapshot i ${links} ${lookupBlocker}
      WHERE i.rowid = ${snapshotAt("$key")} AND b.state IS NOT 'done'
        AND e.blocker NOT IN (SELECT value FROM json_each($seen))
      ORDER BY b.state IS 'open' DESC, e.blocker LIMIT 1`);
    const seen: string[] = [];
    let row = current.get({ ...cut, key: first });
    while (row !== null && chain.length < 8) {
      chain.push({ ...row, href: href(row.key) });
      seen.push(row.key);
      row = next.get({ ...cut, key: row.key, seen: JSON.stringify(seen) });
    }
  }

  let history: Work["history"] = null;
  if (counts.total > 0) {
    const hour = 3_600_000;
    const step = Math.max(hour, Math.ceil((to - from) / (24 * hour)) * hour);
    const points = [];
    for (let at = from; at < to; at += step) points.push(at);
    points.push(to);
    const series = db
      .query<{ at: number; total: number; done: number; unknown: number }, [Bindings]>(`${scope}
      SELECT p.value AS at, count(h.rowid) AS total, count(*) FILTER (WHERE h.state = 'done') AS done,
        count(*) FILTER (WHERE h.state = 'unknown' OR (h.rowid IS NULL AND NOT EXISTS (
          SELECT 1 FROM overview_work_snapshot c WHERE c.issue_key = i.issue_key AND c.created = 1
            AND c.at <= $to AND c.observed_at <= $observedAt))) AS unknown
      FROM json_each($points) p CROSS JOIN work i
      LEFT JOIN overview_work_snapshot h ON h.rowid = ${snapshotAt("i.issue_key", "p.value")}
      GROUP BY p.value ORDER BY p.value`)
      .all({ ...bindings, points: JSON.stringify(points) });
    history = { basis: "scope-at-end", points: series.map((row) => ({ ...row, at: iso(row.at) })) };
  }
  return {
    counts,
    issues,
    prerequisiteChain: chain.length > 1 ? chain : [],
    history,
    forecast,
  };
}

/**
 * A later page of open issues. It runs neither the completion series nor, after the first page
 * in this process, the forecast test. It shows the first page's forecast status, and fits ranges
 * only for its own open rows, from the finishes in their projects.
 */
export function readWorkPage(
  work: WorkRead,
  after: string
): IssuePage & { status: Work["forecast"]["status"] } {
  const { db, read, observedAt } = work;
  const status = forecastStatus(work);
  const page = readIssuePage(work, after, (keys) =>
    status === "available" ? rangesAtCut(readStudy(db, read.to, observedAt, keys), keys) : new Map()
  );
  return { ...page, status };
}
