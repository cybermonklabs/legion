import type { Database } from "bun:sqlite";
import { pageSize, type Withheld, withheldReason } from "../../../../shared/contract";
import { HttpError } from "../../../http";
import { withdrawnIssues } from "../../../model/issue-timeline";
import { type Bindings, iso, type SelectionRead } from "../../../selection";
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
const lookupBlocker = `LEFT JOIN overview_work_snapshot b ON b.rowid = ${snapshotAt("e.blocker")}`;
const withinPage = "SELECT value FROM json_each($pageKeys)";

/** The first open prerequisite of a waiting issue, and its other open prerequisites. */
export type OpenPrerequisite = {
  issueKey: string;
  blocker: string;
  /** The issue's other open prerequisites, by key, after `blocker`. */
  others: string[];
  linkedAt: number;
  linkObservedAt: number;
};

/**
 * The first open prerequisite, by blocker key, of each named issue that is open in its own
 * snapshot at the cut, and its other open prerequisites. A prerequisite is a link in that snapshot
 * whose blocker is open in the blocker's own snapshot at the cut. `linkedAt` and `linkObservedAt`
 * are the event time and the receipt time of the first snapshot at or before the cut that holds
 * the first prerequisite's link since the issue last held no such link, so a later edit of the
 * issue does not move them.
 */
export function openPrerequisites(
  db: Database,
  keys: readonly string[],
  to: number,
  observedAt: number
): Map<string, OpenPrerequisite> {
  if (keys.length === 0) return new Map();
  const rows = db
    .query<
      Omit<OpenPrerequisite, "others"> & { others: string },
      [Bindings]
    >(`WITH waiting AS MATERIALIZED (
      SELECT i.* FROM json_each($keys) k
      JOIN overview_work_snapshot i ON i.rowid = ${snapshotAt("k.value")}
      WHERE i.state = 'open'
    ), open_edges AS MATERIALIZED (
      SELECT i.issue_key, e.blocker,
        row_number() OVER (PARTITION BY i.issue_key ORDER BY e.blocker) AS n
      FROM waiting i ${links} ${lookupBlocker}
      WHERE b.state = 'open'
    )
    SELECT o.issue_key AS issueKey, o.blocker,
      (SELECT json_group_array(x.blocker) FROM open_edges x
        WHERE x.issue_key = o.issue_key AND x.n > 1) AS others,
      l.at AS linkedAt, l.observed_at AS linkObservedAt
    FROM open_edges o JOIN overview_work_snapshot l ON l.rowid = ${linkStart("o.issue_key", "o.blocker")}
    WHERE o.n = 1`)
    .all({ keys: JSON.stringify(keys), to, observedAt });
  return new Map(
    rows.map((row) => [
      row.issueKey,
      { ...row, others: (JSON.parse(row.others) as string[]).sort() },
    ])
  );
}

/**
 * The study reads only Dispatch's own records: a forecast may use only records that arrived before
 * it, and a life row (source `life`) has no receipt time of its own.
 */
function studySql(filter: string) {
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

/** How many rows a hold withholds, or null when it withholds none. */
function withheldCount(count: number): Withheld | null {
  return count > 0 ? { count, reason: withheldReason } : null;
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
const listedCte = `blocked AS (
    SELECT DISTINCT i.issue_key FROM work i ${links} ${lookupBlocker}
    WHERE i.state = 'open' AND b.state = 'open'
  ), listed AS (
    SELECT issue_key AS key, title, status, owner, state,
      CASE ${workGroups.map((group, rank) => `WHEN ${groupRule[group]} THEN ${rank}`).join(" ")}
        END AS rank
    FROM work WHERE state = 'open' OR (state = 'unknown' AND at IS NOT NULL)
  )`;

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
  const bindings: Bindings = { ...read.bindings, observedAt };
  if (
    after !== null &&
    !db
      .query<{ held: number }, [Bindings]>(`${scope}, ${listedCte}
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
    ${listedCte}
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
    SELECT i.issue_key AS issueKey, e.blocker AS key, b.title, b.status,
      iif(l.source = 'life', 'issue-life', CAST(l.event_id AS TEXT)) AS eventId,
      l.at AS recordedAt, EXISTS (SELECT 1 FROM scoped WHERE issue_key = e.blocker) AS inScope,
      CASE WHEN b.state = 'open' THEN 'open' WHEN b.state = 'done' THEN 'cleared' ELSE 'unknown' END AS state
    FROM work i ${links} ${lookupBlocker}
    JOIN overview_work_snapshot l ON l.rowid = ${linkStart("i.issue_key", "e.blocker")}
    WHERE i.issue_key IN (${withinPage})
    ORDER BY i.issue_key, b.state IS 'done', e.blocker`)
    .all(pageBindings);
  // A prerequisite can be an issue of another project, so a hold may withdraw it: it is counted
  // and left out, never named.
  const withdrawn = withdrawnIssues(db, [...new Set(witnessed.map(({ key }) => key))]);
  const withheld = new Map<string, number>();
  for (const { issueKey, inScope, recordedAt, ...row } of witnessed) {
    if (withdrawn.has(row.key)) {
      withheld.set(issueKey, (withheld.get(issueKey) ?? 0) + 1);
      continue;
    }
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
      withheldPrerequisites: withheldCount(withheld.get(row.key) ?? 0),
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
      prerequisiteChainWithheld: null,
      history: null,
      forecast: null,
    };
  const { to, from } = read;
  const scope = issuesAtCut(read, true);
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
  const { forecast, ranges } =
    claims.forecast.state === "unknown"
      ? { forecast: null, ranges: new Map<string, ForecastInterval>() }
      : selectionForecast(db, read, observedAt, JSON.parse(openKeys));
  const issues = readIssuePage(work, null, () => ranges, true);
  const href = (key: string) => dispatchHref(dispatchOrigin, key);

  const chain: Issue[] = [];
  let chainWithheld = false;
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
      // The chain stops before an issue that a hold withdraws, and says that it does.
      if (withdrawnIssues(db, [row.key]).size > 0) {
        chainWithheld = true;
        break;
      }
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
        count(*) FILTER (WHERE h.state = 'done') AS done,
        count(*) FILTER (WHERE h.state = 'unknown' OR (h.rowid IS NULL AND u.issue_key IS NOT NULL)) AS unknown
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
    prerequisiteChain: chain.length > 1 || chainWithheld ? chain : [],
    prerequisiteChainWithheld: withheldCount(chainWithheld ? 1 : 0),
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
  "count" | "unclaimed" | "priorityUnknown" | "basis" | "note"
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
 * closed, and on which nobody holds a claim. `card` keeps those of them that no unfinished
 * prerequisite waits on and that have no record after the checkpoint. A prerequisite counts as
 * unfinished unless its own snapshot at the cut is done, so one whose state is not known waits.
 */
const shouldMoveCte = `unfinished AS (
    SELECT DISTINCT i.issue_key FROM work i ${links} ${lookupBlocker}
    WHERE b.state IS NOT 'done'
  ), priorities AS (
    SELECT w.issue_key AS key, w.title, w.state, w.at AS lastChangeAt, s.priority AS own,
      s.resolved_priority AS resolved, coalesce(s.resolved_priority, s.priority) AS priority,
      s.claimed
    FROM work w LEFT JOIN overview_work_snapshot s
      ON (s.issue_key, s.at, s.event_id, s.observed_at)
        = (w.issue_key, w.at, w.event_id, w.observed_at)
  ), unclaimed AS (
    SELECT * FROM priorities
    WHERE priority <= ${leastUrgent} AND state NOT IN ('done', 'closedOther') AND claimed = 0
  ), card AS (
    SELECT * FROM unclaimed
    WHERE lastChangeAt <= $checkpoint AND key NOT IN (SELECT issue_key FROM unfinished)
  )`;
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
    .query<ShouldMoveQueryRow, [Bindings]>(`${issuesAtCut(read, true)}, ${shouldMoveCte}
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
 * checkpoint: the issues with a record but no priority, and the oldest Dispatch issue event when
 * the checkpoint reaches back before it. Both the first page and a later page read them, so each
 * page carries the same claim.
 */
export type ShouldMoveClaimInputs = { priorityUnknown: number; beforeFirstEvent: number | null };

export function shouldMoveClaimInputs(work: WorkRead, checkpoint: number): ShouldMoveClaimInputs {
  // The oldest Dispatch issue event the read holds for the scope. The card's rows are issues with
  // a priority, which only Dispatch records carry, so the boundary reads Dispatch's own
  // `issued_at`; a life snapshot carries no priority and never reaches the card. `priorityUnknown`
  // counts the issues with a record at the cut that carries no priority.
  const row = work.db
    .query<{ earliest: number | null; priorityUnknown: number }, [Bindings]>(
      `${issuesAtCut(work.read, true)}, ${shouldMoveCte}
      SELECT (SELECT min(s.at) FROM overview_work_snapshot s JOIN scoped c USING (issue_key)
        WHERE s.source = 'dispatch' AND s.at <= $to AND s.observed_at <= $observedAt) AS earliest,
        (SELECT count(*) FROM priorities WHERE priority IS NULL AND lastChangeAt IS NOT NULL)
          AS priorityUnknown`
    )
    .get(shouldMoveBindings(work, checkpoint, null));
  const earliest = row?.earliest ?? null;
  if (earliest !== null && checkpoint < earliest)
    return { priorityUnknown: 0, beforeFirstEvent: earliest };
  return { priorityUnknown: row?.priorityUnknown ?? 0, beforeFirstEvent: null };
}

/**
 * The should-move claim for a page, from the base sources and the page's own inputs. The same
 * inputs on the first page and a later page give them one claim, so a later page neither drops the
 * first page's gap nor states one the first page did not.
 */
export function shouldMoveClaim(
  sources: OverviewSources,
  context: ClaimContext,
  { priorityUnknown, beforeFirstEvent }: ShouldMoveClaimInputs
): Claims["shouldMove"] {
  return claimsFor(
    {
      ...sources,
      ...(priorityUnknown ? { priorityUnknown } : {}),
      ...(beforeFirstEvent !== null ? { shouldMoveBeforeFirst: beforeFirstEvent } : {}),
    },
    context
  ).shouldMove;
}

/**
 * The first page of the issues that should move and do not, with the counts the card states: the
 * size of the list, the wider set of unclaimed critical and high work it selects from, and the
 * issues whose priority is not known. A figure whose claim is unknown is null, with no rows.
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
    basis: null,
    note: null,
    rows: [],
    last: null,
    beforeFirstEvent: null,
  };
  if (claim.state === "unknown") return empty;
  const { priorityUnknown, beforeFirstEvent } = shouldMoveClaimInputs(work, checkpoint);
  if (beforeFirstEvent !== null) return { ...empty, beforeFirstEvent };
  const counts = work.db
    .query<
      { count: number; unclaimed: number; differing: number },
      [Bindings]
    >(`${issuesAtCut(work.read, true)}, ${shouldMoveCte}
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
    return { rows: [], last: null, priorityUnknown: 0, beforeFirstEvent: null };
  const inputs = shouldMoveClaimInputs(work, checkpoint);
  const held = work.db
    .query<{ held: number }, [Bindings]>(`${issuesAtCut(work.read, true)}, ${shouldMoveCte}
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
