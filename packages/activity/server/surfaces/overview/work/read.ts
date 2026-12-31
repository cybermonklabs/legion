import type { Database } from "bun:sqlite";
import { pageSize } from "../../../../shared/contract";
import { HttpError } from "../../../http";
import {
  type Bindings,
  iso,
  issueFieldHiddenSql,
  issueVisibilitySql,
  type SelectionRead,
} from "../../../selection";
import {
  type ClaimContext,
  claimsFor,
  issuesAtCut,
  type OverviewSources,
  snapshotAt,
} from "../claims";
import type { Claims } from "../figures";
import {
  type ShouldMove,
  shouldMovePriorities,
  type Work,
  type WorkGroup,
  workGroups,
} from "./contract";
import {
  decideForecast,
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
  eventId: string;
  recordedAt: number;
  inScope: number;
  state: Prerequisite["state"];
};
type CountsRow = NonNullable<Work["counts"]> & {
  firstBlocked: string | null;
  firstUnresolved: string | null;
  openKeys: string;
};

/** A row's place in the open-work list: its group's rank in `workGroups`, and its key. */
export type WorkPosition = { rank: number; key: string };
/**
 * One page of open issues, the position of its last row when another page follows, and the size of
 * the whole list, which only the first page of a known list states.
 */
export type IssuePage = { rows: WorkIssue[]; last: WorkPosition | null; total: number | null };
/** A read of open work at the selection's cut, as of the receipts up to `observedAt`. */
export type WorkRead = {
  db: Database;
  read: SelectionRead;
  observedAt: number;
  dispatchOrigin: string | undefined;
};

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
const withinPage = "SELECT value FROM json_each($pageKeys)";

/**
 * The blocker of each link `e` as the generation may publish it. `join` reads the blocker's
 * snapshot `b` at the cut only for a key the generation may publish (`visible`), and `state`,
 * `title` and `status` read as not known a field the current issue tree withholds. A link to a
 * blocker that is not visible keeps its place as a prerequisite whose state is not known, and a
 * list leaves its key out.
 */
type BlockerSql = { join: string; visible: string; state: string; title: string; status: string };

function blockerSql(db: Database): BlockerSql {
  const visible = issueVisibilitySql(db, "e.blocker");
  const hidden = (field: "title" | "status") => issueFieldHiddenSql(db, "e.blocker", field);
  return {
    join: `LEFT JOIN overview_work_snapshot b ON b.rowid = ${snapshotAt("e.blocker")} AND ${visible}`,
    visible,
    state: `iif(${hidden("status")}, NULL, b.state)`,
    title: `iif(${hidden("title")}, NULL, b.title)`,
    status: `iif(${hidden("status")}, NULL, b.status)`,
  };
}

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
 * held no such link, so a later edit of the issue does not move them. Neither issue is open while
 * the generation may not publish it or the current issue tree withholds its status.
 */
export function openPrerequisites(
  db: Database,
  keys: readonly string[],
  to: number,
  observedAt: number
): Map<string, OpenPrerequisite> {
  if (keys.length === 0) return new Map();
  const blocker = blockerSql(db);
  const rows = db
    .query<OpenPrerequisite, [Bindings]>(`WITH waiting AS MATERIALIZED (
      SELECT i.* FROM json_each($keys) k
      JOIN overview_work_snapshot i ON i.rowid = ${snapshotAt("k.value")}
      WHERE i.state = 'open' AND ${issueVisibilitySql(db, "k.value")}
        AND NOT ${issueFieldHiddenSql(db, "k.value", "status")}
    ), open_edges AS (
      SELECT i.issue_key, e.blocker, count(*) OVER (PARTITION BY i.issue_key) AS open,
        row_number() OVER (PARTITION BY i.issue_key ORDER BY e.blocker) AS n
      FROM waiting i ${links} ${blocker.join}
      WHERE ${blocker.state} = 'open'
    )
    SELECT o.issue_key AS issueKey, o.blocker, o.open, l.at AS linkedAt,
      l.observed_at AS linkObservedAt
    FROM open_edges o JOIN overview_work_snapshot l ON l.rowid = ${linkStart("o.issue_key", "o.blocker")}
    WHERE o.n = 1`)
    .all({ keys: JSON.stringify(keys), to, observedAt });
  return new Map(rows.map((row) => [row.issueKey, row]));
}

/**
 * The study reads only Dispatch's own records: a forecast may use only records that arrived before
 * it, and a life row (source `life`) has no receipt time of its own. An issue the generation may
 * not publish, or whose status the current issue tree withholds, trains and tests nothing,
 * whatever its records say: its state is not known, and the forecast must not tell it.
 */
function studySql(db: Database, filter: string) {
  return `WITH starts AS (
    SELECT issue_key, at, observed_at, kind, row_number() OVER (
      PARTITION BY issue_key ORDER BY observed_at, event_id, at) AS n
    FROM overview_work_snapshot
    WHERE state = 'open' AND source = 'dispatch' AND at <= $to AND observed_at <= $observedAt ${filter}
  ), finishes AS (
    SELECT issue_key, at, observed_at, row_number() OVER (
      PARTITION BY issue_key ORDER BY at, event_id, observed_at) AS n
    FROM overview_work_snapshot
    WHERE state = 'done' AND source = 'dispatch' AND at <= $to AND observed_at <= $observedAt ${filter}
  )
  SELECT s.issue_key AS key, json_array(k.project, s.kind) AS stratum, s.at AS startAt,
    s.observed_at AS forecastAt, f.at AS finishAt, f.observed_at AS finishObservedAt
  FROM starts s JOIN overview_work_key k USING (issue_key)
  LEFT JOIN finishes f ON f.issue_key = s.issue_key AND f.n = 1
  WHERE s.n = 1 AND ${issueVisibilitySql(db, "s.issue_key")}
    AND NOT ${issueFieldHiddenSql(db, "s.issue_key", "status")}`;
}
const projectFilter = `AND issue_key IN (SELECT issue_key FROM overview_work_key
      WHERE project IN (SELECT project FROM overview_work_key
        WHERE issue_key IN (SELECT value FROM json_each($keys))))`;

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
  if (keys === undefined)
    return db.query<StudyRow, [Bindings]>(studySql(db, "")).all({ to, observedAt });
  return db
    .query<StudyRow, [Bindings]>(studySql(db, projectFilter))
    .all({ to, observedAt, keys: JSON.stringify(keys) });
}

type ForecastStatus = NonNullable<Work["forecast"]>["status"];
const forecastStatuses = new WeakMap<Database, Map<string, ForecastStatus>>();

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
  const statuses = forecastStatuses.get(db) ?? new Map<string, ForecastStatus>();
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
function forecastStatus({ db, read, observedAt }: WorkRead): ForecastStatus {
  const known = forecastStatuses.get(db)?.get(statusKey(read, observedAt));
  if (known !== undefined) return known;
  const openKeys = db
    .query<{ keys: string }, [Bindings]>(`${issuesAtCut(read, true)}
    SELECT json_group_array(issue_key) AS keys FROM work WHERE state = 'open'`)
    .get({ ...read.bindings, observedAt });
  return selectionForecast(db, read, observedAt, JSON.parse(openKeys?.keys ?? "[]")).forecast
    .status;
}

function dispatchHref(origin: string | undefined, key: string, comment?: string) {
  if (!origin) return `dispatch://${key}${comment ? `/comment/${comment}` : ""}`;
  return new URL(`/issues/${key}${comment ? `/comments/${comment}` : ""}`, origin).href;
}

/**
 * What puts an open issue in each group, in the order `workGroups` names: blocked (an open
 * recorded prerequisite at the cut), then in progress (an open status other than the not-started
 * ones), then the rest, which holds the issues whose state is not known.
 */
const groupRule: Record<WorkGroup, string> = {
  blocked: "issue_key IN (SELECT issue_key FROM blocked)",
  in_progress: "state = 'open' AND status NOT IN ('triage', 'icebox', 'backlog', 'todo')",
  rest: "1",
};
/** The group of a row's rank, which is that group's place in `workGroups`. */
export function groupOfRank(rank: number): WorkGroup {
  const group = workGroups[rank];
  if (group === undefined) throw new Error(`The open-work rank ${rank} names no group.`);
  return group;
}
function listedCte(blocker: BlockerSql) {
  return `blocked AS (
    SELECT DISTINCT i.issue_key FROM work i ${links} ${blocker.join}
    WHERE i.state = 'open' AND ${blocker.state} = 'open'
  ), listed AS (
    SELECT issue_key AS key, title, status, owner, state,
      CASE ${workGroups.map((group, rank) => `WHEN ${groupRule[group]} THEN ${rank}`).join(" ")}
        END AS rank
    FROM work WHERE state = 'open' OR (state = 'unknown' AND at IS NOT NULL)
  )`;
}

/**
 * One page of the open-work list. `counted` reads the whole list's size, which only the first page
 * states; a later page leaves it null. A cursor whose rank no longer holds its key names a place
 * this list does not have, so it is refused: the list changed, and the page would drop or repeat
 * rows.
 */
function readIssuePage(
  { db, read, observedAt, dispatchOrigin }: WorkRead,
  after: WorkPosition | null,
  rangesFor: (keys: string[]) => Map<string, ForecastInterval>,
  counted: boolean
): IssuePage {
  const scope = issuesAtCut(read, true);
  const blocker = blockerSql(db);
  const listed = listedCte(blocker);
  const bindings: Bindings = { ...read.bindings, observedAt };
  if (
    after !== null &&
    !db
      .query<{ held: number }, [Bindings]>(`${scope}, ${listed}
      SELECT count(*) AS held FROM listed WHERE rank = $afterRank AND key = $afterKey`)
      .get({ ...bindings, afterRank: after.rank, afterKey: after.key })?.held
  )
    throw new HttpError(
      400,
      "invalid_cursor",
      "Use the cursor from the previous page of this open-work list."
    );
  const page = db
    .query<OpenRow & { state: string; rank: number; total: number | null }, [Bindings]>(`${scope},
    ${listed}
    SELECT *, ${counted ? "count(*) OVER ()" : "NULL"} AS total FROM listed
    WHERE $afterRank IS NULL OR (rank, key) > ($afterRank, $afterKey)
    ORDER BY rank, key LIMIT $limit`)
    .all({
      ...bindings,
      afterRank: after?.rank ?? null,
      afterKey: after?.key ?? null,
      limit: pageSize + 1,
    });
  const total = counted ? (page[0]?.total ?? 0) : null;
  const end = page.length > pageSize ? page[pageSize - 1] : undefined;
  const last = end ? { rank: end.rank, key: end.key } : null;
  if (last !== null) page.pop();
  if (page.length === 0) return { rows: [], last, total };
  const keys = page.map(({ key }) => key);
  const href = (key: string, comment?: string) => dispatchHref(dispatchOrigin, key, comment);
  const pageBindings = { ...bindings, pageKeys: JSON.stringify(keys) };
  const prerequisites = new Map<string, Prerequisite[]>();
  const witnessed = db
    .query<EdgeRow, [Bindings]>(`${scope}
    SELECT i.issue_key AS issueKey, e.blocker AS key, ${blocker.title} AS title,
      ${blocker.status} AS status,
      iif(l.source = 'life', 'issue-life', CAST(l.event_id AS TEXT)) AS eventId,
      l.at AS recordedAt, EXISTS (SELECT 1 FROM scoped WHERE issue_key = e.blocker) AS inScope,
      CASE ${blocker.state} WHEN 'open' THEN 'open' WHEN 'done' THEN 'cleared' ELSE 'unknown' END AS state
    FROM work i ${links} ${blocker.join}
    JOIN overview_work_snapshot l ON l.rowid = ${linkStart("i.issue_key", "e.blocker")}
    WHERE i.issue_key IN (${withinPage}) AND ${blocker.visible}
    ORDER BY i.issue_key, ${blocker.state} IS 'done', e.blocker`)
    .all(pageBindings);
  for (const { issueKey, inScope, recordedAt, ...row } of witnessed) {
    const item = {
      ...row,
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
  const rows = page.map(({ state: _state, rank, total: _total, ...row }) => {
    const range = ranges.get(row.key);
    return {
      ...row,
      group: groupOfRank(rank),
      href: href(row.key),
      ownerEstimate: estimates.get(row.key) ?? null,
      range: range ? { from: iso(range.from), to: iso(range.to) } : null,
      prerequisites: prerequisites.get(row.key) ?? [],
    };
  });
  return { rows, last, total };
}

/** The claims an open-work read needs: its counts, its series and its forecast. */
export type WorkClaims = Pick<Claims, "counts" | "series" | "forecast">;

/**
 * Open work in the selection's scope at its cut: the counts, the forecast and its test, the first
 * page of open issues, one recorded prerequisite chain and the completion series. Each reads the
 * issues of `issuesAtCut`, and runs only when its claim is not unknown.
 */
export function readWorkFirst(work: WorkRead, claims: WorkClaims) {
  const { db, read, observedAt, dispatchOrigin } = work;
  if (claims.counts.state === "unknown")
    return {
      counts: null,
      issues: { rows: [], last: null, total: null },
      prerequisiteChain: [],
      history: null,
      forecast: null,
    };
  const { to, from } = read;
  const scope = issuesAtCut(read, true);
  const blocker = blockerSql(db);
  const bindings: Bindings = { ...read.bindings, observedAt };
  const countsRow = db
    .query<CountsRow, [Bindings]>(`${scope}, prerequisites AS (
    SELECT i.issue_key, max(${blocker.state} IS 'open') AS blocked,
      max(${blocker.state} IS NOT 'open' AND ${blocker.state} IS NOT 'done') AS unresolved
    FROM work i ${links} ${blocker.join} WHERE i.state = 'open' GROUP BY i.issue_key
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
  const { forecast, ranges } =
    claims.forecast.state === "unknown"
      ? { forecast: null, ranges: new Map<string, ForecastInterval>() }
      : selectionForecast(db, read, observedAt, JSON.parse(openKeys));
  const issues = readIssuePage(work, null, () => ranges, true);
  const href = (key: string) => dispatchHref(dispatchOrigin, key);

  const chain: Issue[] = [];
  const first = firstBlocked ?? firstUnresolved;
  if (first !== null) {
    const cut = { to, observedAt };
    const current = db.query<StatusRow, [Bindings]>(`SELECT c.issue_key AS key,
      iif(${issueFieldHiddenSql(db, "c.issue_key", "title")}, NULL, c.title) AS title,
      iif(${issueFieldHiddenSql(db, "c.issue_key", "status")}, NULL, c.status) AS status
      FROM overview_work_snapshot c WHERE c.rowid = ${snapshotAt("$key")}`);
    const next = db.query<StatusRow, [Bindings]>(`SELECT e.blocker AS key,
      ${blocker.title} AS title, ${blocker.status} AS status
      FROM overview_work_snapshot i ${links} ${blocker.join}
      WHERE i.rowid = ${snapshotAt("$key")} AND ${blocker.state} IS NOT 'done' AND ${blocker.visible}
        AND e.blocker NOT IN (SELECT value FROM json_each($seen))
      ORDER BY ${blocker.state} IS 'open' DESC, e.blocker LIMIT 1`);
    const seen: string[] = [];
    let row = current.get({ ...cut, key: first });
    while (row !== null && chain.length < 8) {
      chain.push({ ...row, href: href(row.key) });
      seen.push(row.key);
      row = next.get({ ...cut, key: row.key, seen: JSON.stringify(seen) });
    }
  }

  let history: Work["history"] = null;
  if (claims.series.state !== "unknown") {
    const hour = 3_600_000;
    const step = Math.max(hour, Math.ceil((to - from) / (24 * hour)) * hour);
    const points = [];
    for (let at = from; at < to; at += step) points.push(at);
    points.push(to);
    const series = db
      .query<{ at: number; total: number; done: number; unknown: number }, [Bindings]>(`${scope},
      undated AS (
        SELECT issue_key FROM work i WHERE NOT EXISTS (SELECT 1 FROM overview_work_snapshot c
          WHERE c.issue_key = i.issue_key AND c.created = 1 AND c.at <= $to AND c.observed_at <= $observedAt)
      )
      SELECT p.value AS at,
        count(*) FILTER (WHERE h.rowid IS NOT NULL OR u.issue_key IS NOT NULL) AS total,
        count(*) FILTER (WHERE h.state = 'done' AND NOT i.status_hidden) AS done,
        count(*) FILTER (WHERE (h.rowid IS NOT NULL AND (h.state = 'unknown' OR i.status_hidden))
          OR (h.rowid IS NULL AND u.issue_key IS NOT NULL)) AS unknown
      FROM json_each($points) p CROSS JOIN work i
      LEFT JOIN undated u ON u.issue_key = i.issue_key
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
  after: WorkPosition,
  claims: WorkClaims
): IssuePage & { status: ForecastStatus } {
  if (claims.counts.state === "unknown")
    return { rows: [], last: null, total: null, status: "unavailable" };
  const { db, read, observedAt } = work;
  const status = claims.forecast.state === "unknown" ? "unavailable" : forecastStatus(work);
  const page = readIssuePage(
    work,
    after,
    (keys) =>
      status === "available"
        ? rangesAtCut(readStudy(db, read.to, observedAt, keys), keys)
        : new Map(),
    false
  );
  return { ...page, status };
}

/** The place of a row in the should-move list: its priority, its last change and its key. */
export type ShouldMovePosition = { priority: number; lastChangeAt: number; key: string };
type ShouldMoveRow = ShouldMove["rows"][number];
/** One page of the should-move list, and the place of its last row when another page follows. */
export type ShouldMovePage = { rows: ShouldMoveRow[]; last: ShouldMovePosition | null };
/** The counts the card states beside its list, its own words, and its priority note. */
export type ShouldMoveCounts = Pick<
  ShouldMove,
  "count" | "unclaimed" | "priorityUnknown" | "statusWithheld" | "basis" | "note"
>;
/**
 * What the first-page read returns besides its page: the counts and words of the card, and, when
 * the checkpoint reaches back before the oldest issue event the read holds, that event's time, so
 * the route can refuse the card rather than read a 0 it cannot see behind.
 */
export type ShouldMoveRead = ShouldMoveCounts &
  ShouldMovePage & { beforeFirstEvent: number | null };

/** The least urgent priority the card reads: `shouldMovePriorities` names each one it holds. */
const leastUrgent = Math.max(...Object.keys(shouldMovePriorities).map(Number));
/**
 * The issues that should move and do not, at the cut and the checkpoint.
 * `priorities` is every issue of the selection with the priority it resolves to: the one Dispatch
 * resolved, else its own. An issue known only from its life has neither, so its priority is not
 * known, and it is in no other list here.
 * `unclaimed` holds those whose priority is critical or high, whose status is neither done nor
 * closed, and on which nobody holds a claim. It leaves out an issue whose status the current issue
 * tree withholds (`status_hidden`), whatever that status is: the status may be done, and the card
 * must not tell it. `card` keeps those of them that no unfinished prerequisite waits on and that
 * have no record after the checkpoint. A prerequisite counts as unfinished unless its own snapshot
 * at the cut is done, so one whose state is not known waits, as does one the generation may not
 * publish or whose status the current issue tree withholds.
 */
function shouldMoveCte(db: Database) {
  const blocker = blockerSql(db);
  return `unfinished AS (
    SELECT DISTINCT i.issue_key FROM work i ${links} ${blocker.join}
    WHERE ${blocker.state} IS NOT 'done'
  ), priorities AS (
    SELECT w.issue_key AS key, w.title, w.state, w.at AS lastChangeAt, s.priority AS own,
      s.resolved_priority AS resolved, coalesce(s.resolved_priority, s.priority) AS priority,
      s.claimed, w.status_hidden
    FROM work w LEFT JOIN overview_work_snapshot s
      ON (s.issue_key, s.at, s.event_id, s.observed_at)
        = (w.issue_key, w.at, w.event_id, w.observed_at)
  ), unclaimed AS (
    SELECT * FROM priorities
    WHERE priority <= ${leastUrgent} AND state NOT IN ('done', 'closedOther') AND claimed = 0
      AND NOT status_hidden
  ), card AS (
    SELECT * FROM unclaimed
    WHERE lastChangeAt <= $checkpoint AND key NOT IN (SELECT issue_key FROM unfinished)
  )`;
}
const shouldMoveOrder = "ORDER BY priority, lastChangeAt, key";
const shouldMoveRows = `SELECT key, title, priority, lastChangeAt,
    iif(own IS NOT NULL AND own = priority, 'own', 'resolved') AS priorityFrom
  FROM card
  WHERE $afterKey IS NULL
    OR (priority, lastChangeAt, key) > ($afterPriority, $afterChangeAt, $afterKey)
  ${shouldMoveOrder} LIMIT $limit`;

/** What the card says when a shown issue's own priority differs from the one Dispatch resolved. */
function priorityNote(differing: number) {
  if (differing === 0) return null;
  const issues =
    differing === 1
      ? "One issue on this card carries a priority of its own that differs from the one Dispatch resolved for it"
      : `${new Intl.NumberFormat("en-GB").format(differing)} issues on this card carry a priority of their own that differs from the one Dispatch resolved for them`;
  return `${issues}. The card shows the priority Dispatch resolved.`;
}

type ShouldMoveQueryRow = Omit<ShouldMoveRow, "href" | "lastChangeAt" | "status"> & {
  lastChangeAt: number;
};

function shouldMoveBindings(
  { read, observedAt }: WorkRead,
  checkpoint: number,
  after: ShouldMovePosition | null
): Bindings {
  return {
    ...read.bindings,
    observedAt,
    checkpoint,
    afterPriority: after?.priority ?? null,
    afterChangeAt: after?.lastChangeAt ?? null,
    afterKey: after?.key ?? null,
    limit: pageSize + 1,
  };
}

function shouldMoveList(work: WorkRead, checkpoint: number, after: ShouldMovePosition | null) {
  const { db, read, dispatchOrigin } = work;
  const page = db
    .query<ShouldMoveQueryRow, [Bindings]>(`${issuesAtCut(read, true)}, ${shouldMoveCte(db)}
    ${shouldMoveRows}`)
    .all(shouldMoveBindings(work, checkpoint, after));
  const end = page.length > pageSize ? page[pageSize - 1] : undefined;
  const last = end
    ? { priority: end.priority, lastChangeAt: end.lastChangeAt, key: end.key }
    : null;
  if (last !== null) page.pop();
  const rows = page.map((row) => ({
    ...row,
    status: null,
    lastChangeAt: iso(row.lastChangeAt),
    href: dispatchHref(dispatchOrigin, row.key),
  }));
  return { rows, last };
}

/**
 * The signals the should-move claim needs beyond the base sources, read from the scope at the
 * checkpoint: the issues with a record but no priority, the critical and high issues nobody claims
 * whose status the current issue tree withholds, and the oldest Dispatch issue event when the
 * checkpoint reaches back before it. Both the first page and a later page read them, so each page
 * carries the same claim.
 */
export type ShouldMoveClaimInputs = {
  priorityUnknown: number;
  statusWithheld: number;
  beforeFirstEvent: number | null;
};

export function shouldMoveClaimInputs(work: WorkRead, checkpoint: number): ShouldMoveClaimInputs {
  // The oldest Dispatch issue event the read holds for the scope. The card's rows are issues with
  // a priority, which only Dispatch records carry, so the boundary reads Dispatch's own
  // `issued_at`; a life snapshot carries no priority and never reaches the card. `priorityUnknown`
  // counts the issues with a record at the cut that carries no priority. `statusWithheld` counts
  // the issues `unclaimed` leaves out only because the current issue tree withholds their status.
  const row = work.db
    .query<
      { earliest: number | null; priorityUnknown: number; statusWithheld: number },
      [Bindings]
    >(`${issuesAtCut(work.read, true)}, ${shouldMoveCte(work.db)}
      SELECT (SELECT min(s.at) FROM overview_work_snapshot s JOIN scoped c USING (issue_key)
        WHERE s.source = 'dispatch' AND s.at <= $to AND s.observed_at <= $observedAt) AS earliest,
        (SELECT count(*) FROM priorities WHERE priority IS NULL AND lastChangeAt IS NOT NULL)
          AS priorityUnknown,
        (SELECT count(*) FROM priorities
          WHERE priority <= ${leastUrgent} AND claimed = 0 AND status_hidden) AS statusWithheld`)
    .get(shouldMoveBindings(work, checkpoint, null));
  const earliest = row?.earliest ?? null;
  if (earliest !== null && checkpoint < earliest)
    return { priorityUnknown: 0, statusWithheld: 0, beforeFirstEvent: earliest };
  return {
    priorityUnknown: row?.priorityUnknown ?? 0,
    statusWithheld: row?.statusWithheld ?? 0,
    beforeFirstEvent: null,
  };
}

/**
 * The should-move claim for a page, from the base sources and the page's own inputs. The same
 * inputs on the first page and a later page give them one claim, so a later page neither drops the
 * first page's gap nor states one the first page did not.
 */
export function shouldMoveClaim(
  sources: OverviewSources,
  context: ClaimContext,
  { priorityUnknown, statusWithheld, beforeFirstEvent }: ShouldMoveClaimInputs
): Claims["shouldMove"] {
  return claimsFor(
    {
      ...sources,
      ...(priorityUnknown ? { priorityUnknown } : {}),
      ...(statusWithheld ? { statusWithheld } : {}),
      ...(beforeFirstEvent !== null ? { shouldMoveBeforeFirst: beforeFirstEvent } : {}),
    },
    context
  ).shouldMove;
}

/**
 * The first page of the issues that should move and do not, with the counts the card states: the
 * size of the list, the wider set of unclaimed critical and high work it selects from, the issues
 * whose priority is not known, and those it leaves out because their status is withheld. A figure
 * whose claim is unknown is null, with no rows.
 */
export function readShouldMove(
  work: WorkRead,
  checkpoint: number,
  claim: Claims["shouldMove"]
): ShouldMoveRead {
  const empty = {
    count: null,
    unclaimed: null,
    priorityUnknown: null,
    statusWithheld: null,
    basis: null,
    note: null,
    rows: [],
    last: null,
    beforeFirstEvent: null,
  };
  if (claim.state === "unknown") return empty;
  const { priorityUnknown, statusWithheld, beforeFirstEvent } = shouldMoveClaimInputs(
    work,
    checkpoint
  );
  if (beforeFirstEvent !== null) return { ...empty, beforeFirstEvent };
  const counts = work.db
    .query<
      { count: number; unclaimed: number; differing: number },
      [Bindings]
    >(`${issuesAtCut(work.read, true)}, ${shouldMoveCte(work.db)}
    SELECT (SELECT count(*) FROM card) AS count,
      (SELECT count(*) FROM unclaimed) AS unclaimed,
      (SELECT count(*) FROM card WHERE own IS NOT NULL AND resolved IS NOT NULL AND own <> resolved)
        AS differing`)
    .get(shouldMoveBindings(work, checkpoint, null));
  if (counts === null) throw new Error("The should-move counts returned no row.");
  const { differing, ...totals } = counts;
  return {
    ...totals,
    priorityUnknown,
    statusWithheld,
    basis: `The count is of issues with no change since ${iso(checkpoint)}.`,
    note: priorityNote(differing),
    beforeFirstEvent: null,
    ...shouldMoveList(work, checkpoint, null),
  };
}

/**
 * A later page of the should-move list, with the same claim inputs the first page read, so the
 * route carries the first page's claim. A cursor whose place no longer names a row is refused:
 * the list changed, and the page would drop or repeat rows.
 */
export function readShouldMovePage(
  work: WorkRead,
  checkpoint: number,
  after: ShouldMovePosition,
  claim: Claims["shouldMove"]
): ShouldMovePage & ShouldMoveClaimInputs {
  if (claim.state === "unknown")
    return { rows: [], last: null, priorityUnknown: 0, statusWithheld: 0, beforeFirstEvent: null };
  const inputs = shouldMoveClaimInputs(work, checkpoint);
  const held = work.db
    .query<{ held: number }, [Bindings]>(`${issuesAtCut(work.read, true)}, ${shouldMoveCte(work.db)}
    SELECT count(*) AS held FROM card
    WHERE priority = $afterPriority AND lastChangeAt = $afterChangeAt AND key = $afterKey`)
    .get(shouldMoveBindings(work, checkpoint, after))?.held;
  if (!held)
    throw new HttpError(
      400,
      "invalid_cursor",
      "Use the cursor from the previous page of this should-move list."
    );
  return { ...shouldMoveList(work, checkpoint, after), ...inputs };
}
