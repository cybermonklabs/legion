import { expect, spyOn, test } from "bun:test";
import { workTimeClassification } from "../../../shared/timeline";
import { type SurfaceStepContext, surfaceStepBudgetMs } from "../../model";
import { surfaceGenerationRead } from "../../model/surface-steps";
import { partsUnknownOf, type SessionInput, splitSession } from "../../model/time-split";
import { nullPairSessions, nullPairs } from "../../model/unlisted.fixture";
import { cutHostsSql } from "../../sources/cut-guard";
import { type StoreReader, StoreResponseError } from "../../sources/store";
import type { Answer } from "../../sources/time-split-assemble";
import * as assembly from "../../sources/time-split-assemble";
import { admissionThreads } from "../../sources/time-split-reads";
import { day, experimentModel, hour } from "./read.fixture";
import {
  changedTimeSplitSessionsSql,
  dropStaleReadsSql,
  experimentTimeSplitRefresh,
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
 * `startedBefore` before the window, with `admission` answering the admission statements. Returns
 * the admission answers the refresh gave the assembly, and each read it sent: whether it was an
 * admission statement, and its thread count.
 */
async function admissionRefresh(admission: AdmissionStatement, startedBefore = 0) {
  using model = experimentModel();
  const { db } = model;
  db.run("DELETE FROM experiment_memberships WHERE session_id != 'no-coverage'");
  const sent: [boolean, number | undefined][] = [];
  const admissionSql: string[] = [];
  let statements = 0;
  const store: StoreReader = async function* <T>(
    sql: string,
    _params: unknown,
    decode: (row: unknown) => T,
    signal: AbortSignal,
    _seconds?: number,
    _queryId?: string,
    threads?: number
  ) {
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
    await experimentTimeSplitRefresh(store).prepare(cut, new AbortController().signal, context);
    return {
      answers: assembled.mock.calls.map(([answers]) => answers.admission),
      sent,
      admissionSql,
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
