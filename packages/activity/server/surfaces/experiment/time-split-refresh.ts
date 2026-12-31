import type { Database } from "bun:sqlite";
import { z } from "zod";
import { labelExperimentId } from "../../../shared/experiment-label";
import {
  type RefreshStep,
  readFailureCause,
  type SurfaceStepContext,
  type WriteGeneration,
} from "../../model";
import { envoyFilter } from "../../model/envoy-publishers";
import { ceilMs, type ExactWindow, floorMs } from "../../model/time-ns";
import { type SessionInput, type Span, splitSession } from "../../model/time-split";
import { unlisted } from "../../model/unlisted";
import {
  cutGuard,
  type OpenLoadWait,
  openLoadWait,
  refuseCut,
  unprovenSessions,
} from "../../sources/cut-guard";
import {
  HostCoverageError,
  type StoreReader,
  StoreResponseError,
  visibleSince,
} from "../../sources/store";
import {
  type Answer,
  assembleSessions,
  type TimeSplitAnswers,
} from "../../sources/time-split-assemble";
import {
  type AdmissionRow,
  admissionRow,
  admissionThreads,
  issuedAdmission,
  type SessionKey,
  sessionCalls,
  timeSplitSql,
  workerLifecycle,
} from "../../sources/time-split-reads";
import type { ReadCut } from "../../sources/types";
import {
  experimentTimeSplitSurface,
  type StoredSession,
  storedSession,
  writeStoredSession,
} from "./time-split-store";

const hourMs = 3_600_000;
const nsPerMs = 1_000_000n;
const executionSeconds = 60;
/**
 * Member sessions in one batch of T1's reads. T1's statements name each session in their text,
 * and the store takes a statement as a form field of at most 128 KiB.
 */
export const timeSplitReadKeys = 64;
/** No batch starts its statements later than this before the step budget ends. */
export const fillReserveMs = 20_000;
/**
 * The part of the step budget left after each admission read for the rest of its batch (the cut
 * guard's second check, the assembly and the split) and for the step's write. The guard's second
 * check ends its waits for open loads when the batch's admission reads must (`readBatch`), so it
 * spends this reserve on its statements alone, not on waits.
 */
export const admissionReserveMs = 10_000;
/** The words that refuse an admission answer whose read does not fit in its share of the budget. */
export const admissionPastBudget =
  "The Legion admission read of this project did not fit in its share of the refresh's time, so this project's admission is unknown.";

/** An admission read stopped, or not begun, because it would pass its share of the step budget. */
class AdmissionBudgetError extends Error {
  constructor() {
    super(admissionPastBudget);
  }
}

/**
 * The sessions of `{hosts}` that a batch loaded from `{previous}` to `{observedAt}` changes, and
 * whether a reset other than of usage alone names them (`reset` 1): a reset can change any of
 * their earlier rows, a batch only their newest.
 *
 * A batch counts by its newest load, the row `ReplacingMergeTree(loaded_at)` keeps, so a batch
 * loaded again at or after `{observedAt}` waits for the next period. The loads are grouped rather
 * than read with FINAL because FINAL reads every part that holds the hosts' keys, the large old
 * part among them, while an ordinary read skips each part whose own loads all end before
 * `{previous}`. The read has no upper bound, because a batch's newest load is at least each of its
 * loads: a batch whose newest load is in the period has it in this read, and so does every later
 * load that moves the batch to the next period.
 *
 * The grouping gives FINAL's answer only while `loaded_at` is the table's version column and the
 * table has no `is_deleted` or sign column. FINAL keeps the greatest version, not the last insert,
 * and that is the load `max(loaded_at)` reads; FINAL would drop a batch whose newest row is
 * deleted, which the grouping still counts. A store schema change to either breaks the equality.
 *
 * The loaded batches are a scalar so that the two reads after it share one answer and name only
 * those `(host, batch)` pairs, the prefix of both tables' keys.
 */
export const changedTimeSplitSessionsSql = `/* experiment:time-split:changed */
  WITH (
    SELECT groupArray((host, batch)) FROM (
      SELECT host, batch FROM transcripts.loads
      WHERE host IN {hosts:Array(String)}
        AND loaded_at >= fromUnixTimestamp64Milli({previous:Int64}, 'UTC')
      GROUP BY host, batch
      HAVING max(loaded_at) < fromUnixTimestamp64Milli({observedAt:Int64}, 'UTC')
    )
  ) AS loaded
  SELECT toString(host) AS host, session_id AS sessionId, max(reset) AS reset FROM (
    SELECT host, session_id, toUInt8(0) AS reset FROM events.session_batches
    WHERE (host, batch) IN (SELECT arrayJoin(loaded))
    UNION ALL
    SELECT host, session_id, toUInt8(1) FROM transcripts.resets FINAL
    WHERE (host, batch) IN (SELECT arrayJoin(loaded)) AND ifNull(scope, '') != 'usage'
  )
  GROUP BY host, sessionId
  ORDER BY host, sessionId`;

const listed = (n: number) =>
  `SELECT json_extract(value, '$[0]'), json_extract(value, '$[1]') FROM json_each(?${n})`;
const listedMembers = unlisted("members", listed(2), ["r.host", "r.session_id"]);

/** Drops the session reads that end at or before ?1, those of sessions not in the member list ?2,
 * and those in the list ?3; each list is a JSON array of `[host, session]` pairs. */
export const dropStaleReadsSql = `WITH ${listedMembers.ctes}
  DELETE FROM experiment_time_split_reads AS r
  WHERE r.read_to <= ?1 OR ${listedMembers.test} OR (r.host, r.session_id) IN (${listed(3)})`;

// The store sends a 64-bit integer as a JSON string, inside tuples and arrays too.
const int = z
  .union([
    z.number(),
    z
      .string()
      .regex(/^-?\d+$/)
      .transform(Number),
  ])
  .pipe(z.int());
const flag = z.union([int, z.boolean()]);
const keyed = { host: z.string(), session_id: z.string() };
const rows = {
  facts: z.object({ n: int }),
  changed: z.object({ host: z.string().min(1), sessionId: z.string().min(1), reset: flag }),
  spans: z.object({
    ...keyed,
    span_from: int.nullable(),
    span_to: int.nullable(),
    parent_session: z.string().nullable(),
    title: z.string().nullable(),
  }),
  intervals: z.object({
    ...keyed,
    set_version: int,
    classifier_version: z.string(),
    set_facts: z.array(z.tuple([z.string(), z.string(), int, int, flag])).optional(),
    classified_from: int.nullable().optional(),
    classified_to: int.nullable().optional(),
    in_window: z.array(
      z.tuple([
        z.string(),
        int,
        int,
        z.string(),
        z.array(z.tuple([z.string(), z.string(), z.string()])),
      ])
    ),
  }),
  messages: z.object({
    ...keyed,
    at_ms: int,
    row_role: z.string(),
    row_kind: z.string(),
    body: z.string().optional(),
  }),
  last: z.object({ ...keyed, last_row: z.tuple([int, z.string(), z.string()]) }),
  calls: z.object({
    ...keyed,
    call_id: z.string(),
    newest: z.tuple([z.string(), int, z.boolean().nullable(), z.string(), z.boolean()]),
  }),
  jobs: z.object({ ...keyed, launch_call: z.string(), at_ms: int, job: z.string() }),
  callClasses: z.object({ ...keyed, call_id: z.string(), call_class: z.string() }),
  toolCalls: z.object({
    ...keyed,
    call_id: z.string(),
    class: z.string(),
    from_ms: int,
    to_ms: int,
  }),
  workerEvents: z.object({
    session: z.string(),
    event_kind: z.string(),
    at_ms: int,
    issue_key: z.string(),
    worker_role: z.string(),
  }),
  stateChanges: z.object({ issue_key: z.string(), at_ms: int, seq: int, event: z.string() }),
  pullRequestSpans: z.object({
    pr: int,
    queue: z.array(z.tuple([int, int])),
    active: z.array(z.tuple([int, int])),
    last_end: int.nullable(),
    merged_ats: z.array(int),
    close_received_ats: z.array(int),
    invalid_merge_receipts: z.array(int),
  }),
  ciRuns: z.object({
    run_id: int,
    run_attempt: int,
    pull_request: int,
    from_ms: int,
    to_ms: int.nullable(),
  }),
  lostIntervals: z.object({
    ...keyed,
    from_ms: int,
    to_ms: int.nullable(),
    causes: z.array(z.string()),
  }),
  askOpenings: z.object({
    session_id: z.string(),
    ask_id: z.string(),
    issue_key: z.string(),
    at_ms: int,
  }),
  askCloses: z.object({ ask_id: z.string(), from_ms: int, to_ms: int.nullable() }),
};

async function readRows<S extends z.ZodType>(
  store: StoreReader,
  name: string,
  schema: S,
  sql: string,
  signal: AbortSignal,
  params: Record<string, string | number | readonly string[]> = {},
  threads?: number
): Promise<z.output<S>[]> {
  const decode = (raw: unknown): z.output<S> => {
    const parsed = schema.safeParse(raw);
    if (!parsed.success)
      throw new Error(`The activity store returned an invalid Experiment time split ${name} row.`);
    return parsed.data;
  };
  const out: z.output<S>[] = [];
  for await (const row of store(sql, params, decode, signal, executionSeconds, undefined, threads))
    out.push(row);
  return out;
}

/**
 * The admission read of one project (`timeSplitSql.admissionReads`): every statement's rows, one
 * row at a time, since a spread of a statement's rows can pass the engine's argument limit.
 *
 * The whole read ends by `endsAt` (`Date.now()` milliseconds), however many statements its window
 * takes: the store limits each statement to the time left, rounded up to a whole second, a timer
 * stops the read at `endsAt`, and no statement is sent when less than a second is left or when the
 * statements left would pass `endsAt` at the pace of the pieces read after the first. The first
 * statement also reads the predecessor and the check, whose cost grows with the project's history,
 * not with its piece, so its time is no piece's pace. Such a read refuses this project's admission
 * answer alone (`AdmissionBudgetError`); the step's own signal still stops the step.
 */
async function readAdmission(
  store: StoreReader,
  project: string,
  since: number,
  window: ExactWindow,
  issues: readonly string[],
  signal: AbortSignal,
  endsAt: number
): Promise<AdmissionRow[]> {
  const statements = timeSplitSql.admissionReads(project, since, window, issues);
  const out: AdmissionRow[] = [];
  const started = Date.now();
  // When the first statement ended: the pieces read since then give the read's pace.
  let firstEnded = started;
  const timer = new AbortController();
  const timeout = setTimeout(() => timer.abort(), Math.max(0, endsAt - started));
  const bounded = AbortSignal.any([signal, timer.signal]);
  try {
    for (const [read, sql] of statements.entries()) {
      const now = Date.now();
      const left = endsAt - now;
      // `read - 1` pieces were read since the first statement; `statements.length - read` are left.
      const late = read > 1 && (now - firstEnded) * (statements.length - read) > left * (read - 1);
      if (left < 1_000 || late) throw new AdmissionBudgetError();
      for await (const row of store(
        sql,
        {},
        admissionRow,
        bounded,
        Math.ceil(left / 1_000),
        undefined,
        admissionThreads
      ))
        out.push(row);
      if (read === 0) firstEnded = Date.now();
    }
    return out;
  } catch (error) {
    if (!signal.aborted && timer.signal.aborted) throw new AdmissionBudgetError();
    throw error;
  } finally {
    clearTimeout(timeout);
  }
}

/**
 * One read's answer for T1's assembly: the rows of the keys asked, or the store's refusal in plain
 * words, the cut guard's among them. A read with no key to ask is not sent. Any other failure fails
 * the step.
 */
async function answer<T>(
  asked: readonly string[],
  covered: Span,
  read: () => Promise<T[]>
): Promise<Answer<T>> {
  if (asked.length === 0) return { asked, rows: [], covered };
  try {
    return { asked, rows: await read(), covered };
  } catch (error) {
    if (error instanceof StoreResponseError) return { asked, refused: readFailureCause(error) };
    if (error instanceof HostCoverageError) return { asked, refused: error.message };
    if (error instanceof AdmissionBudgetError) return { asked, refused: error.message };
    throw error;
  }
}

const keyOf = (host: string, sessionId: string) => JSON.stringify([host, sessionId]);
const floorHour = (ms: number) => Math.floor(ms / hourMs) * hourMs;

/** A member session as the refresh reads it. */
interface Member extends SessionKey {
  issue: string | null;
  role: string | null;
  /** The issue ties found it by a Legion worker's title or claim, or by its parent session. */
  foundBy: { worker: boolean; parent: boolean };
  /** The single repository of its experiments' merge facts, or "" when there is none or several. */
  repository: string;
}

/**
 * The members of the last published generation, each with what the experiment's own ties hold
 * for it: its issue and role, how the issue ties found it, and its experiments' repository.
 */
function readMembers(db: Database): Member[] {
  const rows = db
    .query<
      SessionKey & {
        experiments: string;
        issue: string | null;
        role: string | null;
        worker: number;
        parent: number;
      },
      []
    >(
      `WITH ties AS (
         SELECT host, session_id, min(issue_key) AS issue, min(role) AS role,
           max(EXISTS (SELECT 1 FROM json_each(evidence) WHERE value IN ('title', 'claim'))) AS worker,
           max(EXISTS (SELECT 1 FROM json_each(evidence) WHERE value = 'parent')) AS parent
         FROM memberships GROUP BY host, session_id
       )
       SELECT e.host, e.session_id AS sessionId, json_group_array(DISTINCT e.experiment_id) AS experiments,
         t.issue, coalesce(t.role, min(e.role)) AS role,
         coalesce(t.worker, 0) AS worker, coalesce(t.parent, 0) AS parent
       FROM experiment_memberships e LEFT JOIN ties t USING (host, session_id)
       GROUP BY e.host, e.session_id ORDER BY e.host, e.session_id`
    )
    .all();
  const repos = db.query<{ repo: string }, [string]>(
    "SELECT DISTINCT repo FROM experiment_merge_coverage WHERE experiment_id = ?"
  );
  return rows.map((row) => {
    const ids = (JSON.parse(row.experiments) as string[]).map((value) => {
      const slash = value.indexOf("/");
      return slash < 0 ? value : labelExperimentId(value.slice(slash + 1));
    });
    const found = new Set(
      ids.flatMap((id) => (id === null ? [""] : repos.all(id).map(({ repo }) => repo)))
    );
    const [only] = found;
    return {
      host: row.host,
      sessionId: row.sessionId,
      issue: row.issue,
      role: row.role,
      foundBy: { worker: row.worker === 1, parent: row.parent === 1 },
      repository: found.size === 1 && only !== undefined ? only : "",
    };
  });
}

function keptRead(db: Database, last: SurfaceStepContext["last"], observedAt: number) {
  if (last?.generation == null || last.observedAt === null) return null;
  const row = db
    .query<{ generation: string; observedAt: number }, []>(
      "SELECT generation_id AS generation, observed_at AS observedAt FROM experiment_time_split_read"
    )
    .get();
  return row?.generation === last.generation &&
    row.observedAt === last.observedAt &&
    row.observedAt <= observedAt
    ? row
    : null;
}

/** A session's kept reads: their first start, their end, the last read's span end, a retry. */
type CensusRow = SessionKey & {
  firstFrom: number;
  lastTo: number;
  spanTo: number | null;
  retry: number;
};

function readCensus(db: Database): Map<string, CensusRow> {
  return new Map(
    db
      .query<CensusRow, []>(
        `SELECT host, session_id AS sessionId, min(read_from) AS firstFrom, max(read_to) AS lastTo,
           max(retry) AS retry,
           (SELECT span_to FROM experiment_time_split_reads l
            WHERE l.host = r.host AND l.session_id = r.session_id
            ORDER BY read_from DESC LIMIT 1) AS spanTo
         FROM experiment_time_split_reads r GROUP BY host, session_id`
      )
      .all()
      .map((row) => [keyOf(row.host, row.sessionId), row])
  );
}

/** A member to read again from `from`, with why: a changed session leaves the census unread. */
type Plan = { member: Member; from: number; changed: boolean };

/**
 * T1's reads for one batch of members over `window`, and their assembly, one assembly for each
 * Legion project of the batch's workers: the admission snapshots of one project are one sequence.
 * The cut guard's first check ends its waits for open loads by `startEndsAt`, the last time a batch
 * may start its statements: a batch proven later would start them with less of the step than it
 * needs. Each project's admission read ends by `admissionEndsAt` (`readAdmission`), and so does
 * each wait of the guard's second check. A check that finds a load still open at its end refuses,
 * so the second check leaves the rest of the step to the split and the write. A session whose
 * transcript rows the cut guard does not prove at `observedAt` gets the guard's words as its span:
 * T1 then splits none of its time. `retry` names the sessions to read again.
 */
async function readBatch(
  store: StoreReader,
  members: readonly Member[],
  window: ExactWindow,
  observedAt: number,
  withFacts: boolean,
  wait: OpenLoadWait | null,
  signal: AbortSignal,
  startEndsAt: number,
  admissionEndsAt: number
): Promise<{
  inputs: Map<string, SessionInput>;
  spans: Map<string, number | null>;
  retry: Set<string>;
}> {
  const keys = members.map(({ host, sessionId }) => ({ host, sessionId }));
  const asked = members.map(({ host, sessionId }) => keyOf(host, sessionId));
  const [repository = ""] = members.map(({ repository }) => repository);
  const guard = cutGuard(store, {
    observedAt,
    depends: { messages: true, toolCalls: true, sessionsLatest: true },
    ...(wait === null ? {} : { wait, waitEndsAt: admissionEndsAt }),
  });
  const before = await guard.before(keys, signal, { waitEndsAt: startEndsAt });
  // A read whose hosts the guard refused before it began cannot be proven, so it sends no statement.
  const read = <S extends z.ZodType>(name: string, schema: S, sql: string, threads?: number) => {
    refuseCut(before);
    return readRows(store, name, schema, sql, signal, {}, threads);
  };
  const whole: Span = { from: floorMs(window.fromNs), to: ceilMs(window.toNs) };
  const spans = await answer(asked, whole, () =>
    read("spans", rows.spans, timeSplitSql.spans(keys))
  );
  const spanRows = "rows" in spans ? spans.rows : [];
  const starts = spanRows.flatMap(({ span_from }) => (span_from === null ? [] : [span_from]));
  const since = starts.length === 0 ? whole.from : Math.min(whole.from, ...starts);
  const covered: Span = { from: since, to: whole.to };
  const intervals = await answer(asked, covered, () =>
    read("intervals", rows.intervals, timeSplitSql.intervals(keys, window, withFacts))
  );
  const marks = await answer(asked, covered, () =>
    read("messages", rows.messages, timeSplitSql.marks(keys))
  );
  const edges = await answer(asked, covered, () =>
    read("messages", rows.messages, timeSplitSql.edges(keys))
  );
  const last = await answer(asked, covered, () =>
    read("last", rows.last, timeSplitSql.lastMessages(keys))
  );
  const calls = await answer(asked, covered, () =>
    read("calls", rows.calls, timeSplitSql.calls(keys))
  );
  const toolCalls = await answer(asked, covered, () =>
    read("toolCalls", rows.toolCalls, timeSplitSql.toolCalls(keys, window))
  );
  const workerEvents = await answer(asked, covered, () =>
    read("workerEvents", rows.workerEvents, timeSplitSql.workerEvents(keys, window))
  );
  const jobs = await answer(asked, covered, () =>
    read("jobs", rows.jobs, timeSplitSql.jobs(keys, since, window))
  );
  const askOpenings = await answer(asked, covered, () =>
    read("askOpenings", rows.askOpenings, timeSplitSql.askOpenings(keys, since, window))
  );

  // The calls whose class a command wait needs: its own call, and each job's launch call.
  const callIdsBySession = new Map<string, Set<string>>(asked.map((key) => [key, new Set()]));
  for (const row of "rows" in intervals ? intervals.rows : [])
    for (const [, , , , targets] of row.in_window)
      for (const [kind, , callId] of targets)
        if (kind === "command") callIdsBySession.get(keyOf(row.host, row.session_id))?.add(callId);
  for (const row of "rows" in jobs ? jobs.rows : [])
    callIdsBySession.get(keyOf(row.host, row.session_id))?.add(row.launch_call);
  const classKeys = keys.filter(
    ({ host, sessionId }) => (callIdsBySession.get(keyOf(host, sessionId))?.size ?? 0) > 0
  );
  const callIds = [...new Set([...callIdsBySession.values()].flatMap((ids) => [...ids]))];
  const callClasses = await answer(
    classKeys.map(({ host, sessionId }) => keyOf(host, sessionId)),
    covered,
    () =>
      read(
        "callClasses",
        rows.callClasses,
        timeSplitSql.callClasses(classKeys, callIds, since, window)
      )
  );

  // Each worker's issue is its newest launch's, by the assembly's own rule (`workerLifecycle`), so
  // the admission read below keeps the issue the assembly reads; its claims and phases are that
  // issue's.
  const launches = new Map<string, string>();
  const eventRows = "rows" in workerEvents ? workerEvents.rows : [];
  for (const [session, events] of Map.groupBy(eventRows, ({ session }) => session)) {
    const issue = workerLifecycle(events)?.issue;
    if (issue !== undefined) launches.set(session, issue);
  }
  const workerIssues = [...new Set(launches.values())].sort();
  const stateChanges = await answer(workerIssues, covered, () =>
    read("stateChanges", rows.stateChanges, timeSplitSql.stateChanges(workerIssues, window))
  );

  // The pull requests the session's Envoy topics, Envoy waits and declared waits name.
  const prs = new Set<number>();
  if (repository !== "") {
    const pattern = new RegExp(
      `${repository.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")}#(\\d+)|\\b(?:PR|pull request)\\s*#?(\\d+)`,
      "gi"
    );
    const named = (raw: string, at: number | undefined, packed = false) => {
      const filter = envoyFilter(raw, repository, at, packed);
      if (typeof filter === "number") prs.add(filter);
    };
    const bySession = Map.groupBy("rows" in calls ? calls.rows : [], (row) =>
      keyOf(row.host, row.session_id)
    );
    for (const sessionRows of bySession.values()) {
      const { envoyCalls, declaredWaits } = sessionCalls(sessionRows);
      for (const call of envoyCalls) for (const topic of call.topics ?? []) named(topic, call.at);
      for (const wait of declaredWaits)
        for (const match of wait.text.matchAll(pattern)) prs.add(Number(match[1] ?? match[2]));
    }
    const starts = new Map(
      ("rows" in calls ? calls.rows : []).map((row) => [row.call_id, row.newest[1]])
    );
    for (const row of "rows" in intervals ? intervals.rows : [])
      for (const [, , , , targets] of row.in_window)
        for (const [kind, target, callId] of targets)
          if (kind === "envoy") {
            const selectors = target.split(" ");
            for (const raw of selectors) named(raw, starts.get(callId), selectors.length > 1);
          }
  }
  const numbers = [...prs].sort((a, b) => a - b);
  const prAsked = numbers.map(String);
  const pullRequestSpans = await answer(prAsked, covered, () =>
    read(
      "pullRequestSpans",
      rows.pullRequestSpans,
      timeSplitSql.pullRequestSpans(repository, numbers, window, observedAt)
    )
  );
  const ciRuns = await answer(prAsked, covered, () =>
    read("ciRuns", rows.ciRuns, timeSplitSql.ciRuns(repository, numbers, window))
  );
  const tieIssues = [
    ...new Set(members.flatMap(({ issue }) => (issue === null ? [] : [issue]))),
  ].sort();
  const lostIntervals = await answer(tieIssues, covered, () =>
    read("lostIntervals", rows.lostIntervals, timeSplitSql.lostIntervals(tieIssues))
  );
  const openingRows = "rows" in askOpenings ? askOpenings.rows : [];
  const askIssues = [...new Set(openingRows.map(({ issue_key }) => issue_key))].sort();
  const askCloses = await answer(
    [...new Set(openingRows.map(({ ask_id }) => ask_id))],
    covered,
    () => read("askCloses", rows.askCloses, timeSplitSql.askCloses(askIssues))
  );

  const parents = new Map(
    spanRows.map((row) => [keyOf(row.host, row.session_id), row.parent_session !== null])
  );
  const sessions: TimeSplitAnswers["sessions"] = members.map((member) => {
    const key = keyOf(member.host, member.sessionId);
    return {
      host: member.host,
      sessionId: member.sessionId,
      kind:
        parents.get(key) === true || member.foundBy.parent
          ? "subagent"
          : member.foundBy.worker
            ? "worker"
            : "other",
      issue: member.issue,
      role: member.role,
    };
  });
  const answers = {
    window,
    repository,
    spans,
    intervals,
    marks,
    edges,
    last,
    calls,
    jobs,
    callClasses: { ...callClasses, callIdsBySession },
    toolCalls,
    workerEvents,
    stateChanges,
    pullRequestSpans,
    ciRuns,
    lostIntervals,
    askOpenings,
    askCloses,
  };
  const inputs = new Map<string, SessionInput>();
  const byProject = Map.groupBy(sessions, ({ sessionId }) => {
    const issue = launches.get(sessionId);
    // A Legion issue key's prefix is the project its admission snapshots name.
    return issue === undefined ? "" : issue.slice(0, issue.lastIndexOf("-"));
  });
  const admissions: Answer<unknown>[] = [];
  for (const [project, group] of byProject) {
    // The split reads each snapshot's waiting list only for these issues: the newest launch's issue
    // of each worker of the group, the issue the assembly reads it for.
    const issues = [
      ...new Set(
        group.flatMap(({ sessionId }) => {
          const issue = launches.get(sessionId);
          return issue === undefined ? [] : [issue];
        })
      ),
    ].sort();
    const snapshots = await answer(project === "" ? [] : [project], covered, () => {
      refuseCut(before);
      return readAdmission(store, project, since, window, issues, signal, admissionEndsAt);
    });
    const issued = "rows" in snapshots ? issuedAdmission(project, snapshots.rows) : null;
    const admission = issued === null ? snapshots : { asked: snapshots.asked, refused: issued };
    admissions.push(admission);
    for (const [key, input] of assembleSessions({
      ...answers,
      sessions: group,
      admission,
    } as TimeSplitAnswers))
      inputs.set(key, input);
  }
  const refused = [...Object.values(answers), ...admissions].some(
    (value) => typeof value === "object" && value !== null && "refused" in value
  );
  const changed = unprovenSessions(await guard.after(signal), keys, keyOf);
  for (const [key, reason] of changed) {
    const input = inputs.get(key);
    if (input !== undefined) inputs.set(key, { ...input, span: { missing: reason } });
  }
  return {
    inputs,
    spans: new Map(
      spanRows
        .map((row) => [keyOf(row.host, row.session_id), row.span_to] as const)
        .filter(([key]) => !changed.has(key))
    ),
    retry: refused ? new Set(asked) : new Set(changed.keys()),
  };
}

/**
 * The refresh step of T1's time split (`server/model/time-split.ts`) of the experiment members.
 * Its reads go by session key, so their cost grows with the members read, not with the store.
 *
 * With a kept read of its own, a member is read again only where its split can have changed: a
 * reset since that read (`changedTimeSplitSessionsSql`), or a read that a statement's refusal left
 * short, reads its whole kept span; a batch since that read, or a span that ran past the read's
 * end, reads from the UTC hour of the store's visibility margin before where the last read saw
 * the span end. The change read starts at that margin before the kept read's observation too, so
 * a classification the store publishes after the batch is still read. Any other member keeps its
 * split, which now runs to this cut's end. A member with no kept read reads the window from its
 * first UTC hour. Members are read `timeSplitReadKeys` at a time, by repository, until
 * `fillReserveMs` before the budget ends; a changed member left unread leaves the census, so the
 * seam sends it as a session with no kept split rather than send a stale split. A project's
 * admission read, whose statements grow with its window, ends `admissionReserveMs` before the
 * budget ends: one that does not fit refuses that project's admission answer alone, and the step
 * still writes every batch it read.
 *
 * T1's reads of the transcript store give a session's rows at the cut only where the cut guard
 * (`server/sources/cut-guard.ts`) proves them, so an unproven session's split is unknown with the
 * guard's words and is read again. A guard check that finds only open loads waits for them to
 * commit as `openLoadWait` says (`null`: refuse at once), and never past the end of its batch's
 * admission reads.
 */
export function experimentTimeSplitRefresh(
  store: StoreReader,
  { openLoadWait: wait = openLoadWait }: { openLoadWait?: OpenLoadWait | null } = {}
): RefreshStep {
  return {
    surface: experimentTimeSplitSurface,
    async prepare(cut: ReadCut, signal, { db, last, budgetEndsAt }): Promise<WriteGeneration> {
      const observedAt = cut.observedAt;
      if (observedAt === undefined || !Number.isSafeInteger(observedAt))
        throw new Error("The Experiment time split read needs the cut's observation time.");
      const windowStart = floorHour(cut.from);
      const members = readMembers(db);
      const kept = keptRead(db, last, observedAt);
      const census = kept === null ? new Map<string, CensusRow>() : readCensus(db);
      const hosts = [
        ...new Set(
          members.filter((m) => census.has(keyOf(m.host, m.sessionId))).map(({ host }) => host)
        ),
      ];
      const changed = new Map<string, boolean>();
      if (kept !== null && hosts.length > 0)
        for (const row of await readRows(
          store,
          "changed session",
          rows.changed,
          changedTimeSplitSessionsSql,
          signal,
          { hosts, previous: visibleSince(kept.observedAt), observedAt }
        ))
          changed.set(keyOf(row.host, row.sessionId), Boolean(row.reset));

      const plans: Plan[] = [];
      const extended: { member: Member; lastTo: number }[] = [];
      for (const member of members) {
        const key = keyOf(member.host, member.sessionId);
        const own = census.get(key);
        if (own === undefined || own.lastTo <= windowStart) {
          plans.push({ member, from: windowStart, changed: false });
          continue;
        }
        const first = Math.max(own.firstFrom, windowStart);
        const reset = changed.get(key);
        const from =
          own.retry === 1 || reset === true || (reset === false && own.spanTo === null)
            ? first
            : reset === false || (own.spanTo !== null && own.spanTo > own.lastTo)
              ? Math.max(
                  first,
                  floorHour(visibleSince(Math.min(own.spanTo ?? own.lastTo, own.lastTo)))
                )
              : null;
        if (from === null || from >= cut.to) extended.push({ member, lastTo: own.lastTo });
        else plans.push({ member, from, changed: reset !== undefined });
      }

      const [facts] =
        plans.length === 0
          ? []
          : await readRows(store, "facts column", rows.facts, timeSplitSql.factsColumn(), signal);
      const withFacts = facts?.n === 1;
      // Kept reads first, so the census stays current, then members not yet read; within each
      // repository, the latest start first, whose reads cover the least time.
      const queue = Map.groupBy(
        plans.toSorted(
          (a, b) =>
            Number(census.has(keyOf(b.member.host, b.member.sessionId))) -
              Number(census.has(keyOf(a.member.host, a.member.sessionId))) || b.from - a.from
        ),
        ({ member }) => member.repository
      );
      const stored: { member: Member; stored: StoredSession }[] = [];
      const done = new Set<string>();
      reading: for (const group of queue.values())
        for (let at = 0; at < group.length; at += timeSplitReadKeys) {
          if (Date.now() >= budgetEndsAt - fillReserveMs) break reading;
          const batch = group.slice(at, at + timeSplitReadKeys);
          const from = Math.min(...batch.map((plan) => plan.from));
          const toNs = BigInt(cut.to) * nsPerMs;
          const { inputs, spans, retry } = await readBatch(
            store,
            batch.map(({ member }) => member),
            { fromNs: BigInt(from) * nsPerMs, toNs },
            observedAt,
            withFacts,
            wait,
            signal,
            budgetEndsAt - fillReserveMs,
            budgetEndsAt - admissionReserveMs
          );
          for (const plan of batch) {
            const key = keyOf(plan.member.host, plan.member.sessionId);
            const input = inputs.get(key);
            if (input === undefined)
              throw new Error("T1's assembly left out a session it was given.");
            const split = splitSession(input, { fromNs: BigInt(plan.from) * nsPerMs, toNs });
            const range = {
              from: plan.from,
              to: cut.to,
              spanTo: spans.get(key) ?? null,
              retry: retry.has(key),
            };
            stored.push({ member: plan.member, stored: storedSession(range, split) });
          }
          for (const { member } of batch) done.add(keyOf(member.host, member.sessionId));
        }
      const dropped = JSON.stringify(
        plans
          .filter(
            (plan) => plan.changed && !done.has(keyOf(plan.member.host, plan.member.sessionId))
          )
          .map(({ member }) => [member.host, member.sessionId])
      );
      const memberList = JSON.stringify(members.map(({ host, sessionId }) => [host, sessionId]));
      return (writer, generation) => {
        if (kept === null) {
          writer.run("DELETE FROM experiment_time_split_reads");
          writer.run("DELETE FROM experiment_time_split_hours");
        }
        writer.run(dropStaleReadsSql, [windowStart, memberList, dropped]);
        writer.run("UPDATE experiment_time_split_reads SET read_from = ?1 WHERE read_from < ?1", [
          windowStart,
        ]);
        writer.run(
          `DELETE FROM experiment_time_split_hours AS h WHERE hour < ? OR NOT EXISTS (
             SELECT 1 FROM experiment_time_split_reads r
             WHERE r.host = h.host AND r.session_id = h.session_id
           )`,
          [windowStart]
        );
        for (const { member, stored: session } of stored)
          writeStoredSession(writer, member.host, member.sessionId, session);
        const extend = writer.query(
          `UPDATE experiment_time_split_reads SET read_to = ?4
           WHERE host = ?1 AND session_id = ?2 AND read_to = ?3 AND read_to < ?4`
        );
        for (const { member, lastTo } of extended)
          extend.run(member.host, member.sessionId, lastTo, cut.to);
        writer.run(
          `INSERT INTO experiment_time_split_read (singleton, generation_id, observed_at)
           VALUES (1, ?1, ?2)
           ON CONFLICT (singleton) DO UPDATE SET generation_id = ?1, observed_at = ?2`,
          [generation, observedAt]
        );
        return undefined;
      };
    },
  };
}
