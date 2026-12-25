import { afterEach, expect, test } from "bun:test";
import { askTranscriptSchema } from "../../../shared/ask";
import { type Selection, selectionParams } from "../../../shared/contract";
import { callerHeader, createHandler } from "../../http";
import { type Model, openModel } from "../../model";
import { createSources } from "../../sources";
import type { StoreReader } from "../../sources/store";
import type { SurfaceDependencies } from "../../surface-modules";
import type { Complete } from "./gateway";
import { routes } from "./index";
import { answer, type RunMessage } from "./job";
import { createQuery } from "./query";
import { readModel } from "./read";

function exploratory(sql: string, text: string) {
  let calls = 0;
  return async () => (++calls === 1 ? { reports: "other", sql } : { text });
}

const window = { from: "2025-01-01T04:00:00.000Z", to: "2025-01-01T08:00:00.000Z" };
const from = Date.parse(window.from);
const to = Date.parse(window.to);
const hour = 3_600_000;
const session = "1c4e28ba-1111-4222-8333-944455556666";
const outside = "2c4e28ba-1111-4222-8333-944455556666";
const priorSession = "3c4e28ba-1111-4222-8333-944455556666";
const issueSession = "4c4e28ba-1111-4222-8333-944455556666";
const models: Model[] = [];
afterEach(() => {
  for (const model of models.splice(0)) model.close();
});

const noModel: Complete = async () => {
  throw new Error("Unexpected model call");
};
const transcript: StoreReader = async function* (sql, params, decode) {
  if (!sql.includes("transcripts.messages")) throw new Error("Unexpected store read");
  yield decode({ id: "e1", kind: "assistant", at: from + hour, text: `Entry on ${params.host}` });
};

function fixture(): SurfaceDependencies & { model: Model } {
  const model = openModel(":memory:");
  models.push(model);
  const { db } = model;
  db.run(
    "UPDATE generation SET id = 'snapshot', start_at = ?, end_at = ?, observed_at = ?, published_at = ?, session_spans_generation_id = 'snapshot'",
    [from - 3 * hour, to + hour, to + hour, to + hour]
  );
  db.run("INSERT INTO issues VALUES ('DEMO-1', 'DEMO', 'Demo issue', 'testing')");
  db.run(
    "INSERT INTO memberships VALUES ('DEMO-1', 'host-d', ?, NULL, NULL, ?, ?, '[\"title\"]')",
    [issueSession, from, to]
  );
  const memberships = [
    ["exp-alpha", "host-a", session],
    ["exp-alpha", "host-b", session],
    ["exp-alpha", "host-c", priorSession],
    ["exp-beta", "host-c", outside],
    ["exp-old", "host-c", priorSession],
    ["exp-42", "host-a", session],
  ] as const;
  for (const [experiment, host, id] of memberships)
    db.run("INSERT INTO experiment_memberships VALUES (?, ?, ?, NULL, NULL, ?, ?, '[\"path\"]')", [
      experiment,
      host,
      id,
      from - 2 * hour,
      from - hour,
    ]);
  for (const [host, id, start, end] of [
    ["host-a", session, from - hour, from + 2 * hour],
    ["host-b", session, from + hour, to + hour],
    ["host-c", priorSession, from - 2 * hour, from],
    ["host-c", outside, from, to],
    ["host-d", issueSession, from, to],
  ] as const)
    db.run("INSERT INTO session_spans VALUES (?, ?, ?, ?)", [host, id, start, end]);
  for (const [host, id, at, events] of [
    ["host-a", session, from - hour, 90],
    ["host-a", session, from, 3],
    ["host-a", session, from + 2 * hour, 91],
    ["host-b", session, from, 92],
    ["host-b", session, from + hour, 5],
    ["host-b", session, to, 93],
    ["host-c", outside, from + hour, 94],
    ["host-d", issueSession, from + hour, 95],
  ] as const)
    db.run("INSERT INTO activity VALUES (?, ?, ?, ?)", [host, id, at, events]);
  db.run(
    "INSERT INTO coverage VALUES ('experiment membership', 'host-a', NULL, 'unknown', NULL, NULL)"
  );
  return { model, sources: createSources({}, transcript), store: transcript };
}

const experiments = (...ids: string[]): Selection => ({
  scope: { kind: "experiments", ids },
  window,
});
const selection = experiments("exp-alpha");
const issueSelection: Selection = { scope: { kind: "roots", roots: ["DEMO-1"] }, window };
function ask(
  deps: SurfaceDependencies,
  question: string,
  options: Partial<Pick<RunMessage, "selection" | "prior">> & {
    complete?: Complete;
    mode?: "exploratory";
    reader?: typeof readModel;
  } = {}
) {
  return answer(
    deps,
    {
      type: "run",
      id: "07859af4-4b77-4007-9390-d7017aaabe11",
      input: { question, mode: options.mode },
      selection: options.selection ?? selection,
      prior: options.prior,
      deadline: Date.now() + 60_000,
    },
    () => undefined,
    createQuery({ complete: options.complete ?? noModel, reader: options.reader })
  );
}

/** Stores a transcripts receipt per host: read whole through the window's end, or only in part. */
function readTranscripts(
  deps: SurfaceDependencies,
  states: Record<string, "complete" | "partial">
) {
  for (const [host, state] of Object.entries(states))
    deps.model.db.run("INSERT INTO coverage VALUES ('transcripts', ?, ?, ?, NULL, ?)", [
      host,
      state === "complete" ? to : from,
      state,
      state === "complete" ? to : null,
    ]);
}

// Fails if counts use issue links, stored membership dates, membership rows, or unqualified session IDs.
test("counts the distinct host and session pairs of the selected experiments without a model", async () => {
  const deps = fixture();
  for (const question of [
    "How many sessions are there?",
    "How many sessions ran?",
    "How many sessions are in scope?",
    "Count sessions.",
  ]) {
    const { answer: result } = await ask(deps, question);
    expect(result).toMatchObject({
      kind: "verified",
      receipt: { scope: selection.scope, window },
      queries: [{ rows: [{ count: 2 }] }],
    });
    expect(result.text).toMatch(/\b2 .*sessions\b/);
  }
  const { answer: union } = await ask(deps, "Count sessions.", {
    selection: experiments("exp-alpha", "exp-beta", "exp-42"),
  });
  expect(union.queries[0]?.rows).toMatchObject([{ count: 3 }]);
});

// Fails if the membership writer's "unknown" state suppresses a measured zero from the copy.
test("a recorded experiment membership source keeps an exploratory zero", async () => {
  const deps = fixture();
  readTranscripts(deps, { "host-a": "complete", "host-b": "complete" });
  let calls = 0;
  const { answer: result } = await ask(deps, "How many roles matched?", {
    complete: async (_, input) => {
      if (++calls === 1)
        return {
          reports: "other",
          sql: "SELECT count(*) AS matches FROM experiment_sessions WHERE role = 'absent'",
        };
      expect(JSON.parse(input).incompleteSources).toEqual([]);
      return { text: "No recorded roles matched." };
    },
  });
  expect(result.text).toBe("No recorded roles matched.");
  expect(result.queries.at(-1)?.rows).toEqual([{ matches: 0 }]);
  expect(calls).toBe(2);
});

// Fails if an experiment_sessions zero ignores the transcript coverage of its member hosts, whose
// session spans bound its rows as they bound session_links (review S4), or if a host outside the
// selection decides it.
test("an experiment_sessions zero reflects only the transcript coverage of member hosts", async () => {
  const run = async (partial: string) => {
    const deps = fixture();
    readTranscripts(deps, {
      "host-a": "complete",
      "host-b": "complete",
      "host-c": "complete",
      [partial]: "partial",
    });
    let calls = 0;
    const { answer: result } = await ask(deps, "How many roles matched?", {
      complete: async () =>
        ++calls === 1
          ? {
              reports: "other",
              sql: "SELECT count(*) AS matches FROM experiment_sessions WHERE role = 'absent'",
            }
          : { text: "No recorded roles matched." },
    });
    expect(result.queries.at(-1)?.rows).toEqual([{ matches: 0 }]);
    return { result, calls };
  };
  const member = await run("host-a");
  expect(member.calls).toBe(1);
  expect(member.result.text).not.toContain("No recorded roles matched.");
  expect(member.result.text).toContain("host-a");
  const unrelated = await run("host-c");
  expect(unrelated.calls).toBe(2);
  expect(unrelated.result.text).toBe("No recorded roles matched.");
  expect(unrelated.result.receipt.coverage.some(({ host }) => host === "host-c")).toBe(false);
});

// Fails if an answer omits experiment IDs absent from the snapshot.
test("mixed experiment selections name absent IDs alongside the recorded result", async () => {
  const deps = fixture();
  for (const recorded of ["exp-alpha", "exp-old"]) {
    const { answer: result } = await ask(deps, "Count sessions.", {
      selection: experiments("exp-missing", recorded, "exp-absent"),
    });
    expect(result.queries[0]?.rows).toMatchObject([
      { count: recorded === "exp-alpha" ? 2 : 0, known: 1 },
    ]);
    expect(result.text).toContain("exp-missing");
    expect(result.text).toContain("exp-absent");
  }
  const { answer: transcript } = await ask(deps, `What did session ${session} on host-b do?`, {
    selection: experiments("exp-alpha", "exp-absent"),
  });
  expect(transcript.text).toContain("exp-absent");
  expect(transcript.text).toContain("Entry on host-b");
  let calls = 0;
  const { answer: exploratory } = await ask(deps, "Which sessions were recorded?", {
    selection: experiments("exp-alpha", "exp-absent"),
    complete: async () =>
      ++calls === 1
        ? { reports: "other", sql: "SELECT count(*) AS sessions FROM experiment_sessions" }
        : { text: "There were two recorded memberships." },
  });
  expect(exploratory.kind).toBe("exploratory");
  expect(exploratory.text).toContain("exp-absent");
});

// Fails if experiment SQL widens membership or activity, omits member hosts, or asks a planner first.
test("explores only selected experiment memberships and their activity inside the observed periods and window", async () => {
  const deps = fixture();
  let calls = 0;
  const complete: Complete = async () =>
    ++calls === 1
      ? {
          reports: "other",
          sql: `SELECT s.experiment_id, s.host, s.started_at, s.ended_at, a.events
        FROM experiment_sessions s JOIN session_activity a USING (host, session_id) ORDER BY s.host`,
        }
      : { text: "Two activity rows." };
  const { answer: result } = await ask(deps, "Which sessions had activity?", { complete });
  expect(calls).toBe(2);
  expect(result.kind).toBe("exploratory");
  expect(result.queries[0]?.rows).toEqual([
    { table: "experiment_sessions", rows: 2 },
    { table: "session_activity", rows: 2 },
  ]);
  expect(result.queries.at(-1)?.rows).toEqual([
    {
      experiment_id: "exp-alpha",
      host: "host-a",
      started_at: "2025-01-01T03:00:00.000Z",
      ended_at: "2025-01-01T06:00:00.000Z",
      events: 3,
    },
    {
      experiment_id: "exp-alpha",
      host: "host-b",
      started_at: "2025-01-01T05:00:00.000Z",
      ended_at: "2025-01-01T09:00:00.000Z",
      events: 5,
    },
  ]);
  expect(
    result.receipt.coverage.filter(({ source }) => source === "transcripts").map(({ host }) => host)
  ).toEqual(["host-a", "host-b"]);
});

// Fails if explicit exploratory mode is ignored or the copy includes tables the statement does not open.
test("exploratory mode can count a bare question and copies only the table it opens", async () => {
  const { answer: result } = await ask(fixture(), "Count sessions.", {
    mode: "exploratory",
    complete: exploratory("SELECT count(*) AS n FROM experiment_sessions", "Two memberships."),
  });
  expect(result.kind).toBe("exploratory");
  expect(result.queries.map(({ rows }) => rows)).toEqual([
    [{ table: "experiment_sessions", rows: 2 }],
    [{ n: 2 }],
  ]);
});

// Fails if the issue tables remain available in the experiment copy even when absent from its prompt.
test("experiment SQL cannot query issues or pull request events", async () => {
  const deps = fixture();
  for (const table of ["issues", "pull_request_events"]) {
    await expect(
      ask(deps, "What is recorded?", {
        mode: "exploratory",
        complete: async () => ({ reports: "other", sql: `SELECT count(*) FROM ${table}` }),
      })
    ).rejects.toMatchObject({
      code: "invalid_sql",
      message: expect.stringContaining(`no such table: ${table}`),
    });
  }
});

// Fails if an empty answer omits the zero count or confuses an absent experiment with a known one.
test("explains why an experiment selection is empty without calling a model", async () => {
  const deps = fixture();
  const texts: string[] = [];
  for (const [id, known] of [
    ["exp-missing", 0],
    ["exp-old", 1],
  ] as const) {
    const { answer: result } = await ask(deps, "Which roles were active?", {
      selection: experiments(id),
    });
    expect(result).toMatchObject({
      kind: "verified",
      receipt: { scope: { kind: "experiments", ids: [id] } },
      queries: [{ rows: [{ count: 0, known }] }],
    });
    texts.push(result.text);
    if (!known) expect(result.text).toContain(id);
    else expect(result.text).toMatch(/no sessions in the window/i);
  }
  expect(texts[0]).not.toBe(texts[1]);
});

// Fails if an unrefreshed experiment source is interpreted as an empty or complete population.
test("an experiment selection with missing membership coverage fails as unknown before planning", async () => {
  const deps = fixture();
  deps.model.db.run("DELETE FROM coverage WHERE source = 'experiment membership'");
  await expect(ask(deps, "Which roles were active?")).rejects.toMatchObject({
    code: "source_unavailable",
  });
});

// Fails if a count trusts session spans left by another generation.
test("an experiment count with stale spans fails as unknown", async () => {
  const deps = fixture();
  deps.model.db.run("UPDATE generation SET session_spans_generation_id = 'older'");
  await expect(ask(deps, "Count sessions.")).rejects.toMatchObject({ code: "source_unavailable" });
});

// Fails if a new generation after the verified count prevents the exploratory SQL from reading it.
test("an exploratory experiment answer follows a generation published after the count", async () => {
  const deps = fixture();
  let republished = false;
  const result = await ask(deps, "Which sessions were recorded?", {
    mode: "exploratory",
    complete: exploratory("SELECT count(*) AS n FROM experiment_sessions", "Recorded sessions."),
    reader(model, request) {
      const result = readModel(model, request);
      if (!republished) {
        republished = true;
        model.db.run(
          "UPDATE generation SET id = 'new-snapshot', session_spans_generation_id = 'new-snapshot'"
        );
        model.db.run("DELETE FROM experiment_memberships WHERE host = 'host-b'");
      }
      return result;
    },
  }).catch((cause: unknown) => cause);
  expect(result).toMatchObject({
    answer: {
      kind: "exploratory",
      receipt: { generation: "new-snapshot" },
      queries: expect.arrayContaining([expect.objectContaining({ rows: [{ n: 1 }] })]),
    },
  });
});

// Fails if a session check ignores the experiment, its belonging period, or the requested host.
test("refuses a named session outside the selected experiment or window or on the wrong host", async () => {
  const deps = fixture();
  for (const id of [outside, priorSession, session]) {
    const question = `What did session ${id} on host-c do?`;
    await expect(ask(deps, question)).rejects.toMatchObject({
      code: "scope_conflict",
      message: expect.stringContaining(id),
    });
  }
});

// Fails if the session answer or its follow-up loses the host's transcript or membership evidence.
test("answers a member session question and its transcript follow-up with verified evidence", async () => {
  const deps = fixture();
  const question = `What did session ${session} on host-b do?`;
  const first = await ask(deps, question);
  expect(first.followable).toBe(true);
  for (const turn of [
    first,
    await ask(deps, "Show the transcript.", {
      prior: {
        question,
        focus: [],
        sessions: first.sessions,
        sessionHost: first.sessionHost,
        followable: first.followable,
      },
    }),
  ]) {
    expect(turn.answer.kind).toBe("verified");
    expect(turn.answer.text).toContain("Entry on host-b");
    expect(turn.answer.queries[0]?.rows).toEqual([
      { experimentId: "exp-alpha", host: "host-b", sessionId: session, title: null },
    ]);
    const url = new URL(turn.answer.links[0]?.href ?? "", "http://localhost/");
    expect(url.pathname).toBe("/api/ask/transcript");
    expect(url.searchParams.getAll("experiment")).toEqual(["exp-alpha"]);
    expect(url.searchParams.get("host")).toBe("host-b");
  }
});

// Fails if the inspector's session question only works for UUID session IDs.
test("a named experiment session with an opaque ID gives its verified transcript", async () => {
  const deps = fixture();
  deps.model.db.run(
    "UPDATE experiment_memberships SET session_id = 'session-1' WHERE host = 'host-b'"
  );
  deps.model.db.run("UPDATE session_spans SET session_id = 'session-1' WHERE host = 'host-b'");
  const { answer: result, followable } = await ask(
    deps,
    "What did session session-1 on host-b do?"
  );
  expect(result).toMatchObject({
    kind: "verified",
    text: expect.stringContaining("Entry on host-b"),
  });
  expect(followable).toBe(true);
});

// Fails if the child overlooks a case-insensitively named experiment outside either kind of selection.
test("refuses a known experiment ID outside an experiment or issue selection", async () => {
  const deps = fixture();
  for (const scope of [selection, issueSelection]) {
    for (const question of ["What ran on EXP-BETA?", "What ran in experiment EXP-BETA?"]) {
      await expect(ask(deps, question, { selection: scope })).rejects.toMatchObject({
        code: "scope_conflict",
        message: expect.stringMatching(
          scope === selection ? /exp-beta.*exp-alpha/i : /exp-beta.*DEMO-1/i
        ),
      });
    }
  }
});

// Fails if the recorded-ID lookup compares case: the read model keeps IDs as the experiment wrote
// them, and a question may write the same ID in any case.
test("refuses a recorded mixed-case experiment ID named in another case", async () => {
  const deps = fixture();
  deps.model.db.run(
    "UPDATE experiment_memberships SET experiment_id = 'Exp-Beta' WHERE experiment_id = 'exp-beta'"
  );
  await expect(ask(deps, "What ran on exp-beta?")).rejects.toMatchObject({
    code: "scope_conflict",
    message: expect.stringContaining("Exp-Beta"),
  });
});

// Fails if the word experiment or an ID shaped like an issue key is refused inside its selected scope.
test("allows the question to name a selected experiment ID in a different case", async () => {
  const { answer: result } = await ask(fixture(), "Which sessions ran in experiment EXP-42?", {
    selection: experiments("exp-42"),
    complete: exploratory("SELECT experiment_id FROM experiment_sessions", "One membership."),
  });
  expect(result.queries.at(-1)?.rows).toEqual([{ experiment_id: "exp-42" }]);
});

// Fails if experiment selection accepts a named issue instead of reporting a scope conflict.
test("an issue key in an experiment question conflicts with its selected scope", async () => {
  await expect(ask(fixture(), "Summarize DEMO-1.")).rejects.toMatchObject({
    code: "scope_conflict",
    message: expect.stringMatching(/DEMO-1.*exp-alpha/),
  });
});

// Fails if an issue-only question reaches the model or the same scope cannot answer a session question.
test("refuses issue-only reads before calling the model and answers member session questions", async () => {
  const deps = fixture();
  let modelCalls = 0;
  const complete: Complete = async () => {
    modelCalls++;
    throw new Error("The question should use an experiment read or refuse.");
  };
  for (const question of ["How many issues are there?", "Pull request #42", "Show the evidence."]) {
    await expect(ask(deps, question, { complete })).rejects.toMatchObject({
      status: 422,
      code: "unsupported_question",
    });
  }
  const { answer: member } = await ask(deps, `What did session ${session} on host-b do?`, {
    complete,
  });
  expect(member.kind).toBe("verified");
  expect(member.text).toContain("Entry on host-b");
  expect(modelCalls).toBe(0);
});

function readTranscript(deps: SurfaceDependencies, host: string, id: string) {
  const search = selectionParams(selection);
  search.set("host", host);
  search.set("session", id);
  return createHandler(routes(deps))(
    new Request(`http://localhost/api/ask/transcript?${search}`, {
      headers: { [callerHeader]: "alice@example.com" },
    })
  );
}

// Fails if the transcript route refuses the experiment selection or validates it as an issue response.
test("the experiment transcript route returns a member's entries and experiment identity", async () => {
  const response = await readTranscript(fixture(), "host-b", session);
  expect(response.status).toBe(200);
  const body = askTranscriptSchema.parse(await response.json());
  expect(body).toMatchObject({
    issue: null,
    experiment: "exp-alpha",
    entries: [{ text: "Entry on host-b" }],
  });
  expect(askTranscriptSchema.safeParse({ ...body, issue: "DEMO-1" }).success).toBe(false);
  expect(askTranscriptSchema.safeParse({ ...body, experiment: null }).success).toBe(false);
});

// Fails if the transcript route reads a session outside the selected experiment or period.
test("the experiment transcript route returns 404 for non-members and out-of-window sessions", async () => {
  const deps = fixture();
  deps.model.db.run("UPDATE experiment_memberships SET host = 'host-b' WHERE session_id = ?", [
    outside,
  ]);
  deps.model.db.run("UPDATE session_spans SET host = 'host-b' WHERE session_id = ?", [outside]);
  for (const [host, id] of [
    ["host-b", outside],
    ["host-c", priorSession],
  ] as const) {
    const response = await readTranscript(deps, host, id);
    expect(response.status).toBe(404);
    expect(await response.json()).toMatchObject({ error: { code: "not_found" } });
  }
});

// Fails if the transcript route reports a missing session when the experiment source is unknown.
test("the experiment transcript route reports missing coverage as unknown", async () => {
  const deps = fixture();
  deps.model.db.run("DELETE FROM coverage WHERE source = 'experiment membership'");
  const response = await readTranscript(deps, "host-c", outside);
  expect(response.status).toBe(503);
  expect(await response.json()).toMatchObject({ error: { code: "source_unavailable" } });
});
