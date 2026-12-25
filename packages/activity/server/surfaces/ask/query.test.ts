import { afterEach, expect, test } from "bun:test";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { askJobSchema } from "../../../shared/ask";
import type { Selection } from "../../../shared/contract";
import { callerHeader, createHandler } from "../../http";
import { type Model, openModel } from "../../model";
import { withSelection } from "../../selection";
import { createSources } from "../../sources";
import { type Params, type StoreReader, StoreUnavailableError } from "../../sources/store";
import type { SurfaceDependencies } from "../../surface-modules";
import { exploreTables, type StoreTrace } from "./evidence";
import { gatewayModel } from "./gateway";
import { routes } from "./index";
import { createQuery, type Prior, type QueryRun, withPrior } from "./query";
import { parseQuestion } from "./question";
import { ReaderError, type ReadRequest, readModel } from "./read";
import { recordedDispatchEvent, recordedTreeKeys } from "./recorded-fixture";

const window = { from: "2025-01-01T21:00:22.014Z", to: "2025-01-02T21:00:22.014Z" };
const from = Date.parse(window.from);
const to = Date.parse(window.to);
const observedAt = to + 10_000;
const selection: Selection = { scope: { kind: "roots", roots: ["DEMO-3", "DEMO-11"] }, window };
const dispatchOrigin = "https://dispatch.example.test";
const projects = new Set(["DEMO", "OUTSIDE"]);
const host = "fixture-a";
const session = "fixture-transcript";

const noStore: StoreReader = () => {
  throw new Error("Unexpected store read");
};
const noModel = async () => {
  throw new Error("Unexpected model call");
};

const temp = temporaryDirectories("activity-ask-query");
const models: Model[] = [];
afterEach(() => {
  for (const model of models.splice(0)) model.close();
});

function publish(model: Model, id: string, spans: string | null = id) {
  model.db.run(
    "UPDATE generation SET id = ?, start_at = ?, end_at = ?, observed_at = ?, published_at = ?, session_spans_generation_id = ?",
    [id, from, to, observedAt, observedAt, spans]
  );
}

function fixture(store: StoreReader = noStore) {
  const model = openModel(join(temp(), "model.sqlite"));
  models.push(model);
  const { db } = model;
  publish(model, "recorded-ask");
  // Sessions belong to issues over their observed span (session_spans). These fixtures give each
  // linked session the span of its link unless a test sets a longer one.
  db.run(`CREATE TEMP TRIGGER fixture_spans AFTER INSERT ON memberships BEGIN
    INSERT INTO session_spans VALUES (NEW.host, NEW.session_id, NEW.started_at, coalesce(NEW.ended_at, ${to}))
    ON CONFLICT (host, session_id) DO UPDATE SET
      from_at = min(from_at, excluded.from_at), to_at = max(to_at, excluded.to_at);
  END`);
  for (const key of recordedTreeKeys)
    db.run("INSERT INTO issues VALUES (?, 'DEMO', ?, 'testing')", [key, `Title of ${key}`]);
  db.run("INSERT INTO issues VALUES ('OUTSIDE-1', 'OUTSIDE', 'Outside both roots', 'testing')");
  for (const key of recordedTreeKeys)
    if (key !== "DEMO-3" && key !== "DEMO-11")
      db.run("INSERT INTO issue_ancestors VALUES ('DEMO-11', ?)", [key]);
  db.run("INSERT INTO issue_ancestors VALUES ('DEMO-16', 'DEMO-17')");
  db.run(
    "INSERT INTO memberships VALUES ('DEMO-16', ?, ?, 'Known session', 'tester', ?, ?, 'title')",
    [host, session, from, to]
  );
  db.run(
    "INSERT INTO memberships VALUES ('DEMO-15', 'other-host', ?, 'Other selected session', 'tester', ?, ?, 'title')",
    [session, from + 1, to]
  );
  db.run(
    "INSERT INTO memberships VALUES ('OUTSIDE-1', 'wrong-host', ?, 'Wrong session', 'tester', ?, ?, 'title')",
    [session, from + 1, to]
  );
  db.run("INSERT INTO activity VALUES (?, ?, ?, 3)", [host, session, from + 60_000]);
  const event = recordedDispatchEvent;
  db.run("INSERT INTO markers VALUES (?, ?, ?, ?, ?, ?, NULL, NULL)", [
    event.issueKey,
    event.id,
    event.at,
    event.kind,
    event.label,
    event.href,
  ]);
  db.run(
    "INSERT INTO markers VALUES ('DEMO-16', 'dispatch-378', ?, 'comment.created', 'At the exclusive end', ?, NULL, NULL)",
    [to, event.href]
  );
  db.run(
    "INSERT INTO markers VALUES ('OUTSIDE-1', 'dispatch-379', ?, 'comment.created', 'Outside the selection', ?, NULL, NULL)",
    [event.at, event.href]
  );
  const deps: SurfaceDependencies = {
    model,
    sources: createSources({}, store),
    store,
    dispatchOrigin,
  };
  return { model, deps };
}

// Fails if Ask reads the stored link span, which the store does not update while a session runs,
// instead of the period in which the session belongs to the issue.
test("a session whose stored link ended before the window still counts while its span overlaps", async () => {
  const { model, deps } = fixture();
  model.db.run(
    "INSERT INTO memberships VALUES ('DEMO-17', 'host-c', 'long-session', 'Long session', 'tester', ?, ?, 'title')",
    [from - 7_200_000, from - 3_600_000]
  );
  model.db.run("UPDATE session_spans SET to_at = ? WHERE host = 'host-c'", [to]);
  const result = await ask(deps, "Which sessions are linked?", {
    mode: "exploratory",
    complete: async (system) =>
      system.startsWith("Write one SQLite")
        ? { sql: "SELECT session_id FROM session_links ORDER BY session_id" }
        : { text: "Fixture." },
  });
  expect(result.queries.at(-1)?.rows).toContainEqual({ session_id: "long-session" });
});

// Fails if a session read runs over session spans that an older generation left behind, which would
// silently add or miss sessions.
test("a session read over stale session spans fails as unknown instead of answering", async () => {
  const { model, deps } = fixture();
  publish(model, "recorded-ask", "older-generation");
  await expect(
    ask(deps, "Which sessions are linked?", {
      mode: "exploratory",
      complete: async (system) =>
        system.startsWith("Write one SQLite")
          ? { sql: "SELECT count(*) AS n FROM session_links" }
          : { text: "Fixture." },
    })
  ).rejects.toMatchObject({ code: "source_unavailable" });
  const count = await ask(deps, "How many issues are there?");
  expect(count.kind).toBe("verified");
});

const linksUnknown = {
  status: 503,
  code: "source_unavailable",
  message: "Session links need the next refresh before Ask can read them. The result is unknown.",
};

// Fails if a read that needs session links over stale spans answers instead of failing as unknown,
// or if a read that needs none fails: the verified investigation and SQL over either session
// table fail with the same answer, while SQL over the issues still answers.
test("over stale session spans, only reads of session links fail, each with the same answer", async () => {
  const { model, deps } = fixture(() => (async function* () {})());
  publish(model, "recorded-ask", "older-generation");
  await expect(ask(deps, "What happened on DEMO-16?")).rejects.toMatchObject(linksUnknown);
  for (const table of ["session_links", "session_activity"])
    await expect(
      ask(deps, "Which sessions are linked?", {
        mode: "exploratory",
        complete: async (system) =>
          system.startsWith("Write one SQLite")
            ? { sql: `SELECT count(*) AS n FROM ${table}` }
            : { text: "Fixture." },
      })
    ).rejects.toMatchObject(linksUnknown);
  const issues = await ask(deps, "How many selected issues are there?", {
    mode: "exploratory",
    complete: async (system) =>
      system.startsWith("Write one SQLite")
        ? { sql: "SELECT count(*) AS n FROM issues" }
        : { text: "Fixture." },
  });
  expect(issues.kind).toBe("exploratory");
  expect(issues.queries.at(-1)?.rows).toEqual([{ n: 45 }]);
});

// Fails if a session table that stale spans leave unavailable names other columns than its SQL
// selects, so that model SQL compiles against one shape and runs against another.
test("a session table keeps its columns while its spans are stale", () => {
  const { model } = fixture();
  const tables = () => withSelection(model, selection, (read) => exploreTables(model.db, read, []));
  const fresh = tables();
  expect(fresh.unavailable).toEqual([]);
  publish(model, "recorded-ask", "older-generation");
  const stale = tables();
  expect(stale.tables.map(({ name }) => name)).toEqual(["issues", "issue_parents", "issue_events"]);
  expect(stale.unavailable).toEqual(
    fresh.tables
      .filter(({ name }) => name.startsWith("session_"))
      .map(({ name, sql }) => ({ name, columns: model.db.prepare(sql).columnNames }))
  );
});

type Options = {
  complete?: (system: string, input: string, signal: AbortSignal) => Promise<unknown>;
  mode?: "scoped" | "exploratory";
  prior?: Partial<Prior> & { question: string; focus: string[] };
  reader?: typeof readModel;
  signal?: AbortSignal;
};

function ask(deps: SurfaceDependencies, question: string, options: Options = {}) {
  const asked = parseQuestion(question, projects, to);
  const prior: Prior | undefined = options.prior && {
    sessions: [],
    sessionHost: null,
    followable: true,
    ...options.prior,
  };
  const { parsed, focus } = withPrior(asked, prior);
  const traces: StoreTrace[] = [];
  const store: StoreReader = (sql, params, decode, signal, budget) => {
    const queryId = `fixture-${traces.length + 1}`;
    traces.push({ sql, params, queryId });
    return deps.store(sql, params, decode, signal, budget, queryId);
  };
  const run: QueryRun = {
    deps,
    input: { question, mode: options.mode },
    parsed,
    selection,
    focus,
    prior,
    store,
    sources: createSources({}, store),
    traces,
    signal: options.signal ?? new AbortController().signal,
    onReading: () => undefined,
  };
  return createQuery({
    complete: options.complete ?? noModel,
    reader: options.reader ?? readModel,
  })(run);
}

for (const question of [
  "How many issues are in scope?",
  "How many issues are in scope, not across all projects?",
]) {
  test(`counts the 45 selected issues of both roots without a model call: ${question}`, async () => {
    const { deps } = fixture();
    const result = await ask(deps, question);
    expect(result.kind).toBe("verified");
    expect(result.receipt.scope).toEqual(selection.scope);
    expect(result.focus).toBeNull();
    expect(result.text).toContain("45 distinct issues");
    expect(result.queries[0]?.rows).toEqual([{ count: 45 }]);
  });
}

// Fails if a core one-issue question is sent to the model or answered as exploratory SQL instead
// of the verified investigation with its source links.
for (const question of [
  "Why is DEMO-16 stuck?",
  "What is DEMO-16 waiting on?",
  "What happened on DEMO-16?",
  "Is DEMO-16 done?",
  "Where is DEMO-16?",
  "investigate demo-16",
]) {
  test(`answers the one-issue question with the verified investigation: ${question}`, async () => {
    // The investigation reads pull request events from the store; this one holds none.
    const store: StoreReader = (sql) => {
      expect(sql).toContain("events.issue_pull_requests_public");
      return (async function* () {})();
    };
    const { deps } = fixture(store);
    const result = await ask(deps, question);
    expect(result.kind).toBe("verified");
    expect(result.focus).toEqual({ named: ["DEMO-16"], issues: 2 });
    expect(result.text).toContain("1 recorded issue–session link overlaps the window");
    expect(result.links.map(({ kind }) => kind)).toContain("dispatch");
  });
}

// Fails if an exploratory answer over session rows names no transcript coverage for their hosts.
test("an exploratory answer over session rows reports transcript coverage for each linked host", async () => {
  const { deps } = fixture();
  const result = await ask(deps, "How much activity did the linked sessions have?", {
    mode: "exploratory",
    complete: async (system) =>
      system.startsWith("Write one SQLite")
        ? { sql: "SELECT sum(events) AS n FROM session_activity" }
        : { text: "3 events." },
  });
  const hosts = result.receipt.coverage
    .filter(({ source }) => source === "transcripts")
    .map(({ host }) => host)
    .sort();
  expect(hosts).toEqual(["fixture-a", "other-host"]);
});

// Fails if a count the model chose is labelled verified: the server cannot tell whether that count
// dropped a condition the question names.
test("a count the model chose runs as exploratory SQL over the bound selection", async () => {
  const { deps } = fixture();
  const planned: string[] = [];
  const result = await ask(deps, "What is the size of this tree?", {
    complete: async (system, input) => {
      planned.push(input);
      if (system.startsWith("Choose one Activity read")) return { read: "count" };
      return system.startsWith("Write one SQLite")
        ? { sql: "SELECT count(*) AS n FROM issues" }
        : { text: "45 issues." };
    },
  });
  expect(JSON.parse(planned[0] ?? "{}")).not.toHaveProperty("issueKeys");
  expect(result.kind).toBe("exploratory");
  expect(result.queries.at(-1)?.rows).toEqual([{ n: 45 }]);
});

// Fails if a fixed plan or a model's choice of a typed read drops a condition the question names:
// only a bare question shape may skip the model, and a model-chosen typed read runs as SQL.
test("a question with a condition beyond a bare shape never gets a verified typed read", async () => {
  const { deps } = fixture(() => (async function* () {})());
  for (const [question, read] of [
    ["Which pull request number 31 events were not merged?", "pulls"],
    ["Investigate DEMO-16, but only its blocked children.", "investigate"],
    ["Investigate DEMO-16 for merged pull requests.", "investigate"],
    ["Which sessions ran on host other-host?", "sessions"],
    ["Which Dispatch events were asks?", "dispatch"],
    ["Show me the transcript of the longest session.", "transcript"],
    ["Show me the evidence for the blocked issues.", "evidence"],
  ] as const) {
    const systems: string[] = [];
    const result = await ask(deps, question, {
      complete: async (system) => {
        systems.push(system.slice(0, 20));
        if (system.startsWith("Choose one Activity read")) return { read };
        return system.startsWith("Write one SQLite")
          ? { sql: "SELECT count(*) AS n FROM issues" }
          : { text: "Fixture." };
      },
    });
    expect(systems[0]).toBe("Choose one Activity ");
    expect(result.kind).toBe("exploratory");
  }
});

// Fails if an exploratory answer over issue events names no transcript coverage.
test("an exploratory answer over issue events reports transcript coverage for the linked hosts", async () => {
  const { deps } = fixture();
  const result = await ask(deps, "Which events happened?", {
    mode: "exploratory",
    complete: async (system) =>
      system.startsWith("Write one SQLite")
        ? { sql: "SELECT count(*) AS n FROM issue_events" }
        : { text: "Events." },
  });
  expect(
    result.receipt.coverage.filter(({ source }) => source === "transcripts").length
  ).toBeGreaterThan(0);
});

// Fails if a count with a filter takes the fixed whole-selection count.
test("a count with a filter goes to the planner, not the fixed count", async () => {
  const { deps } = fixture();
  for (const question of [
    "How many issues need review?",
    "How many issues are resolved?",
    "How many issues have a title that mentions initcalls?",
    "How many distinct projects do the issues belong to, and which?",
  ]) {
    const planned: string[] = [];
    await expect(
      ask(deps, question, {
        complete: async (system) => {
          planned.push(system);
          return { read: "unsupported" };
        },
      })
    ).rejects.toMatchObject({ code: "unsupported_question" });
    expect(planned).toHaveLength(1);
  }
});

// Fails if the tables to copy come from the SQL text: the literal below names the pull request
// table, which would cause a store read and put it in the receipt.
test("exploration reads and lists only the tables SQLite opens", async () => {
  let storeReads = 0;
  const { deps } = fixture(() => {
    storeReads++;
    return (async function* () {})();
  });
  const result = await ask(deps, "Which issue has the most session links?", {
    mode: "exploratory",
    complete: async (system) =>
      system.startsWith("Write one SQLite")
        ? { sql: "SELECT 'pull_request_events' AS label, count(*) AS n FROM issues" }
        : { text: "45 issues." },
  });
  expect(storeReads).toBe(0);
  expect(result.queries.map(({ source }) => source)).toEqual([
    "Selection tables copied for the model's SQL (one row per table)",
    "Exploratory SQL written by the model",
  ]);
  expect(result.queries[0]?.rows).toEqual([{ table: "issues", rows: 45 }]);
});

// Fails if a publish between the explore step's first read and its exploratory read fails the
// question instead of reading the new snapshot once.
test("a publish before the exploratory read is read again once, and the answer completes", async () => {
  const { deps } = fixture();
  let explores = 0;
  const reader = (model: Parameters<typeof readModel>[0], request: ReadRequest) => {
    if (request.explore && ++explores === 1)
      throw new ReaderError("stale_generation", "The snapshot changed.");
    return readModel(model, request);
  };
  const result = await ask(deps, "Which issue has the most session links?", {
    mode: "exploratory",
    reader,
    complete: async (system) =>
      system.startsWith("Write one SQLite")
        ? { sql: "SELECT count(*) AS n FROM issues" }
        : { text: "45 issues." },
  });
  expect(explores).toBe(2);
  expect(result.kind).toBe("exploratory");
  expect(result.queries.at(-1)?.rows).toEqual([{ n: 45 }]);
});

// Fails if exploratory mode can still return a fixed, verified answer.
test("exploratory mode writes SQL even for a question with a fixed plan", async () => {
  const { deps } = fixture();
  const result = await ask(deps, "How many issues are in scope?", {
    mode: "exploratory",
    complete: async (system) =>
      system.startsWith("Write one SQLite")
        ? { sql: "SELECT count(*) AS n FROM issues" }
        : { text: "45 issues." },
  });
  expect(result.kind).toBe("exploratory");
  expect(result.queries.at(-1)?.rows).toEqual([{ n: 45 }]);
});

test("a count that names an issue counts that issue's subtree and reports the focus", async () => {
  const { deps } = fixture();
  const result = await ask(deps, "How many issues are under DEMO-16?");
  expect(result.focus).toEqual({ named: ["DEMO-16"], issues: 2 });
  expect(result.queries[0]?.rows).toEqual([{ count: 2 }]);
});

const pullFixture = {
  issueKey: "DEMO-3",
  repo: "example/project",
  number: "31",
  kind: "merged",
  at: String(from + 1),
};

test("keeps a same-source empty match from one bound and traced store read", async () => {
  const seen: Params[] = [];
  const store: StoreReader = async function* (sql, params, decode, _signal, executionSeconds) {
    expect(sql).toContain("FROM events.issue_pull_requests_public");
    expect(sql).toContain("issue_key IN {issueKeys:Array(String)}");
    expect(executionSeconds).toBe(5);
    seen.push(params);
    if (params.number === 31) yield decode(pullFixture);
  };
  const { deps } = fixture(store);
  const matched = await ask(deps, "Merged pull request number 31");
  expect(matched.links).toEqual([
    {
      kind: "pull",
      label: "example/project #31",
      href: "https://github.com/example/project/pull/31",
    },
  ]);
  seen.length = 0;
  const empty = await ask(deps, "Merged pull request number 999999999");
  expect(seen).toEqual([
    {
      allIssues: 0,
      issueKeys: [...recordedTreeKeys].sort(),
      number: 999999999,
      mergedOnly: 1,
      from,
      to,
      limit: 21,
    },
  ]);
  const pulls = empty.queries.find(({ source }) => source === "events.issue_pull_requests_public");
  expect(pulls).toMatchObject({ rows: [], truncated: false, queryId: "fixture-1" });
  expect(empty.text).toContain("No merged pull requests for #999999999");
  expect(empty.text).toContain("does not confirm complete coverage");
  expect(empty.receipt.coverage).toContainEqual(
    expect.objectContaining({ source: "pull requests (live read)", state: "unknown" })
  );
  expect(empty.links).toEqual([]);
});

for (const raw of [
  { ...pullFixture, repo: null },
  { ...pullFixture, issueKey: "OUTSIDE-1" },
  { ...pullFixture, at: String(to) },
]) {
  test(`fails rather than inventing zero for a bad pull row (${JSON.stringify(raw)})`, async () => {
    let attempts = 0;
    const store: StoreReader = async function* (_sql, _params, decode) {
      attempts++;
      yield decode(raw);
    };
    const { deps } = fixture(store);
    await expect(ask(deps, "Merged pull request number 31")).rejects.toMatchObject({
      code: "source_unavailable",
    });
    expect(attempts).toBe(1);
  });
}

test("cancellation reaches the running store reader", async () => {
  const controller = new AbortController();
  const entered = Promise.withResolvers<AbortSignal>();
  const store: StoreReader = async function* (_sql, _params, _decode, abort) {
    const { promise: stopped, reject } = Promise.withResolvers<never>();
    abort.addEventListener("abort", () => reject(abort.reason), { once: true });
    entered.resolve(abort);
    await stopped;
  };
  const { deps } = fixture(store);
  const reason = new Error("Cancelled the fixture read.");
  const run = ask(deps, "Merged pull request number 31", { signal: controller.signal });
  expect(await entered.promise).toBe(controller.signal);
  controller.abort(reason);
  await expect(run).rejects.toBe(reason);
});

test("refuses a plan that carries model SQL", async () => {
  const { deps } = fixture();
  await expect(
    ask(deps, "Explain the work in this scope.", {
      complete: async () => ({ read: "issues", sql: "SELECT * FROM private_sessions" }),
    })
  ).rejects.toMatchObject({ code: "invalid_plan" });
});

// Fails if one failed transcript read fails an evidence answer whose other reads succeeded.
test("an evidence answer keeps its Dispatch events when the transcript read fails", async () => {
  const store: StoreReader = () => {
    throw new Error("store down");
  };
  const { deps } = fixture(store);
  const result = await ask(deps, "Show the source evidence and links.", {
    prior: { question: "Investigate DEMO-16.", focus: ["DEMO-16"] },
  });
  expect(result.queries[0]?.rows.map(({ id }) => id)).toEqual([recordedDispatchEvent.id]);
  expect(result.text).toContain("failed, so that transcript is unknown");
  expect(result.receipt.coverage).toContainEqual(
    expect.objectContaining({ source: "transcripts", host, state: "unknown" })
  );
});

// Fails if a transcript or session question with an extra condition gets the fixed transcript read,
// which would ignore the condition and still be labelled verified.
test("a transcript or session question with a condition goes to the planner", async () => {
  const { deps } = fixture(() => (async function* () {})());
  const session = "1b4e28ba-2fa1-11d2-883f-0016d3cca427";
  const cases: [string, { question: string; focus: string[] } | undefined][] = [
    [
      "Show me the transcript for the last three hours of the window.",
      { question: "Investigate DEMO-16.", focus: ["DEMO-16"] },
    ],
    [`What did session ${session} do after its first pull request?`, undefined],
  ];
  for (const [question, prior] of cases) {
    const systems: string[] = [];
    await ask(deps, question, {
      prior,
      complete: async (system) => {
        systems.push(system.slice(0, 20));
        return { read: "unsupported" };
      },
    }).catch(() => undefined);
    expect(systems[0]).toBe("Choose one Activity ");
  }
});

// Fails if "within X" counts the whole selection under a verified label (review-final B3).
test("a count within a selected root reads that root, not the selection", async () => {
  const { deps } = fixture();
  const result = await ask(deps, "How many issues are within DEMO-16?");
  expect(result.kind).toBe("verified");
  expect(result.focus).toEqual({ named: ["DEMO-16"], issues: 2 });
});

// Fails if a bare follow-up of an exploratory answer reads the previous population as verified
// evidence (review-final B5), if verified evidence follows an answer about two issues, or if a
// verified transcript follows a count, which read no session (acceptance hold at e68fd737).
test("an evidence or transcript follow-up of an answer that cannot be followed goes to the planner", async () => {
  const { deps } = fixture();
  const cases: [string, NonNullable<Options["prior"]>][] = [
    [
      "Show me the evidence.",
      { question: "Which issues are blocked?", focus: [], followable: false },
    ],
    [
      "Show me the evidence.",
      {
        question: "What did session 1b4e28ba-2fa1-11d2-883f-0016d3cca427 do?",
        focus: [],
        sessions: ["1b4e28ba-2fa1-11d2-883f-0016d3cca427"],
        followable: true,
      },
    ],
    [
      "Show me the evidence.",
      { question: "How many issues are under DEMO-16 and DEMO-17?", focus: ["DEMO-16", "DEMO-17"] },
    ],
    [
      "Show the transcript.",
      { question: "How many issues are under DEMO-16?", focus: ["DEMO-16"], followable: false },
    ],
  ];
  for (const [question, prior] of cases) {
    const systems: string[] = [];
    await ask(deps, question, {
      prior,
      complete: async (system) => {
        systems.push(system.slice(0, 20));
        return { read: "unsupported" };
      },
    }).catch(() => undefined);
    expect(systems[0]).toBe("Choose one Activity ");
  }
});

// Fails if a follow-up that is not an evidence or transcript request keeps the previous focus
// (review-final B6).
test("a count after an investigation counts the whole selection", async () => {
  const { deps } = fixture();
  const result = await ask(deps, "How many issues are in scope?", {
    prior: { question: "Investigate DEMO-16.", focus: ["DEMO-16"] },
  });
  expect(result.focus).toBeNull();
  expect(result.queries[0]?.rows).toEqual([{ count: 45 }]);
});

// Fails if exploration over stale session spans reports no host coverage instead of unknown
// (review-final B7).
test("exploration over stale session spans reports host coverage as unknown", async () => {
  const { model, deps } = fixture();
  publish(model, "recorded-ask", "older-generation");
  const result = await ask(deps, "Which events happened?", {
    mode: "exploratory",
    complete: async (system) =>
      system.startsWith("Write one SQLite")
        ? { sql: "SELECT count(*) AS n FROM issue_events" }
        : { text: "Events." },
  });
  expect(result.receipt.coverage).toContainEqual({
    source: "transcripts",
    host: null,
    through: null,
    state: "unknown",
    detail: "Session spans are not ready for this snapshot, so the linked hosts are unknown.",
  });
});

// Fails if "session S on DEMO-16" takes DEMO-16 for a host and answers a verified zero
// (review-final B4).
test("a session named on an issue reads that session on that issue", async () => {
  const named = "1b4e28ba-2fa1-11d2-883f-0016d3cca427";
  const store: StoreReader = async function* (_sql, _params, decode) {
    yield decode({ id: "entry-1", kind: "assistant", at: from + 1, text: "Entry." });
  };
  const { model, deps } = fixture(store);
  model.db.run(
    "INSERT INTO memberships VALUES ('DEMO-16', 'host-a', ?, 'UUID session', 'tester', ?, ?, 'title')",
    [named, from + 1, to]
  );
  const parsed = parseQuestion(`What did session ${named} on DEMO-16 do?`, projects, to);
  expect(parsed.sessionHost).toBeNull();
  const result = await ask(deps, `What did session ${named} on DEMO-16 do?`, {
    complete: async (system) =>
      system.startsWith("Choose one Activity") ? { read: "unsupported" } : { text: "x" },
  }).catch((cause: unknown) => cause);
  expect(result).not.toMatchObject({
    text: expect.stringContaining("No recorded issue–session links"),
  });
});

// Fails if a named host is ignored when two hosts hold the same session ID.
test("a question that names a session and its host reads that host's transcript", async () => {
  const named = "1b4e28ba-2fa1-11d2-883f-0016d3cca427";
  const hosts: unknown[] = [];
  const store: StoreReader = async function* (_sql, params, decode) {
    hosts.push(params.host);
    yield decode({ id: "entry-1", kind: "assistant", at: from + 1, text: "Entry." });
  };
  const { model, deps } = fixture(store);
  for (const [host, started] of [
    ["host-a", from + 3],
    ["host-b", from + 2],
  ] as const)
    model.db.run(
      "INSERT INTO memberships VALUES ('DEMO-16', ?, ?, 'UUID session', 'tester', ?, ?, 'title')",
      [host, named, started, to]
    );
  await ask(deps, `What did session ${named} on host-b do?`);
  expect(hosts).toEqual(["host-b"]);
});

// Fails if a question that names a session reads the transcript of whichever linked session sorts
// first instead of the named one.
test("a question that names a session reads that session's transcript", async () => {
  const first = "0f8fad5b-d9cb-469f-a165-70867728950e";
  const named = "1b4e28ba-2fa1-11d2-883f-0016d3cca427";
  const read: unknown[] = [];
  const store: StoreReader = async function* (sql, params, decode) {
    expect(sql).toContain("FROM transcripts.messages");
    read.push(params.session);
    yield decode({ id: "entry-1", kind: "assistant", at: from + 1, text: "Named session entry." });
  };
  const { model, deps } = fixture(store);
  for (const [session, host, started] of [
    [first, "host-a", from + 3],
    [named, "host-b", from + 2],
  ] as const)
    model.db.run(
      "INSERT INTO memberships VALUES ('DEMO-16', ?, ?, 'UUID session', 'tester', ?, ?, 'title')",
      [host, session, started, to]
    );
  const result = await ask(deps, `What did session ${named} on host-b do?`);
  expect(read).toEqual([named]);
  expect(result.kind).toBe("verified");
  const link = result.links.find(({ kind }) => kind === "transcript")?.href ?? "";
  expect(new URL(link, "http://localhost").searchParams.get("session")).toBe(named);
});

// Fails if the transcript route opens a session whose link to the issue ended before the window.
test("the transcript route refuses a session linked only outside the window", async () => {
  const { model, deps } = fixture();
  model.db.run(
    "INSERT INTO memberships VALUES ('DEMO-16', 'fixture-a', 'old-session', 'Old', 'tester', ?, ?, 'title')",
    [from - 7_200_000, from - 3_600_000]
  );
  const handle = createHandler(routes(deps));
  const response = await handle(
    new Request(
      `http://localhost/api/ask/transcript?root=DEMO-16&from=${window.from}&to=${window.to}&host=fixture-a&session=old-session`,
      { headers: { [callerHeader]: "reader@example.test" } }
    )
  );
  expect(response.status).toBe(404);
});

// Fails if the transcript route opens a session over stale session spans, or answers that refusal
// with another code or text than Ask's other reads of session links.
test("the transcript route over stale session spans fails as unknown", async () => {
  const { model, deps } = fixture(async function* () {});
  const handle = createHandler(routes(deps));
  const transcript = () =>
    handle(
      new Request(
        `http://localhost/api/ask/transcript?root=DEMO-16&from=${window.from}&to=${window.to}&host=${host}&session=${session}`,
        { headers: { [callerHeader]: "reader@example.test" } }
      )
    );
  expect((await transcript()).status).toBe(200);
  publish(model, "recorded-ask", "older-generation");
  const response = await transcript();
  expect(response.status).toBe(503);
  expect(await response.json()).toEqual({
    error: { code: linksUnknown.code, message: linksUnknown.message },
  });
});

// Fails if the transcript route, which waits on the store in a read worker, is not marked as a
// store reader (so a slow store could hold every worker), or if a store refusal after the
// reader's last try becomes a 502 instead of the service's 503 with Retry-After.
test("the transcript route is a store reader and answers a refused store read with 503", async () => {
  const store: StoreReader = () => {
    throw new StoreUnavailableError(new Error("HTTP 503 from the store's door"));
  };
  const { deps } = fixture(store);
  const route = routes(deps).find(({ path }) => path === "/api/ask/transcript");
  expect(route?.readsStore).toBe(true);
  const response = await createHandler(routes(deps))(
    new Request(
      `http://localhost/api/ask/transcript?root=DEMO-16&from=${window.from}&to=${window.to}&host=${host}&session=${session}`,
      { headers: { [callerHeader]: "reader@example.test" } }
    )
  );
  expect(response.status).toBe(503);
  expect(Number(response.headers.get("Retry-After"))).toBeGreaterThan(0);
  expect(await response.json()).toMatchObject({ error: { code: "unavailable" } });
});

test("a follow-up after a new snapshot reaches a Dispatch event and a transcript link that still opens", async () => {
  const store: StoreReader = async function* (sql, params, decode) {
    if (sql.includes("events.issue_pull_requests_public")) {
      expect(params.issueKeys).toEqual(["DEMO-16", "DEMO-17"]);
      return;
    }
    expect(sql).toContain("FROM transcripts.messages");
    expect(params).toMatchObject({ host, session });
    yield decode({
      id: "native-entry-1",
      kind: "assistant",
      at: from + 1,
      text: "Fixture transcript entry.",
    });
  };
  const { model, deps } = fixture(store);
  const question = "Investigate DEMO-16.";
  const first = await ask(deps, question);
  expect(first.focus).toEqual({ named: ["DEMO-16"], issues: 2 });
  expect(first.text).toContain("1 recorded issue–session link overlaps the window");
  expect(first.text).toContain("No pull request events matched");

  publish(model, "next-snapshot");
  const follow = await ask(deps, "Show the source evidence and links.", {
    prior: { question, focus: ["DEMO-16"] },
  });
  expect(follow.receipt.generation).toBe("next-snapshot");
  expect(follow.queries[0]?.rows.map(({ id }) => id)).toEqual([recordedDispatchEvent.id]);
  expect(follow.links.find(({ kind }) => kind === "dispatch")?.href).toBe(
    `${dispatchOrigin}/issues/DEMO-16/comments/00000000-0000-4000-8000-000000000001`
  );
  const href = follow.links.find(({ kind }) => kind === "transcript")?.href;
  expect(href).toStartWith("/api/ask/transcript?");
  expect(href).not.toContain("generation");
  expect(follow.queries.at(-1)?.queryId).toBeString();

  publish(model, "third-snapshot");
  const handle = createHandler(routes(deps));
  const delivered = await handle(
    new Request(`http://localhost${href}`, { headers: { [callerHeader]: "reader@example.test" } })
  );
  expect(delivered.status).toBe(200);
  expect(await delivered.json()).toMatchObject({
    issue: "DEMO-16",
    entries: [{ id: "native-entry-1", text: "Fixture transcript entry." }],
  });
  expect(
    askJobSchema.safeParse({
      id: "07859af4-4b77-4007-9390-d7017aaabe11",
      status: "complete",
      elapsedMs: 1,
      answer: follow,
    }).success
  ).toBe(true);
});

test("model SQL reads only the selection's rows and is labelled exploratory", async () => {
  const store: StoreReader = async function* (_sql, _params, decode) {
    yield decode(pullFixture);
  };
  const { deps } = fixture(store);
  const prompts: string[] = [];
  const result = await ask(deps, "Which issue has the most session links?", {
    mode: "exploratory",
    complete: async (system, input) => {
      prompts.push(input);
      return system.startsWith("Write one SQLite")
        ? {
            sql: "SELECT (SELECT count(*) FROM issues) AS issues, (SELECT count(*) FROM pull_request_events) AS pulls",
          }
        : { text: "The selection holds 45 issues and one pull request event." };
    },
  });
  expect(result.kind).toBe("exploratory");
  expect(result.text).toBe("The selection holds 45 issues and one pull request event.");
  const sql = result.queries.find(
    ({ source }) => source === "Exploratory SQL written by the model"
  );
  expect(sql?.rows).toEqual([{ issues: 45, pulls: 1 }]);
  expect(JSON.parse(prompts[1] ?? "{}")).toMatchObject({ rows: [{ issues: 45, pulls: 1 }] });
});

test("model SQL cannot reach the read model, and a refused statement gets one repair", async () => {
  const { deps } = fixture(async function* () {});
  const written: string[] = [];
  await expect(
    ask(deps, "How many generations are there?", {
      mode: "exploratory",
      complete: async (_system, input) => {
        written.push(input);
        return written.length === 1
          ? { sql: "ATTACH DATABASE 'model.sqlite' AS model" }
          : { sql: "SELECT count(*) AS n FROM generation" };
      },
    })
  ).rejects.toMatchObject({ code: "invalid_sql" });
  expect(written).toHaveLength(2);
  expect(JSON.parse(written[1] ?? "{}")).toHaveProperty("sqliteError");
});

test("a snapshot published during the read model step is read again once, before any store read", async () => {
  let storeReads = 0;
  const store: StoreReader = () => {
    storeReads++;
    return (async function* () {})();
  };
  const { deps } = fixture(store);
  let calls = 0;
  const reader = (model: Parameters<typeof readModel>[0], request: ReadRequest) => {
    calls++;
    if (calls === 1) throw new ReaderError("stale_generation", "The snapshot changed.");
    return readModel(model, request);
  };
  const result = await ask(deps, "Merged pull request number 999999999", { reader });
  expect(calls).toBe(2);
  expect(storeReads).toBe(1);
  expect(result.text).toContain("No merged pull requests");
});

test("uses the configured HTTPS model gateway with one identity and no credentials in a URL", async () => {
  const env = {
    ACTIVITY_MODEL_GATEWAY_URL: "https://gateway.example.test/v1",
    ACTIVITY_ASK_MODEL: "fixture",
    ACTIVITY_MODEL_GATEWAY_AUDIENCE: "fixture-audience",
  };
  const signal = new AbortController().signal;
  const request = async (input: URL, options: RequestInit) => {
    if (input.hostname === "metadata.google.internal") {
      expect(input.searchParams.get("audience")).toBe("fixture-audience");
      return new Response("fixture-token");
    }
    expect(input.href).toBe("https://gateway.example.test/v1/chat/completions");
    expect(new Headers(options.headers).get("Authorization")).toBe("Bearer fixture-token");
    expect(options.redirect).toBe("error");
    expect(JSON.parse(String(options.body))).toMatchObject({
      model: "fixture",
      response_format: { type: "json_object" },
    });
    return Response.json({ choices: [{ message: { content: '{"read":"investigate"}' } }] });
  };
  expect(await gatewayModel(env, request)("system", "user", signal)).toEqual({
    read: "investigate",
  });
  for (const broken of [
    { ...env, ACTIVITY_MODEL_GATEWAY_URL: "http://gateway.example.test" },
    { ...env, ACTIVITY_MODEL_TOKEN_FILE: "/nonexistent/token" },
  ])
    await expect(gatewayModel(broken, request)("system", "user", signal)).rejects.toMatchObject({
      code: "model_unavailable",
    });
});
