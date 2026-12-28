import { z } from "zod";
import {
  type BackgroundJob,
  type CutCall,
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
} from "../model/time-split";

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
  return `fromUnixTimestamp64Milli(toInt64(${Math.trunc(ms)}), 'UTC')`;
}

/**
 * The pipeline keeps a call's first 4,000 characters (agent-infra transcript_store/parsers.py:18,
 * MAX_ARGS_CHARS), so a stored command is never longer, and one that long may be cut.
 */
const keptChars = 4000;
/**
 * A write's arguments that start with its path: the pipeline writes them as compact JSON in the
 * call's own key order. The `calls` read keeps a cut write that does not start so, and
 * `callFromRow` reads a cut write's path wherever its partial JSON gives it whole.
 */
const pathFirst = /^\{\s*"path"\s*:\s*("(?:[^"\\]|\\.)*")/;
/** An Envoy call's name, as the `calls` read finds it; a cut command that holds it is unparsed. */
const envoyName = /envoy_(?:un)?subscribe/;
/** The address a write subscribes or unsubscribes through. */
const subscriptionAddress = /xd:\/\/envoy_(?:un)?subscribe\b/;

/**
 * GitHub's limit on a workflow run's time, 35 days: an attempt that runs in the window began at
 * most this long before it (reviewer round 3, finding 3).
 */
const ciRunLimit = 35 * 86_400_000;

function day(ms: number) {
  return new Date(ms).toISOString().slice(0, 10);
}

const counted = "x.clock = 'whole' AND x.counted = 1 AND x.ended_at > x.started_at";

/**
 * Each statement reads by session key (or by issue or repository where the table has no session),
 * so its size grows with the batch, not with the store.
 */
export const timeSplitSql = {
  /** 1 when `events.session_state_sets` has the `facts` column of R6 `r6-2026-12-28.1`, else 0. */
  factsColumn() {
    return `SELECT count() AS n FROM system.columns
WHERE database = 'events' AND table = 'session_state_sets' AND name = 'facts'`;
  },

  /**
   * The newest `ok` R6 result per session: its counted intervals that touch the window and, when the
   * store has the column, its facts that touch the window. By the capture lead's decision 3 (envoy
   * fa8174fe), each fact is matched against every `whole` interval of its set, counted or not, and
   * an uncounted interval goes with its facts: the read gives the facts of the counted `whole`
   * intervals, matched, and the facts that no `whole` interval has, unmatched. Only a broken
   * contract gives an unmatched fact.
   */
  intervals(keys: readonly SessionKey[], window: Span, withFacts = false) {
    const sameSpan = "x.started_at = f.started_at AND x.ended_at = f.ended_at";
    const facts = withFacts
      ? `,
  arrayMap(f -> (toString(f.kind), toString(f.class), toUnixTimestamp64Milli(f.started_at),
      toUnixTimestamp64Milli(f.ended_at), arrayExists(x -> ${sameSpan}, whole_intervals)),
    arrayFilter(f -> f.ended_at > ${time(window.from)} AND f.started_at < ${time(window.to)}
      AND (arrayExists(x -> ${sameSpan}, kept) OR NOT arrayExists(x -> ${sameSpan}, whole_intervals)),
      facts)) AS set_facts`
      : "";
    return `SELECT host, session_id, set_version, toString(classifier) AS classifier_version,
  if(empty(kept), NULL, toUnixTimestamp64Milli(arrayMin(x -> x.started_at, kept))) AS classified_from,
  if(empty(kept), NULL, toUnixTimestamp64Milli(arrayMax(x -> x.ended_at, kept))) AS classified_to,
  arrayMap(x -> (toString(x.state), toUnixTimestamp64Milli(x.started_at), toUnixTimestamp64Milli(x.ended_at),
      toString(x.wait_kind), arrayMap(t -> (toString(t.kind), t.target, t.call_id), x.wait_targets)),
    arrayFilter(x -> x.ended_at > ${time(window.from)} AND x.started_at < ${time(window.to)}, kept)) AS in_window${facts}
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
   * Every assistant error row with its whole text, which the capture's rule reads whole (finding
   * 4(a): a refusal marker can sit past any cut), and every relaunch turn with its first 300
   * characters, enough for its opening words.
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
   * Envoy subscription calls and Legion \`declare_wait\` calls. A call's revision is its row with the
   * largest \`(batch, rev)\` among all of the call's rows; the tool, command and start filters apply
   * to that row only, since a filter applied first would bring back an older revision that matched.
   * The inner read finds that row's \`(batch, rev)\` from the key columns alone, and a call is kept
   * only when the row that passes the filters is that one. The store holds a command's first 4,000
   * characters, and the row says whether it is that long, so may be cut. The architect's option 3
   * also needs each cut \`eval\` cell, and each cut \`write\` whose kept text does not start with its
   * path, that names no Envoy call. \`transcripts.calls\` is a view that refuses PREWHERE, so this reads
   * \`tool_calls\`.
   */
  calls(keys: readonly SessionKey[]) {
    const sessions = `(host, session_id) IN (${pairs(keys)})`;
    const cut = `lengthUTF8(ifNull(command, '')) >= ${keptChars}`;
    return `SELECT host, session_id, call_id,
  any(tuple(toString(tool), toUnixTimestamp64Milli(assumeNotNull(started_at)), ifNull(is_error, false),
    substringUTF8(ifNull(command, ''), 1, ${keptChars}), toBool(${cut}))) AS newest
FROM transcripts.tool_calls
PREWHERE ${sessions}
  AND tool IN ('write', 'eval', 'envoy_subscribe', 'envoy_unsubscribe', 'legion')
WHERE started_at IS NOT NULL AND (
  (tool = 'legion' AND position(command, 'declare_wait') > 0)
  OR tool IN ('envoy_subscribe', 'envoy_unsubscribe')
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

  /**
   * The call that started each background job, from 12 hours before the window: a worker's
   * transcript runs on for a day, and the time filter keeps the result text of later calls unread.
   */
  jobs(keys: readonly SessionKey[], window: Span) {
    return `SELECT host, session_id, tool_call_id AS launch_call, toUnixTimestamp64Milli(assumeNotNull(ts)) AS at_ms,
  extract(text, 'Backgrounded as job (bg_[0-9]+)') AS job
FROM transcripts.messages
PREWHERE (host, session_id) IN (${pairs(keys)}) AND kind = 'tool_result'
  AND ts >= ${time(window.from - 12 * 3_600_000)} AND ts < ${time(window.to)}
WHERE tool_call_id IS NOT NULL AND position(text, 'Backgrounded as job') > 0`;
  },

  /** The pipeline's class of each named call. */
  callClasses(keys: readonly SessionKey[], callIds: readonly string[], window: Span) {
    const hosts = [...new Set(keys.map((k) => k.host))];
    return `SELECT host, session_id, call_id, any(class) AS call_class
FROM events.tool_call_days_scoped(since = ${literal(day(window.from - 86_400_000))}, until = ${literal(day(window.to))},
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
  toolCalls(keys: readonly SessionKey[], window: Span) {
    const hosts = [...new Set(keys.map((k) => k.host))];
    return `SELECT host, session_id, call_id, class, from_ms, to_ms
FROM (
  SELECT host, session_id, call_id, class,
    greatest(toUnixTimestamp64Milli(started_at), toInt64(toUnixTimestamp(toDateTime(day, 'UTC'))) * 1000) AS from_ms,
    from_ms + toInt64(round(seconds * 1000)) AS to_ms
  FROM events.tool_call_days_scoped(since = ${literal(day(window.from - 86_400_000))}, until = ${literal(day(window.to - 1))},
    hosts = [${list(hosts)}], days = [], starts_only = false)
  WHERE (host, session_id) IN (${pairs(keys)})
)
WHERE to_ms > from_ms AND to_ms > ${Math.trunc(window.from)} AND from_ms < ${Math.trunc(window.to)}`;
  },

  /** Legion's launch and end of each worker session. The table has no host column. */
  workerEvents(keys: readonly SessionKey[], window: Span) {
    return `SELECT session, toString(kind) AS event_kind, toUnixTimestamp64Milli(at) AS at_ms, issue_key, toString(role) AS worker_role
FROM events.legion_worker_events_public
WHERE kind IN ('launch', 'end') AND session IN (${list(keys.map((k) => k.sessionId))}) AND at < ${time(window.to)}`;
  },

  /** Claim and phase changes of the named issues, from their start. */
  stateChanges(issues: readonly string[], window: Span) {
    return `SELECT issue_key, toUnixTimestamp64Milli(at) AS at_ms, seq, event
FROM events.legion_state_events_public
WHERE kind = 'change' AND issue_key IN (${list(issues)}) AND at < ${time(window.to)}`;
  },

  /** Legion's admission snapshots: which issues wait for a slot. */
  admission(project: string, window: Span) {
    return `SELECT toUnixTimestamp64Milli(at) AS at_ms, seq,
  JSONExtract(event, 'admission', 'waiting', 'Array(String)') AS waiting
FROM events.legion_state_events_public
WHERE project = ${literal(project)} AND kind = 'admission'
  AND at >= ${time(window.from - 6 * 3_600_000)} AND at < ${time(window.to)}`;
  },

  /**
   * The merge-queue stays and the close of each named pull request, from the pipeline's state
   * spans (R4), with no lower time bound so that a stay or a close long before the window is read:
   * the queue stays still open at the window's start or later, and the end of the pull request's
   * last span. The view runs an open pull request's spans to the read's end, the earlier of
   * `until` and its own clock, and stops a closed one's at its close. Its clock is not this
   * statement's (28 ms later in a read of 28 Dec), so `open` takes an end within the second
   * before the read's end as the read's end. The view lacks nothing the module takes, so the
   * GitHub deliveries are not read. A pull request the view does not hold gives no row.
   */
  pullRequestSpans(repository: string, numbers: readonly number[], window: Span) {
    return `SELECT pr,
  arraySort(groupArrayIf((toUnixTimestamp64Milli(started_at), toUnixTimestamp64Milli(ended_at)),
    state = 'queue' AND ended_at > ${time(window.from)})) AS queue,
  toUnixTimestamp64Milli(max(ended_at)) AS last_end,
  max(ended_at) >= least(${time(window.to)}, now64(3, 'UTC') - toIntervalSecond(1)) AS open
FROM events.pull_request_state_spans(since = ${time(0)}, until = ${time(window.to)}, repos = ${literal(repository)})
WHERE repo = ${literal(repository)} AND pr IN (${numbers.map((n) => Math.trunc(n)).join(", ")})
GROUP BY pr`;
  },

  /**
   * Each CI run attempt of the named pull requests, with the bounds the pipeline gives it (R4):
   * its time `attempt_at` (a first attempt's creation, a later one's start) and its
   * `completed_at`, null while it runs. The view takes the attempts whose time is in [since,
   * until) and names each one's pull request (`kind` pull_request covers events pull_request and
   * pull_request_target; a fork's run names pull request 0, which is no pull request's number).
   * `since` is 35 days before the window, GitHub's limit on a run, so every attempt that runs into
   * the window is read (reviewer round 3, finding 3).
   */
  ciRuns(repository: string, numbers: readonly number[], window: Span) {
    return `SELECT run_id, run_attempt, pull_request, toUnixTimestamp64Milli(attempt_at) AS from_ms,
  toUnixTimestamp64Milli(completed_at) AS to_ms
FROM events.repository_ci_runs_public(repository = ${literal(repository)},
  since = ${time(window.from - ciRunLimit)}, until = ${time(window.to)})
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
  askOpenings(keys: readonly SessionKey[], between: Span) {
    return `SELECT actor_id AS session_id, JSONExtractString(payload, 'id') AS ask_id, issue_key,
  toUnixTimestamp64Milli(issued_at) AS at_ms
FROM events.dispatch_events_public
WHERE type = 'ask.opened' AND actor_kind = 'session' AND actor_id IN (${list(keys.map((k) => k.sessionId))})
  AND issued_at >= ${time(between.from)} AND issued_at < ${time(between.to)}`;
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
   * The set's facts that touch the window, less those of an uncounted interval (decision 3); absent
   * when the store has no `facts` column.
   */
  set_facts?: readonly [string, string, number, number, number | boolean][];
  classified_from: number | null;
  classified_to: number | null;
  in_window: [string, number, number, string, [string, string, string][]][];
};

/**
 * The reason a session that has no row of the `intervals` read has no set: the read gives one row
 * for each session with an `ok` set, whether or not an interval touches the window. Such a session
 * reads unknown, never `work` 0 (R8, round 1's N10).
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
  const classified =
    row.classified_from === null || row.classified_to === null
      ? undefined
      : { from: row.classified_from, to: row.classified_to };
  // Old sets read facts = [] from the column's default, which means nothing: key on the classifier.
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
export type CallRow = { call_id: string; newest: [string, number, boolean, string, boolean] };

const topicsArgs = z.object({ topics: z.array(z.string()).optional() });
const declareWaitArgs = z.object({
  op: z.literal("declare_wait"),
  waiting_on: z.string().optional(),
  wake_at: z.string(),
});
const writeArgs = z.object({ path: z.string(), content: z.unknown() });
const evalCell = z.object({ code: z.string(), language: z.string().optional() });
/** The only form Legion's `declare_wait` accepts: `time.Parse(time.RFC3339, …)`, so an offset. */
const rfc3339 = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:\d{2})$/;
const stringItem = String.raw`(?:'[^'\\\n]*'|"[^"\\\n]*")`;
const stringList = new RegExp(String.raw`^\s*(?:${stringItem}(?:\s*,\s*${stringItem})*\s*,?)?\s*$`);
/** A `topics` argument written as a list: `{'topics': [...]}`, `{topics: [...]}` or `dict(topics=[...])`. */
const topicsArgument =
  /^\s*(?:\{\s*(?:'topics'|"topics"|topics)\s*:\s*\[([^\]]*)\]\s*,?\s*\}|dict\(\s*topics\s*=\s*\[([^\]]*)\]\s*,?\s*\))\s*$/;
const noArgument = /^\s*(?:\{\s*\}|dict\(\s*\))?\s*$/;
const notifications = "notifications.";

function json(text: string): unknown {
  try {
    return JSON.parse(text);
  } catch {
    return undefined;
  }
}

/**
 * The code of an eval cell whose JSON the pipeline cut: the `code` field's value to its close or to
 * the cut; empty when the kept text holds no code field (brief-reviewfix2 C). An unescaped `"code"`
 * cannot occur inside a JSON string, so the first one is the key. The value stays JSON-escaped: the
 * pipeline's JSON escapes only quotes, backslashes and control characters, none of which is in a
 * call name, so the escaped value names a call exactly when the code does.
 */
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

/**
 * Every Envoy call leaves through here, so subscribe and unsubscribe give topics in one form:
 * without the `notifications.` prefix, which Envoy accepts and drops.
 */
function envoy(at: number, op: EnvoyCall["op"], topics: readonly string[] | null) {
  const short = topics?.map((t) =>
    t.startsWith(notifications) ? t.slice(notifications.length) : t
  );
  return { envoy: { at, op, topics: short ?? null } };
}

/**
 * A native call's or a write's arguments. Topics left out name none, which for an unsubscribe
 * removes every topic, as the tool does; arguments that do not parse remove nothing.
 */
function envoyArguments(source: string, at: number, op: EnvoyCall["op"], content: unknown) {
  const parsed = topicsArgs.safeParse(typeof content === "string" ? json(content) : content);
  if (!parsed.success) return { unparsed: `${source} arguments do not parse` };
  const topics = parsed.data.topics ?? null;
  if (topics === null && op === "subscribe") return { unparsed: `${source} without topics` };
  return envoy(at, op, topics);
}

type Lexed = {
  code: string;
  js: boolean;
  text: [number, number][];
  hidden: { from: number; to: number; where: string }[];
};

const regexBefore = new Set(["", ..."(,=:[!&|?{;+-*%<>~^"]);

function hideRest(lex: Lexed, from: number, where: string) {
  lex.text.push([from, lex.code.length]);
  lex.hidden.push({ from, to: lex.code.length, where });
  return lex.code.length;
}

function regexEnd(code: string, from: number) {
  let inClass = false;
  for (let k = from + 1; k < code.length && code.charAt(k) !== "\n"; k++) {
    const d = code.charAt(k);
    if (d === "\\") k++;
    else if (d === "[") inClass = true;
    else if (d === "]") inClass = false;
    else if (d === "/" && !inClass) {
      let end = k + 1;
      while (/[a-z]/i.test(code.charAt(end))) end++;
      return end;
    }
  }
  return -1;
}

function formatSpec(lex: Lexed, from: number): number {
  for (let i = from; i < lex.code.length; i++) {
    if (lex.code.charAt(i) === "}") return i;
    if (lex.code.charAt(i) === "{") i = scanCode(lex, i + 1, true);
  }
  return lex.code.length;
}

function stringLiteral(lex: Lexed, from: number): number {
  const { code, js } = lex;
  const c = code.charAt(from);
  const quote = !js && code.startsWith(c.repeat(3), from) ? c.repeat(3) : c;
  const braces = js
    ? c === "`"
    : /(?:^|\W)(?:[fFtT][rR]?|[rR][fFtT])$/.test(code.slice(Math.max(0, from - 3), from));
  let first = -1;
  let end = from + quote.length;
  while (end < code.length && !code.startsWith(quote, end)) {
    const d = code.charAt(end);
    if (d === "\\") end += braces && !js && code.charAt(end + 1) === "{" ? 1 : 2;
    else if ((quote === "'" || quote === '"') && d === "\n") break;
    else if (braces && !js && code.startsWith("{{", end)) end += 2;
    else if (braces && (js ? code.startsWith("${", end) : d === "{")) {
      if (first < 0) first = end;
      end = scanCode(lex, end + (js ? 2 : 1), true) + 1;
    } else end++;
  }
  if (!code.startsWith(quote, end)) return hideRest(lex, from, "in a string that does not close");
  const close = end + quote.length;
  lex.text.push([from, close]);
  if (first >= 0) lex.hidden.push({ from: first, to: close, where: "in a string's interpolation" });
  return close;
}

function scanCode(lex: Lexed, from: number, field: boolean): number {
  const { code, js } = lex;
  let depth = 0;
  let prev = "";
  for (let i = from; i < code.length; ) {
    const c = code.charAt(i);
    if (js ? code.startsWith("//", i) : c === "#") {
      const end = code.indexOf("\n", i);
      lex.text.push([i, end < 0 ? code.length : end]);
      i = end < 0 ? code.length : end;
    } else if (js && code.startsWith("/*", i)) {
      const end = code.indexOf("*/", i + 2);
      if (end < 0) return hideRest(lex, i, "in a comment that does not close");
      lex.text.push([i, end + 2]);
      i = end + 2;
    } else if (js && c === "/") {
      const end = regexBefore.has(prev) ? regexEnd(code, i) : -1;
      if (end < 0) return hideRest(lex, i, "after a slash that may start a regex");
      lex.text.push([i, end]);
      lex.hidden.push({ from: i, to: end, where: "in a regex" });
      prev = "literal";
      i = end;
    } else if (c === "'" || c === '"' || (js && c === "`")) {
      i = stringLiteral(lex, i);
      prev = "literal";
    } else if (field && depth === 0 && (c === "}" || (!js && c === ":"))) {
      return c === "}" ? i : formatSpec(lex, i + 1);
    } else {
      if ("([{".includes(c)) depth++;
      else if (")]}".includes(c)) depth--;
      if (!/\s/.test(c))
        prev = /[\w$]/.test(c) || ("+-".includes(c) && code.charAt(i - 1) === c) ? "word" : c;
      i++;
    }
  }
  return code.length;
}

function codeOnly(code: string, js: boolean) {
  const lex: Lexed = { code, js, text: [], hidden: [] };
  scanCode(lex, 0, false);
  const bare = code.split("");
  for (const [from, to] of lex.text)
    for (let k = from; k < to; k++) if (bare[k] !== "\n") bare[k] = " ";
  return { bare: bare.join(""), hidden: lex.hidden };
}

function callArguments(code: string, bare: string, name: string): string[] | null {
  const found: string[] = [];
  for (const call of bare.matchAll(new RegExp(String.raw`\b${name}\s*\(`, "g"))) {
    const start = call.index + call[0].length;
    let depth = 1;
    let i = start;
    for (; i < bare.length && depth > 0; i++) {
      const c = bare.charAt(i);
      if ("([{".includes(c)) depth++;
      else if (")]}".includes(c)) depth--;
    }
    if (depth > 0) return null;
    found.push(code.slice(start, i - 1));
  }
  return found;
}

/**
 * The topics an `envoy_subscribe(...)` or `envoy_unsubscribe(...)` argument writes as a list of
 * string literals: null when it names none, undefined when it names them any other way (a
 * variable, a built string), which the records do not give.
 */
function literalTopics(argument: string): string[] | null | undefined {
  if (noArgument.test(argument)) return null;
  const list = topicsArgument.exec(argument);
  const items = list?.[1] ?? list?.[2];
  if (items === undefined || !stringList.test(items)) return undefined;
  return [...items.matchAll(/'([^']*)'|"([^"]*)"/g)].map((m) => m[1] ?? m[2] ?? "");
}

function evalCall(at: number, code: string, js: boolean) {
  const { bare, hidden } = codeOnly(code, js);
  const inHidden = hidden.find(({ from, to }) => envoyName.test(code.slice(from, to)));
  if (inHidden !== undefined) return { unparsed: `eval call name ${inHidden.where}` };
  for (const name of bare.matchAll(new RegExp(envoyName.source, "g")))
    if (
      /[\w$]/.test(bare.charAt(name.index - 1)) ||
      !/^envoy_(?:un)?subscribe\s*\(/.test(bare.slice(name.index))
    )
      return { unparsed: "eval call name that no envoy_subscribe or envoy_unsubscribe call takes" };
  const writes = subscriptionAddress.test(code) ? callArguments(code, bare, "write") : [];
  if (writes === null || writes.some((w) => subscriptionAddress.test(w)))
    return { unparsed: "eval writes to a subscription address" };
  const subscribes = callArguments(code, bare, "envoy_subscribe");
  const unsubscribes = callArguments(code, bare, "envoy_unsubscribe");
  if (subscribes === null || unsubscribes === null) return { unparsed: "eval call does not close" };
  if (subscribes.length === 0 && unsubscribes.length === 0) return null;
  if (subscribes.length > 0 && unsubscribes.length > 0)
    return { unparsed: "eval subscribes and unsubscribes" };
  const op = subscribes.length > 0 ? "subscribe" : "unsubscribe";
  const lists = (op === "subscribe" ? subscribes : unsubscribes).map(literalTopics);
  if (lists.includes(undefined) || (op === "subscribe" && lists.includes(null)))
    return { unparsed: "eval topics are not literal" };
  return envoy(at, op, lists.includes(null) ? null : lists.flatMap((l) => l ?? []));
}

/**
 * One tool call as an Envoy call or a declared wait. A failed call gives nothing, except an omp
 * `eval` cell, which may have run an Envoy call before it raised: a failed cell cut at 4,000
 * characters reads as any cut cell, and a failed whole cell whose code gives an Envoy call, or an
 * unparsed one, is unparsed. An omp `eval`
 * cell counts only through the `topics` argument of its own `envoy_subscribe(...)` or
 * `envoy_unsubscribe(...)` call, written as literal strings; a topic written elsewhere in the cell
 * gives nothing. The cell's code is read without a guess: a call name in a plain string or a comment
 * is text, and a call name is unparsed where the reader cannot tell code from text (in a string's
 * interpolation, from its first `${` or `{` to the string's end; in a JavaScript regex; after a
 * JavaScript slash that may divide or start a regex, which follows `)`, `]`, `}`, a word or a
 * literal, to the cell's end; in a string or a comment that does not close), and where no
 * `envoy_subscribe(` or `envoy_unsubscribe(` call takes it (an alias, a callback, `?.(`, `.call(`,
 * a dict value). A `write(...)` to a subscription address is unparsed too. `unparsed` names a call
 * whose topics or time the text does not give. A command of 4,000 characters that is not whole
 * JSON was cut, and may hold a call past the cut: one whose kept text (an eval cell's code, from
 * the partial JSON) names its Envoy call or `declare_wait` is unparsed; an eval cell, or a write
 * whose kept text gives no path, that names none is `cut`; a write that gives another path, such
 * as `xd://envoy_publish`, is no call. Under the cut, an eval cell whose arguments do not parse is
 * unparsed.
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
  if (isError && tool !== "eval") return null;
  if (atCut && json(command) === undefined) {
    const unparsed = { unparsed: `${tool} command cut at 4,000 characters` };
    if (tool === "write") {
      const path = cutPath(command);
      if (path !== undefined) return /^xd:\/\/envoy_(?:un)?subscribe$/.test(path) ? unparsed : null;
      return subscriptionAddress.test(command) ? unparsed : { cut: { at, tool: "write" } };
    }
    if (tool === "eval")
      return envoyName.test(cutCode(command)) ? unparsed : { cut: { at, tool: "eval" } };
    if (tool === "legion") return command.includes('"declare_wait"') ? unparsed : null;
    return unparsed;
  }
  if (tool === "legion") {
    const args = declareWaitArgs.safeParse(json(command));
    if (!args.success)
      return command.includes('"declare_wait"') ? { unparsed: "legion declare_wait" } : null;
    const wakeAt = rfc3339.test(args.data.wake_at) ? Date.parse(args.data.wake_at) : Number.NaN;
    if (Number.isNaN(wakeAt)) return { unparsed: "legion declare_wait wake_at" };
    return { declared: { at, wakeAt, text: args.data.waiting_on ?? "" } };
  }
  if (tool === "envoy_subscribe" || tool === "envoy_unsubscribe")
    return envoyArguments(
      tool,
      at,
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
    return envoyArguments(`write envoy_${op}`, at, op, args.data.content);
  }
  if (tool === "eval") {
    const cell = evalCell.safeParse(json(command));
    if (!cell.success) return { unparsed: "eval arguments do not parse" };
    const call = evalCall(at, cell.data.code, cell.data.language === "js");
    if (!isError || call === null) return call;
    const why = "unparsed" in call ? `; ${call.unparsed}` : "";
    return { unparsed: `eval cell raised, so its Envoy call may or may not have run${why}` };
  }
  return null;
}

/**
 * One session's Envoy calls and declared waits, each unread when one of its calls is unparsed, and
 * its cut calls that may hold an Envoy call (option 3).
 */
export type SessionCalls = {
  envoyCalls: Read<EnvoyCall[]>;
  declaredWaits: Read<DeclaredWait[]>;
  cutCalls: CutCall[];
};

/**
 * One session's Envoy calls, declared waits and cut calls from its rows of the `calls` read, in
 * time order. An unparsed call makes its input (a `legion` call's declared waits, any other call's
 * Envoy calls) unread for the whole session, with a reason naming each such call: a later wait may
 * rest on it, and the records do not say which (B9, finding 3(a)).
 */
export function sessionCalls(rows: readonly CallRow[]): SessionCalls {
  const envoyCalls: EnvoyCall[] = [];
  const declaredWaits: DeclaredWait[] = [];
  const cutCalls: CutCall[] = [];
  const unparsed = { envoyCalls: [] as string[], declaredWaits: [] as string[] };
  const ordered = [...rows].sort(
    (a, b) => a.newest[1] - b.newest[1] || (a.call_id < b.call_id ? -1 : 1)
  );
  for (const row of ordered) {
    const call = callFromRow(row);
    if (call === null) continue;
    if ("envoy" in call) envoyCalls.push(call.envoy);
    else if ("declared" in call) declaredWaits.push(call.declared);
    else if ("cut" in call) cutCalls.push(call.cut);
    else
      unparsed[row.newest[0] === "legion" ? "declaredWaits" : "envoyCalls"].push(
        `${row.call_id} (${call.unparsed})`
      );
  }
  return {
    envoyCalls:
      unparsed.envoyCalls.length === 0
        ? envoyCalls
        : { missing: `unparsed calls: ${unparsed.envoyCalls.join("; ")}` },
    declaredWaits:
      unparsed.declaredWaits.length === 0
        ? declaredWaits
        : { missing: `unparsed calls: ${unparsed.declaredWaits.join("; ")}` },
    cutCalls,
  };
}

export type JobRow = { launch_call: string; at_ms: number; job: string };

export function jobFromRow(row: JobRow): BackgroundJob | null {
  return row.job === "" ? null : { job: row.job, callId: row.launch_call, at: row.at_ms };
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
  queue: [number, number][];
  last_end: number;
  /** 1 when the pull request's spans run to the read's end. */
  open: number;
};
/** One row of the `ciRuns` read: the attempt's pull request and the pipeline's bounds. */
export type CiRunRow = {
  run_id: number;
  run_attempt: number;
  pull_request: number;
  from_ms: number;
  to_ms: number | null;
};

/**
 * The facts of each pull request that the state-span view holds. One that it does not hold has no
 * entry, even when a CI run names it, so the module reads it as not read, never as open (finding
 * 2(a)). Merge-queue stays come in order, rows that meet joined into one stay; on an open pull
 * request, a stay that runs to its last span's end runs on. A closed pull request closed at its
 * last span's end. A CI attempt runs over the pipeline's bounds, or on while it runs.
 */
export function pullRequestFacts(
  spans: readonly PullRequestSpanRow[],
  runs: readonly CiRunRow[]
): Map<number, PullRequestFacts> {
  const facts = new Map<number, { queue: Span[]; ci: Span[]; closed: number[] }>();
  for (const row of spans) {
    const f = facts.get(row.pr) ?? { queue: [], ci: [], closed: [] };
    facts.set(row.pr, f);
    for (const [from, to] of [...row.queue].sort((a, b) => a[0] - b[0])) {
      const end = row.open && to >= row.last_end ? Number.MAX_SAFE_INTEGER : to;
      const last = f.queue.at(-1);
      if (last !== undefined && last.to >= from) last.to = Math.max(last.to, end);
      else f.queue.push({ from, to: end });
    }
    if (!row.open) f.closed.push(row.last_end);
  }
  for (const run of runs)
    facts
      .get(run.pull_request)
      ?.ci.push({ from: run.from_ms, to: run.to_ms ?? Number.MAX_SAFE_INTEGER });
  return facts;
}

export type AdmissionRow = { at_ms: number; seq: number; waiting: string[] };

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
  changes: z
    .array(z.object({ field: z.string(), role: z.string().optional(), new: z.unknown() }))
    .optional(),
});

/** Claim changes of every role and phase changes, per issue. */
export function issueStates(rows: readonly StateChangeRow[]) {
  const states = new Map<
    string,
    { claims: LegionRecords["claims"][number][]; phases: LegionRecords["phases"][number][] }
  >();
  for (const row of [...rows].sort((a, b) => a.at_ms - b.at_ms || a.seq - b.seq)) {
    const state = states.get(row.issue_key) ?? { claims: [], phases: [] };
    const event = changeEvent.safeParse(json(row.event));
    for (const c of event.success ? (event.data.changes ?? []) : []) {
      if (c.field === "claim" && c.role !== undefined)
        state.claims.push({ at: row.at_ms, role: c.role, claim: String(c.new) });
      if (c.field === "phase") state.phases.push({ at: row.at_ms, phase: String(c.new) });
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

/**
 * Each session's open-ask spans. An ask with no person-wait row has no known close, so that
 * session's asks are unread rather than guessed.
 */
export function askSpans(openings: readonly AskOpeningRow[], closes: readonly AskCloseRow[]) {
  const byAsk = new Map(closes.map((c) => [c.ask_id, c]));
  const asks = new Map<string, Read<Span[]>>();
  for (const o of openings) {
    const have = asks.get(o.session_id) ?? [];
    if ("missing" in have) continue;
    const close = byAsk.get(o.ask_id);
    asks.set(
      o.session_id,
      close === undefined
        ? { missing: `ask ${o.ask_id} has no person_waits_public row` }
        : [...have, { from: close.from_ms, to: close.to_ms ?? Number.MAX_SAFE_INTEGER }]
    );
  }
  return asks;
}
