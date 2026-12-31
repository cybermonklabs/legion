import { afterEach, expect, spyOn, test } from "bun:test";
import type { Selection } from "../../../shared/contract";
import { workTimeClassification } from "../../../shared/timeline";
import { type Model, openModel } from "../../model";
import type { Migration } from "../../model/schema";
import { workHours } from "../../model/work-sums";
import { withSelection } from "../../selection";
import { createSources } from "../../sources";
import type { StoreReader } from "../../sources/store";
import type { SurfaceDependencies } from "../../surface-modules";
import { TimelineRead, unrecordedRole } from "../timeline/read";
import { migrations as timelineMigrations } from "../timeline/storage";
import type { Complete } from "./gateway";
import { answer, type JobUpdate, runJob } from "./job";
import { createQuery } from "./query";

const window = { from: "2025-01-01T04:15:00.000Z", to: "2025-01-01T05:45:00.000Z" };
const from = Date.parse(window.from);
const to = Date.parse(window.to);
const minute = 60_000;
const issue: Selection = { scope: { kind: "roots", roots: ["DEMO-1"] }, window };
const experiment: Selection = { scope: { kind: "experiments", ids: ["exp-alpha"] }, window };
const session = "session-a";
const models: Model[] = [];
afterEach(() => {
  for (const model of models.splice(0)) model.close();
});

const store: StoreReader = () => {
  throw new Error("Unexpected store read");
};

function fixture(migrations: readonly Migration[] = []): SurfaceDependencies & { model: Model } {
  const model = openModel(":memory:", migrations);
  models.push(model);
  const { db } = model;
  db.run(
    `UPDATE generation SET id = 'fixture', session_spans_generation_id = 'fixture',
      membership_claims_generation_id = 'fixture', work_sums_generation_id = 'fixture',
      uncounted_work_generation_id = 'fixture', start_at = ?, end_at = ?, observed_at = ?, published_at = ?`,
    [from - 30 * minute, to + 30 * minute, to + 30 * minute, to + 30 * minute]
  );
  db.run(
    "INSERT INTO issues VALUES ('DEMO-1', 'DEMO', 'Root', 'open'), ('DEMO-2', 'DEMO', 'Child', 'open')"
  );
  db.run("INSERT INTO issue_ancestors VALUES ('DEMO-1', 'DEMO-2')");
  for (const source of ["memberships", "experiment membership"]) {
    db.run("INSERT INTO coverage VALUES (?, NULL, ?, 'complete', NULL, ?)", [source, to, to]);
  }
  for (const host of ["host-a", "host-b"]) {
    db.run("INSERT INTO session_spans VALUES (?, ?, ?, ?)", [
      host,
      session,
      from - 15 * minute,
      to + 15 * minute,
    ]);
    db.run(
      "INSERT INTO experiment_memberships VALUES ('exp-alpha', ?, ?, NULL, NULL, ?, ?, '[\"experiment_path\"]')",
      [host, session, from, to]
    );
    db.run("INSERT INTO coverage VALUES ('transcripts', ?, ?, 'complete', NULL, ?)", [
      host,
      to,
      to,
    ]);
  }
  for (const key of ["DEMO-1", "DEMO-2"]) {
    db.run("INSERT INTO memberships VALUES (?, 'host-a', ?, NULL, NULL, ?, NULL, '[\"claim\"]')", [
      key,
      session,
      from,
    ]);
  }
  db.run(
    "INSERT INTO memberships VALUES ('DEMO-1', 'host-b', ?, NULL, NULL, ?, NULL, '[\"title\"]')",
    [session, from]
  );
  for (const [key, start, stop] of [
    ["DEMO-1", -15, 30],
    ["DEMO-1", 45, 105],
    ["DEMO-2", 55, 65],
  ] as const) {
    db.run("INSERT INTO membership_claims VALUES (?, 'host-a', ?, ?, ?)", [
      key,
      session,
      from + start * minute,
      from + stop * minute,
    ]);
  }
  db.run("INSERT INTO session_work_coverage VALUES ('host-a', ?, ?)", [session, to]);
  db.run("INSERT INTO uncounted_work VALUES ('host-b', ?, 'waiting')", [session]);
  for (const [state, start, end, tag] of [
    ["model", -15, 15, workTimeClassification.classifierVersion],
    ["tool_work", 15, 25, workTimeClassification.classifierVersion],
    ["message_wait", 25, 50, workTimeClassification.classifierVersion],
    ["parked", 50, 60, workTimeClassification.classifierVersion],
    ["stalled", 60, 70, workTimeClassification.classifierVersion],
    ["interrupted", 70, 80, workTimeClassification.classifierVersion],
    ["outside_classifier", 80, 85, ""],
    ["residual_gap", 85, 105, ""],
  ] as const) {
    for (const { hour, ms, slope, edges } of workHours(
      [from + start * minute],
      [from + end * minute],
      from - 15 * minute
    )) {
      db.run("INSERT INTO work_hours VALUES ('host-a', ?, ?, ?, ?, ?, ?, ?)", [
        session,
        hour,
        state,
        tag,
        ms,
        slope,
        edges,
      ]);
    }
  }
  for (const offset of [0, 3, 22]) {
    db.run("INSERT INTO activity VALUES ('host-a', ?, ?, 2)", [session, from + offset * minute]);
  }
  return { model, sources: createSources({}, store), store };
}

function ask(
  deps: SurfaceDependencies,
  selection: Selection,
  question: string,
  complete: Complete
) {
  return answer(
    deps,
    {
      type: "run",
      id: "07859af4-4b77-4007-9390-d7017aaabe11",
      input: { question, mode: "exploratory" },
      selection,
      deadline: Date.now() + 5_000,
    },
    () => undefined,
    createQuery({ complete })
  ).then((result) => result.answer);
}

function responses(
  sql: string,
  text: string | null = "The query returned recorded rows.",
  reports: "measured_time" | "span" | "other" = "measured_time"
) {
  let calls = 0;
  const complete: Complete = async () =>
    ++calls === 1 || text === null ? { sql, reports } : { text };
  return { complete, calls: () => calls };
}

const wrongIssueTime =
  "SELECT l.issue_key, sum(t.waiting_ms) AS waiting_ms FROM session_links l JOIN session_time t USING (host, session_id) GROUP BY l.issue_key";
const activityAsTime = "SELECT count(DISTINCT at) AS waiting_ms FROM session_activity";
const wrongColumn = "SELECT absent AS waiting_ms FROM session_time";

// Fails if a plan refusal ends the question or the repair loses the rejected statement and its reason.
test.each([
  {
    name: "an issue join",
    selection: issue,
    first: wrongIssueTime,
    second: `SELECT sum(t.waiting_ms) AS waiting_ms
      FROM issue_session_time t JOIN session_links l USING (issue_key, host, session_id)
      WHERE issue_key = 'DEMO-2'`,
    reason: /repeats.*issue_session_time.*session_links.*issue_key.*host.*session_id/i,
    expected: 300_000,
  },
  {
    name: "activity points",
    selection: experiment,
    first: activityAsTime,
    second: "SELECT sum(waiting_ms) AS waiting_ms FROM session_time",
    reason: /activity points.*moments.*session_time/i,
    expected: 2_100_000,
  },
])("the SQL writer repairs $name once", async ({ selection, first, second, reason, expected }) => {
  const calls: unknown[] = [];
  const complete: Complete = async (_, input) => {
    calls.push(JSON.parse(input));
    if (calls.length === 1) return { sql: first, reports: "measured_time" };
    if (calls.length === 2) return { sql: second, reports: "measured_time" };
    return { text: "The result is measured waiting time." };
  };
  const result = ask(fixture(), selection, "How much waiting time was recorded?", complete);
  await expect(result.then((answer) => answer.queries.at(-1)?.rows)).resolves.toEqual([
    { waiting_ms: expected },
  ]);
  expect(calls).toHaveLength(3);
  expect(calls[1]).toMatchObject({
    previousSql: first,
    sqliteError: expect.stringMatching(reason),
  });
  expect(calls[2]).toMatchObject({ sql: second, rows: [{ waiting_ms: expected }] });
});

// Fails if plan and SQLite refusals spend separate retry budgets or the final plan error leaks SQL names.
test.each([
  { name: "two SQLite failures", proposals: [wrongColumn, wrongColumn], code: "invalid_sql" },
  {
    name: "two plan refusals",
    proposals: [wrongIssueTime, wrongIssueTime],
    code: "unsupported_question",
  },
  {
    name: "a SQLite failure then a plan refusal",
    proposals: [wrongColumn, wrongIssueTime],
    code: "unsupported_question",
  },
  {
    name: "a plan refusal then a SQLite failure",
    proposals: [wrongIssueTime, wrongColumn],
    code: "invalid_sql",
  },
])("$name use the same two SQL attempts", async ({ proposals, code }) => {
  let calls = 0;
  const complete: Complete = async () => ({ sql: proposals[calls++], reports: "measured_time" });
  const refused = await ask(
    fixture(),
    issue,
    "How much waiting time was recorded?",
    complete
  ).catch((cause: unknown) => cause);
  expect(refused).toMatchObject({ status: 422, code });
  expect(calls).toBe(2);
  if (code === "unsupported_question") {
    expect(refused).toHaveProperty("message", expect.stringMatching(/time by issue/i));
    expect(refused).not.toHaveProperty(
      "message",
      expect.stringMatching(
        /\b(?:session_time|issue_session_time|session_links|issue_key|session_id)\b/
      )
    );
  }
});

// Fails if a final plan refusal loses its internal reason or exposes it in the job's public error.
test("a final plan refusal records the job ID and reason only in the service log", async () => {
  const terminal = Promise.withResolvers<JobUpdate>();
  const id = "07859af4-4b77-4007-9390-d7017aaabe11";
  const log = spyOn(console, "warn").mockImplementation(() => {});
  try {
    await runJob(
      fixture(),
      {
        receive: (handler) =>
          handler({
            type: "run",
            id,
            selection: issue,
            input: { question: "How much waiting time was recorded?", mode: "exploratory" },
            deadline: Date.now() + 5_000,
          }),
        send: (message) => {
          const update = message as JobUpdate;
          if (update.type === "complete" || update.type === "failed") terminal.resolve(update);
        },
      },
      createQuery({ complete: async () => ({ sql: wrongIssueTime, reports: "measured_time" }) })
    );
    expect(await terminal.promise).toMatchObject({
      type: "failed",
      error: { code: "unsupported_question", message: expect.stringMatching(/time by issue/i) },
    });
    expect(log.mock.calls).toEqual([
      [expect.any(String), { id, reason: expect.stringContaining("issue_session_time") }],
    ]);
  } finally {
    log.mockRestore();
  }
});

// Fails if the time copy rounds its window, counts overlapping claims twice, or certifies an unmeasured session.
test.each([
  { scope: "experiment", selection: experiment, waiting: 2_100_000 },
  { scope: "issue", selection: issue, waiting: 1_200_000 },
])(
  "$scope time uses the classifier parts inside the belonging periods and window",
  async ({ selection, waiting }) => {
    const deps = fixture();
    const listing = ask(
      deps,
      selection,
      "How much time did the sessions spend working and waiting?",
      responses("SELECT * FROM session_time ORDER BY host").complete
    );
    const result = await listing.catch((cause: unknown) => cause);
    expect(result).toHaveProperty("kind", "exploratory");
    const { queries, text } = await listing;
    expect(queries[0]?.rows).toEqual([{ table: "session_time", rows: 1 }]);
    expect(queries.at(-1)?.rows).toEqual([
      {
        host: "host-a",
        session_id: session,
        work_ms: 1_500_000,
        waiting_ms: waiting,
        stalled_ms: 600_000,
        interrupted_ms: 600_000,
        outside_classifier_ms: 300_000,
        residual_gap_ms: 300_000,
        unknown_ms: 0,
      },
    ]);
    expect(text).toMatch(partialTime);
    const total = await ask(
      deps,
      selection,
      "How much waiting time was recorded?",
      responses("SELECT sum(waiting_ms) AS waiting_ms FROM session_time").complete
    );
    expect(total.queries.at(-1)?.rows).toEqual([{ waiting_ms: waiting }]);
    expect(total.text).toMatch(partialTime);
  }
);

// Fails if an opened activity table is allowed to supply a duration or disallowed for a question about moments.
test("activity timestamps answer when a session was active but do not answer how long it waited", async () => {
  const deps = fixture();
  const sql = "SELECT count(DISTINCT at) AS points FROM session_activity";
  for (const query of [
    sql,
    `SELECT count(DISTINCT a.at) AS points, sum(t.waiting_ms) AS waiting_ms
      FROM session_activity a CROSS JOIN session_time t USING (host, session_id)`,
  ]) {
    const refused = responses(query, null);
    await expect(
      ask(deps, experiment, "How much time did the sessions spend waiting?", refused.complete)
    ).rejects.toMatchObject({
      status: 422,
      code: "unsupported_question",
      message: expect.stringMatching(/could not read measured time/i),
    });
    expect(refused.calls()).toBe(2);
  }
  const result = await ask(
    deps,
    experiment,
    "When were the sessions active?",
    responses(sql, undefined, "other").complete
  );
  expect(result.queries.at(-1)?.rows).toEqual([{ points: 3 }]);
});

// Fails if an amount of time can be answered from activity points by changing the question's wording.
test.each([
  { question: "Which session spent the most time working?", reports: "measured_time" },
  { question: "How much did the sessions spend working?", reports: "measured_time" },
  { question: "Which experiment took the most time?", reports: "span" },
  { question: "How many seconds did the sessions run?", reports: "span" },
  { question: "Which session ran longest?", reports: "span" },
])(
  "an amount of time cannot come from activity points ($question)",
  async ({ question, reports }) => {
    const model = responses(
      "SELECT count(DISTINCT at) AS active_minutes FROM session_activity",
      null,
      reports
    );
    await expect(ask(fixture(), experiment, question, model.complete)).rejects.toMatchObject({
      status: 422,
      code: "unsupported_question",
    });
    expect(model.calls()).toBe(2);
  }
);

// Fails if words about work or a selected experiment name turn a membership question into a duration.
test.each([
  {
    question: "Which issues were worked on?",
    selection: issue,
    sql: "SELECT DISTINCT issue_key FROM session_links ORDER BY issue_key",
    rows: [{ issue_key: "DEMO-1" }, { issue_key: "DEMO-2" }],
  },
  {
    question: "Which sessions worked on DEMO-2?",
    selection: issue,
    sql: "SELECT DISTINCT host FROM session_links",
    rows: [{ host: "host-a" }],
  },
  {
    question: "Which issues are waiting for review?",
    selection: issue,
    sql: "SELECT issue_key FROM issues ORDER BY issue_key",
    rows: [{ issue_key: "DEMO-1" }, { issue_key: "DEMO-2" }],
  },
  {
    question: "Which sessions does idle-ablation have?",
    selection: {
      ...experiment,
      scope: { kind: "experiments", ids: ["idle-ablation"] },
    } as Selection,
    sql: "SELECT DISTINCT session_id FROM experiment_sessions",
    rows: [{ session_id: session }],
  },
])(
  "a non-duration question still answers ($question)",
  async ({ question, selection, sql, rows }) => {
    const deps = fixture();
    deps.model.db.run("UPDATE experiment_memberships SET experiment_id = 'idle-ablation'");
    const model = responses(sql, undefined, "other");
    await expect(
      ask(deps, selection, question, model.complete).then((answer) => answer.queries.at(-1)?.rows)
    ).resolves.toEqual([...rows]);
  }
);

// Fails if a label distinguishes elapsed time in prose but not in the SQL it admits.
test("an elapsed-span answer needs recorded endpoints even if the query reads classifier data", async () => {
  const result = ask(
    fixture(),
    experiment,
    "Which session ran longest?",
    responses("SELECT max(work_ms) AS duration_ms FROM session_time", null, "span").complete
  );
  await expect(result).rejects.toMatchObject({ status: 422, code: "unsupported_question" });
});

// Fails if a literal or a table name can stand in for either real span endpoint.
test("a duration query requires measured time or both actual session span endpoints", async () => {
  const deps = fixture();
  const question = "How long were the session spans?";
  for (const [selection, table] of [
    [issue, "session_links"],
    [experiment, "experiment_sessions"],
  ] as const) {
    for (const sql of [
      `SELECT count(*) AS n, 'session_time' AS fake FROM ${table}`,
      `SELECT started_at, 'ended_at' AS label FROM ${table}`,
      "WITH session_time AS (SELECT 1 AS work_ms) SELECT work_ms FROM session_time",
    ]) {
      await expect(
        ask(deps, selection, question, responses(sql, null, "span").complete)
      ).rejects.toMatchObject({
        status: 422,
        code: "unsupported_question",
      });
    }
    const span = await ask(
      deps,
      selection,
      "How long were the session spans?",
      responses(
        `WITH spans AS (SELECT started_at AS first, ended_at AS last FROM ${table} WHERE host = 'host-a')
       SELECT max(unixepoch(last) - unixepoch(first)) AS seconds, 'session_activity' AS label FROM spans`,
        undefined,
        "span"
      ).complete
    );
    expect(span.queries.at(-1)?.rows).toEqual([{ seconds: 7_200, label: "session_activity" }]);
  }
});

// Fails if the elapsed transcript span is accepted as a source for classified waiting time.
test("a recorded session span cannot answer how much time it spent waiting", async () => {
  const deps = fixture();
  const model = responses(
    "SELECT unixepoch(ended_at) - unixepoch(started_at) AS seconds FROM experiment_sessions",
    null
  );
  await expect(
    ask(deps, experiment, "How much waiting time was recorded?", model.complete)
  ).rejects.toMatchObject({
    status: 422,
    code: "unsupported_question",
  });
  expect(model.calls()).toBe(2);
});

// Fails if opening session_time without reading any time column can justify a duration.
test("a session count or a literal duration cannot justify measured time", async () => {
  const deps = fixture();
  for (const sql of [
    "SELECT count(*) AS work_ms FROM session_time",
    "SELECT 'waiting_ms' AS label, 3000 AS work_ms FROM session_time LIMIT 1",
  ]) {
    const model = responses(sql, null);
    await expect(
      ask(deps, experiment, "Which hosts ran sessions?", model.complete)
    ).rejects.toMatchObject({
      status: 422,
      code: "unsupported_question",
    });
    expect(model.calls()).toBe(2);
  }
});

// Fails if Ask reads beyond the verified cutoff or drops recorded time with an unknown classifier.
test("session time keeps recorded parts within the verified cutoff", async () => {
  const deps = fixture();
  const { db } = deps.model;
  const query = () =>
    ask(
      deps,
      experiment,
      "How much working time was recorded?",
      responses("SELECT work_ms, unknown_ms FROM session_time WHERE host = 'host-a'").complete
    );
  db.run("UPDATE session_work_coverage SET complete_through = ?", [from + 85 * minute]);
  db.run("UPDATE session_spans SET to_at = ? WHERE host = 'host-a'", [from + 20 * minute]);
  await expect(query().then(({ queries }) => queries.at(-1)?.rows)).resolves.toEqual([
    { work_ms: 1_200_000, unknown_ms: 0 },
  ]);

  db.run("UPDATE session_work_coverage SET complete_through = ?", [from + 18 * minute]);
  db.run("UPDATE session_spans SET to_at = ? WHERE host = 'host-a'", [from + 45 * minute]);
  expect((await query()).queries.at(-1)?.rows).toEqual([{ work_ms: 1_080_000, unknown_ms: 0 }]);
  db.run(
    "UPDATE coverage SET complete_through = NULL WHERE host = 'host-a' AND source = 'transcripts'"
  );
  expect((await query()).queries.at(-1)?.rows).toEqual([{ work_ms: 1_080_000, unknown_ms: 0 }]);
  db.run(
    "UPDATE work_hours SET classifier_tag = 'older' WHERE host = 'host-a' AND state = 'model'"
  );
  expect((await query()).queries.at(-1)?.rows).toEqual([{ work_ms: 180_000, unknown_ms: 900_000 }]);
  db.run("DELETE FROM work_hours");
  expect((await query()).queries.at(-1)?.rows).toEqual([]);
});

const partialTime =
  /^In this selection \(not only the sessions this answer counts\): 1 session is not measured yet and not counted\./;

// Fails if an SQL filter or count can hide unmeasured sessions or leave their counts out of the summary.
test.each([
  {
    name: "a wait band",
    sql: "SELECT count(*) AS n FROM session_time WHERE waiting_ms BETWEEN 600000 AND 3600000",
    row: { n: 1 },
  },
  {
    name: "a comparison of waiting and working time",
    sql: "SELECT count(*) AS n FROM session_time WHERE waiting_ms > work_ms",
    row: { n: 1 },
  },
  {
    name: "a total filtered to one host",
    sql: "SELECT sum(waiting_ms) AS waiting_ms FROM session_time WHERE host = 'host-a'",
    row: { waiting_ms: 2_100_000 },
  },
  {
    name: "a count of sessions with measured waiting time",
    question: "How many sessions have measured waiting time?",
    sql: "SELECT count(waiting_ms) AS n FROM session_time",
    row: { n: 1 },
  },
])(
  "a time answer for $name discloses the selection coverage first",
  async ({ question, sql, row }) => {
    const summary = "Here are the measured results.";
    const calls: unknown[] = [];
    const complete: Complete = async (_, input) => {
      calls.push(JSON.parse(input));
      return calls.length === 1 ? { sql, reports: "other" } : { text: summary };
    };
    const result = await ask(
      fixture(),
      experiment,
      question ?? "What does the waiting time show?",
      complete
    );
    expect(result.queries.at(-1)?.rows).toEqual([row]);
    expect(result.text).toMatch(partialTime);
    expect(result.text.endsWith(summary)).toBe(true);
    expect(calls).toHaveLength(2);
    expect(calls[1]).toMatchObject({
      timeCoverage: [
        selectionNotes,
        "1 session is not measured yet and not counted.",
        "1 of 2 sessions with incomplete work coverage.",
      ],
    });
  }
);

// Fails if an empty or zero result over incomplete measurements reaches the summary model.
test.each([
  {
    name: "a count of zero beside a NULL sum",
    sql: "SELECT count(*) AS sessions, sum(waiting_ms) AS waiting_ms FROM session_time WHERE host = 'host-b'",
    rows: [{ sessions: 0, waiting_ms: null }],
  },
  {
    name: "printf of an empty sum",
    sql: "SELECT printf('%.2f', sum(waiting_ms) / 60000.0) AS minutes FROM session_time WHERE host = 'host-b'",
    rows: [{ minutes: "0.00" }],
  },
  {
    // A text cell counts neither as zero nor as nonzero, even when it holds a number.
    name: "a nonzero time formatted as text",
    sql: "SELECT printf('%.2f', sum(waiting_ms) / 60000.0) AS minutes FROM session_time",
    rows: [{ minutes: "35.00" }],
  },
  {
    name: "an unmeasured experiment group",
    secondExperiment: true,
    sql: `SELECT e.experiment_id, count(t.host) AS sessions, sum(t.waiting_ms) AS waiting_ms
      FROM experiment_sessions e LEFT JOIN session_time t USING (host, session_id)
      WHERE e.experiment_id = 'exp-beta' GROUP BY e.experiment_id`,
    rows: [{ experiment_id: "exp-beta", sessions: 0, waiting_ms: null }],
  },
  {
    name: "an empty list",
    sql: "SELECT host FROM session_time WHERE waiting_ms > 1000000000",
    rows: [],
  },
  {
    name: "a text-only list of hosts that waited more than they worked",
    sql: "SELECT host FROM session_time WHERE waiting_ms > work_ms",
    rows: [{ host: "host-a" }],
  },
])("the server reports unknown for $name", async ({ secondExperiment, sql, rows }) => {
  const deps = fixture();
  let selection = experiment;
  if (secondExperiment) {
    deps.model.db.run(
      "UPDATE experiment_memberships SET experiment_id = 'exp-beta' WHERE host = 'host-b'"
    );
    selection = { ...experiment, scope: { kind: "experiments", ids: ["exp-alpha", "exp-beta"] } };
  }
  const summary = "The answer was zero.";
  const model = responses(sql, summary, "other");
  const result = await ask(deps, selection, "What does the waiting time show?", model.complete);
  expect(result.queries.at(-1)?.rows).toEqual([...rows]);
  expect(result.text).toMatch(partialTime);
  expect(result.text).toMatch(/result is unknown/i);
  expect(result.text).not.toContain(summary);
  expect(model.calls()).toBe(1);
});

// Fails if a text cell that looks like a number, such as an ID, makes a time result known.
test("an ID that looks like a number does not make a time result known", async () => {
  const deps = fixture();
  deps.model.db.run("UPDATE experiment_memberships SET experiment_id = '42'");
  const summary = "Experiment 42 has measured time.";
  const model = responses(
    `SELECT DISTINCT e.experiment_id FROM experiment_sessions e
      JOIN session_time t USING (host, session_id)`,
    summary,
    "other"
  );
  const result = await ask(
    deps,
    { ...experiment, scope: { kind: "experiments", ids: ["42"] } },
    "Which experiments have measured time?",
    model.complete
  );
  expect(result.queries.at(-1)?.rows).toEqual([{ experiment_id: "42" }]);
  expect(result.text).toMatch(partialTime);
  expect(result.text).toMatch(/result is unknown/i);
  expect(result.text).not.toContain(summary);
  expect(model.calls()).toBe(1);
});

// Fails if an empty time relation still contains unmeasured rows or reports a known count.
test("with no measured sessions the time relation is empty and its zero count is unknown", async () => {
  const deps = fixture();
  deps.model.db.run("DELETE FROM session_work_coverage");
  deps.model.db.run("INSERT INTO uncounted_work VALUES ('host-a', ?, 'waiting')", [session]);
  const model = responses("SELECT count(*) AS n FROM session_time", "No sessions.", "other");
  const result = await ask(
    deps,
    experiment,
    "How many sessions have measured time?",
    model.complete
  );
  expect(result.queries[0]?.rows).toEqual([{ table: "session_time", rows: 0 }]);
  expect(result.queries.at(-1)?.rows).toEqual([{ n: 0 }]);
  expect(result.text).toStartWith(
    `${selectionNotes} 2 sessions are not measured yet and not counted. `
  );
  expect(result.text).toMatch(/result is unknown/i);
  expect(model.calls()).toBe(1);
});

// Fails if a zero over a fully measured selection receives a caveat or bypasses the model.
test("a fully measured time result keeps the model's answer even when zero rows match", async () => {
  const deps = fixture();
  deps.model.db.run("DELETE FROM experiment_memberships WHERE host = 'host-b'");
  const summary = "No measured sessions matched the condition.";
  const model = responses(
    "SELECT count(*) AS n FROM session_time WHERE waiting_ms = 0",
    summary,
    "other"
  );
  const result = await ask(
    deps,
    experiment,
    "How many sessions had no waiting time?",
    model.complete
  );
  expect(result.queries.at(-1)?.rows).toEqual([{ n: 0 }]);
  expect(result.text).toBe(summary);
  expect(model.calls()).toBe(2);
});

// Fails if processing a time result evaluates rows beyond the receipt limit.
test("time reads stop at the bounded receipt even when later rows would fail", async () => {
  const entries = JSON.stringify(Array.from({ length: 64 }, (_, index) => index));
  const model = responses(`SELECT CASE WHEN j.value = 63 THEN abs(-9223372036854775808)
    ELSE t.waiting_ms END AS waiting_ms
    FROM session_time t CROSS JOIN json_each('${entries}') j WHERE host = 'host-a'`);
  const reading = ask(fixture(), experiment, "What does the waiting time show?", model.complete);
  const outcome = await reading.catch((cause: unknown) => cause);
  expect(outcome).toHaveProperty("kind", "exploratory");
  const result = await reading;
  expect(result.queries.at(-1)?.truncated).toBe(true);
  expect(result.queries.at(-1)?.rows).toHaveLength(50);
  expect(result.text).toMatch(partialTime);
});

// Fails if a time-only answer omits source coverage for any participating host.
test("session_time receipts include the participating hosts' transcript coverage", async () => {
  const result = await ask(
    fixture(),
    experiment,
    "How much waiting time was recorded?",
    responses("SELECT sum(waiting_ms) AS waiting_ms FROM session_time", undefined, "measured_time")
      .complete
  );
  expect(result.queries[0]?.source).toMatch(/server.*work-hour rows.*Timeline/i);
  const hosts = result.receipt.coverage
    .filter(({ source }) => source === "transcripts")
    .map(({ host }) => host)
    .sort();
  expect(hosts).toEqual(["host-a", "host-b"]);
});

// Fails if Ask builds the time copy for a query that only needs recorded session membership.
test("queries that do not open session_time do not read classifier rows", async () => {
  const deps = fixture();
  deps.model.db.run("DROP TABLE work_hours");
  const model = responses("SELECT count(*) AS n FROM experiment_sessions", undefined, "other");
  const result = await ask(deps, experiment, "Which sessions were recorded?", model.complete);
  expect(result.queries[0]?.rows).toEqual([{ table: "experiment_sessions", rows: 2 }]);
  expect(result.queries.at(-1)?.rows).toEqual([{ n: 2 }]);
});

const timeRow = (issueKey: string, parts: Record<string, number>) => ({
  issue_key: issueKey,
  host: "host-a",
  session_id: session,
  work_ms: parts.work,
  waiting_ms: parts.waiting,
  stalled_ms: parts.stalled,
  interrupted_ms: parts.interrupted,
  outside_classifier_ms: parts.outsideClassifier,
  residual_gap_ms: parts.residualGap,
  unknown_ms: parts.unknown,
});

// Fails if issue_session_time gives an issue the session's time from another issue's periods, or
// departs from the Timeline's per-issue figures.
test("issue_session_time gives each linked session the time inside that issue's own periods, as the Timeline does", async () => {
  const deps = fixture(timelineMigrations);
  const model = responses("SELECT * FROM issue_session_time ORDER BY issue_key, host");
  const result = await ask(
    deps,
    issue,
    "How much time did the sessions spend working and waiting?",
    model.complete
  );
  const rows = result.queries.at(-1)?.rows;
  expect(rows).toEqual([
    timeRow("DEMO-1", {
      work: 1_500_000,
      waiting: 1_200_000,
      stalled: 600_000,
      interrupted: 600_000,
      outsideClassifier: 300_000,
      residualGap: 300_000,
      unknown: 0,
    }),
    timeRow("DEMO-2", {
      work: 0,
      waiting: 300_000,
      stalled: 300_000,
      interrupted: 0,
      outsideClassifier: 0,
      residualGap: 0,
      unknown: 0,
    }),
  ]);
  const timeline = withSelection(deps.model, issue, (selection) => {
    const read = new TimelineRead(deps.model, selection);
    return ["DEMO-1", "DEMO-2"].map((key) => {
      const sessions = read.sessions(key, unrecordedRole, null, 10);
      const parts = read.sessionMeasures(key, sessions).get(JSON.stringify(["host-a", session]));
      return {
        session: timeRow(key, parts?.timeByPart ?? {}),
        issue: timeRow(key, read.issueMeasures([key]).get(key)?.timeByPart ?? {}),
      };
    });
  });
  expect(rows).toEqual(timeline.map(({ session }) => session));
  // host-b is not measured, so each issue row of the Timeline holds host-a's time alone.
  expect(rows).toEqual(timeline.map(({ issue }) => issue));
  expect(result.text).toMatch(partialTime);
  expect(model.calls()).toBe(2);

  const total = await ask(
    deps,
    issue,
    "How much waiting time was recorded?",
    responses("SELECT sum(waiting_ms) AS waiting_ms FROM session_time").complete
  );
  expect(total.queries.at(-1)?.rows).toEqual([{ waiting_ms: 1_200_000 }]);
});

function partialMeasurementFixture() {
  const deps = fixture(timelineMigrations);
  const { db } = deps.model;
  db.run("UPDATE memberships SET role = 'tester' WHERE issue_key = 'DEMO-1'");
  db.run("UPDATE membership_claims SET from_at = ?, to_at = ? WHERE issue_key = 'DEMO-2'", [
    from + 35 * minute,
    from + 42 * minute,
  ]);
  for (const [host, experimentId, through, split] of [
    ["host-c", "exp-alpha", to, 70],
    ["host-d", "exp-beta", from + 55 * minute, 30],
  ] as const) {
    db.run("INSERT INTO session_spans VALUES (?, ?, ?, ?)", [host, session, from, to]);
    db.run(
      "INSERT INTO memberships VALUES ('DEMO-1', ?, ?, NULL, 'tester', ?, NULL, '[\"title\"]')",
      [host, session, from]
    );
    db.run(
      "INSERT INTO experiment_memberships VALUES (?, ?, ?, NULL, NULL, ?, ?, '[\"experiment_path\"]')",
      [experimentId, host, session, from, to]
    );
    db.run("INSERT INTO coverage VALUES ('transcripts', ?, ?, 'complete', NULL, ?)", [
      host,
      to,
      to,
    ]);
    db.run("INSERT INTO session_work_coverage VALUES (?, ?, ?)", [host, session, through]);
    for (const [state, start, end] of [
      ["model", 0, split],
      ["message_wait", split, 90],
    ] as const) {
      for (const { hour, ms, slope, edges } of workHours(
        [from + start * minute],
        [from + end * minute],
        from
      )) {
        db.run("INSERT INTO work_hours VALUES (?, ?, ?, ?, ?, ?, ?, ?)", [
          host,
          session,
          hour,
          state,
          workTimeClassification.classifierVersion,
          ms,
          slope,
          edges,
        ]);
      }
    }
  }
  db.run("INSERT INTO session_work_history VALUES ('fixture', 'host-c', ?, ?, ?, 1, '1', '2')", [
    session,
    from + 20 * minute,
    from + 80 * minute,
  ]);
  db.run("INSERT INTO coverage VALUES ('intervals', 'host-d', ?, 'partial', ?, ?)", [
    from + 55 * minute,
    "The host's work import stops before the end of the window.",
    from + 55 * minute,
  ]);
  db.run(
    "INSERT INTO experiment_memberships VALUES ('exp-beta', 'host-c', ?, NULL, NULL, ?, ?, '[\"experiment_path\"]')",
    [session, from, to]
  );
  return deps;
}

// Fails if either time table drops the measured part of an open or remeasured session.
test.each([
  {
    scope: "role",
    selection: issue,
    relation: `issue_session_time JOIN session_links USING (issue_key, host, session_id)
      WHERE issue_key = 'DEMO-1' AND role = 'tester'`,
    waiting: 3_300_000,
  },
  {
    scope: "issue",
    selection: issue,
    relation: "issue_session_time WHERE issue_key = 'DEMO-1'",
    waiting: 3_300_000,
  },
  {
    scope: "project",
    selection: { scope: { kind: "project", project: "DEMO" }, window },
    relation: "session_time",
    waiting: 3_720_000,
  },
  {
    scope: "experiments",
    selection: { scope: { kind: "experiments", ids: ["exp-alpha", "exp-beta"] }, window },
    relation: "session_time",
    waiting: 4_200_000,
  },
] satisfies { scope: string; selection: Selection; relation: string; waiting: number }[])(
  "$scope totals keep the same measured work as the Timeline",
  async ({ scope, selection, relation, waiting }) => {
    const deps = partialMeasurementFixture();
    const result = await ask(
      deps,
      selection,
      "How much time did the sessions spend working and waiting?",
      responses(
        `SELECT count(*) AS sessions, sum(work_ms) AS work_ms, sum(waiting_ms) AS waiting_ms FROM ${relation}`
      ).complete
    );
    const timeline = withSelection(deps.model, selection, (selected) => {
      const read = new TimelineRead(deps.model, selected);
      const keys = scope === "experiments" ? ["exp-alpha", "exp-beta"] : ["DEMO-1", "DEMO-2"];
      const measured = new Set<string>();
      for (const key of scope === "role" || scope === "issue" ? keys.slice(0, 1) : keys) {
        const roles = read
          .roles(key, null, Number.POSITIVE_INFINITY)
          .roles.filter(({ role }) => scope !== "role" || role === "tester");
        for (const { role } of roles) {
          const sessions = read.sessions(key, role, null, 10);
          for (const [id, { timeByPart }] of read.sessionMeasures(key, sessions)) {
            if (timeByPart !== null) measured.add(id);
          }
        }
      }
      const totals =
        scope === "role"
          ? read
              .roles("DEMO-1", null, Number.POSITIVE_INFINITY)
              .roles.find(({ role }) => role === "tester")
          : scope === "issue"
            ? read.issueMeasures(["DEMO-1"]).get("DEMO-1")
            : read.totals(false).totals;
      return { totals, counted: measured.size };
    });
    expect(timeline.totals).toMatchObject({
      sessions: 4,
      partialWorkSessions: 3,
      timeByPart: { work: 6_300_000, waiting },
    });
    const rows = result.queries.at(-1)?.rows;
    expect(rows).toEqual([{ sessions: 3, work_ms: 6_300_000, waiting_ms: waiting }]);
    expect(rows).toEqual([
      {
        sessions: timeline.counted,
        work_ms: timeline.totals?.timeByPart?.work,
        waiting_ms: timeline.totals?.timeByPart?.waiting,
      },
    ]);
  }
);

const roleTimeSql = `SELECT count(*) AS sessions, sum(work_ms) AS work_ms, sum(waiting_ms) AS waiting_ms
  FROM issue_session_time JOIN session_links USING (issue_key, host, session_id)
  WHERE issue_key = 'DEMO-1' AND role = 'tester'`;
const roleSessionsSql = `SELECT host, session_id, issue_key FROM session_links
  WHERE issue_key = 'DEMO-1' AND role = 'tester'`;
const selectionNotes = "In this selection (not only the sessions this answer counts):";

function roleMeasurementFixture() {
  const deps = partialMeasurementFixture();
  const { db } = deps.model;
  db.run("UPDATE memberships SET role = 'worker' WHERE host = 'host-d'");
  db.run("INSERT INTO session_work_history VALUES ('fixture', 'host-d', ?, ?, ?, 1, '1', '2')", [
    session,
    from,
    from + 55 * minute,
  ]);
  db.run(
    "UPDATE memberships SET evidence = '[\"claim\"]' WHERE issue_key = 'DEMO-1' AND host = 'host-c'"
  );
  db.run("INSERT INTO membership_claims VALUES ('DEMO-1', 'host-c', ?, ?, ?)", [
    session,
    from + 30 * minute,
    from + 75 * minute,
  ]);
  db.run(
    "INSERT INTO memberships VALUES ('DEMO-2', 'host-c', ?, NULL, 'worker', ?, NULL, '[\"title\"]')",
    [session, from]
  );
  return deps;
}

test.each([
  {
    scope: "an issue",
    selection: issue,
    source: "memberships",
    sql: "SELECT sum(work_ms) AS work_ms FROM issue_session_time WHERE issue_key = 'DEMO-1'",
  },
  {
    scope: "a role",
    selection: issue,
    source: "memberships",
    sql: roleTimeSql,
  },
  {
    scope: "a project",
    selection: { scope: { kind: "project", project: "DEMO" }, window },
    source: "memberships",
    sql: "SELECT sum(work_ms) AS work_ms FROM session_time",
  },
  {
    scope: "an experiment",
    selection: experiment,
    source: "experiment membership",
    sql: "SELECT sum(work_ms) AS work_ms FROM session_time",
  },
  {
    scope: "an issue with zero interrupted time",
    selection: issue,
    source: "memberships",
    sql: "SELECT coalesce(sum(interrupted_ms), 0) AS interrupted_ms FROM issue_session_time WHERE issue_key = 'DEMO-2'",
  },
] satisfies { scope: string; selection: Selection; source: string; sql: string }[])(
  "unproved membership withholds measured time for $scope",
  async ({ selection, source, sql }) => {
    const deps = roleMeasurementFixture();
    const question = "How much time did the sessions record?";
    const measured = await ask(
      deps,
      selection,
      question,
      responses(sql, undefined, "other").complete
    );
    expect(measured.queries.at(-1)?.rows).toHaveLength(1);
    deps.model.db.run(
      "UPDATE coverage SET through = ?, complete_through = ?, state = 'partial' WHERE source = ?",
      [to - 1, to - 1, source]
    );
    const model = responses(sql, "The query returned recorded time.", "other");
    await expect(ask(deps, selection, question, model.complete)).rejects.toMatchObject({
      status: 503,
      code: "source_unavailable",
    });
    expect(model.calls()).toBe(1);
  }
);

// Fails if the opening counts another role, uses another issue's periods, or misses incomplete work.
test.each([
  { name: "with transcript coverage", missingCut: false, partial: 2, label: "2 of 3 sessions" },
  { name: "without a transcript cutoff", missingCut: true, partial: 3, label: "3 sessions" },
])(
  "time coverage follows the role and issue named by the session query $name",
  async ({ missingCut, partial, label }) => {
    const deps = roleMeasurementFixture();
    if (missingCut)
      deps.model.db.run(
        "UPDATE coverage SET complete_through = NULL WHERE host = 'host-a' AND source = 'transcripts'"
      );
    const summary = "The query returned the tester sessions.";
    let calls = 0;
    const result = await ask(deps, issue, "How long did the testers of DEMO-1 wait?", async () =>
      ++calls === 1
        ? { sql: roleTimeSql, sessions_sql: roleSessionsSql, reports: "measured_time" }
        : { text: summary }
    );
    const { note, totals } = withSelection(deps.model, issue, (selection) => {
      const read = new TimelineRead(deps.model, selection);
      return {
        note: read
          .coverage({ issue: "DEMO-1", role: "tester" })
          .coverage.find(({ source }) => source === "work being measured again")?.detail,
        totals: read
          .roles("DEMO-1", null, Number.POSITIVE_INFINITY)
          .roles.find(({ role }) => role === "tester"),
      };
    });
    expect(note).toBe(
      "1 session is being measured again. The total includes 0.67 hours from its earlier measurement. Those hours can still change."
    );
    expect(totals).toMatchObject({
      sessions: 3,
      partialWorkSessions: partial,
      timeByPart: { work: 3_900_000, waiting: 1_500_000 },
    });
    expect(result.queries.at(-1)?.rows).toEqual([
      { sessions: 2, work_ms: totals?.timeByPart?.work, waiting_ms: totals?.timeByPart?.waiting },
    ]);
    expect(result.queries.at(-2)).toMatchObject({
      sql: roleSessionsSql,
      rows: expect.arrayContaining([{ host: "host-b", session_id: session, issue_key: "DEMO-1" }]),
    });
    expect(result.text).toBe(
      `1 session is not measured yet and not counted. ${note} ${label} with incomplete work coverage. ${summary}`
    );
    expect(calls).toBe(2);
  }
);

// Fails if unavailable session identities make Ask present selection notes as answer-specific.
test.each([
  { name: "missing", sessions_sql: undefined },
  { name: "has an invalid field", sessions_sql: 42 },
  {
    name: "fails at runtime",
    sessions_sql:
      "SELECT host, session_id, issue_key FROM session_links WHERE abs(-9223372036854775808)",
  },
  {
    name: "returns no rows",
    sessions_sql: "SELECT host, session_id, issue_key FROM session_links WHERE role = 'absent'",
  },
  {
    name: "omits the issue key for time per issue",
    sessions_sql:
      "SELECT host, session_id FROM session_links WHERE issue_key = 'DEMO-1' AND role = 'tester'",
  },
])(
  "time coverage identifies the selection when the session query $name",
  async ({ sessions_sql }) => {
    const summary = "The query returned the tester sessions.";
    let calls = 0;
    const result = await ask(
      roleMeasurementFixture(),
      issue,
      "How long did the testers of DEMO-1 wait?",
      async () =>
        ++calls === 1
          ? {
              sql: roleTimeSql,
              ...(sessions_sql ? { sessions_sql } : {}),
              reports: "measured_time",
            }
          : { text: summary }
    );
    expect(result.text).toStartWith(
      `${selectionNotes} 1 session is not measured yet and not counted.`
    );
    expect(result.text).toContain(
      "2 sessions are being measured again. The total includes 1.33 hours"
    );
    expect(result.text).toEndWith(summary);
    expect(calls).toBe(2);
  }
);

// Fails if a runtime session-list fallback loses the SQLite reason and job ID in the service log.
test("a read-time fallback logs the job ID and reason", async () => {
  const log = spyOn(console, "warn").mockImplementation(() => {});
  try {
    let calls = 0;
    const result = await ask(
      roleMeasurementFixture(),
      issue,
      "How long did the testers of DEMO-1 wait?",
      async () =>
        ++calls === 1
          ? {
              sql: roleTimeSql,
              sessions_sql:
                "SELECT host, session_id, issue_key FROM session_links WHERE abs(-9223372036854775808)",
              reports: "measured_time",
            }
          : { text: "Recorded tester waiting time." }
    );
    expect(result.text).toStartWith(selectionNotes);
    expect(result.text).toEndWith("Recorded tester waiting time.");
    expect(calls).toBe(2);
    expect(log.mock.calls).toEqual([
      [
        "Ask refused a SQL plan",
        { id: "07859af4-4b77-4007-9390-d7017aaabe11", reason: "integer overflow" },
      ],
    ]);
  } finally {
    log.mockRestore();
  }
});

// Fails if Ask accepts a session query that reads a duration instead of retrying exactly once.
test("a session query that reads a time column is refused and repaired once", async () => {
  const inputs: unknown[] = [];
  const complete: Complete = async (_, input) => {
    inputs.push(JSON.parse(input));
    if (inputs.length === 1) {
      return {
        sql: roleTimeSql,
        reports: "measured_time",
        sessions_sql: "SELECT host, session_id FROM issue_session_time WHERE waiting_ms > 0",
      };
    }
    if (inputs.length === 2) {
      return { sql: roleTimeSql, sessions_sql: roleSessionsSql, reports: "measured_time" };
    }
    return { text: "The query returned the tester sessions." };
  };
  const result = await ask(
    roleMeasurementFixture(),
    issue,
    "How long did the testers of DEMO-1 wait?",
    complete
  ).catch((cause: unknown) => cause);
  expect(inputs).toHaveLength(3);
  expect(inputs[1]).toMatchObject({
    sqliteError: expect.stringMatching(/sessions_sql.*time columns/i),
  });
  expect(result).toHaveProperty(
    "text",
    expect.stringContaining("1 session is being measured again.")
  );
});

// Fails if a session list only sees the measured rows and can hide unmeasured testers.
test.each([
  { relation: "issue_session_time", filter: " WHERE issue_key = 'DEMO-1'", calls: 2 },
  { relation: "session_time", filter: "", calls: 2 },
  {
    relation: "session_links",
    filter: " WHERE issue_key = 'DEMO-1' AND role = 'tester'",
    calls: 1,
  },
])(
  "a zero for testers with a session list from $relation cannot hide unmeasured sessions",
  async ({ relation, filter, calls }) => {
    const deps = roleMeasurementFixture();
    deps.model.db.run("DELETE FROM work_hours WHERE host = 'host-a'");
    const sql = `SELECT coalesce(sum(interrupted_ms), 0) AS interrupted_ms
    FROM issue_session_time JOIN session_links USING (issue_key, host, session_id)
    WHERE issue_key = 'DEMO-1' AND role = 'tester'`;
    const columns =
      relation === "session_time" ? "host, session_id" : "host, session_id, issue_key";
    const sessions_sql = `SELECT ${columns} FROM ${relation}${filter}`;
    const inputs: unknown[] = [];
    const result = await ask(
      deps,
      issue,
      "How long were the testers of DEMO-1 interrupted?",
      async (_, input) => {
        inputs.push(JSON.parse(input));
        if (inputs.length === 1) return { sql, sessions_sql, reports: "measured_time" };
        return inputs.length === 2 && calls === 2
          ? { sql, sessions_sql: roleSessionsSql, reports: "measured_time" }
          : { text: "No recorded interruptions." };
      }
    ).catch((cause: unknown) => cause);
    expect(inputs).toHaveLength(calls);
    if (calls === 2)
      expect(inputs[1]).toMatchObject({
        sqliteError: expect.stringMatching(/sessions_sql.*time tables/i),
      });
    expect(result).toHaveProperty(
      "text",
      expect.stringMatching(
        /^1 session is not measured yet and not counted.*So the result is unknown\.$/
      )
    );
    expect(result).toHaveProperty(
      "queries",
      expect.arrayContaining([expect.objectContaining({ sql, rows: [{ interrupted_ms: 0 }] })])
    );
  }
);

// Fails if a final refusal of the session query throws or loses its diagnosis in the job log.
test("two session query refusals keep the answer and log the reason", async () => {
  const proposal = {
    sql: roleTimeSql,
    sessions_sql: "SELECT host, session_id, issue_key FROM issue_session_time WHERE waiting_ms > 0",
    reports: "measured_time",
  };
  const log = spyOn(console, "warn").mockImplementation(() => {});
  try {
    let calls = 0;
    const result = await ask(
      roleMeasurementFixture(),
      issue,
      "How long did the testers of DEMO-1 wait?",
      async () => (++calls <= 2 ? proposal : { text: "The query returned the tester sessions." })
    ).catch((cause: unknown) => cause);
    expect(result).toHaveProperty("text", expect.stringContaining(selectionNotes));
    expect(calls).toBe(3);
    expect(log.mock.calls).toEqual([
      [
        "Ask refused a SQL plan",
        {
          id: "07859af4-4b77-4007-9390-d7017aaabe11",
          reason: expect.stringMatching(/sessions_sql.*time tables/i),
        },
      ],
    ]);
  } finally {
    log.mockRestore();
  }
});

// Fails if a zero is treated as known when a measured session is incomplete or the stamp is stale.
test.each([
  { name: "an open session", open: true, stale: false, companion: true },
  {
    name: "an open session and a nonzero session count",
    open: true,
    stale: false,
    companion: true,
    count: true,
  },
  { name: "an open session with selection-wide notes", open: true, stale: false, companion: false },
  { name: "a stale uncounted-work stamp", open: false, stale: true, companion: true },
])("a measured zero is unknown with $name", async ({ open, stale, companion, count }) => {
  const deps = fixture(timelineMigrations);
  const { db } = deps.model;
  db.run("DELETE FROM experiment_memberships WHERE host = 'host-b'");
  if (open) db.run("UPDATE session_work_coverage SET complete_through = ?", [from + 20 * minute]);
  if (stale) db.run("UPDATE generation SET uncounted_work_generation_id = 'older'");
  const sql = `SELECT ${count ? "count(*) AS sessions, " : ""}coalesce(sum(waiting_ms), 0) AS waiting_ms
    FROM session_time WHERE waiting_ms = 0`;
  let calls = 0;
  const result = await ask(deps, experiment, "How much waiting time was recorded?", async () =>
    ++calls === 1
      ? {
          sql,
          ...(companion && { sessions_sql: "SELECT host, session_id FROM experiment_sessions" }),
          reports: "measured_time",
        }
      : { text: "No waiting time was recorded." }
  );
  expect(result.queries.at(-1)?.rows).toEqual([
    count ? { sessions: 1, waiting_ms: 0 } : { waiting_ms: 0 },
  ]);
  if (open) expect(result.text).toContain("1 session with incomplete work coverage.");
  if (!companion) expect(result.text).toStartWith(selectionNotes);
  if (stale)
    expect(result.text).toContain("The number of sessions without measured work is unknown");
  expect(result.text).toEndWith("So the result is unknown.");
  expect(calls).toBe(1);
});

// Fails if identical host gaps repeat or omit the hosts whose imports lag.
test("an identical gap names both participating hosts once", async () => {
  const deps = partialMeasurementFixture();
  deps.model.db.run(`INSERT INTO coverage SELECT source, 'host-c', through, state, detail, complete_through
    FROM coverage WHERE source = 'intervals' AND host = 'host-d'`);
  const result = await ask(
    deps,
    issue,
    "How much waiting time was recorded?",
    responses("SELECT sum(waiting_ms) AS waiting_ms FROM session_time").complete
  );
  expect(result.text).toContain(
    "The host's work import stops before the end of the window (host-c and host-d)."
  );
  expect(result.text.match(/work import stops/g)).toHaveLength(1);
});

// Fails if a classifier-version detail appears in the opening or disappears from the receipt.
test("classifier versions remain in the receipt and out of the time answer", async () => {
  const deps = partialMeasurementFixture();
  deps.model.db.run("INSERT INTO classifier_coverage VALUES ('host-d', 'v2.1')");
  const result = await ask(
    deps,
    issue,
    "How much waiting time was recorded?",
    responses("SELECT sum(waiting_ms) AS waiting_ms FROM session_time").complete
  );
  expect(result.text).toContain(
    "The host's work import stops before the end of the window (host-d)."
  );
  expect(result.text).not.toContain("Classifier versions");
  expect(result.receipt.coverage).toContainEqual(
    expect.objectContaining({ source: "intervals", host: "host-d", classifierVersions: ["v2.1"] })
  );
});

// Fails if Ask's opening omits the Timeline's work notes or the partial host's receipt detail.
test.each([
  { name: "an issue", selection: issue },
  { name: "a project", selection: { scope: { kind: "project", project: "DEMO" }, window } },
  {
    name: "a set of experiments",
    selection: { scope: { kind: "experiments", ids: ["exp-alpha", "exp-beta"] }, window },
  },
] satisfies { name: string; selection: Selection }[])(
  "the answer for $name opens with the Timeline's measurement and partial host notes",
  async ({ selection }) => {
    const deps = partialMeasurementFixture();
    const { coverage } = withSelection(deps.model, selection, (read) =>
      new TimelineRead(deps.model, read).coverage()
    );
    const notes = [
      coverage.find(({ source }) => source === "work not measured yet")?.detail,
      coverage.find(({ source }) => source === "work being measured again")?.detail,
      coverage.find(({ source, host }) => source === "intervals" && host === "host-d")?.detail,
    ];
    expect(notes).toEqual([
      "1 session is not measured yet and not counted.",
      "1 session is being measured again. The total includes 0.83 hours from its earlier measurement. Those hours can still change.",
      "The host's work import stops before the end of the window.",
    ]);
    const summary = "The query returned recorded waiting time.";
    const result = await ask(
      deps,
      selection,
      "How much waiting time was recorded?",
      responses("SELECT sum(waiting_ms) AS waiting_ms FROM session_time", summary).complete
    );
    expect(result.text).toBe(
      [
        selectionNotes,
        ...notes.slice(0, 2),
        "3 of 4 sessions with incomplete work coverage.",
        "The host's work import stops before the end of the window (host-d).",
        summary,
      ].join(" ")
    );
  }
);

// Fails if complete coverage alone makes a zero known without measured or classified time.
test.each([
  { name: "no work rows", statement: "DELETE FROM work_hours", unknown: null },
  {
    name: "unknown classification",
    statement:
      "UPDATE work_hours SET classifier_tag = 'older' WHERE state IN ('message_wait', 'parked')",
    unknown: 2_100_000,
  },
])(
  "complete coverage with $name does not make a waiting zero known",
  async ({ statement, unknown }) => {
    const deps = fixture(timelineMigrations);
    deps.model.db.run("DELETE FROM experiment_memberships WHERE host = 'host-b'");
    deps.model.db.run(statement);
    const { totals } = withSelection(deps.model, experiment, (selection) =>
      new TimelineRead(deps.model, selection).totals(false)
    );
    expect(totals.partialWorkSessions).toBe(0);
    if (unknown === null) expect(totals.timeByPart).toBeNull();
    else expect(totals.timeByPart).toMatchObject({ waiting: 0, unknown });

    let calls = 0;
    const result = await ask(deps, experiment, "How much waiting time was recorded?", async () =>
      ++calls === 1
        ? {
            sql: "SELECT coalesce(sum(waiting_ms), 0) AS waiting_ms FROM session_time",
            sessions_sql: "SELECT host, session_id FROM experiment_sessions",
            reports: "measured_time",
          }
        : { text: "No waiting time was recorded." }
    );
    expect(result.queries.at(-1)?.rows).toEqual([{ waiting_ms: 0 }]);
    expect(result.text).toBe(
      unknown === null
        ? "So the result is unknown."
        : "0.6 h with unknown classification. So the result is unknown."
    );
    expect(calls).toBe(1);
  }
);

// Fails if unknown classification from another session contributes to a filtered answer's note.
test("the unknown-classification note counts only sessions from the companion query", async () => {
  const deps = fixture(timelineMigrations);
  const { db } = deps.model;
  db.run(
    "UPDATE work_hours SET classifier_tag = 'older' WHERE state IN ('message_wait', 'parked')"
  );
  db.run("INSERT INTO session_work_coverage VALUES ('host-b', ?, ?)", [session, to]);
  db.run("DELETE FROM uncounted_work");
  db.run(`INSERT INTO work_hours
    SELECT 'host-b', session_id, hour, state, classifier_tag, ms, slope, edges
    FROM work_hours WHERE host = 'host-a'`);
  let calls = 0;
  const result = await ask(deps, experiment, "How much work did host-a record?", async () =>
    ++calls === 1
      ? {
          sql: "SELECT sum(work_ms) AS work_ms FROM session_time WHERE host = 'host-a'",
          sessions_sql: "SELECT host, session_id FROM experiment_sessions WHERE host = 'host-a'",
          reports: "measured_time",
        }
      : { text: "Recorded work on host-a." }
  );
  expect(result.queries.at(-1)?.rows).toEqual([{ work_ms: 1_500_000 }]);
  expect(result.text).toBe("0.6 h with unknown classification. Recorded work on host-a.");
  expect(calls).toBe(2);
});

// Fails if a remeasurement note alone makes a measured zero unknown, or if it masks missing rows.
test.each([
  { name: "with measured work rows", hasRows: true },
  { name: "without measured work rows", hasRows: false },
])("a retained period $name agrees with the Timeline on a waiting zero", async ({ hasRows }) => {
  const deps = fixture(timelineMigrations);
  const { db } = deps.model;
  db.run("DELETE FROM experiment_memberships WHERE host = 'host-b'");
  db.run(
    hasRows
      ? "DELETE FROM work_hours WHERE state IN ('message_wait', 'parked')"
      : "DELETE FROM work_hours"
  );
  db.run("INSERT INTO session_work_history VALUES ('fixture', 'host-a', ?, ?, ?, 1, '1', '2')", [
    session,
    from,
    to,
  ]);
  const { note, totals } = withSelection(deps.model, experiment, (selection) => {
    const read = new TimelineRead(deps.model, selection);
    return {
      note: read.coverage().coverage.find(({ source }) => source === "work being measured again")
        ?.detail,
      totals: read.totals(false).totals,
    };
  });
  expect(totals.partialWorkSessions).toBe(0);
  if (hasRows) expect(totals.timeByPart).toMatchObject({ work: 1_500_000, waiting: 0, unknown: 0 });
  else expect(totals.timeByPart).toBeNull();
  expect(note).toBe(
    hasRows
      ? "1 session is being measured again. The total includes 0.42 hours from its earlier measurement. Those hours can still change."
      : "1 session is being measured again. Those hours can still change."
  );
  const summary = "No measured waiting time matched.";
  const model = responses(
    "SELECT coalesce(sum(waiting_ms), 0) AS waiting_ms FROM session_time",
    summary
  );
  const result = await ask(deps, experiment, "How much waiting time was recorded?", model.complete);
  expect(result.queries.at(-1)?.rows).toEqual([{ waiting_ms: 0 }]);
  expect(result.text).toBe(
    `${selectionNotes} ${note} ${hasRows ? summary : "So the result is unknown."}`
  );
  expect(model.calls()).toBe(hasRows ? 2 : 1);
});

// Fails if an unknown classifier or a missing transcript cutoff hides measured time in an issue.
test.each([
  {
    name: "an older classifier tag outside the child issue's period",
    change: "UPDATE work_hours SET classifier_tag = 'older' WHERE state = 'model'",
    rootUnknown: 900_000,
  },
  {
    name: "no transcript cut",
    change:
      "UPDATE coverage SET complete_through = NULL WHERE host = 'host-a' AND source = 'transcripts'",
    rootUnknown: 0,
  },
])("issue_session_time keeps recorded parts ($name)", async ({ change, rootUnknown }) => {
  const deps = fixture();
  deps.model.db.run(change);
  const model = responses(
    "SELECT issue_key, waiting_ms, unknown_ms FROM issue_session_time ORDER BY issue_key"
  );
  const result = await ask(deps, issue, "How much waiting time was recorded?", model.complete);
  expect(result.queries.at(-1)?.rows).toEqual([
    { issue_key: "DEMO-1", waiting_ms: 1_200_000, unknown_ms: rootUnknown },
    { issue_key: "DEMO-2", waiting_ms: 300_000, unknown_ms: 0 },
  ]);
  expect(result.text).toMatch(partialTime);
});

// Fails if session_time can be joined to an issue, which repeats a session's selection-wide time
// in every issue it is linked to, or if the refusal reads the SQL text instead of its plan.
test.each([
  `SELECT l.issue_key, sum(t.waiting_ms) AS waiting_ms, sum(t.work_ms) AS work_ms
    FROM session_links l JOIN session_time t USING (host, session_id) GROUP BY l.issue_key`,
  "SELECT i.issue_key, sum(t.work_ms) AS work_ms FROM issues i CROSS JOIN session_time t GROUP BY i.issue_key",
  "SELECT k.issue_key, t.waiting_ms FROM issue_events k JOIN session_time t USING (host, session_id)",
  "SELECT p.issue_key, t.work_ms FROM issue_parents p CROSS JOIN session_time t",
  "SELECT p.issue_key, sum(t.work_ms) AS work_ms FROM pull_request_events p CROSS JOIN session_time t GROUP BY p.issue_key",
  `SELECT i.issue_key, t.waiting_ms - i.waiting_ms AS other_ms
    FROM issue_session_time i JOIN session_time t USING (host, session_id)`,
  "SELECT sum(waiting_ms) AS waiting_ms FROM session_time WHERE host IN (SELECT host FROM session_links)",
])("session_time read with an issue key is refused (%s)", async (sql) => {
  const model = responses(sql, null);
  const refused = await ask(
    fixture(),
    issue,
    "How much time did the sessions spend waiting?",
    model.complete
  ).catch((cause: unknown) => cause);
  expect(refused).toMatchObject({ status: 422, code: "unsupported_question" });
  expect(refused).toHaveProperty("message", expect.stringMatching(/could not read time by issue/i));
  expect(model.calls()).toBe(2);
});

// Fails if the refusal reads a table name in a string literal as a read of that table.
test("a table name in a string literal does not refuse a session_time total", async () => {
  const result = await ask(
    fixture(),
    issue,
    "How much waiting time was recorded?",
    responses(
      "SELECT 'session_links' AS label, 'issue_key' AS key, sum(waiting_ms) AS waiting_ms FROM session_time"
    ).complete
  );
  expect(result.queries.at(-1)?.rows).toEqual([
    { label: "session_links", key: "issue_key", waiting_ms: 1_200_000 },
  ]);
});

// Fails if an experiment selection offers the per-issue relation.
test("an experiment selection has no issue_session_time", async () => {
  let calls = 0;
  const complete: Complete = async () => {
    calls++;
    return { sql: "SELECT * FROM issue_session_time", reports: "measured_time" };
  };
  await expect(
    ask(fixture(), experiment, "How much time did the sessions spend waiting?", complete)
  ).rejects.toMatchObject({ status: 422, code: "invalid_sql" });
  expect(calls).toBe(2);
});

// Fails if the first sentence does not agree in number with the count of unmeasured sessions.
test("the first sentence agrees in number with the unmeasured sessions", async () => {
  const deps = fixture();
  const query = () =>
    ask(
      deps,
      issue,
      "How much waiting time was recorded?",
      responses("SELECT sum(waiting_ms) AS waiting_ms FROM session_time").complete
    );
  expect((await query()).text).toMatch(partialTime);
  deps.model.db.run("DELETE FROM session_work_coverage");
  deps.model.db.run("INSERT INTO uncounted_work VALUES ('host-a', ?, 'waiting')", [session]);
  expect((await query()).text).toStartWith(
    `${selectionNotes} 2 sessions are not measured yet and not counted. `
  );
});
