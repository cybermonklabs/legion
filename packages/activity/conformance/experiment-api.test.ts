import { expect, test } from "bun:test";
import type { Model } from "../server/model";
import type { Experiment } from "../server/surfaces/experiment/contract";
import {
  experimentModel,
  fixtureProject,
  mergesRead,
  proofMerged,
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
import { sameValue } from "./values";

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
    "delivered.proofs",
    "delivered.pulls[a1a1a1].kind",
    "per_proof.work_ms",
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
    ["/delivered/proofs", "delivered.proofs"],
    ["/cost/usd", "cost.usd"],
    ["/delivered/pulls/0/kind", "delivered.pulls[a1a1a1].kind"],
    ["/delivered/pulls/0/merged_at", "delivered.pulls[a1a1a1].merged_at"],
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
  // T2's case: $0.12345674 over two proofs. Each side rounds its own amount to six places.
  expect(sameValue("usd", 0.06172837, 0.061728)).toBe(true);
  expect(sameValue("usd", 0.061728, 0.061729)).toBe(false);
  expect(sameValue("usd", 12.5, 12.5000004)).toBe(true);
  expect(sameValue("number", 0.06172837, 0.061728)).toBe(false);
});

test("a dollar amount under the sixth place passes the run, and one at it fails", async () => {
  const near = await report({
    item: (answer) => withMember(answer, "per_proof", { usd: 12.5000004 }),
  });
  expect(near.ok).toBe(true);
  const apart = await report({
    item: (answer) => withMember(answer, "per_proof", { usd: 12.500001 }),
  });
  expect(apart.ok).toBe(false);
  expect(apart.report).toContain("per_proof.usd");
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
    item: (answer) => withMember(answer, "delivered", { merges: null, reason: part }),
  });
  expect(inside.report).toContain(
    `UNKNOWN      delivered.merges: the API holds no number here (${part})`
  );
  const silent = await report({
    item: (answer) => withMember(answer, "delivered", { merges: null, reason: null }),
  });
  expect(silent.ok).toBe(false);
  expect(silent.report).toContain(
    "DIFFERENT    delivered.merges: the API answers null and sends no reason beside it"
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

test("a null per_proof.proofs reads as unknown under work_ms_reason and usd_reason, and fails without them", async () => {
  const unread = "the merges were not read";
  const perProof = (reason: string | null) => (answer: Json) =>
    withMember(answer, "per_proof", {
      work_ms: null,
      work_ms_reason: reason,
      usd: null,
      usd_reason: reason,
      proofs: null,
    });
  const spoken = await report({ item: perProof(unread) });
  expect(spoken.report).toContain(
    `UNKNOWN      per_proof.proofs: the API holds no number here (${unread})`
  );
  const silent = await report({ item: perProof(null) });
  expect(silent.ok).toBe(false);
  expect(silent.report).toContain(
    "DIFFERENT    per_proof.proofs: the API answers null and sends no reason beside it"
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
      projectless: read.experiment.delivered.reason?.includes("names no project") ?? false,
    };
  };
  const window = { from: "2026-12-26T00:00:00.000Z", to: "2026-12-27T00:00:00.000Z" };
  expect(await sessions("forest-exp-a")).toEqual({ sessions: 4, window, projectless: false });
  expect(await sessions(labelled)).toEqual({ sessions: 1, window, projectless: false });
});

test("the reader oracle reads a label's merges under the label's own project, and a bare ID's under the configured project", async () => {
  using model = experimentModel();
  mergesRead(model);
  proofMerged(model, 1, Date.parse("2026-12-26T01:00:00Z"));
  labelMember(model, "FIXTURE/experiment:forest-exp-a");
  const delivered = async (experiment: string, configured: string) => {
    const oracle = readerOracle(
      model,
      { experiment, from: "2026-12-26T00:00:00Z", to: "2026-12-27T00:00:00Z" },
      configured
    );
    const read = await oracle.read();
    if (!("experiment" in read)) throw new Error(read.fault);
    const { proofs, pulls, reason } = read.experiment.delivered;
    return { name: oracle.name, proofs, pulls: pulls.map(({ number }) => number), reason };
  };
  expect(await delivered("FIXTURE/experiment:forest-exp-a", "GROVE")).toEqual({
    name: "readExperiment in process, experiment FIXTURE/experiment:forest-exp-a, project FIXTURE",
    proofs: 1,
    pulls: [1],
    reason: null,
  });
  expect(await delivered("forest-exp-a", "GROVE")).toEqual({
    name: "readExperiment in process, experiment forest-exp-a, project GROVE",
    proofs: null,
    pulls: [],
    reason: "the merge facts were never read",
  });
  expect(await delivered("forest-exp-a", "FIXTURE")).toEqual({
    name: "readExperiment in process, experiment forest-exp-a, project FIXTURE",
    proofs: 1,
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
