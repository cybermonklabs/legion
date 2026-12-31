import { type ExactWindow, OPEN } from "../model/time-ns";
import type {
  AskGap,
  AskSpan,
  LegionRecords,
  Missing,
  Read,
  SessionInput,
  Source,
  Span,
} from "../model/time-split";
import {
  type AdmissionRow,
  type AskCloseRow,
  type AskOpeningRow,
  admissionWaiting,
  askSpans,
  type CallRow,
  type CiRunRow,
  type IntervalRow,
  intervalsFromRow,
  issueStates,
  type JobRow,
  jobFromRow,
  type LostIntervalRow,
  lostIntervalFromRow,
  type MessageRow,
  messageFromRow,
  newestSets,
  noOkSet,
  type PullRequestSpanRow,
  pullRequestFacts,
  type StateChangeRow,
  sessionCalls,
  type ToolCallRow,
  toolCallFromRow,
  type WorkerEventRow,
  workerLifecycle,
} from "./time-split-reads";

type HostRow = { host: string; session_id: string };
export type SpanRow = HostRow & {
  span_from: number | null;
  span_to: number | null;
  parent_session: string | null;
  title: string | null;
};
export type KeyedMessageRow = HostRow & MessageRow;
export type KeyedCallRow = HostRow & CallRow;
export type KeyedJobRow = HostRow & JobRow;
export type LastRow = HostRow & { last_row: [number, string, string] };
export type CallClassRow = HostRow & { call_id: string; call_class: string };

export type Answer<T> =
  | { asked: readonly string[]; rows: readonly T[]; covered: Span }
  | { asked: readonly string[]; refused: string };

export type TimeSplitAnswers = {
  window: ExactWindow;
  repository: string;
  sessions: readonly {
    host: string;
    sessionId: string;
    kind: SessionInput["kind"];
    issue: string | null;
    role: string | null;
  }[];
  spans: Answer<SpanRow>;
  intervals: Answer<IntervalRow>;
  marks: Answer<KeyedMessageRow>;
  edges: Answer<KeyedMessageRow>;
  last: Answer<LastRow>;
  calls: Answer<KeyedCallRow>;
  jobs: Answer<KeyedJobRow>;
  callClasses: Answer<CallClassRow> & {
    callIdsBySession?: ReadonlyMap<string, ReadonlySet<string>>;
  };
  toolCalls: Answer<ToolCallRow>;
  workerEvents: Answer<WorkerEventRow>;
  stateChanges: Answer<StateChangeRow>;
  admission: Answer<AdmissionRow>;
  pullRequestSpans: Answer<PullRequestSpanRow>;
  ciRuns: Answer<CiRunRow>;
  lostIntervals: Answer<LostIntervalRow>;
  askOpenings: Answer<AskOpeningRow>;
  askCloses: Answer<AskCloseRow>;
};

const unrequested: Missing = { missing: "not read for this session" };
const unavailableExtent: Span = { from: 0, to: 0 };
const sessionKey = (host: string, session: string) => JSON.stringify([host, session]);
const rowKey = (row: HostRow) => sessionKey(row.host, row.session_id);

function indexBy<T>(rows: readonly T[], keyOf: (row: T) => string) {
  const index = new Map<string, T[]>();
  for (const row of rows) {
    const key = keyOf(row);
    const list = index.get(key) ?? [];
    list.push(row);
    index.set(key, list);
  }
  return index;
}

function scoped<T>(answer: Answer<T>, keyOf: (row: T) => string) {
  const scope = new Set(answer.asked);
  const index = indexBy("rows" in answer ? answer.rows : [], keyOf);
  return (key: string): Read<readonly T[]> => {
    if (!scope.has(key)) return unrequested;
    return "refused" in answer ? { missing: answer.refused } : (index.get(key) ?? []);
  };
}

function rowsOf<T>(answer: Answer<T>): readonly T[] {
  return "rows" in answer ? answer.rows : [];
}

function mapRead<T, U>(value: Read<readonly T[]>, read: (rows: readonly T[]) => Read<U>): Read<U> {
  return "missing" in value ? value : read(value);
}

function spanFrom(rows: readonly SpanRow[], sessionId: string): Read<Span> {
  const row = rows[0];
  if (row === undefined)
    return spanMissing(sessionId, "sessions_latest holds no row for the session", "absent");
  const { span_from: from, span_to: to } = row;
  if (
    from === null ||
    to === null ||
    to < from ||
    !Number.isSafeInteger(from) ||
    !Number.isSafeInteger(to) ||
    BigInt(Math.max(Math.abs(from), Math.abs(to))) * 1_000_000n >= OPEN
  ) {
    return spanMissing(
      sessionId,
      `sessions_latest gives no span for the session (${from}, ${to})`,
      "corrupt"
    );
  }
  return { from, to };
}

function spanMissing(
  sessionId: string,
  missing: string,
  defect: "absent" | "corrupt"
): Missing & { source: Source } {
  return { missing, source: { input: "span", key: sessionId, defect } };
}

function prFacts(answers: TimeSplitAnswers): SessionInput["pullRequests"] {
  const { pullRequestSpans: states, ciRuns } = answers;
  if ("refused" in states) return { missing: states.refused };
  const stateScope = new Set(states.asked);
  const ciScope = new Set(ciRuns.asked);
  const facts = pullRequestFacts(
    states.rows.filter((row) => stateScope.has(String(row.pr))),
    rowsOf(ciRuns).filter((row) => ciScope.has(String(row.pull_request)))
  );
  for (const [pr, row] of facts) {
    const key = String(pr);
    if (!ciScope.has(key)) facts.set(pr, { ...row, ciMissing: unrequested });
    else if ("refused" in ciRuns) facts.set(pr, { ...row, ciMissing: { missing: ciRuns.refused } });
  }
  return facts;
}

/** Build the time split's scoped inputs from the actual request keys and returned rows. */
export function assembleSessions(answers: TimeSplitAnswers): Map<string, SessionInput> {
  const spans = scoped(answers.spans, rowKey);
  const sets = scoped(answers.intervals, rowKey);
  const marks = scoped(answers.marks, rowKey);
  const edges = scoped(answers.edges, rowKey);
  const last = scoped(answers.last, rowKey);
  const calls = scoped(answers.calls, rowKey);
  const jobs = scoped(answers.jobs, rowKey);
  const toolCalls = scoped(answers.toolCalls, rowKey);
  const states = scoped(answers.stateChanges, (row) => row.issue_key);
  const stateByIssue = issueStates(rowsOf(answers.stateChanges));
  const admissionScope = new Set(answers.admission.asked);
  const admissionCovered =
    "covered" in answers.admission ? answers.admission.covered : unavailableExtent;
  const admission = rowsOf(answers.admission).filter(
    (row) => row.at_ms < admissionCovered.to && (row.prior || row.at_ms >= admissionCovered.from)
  );
  const admissionByIssue = admissionWaiting(admission);
  // A loop, not a spread: a long window holds more rows than a call takes arguments.
  let admissionKnownFrom: number | null = null;
  for (const { at_ms } of admission)
    if (admissionKnownFrom === null || at_ms < admissionKnownFrom) admissionKnownFrom = at_ms;
  const lostScope = new Set(answers.lostIntervals.asked);
  const lost = indexBy(rowsOf(answers.lostIntervals), rowKey);
  const classes = indexBy(rowsOf(answers.callClasses), rowKey);
  const classScope = new Set(answers.callClasses.asked);
  const pr = prFacts(answers);
  const hostless = indexBy(answers.sessions, (session) => session.sessionId);
  const hostlessKey = (sessionId: string) => {
    const list = hostless.get(sessionId) ?? [];
    const session = list.length === 1 ? list[0] : undefined;
    return session === undefined ? "" : sessionKey(session.host, session.sessionId);
  };
  const workers = scoped(answers.workerEvents, (row) => hostlessKey(row.session));
  const openings = scoped(answers.askOpenings, (row) => hostlessKey(row.session_id));
  const closes = scoped(answers.askCloses, (row) => row.ask_id);
  const result = new Map<string, SessionInput>();
  for (const session of answers.sessions) {
    const { host, sessionId, kind, issue } = session;
    const key = sessionKey(host, sessionId);
    const ambiguous = (hostless.get(sessionId)?.length ?? 0) > 1;
    const readCalls = calls(key);
    const decoded = sessionCalls("missing" in readCalls ? [] : readCalls);
    const worker = ambiguous
      ? { missing: "worker events do not distinguish the session's host" }
      : workers(key);
    let legion: Read<LegionRecords> | null = null;
    if (kind === "worker") {
      if ("missing" in worker) legion = worker;
      else {
        const life = workerLifecycle(worker);
        if (life === undefined) {
          const gap: Missing & { source: Source } = {
            missing: "no Legion launch event for this worker session",
            source: { input: "legion", key: "launch", defect: "absent" },
          };
          legion = gap;
        } else {
          const state = states(life.issue);
          const decodedState = "missing" in state ? undefined : stateByIssue.get(life.issue);
          const project = life.issue.slice(0, life.issue.lastIndexOf("-"));
          const admissionMissing =
            !admissionScope.has(life.issue) && !admissionScope.has(project)
              ? unrequested
              : "refused" in answers.admission
                ? { missing: answers.admission.refused }
                : undefined;
          legion = {
            ...life,
            claims: decodedState?.claims ?? [],
            phases: decodedState?.phases ?? [],
            corrupt: decodedState?.corrupt ?? [],
            admissionWaiting:
              admissionMissing === undefined ? (admissionByIssue.get(life.issue) ?? []) : [],
            admissionKnownFrom: admissionMissing === undefined ? admissionKnownFrom : null,
            ...("missing" in state
              ? { stateMissing: true, stateReadMissing: state }
              : decodedState === undefined
                ? { stateMissing: true }
                : {}),
            ...(admissionMissing === undefined ? {} : { admissionMissing }),
          };
        }
      }
    }
    const asks = mapRead(
      ambiguous ? { missing: "ask openings do not distinguish the session's host" } : openings(key),
      (rows) => {
        const answer: (AskSpan | AskGap)[] = [];
        for (const row of rows) {
          const close = closes(row.ask_id);
          if ("missing" in close) return close;
          answer.push(...(askSpans([row], close).get(sessionId) ?? []));
        }
        return answer;
      }
    );
    const set = mapRead(sets(key), (rows) => {
      const row = newestSets(rows)[0];
      const missing: Missing & { source: Source } = {
        missing: noOkSet,
        source: { input: "set", key: sessionId, defect: "absent" },
      };
      return row === undefined ? missing : intervalsFromRow(row);
    });
    const readJobs = mapRead(jobs(key), (rows) => rows.map(jobFromRow));
    const knownJobs = "missing" in readJobs ? [] : readJobs;
    const targets = "missing" in set ? [] : set.intervals.flatMap((interval) => interval.targets);
    const callIdsBySession = answers.callClasses.callIdsBySession;
    const requestedClassIds = callIdsBySession
      ? callIdsBySession.get(key)
      : classScope.has(key)
        ? undefined
        : classScope;
    const classRows = (classes.get(key) ?? []).filter(
      (row) => requestedClassIds?.has(row.call_id) ?? true
    );
    const askedClasses =
      callIdsBySession?.has(key) ??
      (requestedClassIds === undefined ||
        classRows.length > 0 ||
        targets.some((target) => requestedClassIds.has(target.callId)) ||
        knownJobs.some((job) => "callId" in job && requestedClassIds.has(job.callId)));
    const callClasses = !askedClasses
      ? unrequested
      : "refused" in answers.callClasses
        ? { missing: answers.callClasses.refused }
        : new Map(classRows.map((row) => [row.call_id, row.call_class]));
    result.set(key, {
      kind,
      repository: answers.repository,
      span: mapRead(spans(key), (rows) => spanFrom(rows, sessionId)),
      set,
      messages: mapRead(marks(key), (rows) => rows.map(messageFromRow)),
      edges: mapRead(edges(key), (rows) => rows.map(messageFromRow)),
      lastMessage: mapRead(last(key), ([row]) =>
        row === undefined
          ? null
          : { at: row.last_row[0], role: row.last_row[1], kind: row.last_row[2] }
      ),
      envoyCalls: "missing" in readCalls ? readCalls : decoded.envoyCalls,
      callStarts: new Map(
        ("missing" in readCalls ? [] : readCalls).map((row) => [row.call_id, row.newest[1]])
      ),
      declaredWaits: "missing" in readCalls ? readCalls : decoded.declaredWaits,
      cutCalls: decoded.cutCalls,
      unparsed: decoded.unparsed,
      jobs: readJobs,
      callClasses,
      pullRequests: pr,
      legion,
      lostIntervals:
        issue === null || !lostScope.has(issue)
          ? unrequested
          : "refused" in answers.lostIntervals
            ? { missing: answers.lostIntervals.refused }
            : (lost.get(key) ?? []).map(lostIntervalFromRow),
      asks: asks as SessionInput["asks"],
      toolCalls: mapRead(toolCalls(key), (rows) => rows.map(toolCallFromRow)),
      covered: {
        jobs: "covered" in answers.jobs ? answers.jobs.covered : unavailableExtent,
        admission: admissionCovered,
        ...(requestedClassIds === undefined ? {} : { callClasses: requestedClassIds }),
      },
    });
  }
  return result;
}
