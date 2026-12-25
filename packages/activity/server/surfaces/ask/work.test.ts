import { afterEach, expect, test } from "bun:test";
import type { Selection } from "../../../shared/contract";
import { workTimeClassification } from "../../../shared/timeline";
import { type Model, openModel } from "../../model";
import { workHours } from "../../model/work-sums";
import { withSelection } from "../../selection";
import { createSources } from "../../sources";
import type { StoreReader } from "../../sources/store";
import type { SurfaceDependencies } from "../../surface-modules";
import { TimelineRead } from "../timeline/read";
import type { Complete } from "./gateway";
import { answer } from "./job";
import { createQuery } from "./query";

const window = { from: "2025-01-01T04:15:00.000Z", to: "2025-01-01T06:45:00.000Z" };
const from = Date.parse(window.from);
const to = Date.parse(window.to);
const minute = 60_000;
const first = "1c4e28ba-1111-4222-8333-944455556666";
const second = "2c4e28ba-1111-4222-8333-944455556666";
const issues: Selection = { scope: { kind: "roots", roots: ["DEMO-1"] }, window };
const experiments: Selection = { scope: { kind: "experiments", ids: ["exp-alpha"] }, window };
const models: Model[] = [];
afterEach(() => {
  for (const model of models.splice(0)) model.close();
});

const store: StoreReader = async function* (sql, params, decode) {
  if (!sql.includes("transcripts.messages")) throw new Error("Unexpected live read");
  yield decode({ id: "entry", at: from + 1, kind: "assistant", text: `Entry on ${params.host}` });
};

function fixture(): SurfaceDependencies & { model: Model } {
  const model = openModel(":memory:");
  models.push(model);
  const { db } = model;
  db.run(
    `UPDATE generation SET id = 'fixture', session_spans_generation_id = 'fixture',
    membership_claims_generation_id = 'fixture', work_sums_generation_id = 'fixture',
    uncounted_work_generation_id = 'fixture', start_at = ?, end_at = ?, observed_at = ?, published_at = ?`,
    [from - 60 * minute, to + 60 * minute, to + 60 * minute, to + 60 * minute]
  );
  db.run(
    "INSERT INTO issues VALUES ('DEMO-1', 'DEMO', 'Root', 'open'), ('DEMO-2', 'DEMO', 'Child', 'open')"
  );
  db.run("INSERT INTO issue_ancestors VALUES ('DEMO-1', 'DEMO-2')");
  for (const [host, id] of [
    ["host-a", first],
    ["host-b", second],
  ] as const) {
    db.run("INSERT INTO session_spans VALUES (?, ?, ?, ?)", [
      host,
      id,
      from - 15 * minute,
      to + 15 * minute,
    ]);
    db.run(
      "INSERT INTO experiment_memberships VALUES ('exp-alpha', ?, ?, NULL, 'tester', ?, ?, '[\"experiment_path\"]')",
      [host, id, from, to]
    );
    db.run("INSERT INTO coverage VALUES ('transcripts', ?, ?, 'complete', NULL, ?)", [
      host,
      to,
      to,
    ]);
  }
  for (const [issue, host, id] of [
    ["DEMO-1", "host-a", first],
    ["DEMO-2", "host-a", first],
    ["DEMO-2", "host-b", second],
  ] as const)
    db.run("INSERT INTO memberships VALUES (?, ?, ?, NULL, 'tester', ?, NULL, '[\"claim\"]')", [
      issue,
      host,
      id,
      from,
    ]);
  for (const [issue, start, end] of [
    ["DEMO-1", from - 15 * minute, from + 45 * minute],
    ["DEMO-1", from + 75 * minute, to + 15 * minute],
    ["DEMO-2", from + 90 * minute, from + 105 * minute],
  ] as const)
    db.run("INSERT INTO membership_claims VALUES (?, 'host-a', ?, ?, ?)", [
      issue,
      first,
      start,
      end,
    ]);
  db.run(
    "INSERT INTO coverage VALUES ('experiment membership', 'host-a', NULL, 'unknown', NULL, NULL)"
  );
  db.run("INSERT INTO session_work_coverage VALUES ('host-a', ?, ?)", [first, to]);
  db.run("INSERT INTO uncounted_work VALUES ('host-b', ?, 'waiting')", [second]);
  for (const [state, start, end] of [
    ["model", from - 15 * minute, from + 90 * minute],
    ["tool_work", from + 90 * minute, to + 15 * minute],
    ["message_wait", from, to],
  ] as const)
    for (const { hour, ms, slope, edges } of workHours([start], [end], from - 60 * minute))
      db.run("INSERT INTO work_hours VALUES ('host-a', ?, ?, ?, ?, ?, ?, ?)", [
        first,
        hour,
        state,
        workTimeClassification.classifierVersion,
        ms,
        slope,
        edges,
      ]);
  return { model, sources: createSources({}, store), store };
}

async function ask(
  deps: SurfaceDependencies,
  selection: Selection,
  question: string,
  complete?: Complete
) {
  const { answer: result } = await answer(
    deps,
    {
      type: "run",
      id: "07859af4-4b77-4007-9390-d7017aaabe11",
      input: complete ? { question, mode: "exploratory" } : { question },
      selection,
      deadline: Date.now() + 60_000,
    },
    () => undefined,
    createQuery({
      complete:
        complete ??
        (async () => {
          throw new Error("Unexpected model call");
        }),
    })
  );
  return result;
}

function query(
  sql: string,
  summary: unknown = { text: "The query returned session rows." },
  reports: "measured_time" | "span" | "other" = "measured_time"
): Complete {
  let calls = 0;
  return async () => (++calls === 1 ? { reports, sql } : summary);
}

// Fails if work crosses a belonging period, includes waiting time, or hides pending coverage.
test.each([
  { scope: "issue", selection: issues, ms: 7_200_000, table: "session_links" },
  { scope: "experiment", selection: experiments, ms: 9_000_000, table: "experiment_sessions" },
])(
  "$scope work is certified and clipped to belonging periods and the window",
  async ({ selection, ms, table }) => {
    const deps = fixture();
    const result = await ask(
      deps,
      selection,
      "Which sessions did the most work?",
      query("SELECT host, session_id, work_ms FROM session_time ORDER BY host")
    );
    expect(result.queries.at(-1)?.rows).toEqual([
      { host: "host-a", session_id: first, work_ms: ms },
    ]);
    expect(result.receipt.coverage).toContainEqual(
      expect.objectContaining({
        source: "intervals",
        host: "host-b",
        detail: expect.stringContaining("1 session waiting for the classifier"),
      })
    );
    deps.model.db.run("DROP TABLE work_hours");
    const unopened = await ask(
      deps,
      selection,
      "Which sessions ran?",
      query(`SELECT count(*) AS n FROM ${table}`, undefined, "other")
    );
    expect(unopened.queries[0]?.rows).toEqual([{ table, rows: selection === issues ? 3 : 2 }]);
    expect(unopened.receipt.coverage.some(({ source }) => source === "intervals")).toBe(false);
  }
);

// Fails if Ask discards verified work when a session or its host has incomplete coverage.
test("verified work survives a missing transcript cutoff and clips to the classifier cutoff", async () => {
  const deps = fixture();
  const sql = "SELECT work_ms FROM session_time WHERE host = 'host-a'";
  deps.model.db.run(
    "UPDATE coverage SET complete_through = NULL WHERE host = 'host-a' AND source = 'transcripts'"
  );
  const noTranscript = await ask(deps, issues, "How much work was recorded?", query(sql));
  expect(noTranscript.queries.at(-1)?.rows).toEqual([{ work_ms: 7_200_000 }]);
  deps.model.db.run(
    "UPDATE coverage SET complete_through = ? WHERE host = 'host-a' AND source = 'transcripts'",
    [to]
  );
  deps.model.db.run("UPDATE session_work_coverage SET complete_through = ?", [to - 1]);
  const partial = await ask(deps, issues, "How much work was recorded?", query(sql));
  expect(partial.queries.at(-1)?.rows).toEqual([{ work_ms: 7_199_999 }]);
});

// Fails if Ask marks a session incomplete simply because the window extends after its cut.
test("the Timeline partial-work total agrees with Ask for a finished session before the cut", async () => {
  const deps = fixture();
  const { model } = deps;
  model.db.run("UPDATE session_spans SET to_at = ? WHERE host = 'host-a'", [from + 30 * minute]);
  model.db.run("UPDATE session_work_coverage SET complete_through = ? WHERE host = 'host-a'", [
    from + 100 * minute,
  ]);
  const partial = withSelection(
    model,
    experiments,
    (read) => new TimelineRead(model, read).totals(true).totals.partialWorkSessions
  );
  expect(partial).toBe(1);
  const result = await ask(
    deps,
    experiments,
    "Which sessions have recorded work?",
    query("SELECT work_ms FROM session_time ORDER BY host")
  );
  const rows = result.queries.at(-1)?.rows;
  expect(rows).toEqual([{ work_ms: 1_800_000 }]);
  expect(result.text).toContain(`${partial} of 2 sessions with incomplete work coverage.`);
});

// Fails if an empty measurement produces a row or unclassified time disappears from a measured row.
test("measured rows keep unclassified time in unknown_ms", async () => {
  const sql = "SELECT work_ms, unknown_ms FROM session_time WHERE host = 'host-a'";
  for (const { change, rows } of [
    { change: "DELETE FROM work_hours", rows: [] },
    {
      change: "UPDATE work_hours SET classifier_tag = 'older-classifier'",
      rows: [{ work_ms: 0, unknown_ms: 18_000_000 }],
    },
    {
      change: "UPDATE work_hours SET state = 'unmapped_state' WHERE state = 'model'",
      rows: [{ work_ms: 3_600_000, unknown_ms: 5_400_000 }],
    },
  ]) {
    const deps = fixture();
    deps.model.db.run(change);
    const result = await ask(deps, experiments, "How much work was recorded?", query(sql));
    expect(result.queries.at(-1)?.rows).toEqual(rows);
  }
});

// Fails if the verified answer leaves the reader without a definition of session duration.
test("a verified session answer describes the first-to-last-record span", async () => {
  const result = await ask(fixture(), issues, `What did session ${first} on host-a do?`);
  expect(result.kind).toBe("verified");
  expect(result.text).toMatch(/first.*last record/i);
  expect(result.text).not.toContain("A link does not measure time spent on the issue");
});

// Fails if elapsed time outside the classifier invalidates the recorded work.
test("a certified session keeps its work when other time falls outside the classifier", async () => {
  const deps = fixture();
  deps.model.db.run(
    "UPDATE work_hours SET state = 'outside_classifier', classifier_tag = '' WHERE state = 'message_wait'"
  );
  const result = await ask(
    deps,
    experiments,
    "How much work was recorded?",
    query("SELECT work_ms FROM session_time WHERE host = 'host-a'")
  );
  expect(result.queries.at(-1)?.rows).toEqual([{ work_ms: 9_000_000 }]);
});

// Fails if a total hides that some copied sessions have unknown working time.
test("work totals disclose the unknown population and send its count to the summary", async () => {
  for (const uncertified of [2, 1, 0]) {
    const deps = fixture();
    const { db } = deps.model;
    if (uncertified === 2) {
      db.run("DELETE FROM session_work_coverage");
      db.run("INSERT INTO uncounted_work VALUES ('host-a', ?, 'waiting')", [first]);
    } else if (uncertified === 0) {
      db.run("INSERT INTO session_work_coverage VALUES ('host-b', ?, ?)", [second, to]);
      db.run(
        "INSERT INTO work_hours SELECT 'host-b', ?, hour, state, classifier_tag, ms, slope, edges FROM work_hours WHERE host = 'host-a'",
        [second]
      );
      db.run("DELETE FROM uncounted_work");
    }
    const modelInputs: Record<string, unknown>[] = [];
    const result = await ask(deps, experiments, "How much work was recorded?", async (_, input) => {
      modelInputs.push(JSON.parse(input));
      return modelInputs.length === 1
        ? { reports: "measured_time", sql: "SELECT total(work_ms) AS total_ms FROM session_time" }
        : { text: "The SQL returned a work total." };
    });
    expect(result.queries.at(-1)?.rows).toEqual([{ total_ms: (2 - uncertified) * 9_000_000 }]);
    const selectionNote = "In this selection (not only the sessions this answer counts):";
    if (uncertified) {
      const note =
        uncertified === 1
          ? "1 session is not measured yet and not counted."
          : "2 sessions are not measured yet and not counted.";
      expect(result.text).toStartWith(`${selectionNote} ${note}`);
    } else {
      expect(result.text).not.toMatch(/sessions.*not measured/i);
    }
    if (uncertified < 2) {
      expect(modelInputs[1]).toMatchObject({
        timeCoverage: uncertified
          ? [
              selectionNote,
              "1 session is not measured yet and not counted.",
              "1 of 2 sessions with incomplete work coverage.",
            ]
          : [],
      });
    } else expect(modelInputs).toHaveLength(1);
  }
});

// Fails if a formatted number can turn an otherwise zero time result into a known value.
test("a formatted time is text even when the coverage is incomplete", async () => {
  const deps = fixture();
  const summary = "The measured work totals 150 minutes.";
  const result = await ask(
    deps,
    experiments,
    "How much work was recorded?",
    query(
      `SELECT printf('%.0f', sum(work_ms) / 60000.0) AS minutes,
        count(*) FILTER (WHERE work_ms = 0) AS idle_sessions FROM session_time`,
      { text: summary }
    )
  );
  expect(result.queries.at(-1)?.rows).toEqual([{ minutes: "150", idle_sessions: 0 }]);
  expect(result.text).toContain("1 session is not measured yet and not counted.");
  expect(result.text).toMatch(/result is unknown/i);
  expect(result.text).not.toContain(summary);
  expect(result.text).toMatch(/coverage is incomplete.*intervals/i);
});

// Fails if an issue's session row shows selection-wide work or loses its issue-specific link.
test("a per-issue session answer pairs each issue's measured time with its own Timeline link", async () => {
  const result = await ask(
    fixture(),
    issues,
    "How much time did each session work on each issue?",
    query(`SELECT t.issue_key, t.host, t.session_id, l.role, t.work_ms
      FROM issue_session_time t JOIN session_links l USING (issue_key, host, session_id)
      ORDER BY t.issue_key, t.host, t.session_id`)
  );
  expect(result.queries.at(-1)?.rows).toEqual([
    { issue_key: "DEMO-1", host: "host-a", session_id: first, role: "tester", work_ms: 7_200_000 },
    { issue_key: "DEMO-2", host: "host-a", session_id: first, role: "tester", work_ms: 900_000 },
  ]);
  expect(result.links.filter(({ kind }) => kind === "session")).toMatchObject([
    { target: { group: "DEMO-1", host: "host-a", session: first } },
    { target: { group: "DEMO-2", host: "host-a", session: first } },
  ]);
  expect(result.text).toContain("1 session is not measured yet and not counted.");
});

// Fails if the result links an outside session, loses the match identity, or changes the receipt bounds.
test("session results carry Timeline links for their actual groups, hosts, and fixed bounds", async () => {
  const result = await ask(
    fixture(),
    issues,
    "Which sessions lasted the longest?",
    query(
      `
    SELECT DISTINCT host, session_id FROM session_links
    UNION ALL SELECT 'host-x', 'unknown-session' ORDER BY host`,
      undefined,
      "other"
    )
  );
  expect(result.links).toMatchObject([
    {
      kind: "session",
      target: { group: "DEMO-1", role: "tester", host: "host-a", session: first },
    },
    {
      kind: "session",
      target: { group: "DEMO-2", role: "tester", host: "host-b", session: second },
    },
  ]);
  const links = result.links.map(({ href }) => new URL(href, "http://localhost"));
  expect(
    links.map(({ pathname, searchParams }) => ({
      pathname,
      params: Object.fromEntries(searchParams),
    }))
  ).toEqual([
    {
      pathname: "/timeline",
      params: {
        ...window,
        root: "DEMO-1",
        group: "DEMO-1",
        role: "tester",
        host: "host-a",
        session: first,
      },
    },
    {
      pathname: "/timeline",
      params: {
        ...window,
        root: "DEMO-2",
        group: "DEMO-2",
        role: "tester",
        host: "host-b",
        session: second,
      },
    },
  ]);
  const exp = await ask(
    fixture(),
    experiments,
    "Which sessions lasted the longest?",
    query("SELECT host, session_id FROM experiment_sessions ORDER BY host", undefined, "other")
  );
  const url = new URL(exp.links[0]?.href ?? "", "http://localhost");
  expect(Object.fromEntries(url.searchParams)).toEqual({
    ...window,
    experiment: "exp-alpha",
    group: "exp-alpha",
    role: "tester",
    host: "host-a",
    session: first,
  });
});

// Fails if an explicit group with no matching membership links to another issue.
test("an explicit unmatched group gets no Timeline session link", async () => {
  const result = await ask(
    fixture(),
    issues,
    "Which sessions ran?",
    query(
      "SELECT 'DEMO-1' AS issue_key, host, session_id FROM session_links WHERE host = 'host-b'",
      undefined,
      "other"
    )
  );
  expect(result.queries.at(-1)?.rows).toEqual([
    { issue_key: "DEMO-1", host: "host-b", session_id: second },
  ]);
  expect(result.links).toEqual([]);
});

// Fails if a valid working-time suggestion is lost or an invalid suggestion discards the answer.
test("the summary keeps one short plain working-time question and drops overlong or marked-up text", async () => {
  const deps = fixture();
  const question = "Which sessions had the most working time?";
  const sql =
    "SELECT host, session_id, max((unixepoch(ended_at) - unixepoch(started_at)) * 1000) AS duration_ms FROM session_links GROUP BY host, session_id ORDER BY host";
  for (const [followUp, expected] of [
    [question, [question]],
    [`${"long ".repeat(61)}question?`, []],
    ["[View site](https://example.com) instead?", []],
  ] as const) {
    const result = await ask(
      deps,
      issues,
      "Which sessions lasted the longest?",
      query(sql, { text: "Two spans.", followUp }, "span")
    );
    expect(result.text).toStartWith("Two spans.");
    expect(result.followUps ?? []).toEqual([...expected]);
  }
});

// Fails if an elapsed-span answer depends on the model to say that a span is not working time, or
// if a working-time answer says it (acceptance check 1).
test.each([
  { scope: "issue", selection: issues, table: "session_links" },
  { scope: "experiment", selection: experiments, table: "experiment_sessions" },
])(
  "a span answer states that a span is not working time ($scope)",
  async ({ selection, table }) => {
    const deps = fixture();
    const span = await ask(
      deps,
      selection,
      "Which sessions ran the longest?",
      query(
        `SELECT host, session_id, (unixepoch(ended_at) - unixepoch(started_at)) * 1000 AS span_ms FROM ${table} ORDER BY span_ms DESC`,
        { text: "Two spans." },
        "span"
      )
    );
    expect(span.text).toStartWith("Two spans.");
    expect(span.text).toMatch(/not working time/i);
    const work = await ask(
      deps,
      selection,
      "Which sessions did the most work?",
      query("SELECT host, session_id, work_ms FROM session_time ORDER BY work_ms DESC", {
        text: "Work per session.",
      })
    );
    expect(work.text).toContain("Work per session.");
    expect(work.text).not.toMatch(/not working time/i);
  }
);

// Fails if coverage repeats the opening's session-count note or hides an independent interval gap.
test("a time answer names an intervals gap only when the refresh recorded one", async () => {
  for (const { detail, listed, gap } of [
    { detail: null, listed: true, gap: false },
    { detail: "1 invalidation above the classifier cut.", listed: true, gap: true },
    { detail: null, listed: false, gap: false },
    { detail: "1 invalidation above the classifier cut.", listed: false, gap: true },
  ]) {
    const deps = fixture();
    if (!listed) deps.model.db.run("UPDATE generation SET uncounted_work_generation_id = 'older'");
    for (const host of ["host-a", "host-b"]) {
      const recorded = host === "host-b" ? detail : null;
      deps.model.db.run("INSERT INTO coverage VALUES ('intervals', ?, ?, ?, ?, ?)", [
        host,
        to,
        recorded === null ? "complete" : "partial",
        recorded,
        recorded === null ? to : null,
      ]);
    }
    const result = await ask(
      deps,
      issues,
      "How much work was recorded?",
      query("SELECT total(work_ms) AS total_ms FROM session_time", { text: "A total." })
    );
    expect(result.text).toContain("1 of 2 sessions with incomplete work coverage.");
    expect(result.text.includes("1 session is not measured yet and not counted.")).toBe(listed);
    expect(result.text.includes("The number of sessions without measured work is unknown")).toBe(
      !listed
    );
    expect(result.text).not.toContain("intervals on host-a");
    expect(result.text.includes("intervals on host-b")).toBe(gap);
  }
});

// Fails if an experiment count loses the selected experiment and resolved window in its Timeline link.
test("an experiment count links to the same experiment selection and window", async () => {
  const result = await ask(fixture(), experiments, "How many sessions are there?");
  const link = result.links.find(({ kind }) => kind === "timeline");
  expect(link?.href).toBeDefined();
  if (!link) return;
  const { pathname, searchParams } = new URL(link.href, "http://localhost");
  expect(pathname).toBe("/timeline");
  expect(Object.fromEntries(searchParams)).toEqual({ ...window, experiment: "exp-alpha" });
});
