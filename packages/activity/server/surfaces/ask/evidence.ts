import type { Database } from "bun:sqlite";
import { z } from "zod";
import type { AskResult } from "../../../shared/ask";
import { issueKeySchema, type Receipt, selectionParams } from "../../../shared/contract";
import { type TimeParts, type WorkStateDuration, workTimeParts } from "../../../shared/timeline";
import { HttpError } from "../../http";
import { issueTimelineMarkerTable } from "../../model/issue-timeline";
import { belongingPeriods, StaleSessionSpansError, sessionSpans } from "../../model/session-spans";
import { readWork, type Work, workHourRows } from "../../model/work-sums";
import { experimentScopeSql, iso, readHostCoverage, type SelectionRead } from "../../selection";
import type { Params, StoreReader } from "../../sources/store";
import type { Sources } from "../../sources/types";
import { workCoverageByHost } from "../timeline/read";
import type {
  ComputedRows,
  CoverageSession,
  ExploreRows,
  ExploreTable,
  IssueScope,
  ReadResult,
  ReadStatement,
  TimeCoverage,
  Value,
} from "./read";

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

export type ExperimentScope = Extract<Receipt["scope"], { kind: "experiments" }>;

export function requireExperimentCoverage(read: SelectionRead) {
  if (
    read.receipt.scope.kind === "experiments" &&
    !read.receipt.coverage.some(({ source }) => source === "experiment membership")
  )
    throw new HttpError(
      503,
      "source_unavailable",
      "No experiment refresh has finished. The result is unknown."
    );
}

export function experimentMembers(db: Database, read: SelectionRead, scope: ExperimentScope) {
  const { members, bindings } = experimentScopeSql(
    db,
    read.receipt.generation,
    scope,
    read.from,
    read.to
  );
  return { cte: `WITH ${members}`, params: bindings, table: "scoped_experiment_members" };
}

export function experimentCount(
  db: Database,
  read: SelectionRead,
  scope: ExperimentScope
): ReadStatement {
  const { cte, params, table } = experimentMembers(db, read, scope);
  return {
    name: "count",
    sql: `${cte}
SELECT count(*) AS count, CASE WHEN count(*) > 0 THEN 1 ELSE EXISTS (
  SELECT 1 FROM experiment_memberships WHERE experiment_id IN (SELECT value FROM json_each($experiments))
) END AS known, (
  SELECT json_group_array(requested.value ORDER BY requested.key) FROM json_each($experiments) requested
  WHERE NOT EXISTS (
    SELECT 1 FROM experiment_memberships WHERE experiment_id = requested.value
  )
) AS missing
FROM (SELECT DISTINCT host, session_id FROM ${table})`,
    params,
    limit: 1,
  };
}

export function experimentSession(
  db: Database,
  read: SelectionRead,
  scope: ExperimentScope,
  sessions: readonly string[],
  sessionHost: string | null
): ReadStatement {
  const { cte, params, table } = experimentMembers(db, read, scope);
  return {
    name: "sessions",
    sql: `${cte}
SELECT m.experiment_id AS experimentId, m.host, m.session_id AS sessionId, m.title
FROM ${table} m
WHERE lower(m.session_id) IN (SELECT value FROM json_each($sessions))
  AND ($sessionHost IS NULL OR m.host = $sessionHost)
ORDER BY EXISTS (
  SELECT 1 FROM activity a WHERE a.host = m.host AND a.session_id = m.session_id
    AND a.at >= $from AND a.at < $to
) DESC, m.from_at DESC, m.experiment_id, m.host, m.session_id`,
    params: { ...params, sessions: JSON.stringify(sessions), sessionHost },
    limit: 1,
  };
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
const statusEventKinds = ["issue.updated", "issue.closed"];
const statusKinds = statusEventKinds.map((kind) => `'${kind}'`).join(", ");
const isoTime = (column: string) =>
  `strftime('%Y-%m-%dT%H:%M:%fZ', ${column} / 1000.0, 'unixepoch')`;

function plural(count: number, one: string, many: string) {
  return `${count} ${count === 1 ? one : many}`;
}

function utc(ms: number) {
  return `${iso(ms).slice(0, 16).replace("T", " ")} UTC`;
}

export function windowCaption(window: Receipt["window"]) {
  return `Window: ${iso(Date.parse(window.from)).slice(0, 16).replace("T", " ")} to ${utc(Date.parse(window.to))}`;
}

function statusWords(status: string) {
  return status.replaceAll("_", " ");
}

const months = ["Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec"];

/** A time as the rest of Activity writes it: "19:04" on the day the window ends, "1 Jan, 19:04"
 * before that, with the year only when it differs. */
export function clock(ms: number, window: Receipt["window"]) {
  const at = new Date(ms);
  const end = new Date(Date.parse(window.to) - 1);
  const time = iso(ms).slice(11, 16);
  if (iso(ms).slice(0, 10) === iso(end.getTime()).slice(0, 10)) return time;
  const year = at.getUTCFullYear() === end.getUTCFullYear() ? "" : ` ${at.getUTCFullYear()}`;
  return `${at.getUTCDate()} ${months[at.getUTCMonth()]}${year}, ${time}`;
}

function atClock(ms: number, window: Receipt["window"]) {
  const words = clock(ms, window);
  return words.includes(",") ? `on ${words.replace(",", " at")}` : `at ${words}`;
}

function capital(text: string) {
  return text.charAt(0).toUpperCase() + text.slice(1);
}

function issueLink(issue: string, title: string | null): Link {
  return { kind: "issue", issue, label: title ? `${issue} ${plain(title, 120)}` : issue };
}

function transcriptHref(
  scope: Receipt["scope"],
  window: Receipt["window"],
  host: string,
  sessionId: string
) {
  const search = selectionParams({ scope, window });
  search.set("host", host);
  search.set("session", sessionId);
  return `/api/ask/transcript?${search}`;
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

function issueScopeOf(read: SelectionRead, cte: string, focus: readonly string[]): IssueScope {
  const { scope } = read.receipt;
  const roots = scope.kind === "roots" ? scope.roots : [];
  return {
    cte,
    namedIssueKeys: [...new Set([...roots, ...focus])],
    whole: scope.kind === "project" || (scope.kind === "all" && !focus.length) ? scope : null,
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
  const { scope } = read.receipt;
  const first = focus.length ? focus : scope.kind === "roots" ? scope.roots : [];
  const params = {
    ...bound,
    sessions: JSON.stringify(sessions),
    sessionHost,
    first: JSON.stringify(first),
  };
  const dispatchIdPattern = "dispatch-%";
  const dispatchRows = `FROM markers k JOIN selected USING (issue_key)
WHERE k.at >= $from AND k.at < $to AND k.id LIKE '${dispatchIdPattern}'`;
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
      `SELECT i.issue_key AS issueKey, i.title, i.status, count(*) OVER () AS total,
  count(*) FILTER (WHERE i.status = 'done') OVER () AS doneTotal,
  count(*) FILTER (WHERE i.status IS NULL) OVER () AS unknownTotal,
  i.issue_key IN (SELECT value FROM json_each($first)) AS named
FROM issues i JOIN selected USING (issue_key)
ORDER BY named DESC, i.status IS 'done', i.issue_key`,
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
    dispatch: {
      ...statement(
        "dispatch",
        `SELECT k.issue_key AS issueKey, k.id, k.at, k.kind, k.label, k.href, count(*) OVER () AS total,
  k.issue_key IN (SELECT value FROM json_each($first)) AS named
${dispatchRows}
ORDER BY named DESC, named AND k.kind IN (${statusKinds}) DESC,
  (instr(substr(k.href, 12), '/') > 0) DESC, k.at DESC, k.issue_key, k.id`,
        shown
      ),
      issueEvents: {
        scope: issueScopeOf(read, cte, focus),
        markerIdPattern: dispatchIdPattern,
        sql: `${cte}\nSELECT k.issue_key, k.id, ${isoTime("k.at")} AS at, k.kind, k.label, k.href, k.host, k.session_id
${dispatchRows}`,
      },
    },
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
  doneTotal: z.int().nonnegative(),
  unknownTotal: z.int().nonnegative(),
  named: z.int().transform((value) => value === 1),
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
  named: z.int().transform((value) => value === 1),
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

export function experimentCountEvidence(
  statement: ReadStatement,
  scope: ExperimentScope,
  result: Result
): Evidence {
  const count = countOf(result);
  const ids = scope.ids.join(", ");
  return {
    query: query("Activity snapshot: selected experiment sessions", statement, result, result.rows),
    text:
      count > 0
        ? `${plural(count, "session", "sessions")} in the selected experiments during the window.`
        : result.rows[0]?.known === 1
          ? "The selected experiments have no sessions in the window."
          : scope.ids.length === 1
            ? `No experiment with the ID ${ids} is recorded in this snapshot.`
            : `No experiments with these IDs are recorded in this snapshot: ${ids}.`,
  };
}

export function missingExperimentNote(result: Result | undefined): string {
  const row = result?.rows[0];
  if (row?.known !== 1 || typeof row.missing !== "string") return "";
  const ids = z.array(z.string()).parse(JSON.parse(row.missing));
  return ids.length ? ` No experiment membership rows are recorded for ${ids.join(", ")}.` : "";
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
      ? `${plural(count, "issue", "issues")} in the selection: ${focus.join(", ")} and ${focus.length === 1 ? "its" : "their"} descendants.`
      : `${plural(count, "issue", "issues")} in the selection.`,
    links: focus.map((key) => issueLink(key, null)),
  };
}

function issueSentence({ issueKey, title, status }: z.infer<typeof issueRow>) {
  const name = title ? `${issueKey}, “${plain(title, 160)}”,` : issueKey;
  return status === null ? `${name} has no recorded status.` : `${name} is ${statusWords(status)}.`;
}

/** The issues part. With `lead`, the first sentence already answers the named issues, so the
 * part has no text and only links the issues it read. */
export function issuesEvidence(statement: ReadStatement, result: Result, lead = false): Evidence {
  const rows = result.rows.map((row) => issueRow.parse(row));
  const first = rows[0];
  if (!first)
    return {
      query: query("Activity snapshot: issues", statement, result, rows),
      text: "No issue is recorded in this selection.",
    };
  const { total, doneTotal, unknownTotal } = first;
  const named = rows.filter((row) => row.named);
  const notDone = total - doneTotal - unknownTotal;
  const open = rows.filter((row) => !row.named && row.status !== null && row.status !== "done");
  const openNamed = named.filter(({ status }) => status !== null && status !== "done").length;
  const more = notDone - openNamed - open.slice(0, 5).length;
  const listed = open
    .slice(0, 5)
    .map(
      ({ issueKey, title, status }) =>
        `${issueKey}${title ? ` “${plain(title, 80)}”` : ""} (${statusWords(status ?? "")})`
    );
  if (more > 0) listed.push(plural(more, "more issue", "more issues"));
  const counts = `${notDone} of ${plural(total, "issue is", "issues are")} not done${listed.length ? `: ${listed.join("; ")}` : ""}.`;
  const rest = [
    doneTotal ? `${doneTotal} ${doneTotal === 1 ? "is" : "are"} done.` : "",
    unknownTotal
      ? `${unknownTotal} ${unknownTotal === 1 ? "has" : "have"} no recorded status.`
      : "",
  ];
  const text = lead ? "" : [...named.map(issueSentence), counts, ...rest].filter(Boolean).join(" ");
  return {
    query: query("Activity snapshot: issues", statement, result, rows),
    text,
    links: rows.map(({ issueKey, title }) => issueLink(issueKey, title)),
  };
}

export function sessionRows(result: Result): SessionRow[] {
  return result.rows.map((row) => sessionRow.parse(row));
}

export function sessionsEvidence(
  statement: ReadStatement,
  result: Result,
  window: Receipt["window"]
): Evidence {
  const rows = sessionRows(result);
  const count = rows[0]?.total ?? 0;
  const name = (row: SessionRow) => row.title ?? row.sessionId;
  const who = (row: SessionRow) => (row.role ? capital(statusWords(row.role)) : name(row));
  const base = rows.map((row) => `${who(row)}, ${row.issueKey}`);
  const labels = rows.map((row, index) => {
    const label = base[index] ?? row.issueKey;
    return base.indexOf(label) !== base.lastIndexOf(label) && row.role
      ? `${label}: ${name(row)}`
      : label;
  });
  const named = rows
    .slice(0, 3)
    .map((row) =>
      row.role
        ? `${statusWords(row.role)} on ${row.issueKey} (${name(row)})`
        : `${name(row)} on ${row.issueKey}`
    );
  if (count > named.length)
    named.push(plural(count - named.length, "more session", "more sessions"));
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
      ? `Sessions: ${named.slice(0, -1).join("; ")}${named.length > 1 ? "; and " : ""}${named.at(-1)}.`
      : "Sessions: none recorded.",
    links: rows.map((row, index) => ({
      kind: "transcript",
      label: labels[index] ?? row.issueKey,
      href: transcriptHref(
        { kind: "roots", roots: [row.issueKey] },
        window,
        row.host,
        row.sessionId
      ),
    })),
  };
}

function dispatchLink(origin: string | undefined, issue: string, href: string | null) {
  if (!origin || !href) return;
  // A status change has no item of its own: it links the issue's Dispatch page.
  if (href === `dispatch://${issue}`) return new URL(`/issues/${issue}`, origin).href;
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

const eventWords: Record<string, string> = {
  "comment.created": "a comment",
  "ask.opened": "an ask",
  "ask.answered": "an ask answered",
  "ask.resolved": "an ask resolved",
  "artifact.created": "a document",
  "issue.created": "the issue created",
  "issue.claimed": "a claim",
  "issue.released": "a claim released",
  "issue.unclaimed": "a claim released",
};

function newStatus({ kind, label }: { kind: string; label: string }) {
  if (label !== kind) return statusWords(plain(label, 60));
  return kind === "issue.closed" ? "closed" : "a status not recorded";
}

type Marker = z.infer<typeof markerRow>;

function eventSentence(row: Marker, window: Receipt["window"]) {
  const { issueKey, at, kind, label } = row;
  const when = atClock(at, window);
  if (statusEventKinds.includes(kind)) return `${issueKey} changed to ${newStatus(row)} ${when}.`;
  const what = eventWords[kind] ?? kind;
  return label === kind
    ? `${capital(what)} on ${issueKey} ${when}.`
    : `${capital(what)} on ${issueKey} ${when}: “${plain(label, 300)}”.`;
}

export function dispatchEvidence(
  statement: ReadStatement,
  result: Result,
  origin: string | undefined,
  window: Receipt["window"],
  { quote = 3, skip = [] }: { quote?: number; skip?: readonly string[] } = {}
): Evidence {
  const rows = result.rows.map((row) => markerRow.parse(row));
  const links: Link[] = [];
  for (const row of rows) {
    const href = dispatchLink(origin, row.issueKey, row.href);
    if (!href || links.some((link) => "href" in link && link.href === href)) continue;
    const label = statusEventKinds.includes(row.kind)
      ? `${row.issueKey} changed to ${newStatus(row)}`
      : `${row.issueKey}: ${row.label === row.kind ? (eventWords[row.kind] ?? row.kind) : row.label}`;
    links.push({ kind: "dispatch", href, label: plain(label, 120) });
  }
  const quoted = rows.filter((row) => !skip.includes(row.id)).slice(0, quote);
  return {
    query: query(
      "Activity snapshot: Dispatch events",
      statement,
      result,
      rows.map((row) => ({ ...row, at: iso(row.at) }))
    ),
    links,
    text: quoted.length
      ? [
          ...quoted.map((row) => eventSentence(row, window)),
          origin ? "" : "Dispatch links: not configured.",
        ]
          .filter(Boolean)
          .join(" ")
      : rows.length
        ? ""
        : "Dispatch events: none recorded.",
  };
}

function newestStatusChange(rows: readonly Marker[], key: string) {
  return rows
    .filter((row) => row.issueKey === key && statusEventKinds.includes(row.kind))
    .reduce<Marker | undefined>(
      (newest, row) => (newest && newest.at >= row.at ? newest : row),
      undefined
    );
}

/** The first sentence of an investigation: the state of each named issue, with the open ask it
 * waits on or the time of its newest status change when the read holds one. An ask counts as
 * open only when the read holds every Dispatch event up to the data's end (`complete`: not cut
 * short, and the window ends at the data's end) and no newer ask event of the issue is in it. */
export function leadText(
  issues: Result,
  dispatch: Result,
  keys: readonly string[],
  window: Receipt["window"],
  complete: boolean
): { text: string; used: string[] } {
  const issueRows = issues.rows.map((row) => issueRow.parse(row));
  const events = dispatch.rows.map((row) => markerRow.parse(row));
  const used: string[] = [];
  const sentence = (key: string) => {
    const issue = issueRows.find((row) => row.issueKey === key);
    if (!issue) return `${key} is not recorded in this selection.`;
    if (issue.status === null) return `${key} has no recorded status.`;
    const status = statusWords(issue.status);
    const ask = events
      .filter((row) => row.issueKey === key && row.kind.startsWith("ask."))
      .reduce<Marker | undefined>(
        (newest, row) => (newest && newest.at >= row.at ? newest : row),
        undefined
      );
    if (
      complete &&
      issue.status !== "done" &&
      ask?.kind === "ask.opened" &&
      ask.label !== ask.kind
    ) {
      used.push(ask.id);
      return `${key} is ${status}: it has waited since ${clock(ask.at, window)} for an answer to “${plain(ask.label, 160)}”.`;
    }
    const change = newestStatusChange(events, key);
    if (change && newStatus(change) === status) {
      used.push(change.id);
      return `${key}: ${status} since ${clock(change.at, window)}.`;
    }
    return `${key}: ${status}, since a time not recorded.`;
  };
  return { text: keys.map(sentence).join(" "), used };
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
  const steps = new Map<string, string[]>();
  for (const { repo, number, kind, at } of pulls.rows) {
    const href = `https://github.com/${repo}/pull/${number}`;
    links.set(href, { kind: "pull", label: `${repo} #${number}`, href });
    steps.set(href, [
      ...(steps.get(href) ?? []),
      `${kind} ${atClock(at, ctx.read.receipt.window)}`,
    ]);
  }
  const subject = `${filter.mergedOnly ? "merged pull requests" : "pull request events"}${filter.number ? ` for #${filter.number}` : ""}`;
  return {
    query: pulls.query(pulls.rows, pulls.truncated),
    coverage: [pulls.coverage],
    links: [...links.values()],
    text: pulls.rows.length
      ? `${[...links]
          .slice(0, 3)
          .map(([href, { label }]) => `${label} ${(steps.get(href) ?? []).join(" and ")}`)
          .join("; ")}${
          pulls.truncated
            ? "; and more"
            : links.size > 3
              ? `; and ${plural(links.size - 3, "more pull request", "more pull requests")}`
              : ""
        }.`
      : `${capital(subject)}: none recorded.`,
  };
}

export async function transcriptEvidence(
  ctx: StoreContext,
  session:
    | SessionRow
    | (Pick<SessionRow, "host" | "sessionId" | "title"> & { experimentId: string })
    | undefined,
  coverage: (host: string) => Coverage[]
): Promise<Evidence | undefined> {
  if (!session) return;
  const { read, sources, signal } = ctx;
  const { host, sessionId, title } = session;
  const issueKey = "issueKey" in session ? session.issueKey : null;
  const group = "experimentId" in session ? session.experimentId : session.issueKey;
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
  const href = transcriptHref(
    issueKey === null ? read.receipt.scope : { kind: "roots", roots: [issueKey] },
    read.receipt.window,
    host,
    sessionId
  );
  const name = title ?? sessionId;
  const who = "role" in session && session.role ? capital(statusWords(session.role)) : name;
  const subject = issueKey === null ? `experiment ${group}` : group;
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
      ? `In the transcript of ${name} (${subject}): ${page
          .slice(0, 2)
          .map(
            ({ at, kind, text }) =>
              `${atClock(at, read.receipt.window)}, ${kind}: “${text.slice(0, 350)}”`
          )
          .join("; ")}.`
      : `Transcript of ${name} (${subject}): no entries recorded.`,
    links: page.length
      ? [
          {
            kind: "transcript",
            label: `${who}, ${subject}`,
            href,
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
      text: `Transcript of ${session.title ?? session.sessionId}: unknown, the read failed.`,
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
  const { scope } = read.receipt;
  if (scope.kind === "experiments") {
    try {
      const { cte, params, table } = experimentMembers(db, read, scope);
      return {
        unavailable: [],
        tables: [
          {
            name: "experiment_sessions",
            sql: `${cte}\nSELECT m.experiment_id, m.host, m.session_id, m.title, m.role,
  ${isoTime("m.from_at")} AS started_at, ${isoTime("m.to_at")} AS ended_at, m.evidence
FROM ${table} m`,
            params,
          },
          {
            name: "session_activity",
            sql: `${cte}
SELECT DISTINCT a.host, a.session_id, ${isoTime("a.at")} AS at, a.count AS events
FROM activity a JOIN ${table} m USING (host, session_id)
WHERE a.at >= $from AND a.at < $to AND a.at >= m.from_at AND a.at < m.to_at`,
            params,
          },
        ],
      };
    } catch (cause) {
      if (!(cause instanceof StaleSessionSpansError)) throw cause;
      return {
        tables: [],
        unavailable: [
          {
            name: "experiment_sessions",
            columns: [
              "experiment_id",
              "host",
              "session_id",
              "title",
              "role",
              "started_at",
              "ended_at",
              "evidence",
            ],
          },
          { name: "session_activity", columns: ["host", "session_id", "at", "events"] },
        ],
      };
    }
  }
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
FROM ${issueTimelineMarkerTable(db)} k JOIN selected USING (issue_key) WHERE k.at >= $from AND k.at < $to`,
      params,
      issueScope: issueScopeOf(read, cte, focus),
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

const rowLinkLimit = 50;

export function rowLinks(read: SelectionRead, rows: readonly Record<string, unknown>[]): Link[] {
  const links = new Map<string, Link>();
  const add = (key: string, link: Link) => {
    const sameKind = [...links.values()].filter(({ kind }) => kind === link.kind).length;
    if (!links.has(key) && sameKind < rowLinkLimit) links.set(key, link);
  };
  const sessions = new Map<string, { host: string; sessionId: string; issue: string | null }>();
  for (const row of rows) {
    const issue = issueKeySchema.safeParse(row.issue_key);
    if (issue.success) add(`issue ${issue.data}`, issueLink(issue.data, null));
    const { host, session_id: sessionId, repo, number } = row;
    if (typeof host === "string" && host && typeof sessionId === "string" && sessionId) {
      const item = { host, sessionId, issue: issue.success ? issue.data : null };
      sessions.set(JSON.stringify(item), item);
    }
    const pull = pullRow.pick({ repo: true, number: true }).safeParse({ repo, number });
    if (pull.success) {
      const href = `https://github.com/${pull.data.repo}/pull/${pull.data.number}`;
      add(href, { kind: "pull", label: `${pull.data.repo} #${pull.data.number}`, href });
    }
  }
  for (const { host, sessionId, issue } of [...sessions.values()].slice(0, rowLinkLimit)) {
    const href = transcriptHref(
      issue === null ? read.receipt.scope : { kind: "roots", roots: [issue] },
      read.receipt.window,
      host,
      sessionId
    );
    add(href, {
      kind: "transcript",
      label: issue === null ? `Session ${sessionId}` : `Session ${sessionId}, ${issue}`,
      href,
    });
  }
  return [...links.values()];
}

export const sessionTimeTableName = "session_time";
export const issueSessionTimeTableName = "issue_session_time";
export type TimeTable = ComputedRows & ExploreTable;

const timeParts = [
  ["work_ms", "work"],
  ["waiting_ms", "waiting"],
  ["stalled_ms", "stalled"],
  ["interrupted_ms", "interrupted"],
  ["outside_classifier_ms", "outsideClassifier"],
  ["residual_gap_ms", "residualGap"],
  ["unknown_ms", "unknown"],
] as const satisfies readonly (readonly [string, keyof TimeParts])[];
const sessionTimeColumns = ["host", "session_id", ...timeParts.map(([column]) => column)];
const issueSessionTimeColumns = ["issue_key", ...sessionTimeColumns];

function workByRow(rows: readonly Work[]): Map<string, WorkStateDuration[]> {
  const states = new Map<string, WorkStateDuration[]>();
  for (const row of rows) {
    const entries = states.get(row.rowKey) ?? [];
    entries.push(row);
    states.set(row.rowKey, entries);
  }
  return states;
}

export function timeTables(
  db: Database,
  read: SelectionRead,
  focus: readonly string[]
): {
  time: TimeTable[];
  unavailable: SelectionTables["unavailable"];
  readCoverage?: (db: Database, sessions?: readonly CoverageSession[]) => TimeCoverage;
} {
  try {
    return { ...measuredTimeTables(db, read, focus), unavailable: [] };
  } catch (cause) {
    if (!(cause instanceof StaleSessionSpansError)) throw cause;
    const unavailable: SelectionTables["unavailable"] = [
      { name: sessionTimeTableName, columns: sessionTimeColumns },
    ];
    if (read.receipt.scope.kind !== "experiments")
      unavailable.push({ name: issueSessionTimeTableName, columns: issueSessionTimeColumns });
    return { time: [], unavailable };
  }
}

function measuredTimeTables(db: Database, read: SelectionRead, focus: readonly string[]) {
  const { scope, generation } = read.receipt;
  const experiment = scope.kind === "experiments" ? experimentMembers(db, read, scope) : undefined;
  const { cte, params } = experiment ?? selected(read, focus);
  const members = experiment?.table ?? periodsInWindow(db, generation, "selected");
  const memberKey = scope.kind === "experiments" ? "experiment_id" : "issue_key";
  function readCoverage(db: Database, sessions?: readonly CoverageSession[]): TimeCoverage {
    const periods = `${cte}${
      sessions
        ? `, asked_sessions AS MATERIALIZED (
      SELECT value ->> '$.host' AS host, value ->> '$.session_id' AS session_id,
        value ->> '$.${memberKey}' AS member_key FROM json_each($sessions)
    )`
        : ""
    }
      SELECT p.host, p.session_id, p.from_at, p.to_at FROM ${members} p${
        sessions
          ? `
      WHERE (p.host, p.session_id) IN (
        SELECT host, session_id FROM asked_sessions WHERE member_key IS NULL
      ) OR (p.host, p.session_id, p.${memberKey}) IN (
        SELECT host, session_id, member_key FROM asked_sessions WHERE member_key IS NOT NULL
      )`
          : ""
      }`;
    const bindings = sessions ? { ...params, sessions: JSON.stringify(sessions) } : params;
    const uniqueSessions = `SELECT DISTINCT host, session_id FROM (${periods})`;
    const population = `WITH population AS (SELECT '' AS rowKey, p.* FROM (${periods}) p)`;
    const spans = sessionSpans(db, generation);
    const counts = db
      .query<Omit<TimeCoverage, "rows" | "timeByPart">, typeof bindings>(`
        ${population}, ${workCoverageByHost(spans)}
        SELECT coalesce(sum(sessions), 0) AS sessions,
          coalesce(sum(partialWorkSessions), 0) AS partialWorkSessions,
          (SELECT uncounted_work_generation_id IS id FROM generation) AS uncountedWorkKnown
        FROM work_coverage_by_host
      `)
      .get(bindings);
    if (!counts) throw new Error("Expected one row of time coverage counts.");
    return {
      ...counts,
      timeByPart: workTimeParts(readWork(db, population, bindings)),
      rows: readHostCoverage(db, read, { sql: uniqueSessions, periods, bindings }),
    };
  }
  function timeTable(name: string, columns: string[], keys: string): TimeTable {
    const population = `${cte}, population AS (
      SELECT json_array(${keys}) AS rowKey, host, session_id, from_at, to_at FROM ${members}
    )`;
    return {
      name,
      columns,
      sql: population + workHourRows,
      params,
      requiresSessionSpans: true,
      read(db) {
        const rows: Value[][] = [];
        for (const [rowKey, entries] of workByRow(readWork(db, population, params))) {
          const ids = JSON.parse(rowKey) as string[];
          const parts = workTimeParts(entries);
          if (parts !== null) rows.push([...ids, ...timeParts.map(([, key]) => parts[key])]);
        }
        return rows;
      },
    };
  }
  const tables = [timeTable(sessionTimeTableName, sessionTimeColumns, "host, session_id")];
  if (scope.kind !== "experiments")
    tables.push(
      timeTable(issueSessionTimeTableName, issueSessionTimeColumns, "issue_key, host, session_id")
    );
  return { time: tables, readCoverage };
}

const sessionTimeSchema = `- ${sessionTimeTableName}(${sessionTimeColumns.join(", ")}): classified time per part in milliseconds, one row per session over the whole selection`;
const recordedTime =
  "Each row holds recorded time, including any measured portion of an incomplete session.";
const activityTimeSchema =
  "- session_activity(host, session_id, at, events): moments of recorded activity and their event counts inside the belonging periods and window. Use session_time for classified durations and the session relation's recorded endpoints for elapsed spans.";

export const exploreSchema = `Tables (SQLite). Every table holds only rows for the selected issues and window: the server applied the scope and window before your query runs. Times are UTC ISO-8601 text.
- issues(issue_key, project, title, status): the selected issues.
- issue_parents(ancestor, issue_key): ancestor links between selected issues.
- session_links(issue_key, host, session_id, title, role, started_at, ended_at, evidence): links between issues and agent sessions in which the session belongs to the issue during the window; started_at and ended_at bound that period: for a link with several claim periods, from the first claim's start to the last claim's end. One row per link. host and session_id together identify a session. A link does not measure time spent on the issue. evidence says why the link exists.
${activityTimeSchema}
- issue_events(issue_key, id, at, kind, label, href, host, session_id): recorded events in the window. Dispatch events have ids that start with "dispatch-" (kinds such as comment.created, artifact.created, ask.opened, ask.answered); pull request markers start with "pull-"; stage changes start with "stage-"; compactions start with "compaction-".
- pull_request_events(issue_key, repo, number, kind, at): pull request opened, merged and closed events in the window, read live from the store.
${sessionTimeSchema}; never join it to an issue. ${recordedTime}
- ${issueSessionTimeTableName}(issue_key, ${sessionTimeColumns.join(", ")}): each linked session's classified time per part in milliseconds inside that issue's own belonging periods, one row per issue and session. Use it for time per issue. To use a role or title from session_links, join on issue_key, host and session_id together. ${recordedTime} A session linked to two issues appears once per issue, so its rows must not be added up across issues for a selection total; use ${sessionTimeTableName} for that.`;

export const experimentExploreSchema = `Tables (SQLite). Times are UTC ISO-8601 text.
- experiment_sessions(experiment_id, host, session_id, title, role, started_at, ended_at, evidence): one row per selected experiment membership whose observed session span overlaps the window. Host and session_id together identify a session. Started_at and ended_at bound the observed span. Evidence says why the session belongs.
${activityTimeSchema}
${sessionTimeSchema}. ${recordedTime}`;
