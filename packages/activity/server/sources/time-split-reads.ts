import { z } from "zod";
import { ceilMs, type ExactWindow, floorMs, OPEN, parseInstant } from "../model/time-ns";
import {
  type AskGap,
  type AskSpan,
  type BackgroundJob,
  type CutCall,
  ciRunLimitMs,
  type DeclaredWait,
  type EnvoyCall,
  type LegionRecords,
  type LostInterval,
  type PullRequestFacts,
  type Read,
  r6Next,
  type SessionMessage,
  type SetFact,
  type Span,
  type StateInterval,
  type StateSet,
  type UndecodableJob,
  type UnparsedCall,
} from "../model/time-split";
import { envoyName, readEvalCell, reasons } from "./eval-envoy";

export type SessionKey = { host: string; sessionId: string };

/**
 * A string literal for the store's SQL. The store reader sends a statement as a form field, which
 * turns a raw newline into CRLF, so newline, return and tab go as escapes.
 */
export function literal(value: string) {
  return `'${value
    .replace(/\\/g, "\\\\")
    .replace(/'/g, "\\'")
    .replace(/\n/g, "\\n")
    .replace(/\r/g, "\\r")
    .replace(/\t/g, "\\t")}'`;
}

function pairs(keys: readonly SessionKey[]) {
  return keys.map((k) => `(${literal(k.host)}, ${literal(k.sessionId)})`).join(", ");
}

function list(values: readonly string[]) {
  return values.map(literal).join(", ");
}

function time(ms: number) {
  return `fromUnixTimestamp64Milli(toInt64(${ms}), 'UTC')`;
}

/**
 * The smallest time a `DateTime64(3)` column stores: the smallest Int64 millisecond. ClickHouse
 * stores times before 1900, the earliest it documents, so a bound there would miss them.
 */
const earliest = "fromUnixTimestamp64Milli(toInt64(-9223372036854775808), 'UTC')";

/**
 * The admission read's thread count. Each thread holds the snapshot bodies of the granules it reads
 * (see `timeSplitSql.admission`), so the read's peak memory follows its thread count; naming the
 * count keeps that peak from following the store's own `max_threads`. The store's reader role lets
 * a read change `max_threads`.
 */
export const admissionThreads = 4;

/**
 * The longest stretch of its window that one admission statement reads. The window starts at the
 * earliest transcript start of the batch's sessions, however long ago that was, and the window
 * rows' bodies are most of what the store reads, so a statement's time and memory grow with its
 * stretch: on a synthetic store with 360 parts, one statement of 120 days came within 1.2 s of the
 * store's 30 s statement limit and one of 178 days passed it. Pieces of seven days keep each
 * statement well under that limit whatever the window's length. They do not shorten the read as a
 * whole, whose time still grows with the window: through Activity's own reader on that store, a
 * 90-day read of 13 pieces took 23-29 s, almost all of it the store's. The refresh bounds the whole
 * read (`readAdmission`).
 */
export const admissionPieceMs = 7 * 24 * 3_600_000;

/**
 * The admission statements answer in `JSONCompactEachRow`, one array per row with no member names:
 * `[at_ms, seq, waiting, prior]` (`admissionRow`).
 */
const admissionFormat = "FORMAT JSONCompactEachRow";

function admissionText(project: string, issues: readonly string[]) {
  const time64 = "toUnixTimestamp64Milli(at) AS at_ms, seq";
  return {
    view: "events.legion_state_events_public",
    key: "project, issue_key, deployment, state_id, run, seq",
    time64,
    // Each snapshot lists every issue then waiting, and the split reads the list only for the
    // issues of the batch's workers (`issues`). So the store keeps those issues alone, in the
    // snapshot's order and with any repeat, and sends a few names a row instead of the whole list;
    // decoding that list was most of Activity's time on a long window.
    fields: `${time64},
  arrayFilter(issue -> has(CAST([${list(issues)}], 'Array(String)'), issue), JSONExtract(event, 'admission', 'waiting', 'Array(String)')) AS waiting`,
    // Legion writes an admission snapshot without an issue, and the table's key starts (project,
    // issue_key): naming the empty issue reads that key range alone, not every row of the project,
    // which grows with the project's other events. Legion's contract types the event with no
    // issue but does not refuse one, so the check returns any snapshot that names one, in the
    // window or not older than the predecessor, rather than leave it out unseen.
    scope: `project = ${literal(project)} AND issue_key = '' AND kind = 'admission'`,
  };
}

/** The admission snapshots of one stretch of the window, from `from` up to the time `to` names. */
function admissionRows(project: string, issues: readonly string[], from: number, to: string) {
  const { view, key, fields, scope } = admissionText(project, issues);
  const inWindow = `${scope} AND at >= ${time(from)} AND at < ${to}`;
  return `SELECT ${fields}, toUInt8(0) AS prior
FROM ${view}
WHERE ${inWindow}
  AND (${key}) IN (SELECT ${key} FROM ${view} WHERE ${inWindow})`;
}

const keptChars = 4000;
const pathFirst = /^\{\s*"path"\s*:\s*("(?:[^"\\]|\\.)*")/;
const subscriptionAddress = /xd:\/\/envoy_(?:un)?subscribe\b/;
const directEnvoyTools: readonly string[] = [
  "mcp:envoy.envoy_subscribe",
  "mcp__plugin_claude-envoy_envoy__envoy_subscribe",
];

function day(ms: number) {
  return new Date(ms).toISOString().slice(0, 10);
}

const counted = "x.clock = 'whole' AND x.counted = 1 AND x.ended_at > x.started_at";

/**
 * Each statement reads by session key (or by issue or repository where the table has no session),
 * so its size grows with the batch, not with the store; `admission` reads snapshot bodies only in
 * the granules that hold its window's rows and its predecessor, and only narrow key, kind and time
 * columns over the project's history (see there);
 * `factsColumn` reads schema metadata only.
 */
export const timeSplitSql = {
  /** 1 when `events.session_state_sets` has the `facts` column of R6 `r6-2026-12-28.1`, else 0. */
  factsColumn() {
    return `SELECT count() AS n FROM system.columns
WHERE database = 'events' AND table = 'session_state_sets' AND name = 'facts'`;
  },

  /**
   * The newest `ok` R6 result per session: its counted intervals that touch the window and, when the
   * store has the column, its facts that touch the window. Each fact is matched against every
   * `whole` interval of its set, counted or not, and an uncounted interval goes with its facts: the
   * read gives the facts of the counted `whole` intervals, matched, and the facts that no `whole`
   * interval has, unmatched. Only a broken contract gives an unmatched fact.
   */
  intervals(keys: readonly SessionKey[], window: ExactWindow, withFacts = false) {
    const lower = time(floorMs(window.fromNs));
    const upper = time(ceilMs(window.toNs));
    const sameSpan = "x.started_at = f.started_at AND x.ended_at = f.ended_at";
    const facts = withFacts
      ? `,
  arrayMap(f -> (toString(f.kind), toString(f.class), toUnixTimestamp64Milli(f.started_at),
      toUnixTimestamp64Milli(f.ended_at), arrayExists(x -> ${sameSpan}, whole_intervals)),
    arrayFilter(f -> f.ended_at > ${lower} AND f.started_at < ${upper}
      AND (arrayExists(x -> ${sameSpan}, kept) OR NOT arrayExists(x -> ${sameSpan}, whole_intervals)),
      facts)) AS set_facts`
      : "";
    return `SELECT host, session_id, set_version, toString(classifier) AS classifier_version,
  if(empty(kept), NULL, toUnixTimestamp64Milli(arrayMin(x -> x.started_at, kept))) AS classified_from,
  if(empty(kept), NULL, toUnixTimestamp64Milli(arrayMax(x -> x.ended_at, kept))) AS classified_to,
  arrayMap(x -> (toString(x.state), toUnixTimestamp64Milli(x.started_at), toUnixTimestamp64Milli(x.ended_at),
      toString(x.wait_kind), arrayMap(t -> (toString(t.kind), t.target, t.call_id), x.wait_targets)),
    arrayFilter(x -> x.ended_at > ${lower} AND x.started_at < ${upper}, kept)) AS in_window${facts}
FROM (
  SELECT host, session_id, version AS set_version, classifier${
    withFacts ? ", facts, arrayFilter(x -> x.clock = 'whole', intervals) AS whole_intervals" : ""
  },
    arrayFilter(x -> ${counted}, intervals) AS kept
  FROM events.session_state_sets FINAL
  PREWHERE (host, session_id) IN (${pairs(keys)})
  WHERE outcome = 'ok'
  QUALIFY version = max(version) OVER (PARTITION BY host, session_id)
)`;
  },

  /** The transcript span and parent of each session. `sessions_latest` is a view: no PREWHERE. */
  spans(keys: readonly SessionKey[]) {
    return `SELECT host, session_id, toUnixTimestamp64Milli(started_at) AS span_from,
  toUnixTimestamp64Milli(ended_at) AS span_to, parent_session, title
FROM transcripts.sessions_latest
WHERE (host, session_id) IN (${pairs(keys)})`;
  },

  /**
   * Every assistant error row with its whole text, which the capture's rule reads whole (a refusal
   * marker can sit past any cut), and every relaunch turn with its first 300 characters, enough
   * for its opening words.
   */
  marks(keys: readonly SessionKey[]) {
    return `SELECT host, session_id, toUnixTimestamp64Milli(assumeNotNull(ts)) AS at_ms, toString(role) AS row_role,
  toString(kind) AS row_kind, if(kind = 'error', text, substringUTF8(text, 1, 300)) AS body
FROM transcripts.messages
PREWHERE (host, session_id) IN (${pairs(keys)}) AND kind IN ('error', 'user')
WHERE ts IS NOT NULL AND ((kind = 'error' AND role = 'assistant') OR (role = 'user' AND startsWith(text, 'Your previous process ended because')))`;
  },

  /** A subagent's own answers and its parent's messages, for the edges of its waits. */
  edges(keys: readonly SessionKey[]) {
    return `SELECT host, session_id, toUnixTimestamp64Milli(assumeNotNull(ts)) AS at_ms, toString(role) AS row_role,
  toString(kind) AS row_kind
FROM transcripts.messages
PREWHERE (host, session_id) IN (${pairs(keys)})
  AND ((role = 'assistant' AND kind = 'assistant') OR role IN ('user', 'user:agent', 'custom:irc:incoming'))
WHERE ts IS NOT NULL`;
  },

  /** Each session's last transcript row. */
  lastMessages(keys: readonly SessionKey[]) {
    return `SELECT host, session_id,
  argMax(tuple(toUnixTimestamp64Milli(assumeNotNull(ts)), toString(role), toString(kind)), tuple(assumeNotNull(ts), seq)) AS last_row
FROM transcripts.messages
PREWHERE (host, session_id) IN (${pairs(keys)})
WHERE ts IS NOT NULL
GROUP BY host, session_id`;
  },

  /**
   * Envoy subscription calls and Legion `declare_wait` calls. A call's revision is its row with the
   * largest `(batch, rev)` among all of the call's rows; the tool, command and start filters apply
   * to that row only, since a filter applied first would bring back an older revision that matched.
   * The inner read finds that row's `(batch, rev)` from the key columns alone, and a call is kept
   * only when the row that passes the filters is that one. The store holds a command's first 4,000
   * characters, and the row says whether it is that long, so may be cut. The cut-call note also
   * needs each cut `eval` cell, and each cut `write` whose kept text does not start with its path,
   * that names no Envoy call. `transcripts.calls` is a view that refuses PREWHERE, so this reads
   * `tool_calls`.
   */
  calls(keys: readonly SessionKey[]) {
    const sessions = `(host, session_id) IN (${pairs(keys)})`;
    const cut = `lengthUTF8(ifNull(command, '')) >= ${keptChars}`;
    const envoyTools = list(["envoy_subscribe", "envoy_unsubscribe", ...directEnvoyTools]);
    return `SELECT host, session_id, call_id,
  any(tuple(toString(tool), toUnixTimestamp64Milli(assumeNotNull(started_at)), is_error,
    substringUTF8(ifNull(command, ''), 1, ${keptChars}), toBool(${cut}))) AS newest
FROM transcripts.tool_calls
PREWHERE ${sessions}
  AND tool IN ('write', 'eval', ${envoyTools}, 'legion')
WHERE started_at IS NOT NULL AND (
  (tool = 'legion' AND position(command, 'declare_wait') > 0)
  OR tool IN (${envoyTools})
  OR (tool = 'write' AND (position(command, 'xd://envoy_') > 0
    OR (${cut} AND NOT match(command, ${literal(pathFirst.source)}))))
  OR (tool = 'eval' AND (position(command, 'envoy_subscribe') > 0 OR position(command, 'envoy_unsubscribe') > 0
    OR ${cut})))
  AND (host, session_id, call_id, batch, rev) IN (
    SELECT host, session_id, call_id, tupleElement(newest_key, 1), tupleElement(newest_key, 2)
    FROM (
      SELECT host, session_id, call_id, max(tuple(batch, rev)) AS newest_key
      FROM transcripts.tool_calls
      PREWHERE ${sessions}
      GROUP BY host, session_id, call_id))
GROUP BY host, session_id, call_id`;
  },

  /** The call that started each background job, from the earliest transcript start. */
  jobs(keys: readonly SessionKey[], since: number, window: ExactWindow) {
    return `SELECT host, session_id, tool_call_id AS launch_call, toUnixTimestamp64Milli(assumeNotNull(ts)) AS at_ms,
  extract(text, 'Backgrounded as job (bg_[0-9]+)') AS job
FROM transcripts.messages
PREWHERE (host, session_id) IN (${pairs(keys)}) AND kind = 'tool_result'
  AND ts >= ${time(since)} AND ts < ${time(ceilMs(window.toNs))}
WHERE tool_call_id IS NOT NULL AND position(text, 'Backgrounded as job') > 0`;
  },

  /** The pipeline's class of each named call. */
  callClasses(
    keys: readonly SessionKey[],
    callIds: readonly string[],
    since: number,
    window: ExactWindow
  ) {
    const hosts = [...new Set(keys.map((k) => k.host))];
    return `SELECT host, session_id, call_id, any(class) AS call_class
FROM events.tool_call_days_scoped(since = ${literal(day(since))}, until = ${literal(day(ceilMs(window.toNs) - 1))},
  hosts = [${list(hosts)}], days = [], starts_only = false)
WHERE (host, session_id) IN (${pairs(keys)}) AND call_id IN (${list(callIds)})
GROUP BY host, session_id, call_id`;
  },

  /**
   * Each tool call's spans from the pipeline's call records, with the arithmetic of the Experiment
   * page's `toolHoursSql`: a view row holds a call's time inside one UTC day, so it runs from the
   * later of the call's start and its day's start, for its `seconds`. A call that crosses midnight
   * is two rows that meet there. Rows that touch the window, not clipped to it, read from the day
   * before the window, where a call can start.
   */
  toolCalls(keys: readonly SessionKey[], window: ExactWindow) {
    const lower = floorMs(window.fromNs);
    const upper = ceilMs(window.toNs);
    const hosts = [...new Set(keys.map((k) => k.host))];
    return `SELECT host, session_id, call_id, class, from_ms, to_ms
FROM (
  SELECT host, session_id, call_id, class,
    greatest(toUnixTimestamp64Milli(started_at), toInt64(toUnixTimestamp(toDateTime(day, 'UTC'))) * 1000) AS from_ms,
    from_ms + toInt64(round(seconds * 1000)) AS to_ms
  FROM events.tool_call_days_scoped(since = ${literal(day(lower - 86_400_000))}, until = ${literal(day(upper - 1))},
    hosts = [${list(hosts)}], days = [], starts_only = false)
  WHERE (host, session_id) IN (${pairs(keys)})
)
WHERE to_ms > from_ms AND to_ms > ${lower} AND from_ms < ${upper}`;
  },

  /** Legion's launch and end of each worker session. The table has no host column. */
  workerEvents(keys: readonly SessionKey[], window: ExactWindow) {
    return `SELECT session, toString(kind) AS event_kind, toUnixTimestamp64Milli(at) AS at_ms, issue_key, toString(role) AS worker_role
FROM events.legion_worker_events_public
WHERE kind IN ('launch', 'end') AND session IN (${list(keys.map((k) => k.sessionId))}) AND at < ${time(ceilMs(window.toNs))}`;
  },

  /** Claim and phase changes of the named issues, from their start. */
  stateChanges(issues: readonly string[], window: ExactWindow) {
    return `SELECT issue_key, toUnixTimestamp64Milli(at) AS at_ms, seq, event
FROM events.legion_state_events_public
WHERE kind = 'change' AND issue_key IN (${list(issues)}) AND at < ${time(ceilMs(window.toNs))}`;
  },

  /**
   * The admission snapshots since the earliest transcript start and the preceding snapshot, each
   * with its waiting list cut to `issues`, and (`prior` 2) each snapshot that names an issue among
   * the rows the read would take without its issue bound: `issuedAdmission` refuses an answer that
   * holds one, so those rows carry no body.
   *
   * The public view applies its visibility rule in PREWHERE, so every condition a reader adds stays
   * in WHERE, and the table's key has no time: a branch that named `event` beside its `kind` and
   * `at` conditions would read every snapshot body in the key range, a cost that grows with the
   * project's history, not with the window. So the window and predecessor branches first find the
   * full sort keys of their rows in a pass that names only key, kind and time columns, and read
   * `event` only through `KEY IN (that pass)`. The primary key turns that set into the granules
   * that hold those rows while the store's `use_index_for_in_with_subqueries_max_values` is 0 (its
   * default) or at least the set's size; every body in a selected granule is read, so memory grows
   * with the store's granule size, the window's length and the read's thread count
   * (`admissionThreads`). The predecessor and the check are bounded below by the last older
   * snapshot's time, which lets a store that keeps time statistics per part skip the older parts.
   * The `max(at)` scalar that finds that time has no lower bound: it reads the narrow `at` column
   * of every older snapshot in the key range. So the key passes, that scalar and the check read
   * narrow columns over the key range, a cost that grows with the project's history: they read no
   * bodies, but no fewer rows.
   */
  admission(
    project: string,
    since: number,
    window: ExactWindow,
    issues: readonly string[],
    pieceEnd?: number
  ) {
    const { view, key, time64, fields, scope } = admissionText(project, issues);
    const until = time(ceilMs(window.toNs));
    const older = `${scope} AND at < ${time(since)}`;
    // With no older snapshot, the bound is the smallest time the column stores: no snapshot is the
    // predecessor, and the check reads every snapshot that names an issue before the window's end,
    // however early it is dated.
    const last = `(SELECT if(count() = 0, ${earliest}, max(at)) FROM ${view} WHERE ${older})`;
    const predecessor = `${older} AND at = ${last}`;
    const issued = `project = ${literal(project)} AND issue_key != '' AND kind = 'admission' AND at < ${until}
  AND at >= ${last}`;
    // The predecessor's key pass breaks a tie on (at, seq) by the rest of the key, so the read
    // names one snapshot every time; the outer LIMIT keeps one of that key's unmerged duplicates.
    return `${admissionRows(project, issues, since, pieceEnd === undefined ? until : time(pieceEnd))}
UNION ALL
SELECT * FROM (
  SELECT ${fields}, toUInt8(1) AS prior
  FROM ${view}
  WHERE ${predecessor}
    AND (${key}) IN (
      SELECT ${key} FROM ${view} WHERE ${predecessor}
      ORDER BY at DESC, seq DESC, deployment DESC, state_id DESC, run DESC LIMIT 1)
  ORDER BY at DESC, seq DESC LIMIT 1
)
UNION ALL
SELECT ${time64}, CAST([], 'Array(String)') AS waiting, toUInt8(2) AS prior
FROM ${view}
WHERE ${issued}
${admissionFormat}`;
  },

  /**
   * The admission read as statements that each read at most `admissionPieceMs` of its window: the
   * first is `admission` with its window rows cut at the first piece's end, and each later one
   * reads the window rows of the next piece alone. The pieces meet end to end, so their rows
   * together are `admission`'s rows.
   */
  admissionReads(
    project: string,
    since: number,
    window: ExactWindow,
    issues: readonly string[]
  ): string[] {
    const until = ceilMs(window.toNs);
    const first = Math.min(until, since + admissionPieceMs);
    const reads = [timeSplitSql.admission(project, since, window, issues, first)];
    for (let from = first; from < until; from += admissionPieceMs) {
      const to = time(Math.min(until, from + admissionPieceMs));
      reads.push(`${admissionRows(project, issues, from, to)}\n${admissionFormat}`);
    }
    return reads;
  },

  /** Observed PR state bounds and independent lifecycle evidence at the source cutoff. */
  pullRequestSpans(
    repository: string,
    numbers: readonly number[],
    window: ExactWindow,
    sourceUntilMs: number
  ) {
    const repo = literal(repository);
    const prs = numbers.map((n) => Math.trunc(n)).join(", ");
    const cutoff = time(sourceUntilMs);
    return `SELECT pr,
  arraySort(arrayFlatten(groupArray(queue))) AS queue,
  arraySort(arrayFlatten(groupArray(active))) AS active,
  max(last_end) AS last_end,
  arraySort(arrayDistinct(arrayFlatten(groupArray(merged_ats)))) AS merged_ats,
  arraySort(arrayDistinct(arrayFlatten(groupArray(close_received_ats)))) AS close_received_ats,
  arraySort(arrayDistinct(arrayFlatten(groupArray(invalid_merge_receipts)))) AS invalid_merge_receipts
FROM (
  SELECT pr,
    groupArrayIf((toUnixTimestamp64Milli(started_at), toUnixTimestamp64Milli(ended_at)),
      state = 'queue' AND ended_at > ${time(floorMs(window.fromNs))}) AS queue,
    groupArray((toUnixTimestamp64Milli(started_at), toUnixTimestamp64Milli(ended_at))) AS active,
    toNullable(toUnixTimestamp64Milli(max(ended_at))) AS last_end,
    [] AS merged_ats, [] AS close_received_ats, [] AS invalid_merge_receipts
  FROM events.pull_request_state_spans(since = ${time(0)}, until = ${cutoff}, repos = ${repo})
  WHERE repo = ${repo} AND pr IN (${prs})
  GROUP BY pr
  UNION ALL
  SELECT pr, [] AS queue, [] AS active, CAST(NULL AS Nullable(Int64)) AS last_end,
    groupArrayIf(assumeNotNull(merge_ms), merged = 'true' AND merge_ms <= receipt) AS merged_ats,
    groupArrayIf(receipt, merged = 'false') AS close_received_ats,
    groupArrayIf(receipt, merged = 'true' AND (isNull(merge_ms) OR merge_ms > receipt)) AS invalid_merge_receipts
  FROM (
    SELECT number AS pr, JSONExtractString(payload, 'merged') AS merged,
      toUnixTimestamp64Milli(parseDateTime64BestEffortOrNull(JSONExtractString(payload, 'merged_at'), 3, 'UTC')) AS merge_ms,
      toUnixTimestamp64Milli(min(received_at)) AS receipt
    FROM events.github_deliveries_public
    WHERE repository = ${repo} AND number IN (${prs}) AND kind = 'pr' AND action = 'closed'
      AND received_at < ${cutoff}
    GROUP BY number, merged, merge_ms, payload
  )
  GROUP BY pr
)
GROUP BY pr`;
  },

  /**
   * Each CI run attempt of the named pull requests, with the bounds the pipeline gives it (R4):
   * its time `attempt_at` (a first attempt's creation, a later one's start) and its
   * `completed_at`, null while it runs. The view takes the attempts whose time is in [since,
   * until) and names each one's pull request (`kind` pull_request covers events pull_request and
   * pull_request_target; a fork's run names pull request 0, which is no pull request's number).
   * `since` is 35 days before the window, GitHub's limit on a run, so every attempt that runs into
   * the window is read.
   */
  ciRuns(repository: string, numbers: readonly number[], window: ExactWindow) {
    return `SELECT run_id, run_attempt, pull_request, toUnixTimestamp64Milli(attempt_at) AS from_ms,
  toUnixTimestamp64Milli(completed_at) AS to_ms
FROM events.repository_ci_runs_public(repository = ${literal(repository)},
  since = ${time(floorMs(window.fromNs) - ciRunLimitMs)}, until = ${time(ceilMs(window.toNs))})
WHERE kind = 'pull_request' AND pull_request IN (${numbers.map((n) => Math.trunc(n)).join(", ")})`;
  },

  /** The pipeline's lost intervals of each issue's sessions. */
  lostIntervals(issues: readonly string[]) {
    return issues
      .map(
        (issue) => `SELECT host, session_id, toUnixTimestamp64Milli(started_at) AS from_ms,
  toUnixTimestamp64Milli(ended_at) AS to_ms, causes
FROM events.session_lost_intervals_public(issue = ${literal(issue)}, session = '')`
      )
      .join("\nUNION ALL\n");
  },

  /**
   * The Dispatch asks each session opened itself (design section 3, person_wait), opened in
   * `between`: from the earliest start of the sessions (a session opens no ask before it starts) to
   * the window's end. The table has no host column; the actor id is the session id.
   */
  askOpenings(keys: readonly SessionKey[], since: number, window: ExactWindow) {
    return `SELECT actor_id AS session_id, JSONExtractString(payload, 'id') AS ask_id, issue_key,
  toUnixTimestamp64Milli(issued_at) AS at_ms
FROM events.dispatch_events_public
WHERE type = 'ask.opened' AND actor_kind = 'session' AND actor_id IN (${list(keys.map((k) => k.sessionId))})
  AND issued_at >= ${time(since)} AND issued_at < ${time(ceilMs(window.toNs))}`;
  },

  /** When each ask of the named issues was open; `to_at` is null while it is open. */
  askCloses(issues: readonly string[]) {
    return `SELECT ask_id, toUnixTimestamp64Milli(from_at) AS from_ms, toUnixTimestamp64Milli(to_at) AS to_ms
FROM events.person_waits_public
WHERE issue_key IN (${list(issues)})`;
  },
};

export type IntervalRow = {
  host: string;
  session_id: string;
  set_version: number;
  classifier_version: string;
  /**
   * The set's facts that touch the window, less those of an uncounted interval; absent when the
   * store has no `facts` column.
   */
  set_facts?: readonly [string, string, number, number, number | boolean][];
  classified_from?: number | null;
  classified_to?: number | null;
  in_window: [string, number, number, string, [string, string, string][]][];
};

/**
 * The reason a session that has no row of the `intervals` read has no set: the read gives one row
 * for each session with an `ok` set, whether or not an interval touches the window. Such a session
 * reads unknown, never `work` 0 (R8).
 */
export const noOkSet = "the store holds no ok R6 set for the session";

export function intervalsFromRow(row: IntervalRow): StateSet {
  const intervals: StateInterval[] = row.in_window.map(([state, from, to, waitKind, targets]) => ({
    state,
    from,
    to,
    waitKind,
    targets: targets.map(([kind, target, callId]) => ({ kind, target, callId })),
  }));
  const { classified_from: from, classified_to: to } = row;
  const classified =
    from === undefined && to === undefined
      ? undefined
      : from == null || to == null
        ? null
        : { from, to };
  const facts: Read<readonly SetFact[]> | null =
    row.classifier_version !== r6Next
      ? null
      : row.set_facts === undefined
        ? { missing: `the store gave no facts column for a ${r6Next} set` }
        : row.set_facts.map(([kind, cls, from, to, matched]) => ({
            kind,
            class: cls,
            from,
            to,
            matched: Boolean(matched),
          }));
  return { classifier: row.classifier_version, classified, intervals, facts };
}

/**
 * One set per session: the row with the largest `version`, whatever the rows' order. A newer set
 * replaces the older one whole, so a session's intervals never mix two sets or two classifiers.
 */
export function newestSets(rows: readonly IntervalRow[]) {
  const newest = new Map<string, IntervalRow>();
  for (const row of rows) {
    const key = JSON.stringify([row.host, row.session_id]);
    const held = newest.get(key);
    if (held === undefined || row.set_version > held.set_version) newest.set(key, row);
  }
  return [...newest.values()];
}

/** One row of the `marks` or `edges` read; `body` is the text the `marks` read keeps. */
export type MessageRow = { at_ms: number; row_role: string; row_kind: string; body?: string };

export function messageFromRow(row: MessageRow): SessionMessage {
  return {
    at: row.at_ms,
    role: row.row_role,
    kind: row.row_kind,
    ...(row.body === undefined ? {} : { text: row.body }),
  };
}

/** A call's newest row: tool, start, failed, the command as the store keeps it (its first 4,000
 * characters), and whether it is 4,000 characters long, so may be cut (`atCut`). */
export type CallRow = {
  call_id: string;
  newest: [string, number, boolean | null, string, boolean];
};

const topicsArgs = z.object({ topics: z.array(z.string()).optional() });
const declareWaitArgs = z.object({
  op: z.literal("declare_wait"),
  waiting_on: z.string().optional(),
  wake_at: z.string(),
});
const writeArgs = z.object({ path: z.string(), content: z.unknown() });
const evalCell = z.object({ code: z.string(), language: z.string().optional() });

function json(text: string): unknown {
  try {
    return JSON.parse(text);
  } catch {
    return undefined;
  }
}

function cutCode(command: string) {
  const key = /"code"\s*:\s*"/.exec(command);
  if (key === null) return "";
  const value = command.slice(key.index + key[0].length);
  return /^(?:[^"\\]|\\.)*/.exec(value)?.[0] ?? value;
}

function cutPath(command: string): string | undefined {
  const token = /\s*("(?:[^"\\]|\\.)*"|[{}[\],:]|[^\s"{}[\],:]+)/y;
  let depth = 0;
  let key: unknown;
  let value = false;
  for (let t = token.exec(command); t !== null; t = token.exec(command)) {
    const v = t[1] ?? "";
    if (depth === 1 && value && v !== ":") {
      if (key === "path") return v.startsWith('"') ? String(json(v)) : undefined;
      value = false;
    }
    if (v === "{" || v === "[") depth++;
    else if (v === "}" || v === "]") depth--;
    else if (depth === 1 && v === ":") value = true;
    else if (depth === 1 && v !== ",") key = json(v);
  }
  return undefined;
}

function envoy(
  timing: Pick<EnvoyCall, "at" | "callId" | "outcome">,
  op: EnvoyCall["op"],
  topics: readonly string[] | null
) {
  return { envoy: { ...timing, op, topics } };
}

function envoyArguments(
  source: string,
  timing: Pick<EnvoyCall, "at" | "callId" | "outcome">,
  op: EnvoyCall["op"],
  content: unknown
) {
  const parsed = topicsArgs.safeParse(typeof content === "string" ? json(content) : content);
  if (!parsed.success) return { unparsed: `${source} arguments do not parse` };
  const topics = parsed.data.topics ?? null;
  if (topics === null && op === "subscribe") return { unparsed: `${source} without topics` };
  return envoy(timing, op, topics);
}

/**
 * Decode a retained tool call. An eval with a known operation may already have acted before
 * raising. Retained text that names a call but cannot supply its arguments is unparsed.
 * An unnamed truncated eval or write keeps its cut note.
 */
export function callFromRow(
  row: CallRow
):
  | { envoy: EnvoyCall }
  | { declared: DeclaredWait }
  | { cut: CutCall }
  | { unparsed: string }
  | null {
  const [tool, at, isError, command, atCut] = row.newest;
  // R6 can cite these call starts for a direct target. They supply no subscription result here.
  if (directEnvoyTools.includes(tool)) return null;
  if (isError === true && tool !== "eval") return null;
  const timing = {
    at,
    callId: row.call_id,
    outcome: isError === false ? ("ok" as const) : ("unknown" as const),
  };
  if (atCut && json(command) === undefined) {
    const unparsed = { unparsed: `${tool} command cut at 4,000 characters` };
    if (tool === "write") {
      const path = cutPath(command);
      if (path !== undefined) return /^xd:\/\/envoy_(?:un)?subscribe$/.test(path) ? unparsed : null;
      return subscriptionAddress.test(command) ? unparsed : { cut: { at, tool: "write" } };
    }
    if (tool === "eval")
      return envoyName(cutCode(command)) ? unparsed : { cut: { at, tool: "eval" } };
    if (tool === "legion") return command.includes('"declare_wait"') ? unparsed : null;
    return unparsed;
  }
  if (tool === "legion") {
    const args = declareWaitArgs.safeParse(json(command));
    if (!args.success)
      return command.includes('"declare_wait"') ? { unparsed: "legion declare_wait" } : null;
    const wakeAtNs = parseInstant(args.data.wake_at);
    if (typeof wakeAtNs !== "bigint")
      return { unparsed: `legion declare_wait wake_at: ${wakeAtNs.missing}` };
    return { declared: { ...timing, wakeAtNs, text: args.data.waiting_on ?? "" } };
  }
  if (tool === "envoy_subscribe" || tool === "envoy_unsubscribe")
    return envoyArguments(
      tool,
      timing,
      tool === "envoy_subscribe" ? "subscribe" : "unsubscribe",
      command
    );
  if (tool === "write") {
    const args = writeArgs.safeParse(json(command));
    if (!args.success)
      return subscriptionAddress.test(command)
        ? { unparsed: "write arguments do not parse" }
        : null;
    const op =
      args.data.path === "xd://envoy_subscribe"
        ? "subscribe"
        : args.data.path === "xd://envoy_unsubscribe"
          ? "unsubscribe"
          : null;
    if (op === null) return null;
    return envoyArguments(`write envoy_${op}`, timing, op, args.data.content);
  }
  if (tool === "eval") {
    const cell = evalCell.safeParse(json(command));
    if (!cell.success) return { unparsed: "eval arguments do not parse" };
    const answer = readEvalCell(cell.data.code, cell.data.language);
    if (answer === null) return null;
    if ("refused" in answer) {
      const reason = reasons[answer.refused];
      return { unparsed: isError ? `eval cell raised: ${reason}` : reason };
    }
    return envoy(timing, answer.op, answer.topics);
  }
  return null;
}

/** Decoded calls and the individual events whose retained text could not establish an action. */
export type SessionCalls = {
  envoyCalls: EnvoyCall[];
  declaredWaits: DeclaredWait[];
  cutCalls: CutCall[];
  unparsed: UnparsedCall[];
};

/** Decode session calls in time and call ID order. */
export function sessionCalls(rows: readonly CallRow[]): SessionCalls {
  const envoyCalls: EnvoyCall[] = [];
  const declaredWaits: DeclaredWait[] = [];
  const cutCalls: CutCall[] = [];
  const unparsed: UnparsedCall[] = [];
  const ordered = [...rows].sort(
    (a, b) =>
      a.newest[1] - b.newest[1] || (a.call_id < b.call_id ? -1 : Number(a.call_id > b.call_id))
  );
  for (const row of ordered) {
    const call = callFromRow(row);
    if (call === null) continue;
    if ("envoy" in call) envoyCalls.push(call.envoy);
    else if ("declared" in call) declaredWaits.push(call.declared);
    else if ("cut" in call) cutCalls.push(call.cut);
    else
      unparsed.push({
        at: row.newest[1],
        callId: row.call_id,
        reason: call.unparsed,
        input: row.newest[0] === "legion" ? "declaredWaits" : "envoyCalls",
      });
  }
  return { envoyCalls, declaredWaits, cutCalls, unparsed };
}

export type JobRow = { launch_call: string; at_ms: number; job: string };

export function jobFromRow(row: JobRow): BackgroundJob | UndecodableJob {
  return row.job === ""
    ? { undecodable: { callId: row.launch_call, at: row.at_ms } }
    : { job: row.job, callId: row.launch_call, at: row.at_ms };
}

/** One row of the pipeline's call records: a call's time inside one UTC day. */
export type ToolCall = { callId: string; class: string; from: number; to: number };
export type ToolCallRow = {
  host: string;
  session_id: string;
  call_id: string;
  class: string;
  from_ms: number;
  to_ms: number;
};

export function toolCallFromRow(row: ToolCallRow): ToolCall {
  return { callId: row.call_id, class: row.class, from: row.from_ms, to: row.to_ms };
}

export type PullRequestSpanRow = {
  pr: number;
  queue: readonly [number, number][];
  active: readonly [number, number][];
  last_end: number | null;
  merged_ats: readonly number[];
  close_received_ats: readonly number[];
  invalid_merge_receipts: readonly number[];
  /** Only an independent source of close occurrence supplies this field. */
  close_ats?: readonly number[];
};
/** One row of the `ciRuns` read: the attempt's pull request and the pipeline's bounds. */
export type CiRunRow = {
  run_id: number;
  run_attempt: number;
  pull_request: number;
  from_ms: number;
  to_ms: number | null;
};

function observedSpans(rows: readonly [number, number][]) {
  const spans: Span[] = [];
  for (const [from, to] of [...rows].sort((a, b) => a[0] - b[0])) {
    if (to <= from || !validInstant(from) || !validInstant(to)) continue;
    const previous = spans.at(-1);
    if (previous !== undefined && previous.to >= from) previous.to = Math.max(previous.to, to);
    else spans.push({ from, to });
  }
  return spans;
}

function validInstant(ms: number) {
  return Number.isSafeInteger(ms) && BigInt(Math.abs(ms)) * 1_000_000n < OPEN;
}

/** PR state is independent of CI attempts and receipt time is independent of occurrence time. */
export function pullRequestFacts(
  spans: readonly PullRequestSpanRow[],
  runs: readonly CiRunRow[]
): Map<number, PullRequestFacts> {
  const attempts = new Map<number, NonNullable<PullRequestFacts["ci"]>[number][]>();
  for (const run of runs) {
    const rows = attempts.get(run.pull_request) ?? [];
    rows.push({
      from: run.from_ms,
      to: Math.min(run.to_ms ?? Number.MAX_SAFE_INTEGER, run.from_ms + ciRunLimitMs),
      key: `run ${run.run_id} attempt ${run.run_attempt}`,
    });
    attempts.set(run.pull_request, rows);
  }
  const facts = new Map<number, PullRequestFacts>();
  for (const row of spans) {
    const queue = observedSpans(row.queue);
    const active = observedSpans(row.active);
    const merges = [...new Set(row.merged_ats.filter(validInstant))].sort((a, b) => a - b);
    const firstMerge = merges[0] ?? null;
    const conflict =
      firstMerge !== null && (merges.length > 1 || active.some((span) => span.to > firstMerge));
    const invalidSpan = [...row.active, ...row.queue].find(
      ([from, to]) => !validInstant(from) || !validInstant(to) || from >= to
    );
    const invalidMerge =
      row.invalid_merge_receipts.length > 0 || row.merged_ats.some((at) => !validInstant(at));
    const corruptAt = invalidMerge
      ? Number.NEGATIVE_INFINITY
      : invalidSpan !== undefined
        ? validInstant(invalidSpan[0])
          ? invalidSpan[0]
          : Number.NEGATIVE_INFINITY
        : row.last_end !== null && !validInstant(row.last_end)
          ? Number.NEGATIVE_INFINITY
          : null;
    const corruptFirst =
      corruptAt !== null && (!conflict || firstMerge === null || corruptAt < firstMerge);
    const key = `pull request ${row.pr}`;
    const stateGap = corruptFirst
      ? {
          at: corruptAt,
          source: { input: "pullRequests" as const, key, defect: "corrupt" as const },
          reason: invalidMerge
            ? `${key} has an unreadable merge occurrence`
            : `${key} has unreadable state bounds`,
        }
      : conflict
        ? {
            at: firstMerge,
            source: { input: "pullRequests" as const, key, defect: "conflict" as const },
            reason: `${key} has conflicting merge and state evidence`,
          }
        : null;
    facts.set(row.pr, {
      queue,
      active,
      ci: attempts.get(row.pr) ?? [],
      mergedAt: stateGap === null ? firstMerge : null,
      subscriptionCloses: [...new Set(row.close_ats ?? [])].sort((a, b) => a - b),
      closeReceipts: [...new Set(row.close_received_ats)].sort((a, b) => a - b),
      stateGap,
    });
  }
  return facts;
}

/** A whole number as the store sends one: a JSON number, or a string of digits for a 64-bit one. */
function wholeNumber(value: unknown) {
  const n =
    typeof value === "number"
      ? value
      : typeof value === "string" && /^-?\d+$/.test(value)
        ? Number(value)
        : Number.NaN;
  return Number.isSafeInteger(n) ? n : undefined;
}

/**
 * One row of an admission statement, `[at_ms, seq, waiting, prior]` (`JSONCompactEachRow`), with
 * the checks the refresh's other rows get from their schemas: whole numbers in the safe range, a
 * list of strings, and a whole number or a boolean for `prior`. Checked by hand, because a schema
 * check of each row was a large part of Activity's time on a long window.
 */
export function admissionRow(raw: unknown): AdmissionRow {
  if (Array.isArray(raw) && raw.length === 4) {
    const [at, seq, waiting, prior] = raw as unknown[];
    const at_ms = wholeNumber(at);
    const n = wholeNumber(seq);
    const flag = typeof prior === "boolean" ? prior : wholeNumber(prior);
    if (
      at_ms !== undefined &&
      n !== undefined &&
      flag !== undefined &&
      Array.isArray(waiting) &&
      waiting.every((issue) => typeof issue === "string")
    )
      return { at_ms, seq: n, waiting, prior: flag };
  }
  throw new Error("The activity store returned an invalid Experiment time split admission row.");
}

export type AdmissionRow = {
  at_ms: number;
  seq: number;
  waiting: string[];
  prior?: number | boolean;
};

/** For each issue, the spans in which Legion's admission snapshots list it as waiting. */
export function admissionWaiting(rows: readonly AdmissionRow[]) {
  const spans = new Map<string, Span[]>();
  const sorted = [...rows].sort((a, b) => a.at_ms - b.at_ms || a.seq - b.seq);
  sorted.forEach((row, i) => {
    const to = sorted[i + 1]?.at_ms ?? Number.MAX_SAFE_INTEGER;
    for (const issue of row.waiting) {
      const list = spans.get(issue) ?? [];
      const last = list.at(-1);
      if (last !== undefined && last.to === row.at_ms) last.to = to;
      else list.push({ from: row.at_ms, to });
      spans.set(issue, list);
    }
  });
  return spans;
}

export type StateChangeRow = { issue_key: string; at_ms: number; seq: number; event: string };

const changeEvent = z.object({
  changes: z.array(
    z.object({ field: z.string(), role: z.unknown().optional(), new: z.unknown().optional() })
  ),
});

/** Claim and phase changes and unreadable events, keyed by issue. */
export function issueStates(rows: readonly StateChangeRow[]) {
  const states = new Map<
    string,
    {
      claims: LegionRecords["claims"][number][];
      phases: LegionRecords["phases"][number][];
      corrupt: LegionRecords["corrupt"][number][];
    }
  >();
  for (const row of [...rows].sort((a, b) => a.at_ms - b.at_ms || a.seq - b.seq)) {
    const state = states.get(row.issue_key) ?? { claims: [], phases: [], corrupt: [] };
    const event = changeEvent.safeParse(json(row.event));
    const changes = event.success ? event.data.changes : null;
    if (
      changes === null ||
      changes.some(
        (c) =>
          (c.field === "claim" && (typeof c.role !== "string" || typeof c.new !== "string")) ||
          (c.field === "phase" && typeof c.new !== "string")
      )
    )
      state.corrupt.push({ at: row.at_ms, seq: row.seq });
    else
      for (const c of changes) {
        if (c.field === "claim" && typeof c.role === "string" && typeof c.new === "string")
          state.claims.push({ at: row.at_ms, role: c.role, claim: c.new });
        if (c.field === "phase" && typeof c.new === "string")
          state.phases.push({ at: row.at_ms, phase: c.new });
      }
    states.set(row.issue_key, state);
  }
  return states;
}

export type WorkerEventRow = {
  session: string;
  event_kind: string;
  at_ms: number;
  issue_key: string;
  worker_role: string;
};

/** A worker's issue and role from its newest launch, and its launches and ends. */
export function workerLifecycle(rows: readonly WorkerEventRow[]) {
  const sorted = [...rows].sort((a, b) => a.at_ms - b.at_ms);
  const launch = sorted.filter((r) => r.event_kind === "launch").at(-1);
  if (launch === undefined) return undefined;
  return {
    issue: launch.issue_key,
    role: launch.worker_role,
    lifecycle: sorted.map((r) => ({
      at: r.at_ms,
      kind: r.event_kind === "end" ? ("end" as const) : ("launch" as const),
    })),
  };
}

export type LostIntervalRow = {
  host: string;
  session_id: string;
  from_ms: number;
  to_ms: number | null;
  causes: string[];
};

export function lostIntervalFromRow(row: LostIntervalRow): LostInterval {
  return { from: row.from_ms, to: row.to_ms ?? Number.MAX_SAFE_INTEGER, causes: row.causes };
}

export type AskOpeningRow = {
  session_id: string;
  ask_id: string;
  issue_key: string;
  at_ms: number;
};
export type AskCloseRow = { ask_id: string; from_ms: number; to_ms: number | null };

/** The witnessed open portions and applicable gaps of each session's own asks. */
export function askSpans(openings: readonly AskOpeningRow[], closes: readonly AskCloseRow[]) {
  const byAsk = new Map<string, Map<string, Span>>();
  for (const close of closes) {
    const spans = byAsk.get(close.ask_id) ?? new Map<string, Span>();
    const span = { from: close.from_ms, to: close.to_ms ?? Number.MAX_SAFE_INTEGER };
    spans.set(JSON.stringify([span.from, span.to]), span);
    byAsk.set(close.ask_id, spans);
  }
  const asks = new Map<string, (AskSpan | AskGap)[]>();
  for (const opening of openings) {
    const askId = opening.ask_id;
    const entries = asks.get(opening.session_id) ?? [];
    const spans = [...(byAsk.get(askId)?.values() ?? [])];
    const first = spans[0];
    if (first === undefined) entries.push({ askId, at: opening.at_ms, defect: "absent" });
    else if (spans.length === 1) entries.push({ askId, ...first });
    else {
      const sameOpening = spans.every(({ from }) => from === first.from);
      const at = sameOpening
        ? Math.min(...spans.map(({ to }) => to))
        : Math.min(...spans.map(({ from }) => from));
      if (sameOpening && at > first.from) entries.push({ askId, from: first.from, to: at });
      entries.push({ askId, at, defect: "conflict" });
    }
    asks.set(opening.session_id, entries);
  }
  return asks;
}

/**
 * The words that refuse an admission answer holding a snapshot that names an issue (`prior` 2), or
 * null: T1 cannot tell where such a snapshot falls in the project's admission sequence.
 */
export function issuedAdmission(
  project: string,
  rows: readonly { prior?: number | boolean }[]
): string | null {
  return rows.some(({ prior }) => prior === 2)
    ? `A Legion admission snapshot of project ${project} names an issue. T1 reads only admission snapshots with no issue, so this project's admission is unknown.`
    : null;
}
