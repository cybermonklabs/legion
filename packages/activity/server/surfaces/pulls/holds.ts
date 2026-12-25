import type { Database } from "bun:sqlite";
import { z } from "zod";
import { type Coverage, pageSize } from "../../../shared/contract";
import { HttpError } from "../../http";
import {
  type Bindings,
  iso,
  type SelectionRead,
  scopeFilter,
  staleGeneration,
} from "../../selection";
import { pullRepoSchema } from "./contract";
import { pulledCut, pullsCoverage } from "./read";
import { holdsSql, snapshotOrder } from "./schema";

export type PullHold = {
  kind: "check" | "review" | "queue";
  /** check: the workflow or job name; review: the reviewer's login; queue: the action's reason. */
  label: string;
  /** check: `failure` or `timed_out`; review: `changes_requested`; queue: the action. */
  outcome: string;
  /** The native time, or null when the source has none. */
  at: string | null;
  /** The store's receipt time. */
  receivedAt: string;
  url: string;
};
export type OpenPull = {
  repo: string;
  number: number;
  title: string | null;
  draft: boolean;
  /** The credited issues in the selection's scope, from the current credit census. */
  issueKeys: string[];
  updatedAt: string | null;
  url: string;
  hold: PullHold | null;
};
export type MergedPull = {
  repo: string;
  number: number;
  title: string | null;
  issueKeys: string[];
  mergedAt: string;
  url: string;
};
export type PullHolds = {
  open: { rows: OpenPull[]; next: string | null; total: number; held: number };
  merged: { rows: MergedPull[]; next: string | null; total: number };
  /** The Pulls coverage rows that the `/api/pulls` receipt adds. */
  coverage: Coverage[];
};

type Options = {
  observedAt: number;
  since?: number;
  openAfter?: string;
  mergedAfter?: string;
  limit?: number;
};

type List = "open" | "merged";

/** A row of one list's page, or the counts row when the page is empty. */
type Row = {
  list: "open" | "merged" | null;
  repo: string;
  number: number;
  issues: string;
  title: string | null;
  state: string;
  updated: number | null;
  kind: PullHold["kind"] | null;
  label: string;
  outcome: string;
  at: number | null;
  received: number;
  url: string;
  held: 0 | 1;
  sortTime: number | null;
  mergedAt: number;
  openTotal: number;
  openHeld: number;
  mergedTotal: number;
};

const openPosition = z.tuple([
  z.union([z.literal(0), z.literal(1)]),
  z.int().nullable(),
  pullRepoSchema,
  z.int().positive(),
]);
const mergedPosition = z.tuple([z.int(), pullRepoSchema, z.int().positive()]);

const pullUrl = (repo: string, number: number) => `https://github.com/${repo}/pull/${number}`;

function invalidParameter(name: string) {
  return new HttpError(400, "invalid_parameter", `Supply one valid ${name} value.`);
}

const holdColumns = "kind, label, outcome, at, received, url";

/**
 * CTE `pulls_at`: each selected pull request's state, title, update time, head SHA and merge time
 * at the cutoff, with its prepared hold and the last time a record of it changed.
 */
function pullsAt(historical: boolean) {
  const prepared = `p.changed_at, p.hold_kind AS kind, p.hold_label AS label,
    p.hold_outcome AS outcome, p.hold_at AS at, p.hold_received AS received, p.hold_url AS url`;
  if (!historical)
    return `pulls_at AS MATERIALIZED (
      SELECT s.repo, s.number, p.title, p.state, p.updated, p.merged_at AS mergedAt,
        ${prepared}
      FROM selected s JOIN pulls_pull p ON p.repo = s.repo AND p.number = s.number
    )`;
  // The census has no receipt time, so an earlier cutoff reads only GitHub pull states.
  const later = "p.status_seen > $observed";
  return `pulls_at AS MATERIALIZED (
    SELECT s.repo, s.number,
      CASE WHEN ${later} THEN h.title ELSE p.title END AS title,
      CASE WHEN ${later} THEN coalesce(h.state, 'unknown') ELSE p.github_state END AS state,
      CASE WHEN ${later} THEN h.updated ELSE p.github_updated END AS updated,
      CASE WHEN ${later} THEN h.head_sha ELSE p.github_head END AS head,
      CASE WHEN NOT ${later} THEN p.github_merged_at WHEN h.state = 'merged' THEN (
        SELECT min(coalesce(m.updated, m.received)) FROM pulls_snapshot m
        WHERE m.repo = s.repo AND m.number = s.number AND m.state = 'merged'
          AND m.received <= $observed) END AS mergedAt,
      ${prepared}
    FROM selected s JOIN pulls_pull p ON p.repo = s.repo AND p.number = s.number
    LEFT JOIN pulls_snapshot h ON h.rowid = CASE WHEN ${later} THEN (SELECT ps.rowid
      FROM pulls_snapshot ps WHERE ps.repo = s.repo AND ps.number = s.number
        AND ps.received <= $observed
      ORDER BY ${snapshotOrder} LIMIT 1) END
  )`;
}

/**
 * CTE `open_rows`: the pull requests open or draft at the cutoff, with their hold and sort keys.
 * At an earlier cutoff, a pull request with no record received or superseded after it holds what
 * it holds at the generation cutoff, and only the others read their records.
 */
function openRows(historical: boolean) {
  const open = "state IN ('open', 'draft')";
  const columns = `repo, number, title, state, updated, ${holdColumns}`;
  const pulls = historical
    ? `targets AS MATERIALIZED (
        SELECT repo, number, head FROM pulls_at WHERE ${open} AND changed_at > $observed
      ), ${holdsSql("targets")}, open_pulls AS (
        SELECT ${columns} FROM pulls_at WHERE ${open} AND changed_at <= $observed
        UNION ALL
        SELECT a.repo, a.number, a.title, a.state, a.updated,
          h.kind, h.label, h.outcome, h.at, h.received, h.url
        FROM pulls_at a LEFT JOIN holds h ON h.repo = a.repo AND h.number = a.number
        WHERE a.${open} AND a.changed_at > $observed
      )`
    : `open_pulls AS (SELECT ${columns} FROM pulls_at WHERE ${open})`;
  return `${pulls}, open_rows AS MATERIALIZED (
    SELECT *, kind IS NOT NULL AS held,
      CASE WHEN kind IS NOT NULL THEN coalesce(at, received) ELSE updated END AS sortTime
    FROM open_pulls
  )`;
}

function holdsQuery(read: SelectionRead, historical: boolean, after: Record<List, boolean>) {
  const openOrder = "held DESC, sortTime DESC NULLS LAST, repo, number";
  const mergedOrder = "mergedAt, repo, number";
  const openContinues = after.open
    ? `held < $afterHeld OR (held = $afterHeld AND ((sortTime IS NULL AND $afterTime IS NOT NULL)
        OR sortTime < $afterTime
        OR (sortTime IS $afterTime AND (repo, number) > ($afterRepo, $afterNumber))))`
    : "1";
  const mergedContinues = after.merged
    ? `mergedAt > $afterMergedAt
        OR (mergedAt = $afterMergedAt AND (repo, number) > ($afterMergedRepo, $afterMergedNumber))`
    : "1";
  const { sql: scoped } = scopeFilter(read.receipt.scope, {
    issue: "issue_key",
    project: "project",
  });
  const issues = (alias: string) => `(SELECT json_group_array(issue_key ORDER BY issue_key)
    FROM pulls_credit c WHERE c.repo = ${alias}.repo AND c.number = ${alias}.number AND ${scoped})`;
  return `WITH ${selected(read)}, ${pullsAt(historical)}, ${openRows(historical)},
    merged_rows AS MATERIALIZED (
      SELECT repo, number, title, mergedAt FROM pulls_at
      WHERE state = 'merged' AND mergedAt >= $since AND mergedAt < $to
    ), pages AS (
      SELECT 'open' AS list, row_number() OVER (ORDER BY ${openOrder}) AS place, o.repo, o.number,
        ${issues("o")} AS issues, title, state, updated, ${holdColumns}, held, sortTime,
        NULL AS mergedAt
      FROM (SELECT * FROM open_rows WHERE ${openContinues} ORDER BY ${openOrder} LIMIT $openLimit) o
      UNION ALL
      SELECT 'merged', row_number() OVER (ORDER BY ${mergedOrder}), m.repo, m.number,
        ${issues("m")}, title, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, mergedAt
      FROM (SELECT * FROM merged_rows WHERE ${mergedContinues} ORDER BY ${mergedOrder}
        LIMIT $mergedLimit) m
    ), metadata AS (
      SELECT (SELECT count(*) FROM open_rows) AS openTotal,
        (SELECT count(kind) FROM open_rows) AS openHeld,
        (SELECT count(*) FROM merged_rows) AS mergedTotal
    )
    SELECT pages.*, metadata.* FROM metadata LEFT JOIN pages ON 1 ORDER BY pages.list, pages.place`;
}

/** Credited pull requests in the selection's scope. */
function selected({ receipt: { scope } }: SelectionRead) {
  const { sql } = scopeFilter(scope, { issue: "issue_key", project: "project" });
  return `selected AS MATERIALIZED (SELECT DISTINCT repo, number FROM pulls_credit WHERE ${sql})`;
}

function continuation<T>(
  token: string,
  position: z.ZodType<T>,
  generation: string,
  selection: string
): T {
  const invalid = new HttpError(
    400,
    "invalid_cursor",
    "Use the continuation from the previous page of the same list and selection."
  );
  let parsed: z.ZodSafeParseResult<[string, string, T]> | undefined;
  try {
    if (/^[A-Za-z0-9_-]+$/.test(token))
      parsed = z
        .tuple([z.string().min(1), z.string().min(1), position])
        .safeParse(JSON.parse(Buffer.from(token, "base64url").toString("utf8")));
  } catch {
    // Invalid JSON and invalid fields have the same remedy.
  }
  if (!parsed?.success) throw invalid;
  const [tokenGeneration, tokenSelection, after] = parsed.data;
  if (tokenGeneration !== generation) throw staleGeneration();
  if (tokenSelection !== selection) throw invalid;
  return after;
}

/**
 * The open credited pull requests in the selection at cutoff `observedAt`, each with the one
 * recorded thing that holds it, and those merged in `[since, window end)`; `since` defaults to the
 * window start. Call inside the caller's `withSelection` transaction. At the generation cutoff it
 * reads the prepared hold of each pull request; at an earlier cutoff it reads the versions
 * visible then for the pull requests open then.
 *
 * Each list has at most `limit` rows (50 at most, and by default), and an opaque continuation bound
 * to the generation, scope, window, cutoff, `since` and list. With `openAfter` the open list
 * continues and the merged list has no rows; with `mergedAfter`, the reverse. A continuation from
 * another generation throws 409 `stale_generation`; one from another selection or list throws
 * 400 `invalid_cursor`.
 */
export function readPullHolds(db: Database, read: SelectionRead, options: Options): PullHolds {
  const { observedAt, openAfter, mergedAfter } = options;
  if (!Number.isFinite(observedAt)) throw invalidParameter("observedAt");
  if (observedAt > read.observedAt)
    throw new HttpError(
      400,
      "invalid_observation",
      `The observation time must be at or before ${iso(read.observedAt)}.`
    );
  const since = options.since ?? read.from;
  if (!Number.isFinite(since)) throw invalidParameter("since");
  const limit = options.limit ?? pageSize;
  if (!Number.isInteger(limit) || limit < 1) throw invalidParameter("limit");
  const size = Math.min(limit, pageSize);
  const cut = pulledCut(db, read);
  const { generation, scope } = read.receipt;
  if (openAfter !== undefined && mergedAfter !== undefined)
    throw new HttpError(400, "invalid_cursor", "Continue one list at a time.");
  const selection = (list: List) =>
    JSON.stringify(["pulls/holds", list, scope, read.from, read.to, observedAt, since]);
  const token = (list: List, position: unknown) =>
    Buffer.from(JSON.stringify([generation, selection(list), position])).toString("base64url");
  const openAfterPosition =
    openAfter === undefined
      ? null
      : continuation(openAfter, openPosition, generation, selection("open"));
  const mergedAfterPosition =
    mergedAfter === undefined
      ? null
      : continuation(mergedAfter, mergedPosition, generation, selection("merged"));
  const historical = observedAt < read.observedAt;
  const after = { open: openAfterPosition !== null, merged: mergedAfterPosition !== null };
  const rows = db.query<Row, Bindings>(holdsQuery(read, historical, after)).all({
    ...read.bindings,
    observed: observedAt,
    since,
    openLimit: mergedAfter === undefined ? size + 1 : 0,
    mergedLimit: openAfter === undefined ? size + 1 : 0,
    ...(openAfterPosition
      ? {
          afterHeld: openAfterPosition[0],
          afterTime: openAfterPosition[1],
          afterRepo: openAfterPosition[2],
          afterNumber: openAfterPosition[3],
        }
      : {}),
    ...(mergedAfterPosition
      ? {
          afterMergedAt: mergedAfterPosition[0],
          afterMergedRepo: mergedAfterPosition[1],
          afterMergedNumber: mergedAfterPosition[2],
        }
      : {}),
  });
  const [stats] = rows;
  if (!stats) throw new Error("The pull request holds query returned no census row.");
  const openPage = rows.filter((row) => row.list === "open");
  const mergedPage = rows.filter((row) => row.list === "merged");
  const lastOpen = openPage[size - 1];
  const lastMerged = mergedPage[size - 1];
  const open = {
    rows: openPage.slice(0, size).map(
      (row): OpenPull => ({
        repo: row.repo,
        number: row.number,
        title: row.title,
        draft: row.state === "draft",
        issueKeys: JSON.parse(row.issues) as string[],
        updatedAt: row.updated === null ? null : iso(row.updated),
        url: pullUrl(row.repo, row.number),
        hold:
          row.kind === null
            ? null
            : {
                kind: row.kind,
                label: row.label,
                outcome: row.outcome,
                at: row.at === null ? null : iso(row.at),
                receivedAt: iso(row.received),
                url: row.url,
              },
      })
    ),
    next:
      openPage.length > size && lastOpen
        ? token("open", [lastOpen.held, lastOpen.sortTime, lastOpen.repo, lastOpen.number])
        : null,
    total: stats.openTotal,
    held: stats.openHeld,
  };
  const merged = {
    rows: mergedPage.slice(0, size).map(
      (row): MergedPull => ({
        repo: row.repo,
        number: row.number,
        title: row.title,
        issueKeys: JSON.parse(row.issues) as string[],
        mergedAt: iso(row.mergedAt),
        url: pullUrl(row.repo, row.number),
      })
    ),
    next:
      mergedPage.length > size && lastMerged
        ? token("merged", [lastMerged.mergedAt, lastMerged.repo, lastMerged.number])
        : null,
    total: stats.mergedTotal,
  };
  return { open, merged, coverage: pullsCoverage(db, read, observedAt, cut) };
}
