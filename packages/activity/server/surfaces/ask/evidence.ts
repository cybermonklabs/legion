import type { Database } from "bun:sqlite";
import { z } from "zod";
import type { AskResult } from "../../../shared/ask";
import { issueKeySchema, type Receipt, selectionParams } from "../../../shared/contract";
import { HttpError } from "../../http";
import { belongingPeriods, StaleSessionSpansError } from "../../model/session-spans";
import { iso, type SelectionRead } from "../../selection";
import type { Params, StoreReader } from "../../sources/store";
import type { Sources } from "../../sources/types";
import type { ExploreRows, ExploreTable, ReadResult, ReadStatement, Value } from "./read";

/** The belonging periods of the links of the issues in the CTE `issues` that overlap the window,
 * one row per period, as `from_at` and `to_at`. The span stored with a link is a copy that the
 * store does not update while a session runs, so Ask, like the Timeline, never reads it. A
 * claim-only link belongs only inside its claim periods, so it can have several periods. The SQL
 * reads `generation`; it throws `StaleSessionSpansError` when the generation's spans are stale. */
export function periodsInWindow(db: Database, generation: string, issues: string) {
  return `(SELECT * FROM (${belongingPeriods(
    db,
    generation,
    `SELECT m.* FROM memberships m JOIN ${issues} USING (issue_key)`,
    "issue"
  )}) WHERE from_at < $to AND to_at > $from)`;
}

/** The same links, one row per link: `from_at` and `to_at` are the start of its first belonging
 * period in the window and the end of its last one. */
export function linksInWindow(db: Database, generation: string, issues: string) {
  return `(SELECT issue_key, host, session_id, title, role, started_at, ended_at, evidence,
    min(from_at) AS from_at, max(to_at) AS to_at
  FROM ${periodsInWindow(db, generation, issues)} GROUP BY issue_key, host, session_id)`;
}

/** Ask's answer when the generation's session spans are stale: its links are unknown, not none. */
export function linksUnknown(): HttpError {
  return new HttpError(
    503,
    "source_unavailable",
    "Session links need the next refresh before Ask can read them. The result is unknown."
  );
}

/** Runs `read`, and answers stale session spans with `linksUnknown`. Without it, `withSelection`
 * answers them as the Timeline does. */
export function readingLinks<T>(read: () => T): T {
  try {
    return read();
  } catch (cause) {
    if (cause instanceof StaleSessionSpansError) throw linksUnknown();
    throw cause;
  }
}

export type Query = AskResult["queries"][number];
export type Link = AskResult["links"][number];
export type Coverage = Receipt["coverage"][number];
/** One source's part of an answer. A part without a query read nothing, for example a failed read. */
export type Evidence = { query?: Query; text: string; links?: Link[]; coverage?: Coverage[] };
export type StoreTrace = { sql: string; params: Params; queryId: string };
export type StoreContext = {
  read: SelectionRead;
  store: StoreReader;
  sources: Sources;
  traces: StoreTrace[];
  signal: AbortSignal;
};

export const shown = 20;
const isoTime = (column: string) =>
  `strftime('%Y-%m-%dT%H:%M:%fZ', ${column} / 1000.0, 'unixepoch')`;

function plural(count: number, one: string, many: string) {
  return `${count} ${count === 1 ? one : many}`;
}

// Every read of one answer binds the same selected issues: the scope, narrowed to the named issues and their descendants.
export function selected(read: SelectionRead, focus: readonly string[]) {
  const params: Record<string, Value> = { ...read.bindings };
  if (!focus.length)
    return { cte: `WITH ${read.scoped}, selected AS (SELECT issue_key FROM scoped)`, params };
  params.focus = JSON.stringify(focus);
  return {
    cte: `WITH ${read.scoped}, focus(issue_key) AS (SELECT value FROM json_each($focus)),
selected AS (
  SELECT issue_key FROM scoped WHERE issue_key IN (SELECT issue_key FROM focus)
    OR issue_key IN (SELECT a.issue_key FROM issue_ancestors a JOIN focus f ON a.ancestor = f.issue_key)
)`,
    params,
  };
}

export type Statements = Record<
  "count" | "keys" | "issues" | "sessions" | "dispatch",
  ReadStatement
>;

export function statements(
  db: Database,
  read: SelectionRead,
  focus: readonly string[],
  sessions: readonly string[] = [],
  sessionHost: string | null = null
): Statements {
  const { cte, params: bound } = selected(read, focus);
  const params = { ...bound, sessions: JSON.stringify(sessions), sessionHost };
  const statement = (name: string, sql: string, limit: number): ReadStatement => ({
    name,
    sql: `${cte}\n${sql}`,
    params,
    limit,
  });
  let sessionStatement: ReadStatement | undefined;
  return {
    count: statement("count", "SELECT count(*) AS count FROM selected", 1),
    keys: statement(
      "keys",
      "SELECT issue_key AS issueKey FROM selected ORDER BY issue_key",
      100_000
    ),
    issues: statement(
      "issues",
      `SELECT i.issue_key AS issueKey, i.title, i.status, count(*) OVER () AS total
FROM issues i JOIN selected USING (issue_key)
ORDER BY i.issue_key`,
      shown
    ),
    // Built at the first read of it, which throws while the generation's session spans are stale,
    // so a question that reads no session still runs.
    get sessions() {
      sessionStatement ??= statement(
        "sessions",
        `SELECT m.issue_key AS issueKey, m.host, m.session_id AS sessionId, m.title, m.role,
  m.from_at AS belongingFrom, m.to_at AS belongingTo, m.evidence, count(*) OVER () AS total
FROM ${linksInWindow(db, read.receipt.generation, "selected")} m
WHERE (json_array_length($sessions) = 0 OR lower(m.session_id) IN (SELECT value FROM json_each($sessions)))
  AND ($sessionHost IS NULL OR m.host = $sessionHost)
ORDER BY EXISTS (
  SELECT 1 FROM activity a WHERE a.host = m.host AND a.session_id = m.session_id
    AND a.at >= $from AND a.at < $to
) DESC, m.from_at DESC, m.issue_key, m.host, m.session_id`,
        shown
      );
      return sessionStatement;
    },
    dispatch: statement(
      "dispatch",
      `SELECT k.issue_key AS issueKey, k.id, k.at, k.kind, k.label, k.href, count(*) OVER () AS total
FROM markers k JOIN selected USING (issue_key)
WHERE k.at >= $from AND k.at < $to AND k.id LIKE 'dispatch-%'
ORDER BY (instr(substr(k.href, 12), '/') > 0) DESC, k.at DESC, k.issue_key, k.id`,
      shown
    ),
  };
}

type Result = ReadResult["results"][string];

const countRow = z.object({ count: z.int().nonnegative() });
const keyRow = z.object({ issueKey: issueKeySchema });
const issueRow = z.object({
  issueKey: issueKeySchema,
  title: z.string().nullable(),
  status: z.string().nullable(),
  total: z.int().positive(),
});
const sessionRow = z.object({
  issueKey: issueKeySchema,
  host: z.string().min(1),
  sessionId: z.string().min(1),
  title: z.string().nullable(),
  role: z.string().nullable(),
  belongingFrom: z.int(),
  belongingTo: z.int(),
  evidence: z.string(),
  total: z.int().positive(),
});
const markerRow = z.object({
  issueKey: issueKeySchema,
  id: z.string(),
  at: z.int(),
  kind: z.string(),
  label: z.string(),
  href: z.string().nullable(),
  total: z.int().positive(),
});
export type SessionRow = z.infer<typeof sessionRow>;

function query(source: string, statement: ReadStatement, result: Result, rows: object[]): Query {
  return {
    source,
    sql: statement.sql,
    params: statement.params,
    rows: rows as Record<string, unknown>[],
    truncated: result.truncated,
  };
}

export function countOf(result: Result | undefined): number {
  const row = countRow.parse(result?.rows[0]);
  return row.count;
}

export function keysOf(result: Result | undefined): string[] {
  if (!result || result.truncated) throw new Error("The selected issue keys were truncated.");
  return result.rows.map((row) => keyRow.parse(row).issueKey);
}

export function countEvidence(
  statement: ReadStatement,
  result: Result,
  focus: readonly string[]
): Evidence {
  const count = countOf(result);
  return {
    query: query("Selected issues in the Activity snapshot", statement, result, result.rows),
    text: focus.length
      ? `${plural(count, "issue", "issues")} in the selection: ${focus.join(", ")} and ${focus.length === 1 ? "its" : "their"} descendants. This counts the selection, not issues created during the window.`
      : `${plural(count, "distinct issue", "distinct issues")} in the resolved selection. This counts the selection, not issues created during the window.`,
  };
}

export function issuesEvidence(statement: ReadStatement, result: Result): Evidence {
  const rows = result.rows.map((row) => issueRow.parse(row));
  const first = rows[0];
  return {
    query: query("Activity snapshot: issues", statement, result, rows),
    text: first
      ? `${plural(first.total, "matching issue record", "matching issue records")} in the snapshot.\n${rows
          .slice(0, 5)
          .map(
            ({ issueKey, title, status }) =>
              `${issueKey}${title ? `: ${title}` : ""} (${status ?? "status unknown"})`
          )
          .join("\n")}${rows.length > 5 ? "\nSee the query rows for more issues." : ""}`
      : "The snapshot holds no issue records for this selection.",
  };
}

export function sessionRows(result: Result): SessionRow[] {
  return result.rows.map((row) => sessionRow.parse(row));
}

export function sessionsEvidence(statement: ReadStatement, result: Result): Evidence {
  const rows = sessionRows(result);
  const count = rows[0]?.total ?? 0;
  return {
    query: query(
      "Activity snapshot: issue–session links",
      statement,
      result,
      rows.map(({ belongingFrom, belongingTo, ...row }) => ({
        ...row,
        belongingFrom: iso(belongingFrom),
        belongingTo: iso(belongingTo),
      }))
    ),
    text: count
      ? `${plural(count, "recorded issue–session link overlaps", "recorded issue–session links overlap")} the window. Examples: ${rows
          .slice(0, 3)
          .map((row) => `${row.issueKey}: ${row.title ?? row.sessionId}`)
          .join("; ")}. A link does not measure time spent on the issue.`
      : "No recorded issue–session links overlap the window. This does not rule out unrecorded links.",
  };
}

function dispatchLink(origin: string | undefined, issue: string, href: string | null) {
  if (!origin || !href) return;
  const ref = /^dispatch:\/\/([^/]+)\/(comment|ask|artifact)\/([A-Za-z0-9_-]+)$/.exec(href);
  if (!ref || ref[1] !== issue) return;
  const routes: Record<string, string> = {
    comment: "comments",
    ask: "asks",
    artifact: "artifacts",
  };
  return new URL(`/issues/${issue}/${routes[ref[2] ?? ""]}/${ref[3]}`, origin).href;
}

// Dispatch labels are comment excerpts in Markdown; answers and link labels show plain text.
function plain(markdown: string, max: number) {
  const text = markdown
    .replace(/!?\[([^\]]*)\]\([^)]*\)/g, "$1")
    .replace(/\*\*|__|`|~~/g, "")
    .replace(/^\s*(?:#{1,6}|>)\s+/gm, "")
    .replace(/\s+/g, " ")
    .trim();
  return text.length > max ? `${text.slice(0, max - 1)}…` : text;
}

export function dispatchEvidence(
  statement: ReadStatement,
  result: Result,
  origin: string | undefined
): Evidence {
  const rows = result.rows.map((row) => markerRow.parse(row));
  const links: Link[] = [];
  for (const row of rows) {
    const href = dispatchLink(origin, row.issueKey, row.href);
    if (href)
      links.push({ kind: "dispatch", href, label: plain(`${row.issueKey}: ${row.label}`, 120) });
  }
  const total = rows[0]?.total ?? 0;
  return {
    query: query(
      "Activity snapshot: Dispatch events",
      statement,
      result,
      rows.map((row) => ({ ...row, at: iso(row.at) }))
    ),
    links,
    text: total
      ? `${plural(total, "recorded Dispatch event", "recorded Dispatch events")} in the window${result.truncated ? `; the first ${rows.length} are shown` : ""}:\n${rows
          .slice(0, 3)
          .map(
            ({ at, issueKey, kind, label }) =>
              `${issueKey} at ${iso(at)} (${kind}): ${plain(label, 300)}`
          )
          .join(
            "\n"
          )}${origin ? "" : "\nThis server has no Dispatch address, so the events have no links."}`
      : "No Dispatch events matched in the snapshot. The source does not confirm complete coverage.",
  };
}

const pullsSource = "events.issue_pull_requests_public";
const fetchPulls = `/* activity.ask.pulls */
SELECT issue_key AS issueKey, repo, number, step.1 AS kind,
  toUnixTimestamp64Milli(assumeNotNull(step.2)) AS at
FROM ${pullsSource}
ARRAY JOIN [('opened', opened_at), ('merged', merged_at), ('closed', closed_at)] AS step
WHERE ({allIssues:UInt8} = 1 OR issue_key IN {issueKeys:Array(String)})
  AND step.2 >= fromUnixTimestamp64Milli({from:Int64}, 'UTC')
  AND step.2 < fromUnixTimestamp64Milli({to:Int64}, 'UTC')
  AND ({mergedOnly:UInt8} = 0 OR step.1 = 'merged')
  AND ({number:UInt64} = 0 OR number = {number:UInt64})
GROUP BY issue_key, repo, number, kind, at
ORDER BY at DESC, repo, number, issueKey, kind
LIMIT {limit:UInt32}`;

const pullRow = z.object({
  issueKey: issueKeySchema,
  repo: z
    .string()
    .regex(/^[\w.-]+\/[\w.-]+$/)
    .refine((value) => !value.split("/").some((part) => part === "." || part === "..")),
  number: z.union([
    z.int().positive(),
    z
      .string()
      .regex(/^[1-9]\d*$/)
      .transform(Number)
      .pipe(z.int().positive()),
  ]),
  kind: z.enum(["opened", "merged", "closed"]),
  at: z.union([
    z.int(),
    z
      .string()
      .regex(/^-?\d+$/)
      .transform(Number)
      .pipe(z.int()),
  ]),
});
export type PullRow = z.infer<typeof pullRow>;

export type PullFilter = {
  issueKeys: readonly string[] | "all";
  mergedOnly: boolean;
  number: number;
  limit: number;
};

export type PullRead = {
  rows: PullRow[];
  truncated: boolean;
  coverage: Coverage;
  query: (shownRows: readonly PullRow[], truncated: boolean) => Query;
};

export const pullTableName = "pull_request_events";

function traced(ctx: StoreContext, from: number) {
  const trace = ctx.traces[from];
  if (!trace) throw new Error("The store read left no trace.");
  return trace;
}

export async function readPulls(ctx: StoreContext, filter: PullFilter): Promise<PullRead> {
  const { read, store, signal, traces } = ctx;
  const params = {
    allIssues: filter.issueKeys === "all" ? 1 : 0,
    issueKeys: filter.issueKeys === "all" ? [] : filter.issueKeys,
    from: read.from,
    to: read.to,
    mergedOnly: filter.mergedOnly ? 1 : 0,
    number: filter.number,
    limit: filter.limit + 1,
  };
  const keys = filter.issueKeys === "all" ? null : new Set(filter.issueKeys);
  const rows: PullRow[] = [];
  const first = traces.length;
  try {
    for await (const row of store(fetchPulls, params, (raw) => pullRow.parse(raw), signal, 5)) {
      if (
        (keys && !keys.has(row.issueKey)) ||
        row.at < read.from ||
        row.at >= read.to ||
        (filter.mergedOnly && row.kind !== "merged") ||
        (filter.number !== 0 && row.number !== filter.number)
      )
        throw new Error("The pull request row is outside the query bounds.");
      rows.push(row);
    }
  } catch (cause) {
    signal.throwIfAborted();
    if (cause instanceof HttpError && cause.code === "deadline") throw cause;
    throw new HttpError(
      502,
      "source_unavailable",
      "The pull request read failed. The result is unknown."
    );
  }
  const readAt = new Date().toISOString();
  const trace = traced(ctx, first);
  const coverage: Coverage = {
    source: "pull requests (live read)",
    host: null,
    through: readAt,
    state: "unknown",
    detail: `Read from ${pullsSource} at ${readAt}. The source reports no completeness watermark.`,
  };
  return {
    rows: rows.slice(0, filter.limit),
    truncated: rows.length > filter.limit,
    coverage,
    query: (shownRows: readonly PullRow[], truncated: boolean): Query => ({
      source: pullsSource,
      sql: trace.sql,
      params: trace.params,
      rows: shownRows.map((row) => ({ ...row, at: iso(row.at) })),
      truncated,
      queryId: trace.queryId,
    }),
  };
}

export async function pullsEvidence(
  ctx: StoreContext,
  filter: Omit<PullFilter, "limit">
): Promise<Evidence> {
  const pulls = await readPulls(ctx, { ...filter, limit: shown });
  const links = new Map<string, Link>();
  for (const { repo, number } of pulls.rows) {
    const href = `https://github.com/${repo}/pull/${number}`;
    links.set(href, { kind: "pull", label: `${repo} #${number}`, href });
  }
  const subject = `${filter.mergedOnly ? "merged pull requests" : "pull request events"}${filter.number ? ` for #${filter.number}` : ""}`;
  return {
    query: pulls.query(pulls.rows, pulls.truncated),
    coverage: [pulls.coverage],
    links: [...links.values()],
    text: pulls.rows.length
      ? `${filter.mergedOnly ? "Merged pull requests" : "Pull requests with events in the window"}: ${[...links.values()].map(({ label }) => label).join(", ")}.${pulls.truncated ? " More rows match." : ""}`
      : `No ${subject} matched the selected issues and window in the store. The source does not confirm complete coverage.`,
  };
}

export async function transcriptEvidence(
  ctx: StoreContext,
  session: SessionRow | undefined,
  coverage: (host: string) => Coverage[]
): Promise<Evidence | undefined> {
  if (!session) return;
  const { read, sources, signal } = ctx;
  const { issueKey, host, sessionId, title } = session;
  const first = ctx.traces.length;
  const entries = await sources
    .transcript(host, sessionId, read.from, read.to, null, shown + 1, signal, read.observedAt)
    .catch((cause: unknown) => {
      signal.throwIfAborted();
      if (cause instanceof HttpError && cause.code === "deadline") throw cause;
      throw new HttpError(
        502,
        "source_unavailable",
        "The transcript read failed. The result is unknown."
      );
    });
  const trace = traced(ctx, first);
  const page = entries.slice(0, shown);
  const search = selectionParams({
    scope: { kind: "roots", roots: [issueKey] },
    window: read.receipt.window,
  });
  search.set("host", host);
  search.set("session", sessionId);
  const name = title ?? sessionId;
  return {
    query: {
      source: "transcripts.messages and transcripts.calls",
      sql: trace.sql,
      params: trace.params,
      rows: page.map((row) => ({ ...row, at: iso(row.at) })),
      truncated: entries.length > shown,
      queryId: trace.queryId,
    },
    coverage: coverage(host),
    text: page.length
      ? `Transcript for ${name} on ${host} (linked to ${issueKey}):\n${page
          .slice(0, 2)
          .map(({ at, kind, text }) => `${iso(at)} (${kind}): ${text.slice(0, 350)}`)
          .join("\n")}${entries.length > shown ? "\nMore entries match." : ""}`
      : `The transcript read for ${name} on ${host} returned no entries in the window.`,
    links: page.length
      ? [
          {
            kind: "transcript",
            label: `${issueKey} · ${name} · ${host}`,
            href: `/api/ask/transcript?${search}`,
          },
        ]
      : [],
  };
}

/** The evidence answer still reports its other sources when the transcript read fails; that
 * transcript is then unknown, not empty. */
export async function transcriptOrUnknown(
  ctx: StoreContext,
  session: SessionRow | undefined,
  coverage: (host: string) => Coverage[]
): Promise<Evidence | undefined> {
  try {
    return await transcriptEvidence(ctx, session, coverage);
  } catch (cause) {
    if (!(cause instanceof HttpError && cause.code === "source_unavailable") || !session)
      throw cause;
    return {
      coverage: [
        {
          source: "transcripts",
          host: session.host,
          through: null,
          state: "unknown",
          detail: "The transcript read failed during this answer.",
        },
      ],
      text: `The transcript read for ${session.title ?? session.sessionId} on ${session.host} failed, so that transcript is unknown.`,
    };
  }
}

/** The selection tables for model SQL. While the generation's session spans are stale, a table
 * that reads them is `unavailable`, with only its name and columns: SQL that reads no such table
 * still runs, and SQL that reads one can be refused as unknown before it runs. */
export type SelectionTables = {
  tables: ExploreTable[];
  unavailable: Pick<ExploreRows, "name" | "columns">[];
};

export function exploreTables(
  db: Database,
  read: SelectionRead,
  focus: readonly string[]
): SelectionTables {
  const { cte, params } = selected(read, focus);
  const generation = read.receipt.generation;
  const unavailable: SelectionTables["unavailable"] = [];
  // `columns` are the ones that `sql` selects.
  const periodTable = (name: string, columns: readonly string[], sql: () => string) => {
    try {
      return [{ name, sql: sql(), params }];
    } catch (cause) {
      if (!(cause instanceof StaleSessionSpansError)) throw cause;
      unavailable.push({ name, columns });
      return [];
    }
  };
  const tables: ExploreTable[] = [
    {
      name: "issues",
      sql: `${cte}\nSELECT i.issue_key, i.project, i.title, i.status FROM issues i JOIN selected USING (issue_key)`,
      params,
    },
    {
      name: "issue_parents",
      sql: `${cte}\nSELECT a.ancestor, a.issue_key FROM issue_ancestors a JOIN selected s ON s.issue_key = a.issue_key
WHERE a.ancestor IN (SELECT issue_key FROM selected)`,
      params,
    },
    ...periodTable(
      "session_links",
      ["issue_key", "host", "session_id", "title", "role", "started_at", "ended_at", "evidence"],
      () => `${cte}\nSELECT m.issue_key, m.host, m.session_id, m.title, m.role,
  ${isoTime("m.from_at")} AS started_at, ${isoTime("m.to_at")} AS ended_at, m.evidence
FROM ${linksInWindow(db, generation, "selected")} m`
    ),
    // Only activity inside a belonging period counts, not activity between two claims.
    ...periodTable(
      "session_activity",
      ["host", "session_id", "at", "events"],
      () => `${cte},\nperiods AS (SELECT DISTINCT host, session_id, from_at, to_at
  FROM ${periodsInWindow(db, generation, "selected")})
SELECT DISTINCT a.host, a.session_id, ${isoTime("a.at")} AS at, a.count AS events
FROM activity a JOIN periods p USING (host, session_id)
WHERE a.at >= $from AND a.at < $to AND a.at >= p.from_at AND a.at < p.to_at`
    ),
    {
      name: "issue_events",
      sql: `${cte}\nSELECT k.issue_key, k.id, ${isoTime("k.at")} AS at, k.kind, k.label, k.href, k.host, k.session_id
FROM markers k JOIN selected USING (issue_key) WHERE k.at >= $from AND k.at < $to`,
      params,
    },
  ];
  return { tables, unavailable };
}

export function pullTable(rows: readonly PullRow[]): ExploreRows {
  return {
    name: pullTableName,
    columns: ["issue_key", "repo", "number", "kind", "at"],
    rows: rows.map(({ issueKey, repo, number, kind, at }) => [
      issueKey,
      repo,
      number,
      kind,
      iso(at),
    ]),
  };
}

export const exploreSchema = `Tables (SQLite). Every table holds only rows for the selected issues and window: the server applied the scope and window before your query runs. Times are UTC ISO-8601 text.
- issues(issue_key, project, title, status): the selected issues.
- issue_parents(ancestor, issue_key): ancestor links between selected issues.
- session_links(issue_key, host, session_id, title, role, started_at, ended_at, evidence): links between issues and agent sessions in which the session belongs to the issue during the window; started_at and ended_at bound that period: for a link with several claim periods, from the first claim's start to the last claim's end. One row per link. host and session_id together identify a session. A link does not measure time spent on the issue. evidence says why the link exists.
- session_activity(host, session_id, at, events): transcript events per minute for linked sessions inside the window.
- issue_events(issue_key, id, at, kind, label, href, host, session_id): recorded events in the window. Dispatch events have ids that start with "dispatch-" (kinds such as comment.created, artifact.created, ask.opened, ask.answered); pull request markers start with "pull-"; stage changes start with "stage-"; compactions start with "compaction-".
- pull_request_events(issue_key, repo, number, kind, at): pull request opened, merged and closed events in the window, read live from the store.
Work time is not in these tables.`;
