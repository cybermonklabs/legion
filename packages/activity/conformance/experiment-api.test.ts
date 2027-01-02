import { expect, test } from "bun:test";
import type { Model } from "../server/model";
import type { Experiment } from "../server/surfaces/experiment/contract";
import {
  experimentModel,
  fixtureProject,
  mergesRead,
  pullMerged,
} from "../server/surfaces/experiment/read.fixture";
import { readerOracle, run } from "./experiment-api";
import {
  experiment,
  type FakeOptions,
  window as fixtureWindow,
  label,
  pageAnswer,
  project,
  startFake,
} from "./fake-server.fixture";
import { SchemaError, validate } from "./json-schema";
import { type Json, mutate } from "./pointer";
import { canonicalInstant, sameValue, timeKey } from "./values";

const selection = `${project}/${label}`;

/** One member of the item answer changed, so each test states the value it compares as a literal. */
function withMember(answer: Json, name: string, members: Record<string, Json>): Json {
  if (typeof answer !== "object" || answer === null || Array.isArray(answer)) return answer;
  const held = answer[name];
  if (typeof held !== "object" || held === null || Array.isArray(held)) return answer;
  return { ...answer, [name]: { ...held, ...members } };
}

async function report(options: FakeOptions = {}, mutatePointer: string | null = null) {
  const fake = startFake(options);
  try {
    return await run({
      base: fake.base,
      experiment: selection,
      from: fixtureWindow.from,
      to: fixtureWindow.to,
      mutate: mutatePointer,
      oracle: fake.oracle,
    });
  } finally {
    fake.stop();
  }
}

test("a clean run passes, and lists each member it compared", async () => {
  const { ok, report: text } = await report();
  expect(text).toContain("Result: PASSED");
  expect(ok).toBe(true);
  for (const member of [
    "total.parts.work",
    "cost.usd",
    "merged_pulls.merges",
    "merged_pulls.pulls[a1a1a1].number",
    "merged_pulls.days[2026-12-26T00:00:00Z].merges",
    "proofs.points.end",
    "proofs.points.through",
    "proofs.points.total",
    "roles[builder].states.model",
    "sessions[rig-a/s-1].parts.work",
    "grades.measures[proofs].coverage[#0].listed_at",
    "sources.merges.version",
    "notes",
    "record.metrics",
    "record.run_id",
    "record.run_name",
    "record.readings_unknown",
    "sources.record.version",
    "sources.record.published_at",
  ])
    expect(text).toContain(`equal        ${member}`);
  expect(text).toMatch(/equal {8}record\.readings\[[^\]]+\]\.values\.checked\.points/);
  expect(text).toContain("not compared total.hours");
  expect(text).toContain("not compared per_proof");
  expect(text).not.toContain("not compared record");
  expect(text).not.toContain("UNEXPLAINED");
  expect(text).not.toContain("UNREAD");
});

test("the run names the one cutoff it read on both sides of the API read", async () => {
  const { report: text } = await report();
  expect(text).toContain("the page read g1");
  expect(text).toContain("sources.sessions.published_at");
});

test("a mutated number fails and names the member", async () => {
  const { ok, report: text } = await report({}, "/total/parts/work");
  expect(ok).toBe(false);
  expect(text).toContain("the mutation control works");
  expect(text).toContain("total.parts.work");
  expect(text).toContain("Result: FAILED");
});

test("a mutated count, dollar amount, identifier and timestamp each fail", async () => {
  for (const [pointer, member] of [
    ["/total/sessions", "total.sessions"],
    ["/merged_pulls/merges", "merged_pulls.merges"],
    ["/proofs/points/end", "proofs.points.end"],
    ["/cost/usd", "cost.usd"],
    ["/merged_pulls/pulls/0/number", "merged_pulls.pulls[a1a1a1].number"],
    ["/merged_pulls/pulls/0/merged_at", "merged_pulls.pulls[a1a1a1].merged_at"],
    ["/proofs/points/through", "proofs.points.through"],
  ] as const) {
    const { ok, report: text } = await report({}, pointer);
    expect(ok).toBe(false);
    expect(text).toContain(`the comparison fails at ${member}`);
  }
});

// The record is the page's one run, member by member; a record reason, like every reason, is
// compared as present or absent, so a changed text alone is not a difference.
test("a mutated record identifier, reading value or record time each fail", async () => {
  for (const [pointer, member] of [
    ["/record/run_id", "record.run_id"],
    ["/record/run_name", "record.run_name"],
    ["/record/readings/0/values/checked.points", "values.checked.points"],
    ["/sources/record/version", "sources.record.version"],
  ] as const) {
    const { ok, report: text } = await report({}, pointer);
    expect([pointer, ok]).toEqual([pointer, false]);
    expect(text).toContain("the comparison fails at");
    expect(text).toContain(member);
  }
});

test("a reading the page shows and the answer's record does not hold fails", async () => {
  const { ok, report: text } = await report({
    page: (answer) => {
      const [run] = answer.record.runs;
      if (run === undefined) throw new Error("The fake page has no record run.");
      const extra = { at: "2026-12-26T07:00:00Z", step: 4, values: { "checked.points": 8 } };
      return {
        ...answer,
        record: { ...answer.record, runs: [{ ...run, readings: [...run.readings, extra] }] },
      };
    },
  });
  expect(ok).toBe(false);
  expect(text).toContain("the page shows the reading and the answer's record does not");
});

test("a mutation of a member the driver does not compare says not compared", async () => {
  for (const pointer of ["/total/hours", "/sessions/0/model_calls"]) {
    const { ok, report: text } = await report({}, pointer);
    expect(ok).toBe(false);
    expect(text).toContain("Mutation control");
    expect(text).toContain(`not compared: ${pointer}`);
    expect(text).not.toContain("the mutation control works");
  }
});

test("a difference the answer has without the change does not count as catching the change", async () => {
  const reordered: FakeOptions = {
    page: (answer) => ({
      ...answer,
      roles: answer.roles.map((role) => ({ ...role, top: role.top.toReversed() })),
    }),
  };
  const unseen = await report(reordered, "/total/hours");
  expect(unseen.report).toContain("DIFFERENT    roles[builder].top order");
  expect(unseen.report).toContain("not compared: /total/hours");
  expect(unseen.report).not.toContain("the mutation control works");
  const seen = await report(reordered, "/total/sessions");
  expect(seen.report).toContain("the comparison fails at total.sessions\n");
});

test("a mutation of a row key says not compared when no row moves", async () => {
  const { report: text } = await report({}, "/grades/measures/0/coverage/0/state");
  expect(text).toContain("Mutation control");
});

test("two generations fail, and the driver compares nothing", async () => {
  const { ok, report: text } = await report({
    page: (answer, read) =>
      read === 1
        ? answer
        : {
            ...answer,
            receipt: { ...answer.receipt, generation: "g2", publishedAt: "2026-12-27T00:30:00Z" },
          },
  });
  expect(ok).toBe(false);
  expect(text).toContain("the data changed during the run");
  expect(text).toContain("g1");
  expect(text).toContain("g2");
  expect(text).toContain("The driver compared nothing");
  expect(text).not.toContain("Members:");
});

test("an answer of another data set fails before the members are compared", async () => {
  const { ok, report: text } = await report({
    item: (answer) => mutate(answer, "/sources/sessions/published_at").document,
  });
  expect(ok).toBe(false);
  expect(text).toContain("two data sets");
  expect(text).toContain("The driver compared nothing");
});

test("a missing schema member fails against the document the server publishes", async () => {
  const { ok, report: text } = await report({
    itemRequired: ["experiment", "label", "window", "notes"],
    item: (answer) => {
      const { notes, ...rest } = answer as Record<string, unknown>;
      expect(notes).toBeDefined();
      return rest as typeof answer;
    },
  });
  expect(ok).toBe(false);
  expect(text).toContain("the schema the /api/v2/openapi document publishes");
  expect(text).toContain('the member "notes" is required and absent');
});

test("a member of the answer that no rule accounts for fails the run", async () => {
  const { ok, report: text } = await report({
    item: (answer) => ({ ...(answer as Record<string, unknown>), surprise: 7 }) as typeof answer,
  });
  expect(ok).toBe(false);
  expect(text).toContain("UNEXPLAINED  /surprise");
});

test("a route that takes a query key it does not read fails the rule check", async () => {
  const { ok, report: text } = await report({ acceptUnknownKey: true });
  expect(ok).toBe(false);
  expect(text).toContain("FAIL  a route refuses a query key it does not read");
});

test("the window, paging and list rules pass against the fake, and the selection check names the sessions", async () => {
  const { report: text } = await report();
  for (const rule of [
    "a list answers {items, total, limit, offset}",
    "a window is from and to, half-open",
    "a page out of bounds answers INVALID_LIMIT or INVALID_OFFSET",
    `the page's experiment=${selection} and the route hold the same sessions`,
  ])
    expect(text).toContain(`pass  ${rule}`);
  expect(text).toContain("both hold 2 sessions");
});

test("an uncounted list names its reason and detail; a window the model does not cover is not compared", async () => {
  const covers = "The read model covers 2026-12-26T00:00:00.000Z to 2026-12-27T00:00:00.000Z.";
  const uncovered = await report({
    list: (answer) => ({
      ...(answer as Record<string, Json>),
      items: [],
      total: null,
      total_unknown: { reason: "window_not_covered", detail: covers },
    }),
  });
  expect(uncovered.report).toContain("pass  a list answers {items, total, limit, offset}");
  expect(uncovered.report).toContain(
    `the list reads a window its own read model does not cover (${covers}), which no server without one answers, so the two lists are not compared here`
  );
  const silent = await report({
    list: (answer) => ({
      ...(answer as Record<string, Json>),
      total: null,
      total_unknown: { reason: "membership_refused", detail: "" },
    }),
  });
  expect(silent.ok).toBe(false);
  expect(silent.report).toContain(
    "FAIL  a list answers {items, total, limit, offset} (R1.4) [/api/v2/projects/GROVE/activity/experiments]: total_unknown membership_refused carries no detail, which the design requires of every reason"
  );
  const invented = await report({
    list: (answer) => ({
      ...(answer as Record<string, Json>),
      total: null,
      total_unknown: { reason: "no_idea", detail: "a reason the design does not list" },
    }),
  });
  expect(invented.ok).toBe(false);
  expect(invented.report).toContain(
    'total_unknown.reason is "no_idea", which the design does not list'
  );
});

test("the item route is read with include=sessions only where the document declares the key", async () => {
  const takes = startFake();
  try {
    await run({
      base: takes.base,
      experiment: selection,
      from: fixtureWindow.from,
      to: fixtureWindow.to,
      oracle: takes.oracle,
    });
    expect(takes.itemQueries[0]).toContain("include=sessions");
  } finally {
    takes.stop();
  }
  // A route refuses a key it does not declare, so a driver that always sends it reads a 400.
  const refuses = startFake({ itemKeys: ["from", "to"] });
  try {
    const { report: text } = await run({
      base: refuses.base,
      experiment: selection,
      from: fixtureWindow.from,
      to: fixtureWindow.to,
      oracle: refuses.oracle,
    });
    expect(refuses.itemQueries[0]).not.toContain("include");
    expect(text).toContain("the document declares no include key");
  } finally {
    refuses.stop();
  }
});

test("the schema reader refuses a keyword it does not read instead of passing the value", () => {
  expect(() => validate(1, { type: "integer", unheardOf: true }, {})).toThrow(SchemaError);
  expect(validate(1, { type: "integer" }, {})).toEqual([]);
  expect(validate("x", { type: "integer" }, {})).toEqual([
    { pointer: "/", detail: "the value is string, not integer" },
  ]);
});

test("a dollar amount is rounded on each side from its own number, never divided from the other", () => {
  // An amount of $0.12345674 over two proofs. Each side rounds its own amount to six places.
  expect(sameValue("usd", 0.06172837, 0.061728)).toBe(true);
  expect(sameValue("usd", 0.061728, 0.061729)).toBe(false);
  expect(sameValue("usd", 12.5, 12.5000004)).toBe(true);
  expect(sameValue("number", 0.06172837, 0.061728)).toBe(false);
});

test("a dollar amount under the sixth place passes the run, and one at it fails", async () => {
  const near = await report({
    item: (answer) => withMember(answer, "cost", { usd: 12.5000004 }),
  });
  expect(near.ok).toBe(true);
  const apart = await report({
    item: (answer) => withMember(answer, "cost", { usd: 12.500001 }),
  });
  expect(apart.ok).toBe(false);
  expect(apart.report).toContain("cost.usd");
});

test("a page that counts no session equals an answer of 0 with no reason, and a null count needs a reason", async () => {
  const none = (answer: Experiment) => ({
    ...answer,
    total: { ...answer.total, sessions: 0, unmeasured: 0 },
  });
  const proved = await report({
    page: none,
    item: (answer) =>
      withMember(answer, "total", { sessions: 0, sessions_unknown: null, unmeasured: 0 }),
  });
  expect(proved.ok).toBe(true);
  expect(proved.report).toContain("equal        total.sessions = 0\n");
  expect(proved.report).toContain("equal        total.sessions_unknown = null\n");
  const silent = await report({
    page: none,
    item: (answer) =>
      withMember(answer, "total", { sessions: null, sessions_unknown: null, unmeasured: null }),
  });
  expect(silent.ok).toBe(false);
  expect(silent.report).toContain(
    "DIFFERENT    total.sessions: the API answers null and sends no reason beside it"
  );
});

test("a number the answer does not hold reads as unknown with its own reason, in each form it writes it", async () => {
  const refused = "the membership replica refused the read";
  const beside = await report({
    item: (answer) => withMember(answer, "total", { sessions: null, sessions_unknown: refused }),
  });
  // The page counts its sessions, so the two servers hold no number to compare, not an equality.
  expect(beside.report).toContain(
    `UNKNOWN      total.sessions: the API holds no number here (${refused})`
  );
  const part = "the merge facts were not read";
  const inside = await report({
    item: (answer) => withMember(answer, "merged_pulls", { merges: null, reason: part }),
  });
  expect(inside.report).toContain(
    `UNKNOWN      merged_pulls.merges: the API holds no number here (${part})`
  );
  const silent = await report({
    item: (answer) => withMember(answer, "merged_pulls", { merges: null, reason: null }),
  });
  expect(silent.ok).toBe(false);
  expect(silent.report).toContain(
    "DIFFERENT    merged_pulls.merges: the API answers null and sends no reason beside it"
  );
  // A part of the split is a member of `parts`; its reason is its entry in `parts_unknown`.
  const listed = "the waiting time was not read";
  const modelWork = {
    part: "model_work",
    reason: "session hours give no model time net of failed requests",
  };
  const objectOf = (value: Json | undefined) =>
    typeof value === "object" && value !== null && !Array.isArray(value) ? value : null;
  const withoutWaiting = (answer: Json, entries: Json[]) => {
    const parts = objectOf(objectOf(objectOf(answer)?.total)?.parts);
    if (parts === null) return answer;
    return withMember(answer, "total", {
      parts: { ...parts, waiting: null },
      parts_unknown: entries,
    });
  };
  const fromList = await report({
    item: (answer) => withoutWaiting(answer, [modelWork, { part: "waiting", reason: listed }]),
  });
  expect(fromList.report).toContain(
    `UNKNOWN      total.parts.waiting: the API holds no number here (${listed})`
  );
  const unlisted = await report({ item: (answer) => withoutWaiting(answer, [modelWork]) });
  expect(unlisted.ok).toBe(false);
  expect(unlisted.report).toContain(
    "DIFFERENT    total.parts.waiting: the API answers null and sends no reason beside it"
  );
});

test("the call counts read as unknown under their one reason, calls_unknown", async () => {
  const unread = "the calls were not read";
  const spoken = await report({
    item: (answer) =>
      withMember(answer, "cost", {
        model_calls: null,
        unpriced: null,
        uncosted: null,
        calls_unknown: unread,
      }),
  });
  expect(spoken.report).toContain(
    `UNKNOWN      cost.unpriced: the API holds no number here (${unread})`
  );
  const silent = await report({
    item: (answer) =>
      withMember(answer, "cost", {
        model_calls: null,
        unpriced: null,
        uncosted: null,
        calls_unknown: null,
      }),
  });
  expect(silent.ok).toBe(false);
  expect(silent.report).toContain(
    "DIFFERENT    cost.unpriced: the API answers null and sends no reason beside it"
  );
});

test("a null grader count reads as unknown under its own reason, and fails without one", async () => {
  const unread = "the record was not read";
  const functions = (reason: string | null) => ({
    start: null,
    end: null,
    added: null,
    from: null,
    through: null,
    covers_window: null,
    total: null,
    linked: null,
    unmeasured: null,
    reason,
  });
  const graded = (reason: string | null) => (answer: Json) =>
    withMember(answer, "proofs", { functions: functions(reason) });
  const spoken = await report({ item: graded(unread) });
  expect(spoken.report).toContain(
    `UNKNOWN      proofs.functions.added: the API holds no number here (${unread})`
  );
  const silent = await report({ item: graded(null) });
  expect(silent.ok).toBe(false);
  expect(silent.report).toContain(
    "DIFFERENT    proofs.functions.added: the API answers null and sends no reason beside it"
  );
});

test("the driver reads the page's numbers from the oracle it is given, once before and once after the API read", async () => {
  const fake = startFake();
  let reads = 0;
  try {
    const outcome = await run({
      base: fake.base,
      experiment: selection,
      from: fixtureWindow.from,
      to: fixtureWindow.to,
      oracle: {
        name: "a counted page",
        read: async () => {
          reads += 1;
          return { experiment: pageAnswer() };
        },
      },
    });
    expect(outcome.ok).toBe(true);
    expect(outcome.report).toContain("page: a counted page");
    expect(reads).toBe(2);
  } finally {
    fake.stop();
  }
});

/** Gives the label `labelled` the `measured` session of `forest-exp-a`, as a project issue does. */
function labelMember(model: Model, labelled: string) {
  model.db.run(
    `INSERT INTO experiment_memberships
       (experiment_id, host, session_id, title, role, started_at, ended_at, evidence)
     SELECT ?, host, session_id, title, role, started_at, ended_at, '["issue_label"]'
     FROM experiment_memberships WHERE experiment_id = 'forest-exp-a' AND session_id = 'measured'`,
    [labelled]
  );
}

test("the reader oracle reads the page's selection: an ID reads its launch, a project's label only the label's sessions", async () => {
  using model = experimentModel();
  const labelled = `${fixtureProject}/experiment:forest-exp-a`;
  labelMember(model, labelled);
  const day = { from: "2026-12-26T00:00:00Z", to: "2026-12-27T00:00:00Z" };
  const sessions = async (value: string) => {
    const read = await readerOracle(model, { experiment: value, ...day }, fixtureProject).read();
    if (!("experiment" in read)) throw new Error(read.fault);
    return {
      sessions: read.experiment.total.sessions,
      window: read.experiment.receipt.window,
      projectless: read.experiment.mergedPulls.reason?.includes("names no project") ?? false,
    };
  };
  const window = { from: "2026-12-26T00:00:00.000Z", to: "2026-12-27T00:00:00.000Z" };
  expect(await sessions("forest-exp-a")).toEqual({ sessions: 4, window, projectless: false });
  expect(await sessions(labelled)).toEqual({ sessions: 1, window, projectless: false });
});

test("the reader oracle reads a label's merges under the label's own project, and a bare ID's under the configured project", async () => {
  using model = experimentModel();
  mergesRead(model);
  pullMerged(model, 1, Date.parse("2026-12-26T01:00:00Z"));
  labelMember(model, "FIXTURE/experiment:forest-exp-a");
  const merged = async (experiment: string, configured: string) => {
    const oracle = readerOracle(
      model,
      { experiment, from: "2026-12-26T00:00:00Z", to: "2026-12-27T00:00:00Z" },
      configured
    );
    const read = await oracle.read();
    if (!("experiment" in read)) throw new Error(read.fault);
    const { merges, pulls, reason } = read.experiment.mergedPulls;
    return { name: oracle.name, merges, pulls: pulls.map(({ number }) => number), reason };
  };
  expect(await merged("FIXTURE/experiment:forest-exp-a", "GROVE")).toEqual({
    name: "readExperiment in process, experiment FIXTURE/experiment:forest-exp-a, project FIXTURE",
    merges: 1,
    pulls: [1],
    reason: null,
  });
  expect(await merged("forest-exp-a", "GROVE")).toEqual({
    name: "readExperiment in process, experiment forest-exp-a, project GROVE",
    merges: null,
    pulls: [],
    reason: "the merge facts were never read",
  });
  expect(await merged("forest-exp-a", "FIXTURE")).toEqual({
    name: "readExperiment in process, experiment forest-exp-a, project FIXTURE",
    merges: 1,
    pulls: [1],
    reason: null,
  });
});

test("the reader oracle gives the reader's refusal and a time the parser refuses as faults, not as numbers", async () => {
  using model = experimentModel();
  const fault = async (from: string, to: string) =>
    readerOracle(model, { experiment: "forest-exp-a", from, to }, fixtureProject).read();
  expect(await fault("2026-12-18T00:00:00Z", "2026-12-26T00:00:00.001Z")).toEqual({
    fault:
      "the page's reader refuses: The Experiment routes read at most 168 hours, and 2026-12-18T00:00:00.000Z to 2026-12-26T00:00:00.001Z is longer.",
  });
  expect(await fault("2026-12-26 00:00:00Z", "2026-12-27T00:00:00Z")).toEqual({
    fault:
      "the window is not two RFC 3339 times: Use an RFC 3339 timestamp with seconds and an offset.",
  });
});

test("the experiment and label of a top-level route and a label route", async () => {
  const fake = startFake();
  try {
    const outcome = await run({
      base: fake.base,
      experiment,
      from: fixtureWindow.from,
      to: fixtureWindow.to,
      oracle: fake.oracle,
    });
    expect(outcome.ok).toBe(false);
    expect(outcome.report).toContain("Result: FAILED");
  } finally {
    fake.stop();
  }
});

const recordPointers = [
  ["/record/metrics/0", "record.metrics"],
  ["/record/run_id", "record.run_id"],
  ["/record/run_name", "record.run_name"],
  ["/record/repository", "record.repository"],
  ["/record/readings/0/at", "record.readings"],
  ["/record/readings/0/step", "record.readings"],
  ["/record/readings/0/values/checked.points", "values.checked.points"],
  ["/record/readings/0/values/total.points", "values.total.points"],
  ["/record/reason", "record.reason"],
  ["/sources/record/observed_at", "sources.record.observed_at"],
  ["/sources/record/version", "sources.record.version"],
  ["/sources/record/published_at", "sources.record.published_at"],
] as const;

test("each record member changed on the answer side fails the run at that member", async () => {
  for (const [pointer, member] of recordPointers) {
    const { ok, report: text } = await report({}, pointer);
    const control = text.split("\n").find((line) => line.includes("mutation control")) ?? "NONE";
    expect([pointer, ok]).toEqual([pointer, false]);
    expect([pointer, control]).toEqual([
      pointer,
      expect.stringContaining("the mutation control works"),
    ]);
    expect([pointer, control]).toEqual([pointer, expect.stringContaining(member)]);
  }
});

test("each record reason changed in presence on the answer side fails the run at that member", async () => {
  const cases: [string, (answer: Json) => Json, string][] = [
    [
      "readings_unknown null",
      (answer) => withMember(answer, "record", { readings_unknown: null }),
      "record.readings_unknown",
    ],
    [
      "record reason beside readings",
      (answer) => withMember(answer, "record", { reason: "a reason" }),
      "record.reason",
    ],
    [
      "source reason null",
      (answer) => {
        if (typeof answer !== "object" || answer === null || Array.isArray(answer)) return answer;
        return {
          ...answer,
          sources: withMember(answer.sources as Json, "record", { reason: null }),
        };
      },
      "sources.record.reason",
    ],
    ["record null", (answer) => ({ ...(answer as object), record: null }), "record"],
  ];
  for (const [name, item, member] of cases) {
    // The control: the clean run passes.
    const { ok, report: text } = await report({ item });
    const different = text.split("\n").filter((line) => line.startsWith("  DIFFERENT"));
    expect([name, ok]).toEqual([name, false]);
    expect([name, different.some((line) => line.includes(` ${member}:`))]).toEqual([name, true]);
  }
  expect((await report()).ok).toBe(true);
});

test("a page run with no reading beside the answer's readings fails, and so does a page reading the answer lacks", async () => {
  const pageFewer = await report({
    page: (answer) => ({
      ...answer,
      record: {
        ...answer.record,
        runs: answer.record.runs.map((run) => ({ ...run, readings: [] })),
      },
    }),
  });
  expect(pageFewer.ok).toBe(false);
  const pageMore = await report({
    page: (answer) => {
      const [run] = answer.record.runs;
      if (run === undefined) throw new Error("no run");
      const extra = { at: "2026-12-26T08:00:00Z", step: 9, values: { "checked.points": 1 } };
      return {
        ...answer,
        record: { ...answer.record, runs: [{ ...run, readings: [...run.readings, extra] }] },
      };
    },
  });
  expect(pageMore.ok).toBe(false);
  expect(pageMore.report).toContain("the page shows the reading and the answer's record does not");
});

test("the skip hides only the run's MLflow experiment name, which differs from the item's ID where a repository experiment keeps its record under its bare ID", async () => {
  // A changed experiment name alone passes: that is what the skip hides.
  const renamed = await report({
    page: (answer) => ({
      ...answer,
      record: {
        ...answer.record,
        runs: answer.record.runs.map((run) => ({ ...run, experiment: "another-name" })),
      },
    }),
  });
  expect(renamed.ok).toBe(true);
  // The control: an extra page member on the run, beside the experiment, is reported as unread.
  const extra = await report({
    page: (answer) =>
      ({
        ...answer,
        record: {
          ...answer.record,
          runs: answer.record.runs.map((run) => ({
            ...run,
            experimentId: 7,
            extra: { experiment: 3 },
          })),
        },
      }) as typeof answer,
  });
  const unread = extra.report.split("\n").filter((line) => line.includes("UNREAD"));
  expect(extra.ok).toBe(false);
  expect(unread.join("\n")).toContain("/record/runs/*/experimentId");
  expect(unread.join("\n")).toContain("/record/runs/*/extra/experiment");
});

test("a page run whose version is not the answer's record source's fails", async () => {
  const version = await report({
    page: (answer) => ({
      ...answer,
      record: {
        ...answer.record,
        runs: answer.record.runs.map((run) => ({ ...run, version: "2026-12-26T05:00:00Z" })),
      },
    }),
  });
  expect(version.ok).toBe(false);
  expect(version.report).toContain("DIFFERENT    record.runs.version");
});

test("a page run's version compares as an instant with the answer's, and a version on one side only fails", async () => {
  const pageVersion = (version: string | null) => (answer: Experiment) => ({
    ...answer,
    record: {
      ...answer.record,
      runs: answer.record.runs.map((run) => ({ ...run, version })),
    },
  });
  const answerVersion = (version: string | null) => (answer: Json) => {
    if (typeof answer !== "object" || answer === null || Array.isArray(answer)) return answer;
    return { ...answer, sources: withMember(answer.sources as Json, "record", { version }) };
  };
  // One instant written another way, on each side, is the same version.
  for (const written of ["2026-12-26T06:00:00.000Z", "2026-12-26T07:00:00+01:00"]) {
    expect([written, (await report({ page: pageVersion(written) })).ok]).toEqual([written, true]);
    expect([written, (await report({ item: answerVersion(written) })).ok]).toEqual([written, true]);
  }
  // A version on one side only fails at the run's version. With no version in the answer, beside
  // its source reason, the walk finds sources.record.version unknown, not different.
  for (const options of [{ page: pageVersion(null) }, { item: answerVersion(null) }]) {
    const { ok, report: text } = await report(options);
    expect(ok).toBe(false);
    expect(text).toContain("DIFFERENT    record.runs.version");
  }
});

test("a value the page's reading shows and the answer's reading leaves out fails", async () => {
  const dropped = await report({
    item: (answer) => {
      const record = (answer as { record: { readings: { values: Record<string, number> }[] } })
        .record;
      const [first, ...rest] = record.readings;
      if (first === undefined) throw new Error("The fake answer has no reading.");
      const { "total.points": _total, ...values } = first.values;
      return withMember(answer, "record", { readings: [{ ...first, values }, ...rest] as Json });
    },
  });
  expect(dropped.ok).toBe(false);
  expect(dropped.report).toContain("the page shows the value and the answer's reading does not");
  expect(dropped.report).toContain(".values.total.points");
});

test("two readings at one time compare each by its own step", async () => {
  // A second reading at the first reading's time, of another step and other values, on both sides.
  const twin = <T extends { step: number; values: Record<string, number> }>(reading: T): T => ({
    ...reading,
    step: reading.step + 100,
    values: Object.fromEntries(
      Object.entries(reading.values).map(([key, value]) => [key, value + 1])
    ),
  });
  const both = await report({
    page: (answer) => ({
      ...answer,
      record: {
        ...answer.record,
        runs: answer.record.runs.map((run) => ({
          ...run,
          readings: [...run.readings, ...run.readings.slice(0, 1).map(twin)],
        })),
      },
    }),
    item: (answer) => {
      const record = (
        answer as { record: { readings: { step: number; values: Record<string, number> }[] } }
      ).record;
      return withMember(answer, "record", {
        readings: [...record.readings, ...record.readings.slice(0, 1).map(twin)] as Json,
      });
    },
  });
  expect(both.report).toContain("Result: PASSED");
  expect(both.ok).toBe(true);
});

test("a reading the page shows at another reading's time fails where the answer lacks it or one of its values", async () => {
  // The page shows a second reading at the first reading's time, of another step, same values.
  const page = (answer: Experiment): Experiment => ({
    ...answer,
    record: {
      ...answer.record,
      runs: answer.record.runs.map((run) => ({
        ...run,
        readings: [
          ...run.readings,
          ...run.readings.slice(0, 1).map((reading) => ({ ...reading, step: reading.step + 100 })),
        ],
      })),
    },
  });
  const lacking = await report({ page });
  expect(lacking.ok).toBe(false);
  expect(lacking.report).toContain("the page shows the reading and the answer's record does not");
  // The answer holds the second reading too, but without one of the values the page shows.
  const partial = await report({
    page,
    item: (answer) => {
      const record = (
        answer as { record: { readings: { step: number; values: Record<string, number> }[] } }
      ).record;
      const [first, ...rest] = record.readings;
      if (first === undefined) throw new Error("The fake answer has no reading.");
      const { "total.points": _total, ...values } = first.values;
      return withMember(answer, "record", {
        readings: [first, ...rest, { ...first, step: first.step + 100, values }] as Json,
      });
    },
  });
  expect(partial.ok).toBe(false);
  expect(partial.report).toContain("the page shows the value and the answer's reading does not");
  expect(partial.report).toContain(".values.total.points");
});

test("an answer record that holds one reading twice fails, whichever copy is whole and however its time is written", async () => {
  type Order = "partial first" | "whole first" | "same" | "partial first, written another way";
  const twice = (order: Order) => (answer: Json) => {
    const record = (answer as { record: { readings: { values: Record<string, number> }[] } })
      .record;
    const [first, ...rest] = record.readings;
    if (first === undefined) throw new Error("The fake answer has no reading.");
    const { "total.points": _total, ...values } = first.values;
    // The fixture's reading is at 06:00Z; +01:00 writes the same instant another way.
    const copy =
      order === "same"
        ? first
        : order === "partial first, written another way"
          ? { ...first, at: "2026-12-26T07:00:00+01:00", values }
          : { ...first, values };
    const readings = order.startsWith("partial first") ? [copy, first] : [first, copy];
    return withMember(answer, "record", { readings: [...readings, ...rest] as Json });
  };
  const orders: Order[] = [
    "partial first",
    "whole first",
    "same",
    "partial first, written another way",
  ];
  for (const order of orders) {
    const { ok, report: text } = await report({ item: twice(order) });
    expect([order, ok]).toEqual([order, false]);
    expect(text).toContain(
      "DIFFERENT    record.readings[2026-12-26T06:00:00Z/3]: the answer's record holds the reading twice"
    );
  }
  // The control: two readings whose times are not RFC 3339 are two readings, not one held twice.
  const unreadable = await report({
    item: (answer) => {
      const record = (answer as { record: { readings: { at: string }[] } }).record;
      const [first, ...rest] = record.readings;
      if (first === undefined) throw new Error("The fake answer has no reading.");
      const copies = [
        { ...first, at: "not a time" },
        { ...first, at: "another time" },
      ];
      return withMember(answer, "record", { readings: [...copies, ...rest] as Json });
    },
  });
  expect(unreadable.ok).toBe(false);
  expect(unreadable.report).not.toContain("holds the reading twice");
  expect(unreadable.report).toContain(
    "the page shows the reading and the answer's record does not"
  );
});

/** The answer's record with its first reading's time set to `at`, or beside that reading. */
function firstReadingAt(at: string, beside = false) {
  return (answer: Json): Json => {
    const record = (answer as { record: { readings: { at: string }[] } }).record;
    const [first, ...rest] = record.readings;
    if (first === undefined) throw new Error("The fake answer has no reading.");
    const moved = { ...first, at };
    return withMember(answer, "record", {
      readings: (beside ? [first, moved, ...rest] : [moved, ...rest]) as Json,
    });
  };
}

/** The page's one record run with its first reading's time set to `at`. */
function pageReadingAt(at: string) {
  return (answer: Experiment): Experiment => ({
    ...answer,
    record: {
      ...answer.record,
      runs: answer.record.runs.map((run) => ({
        ...run,
        readings: run.readings.map((reading, index) =>
          index === 0 ? { ...reading, at } : reading
        ),
      })),
    },
  });
}

test("a reading time that is no RFC 3339 text joins no instant, even written as the instant's key", async () => {
  // The driver's key of the fixture's reading at 2026-12-26T06:00:00Z.
  const instantKey = "1798264800000.000000000";
  const alone = await report({ item: firstReadingAt(instantKey) });
  expect(alone.ok).toBe(false);
  expect(alone.report).toContain(
    "record.readings[2026-12-26T06:00:00Z/3]: the page shows the reading and the answer's record does not"
  );
  // Beside the true reading it is a second reading, which the page does not show, and not the
  // true reading held twice.
  const beside = await report({ item: firstReadingAt(instantKey, true) });
  expect(beside.ok).toBe(false);
  expect(beside.report).not.toContain("holds the reading twice");
  expect(beside.report).toContain("the page's record run has no reading at that time and step");
  // The report names the row by the time the answer writes, not by the key it joins by.
  expect(beside.report).toContain(`record.readings[${instantKey}/3]`);
  expect(beside.report).not.toContain("record.readings[text ");
});

test("a reading whose time both sides write as one text that is no RFC 3339 time is one reading", async () => {
  const both = await report({
    page: pageReadingAt("not a time"),
    item: firstReadingAt("not a time"),
  });
  expect(both.report).toContain("Result: PASSED");
  expect(both.ok).toBe(true);
  // The control: another text on the page is another reading.
  const other = await report({
    page: pageReadingAt("another time"),
    item: firstReadingAt("not a time"),
  });
  expect(other.ok).toBe(false);
  expect(other.report).toContain(
    "record.readings[another time/3]: the page shows the reading and the answer's record does not"
  );
});

test("zeros past a time's ninth fraction digit name the same instant, and another digit names another", async () => {
  const nine = "2026-12-26T06:00:00.123456789Z";
  expect(timeKey("2026-12-26T06:00:00.1234567890Z")).toBe(timeKey(nine));
  expect(timeKey("2026-12-26T07:00:00.123456789000+01:00")).toBe(timeKey(nine));
  expect(timeKey("2026-12-26T06:00:00.1234567891Z")).not.toBe(timeKey(nine));
  // Only the zeros at the end name no finer instant: a zero before a later digit counts.
  expect(timeKey("2026-12-26T06:00:00.12345678901Z")).not.toBe(
    timeKey("2026-12-26T06:00:00.1234567891Z")
  );
  expect(timeKey("1798264800123.456789000")).not.toBe(timeKey(nine));
  expect(sameValue("timestamp", "2026-12-26T06:00:00.1234567890Z", nine)).toBe(true);
  // Through the driver: the answer writes the page's 06:00Z reading with ten fraction digits.
  const ten = await report({ item: firstReadingAt("2026-12-26T06:00:00.0000000000Z") });
  expect(ten.report).toContain("Result: PASSED");
  expect(ten.ok).toBe(true);
  const finer = await report({ item: firstReadingAt("2026-12-26T06:00:00.0000000001Z") });
  expect(finer.ok).toBe(false);
});

test("a publication time or a record version written as an instant's key is a text, and matches no time", async () => {
  const published = await report({
    item: (answer) => {
      const sources = (answer as { sources: { sessions: { published_at: string } } }).sources;
      const key = canonicalInstant(sources.sessions.published_at);
      if (key === null) throw new Error("The fake answer's publication time is no RFC 3339 time.");
      return withMember(answer, "sources", {
        sessions: { ...sources.sessions, published_at: key },
      });
    },
  });
  expect(published.ok).toBe(false);
  expect(published.report).toContain("two data sets");
  const at = "2026-12-26T06:00:00Z";
  const key = "1798264800000.000000000";
  const version = await report({
    page: (answer) => ({
      ...answer,
      record: {
        ...answer.record,
        runs: answer.record.runs.map((run) => ({ ...run, version: at })),
      },
    }),
    item: (answer) => {
      const sources = (answer as { sources: { record: Record<string, Json> } }).sources;
      return withMember(answer, "sources", { record: { ...sources.record, version: key } });
    },
  });
  expect(version.ok).toBe(false);
  expect(version.report).toContain(
    `the page's run is of version ${at} and the answer's record source of ${key}`
  );
});

test("a day from 29 to 31 past its month's end or 24:00:00 is no RFC 3339 time, though Date.parse rolls it over; nor is any other field out of its range", () => {
  // Date.parse rolls these over into the next day, month or year.
  for (const text of [
    "2026-02-30T00:00:00Z",
    "2026-02-29T00:00:00Z",
    "2026-04-31T00:00:00Z",
    "2026-12-25T24:00:00Z",
    "2026-12-31T24:00:00.000Z",
  ])
    expect([text, Number.isFinite(Date.parse(text)), canonicalInstant(text)]).toEqual([
      text,
      true,
      null,
    ]);
  // Date.parse refuses these too: a day past 31, and hour 24 with a later minute, second or fraction.
  for (const text of [
    "2026-01-32T00:00:00Z",
    "2026-12-25T24:30:00Z",
    "2026-12-25T24:00:01Z",
    "2026-12-25T24:00:00.5Z",
    "2026-13-01T00:00:00Z",
    "2026-12-00T00:00:00Z",
    "2026-12-26T00:60:00Z",
    "2026-12-26T00:00:60Z",
    "2026-12-26T00:00:00+24:00",
    "2026-12-26T00:00:00+01:60",
  ])
    expect([text, Number.isNaN(Date.parse(text)), canonicalInstant(text)]).toEqual([
      text,
      true,
      null,
    ]);
  expect(timeKey("2026-02-30T00:00:00Z")).not.toBe(timeKey("2026-03-02T00:00:00Z"));
  // The control: the last day of each kind of month, a leap day and the widest offsets name times.
  for (const text of [
    "2028-02-29T00:00:00Z",
    "2026-04-30T23:59:59Z",
    "2026-12-31T23:59:59.999999999Z",
    "2026-12-26T00:00:00+14:00",
    "2026-12-26T00:00:00-12:00",
  ])
    expect([text, canonicalInstant(text) === null]).toEqual([text, false]);
});

test("a merged-pulls day written as an instant's key is a text, and the same day written another way is that day", async () => {
  const dayWritten = (day: string) => (answer: Json) => {
    const merged = (answer as { merged_pulls: { days: Record<string, Json>[] } }).merged_pulls;
    return withMember(answer, "merged_pulls", {
      days: merged.days.map((row) => ({ ...row, day })) as Json,
    });
  };
  // The driver's key of the page's day, 2026-12-26T00:00:00Z.
  const key = await report({ item: dayWritten("1798243200000.000000000") });
  expect(key.ok).toBe(false);
  expect(key.report).toContain(
    "merged_pulls.days[2026-12-26T00:00:00Z]: the page shows it and the answer's days do not"
  );
  // The control: one instant written with an offset is the same day.
  const offset = await report({ item: dayWritten("2026-12-26T01:00:00+01:00") });
  expect(offset.report).toContain("Result: PASSED");
  expect(offset.ok).toBe(true);
});

test("an answer that lists one merged-pulls day twice fails, however the second is written", async () => {
  const twice = (written: string | null) => (answer: Json) => {
    const merged = (answer as { merged_pulls: { days: Record<string, Json>[] } }).merged_pulls;
    const [first, ...rest] = merged.days;
    if (first === undefined) throw new Error("The fake answer has no merge day.");
    const copy = written === null ? first : { ...first, day: written };
    return withMember(answer, "merged_pulls", { days: [first, copy, ...rest] as Json });
  };
  // The fixture's day is 2026-12-26T00:00:00Z; +01:00 writes the same instant another way.
  for (const written of [null, "2026-12-26T01:00:00+01:00"]) {
    const { ok, report: text } = await report({ item: twice(written) });
    expect([written, ok]).toEqual([written, false]);
    expect(text).toContain(
      `merged_pulls.days[${written ?? "2026-12-26T00:00:00Z"}]: the answer lists the day twice`
    );
  }
  // The control: a second day the page does not show fails for that, not as a day listed twice.
  const other = await report({ item: twice("2026-12-25T00:00:00Z") });
  expect(other.ok).toBe(false);
  expect(other.report).not.toContain("lists the day twice");
});

test("a copy of each merged-pulls day written as the driver's key of that day joins no day of the page", async () => {
  const withCopies = (day: string) => (answer: Json) => {
    const merged = (answer as { merged_pulls: { days: Record<string, Json>[] } }).merged_pulls;
    return withMember(answer, "merged_pulls", {
      days: [...merged.days, ...merged.days.map((row) => ({ ...row, day }))] as Json,
    });
  };
  // The driver's key of the page's day, 2026-12-26T00:00:00Z: the copy is a text, a day the page
  // does not show, and not the page's day listed twice.
  const key = await report({ item: withCopies("1798243200000.000000000") });
  expect(key.ok).toBe(false);
  expect(key.report).toContain("merged_pulls.days[1798243200000.000000000]");
  expect(key.report).not.toContain("lists the day twice");
  // A copy written with an offset is the same day, so the answer lists that day twice (the test
  // above).
});

test("a session publication time the answer writes another way is the page's publication", async () => {
  const publishedAt = (written: string) => (answer: Json) => {
    const sources = (answer as { sources: { sessions: Record<string, Json> } }).sources;
    return withMember(answer, "sources", {
      sessions: { ...sources.sessions, published_at: written },
    });
  };
  // The fixture publishes at 2026-12-27T00:02:00Z.
  for (const written of ["2026-12-27T01:02:00+01:00", "2026-12-27T00:02:00.000000000Z"]) {
    const same = await report({ item: publishedAt(written) });
    expect([written, same.ok]).toEqual([written, true]);
  }
  // The control: a minute later is another data set.
  const later = await report({ item: publishedAt("2026-12-27T00:03:00Z") });
  expect(later.ok).toBe(false);
  expect(later.report).toContain("two data sets");
});

test("an unknown record on both sides is equal, and a null record publication needs the answer's source reason", async () => {
  const why = "no run of the experiment has the ID";
  const page = (answer: Experiment): Experiment => {
    const [run] = answer.record.runs;
    if (run === undefined) throw new Error("The fake page has no record run.");
    return {
      ...answer,
      record: {
        ...answer.record,
        reason: why,
        runs: [{ ...run, readings: [], reason: why, version: null }],
      },
      sources: {
        ...answer.sources,
        record: { ...answer.sources.record, version: null, reason: null },
      },
    };
  };
  const unknownItem = (sourceReason: string | null) => (answer: Json) => {
    const unknown = withMember(answer, "record", {
      readings: [],
      reason: why,
      readings_unknown: null,
    });
    if (typeof unknown !== "object" || unknown === null || Array.isArray(unknown)) return unknown;
    return {
      ...unknown,
      sources: withMember(unknown.sources as Json, "record", {
        version: null,
        published_at: null,
        reason: sourceReason,
      }),
    };
  };
  const equal = await report({ page, item: unknownItem(why) });
  expect(equal.report).toContain("Result: PASSED");
  expect(equal.ok).toBe(true);
  expect(equal.report).toContain("equal        record.readings_unknown");
  expect(equal.report).toContain("equal        sources.record.reason");
  // The control: the same answer with no source reason fails at that member.
  const silent = await report({ page, item: unknownItem(null) });
  expect(silent.ok).toBe(false);
  expect(silent.report).toContain("DIFFERENT    sources.record.reason");
});
