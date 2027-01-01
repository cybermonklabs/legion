import { expect, setSystemTime, spyOn, test, vi } from "bun:test";
import { workTimeClassification } from "../../../shared/timeline";
import { type SurfaceStepContext, surfaceStepBudgetMs } from "../../model";
import { surfaceGenerationRead } from "../../model/surface-steps";
import { partsUnknownOf, type SessionInput, splitSession } from "../../model/time-split";
import { nullPairSessions, nullPairs } from "../../model/unlisted.fixture";
import {
  cutGuardStatements,
  cutHostsSql,
  type OpenLoadWait,
  openLoadWait,
} from "../../sources/cut-guard";
import { type StoreReader, StoreResponseError } from "../../sources/store";
import type { Answer } from "../../sources/time-split-assemble";
import * as assembly from "../../sources/time-split-assemble";
import {
  admissionThreads,
  type WorkerEventRow,
  workerLifecycle,
} from "../../sources/time-split-reads";
import { day, experimentModel, hour, mergesRead } from "./read.fixture";
import {
  admissionPastBudget,
  admissionReserveMs,
  changedTimeSplitSessionsSql,
  dropStaleReadsSql,
  experimentTimeSplitRefresh,
  fillReserveMs,
} from "./time-split-refresh";

const legionReason = "no Legion launch event for this worker session";

test("a session the experiment's issue ties found by a Legion title is a worker, and with no launch event its waits take T1's Legion reason", async () => {
  using model = experimentModel();
  const { db } = model;
  db.run("DELETE FROM experiment_memberships WHERE session_id NOT IN ('measured', 'no-coverage')");
  // `measured` is tied to an issue by its Legion title and has no launch event; `no-coverage`
  // has a launch event and no tie.
  db.run(
    `INSERT INTO memberships VALUES ('ACME-1', 'box-1', 'measured', NULL, 'worker', ?, NULL, '["title"]')`,
    [day.from]
  );
  const sessions = ["measured", "no-coverage"];
  const store: StoreReader = async function* <T>(
    sql: string,
    _params: unknown,
    decode: (row: unknown) => T
  ) {
    if (sql === cutHostsSql)
      yield decode({
        host: "box-1",
        state: "committed",
        loads: 1,
        batch: 1,
        at: 1,
        block: 1,
        hash: "1",
      });
    if (sql.includes("system.columns")) yield decode({ n: "0" });
    for (const session_id of sessions) {
      if (sql.includes("transcripts.sessions_latest"))
        yield decode({
          host: "box-1",
          session_id,
          span_from: String(day.from),
          span_to: String(day.from + hour),
          parent_session: null,
          title: null,
        });
      if (sql.includes("events.session_state_sets"))
        yield decode({
          host: "box-1",
          session_id,
          set_version: "1",
          classifier_version: workTimeClassification.classifierVersion,
          classified_from: String(day.from),
          classified_to: String(day.from + hour),
          in_window: [["message_wait", day.from, day.from + hour, "unknown", []]],
        });
    }
    if (sql.includes("events.legion_worker_events_public"))
      yield decode({
        session: "no-coverage",
        event_kind: "launch",
        at_ms: String(day.from),
        issue_key: "ACME-2",
        worker_role: "worker",
      });
  };
  const context: SurfaceStepContext = {
    db,
    generation: surfaceGenerationRead(db, "experiment_memberships"),
    last: null,
    budgetEndsAt: Date.now() + surfaceStepBudgetMs,
  };
  const assembled = spyOn(assembly, "assembleSessions");
  try {
    const cut = {
      from: day.from,
      to: day.from + hour,
      observedAt: day.from + hour,
      previous: null,
    };
    await experimentTimeSplitRefresh(store).prepare(cut, new AbortController().signal, context);
    const inputs = new Map(
      assembled.mock.results.flatMap(({ value }) => [...(value as Map<string, SessionInput>)])
    );
    const window = {
      fromNs: BigInt(day.from) * 1_000_000n,
      toNs: BigInt(day.from + hour) * 1_000_000n,
    };
    const verdict = (session: string) => {
      const input = inputs.get(JSON.stringify(["box-1", session]));
      if (input === undefined) throw new Error(`the refresh assembled no input for ${session}`);
      const idle = partsUnknownOf(splitSession(input, window)).find(({ part }) => part === "idle");
      return { kind: input.kind, idle: idle?.reason ?? null };
    };
    expect(verdict("measured")).toEqual({ kind: "worker", idle: legionReason });
    // A launch event alone does not make a worker: the ties decide.
    expect(verdict("no-coverage")).toEqual({ kind: "other", idle: null });
  } finally {
    assembled.mockRestore();
  }
});

test("the change read reads the loads once with no FINAL, counts a batch by its newest load, and reads the other tables only at the loaded batches", () => {
  const reads = [...changedTimeSplitSessionsSql.matchAll(/FROM ([\w.]+)( FINAL)?/g)].map(
    ([, relation, final]) => `${relation}${final ?? ""}`
  );
  expect(reads).toEqual([
    "transcripts.loads",
    "events.session_batches",
    "transcripts.resets FINAL",
  ]);
  expect(changedTimeSplitSessionsSql).toContain(
    "HAVING max(loaded_at) < fromUnixTimestamp64Milli({observedAt:Int64}, 'UTC')"
  );
  expect(
    changedTimeSplitSessionsSql.match(/WHERE \(host, batch\) IN \(SELECT arrayJoin\(loaded\)\)/g)
  ).toHaveLength(2);
});

/** The rows the stub store sends for the refresh's admission statement number `statement`. */
type AdmissionStatement = (statement: number, signal: AbortSignal) => AsyncIterable<unknown>;

/**
 * One refresh of the fixture's worker session `no-coverage` (issue ACME-2), whose transcript starts
 * `startedBefore` before the window, with `admission` answering the admission statements and
 * `atRead` seeing each statement first, under the step signal of `step`. Returns the admission
 * answers the refresh gave the
 * assembly; each read it sent: whether it was an admission statement, and its thread count; the
 * admission statements and their execution limits; and the reads its write kept, with their retry.
 */
async function admissionRefresh(
  admission: AdmissionStatement,
  startedBefore = 0,
  atRead: (sql: string) => void = () => undefined,
  step = new AbortController()
) {
  using model = experimentModel();
  const { db } = model;
  db.run("DELETE FROM experiment_memberships WHERE session_id != 'no-coverage'");
  const sent: [boolean, number | undefined][] = [];
  const admissionSql: string[] = [];
  const admissionSeconds: (number | undefined)[] = [];
  let statements = 0;
  const store: StoreReader = async function* <T>(
    sql: string,
    _params: unknown,
    decode: (row: unknown) => T,
    signal: AbortSignal,
    seconds?: number,
    _queryId?: string,
    threads?: number
  ) {
    atRead(sql);
    const isAdmission = sql.includes("kind = 'admission'");
    sent.push([isAdmission, threads]);
    if (sql === cutHostsSql)
      yield decode({
        host: "box-1",
        state: "committed",
        loads: 1,
        batch: 1,
        at: 1,
        block: 1,
        hash: "1",
      });
    if (sql.includes("system.columns")) yield decode({ n: "0" });
    if (sql.includes("transcripts.sessions_latest"))
      yield decode({
        host: "box-1",
        session_id: "no-coverage",
        span_from: String(day.from - startedBefore),
        span_to: String(day.from + hour),
        parent_session: null,
        title: null,
      });
    if (sql.includes("events.legion_worker_events_public"))
      yield decode({
        session: "no-coverage",
        event_kind: "launch",
        at_ms: String(day.from),
        issue_key: "ACME-2",
        worker_role: "worker",
      });
    if (isAdmission) {
      admissionSql.push(sql);
      admissionSeconds.push(seconds);
      for await (const row of admission(statements++, signal)) yield decode(row);
    }
  };
  const context: SurfaceStepContext = {
    db,
    generation: surfaceGenerationRead(db, "experiment_memberships"),
    last: null,
    budgetEndsAt: Date.now() + surfaceStepBudgetMs,
  };
  const assembled = spyOn(assembly, "assembleSessions");
  try {
    const cut = {
      from: day.from,
      to: day.from + hour,
      observedAt: day.from + hour,
      previous: null,
    };
    const write = await experimentTimeSplitRefresh(store).prepare(cut, step.signal, context);
    if (typeof write !== "function") throw new Error("the refresh returned no write");
    write(db, "g");
    return {
      answers: assembled.mock.calls.map(([answers]) => answers.admission),
      sent,
      admissionSql,
      admissionSeconds,
      written: db
        .query<{ session_id: string; retry: number }, []>(
          "SELECT session_id, retry FROM experiment_time_split_reads ORDER BY host, session_id"
        )
        .all(),
    };
  } finally {
    assembled.mockRestore();
  }
}

/** An admission row as the store sends it in `JSONCompactEachRow`: `[at_ms, seq, waiting, prior]`. */
const snapshotRow = (at: number, seq: number, prior: number) => [
  String(at),
  String(seq),
  [],
  prior,
];
const rowCounts = (answers: readonly Answer<unknown>[]) =>
  answers.map((answer) => ("rows" in answer ? answer.rows.length : answer.refused));

test("an admission snapshot that names an issue refuses the project's admission answer, and one without does not; the admission read alone names its thread count", async () => {
  const issued = await admissionRefresh(async function* () {
    yield snapshotRow(day.from, 1, 0);
    yield snapshotRow(day.from + 1, 2, 2);
  });
  expect(issued.answers).toEqual([
    {
      asked: ["ACME"],
      refused:
        "A Legion admission snapshot of project ACME names an issue. T1 reads only admission snapshots with no issue, so this project's admission is unknown.",
    },
  ]);
  const { answers, sent, admissionSql } = await admissionRefresh(async function* () {
    yield snapshotRow(day.from, 1, 0);
  });
  // The read keeps of each waiting list only the issue of the batch's worker.
  expect(admissionSql).toHaveLength(1);
  expect(admissionSql[0]).toContain("has(CAST(['ACME-2'], 'Array(String)'), issue)");
  expect(rowCounts(answers)).toEqual([1]);
  // Four threads, the count measured to keep the read under the store's memory cap; at the store's
  // own count of 16 or 32 threads, a 30-day read reached the cap.
  expect(admissionThreads).toBe(4);
  const all = [...issued.sent, ...sent];
  expect(new Set(all.filter(([admission]) => admission).map(([, threads]) => threads))).toEqual(
    new Set([4])
  );
  expect(all.filter(([admission, threads]) => !admission && threads !== undefined)).toEqual([]);
  // A session that started more than one piece before the window makes the read two statements,
  // and the answer holds the rows of both.
  const pieces = await admissionRefresh(
    async function* (statement) {
      yield snapshotRow(day.from + statement, statement + 1, 0);
    },
    8 * 24 * hour
  );
  expect(rowCounts(pieces.answers)).toEqual([2]);
  expect(pieces.sent.filter(([admission]) => admission)).toEqual([
    [true, 4],
    [true, 4],
  ]);
});

/** A Legion worker event as the store sends it, its time as a string. */
type SentWorkerEvent = Omit<WorkerEventRow, "at_ms"> & { at_ms: string };
const workerEvent = (
  session: string,
  issue: string,
  at: number,
  kind = "launch"
): SentWorkerEvent => ({
  session,
  event_kind: kind,
  at_ms: String(at),
  issue_key: issue,
  worker_role: "worker",
});

/**
 * The admission statements of one refresh of the fixture's sessions `measured` and `no-coverage`,
 * one batch on box-1, whose worker events are `events`.
 */
async function admissionStatements(events: readonly SentWorkerEvent[]) {
  using model = experimentModel();
  const { db } = model;
  db.run("DELETE FROM experiment_memberships WHERE session_id NOT IN ('measured', 'no-coverage')");
  const admissionSql: string[] = [];
  const store: StoreReader = async function* <T>(
    sql: string,
    _params: unknown,
    decode: (row: unknown) => T
  ) {
    if (sql === cutHostsSql)
      yield decode({
        host: "box-1",
        state: "committed",
        loads: 1,
        batch: 1,
        at: 1,
        block: 1,
        hash: "1",
      });
    if (sql.includes("system.columns")) yield decode({ n: "0" });
    if (sql.includes("events.legion_worker_events_public"))
      for (const event of events) yield decode(event);
    if (sql.includes("kind = 'admission'")) {
      admissionSql.push(sql);
      yield decode(snapshotRow(day.from, 1, 0));
    }
  };
  await experimentTimeSplitRefresh(store).prepare(
    { from: day.from, to: day.from + hour, observedAt: day.from + hour, previous: null },
    new AbortController().signal,
    {
      db,
      generation: surfaceGenerationRead(db, "experiment_memberships"),
      last: null,
      budgetEndsAt: Date.now() + surfaceStepBudgetMs,
    }
  );
  return admissionSql;
}

// Fails if the read keeps the issue of only some workers of a project: each other worker's waiting
// list would then be empty, and its admission waiting would read as none, with no reason.
test("the admission read keeps of each waiting list the issue of every worker of the project", async () => {
  // `measured` and `no-coverage` launched on two issues of one project.
  const admissionSql = await admissionStatements([
    workerEvent("measured", "ACME-3", day.from),
    workerEvent("no-coverage", "ACME-2", day.from),
  ]);
  expect(admissionSql).toHaveLength(1);
  expect(admissionSql[0]).toContain("has(CAST(['ACME-2', 'ACME-3'], 'Array(String)'), issue)");
});

// Fails if the read and the assembly choose different launches of a worker launched more than
// once: the read would keep the issue of a launch the assembly does not read, and that worker's
// admission waiting would read as none, with no reason.
test("the admission read keeps of each waiting list the issue of each worker's newest launch, as the assembly chooses it", async () => {
  const events = [
    // `measured` launched three times: its newest launch is neither its first row nor its last.
    workerEvent("measured", "ACME-5", day.from),
    workerEvent("measured", "ACME-7", day.from + 2_000),
    workerEvent("measured", "ACME-6", day.from + 1_000),
    workerEvent("measured", "ACME-4", day.from + 3_000, "end"),
    // `no-coverage` launched twice at one time: the later row is the newer launch.
    workerEvent("no-coverage", "ACME-8", day.from + 500),
    workerEvent("no-coverage", "ACME-9", day.from + 500),
  ];
  const admissionSql = await admissionStatements(events);
  expect(admissionSql).toHaveLength(1);
  expect(admissionSql[0]).toContain("has(CAST(['ACME-7', 'ACME-9'], 'Array(String)'), issue)");
  // The issues the assembly reads for these workers, by its own rule.
  const bySession = Map.groupBy(
    events.map((event) => ({ ...event, at_ms: Number(event.at_ms) })),
    ({ session }) => session
  );
  expect([...bySession.values()].map((rows) => workerLifecycle(rows)?.issue).sort()).toEqual([
    "ACME-7",
    "ACME-9",
  ]);
});

// Fails if the read of one project keeps the issues of the workers of the batch's other projects:
// each project's statements would then read those issues' waiting lists in its own snapshots too.
test("the admission read of each project keeps of each waiting list the issues of that project's workers alone", async () => {
  // `measured` and `no-coverage` launched on issues of two projects in one batch.
  const admissionSql = await admissionStatements([
    workerEvent("measured", "ACME-3", day.from),
    workerEvent("no-coverage", "OTHER-4", day.from),
  ]);
  expect(admissionSql).toHaveLength(2);
  const of = (project: string) =>
    admissionSql.filter((sql) => sql.includes(`project = '${project}'`));
  expect(of("ACME")).toHaveLength(1);
  expect(of("ACME")[0]).toContain("has(CAST(['ACME-3'], 'Array(String)'), issue)");
  expect(of("OTHER")).toHaveLength(1);
  expect(of("OTHER")[0]).toContain("has(CAST(['OTHER-4'], 'Array(String)'), issue)");
});

// Fails if a later statement's refusal keeps the earlier statements' rows as the answer: the
// answer would then end where the refused statement starts, as if the snapshots stopped there.
test("a later admission statement the store refuses refuses the project's whole admission answer", async () => {
  const { answers, sent } = await admissionRefresh(
    async function* (statement) {
      if (statement === 1) throw new StoreResponseError(500, 241, "Code: 241");
      yield snapshotRow(day.from, 1, 0);
    },
    8 * 24 * hour
  );
  expect(answers).toEqual([
    {
      asked: ["ACME"],
      refused: "the store refused the read because it ran out of memory (ClickHouse 241)",
    },
  ]);
  expect(sent.filter(([admission]) => admission)).toHaveLength(2);
});

// Fails if the read or the assembly spreads the rows into one call, which throws a RangeError past
// about 640,000 arguments in Bun 1.4.4 and fails the step instead of answering.
test("an admission statement of a million rows still gives its answer", async () => {
  const count = 1_000_000;
  const { answers } = await admissionRefresh(async function* () {
    for (let i = 0; i < count; i++) yield snapshotRow(day.from + (i % 1000), i, 0);
  });
  expect(rowCounts(answers)).toEqual([count]);
}, 60_000);

/**
 * Rows that answer each admission statement after the statement moves the frozen clock `ms`, or
 * `first` for the first statement.
 */
const paced = (ms: number, first = ms) =>
  async function* (statement: number) {
    setSystemTime(new Date(Date.now() + (statement === 0 ? first : ms)));
    yield snapshotRow(day.from + statement, statement + 1, 0);
  };

/** A statement that answers nothing until its signal stops it. */
async function* hung(_statement: number, signal: AbortSignal): AsyncGenerator<never> {
  signal.throwIfAborted();
  const { promise, reject } = Promise.withResolvers<never>();
  signal.addEventListener("abort", () => reject(signal.reason), { once: true });
  yield await promise;
}

// Fails if the bound holds each statement but not the whole read: each statement here is quick,
// but 26 of them at the pace of those read would pass the read's share of the step budget.
test("an admission read whose pace would pass its share of the step budget is refused before its later statements", async () => {
  const now = Date.now();
  try {
    // A session that started 180 days before the window: the read is 26 statements, and its share
    // ends 50 s after it starts. At 4 s a statement, the second statement gives the pace, and the
    // 24 left would take 96 s of the 42 s left.
    setSystemTime(new Date(now));
    const slow = await admissionRefresh(paced(4_000), 180 * 24 * hour);
    expect(slow.answers).toEqual([{ asked: ["ACME"], refused: admissionPastBudget }]);
    expect(slow.admissionSql).toHaveLength(2);
    expect(slow.written).toEqual([{ session_id: "no-coverage", retry: 1 }]);
    // Its control: at 1 s a statement, all 26 fit, and the store limits each to the time left.
    setSystemTime(new Date(now));
    const quick = await admissionRefresh(paced(1_000), 180 * 24 * hour);
    expect(rowCounts(quick.answers)).toEqual([26]);
    expect(quick.admissionSeconds).toEqual(Array.from({ length: 26 }, (_, read) => 50 - read));
    expect(quick.written).toEqual([{ session_id: "no-coverage", retry: 0 }]);
  } finally {
    setSystemTime();
  }
});

// Fails if the pace counts the first statement, which also reads the predecessor and the check: its
// time taken as every piece's would refuse a read that fits.
test("an admission read whose first statement takes twice as long as each later one is read whole when it fits its share", async () => {
  const now = Date.now();
  try {
    // A session that started 90 days before the window: 13 statements, the first 6 s and each
    // later one 3 s, 42 s in all of the 50 s share. At the first statement's pace, the 12 left
    // would take 72 s of the 44 s left.
    setSystemTime(new Date(now));
    const { answers, admissionSeconds, written } = await admissionRefresh(
      paced(3_000, 6_000),
      90 * 24 * hour
    );
    expect(rowCounts(answers)).toEqual([13]);
    expect(admissionSeconds).toEqual([50, ...Array.from({ length: 12 }, (_, i) => 44 - 3 * i)]);
    expect(written).toEqual([{ session_id: "no-coverage", retry: 0 }]);
  } finally {
    setSystemTime();
  }
});

// Fails if the pace is off by a statement. With 26 statements and a 50 s share, the threshold is
// 50 / 26 = 1.923 s a statement, and the second statement is the first to give the pace.
test("the admission pace refuses a read just over its share after the second statement, and reads one just under it whole", async () => {
  const now = Date.now();
  try {
    // At 1.95 s a statement, after two the 24 left would take 46.8 s of the 46.1 s left.
    setSystemTime(new Date(now));
    const over = await admissionRefresh(paced(1_950), 180 * 24 * hour);
    expect(over.answers).toEqual([{ asked: ["ACME"], refused: admissionPastBudget }]);
    expect(over.admissionSql).toHaveLength(2);
    // At 1.9 s a statement, all 26 take 49.4 s.
    setSystemTime(new Date(now));
    const under = await admissionRefresh(paced(1_900), 180 * 24 * hour);
    expect(rowCounts(under.answers)).toEqual([26]);
  } finally {
    setSystemTime();
  }
});

// Fails if the pace is checked before some statements only: a read whose pieces slow down after
// that check would run on until its share ends, and leave the batches after it no time.
test("an admission read whose pieces slow down after its third statement is refused before the next one, not when its share ends", async () => {
  const now = Date.now();
  try {
    // 26 statements: the first three 1 s each, then 4 s each. After four, the 3 pieces since the
    // first took 6 s, and the 22 left would take 44 s of the 43 s left.
    setSystemTime(new Date(now));
    const slowing = await admissionRefresh(
      async function* (statement) {
        setSystemTime(new Date(Date.now() + (statement < 3 ? 1_000 : 4_000)));
        yield snapshotRow(day.from + statement, statement + 1, 0);
      },
      180 * 24 * hour
    );
    expect(slowing.answers).toEqual([{ asked: ["ACME"], refused: admissionPastBudget }]);
    expect(slowing.admissionSql).toHaveLength(4);
  } finally {
    setSystemTime();
  }
});

// Fails if a read past its share fails the step, or waits for the step's own budget.
test("an admission statement still running when the read's share ends refuses the project's answer, and the step writes", async () => {
  const now = Date.now();
  const endsAt = now + surfaceStepBudgetMs - admissionReserveMs;
  // The batch's earlier reads leave the admission read `left` of its share.
  const leaving = (left: number) => (sql: string) => {
    if (sql.includes("events.legion_worker_events_public")) setSystemTime(new Date(endsAt - left));
  };
  try {
    setSystemTime(new Date(now));
    const stopped = await admissionRefresh(hung, 0, leaving(1_300));
    expect(stopped.answers).toEqual([{ asked: ["ACME"], refused: admissionPastBudget }]);
    expect(stopped.admissionSeconds).toEqual([2]);
    expect(stopped.written).toEqual([{ session_id: "no-coverage", retry: 1 }]);
    // Less than the store's one-second minimum left: no statement is sent.
    setSystemTime(new Date(now));
    const unsent = await admissionRefresh(hung, 0, leaving(999));
    expect(unsent.answers).toEqual([{ asked: ["ACME"], refused: admissionPastBudget }]);
    expect(unsent.admissionSql).toEqual([]);
    expect(unsent.written).toEqual([{ session_id: "no-coverage", retry: 1 }]);
    // Its control: the step's own signal still stops the step, as it stops every other read.
    setSystemTime(new Date(now));
    const step = new AbortController();
    const abortStep = (sql: string) => {
      if (sql.includes("kind = 'admission'")) step.abort(new Error("the step's budget ended"));
    };
    await expect(admissionRefresh(hung, 0, abortStep, step)).rejects.toThrow(
      "the step's budget ended"
    );
  } finally {
    setSystemTime();
  }
});

// Fails if a read that answers before its share ends leaves its timer running: at the share's end
// the timer would stop the signal the read sent its statements with, after the read answered.
test("an admission read that answers before its share ends leaves no timer to stop its statements' signal at the share's end", async () => {
  const now = Date.now();
  const endsAt = now + surfaceStepBudgetMs - admissionReserveMs;
  // The batch's earlier reads leave the admission read 1.1 s of its share.
  const leaving = (sql: string) => {
    if (sql.includes("events.legion_worker_events_public")) setSystemTime(new Date(endsAt - 1_100));
  };
  vi.useFakeTimers();
  try {
    setSystemTime(new Date(now));
    let sentWith: AbortSignal | undefined;
    const quick = await admissionRefresh(
      async function* (_statement, signal) {
        sentWith = signal;
        yield snapshotRow(day.from, 1, 0);
      },
      0,
      leaving
    );
    expect(rowCounts(quick.answers)).toEqual([1]);
    vi.advanceTimersByTime(1_100);
    expect(sentWith?.aborted).toBe(false);
    // Its control: the same move of the clock stops a statement still running at the share's end.
    setSystemTime(new Date(now));
    const sent = Promise.withResolvers<AbortSignal>();
    const stopped = admissionRefresh(
      async function* (statement, signal) {
        sent.resolve(signal);
        yield* hung(statement, signal);
      },
      0,
      leaving
    );
    const running = await sent.promise;
    vi.advanceTimersByTime(1_100);
    expect(running.aborted).toBe(true);
    expect((await stopped).answers).toEqual([{ asked: ["ACME"], refused: admissionPastBudget }]);
  } finally {
    vi.useRealTimers();
    setSystemTime();
  }
});

// Fails if a slow batch's admission read fails the step and loses the batches read before it.
test("a slow batch's admission read refuses its own project's answer, and the step writes every batch", async () => {
  using model = experimentModel();
  const { db } = model;
  // The `forest-exp-a` members are one batch of their repository; `elsewhere` (exp-b) another.
  mergesRead(model);
  db.run(
    `INSERT INTO memberships VALUES ('SLOW-1', 'box-3', 'elsewhere', NULL, 'worker', ?, NULL, '["title"]')`,
    [day.from]
  );
  const now = Date.now();
  const endsAt = now + surfaceStepBudgetMs - admissionReserveMs;
  let slowSent = 0;
  const launch = (session: string, issue: string) => ({
    session,
    event_kind: "launch",
    at_ms: String(day.from),
    issue_key: issue,
    worker_role: "worker",
  });
  const store: StoreReader = async function* <T>(
    sql: string,
    params: Record<string, unknown>,
    decode: (row: unknown) => T,
    signal: AbortSignal
  ) {
    if (sql === cutHostsSql) {
      const hosts = params.hosts as string[];
      // The slow batch's earlier reads leave its admission read 1.2 s of its share.
      if (hosts.includes("box-3")) setSystemTime(new Date(endsAt - 1_200));
      for (const host of hosts)
        yield decode({ host, state: "committed", loads: 1, batch: 1, at: 1, block: 1, hash: "1" });
    }
    if (sql.includes("system.columns")) yield decode({ n: "0" });
    if (sql.includes("events.legion_worker_events_public")) {
      if (sql.includes("'no-coverage'")) yield decode(launch("no-coverage", "ACME-2"));
      if (sql.includes("'elsewhere'")) yield decode(launch("elsewhere", "SLOW-1"));
    }
    if (sql.includes("kind = 'admission'")) {
      if (sql.includes("project = 'SLOW'")) {
        slowSent++;
        yield* hung(0, signal);
      }
      yield decode(snapshotRow(day.from, 1, 0));
    }
  } as StoreReader;
  const assembled = spyOn(assembly, "assembleSessions");
  try {
    setSystemTime(new Date(now));
    const write = await experimentTimeSplitRefresh(store).prepare(
      { from: day.from, to: day.from + hour, observedAt: day.from + hour, previous: null },
      new AbortController().signal,
      {
        db,
        generation: surfaceGenerationRead(db, "experiment_memberships"),
        last: null,
        budgetEndsAt: now + surfaceStepBudgetMs,
      }
    );
    if (typeof write !== "function") throw new Error("the refresh returned no write");
    write(db, "g");
    const asked = assembled.mock.calls
      .map(([answers]) => answers.admission)
      .filter(({ asked }) => asked.length > 0);
    expect(asked.map(({ asked }) => asked)).toEqual([["ACME"], ["SLOW"]]);
    expect(rowCounts(asked)).toEqual([1, admissionPastBudget]);
    // The slow read was sent and stopped when its share ended, not refused before it began.
    expect(slowSent).toBe(1);
    expect(
      db
        .query<{ session_id: string; retry: number }, []>(
          "SELECT session_id, retry FROM experiment_time_split_reads ORDER BY host, session_id"
        )
        .all()
    ).toEqual([
      { session_id: "measured", retry: 0 },
      { session_id: "no-coverage", retry: 0 },
      { session_id: "uncounted", retry: 0 },
      { session_id: "unmeasured", retry: 0 },
      { session_id: "elsewhere", retry: 1 },
    ]);
  } finally {
    setSystemTime();
    assembled.mockRestore();
  }
});

/**
 * The most cut-guard statements a test store below answers in one refresh; the refreshes here send
 * at most 9. The clock moves only when the guard sleeps, so a guard that polled without sleeping
 * would poll at one time without end. Past the cap the store throws, and the test fails by name
 * instead of running until its timeout.
 */
const guardStatementCap = 200;

/** Counts the cut-guard statements of one refresh and throws past `guardStatementCap`. */
function guardStatementCount() {
  let count = 0;
  return (sql: string) => {
    if (cutGuardStatements.includes(sql) && ++count > guardStatementCap)
      throw new Error(
        `The cut guard sent more than ${guardStatementCap} statements: it polls without sleeping.`
      );
  };
}

/**
 * One refresh of the fixture's worker session `no-coverage` whose cut is a minute old, so the cut
 * guard waits for an open load until the cut is 30 minutes old unless told otherwise. Its admission
 * read ends 3 s before its share of the step budget does. The guard sees a load open from the end
 * of the admission read, or with `atFirstCheck` from the batch's first check, until
 * `commitsAfterMs` later. The step's budget stops the step when it ends, as the step's runner does.
 * Returns the reads its write kept, with their retry, the guard's log lines, how far past the
 * admission read's share the clock stood when the refresh returned, and every statement sent but
 * the cut guard's own.
 */
async function openLoadRefresh(commitsAfterMs: number, atFirstCheck = false) {
  using model = experimentModel();
  const { db } = model;
  db.run("DELETE FROM experiment_memberships WHERE session_id != 'no-coverage'");
  const now = day.from + hour + 60_000;
  setSystemTime(new Date(now));
  const budgetEndsAt = now + surfaceStepBudgetMs;
  const endsAt = budgetEndsAt - admissionReserveMs;
  const step = new AbortController();
  const lines: string[] = [];
  const wait: OpenLoadWait = {
    ...openLoadWait,
    now: Date.now,
    // The guard sleeps only while time is left, so each sleep is above 0 ms. A sleep of 0 ms or
    // less would poll again at the same frozen time, or move the clock back, and never end.
    sleep: async (ms) => {
      if (!(ms > 0)) throw new RangeError(`The cut guard asked to sleep ${ms} ms.`);
      setSystemTime(new Date(Date.now() + ms));
      if (Date.now() >= budgetEndsAt) step.abort(new Error("the step's budget ended"));
      step.signal.throwIfAborted();
    },
    log: (line) => lines.push(line),
  };
  let openFrom = atFirstCheck ? now : Number.POSITIVE_INFINITY;
  const sent: string[] = [];
  const countGuard = guardStatementCount();
  const store: StoreReader = async function* <T>(
    sql: string,
    _params: unknown,
    decode: (row: unknown) => T
  ) {
    countGuard(sql);
    if (!cutGuardStatements.includes(sql)) sent.push(sql);
    if (sql === cutHostsSql) {
      yield decode({
        host: "box-1",
        state: "committed",
        loads: 1,
        batch: 1,
        at: 1,
        block: 1,
        hash: "1",
      });
      if (Date.now() >= openFrom && Date.now() < openFrom + commitsAfterMs)
        yield decode({
          host: "box-1",
          state: "open",
          loads: 1,
          batch: 2,
          at: 1,
          block: 0,
          hash: "",
        });
    }
    if (sql.includes("system.columns")) yield decode({ n: "0" });
    if (sql.includes("events.legion_worker_events_public"))
      yield decode({
        session: "no-coverage",
        event_kind: "launch",
        at_ms: String(day.from),
        issue_key: "ACME-2",
        worker_role: "worker",
      });
    if (sql.includes("kind = 'admission'")) {
      setSystemTime(new Date(endsAt - 3_000));
      if (!atFirstCheck) openFrom = Date.now();
      yield decode(snapshotRow(day.from, 1, 0));
    }
  };
  const write = await experimentTimeSplitRefresh(store, { openLoadWait: wait }).prepare(
    { from: day.from, to: day.from + hour, observedAt: day.from + hour, previous: null },
    step.signal,
    {
      db,
      generation: surfaceGenerationRead(db, "experiment_memberships"),
      last: null,
      budgetEndsAt,
    }
  );
  if (typeof write !== "function") throw new Error("the refresh returned no write");
  write(db, "g");
  return {
    written: db
      .query<{ session_id: string; retry: number }, []>(
        "SELECT session_id, retry FROM experiment_time_split_reads ORDER BY host, session_id"
      )
      .all(),
    lines,
    pastShareMs: Date.now() - endsAt,
    sent,
  };
}

// Fails if the cut guard's second check waits for an open load past the batch's share of the step
// budget: the step's budget then ends the step, and every batch it read is lost.
test("the cut guard's second check stops waiting for an open load when the batch's share of the step budget ends, and the step writes", async () => {
  try {
    const stopped = await openLoadRefresh(Number.POSITIVE_INFINITY);
    expect(stopped.written).toEqual([{ session_id: "no-coverage", retry: 1 }]);
    expect(stopped.pastShareMs).toBe(0);
    expect(stopped.lines).toEqual([
      "Activity stopped waiting at the cut for the load of box-1 (batch 2) to commit after 3 s: the read has no time left to wait.",
    ]);
    // Its control: a load that commits inside the share is still waited for, and proves the read.
    const waited = await openLoadRefresh(2_000);
    expect(waited.written).toEqual([{ session_id: "no-coverage", retry: 0 }]);
    expect(waited.lines).toEqual([
      "Activity waited 3 s at the cut for the load of box-1 (batch 2) to commit (wait 1 of 3).",
    ]);
  } finally {
    setSystemTime();
  }
});

// Fails if a first check that refuses lets the batch send its statements, or waits for an open load
// past the last time a batch may start.
test("the cut guard's first check stops waiting for an open load when no batch may start any more, and the batch then sends none of its statements", async () => {
  try {
    const refused = await openLoadRefresh(Number.POSITIVE_INFINITY, true);
    expect(refused.written).toEqual([{ session_id: "no-coverage", retry: 1 }]);
    // It stops `fillReserveMs` before the budget ends, before the admission read's share does.
    expect(refused.pastShareMs).toBe(admissionReserveMs - fillReserveMs);
    expect(refused.lines).toEqual([
      "Activity stopped waiting at the cut for the load of box-1 (batch 2) to commit after 40 s: the read has no time left to wait.",
    ]);
    // The step reads whether the store has the facts column before its batches; the batch sends
    // nothing.
    expect(refused.sent.filter((sql) => !sql.includes("system.columns"))).toEqual([]);
    // Its control: a load that commits during the first check's wait proves the batch, which then
    // sends its statements, the admission read's among them.
    const proven = await openLoadRefresh(2_000, true);
    expect(proven.written).toEqual([{ session_id: "no-coverage", retry: 0 }]);
    expect(proven.lines).toEqual([
      "Activity waited 5 s at the cut for the load of box-1 (batch 2) to commit (wait 1 of 3).",
    ]);
    expect(proven.sent.some((sql) => sql.includes("kind = 'admission'"))).toBe(true);
  } finally {
    setSystemTime();
  }
});

/**
 * One refresh of the fixture's worker session `no-coverage` whose batch's first cut-guard check
 * sees a load open from the step's start until `commitsAfterMs` later, and whose every other
 * statement takes `readMs`. The step's budget stops the step when it ends, as the step's runner
 * does. Returns whether the step wrote, the reads it kept, the guard's lines and the statements
 * sent but the guard's own and the facts column check.
 */
async function lateCommitRefresh(commitsAfterMs: number, readMs: number) {
  using model = experimentModel();
  const { db } = model;
  db.run("DELETE FROM experiment_memberships WHERE session_id != 'no-coverage'");
  const now = day.from + hour + 60_000;
  setSystemTime(new Date(now));
  const budgetEndsAt = now + surfaceStepBudgetMs;
  const step = new AbortController();
  const lines: string[] = [];
  const expire = () => {
    if (Date.now() >= budgetEndsAt) step.abort(new Error("the step's budget ended"));
    step.signal.throwIfAborted();
  };
  const wait: OpenLoadWait = {
    ...openLoadWait,
    now: Date.now,
    // As in openLoadRefresh: each sleep is above 0 ms, and one of 0 ms or less would never end.
    sleep: async (ms) => {
      if (!(ms > 0)) throw new RangeError(`The cut guard asked to sleep ${ms} ms.`);
      setSystemTime(new Date(Date.now() + ms));
      expire();
    },
    log: (line) => lines.push(line),
  };
  const sent: string[] = [];
  const countGuard = guardStatementCount();
  const store: StoreReader = async function* <T>(
    sql: string,
    _params: unknown,
    decode: (row: unknown) => T
  ) {
    countGuard(sql);
    if (sql === cutHostsSql) {
      yield decode({
        host: "box-1",
        state: "committed",
        loads: 1,
        batch: 1,
        at: 1,
        block: 1,
        hash: "1",
      });
      if (Date.now() < now + commitsAfterMs)
        yield decode({
          host: "box-1",
          state: "open",
          loads: 1,
          batch: 2,
          at: 1,
          block: 0,
          hash: "",
        });
      return;
    }
    if (cutGuardStatements.includes(sql)) return;
    if (sql.includes("system.columns")) {
      yield decode({ n: "0" });
      return;
    }
    sent.push(sql);
    setSystemTime(new Date(Date.now() + readMs));
    expire();
    if (sql.includes("events.legion_worker_events_public"))
      yield decode({
        session: "no-coverage",
        event_kind: "launch",
        at_ms: String(day.from),
        issue_key: "ACME-2",
        worker_role: "worker",
      });
    if (sql.includes("kind = 'admission'")) yield decode(snapshotRow(day.from, 1, 0));
  };
  try {
    const write = await experimentTimeSplitRefresh(store, { openLoadWait: wait }).prepare(
      { from: day.from, to: day.from + hour, observedAt: day.from + hour, previous: null },
      step.signal,
      {
        db,
        generation: surfaceGenerationRead(db, "experiment_memberships"),
        last: null,
        budgetEndsAt,
      }
    );
    if (typeof write !== "function") throw new Error("the refresh returned no write");
    write(db, "g");
    return {
      outcome: "wrote",
      written: db
        .query<{ session_id: string; retry: number }, []>(
          "SELECT session_id, retry FROM experiment_time_split_reads ORDER BY host, session_id"
        )
        .all(),
      lines,
      sent: sent.length,
    };
  } catch (error) {
    return {
      outcome: `failed: ${(error as Error).message}`,
      written: [],
      lines,
      sent: sent.length,
    };
  }
}

// Fails if the batch's first check waits for an open load past the last time a batch may start: a
// load that commits after it lets the batch start statements that then run past the step's budget,
// which ends the step, and every batch it read is lost.
test("a load at the batch's first check that commits after no batch may start any more refuses the batch, and the step writes", async () => {
  try {
    // The load commits 45 s into the step, between the last start (40 s) and the end of the
    // admission read's share (50 s); each statement takes 1.5 s.
    const late = await lateCommitRefresh(45_000, 1_500);
    expect(late.outcome).toBe("wrote");
    expect(late.written).toEqual([{ session_id: "no-coverage", retry: 1 }]);
    expect(late.sent).toBe(0);
    expect(late.lines).toEqual([
      "Activity stopped waiting at the cut for the load of box-1 (batch 2) to commit after 40 s: the read has no time left to wait.",
    ]);
    // Its control: a load that commits before the last start proves the batch, whose statements of
    // 1.5 s each then fit in the step.
    const early = await lateCommitRefresh(30_000, 1_500);
    expect(early.outcome).toBe("wrote");
    expect(early.written).toEqual([{ session_id: "no-coverage", retry: 0 }]);
    expect(early.sent).toBeGreaterThan(0);
  } finally {
    setSystemTime();
  }
});

test("the stale-read delete keeps each read a member pair with a null could name, as NOT IN does", () => {
  using model = experimentModel();
  const add = model.db.query(
    "INSERT INTO experiment_time_split_reads VALUES (?, ?, 0, 10, NULL, NULL, NULL, 0)"
  );
  for (const [host, session] of nullPairSessions) add.run(host, session);
  model.db.run(dropStaleReadsSql, [0, nullPairs, "[]"]);
  expect(
    model.db
      .query("SELECT host, session_id FROM experiment_time_split_reads ORDER BY host, session_id")
      .values()
  ).toEqual([
    ["box-1", "listed"],
    ["box-1", "named-by-null"],
    ["box-9", "any"],
  ]);
});
