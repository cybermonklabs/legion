import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { z } from "zod";
import { experimentItemSchema, proofRateMeasures } from "../../../shared/experiment-api";
import { nanosPerMs } from "../../../shared/experiment-window";
import { workTimeClassification } from "../../../shared/timeline";
import { type Design, quartersOf, design as shippedDesign } from "../../compare/method";
import { type ReadItem, readComparison } from "../../compare/read";
import { createHandler, HttpError } from "../../http";
import type { Model } from "../../model";
import { sessionSpans } from "../../model/session-spans";
import { withSelection } from "../../selection";
import { spanReadDetail } from "../../sources/spans";
import type { StoreReader } from "../../sources/store";
import { readyReplicaProjection } from "../../sources/store.fixture";
import type { SurfaceDependencies } from "../../surface-modules";
import { exactWindow } from "../../v2-query";
import { toolDaySource } from "./contract";
import { routes } from "./index";
import {
  costHour,
  day,
  experimentModel,
  hour,
  measured,
  prepared,
  provedExperimentModel,
  read as readExperimentItem,
  recordStored,
  sessionOf,
  toolHour,
  uncounted,
  unmeasured,
  workHour,
} from "./read.fixture";
import { readExperimentRecord } from "./record";
import { withSettings } from "./settings.fixture";
import { experimentSurface } from "./storage";
import { comparisonReader } from "./v2";
import { type Known, perCount, publishedHours, sentUsd } from "./v2-item";
import {
  itemRecord,
  proveItemTools,
  readCollectionFromExperimentReader,
  readItemFromExperimentReader,
  readPeriodItems,
} from "./v2-reader";
import {
  saveToolCut,
  verifiedComparisonReader,
  verifiedRoutes,
  verifyingStore,
} from "./v2-tools.fixture";

const unlisted = "this test reads no CI grade listing";

const caller = { "Tailscale-User-Login": "operator@example.com" };
const window = { from: "2026-12-26T00:00:00Z", to: "2026-12-27T00:00:00Z" };
const collectionPath = "/api/v2/projects/ACME/activity/experiments";
const itemPath = "/api/v2/projects/ACME/activity/experiments/experiment%3Aexp-a";
const comparisonPath = "/api/v2/activity/experiment-comparison";

/**
 * The project, with each of the model's launched experiments also an issue label of it, on the
 * same sessions, each by one tie of `ACME-1` over the launch's row. A label's members are the rows
 * of `<KEY>/experiment:<id>`, which the launcher's own rows are not, so a label route finds nothing
 * without them.
 */
function withProject(model: Model) {
  model.db.run(
    "INSERT INTO issues (issue_key, project, title, status) VALUES ('ACME-1', 'ACME', 'An issue', 'todo')"
  );
  model.db.run(
    `INSERT INTO experiment_memberships
       (experiment_id, host, session_id, title, role, started_at, ended_at, evidence)
     SELECT 'ACME/experiment:' || experiment_id, host, session_id, title, role, started_at,
       ended_at, '["issue_label"]'
     FROM experiment_memberships WHERE instr(experiment_id, '/') = 0`
  );
  model.db.run(
    `INSERT INTO experiment_label_ties
     SELECT experiment_id, 'ACME-1', host, session_id, role, started_at, ended_at
     FROM experiment_memberships WHERE evidence = '["issue_label"]'`
  );
  model.db.run("UPDATE generation SET experiment_label_ties_generation_id = id");
  return model;
}

type Tie = { issue?: string; role?: string; from: number; to: number | null };

/**
 * The label row of `host` and `session` as the writer keeps it: each tie of a labelled issue, and
 * the row's role and bounds spanning them.
 */
function labelTies(
  model: Model,
  [host, session]: readonly [string, string],
  ties: readonly Tie[],
  label = "ACME/experiment:forest-exp-a"
) {
  const key = [label, host, session];
  model.db.run(
    "DELETE FROM experiment_label_ties WHERE experiment_id = ? AND host = ? AND session_id = ?",
    key
  );
  for (const { issue = "ACME-1", role = "prover", from, to } of ties)
    model.db.run("INSERT INTO experiment_label_ties VALUES (?, ?, ?, ?, ?, ?, ?)", [
      label,
      issue,
      host,
      session,
      role,
      from,
      to,
    ]);
  model.db.run(
    `INSERT INTO experiment_memberships
     SELECT experiment_id, host, session_id, NULL, min(role), min(started_at),
       iif(count(ended_at) < count(*), NULL, max(ended_at)), '["issue_label"]'
     FROM experiment_label_ties WHERE experiment_id = ? AND host = ? AND session_id = ?
     GROUP BY experiment_id, host, session_id
     ON CONFLICT DO UPDATE SET role = excluded.role, started_at = excluded.started_at,
       ended_at = excluded.ended_at`,
    key
  );
}

async function get(
  model: Model,
  path: string,
  query: Record<string, string | string[]> = {},
  store: StoreReader = verifyingStore
) {
  const url = new URL(path, "http://activity.test");
  for (const [key, values] of Object.entries(query))
    for (const value of [values].flat()) url.searchParams.append(key, value);
  const response = await createHandler(verifiedRoutes(model, store))(
    new Request(url, { headers: caller })
  );
  return { status: response.status, body: await response.json() };
}

const decoded = (from: string, to: string) =>
  exactWindow().decode("", new URLSearchParams({ from, to }));
const known = (value: number): Known => ({ value, reason: null });
const unknown = (reason: string): Known => ({ value: null, reason });

test("a dollar amount is sent at 6 decimal places, rounded half away from zero as its decimal reads", () => {
  expect(sentUsd(0.12345674)).toBe(0.123457);
  expect(sentUsd(0.1234565)).toBe(0.123457);
  expect(sentUsd(0.1234564999)).toBe(0.123456);
  // 1.0000025 is stored as 1.00000249999…, which rounds down in binary.
  expect(sentUsd(1.0000025)).toBe(1.000003);
  expect(sentUsd(0.0000005)).toBe(0.000001);
  expect(sentUsd(0)).toBe(0);
  expect(sentUsd(28297.19)).toBe(28297.19);
});

test("hours counts the published rows that intersect the exact window, decided before rounding", () => {
  const hour = 3_600_000;
  const nineteen = Date.parse("2026-12-26T19:00:00Z");
  const rows = [nineteen - hour, nineteen, nineteen + hour, nineteen + 5 * hour];
  // The window ends one nanosecond into 00:00; rounded to a millisecond first, it would end at it.
  const edge = decoded("2026-12-26T19:09:00Z", "2026-12-27T00:00:00.000000001Z");
  expect(publishedHours(rows, edge)).toBe(3);
  expect(publishedHours(rows, decoded("2026-12-26T19:09:00Z", "2026-12-27T00:00:00Z"))).toBe(2);
  expect(publishedHours([nineteen, nineteen], edge)).toBe(1);
  expect(publishedHours([], edge)).toBe(0);
  expect(publishedHours(null, edge)).toBeNull();
});

test("per_proof divides the sent work and the sent cost by what a grader count added", () => {
  expect(perCount(known(1_001), known(0.123457), known(2))).toEqual({
    work_ms: 500,
    work_ms_reason: null,
    usd: 0.061729,
    usd_reason: null,
    added: 2,
  });
  expect(perCount(known(9), known(0.000001), known(3))).toMatchObject({ work_ms: 3, usd: 0 });
  // 0.000249 / 2 is 0.0001245, which a binary quotient rounds down to 0.000124.
  expect(perCount(known(1), known(0.000249), known(2))).toMatchObject({ usd: 0.000125 });
});

test("per_proof is null with the count's reason before a total's, and with the total's alone", () => {
  const noneAdded = "the grader counts none added in the window";
  const fell = "the grader counts fewer at the window's end than at its start";
  expect(perCount(unknown("work not read"), known(1), known(0))).toEqual({
    work_ms: null,
    work_ms_reason: noneAdded,
    usd: null,
    usd_reason: noneAdded,
    added: 0,
  });
  expect(perCount(known(10), known(1), known(-3))).toEqual({
    work_ms: null,
    work_ms_reason: fell,
    usd: null,
    usd_reason: fell,
    added: -3,
  });
  expect(perCount(known(10), known(1), unknown("no graded reading"))).toEqual({
    work_ms: null,
    work_ms_reason: "no graded reading",
    usd: null,
    usd_reason: "no graded reading",
    added: null,
  });
  expect(perCount(unknown("work not read"), unknown("calls not read"), known(4))).toEqual({
    work_ms: null,
    work_ms_reason: "work not read",
    usd: null,
    usd_reason: "calls not read",
    added: 4,
  });
});

test("per_proof keeps a known count's own reason beside its numbers, and after why it divides nothing", () => {
  const missed =
    "the record was last read at 2026-12-26T12:00:00.000Z, so a grade after that read is not counted";
  expect(perCount(known(10), known(1), { value: 5, reason: missed })).toEqual({
    work_ms: 2,
    work_ms_reason: missed,
    usd: 0.2,
    usd_reason: missed,
    added: 5,
  });
  expect(perCount(known(10), known(1), { value: 0, reason: missed })).toMatchObject({
    work_ms: null,
    work_ms_reason: `the grader counts none added in the window; ${missed}`,
  });
  expect(perCount(unknown("work not read"), known(1), { value: 5, reason: missed })).toMatchObject({
    work_ms: null,
    work_ms_reason: `work not read; ${missed}`,
    usd_reason: missed,
  });
  // A total's reason that ends a sentence loses its period before the count's, and only that one.
  const notRead = "Tool time and model cost are not read yet for this window.";
  expect(perCount(known(10), unknown(notRead), { value: 5, reason: missed })).toMatchObject({
    usd: null,
    usd_reason: `Tool time and model cost are not read yet for this window; ${missed}`,
  });
  // The control: with no count reason, the total's reason keeps its period.
  expect(perCount(known(10), unknown(notRead), known(5))).toMatchObject({
    usd: null,
    usd_reason: notRead,
  });
});

test("the item's per_proof says what its count may miss, such as grades after the record's last read", async () => {
  for (const [observedAt, inWindow, past] of [
    [day.from + 12 * hour, 9, true],
    [day.from + 12 * hour, 4, true],
    // Control: read after the window's end, the count and its per_proof numbers do not say the
    // record's read misses grades; no grade listing is read here, so they say only that.
    [day.to + hour, 9, false],
  ] as const) {
    using model = provedMeasuredDay();
    recordStored(model, {
      experiment: "forest-exp-a",
      recordExperiment: "forest-exp-a",
      observedAt,
      readings: [
        { at: day.from - 2 * hour, step: 1, values: { "checked.points": 4 } },
        { at: day.from + 2 * hour, step: 2, values: { "checked.points": inWindow } },
      ],
    });
    const served = await get(model, idItem, window);
    expect(served.status).toBe(200);
    expect(experimentItemSchema.safeParse(served.body).success).toBe(true);
    const { reason, added } = served.body.proofs.points;
    const per = served.body.per_proof.points;
    expect([reason?.includes("the record was last read") ?? false, added]).toEqual([
      past,
      inWindow - 4,
    ]);
    expect(reason).toContain("the CI grades do not name the window's pushes");
    if (added > 0) {
      expect(per.work_ms).toEqual(expect.any(Number));
      expect(per.work_ms_reason).toBe(reason);
    } else expect(per.work_ms_reason).toBe(`the grader counts none added in the window; ${reason}`);
  }
});

test("the collection refuses the session query key, and answers the same request without it", async () => {
  using model = experimentModel();
  withProject(model);
  const refused = await get(model, collectionPath, { ...window, session: "abc" });
  expect(refused.status).toBe(400);
  expect(refused.body).toMatchObject({
    code: "QUERY_KEY_UNKNOWN",
    key: "session",
    declared: ["from", "limit", "offset", "to"],
  });
  const served = await get(model, collectionPath, window);
  expect(served.status).toBe(200);
});

test("each item route refuses the session query key with the keys it reads", async () => {
  using model = experimentModel();
  withProject(model);
  for (const path of [itemPath, "/api/v2/activity/experiments/exp-a"]) {
    const refused = await get(model, path, { ...window, session: "abc" });
    expect([path, refused.status, refused.body.code, refused.body.declared]).toEqual([
      path,
      400,
      "QUERY_KEY_UNKNOWN",
      ["from", "include", "to"],
    ]);
  }
});

test("a session count the reader cannot give is null with its reason at status 200, never 0", async () => {
  using model = provedExperimentModel();
  withProject(model);
  model.db.run(
    "INSERT INTO coverage VALUES ('sessions being added', NULL, NULL, 'partial', 'New sessions wait for the next refresh.', NULL)"
  );
  const served = await get(model, collectionPath, window);
  expect(served.status).toBe(200);
  expect(served.body.items).toEqual([
    {
      label: "experiment:forest-exp-a",
      experiment: "forest-exp-a",
      sessions: null,
      sessions_unknown: "New sessions wait for the next refresh.",
    },
    {
      label: "experiment:exp-b",
      experiment: "exp-b",
      sessions: null,
      sessions_unknown: "New sessions wait for the next refresh.",
    },
  ]);
});

test("the collection lists each experiment of the window under its label, as the schema publishes it", async () => {
  using model = provedExperimentModel();
  withProject(model);
  const served = await get(model, collectionPath, { ...window, limit: "1", offset: "1" });
  expect(served).toEqual({
    status: 200,
    body: {
      items: [
        {
          label: "experiment:exp-b",
          experiment: "exp-b",
          sessions: 1,
          sessions_unknown: null,
        },
      ],
      total: 2,
      total_unknown: null,
      limit: 1,
      offset: 1,
      window: { from: "2026-12-26T00:00:00.000Z", to: "2026-12-27T00:00:00.000Z" },
    },
  });
  const document = await get(model, "/api/v2/openapi");
  const schema = z.fromJSONSchema(
    document.body.paths["/api/v2/projects/{key}/activity/experiments"].get.responses["200"].content[
      "application/json"
    ].schema
  );
  expect(schema.safeParse(served.body).success).toBe(true);
  expect(schema.safeParse({ ...served.body, total: "2" }).success).toBe(false);
});

test("the collection pages past its items at each offset of Dispatch's signed 64-bit range, and sends the offset back exactly", async () => {
  using model = provedExperimentModel();
  withProject(model);
  for (const offset of ["9007199254740992", "9223372036854775807"]) {
    const url = new URL(collectionPath, "http://activity.test");
    url.search = new URLSearchParams({ ...window, offset }).toString();
    const response = await createHandler(verifiedRoutes(model))(
      new Request(url, { headers: caller })
    );
    const text = await response.text();
    expect([offset, response.status, JSON.parse(text).items, JSON.parse(text).total]).toEqual([
      offset,
      200,
      [],
      2,
    ]);
    expect(text).toContain(`"limit":50,"offset":${offset},`);
  }
});

test("total is null with the reader's own unverified-candidate sentence, never 0", async () => {
  using model = experimentModel();
  withProject(model);
  model.db.run(
    "INSERT INTO experiment_cut_notes VALUES ('host-a', 'exp-a-9', 'unknown_membership')"
  );
  model.db.run("UPDATE generation SET experiment_cut_notes_generation_id = id");
  const served = await get(model, collectionPath, window);
  const detail =
    "On host-a, the older committed rows could not establish experiment membership at the cut for 1 session: exp-a-9.";
  expect([served.status, served.body.total, served.body.total_unknown]).toEqual([
    200,
    null,
    { reason: "unverified_candidate", detail },
  ]);
  // The reader's sentence reaches the collection whole, for the total and for each count it
  // leaves unknown: a parity driver compares the two servers' texts.
  expect(
    served.body.items.map((item: { sessions_unknown: string }) => item.sessions_unknown)
  ).toEqual(served.body.items.map(() => detail));
  expect(served.body.items.length).toBeGreaterThan(0);
});

test("a data set without a membership read lists nothing at status 200, with total null and membership_refused", async () => {
  using model = experimentModel();
  withProject(model);
  model.db.run("DELETE FROM coverage WHERE source = 'experiment membership'");
  const served = await get(model, collectionPath, window);
  expect(served).toEqual({
    status: 200,
    body: {
      items: [],
      total: null,
      total_unknown: {
        reason: "membership_refused",
        detail:
          "This data set holds no read of experiment membership, so its experiments are not known.",
      },
      limit: 50,
      offset: 0,
      window: { from: "2026-12-26T00:00:00.000Z", to: "2026-12-27T00:00:00.000Z" },
    },
  });
});

test("the v2 document lists each experiment route", async () => {
  using model = experimentModel();
  const document = await get(model, "/api/v2/openapi");
  expect(Object.keys(document.body.paths).filter((path) => path.includes("experiment"))).toEqual([
    "/api/v2/projects/{key}/activity/experiments",
    "/api/v2/projects/{key}/activity/experiments/{label}",
    "/api/v2/activity/experiments/{id}",
    "/api/v2/activity/experiment-comparison",
  ]);
});

test.each([
  [
    "a key that is not a project key",
    "/api/v2/projects/acme/activity/experiments",
    400,
    "INVALID_PROJECT",
  ],
  [
    "a project that does not exist",
    "/api/v2/projects/NOPE/activity/experiments",
    404,
    "PROJECT_NOT_FOUND",
  ],
])("the collection refuses %s", async (_, path, status, code) => {
  using model = experimentModel();
  withProject(model);
  const refused = await get(model, path, window);
  expect([refused.status, refused.body.code]).toEqual([status, code]);
});

const outside = { from: "2026-12-28T00:00:00Z", to: "2026-12-29T00:00:00Z" };

/** The words the selection refuses `window` with, as the legacy routes answer them at 416. */
function readerRefusal(model: Model, window: { from: string; to: string }) {
  try {
    withSelection(model, { scope: { kind: "project", project: "ACME" }, window }, () => undefined);
  } catch (error) {
    if (error instanceof HttpError) return { code: error.code, message: error.message };
  }
  return null;
}

test("the collection answers a window wholly outside the read model at 200, with total null and window_not_covered in the reader's words", async () => {
  using model = experimentModel();
  withProject(model);
  // The control: the selection refuses this window, so the route must choose the reason itself.
  const refusal = readerRefusal(model, outside);
  expect(refusal?.code).toBe("window_unavailable");
  expect(refusal?.message).toContain("2026-12-26T00:00:00.000Z to 2026-12-27T00:00:00.000Z");
  const served = await get(model, collectionPath, outside);
  expect(served).toEqual({
    status: 200,
    body: {
      items: [],
      total: null,
      total_unknown: { reason: "window_not_covered", detail: refusal?.message },
      limit: 50,
      offset: 0,
      window: { from: "2026-12-28T00:00:00.000Z", to: "2026-12-29T00:00:00.000Z" },
    },
  });
  const document = await get(model, "/api/v2/openapi");
  const schema = z.fromJSONSchema(
    document.body.paths["/api/v2/projects/{key}/activity/experiments"].get.responses["200"].content[
      "application/json"
    ].schema
  );
  expect(schema.safeParse(served.body).success).toBe(true);
});

test("an item answers a window wholly outside the read model at 200, each number of the read model null with the reader's words and the record's counts as stored; an unknown ID stays NOT_FOUND", async () => {
  using model = experimentModel();
  withProject(model);
  // The record is not of the read model, so a window outside it still reads the record. Each member
  // keeps a record of its own, so each item shows its own member's.
  const at = "2026-12-28T06:00:00.000Z";
  const members = [
    { path: liveItem, experiment: "ACME/experiment:forest-exp-a", step: 9, points: 5 },
    {
      path: "/api/v2/activity/experiments/forest-exp-a",
      experiment: "forest-exp-a",
      step: 8,
      points: 4,
    },
  ];
  for (const { experiment, step, points } of members)
    recordStored(model, {
      experiment,
      recordExperiment: "forest-exp-a",
      readings: [{ at: Date.parse(at), step, values: { "checked.points": points } }],
      observedAt: Date.parse("2026-12-29T01:00:00Z"),
    });
  const coverage = readerRefusal(model, outside)?.message;
  expect(coverage).toEqual(expect.any(String));
  const schema = await itemSchema(model);
  for (const { path, step, points } of members) {
    const served = await get(model, path, { ...outside, include: "sessions" });
    expect([path, served.status]).toEqual([path, 200]);
    expect(schema.safeParse(served.body).success).toBe(true);
    expect(served.body).toMatchObject({
      window: { from: "2026-12-28T00:00:00.000Z", to: "2026-12-29T00:00:00.000Z" },
      total: { sessions: null, sessions_unknown: coverage, hours: null, hours_unknown: coverage },
      sessions: [],
      cost: { usd: null, usd_unknown: coverage, model_calls: null, calls_unknown: coverage },
      merged_pulls: { merges: null, reason: coverage },
      // The grader's counts come from the record, which the read model's coverage does not limit.
      proofs: {
        points: {
          end: points,
          added: null,
          reason: expect.stringContaining("fewer than two readings"),
        },
        functions: { end: null, added: null, reason: expect.any(String) },
      },
      record: {
        readings: [{ at, step, values: { "checked.points": points } }],
        reason: null,
        readings_unknown: null,
      },
      sources: { record: { version: at, reason: null } },
    });
  }
  const missing = await get(model, "/api/v2/activity/experiments/exp-z", outside);
  expect([missing.status, missing.body.code]).toEqual([404, "NOT_FOUND"]);
});

test("a window that overlaps the read model in part answers the admitted window, in the collection and the item", async () => {
  using model = provedExperimentModel();
  withProject(model);
  const overlap = { from: "2026-12-25T12:00:00Z", to: "2026-12-26T12:00:00.5Z" };
  const admitted = { from: "2026-12-26T00:00:00.000Z", to: "2026-12-26T12:00:00.500Z" };
  const list = await get(model, collectionPath, overlap);
  expect([list.status, list.body.window]).toEqual([200, admitted]);
  const item = await get(model, liveItem, overlap);
  expect([item.status, item.body.window]).toEqual([200, admitted]);
  // Four sessions open through the model's day: 00:00 to 12:00 and half a second, 13 hours each.
  expect(item.body.total.hours).toBe(52);
  expect(item.body.total.open_ms).toBe(4 * (12 * 3_600_000 + 500));
});

test.each([
  ["while its first data set builds", null, "MODEL_BUILDING"],
  ["after a refresh failed", "The Activity writer stopped.", "MODEL_UNAVAILABLE"],
])(
  "each experiment route answers a model with no generation %s with its own code, before any project check",
  async (_, failure, code) => {
    using model = experimentModel();
    withProject(model);
    model.db.run("UPDATE generation SET id = NULL, refresh_error = ?", [failure]);
    const reads: [string, Record<string, string>][] = [
      [collectionPath, window],
      // An empty issues table of a building model says nothing about whether NOPE exists.
      ["/api/v2/projects/NOPE/activity/experiments", window],
      [liveItem, window],
      ["/api/v2/activity/experiments/forest-exp-a", window],
      [comparisonPath, comparison],
    ];
    for (const [path, query] of reads) {
      const refused = await get(model, path, query);
      expect([path, refused.status, refused.body.code]).toEqual([path, 503, code]);
    }
  }
);

test.each([
  ["experiment:exp-a", null],
  ["experiment:exp--a", null],
  ["experiment:", 400],
  ["experiment:exp_a", 400],
  ["experiment:Exp-a", 400],
  ["experiment:9lives", 400],
  ["experiment:a", 400],
  [`experiment:a${"b".repeat(30)}`, 400],
  ["exp-a", 400],
])("the label route reads the label %p by the launcher's rule", async (label, status) => {
  using model = experimentModel();
  withProject(model);
  const answered = await get(
    model,
    `/api/v2/projects/ACME/activity/experiments/${encodeURIComponent(label)}`,
    window
  );
  if (status === null) expect(answered.body.code).not.toBe("INVALID_QUERY");
  else expect([answered.status, answered.body.code]).toEqual([status, "INVALID_QUERY"]);
});

test.each([["exp_a"], ["Exp-a"], ["9lives"], ["a"], [`a${"b".repeat(30)}`], ["experiment:exp-a"]])(
  "the top-level item refuses the ID %p, saying that it breaks the launcher's rule",
  async (id) => {
    using model = experimentModel();
    const refused = await get(
      model,
      `/api/v2/activity/experiments/${encodeURIComponent(id)}`,
      window
    );
    expect([refused.status, refused.body.code, refused.body.detail]).toEqual([
      400,
      "INVALID_QUERY",
      `"${id}" is not an experiment ID: it breaks the launcher's rule ^[a-z][a-z0-9-]{1,29}$`,
    ]);
    // The same request with an ID the rule accepts is not refused.
    const accepted = await get(model, "/api/v2/activity/experiments/forest-exp-a", window);
    expect(accepted.status).toBe(200);
  }
);

test("the label refusals and the item route's summary state the launcher's rule in public words", async () => {
  using model = experimentModel();
  const rule =
    "a label is experiment:<id>, and the ID matches the launcher's rule ^[a-z][a-z0-9-]{1,29}$";
  const label = await get(
    model,
    `/api/v2/projects/ACME/activity/experiments/${encodeURIComponent("experiment:Bad")}`,
    window
  );
  expect([label.status, label.body.code, label.body.detail]).toEqual([
    400,
    "INVALID_QUERY",
    `"experiment:Bad": ${rule}`,
  ]);
  const compared = await get(model, "/api/v2/activity/experiment-comparison", {
    ...window,
    compare_from: window.from,
    compare_to: window.to,
    experiment: "Bad_ID",
  });
  expect([compared.status, compared.body.code, compared.body.detail]).toEqual([
    400,
    "INVALID_QUERY",
    `experiment is <KEY>/experiment:<id> for a project's label, or an experiment ID; ${rule}`,
  ]);
  // The project's label form refuses a bad ID with the same words.
  const labelled = await get(model, "/api/v2/activity/experiment-comparison", {
    ...window,
    compare_from: window.from,
    compare_to: window.to,
    experiment: "ACME/experiment:Bad",
  });
  expect([labelled.status, labelled.body.code, labelled.body.detail]).toEqual([
    400,
    "INVALID_QUERY",
    `experiment is <KEY>/experiment:<id> for a project's label, or an experiment ID; ${rule}`,
  ]);
  const document = await get(model, "/api/v2/openapi");
  expect(document.body.paths["/api/v2/activity/experiments/{id}"].get.summary).toBe(
    "Read one experiment by its ID over the window [from, to), with the same answer as a project's label."
  );
});

test("include takes sessions and no other value", async () => {
  using model = experimentModel();
  withProject(model);
  const refused = await get(model, itemPath, { ...window, include: "roles" });
  expect([refused.status, refused.body.code]).toEqual([400, "INVALID_QUERY"]);
  const accepted = await get(model, itemPath, { ...window, include: "sessions" });
  expect(accepted.body.code).not.toBe("INVALID_QUERY");
});

test("an experiment with no membership in the data set is NOT_FOUND; one with no session in the window answers 200 with a proved count of 0", async () => {
  using model = provedExperimentModel();
  withProject(model);
  const missing = await get(model, itemPath, window);
  expect([missing.status, missing.body.code]).toEqual([404, "NOT_FOUND"]);
  model.db.run(
    `INSERT INTO experiment_memberships
     VALUES ('ACME/experiment:exp-a', 'box-9', 'earlier', NULL, 'prover', ?, ?, '["issue_label"]')`,
    [day.from - 2 * hour, day.from - hour]
  );
  const quiet = await get(model, itemPath, window);
  expect(quiet.status).toBe(200);
  expect([
    quiet.body.total.sessions,
    quiet.body.total.sessions_unknown,
    quiet.body.total.hours,
    quiet.body.total.hours_unknown,
    quiet.body.total.unmeasured,
  ]).toEqual([0, null, 0, null, 0]);
});

const comparison = {
  experiment: "ACME/experiment:forest-exp-a",
  from: "2026-12-26T00:00:00Z",
  to: "2026-12-26T08:00:00Z",
  compare_from: "2026-12-26T08:00:00Z",
  compare_to: "2026-12-26T16:00:00Z",
};

test.each([
  ["selections of different lengths", { compare_to: "2026-12-26T16:00:01Z" }],
  ["an experiment value of the wrong form", { experiment: "ACME/exp-a" }],
  ["a compared experiment of the wrong form", { compare_experiment: "acme/experiment:exp-a" }],
  ["a change_at that is not RFC 3339", { change_at: "2026-12-26 08:00" }],
  [
    "a change_at with another compared experiment",
    { change_at: "2026-12-26T08:00:00Z", compare_experiment: "ACME/experiment:exp-b" },
  ],
  ["a baseline window the item route refuses", { to: "2026-12-26T00:00:00Z" }],
])("the comparison refuses %s with INVALID_QUERY", async (_, change) => {
  using model = experimentModel();
  withProject(model);
  const refused = await get(model, comparisonPath, { ...comparison, ...change });
  expect([refused.status, refused.body.code]).toEqual([400, "INVALID_QUERY"]);
});

test.each([
  ["2026-12-26 08:00", "Use an RFC 3339 timestamp with seconds and an offset."],
  ["2026-12-26T08:00:00+00:00", { answered: "2026-12-26T08:00:00Z" }],
  ["2026-12-26T08:00:00.002Z", { answered: "2026-12-26T08:00:00.002Z" }],
  ["2026-02-30T08:00:00Z", "The date 2026-02-30 has an invalid day 30."],
  ["2026-12-26T23:59:60Z", "leap seconds are not supported"],
  ["2026-12-26T08:00:00.0000000001Z", "fractional seconds must be exact to a nanosecond"],
  [
    "2026-12-26T08:00:00.000000001Z",
    "change_at must name a whole millisecond: a comparison cuts each selection into 4 exact periods",
  ],
])(
  "change_at reads %p with the one shared parser, in whole milliseconds",
  async (change_at, detail) => {
    using model = experimentModel();
    withProject(model);
    const answered = await get(model, comparisonPath, { ...comparison, change_at });
    if (typeof detail !== "string")
      expect([answered.status, answered.body.change_at]).toEqual([200, detail.answered]);
    else
      expect([
        answered.status,
        answered.body.code,
        answered.body.detail,
        answered.body.key,
      ]).toEqual([400, "INVALID_QUERY", detail, "change_at"]);
  }
);

test("the comparison answers both selections and their periods, and refuses a key it does not read", async () => {
  using model = experimentModel();
  withProject(model);
  const valid = await get(model, comparisonPath, {
    ...comparison,
    experiment: "ACME/experiment:forest-exp-a",
    change_at: "2026-12-26T08:00:00Z",
  });
  expect([valid.status, valid.body.form, valid.body.change_at]).toEqual([
    200,
    "before_after",
    "2026-12-26T08:00:00Z",
  ]);
  expect(valid.body.selections.map((s: { periods: unknown[] }) => s.periods.length)).toEqual([
    4, 4,
  ]);
  expect(valid.body.method.periods).toBe(4);
  expect(valid.body.measures.length).toBeGreaterThan(0);
  const refused = await get(model, comparisonPath, { ...comparison, session: "abc" });
  expect([refused.status, refused.body.code]).toEqual([400, "QUERY_KEY_UNKNOWN"]);
  const missing = await get(model, comparisonPath, {
    ...comparison,
    experiment: "NOPE/experiment:exp-a",
  });
  expect([missing.status, missing.body.code]).toEqual([404, "PROJECT_NOT_FOUND"]);
});

const liveItem = "/api/v2/projects/ACME/activity/experiments/experiment%3Aforest-exp-a";

test("the comparison labels a window that the item route read only in part with the bounds the item route read", async () => {
  using model = experimentModel();
  withProject(model);
  // The read model holds 26 December; the baseline starts an hour before it, and the compared
  // selection runs 4 hours past its end.
  const query = {
    ...comparison,
    from: "2026-12-25T23:00:00Z",
    to: "2026-12-26T07:00:00Z",
    compare_from: "2026-12-26T20:00:00Z",
    compare_to: "2026-12-27T04:00:00Z",
  };
  const answered = await get(model, comparisonPath, query);
  expect(answered.status).toBe(200);
  const bounds = ({ from, to }: { from: string; to: string }) => [from, to];
  const [baseline, compared] = answered.body.selections;
  expect([baseline, ...baseline.periods].map(bounds)).toEqual([
    ["2026-12-26T00:00:00Z", "2026-12-26T07:00:00Z"],
    ["2026-12-26T00:00:00Z", "2026-12-26T01:00:00Z"],
    ["2026-12-26T01:00:00Z", "2026-12-26T03:00:00Z"],
    ["2026-12-26T03:00:00Z", "2026-12-26T05:00:00Z"],
    ["2026-12-26T05:00:00Z", "2026-12-26T07:00:00Z"],
  ]);
  expect([compared, ...compared.periods].map(bounds)).toEqual([
    ["2026-12-26T20:00:00Z", "2026-12-27T00:00:00Z"],
    ["2026-12-26T20:00:00Z", "2026-12-26T22:00:00Z"],
    ["2026-12-26T22:00:00Z", "2026-12-27T00:00:00Z"],
    // A period wholly outside the read model reads none of it, so it keeps the requested bounds.
    ["2026-12-27T00:00:00Z", "2026-12-27T02:00:00Z"],
    ["2026-12-27T02:00:00Z", "2026-12-27T04:00:00Z"],
  ]);
  for (const [selection, from, to] of [
    [baseline, query.from, query.to],
    [compared, query.compare_from, query.compare_to],
  ]) {
    const item = await get(model, liveItem, { from, to });
    expect([
      item.status,
      Date.parse(item.body.window.from),
      Date.parse(item.body.window.to),
    ]).toEqual([200, Date.parse(selection.from), Date.parse(selection.to)]);
  }
});

async function itemSchema(model: Model) {
  const document = await get(model, "/api/v2/openapi");
  return z.fromJSONSchema(
    document.body.paths["/api/v2/projects/{key}/activity/experiments/{label}"].get.responses["200"]
      .content["application/json"].schema
  );
}

test("the label item answers from the experiment reader, valid against the v2 document's schema", async () => {
  using model = provedExperimentModel();
  withProject(model);
  const served = await get(model, liveItem, window);
  expect(served.status).toBe(200);
  const schema = await itemSchema(model);
  expect(schema.safeParse(served.body).success).toBe(true);
  expect(schema.safeParse({ ...served.body, experiment: 7 }).success).toBe(false);
  expect(served.body).toMatchObject({
    experiment: "forest-exp-a",
    label: "experiment:forest-exp-a",
    window: { from: "2026-12-26T00:00:00.000Z", to: "2026-12-27T00:00:00.000Z" },
    // No record is stored for the label, so its record is unknown with the reason, never 0.
    record: { readings: [], readings_unknown: null, run_id: null, reason: expect.any(String) },
  });
  // Four sessions, each open through the whole day: 24 published hours each.
  expect([served.body.total.sessions, served.body.total.hours]).toEqual([4, 96]);
  expect(served.body.total.open_ms).toBe(4 * 86_400_000);
  // No call was read, so each call count is null with its reason, never 0.
  expect(served.body.cost).toMatchObject({ model_calls: null, unpriced: null, uncosted: null });
  expect(served.body.cost.calls_unknown).toEqual(expect.any(String));
  // The total's work is unknown, as two sessions' work reads failed; the reader's reason stays.
  expect(served.body.total.parts.work).toBeNull();
  expect(served.body.grades).toEqual({ measures: [], reason: expect.any(String) });
});

// A v2 read selects one experiment, so its record is the one run that experiment keeps. Fails if
// the item drops the record, sends readings past the record's last read as complete, sends an
// empty run name, or gives the record's source a version other than its newest reading.
test("the label item sends the label's record: its run and readings, what they may miss past the last read, and no empty name", async () => {
  using model = provedExperimentModel();
  withProject(model);
  const lastRead = day.from + 20 * hour;
  recordStored(model, {
    experiment: "ACME/experiment:forest-exp-a",
    recordExperiment: "forest-exp-a",
    runName: "",
    observedAt: lastRead,
    readings: [
      { at: day.from + 6 * hour, step: 3, values: { "checked.points": 0, "total.points": 12 } },
      { at: day.from + 9 * hour, step: 5, values: { "checked.points": 4 } },
    ],
  });
  const served = await get(model, liveItem, window);
  expect(served.status).toBe(200);
  expect(experimentItemSchema.safeParse(served.body).success).toBe(true);
  const pastRead = `its record was last read at ${new Date(lastRead).toISOString()}`;
  expect(served.body.record).toEqual({
    metrics: expect.any(Array),
    run_id: "5e0b7c3d9a1f42d8b6c0e7a9d3f15b84",
    run_name: null,
    repository: "fixture-orchard/pear-lab",
    readings: [
      {
        at: "2026-12-26T06:00:00.000Z",
        step: 3,
        values: { "checked.points": 0, "total.points": 12 },
      },
      { at: "2026-12-26T09:00:00.000Z", step: 5, values: { "checked.points": 4 } },
    ],
    reason: null,
    readings_unknown: expect.stringContaining(pastRead),
  });
  expect(served.body.sources.record).toMatchObject({
    observed_at: new Date(lastRead).toISOString(),
    version: "2026-12-26T09:00:00.000Z",
    published_at: "2026-12-26T09:00:00.000Z",
  });
  // Read after the window's end, the same readings are the record for the whole window.
  recordStored(model, {
    experiment: "ACME/experiment:forest-exp-a",
    recordExperiment: "forest-exp-a",
    runName: "A run",
    readings: [],
  });
  const complete = await get(model, liveItem, window);
  expect(complete.body.record).toMatchObject({
    run_name: "A run",
    reason: null,
    readings_unknown: null,
  });
  expect(complete.body.record.readings).toHaveLength(2);
});

// The package README says a server without the MLflow settings shows the record as unknown and
// names the missing setting. Fails if the item drops the stored read's reason. A failed read
// with no good read before it keeps no record, so `observedAt` is null.
test("a failed read of the record with no good read before it sends it unknown with that read's own reason, which names what is missing", async () => {
  using model = provedExperimentModel();
  withProject(model);
  const missing = "MLflow is not configured: set ACTIVITY_MLFLOW_URL";
  recordStored(model, {
    experiment: "ACME/experiment:forest-exp-a",
    recordExperiment: "forest-exp-a",
    runId: null,
    runName: null,
    repository: null,
    observedAt: null,
    failedAt: day.to + hour,
    reason: missing,
    failure: "read",
  });
  const served = await get(model, liveItem, window);
  expect(experimentItemSchema.safeParse(served.body).success).toBe(true);
  expect(served.body.record).toMatchObject({
    run_id: null,
    readings: [],
    reason: expect.stringContaining(missing),
    readings_unknown: null,
  });
  expect(served.body.sources.record).toMatchObject({
    version: null,
    published_at: null,
    reason: expect.stringContaining(missing),
  });
});

test("a session of known work sends model_work and failed_request_in_model as null with the design's reason", async () => {
  using model = experimentModel();
  withProject(model);
  workHour(model, measured, day.from);
  const served = await get(model, liveItem, { ...window, include: "sessions" });
  expect(served.status).toBe(200);
  const row = served.body.sessions.find(
    ({ session_id }: { session_id: string }) => session_id === "measured"
  );
  expect(row.parts.work).toBe(3_600_000);
  const reason = "session hours give no model time net of failed requests";
  expect(row.parts_unknown).toContainEqual({ part: "model_work", reason });
  expect(row.parts_unknown).toContainEqual({ part: "failed_request_in_model", reason });
  expect(row.parts_unknown).not.toContainEqual(expect.objectContaining({ part: "work" }));
});

test("the label item takes include=sessions for the session rows, and nothing else changes", async () => {
  using model = experimentModel();
  withProject(model);
  const withRows = await get(model, liveItem, { ...window, include: "sessions" });
  const without = await get(model, liveItem, window);
  expect([withRows.status, without.status]).toEqual([200, 200]);
  expect(without.body).not.toHaveProperty("sessions");
  expect(
    withRows.body.sessions.map(({ session_id, hours }: { session_id: string; hours: number }) => [
      session_id,
      hours,
    ])
  ).toEqual([
    ["measured", 24],
    ["no-coverage", 24],
    ["uncounted", 24],
    ["unmeasured", 24],
  ]);
  const { sessions: _, ...rest } = withRows.body;
  expect(rest).toEqual(without.body);
});

test("the label item refuses the session query key, and answers the same request without it", async () => {
  using model = experimentModel();
  withProject(model);
  const refused = await get(model, liveItem, { ...window, session: "abc" });
  expect([refused.status, refused.body.code]).toEqual([400, "QUERY_KEY_UNKNOWN"]);
  expect((await get(model, liveItem, window)).status).toBe(200);
});

test("the label item counts the hour rows that the exact window intersects, to the nanosecond", async () => {
  using model = provedExperimentModel();
  withProject(model);
  const served = await get(model, liveItem, {
    from: "2026-12-26T19:09:00Z",
    to: "2026-12-26T23:00:00.000000001Z",
    include: "sessions",
  });
  expect(served.status).toBe(200);
  // 19:00 to 23:00: five hours, the last one by one nanosecond.
  expect(served.body.sessions.map(({ hours }: { hours: number }) => hours)).toEqual([5, 5, 5, 5]);
  expect(served.body.total.hours).toBe(20);
  // 19:09 to 23:00 and one nanosecond, sent to the nanosecond.
  expect(served.body.sessions[0].open_ms).toBe(13_860_000.000001);
  expect(served.body.total.open_ms).toBe(55_440_000.000004);
});

test("the label item counts model calls and tool starts from the saved calls of the window", async () => {
  using model = provedExperimentModel();
  withProject(model);
  const { db } = model;
  db.run("DELETE FROM experiment_memberships WHERE session_id <> 'measured'");
  prepared(model, experimentSurface, "g", day.to);
  db.run("INSERT INTO experiment_call_snapshot VALUES ('g', ?)", [day.to]);
  db.run("INSERT INTO experiment_cost_points VALUES (?, ?, ?, '[[999,3],[1000,7],[1001,11]]')", [
    ...measured,
    day.from,
  ]);
  costHour(model, measured, day.from, 21);
  toolHour(model, measured, day.from);
  const whole = await get(model, liveItem, {
    from: "2026-12-26T00:00:00Z",
    to: "2026-12-26T01:00:00Z",
    include: "sessions",
  });
  expect(whole.status).toBe(200);
  expect(whole.body.cost).toMatchObject({ usd: 21, model_calls: 3, calls_unknown: null });
  expect(whole.body.sessions[0]).toMatchObject({ model_calls: 3, usd: 21 });
  expect(whole.body.sessions[0].tools).toEqual([
    { class: "bash", ms: 1000, work_ms: null, starts: 1 },
  ]);
  expect(whole.body.sessions[0].tools_work_unknown).toBe(
    "session hours give no tool work by class"
  );
  // An edge part hour counts only the calls inside the exact window.
  const edge = await get(model, liveItem, {
    from: "2026-12-26T00:00:00.999750001Z",
    to: "2026-12-26T00:00:01.000250001Z",
  });
  expect(edge.status).toBe(200);
  expect(edge.body.cost).toMatchObject({ usd: 7, model_calls: 1 });
});

test("a session's cost and work reasons are the reader's own words", async () => {
  using model = experimentModel();
  withProject(model);
  const { db } = model;
  prepared(model, experimentSurface, "g", day.to);
  db.run("INSERT INTO experiment_call_snapshot VALUES ('g', ?)", [day.to]);
  costHour(model, measured, day.from, 21, 2);
  // The reader words a session's reasons only for the sessions of its role tops: those with work.
  workHour(model, measured, day.from);
  const served = await get(model, liveItem, { ...window, include: "sessions" });
  expect(served.status).toBe(200);
  const experiment = readExperimentItem(model);
  const own = sessionOf(experiment, "measured");
  const row = served.body.sessions.find(
    ({ session_id }: { session_id: string }) => session_id === "measured"
  );
  expect(own?.usdReason).toBe("this session has unpriced calls (2 model calls with no price)");
  expect(row.usd_unknown).toBe(own?.usdReason);
  const unlisted = served.body.sessions.find(
    ({ session_id }: { session_id: string }) => session_id === "uncounted"
  );
  // A session the reader's tops leave out keeps the reader's wording of the same cause.
  expect(unlisted.parts_unknown).toContainEqual({
    part: "work",
    reason: "the work recovery read failed for this session",
  });
});

test("a session beyond the reader's tops has the same words for the same cause as a session the tops list", async () => {
  using model = experimentModel();
  withProject(model);
  prepared(model, experimentSurface, "g", day.to);
  model.db.run("INSERT INTO experiment_call_snapshot VALUES ('g', ?)", [day.to]);
  // The reader's role tops list `measured` and `uncounted`, whose work it reads; `unmeasured` has
  // no work, so the reader words none of its reasons. It shares the recovery gap with
  // `uncounted`, and 2 unpriced calls with `measured`.
  workHour(model, measured, day.from);
  workHour(model, uncounted, day.from);
  costHour(model, measured, day.from, 21, 2);
  costHour(model, unmeasured, day.from, 7, 2);
  const served = await get(model, liveItem, { ...window, include: "sessions" });
  expect(served.status).toBe(200);
  const rowOf = (id: string) =>
    served.body.sessions.find(({ session_id }: { session_id: string }) => session_id === id);
  const workReason = (id: string) =>
    rowOf(id).parts_unknown.find(({ part }: { part: string }) => part === "work")?.reason;
  const experiment = readExperimentItem(model);
  expect(sessionOf(experiment, "unmeasured")).toBeUndefined();
  const unlisted = [rowOf("unmeasured").usd_unknown, workReason("unmeasured")];
  // Both are reasons, so the comparisons below cannot pass on two absent values.
  expect(unlisted).toEqual([expect.any(String), expect.any(String)]);
  expect(unlisted).toEqual([
    sessionOf(experiment, "measured")?.usdReason,
    sessionOf(experiment, "uncounted")?.workMsReason,
  ]);
  expect([rowOf("measured").usd_unknown, workReason("uncounted")]).toEqual(unlisted);
});

test("a session the cut could not establish sends no hour count, in the model's own words, and names the parts its hours feed", async () => {
  using model = provedExperimentModel();
  withProject(model);
  workHour(model, measured, day.from);
  model.db.run("INSERT INTO session_cut_notes VALUES (?, ?, 'g', 'unknown', 'rowless', NULL)", [
    ...measured,
  ]);
  const served = await get(model, liveItem, { ...window, include: "sessions" });
  const detail =
    "On box-1, a batch the cut committed names 1 session, but the store holds no session row of it, so its span at the cut is unknown: measured.";
  const row = served.body.sessions.find(
    (session: { session_id: string }) => session.session_id === "measured"
  );
  expect([served.status, row.hours, row.hours_unknown]).toEqual([200, null, detail]);
  // The schema binds a reason to its number exactly, so a part that holds a number is named in
  // parts_may_include and a part that is null keeps the reason it already has.
  const known = Object.entries(row.parts).filter(([, ms]) => ms !== null);
  expect(known.length).toBeGreaterThan(0);
  expect(row.parts_may_include).toEqual(known.map(([part]) => ({ part, reason: detail })));
  // A membership count does not depend on the cut.
  expect([served.body.total.sessions, served.body.total.sessions_unknown]).toEqual([4, null]);
  expect([served.body.total.hours, served.body.total.hours_unknown]).toEqual([null, detail]);
});

test("a cut note leaves the session's calls unknown in the model's words, and its role and the total name the parts it may hold", async () => {
  using model = provedMeasuredDay();
  withProject(model);
  // The control: the session's calls were read, and a published zero is 0.
  const control = await get(model, liveItem, { ...window, include: "sessions" });
  const {
    sessions: [row],
    roles: [role],
    total,
    cost,
  } = control.body;
  expect([control.status, row.model_calls, role.model_calls, cost.model_calls]).toEqual([
    200, 0, 0, 0,
  ]);
  expect([row, role, total].map(({ parts_may_include }) => parts_may_include)).toEqual([
    [],
    [],
    [],
  ]);
  model.db.run("INSERT INTO session_cut_notes VALUES (?, ?, 'g', 'unknown', 'rowless', NULL)", [
    ...measured,
  ]);
  const served = await get(model, liveItem, { ...window, include: "sessions" });
  expect(served.status).toBe(200);
  const detail =
    "On box-1, a batch the cut committed names 1 session, but the store holds no session row of it, so its span at the cut is unknown: measured.";
  const cut = served.body;
  const known = [
    "work",
    "waiting",
    "stalled",
    "interrupted",
    "outside_classifier",
    "residual_gap",
    "unknown",
  ].map((part) => ({ part, reason: detail }));
  expect(
    [cut.sessions[0], cut.roles[0], cut.total].map((level) => level.parts_may_include)
  ).toEqual([known, known, known]);
  expect(
    [cut.sessions[0], cut.roles[0]].map((level) => [
      level.model_calls,
      level.unpriced,
      level.calls_unknown,
    ])
  ).toEqual([
    [null, null, detail],
    [null, null, detail],
  ]);
  const { model_calls, unpriced, uncosted, calls_unknown } = cut.cost;
  expect([model_calls, unpriced, uncosted, calls_unknown]).toEqual([null, null, null, detail]);
});

/** The status of the label's item, and its `measured` row's hour count and that count's reason. */
async function measuredHours(model: Model) {
  const served = await get(model, liveItem, { ...window, include: "sessions" });
  const row = served.body.sessions.find(
    ({ session_id }: { session_id: string }) => session_id === "measured"
  );
  return [served.status, row?.hours, row?.hours_unknown];
}

test.each([
  [
    "held",
    "loading",
    day.from + 2 * hour,
    "1 session on box-1 was loading; the page shows its data of 26 Dec, 02:00 UTC.",
  ],
  [
    "approximate",
    "approximate",
    null,
    "On box-1, the store could not prove the session row at the cut for 1 session. When both endpoints are recorded, the page shows the newest times clipped to the cut as approximate: measured.",
  ],
] as const)(
  "a %p cut note leaves the session's hours unknown, in the model's words",
  async (state, reason, dataAt, detail) => {
    using model = experimentModel();
    withProject(model);
    workHour(model, measured, day.from);
    model.db.run("INSERT INTO session_cut_notes VALUES (?, ?, 'g', ?, ?, ?)", [
      ...measured,
      state,
      reason,
      dataAt,
    ]);
    expect(await measuredHours(model)).toEqual([200, null, detail]);
  }
);

test("a cut note of another generation leaves the session's hours as published", async () => {
  using model = experimentModel();
  withProject(model);
  workHour(model, measured, day.from);
  model.db.run("INSERT INTO session_cut_notes VALUES (?, ?, 'older', 'unknown', 'rowless', NULL)", [
    ...measured,
  ]);
  expect(await measuredHours(model)).toEqual([200, 24, null]);
  // The control: the same note of the read's own generation leaves the hours unknown.
  model.db.run("UPDATE session_cut_notes SET generation_id = 'g'");
  expect(await measuredHours(model)).toEqual([
    200,
    null,
    "On box-1, a batch the cut committed names 1 session, but the store holds no session row of it, so its span at the cut is unknown: measured.",
  ]);
});

test("several cut notes in one role and in the total each keep the model's sentence verbatim", async () => {
  using model = experimentModel();
  withProject(model);
  // Every session's work is known, so each role and the total have known parts for a note to
  // name.
  model.db.run("DELETE FROM uncounted_work");
  model.db.run(
    "INSERT INTO session_work_coverage VALUES ('box-1', 'no-coverage', ?1), ('box-2', 'unmeasured', ?1)",
    [day.to]
  );
  for (const session of [measured, ["box-1", "no-coverage"] as const, uncounted, unmeasured])
    workHour(model, session, day.from);
  const notes = {
    measured:
      "On box-1, a batch the cut committed names 1 session, but the store holds no session row of it, so its span at the cut is unknown: measured.",
    "no-coverage": "1 session on box-1 was loading; the page shows its data of 26 Dec, 02:00 UTC.",
    uncounted:
      "On box-2, the store could not prove the session row at the cut for 1 session. When both endpoints are recorded, the page shows the newest times clipped to the cut as approximate: uncounted.",
  };
  model.db.run(
    `INSERT INTO session_cut_notes VALUES
       ('box-1', 'measured', 'g', 'unknown', 'rowless', NULL),
       ('box-1', 'no-coverage', 'g', 'held', 'loading', ?),
       ('box-2', 'uncounted', 'g', 'approximate', 'approximate', NULL)`,
    [day.from + 2 * hour]
  );
  const served = await get(model, liveItem, { ...window, include: "sessions" });
  expect(served.status).toBe(200);
  type Level = { hours_unknown: string | null; parts_may_include: { reason: string }[] };
  const { sessions, roles, total } = served.body;
  const levels: [string, Level][] = [
    ...sessions.map((row: Level & { session_id: string }) => [row.session_id, row]),
    ...roles.map((role: Level & { role: string }) => [role.role, role]),
    ["total", total],
  ];
  // The sessions whose note a reason holds whole, each note in the model's own words.
  const held = (reason: string | null) =>
    Object.entries(notes)
      .filter(([, note]) => reason?.includes(note))
      .map(([session]) => session);
  // Only the notes name parts here, so a level with a note has exactly one reason to read.
  expect(
    levels.map(([name, level]) => [
      name,
      held(level.hours_unknown),
      [...new Set(level.parts_may_include.map(({ reason }) => reason))].map(held),
    ])
  ).toEqual([
    ["measured", ["measured"], [["measured"]]],
    ["no-coverage", ["no-coverage"], [["no-coverage"]]],
    ["uncounted", ["uncounted"], [["uncounted"]]],
    ["unmeasured", [], []],
    ["prover", ["measured", "no-coverage"], [["measured", "no-coverage"]]],
    ["reviewer", ["uncounted"], [["uncounted"]]],
    ["total", Object.keys(notes), [Object.keys(notes)]],
  ]);
  // Each note is a whole sentence, so a level with two notes gives them apart after a space, not
  // after "; ", which would follow a full stop.
  const prover = roles.find((role: { role: string }) => role.role === "prover");
  const both = `${notes.measured} ${notes["no-coverage"]}`;
  expect([
    prover.hours_unknown,
    ...new Set(prover.parts_may_include.map(({ reason }: { reason: string }) => reason)),
  ]).toEqual([both, both]);
  expect(total.hours_unknown).toBe(`${notes.measured} ${notes["no-coverage"]} ${notes.uncounted}`);
});

test("work, states and tool time keep each nanosecond a window bound cuts, in the session, its role and the total", async () => {
  using model = provedExperimentModel();
  withProject(model);
  const { db } = model;
  db.run("DELETE FROM experiment_memberships WHERE session_id <> 'measured'");
  prepared(model, experimentSurface, "g", day.to);
  db.run("INSERT INTO experiment_call_snapshot VALUES ('g', ?)", [day.to]);
  // One model interval open through the first hour: slope 1 and no change.
  db.run("INSERT INTO work_hours VALUES (?, ?, ?, 'model', ?, ?, 1, NULL)", [
    ...measured,
    day.from,
    workTimeClassification.classifierVersion,
    hour,
  ]);
  // Each slice has its hour row, as the refresh saves them: the store's check of the saved tool
  // time treats a slice without one as unverified.
  db.run(
    `INSERT INTO experiment_tool_hours (host, session_id, hour, class, ms, calls)
     VALUES (?, ?, ?, 'first', 1000, 1), (?, ?, ?, 'last', 1, 1)`,
    [...measured, day.from, ...measured, day.from + hour]
  );
  db.run(
    "INSERT INTO experiment_tool_slices VALUES (?, ?, ?, 'first', '[[0,1000,1]]'), (?, ?, ?, 'last', '[[0,1,1]]')",
    [...measured, day.from, ...measured, day.from + hour]
  );
  const served = await get(model, liveItem, {
    from: "2026-12-26T00:00:00.000000001Z",
    to: "2026-12-26T01:00:00.000000001Z",
    include: "sessions",
  });
  expect(served.status).toBe(200);
  const tools = [
    { class: "first", ms: 999.999999, work_ms: null, starts: 0 },
    { class: "last", ms: 0.000001, work_ms: null, starts: 1 },
  ];
  const [role] = served.body.roles;
  for (const [level, row] of [
    ["session", served.body.sessions[0]],
    ["role", role],
    ["total", served.body.total],
  ] as const) {
    expect([level, row.parts.work, row.tools]).toEqual([level, 3_599_999.999999, tools]);
    if (level !== "total")
      expect([level, row.states]).toEqual([level, { model: 3_599_999.999999 }]);
  }
  expect(served.body.sessions[0].open_ms).toBe(3_600_000);
});

test("a tool time past 2^33 ms goes out as the exact decimal of its nanoseconds, which no double prints", async () => {
  using model = provedExperimentModel();
  withProject(model);
  const { db } = model;
  db.run("DELETE FROM experiment_memberships WHERE session_id <> 'measured'");
  prepared(model, experimentSurface, "g", day.to);
  db.run("INSERT INTO experiment_call_snapshot VALUES ('g', ?)", [day.to]);
  // 2387 calls open through the first hour, each cut by 1 ns at the window's start: 2387 hours
  // less 2387 ns. The double nearest that decimal prints as 8593199999.997614.
  const calls = 2_387;
  db.run(
    `INSERT INTO experiment_tool_hours (host, session_id, hour, class, ms, calls)
     VALUES (?, ?, ?, 'wide', ?, ?)`,
    [...measured, day.from, calls * hour, calls]
  );
  db.run("INSERT INTO experiment_tool_slices VALUES (?, ?, ?, 'wide', ?)", [
    ...measured,
    day.from,
    JSON.stringify(Array.from({ length: calls }, () => [0, hour, 1])),
  ]);
  const url = new URL(liveItem, "http://activity.test");
  url.search = new URLSearchParams({
    from: "2026-12-26T00:00:00.000000001Z",
    to: "2026-12-26T01:00:00Z",
    include: "sessions",
  }).toString();
  const response = await createHandler(verifiedRoutes(model))(
    new Request(url, { headers: caller })
  );
  const text = await response.text();
  expect(response.status).toBe(200);
  const exact = '{"class":"wide","ms":8593199999.997613,"work_ms":null,"starts":0}';
  // The session, the role, the role's top row and the total each list the class.
  expect(text.split(exact).length - 1).toBe(4);
});

/**
 * A read model whose sessions and hour rows cross every quarter boundary of `crossingWindow`: each
 * quarter cuts an hour row of each session, so a period that read the whole window's rows
 * unclipped, or clipped them by a millisecond, differs from the period read on its own. The third
 * session belongs to the experiment inside the third quarter alone, so a period that takes the
 * whole window's sessions counts a session the period does not hold.
 */
function crossingModel() {
  const model = experimentModel();
  const spans = sessionSpans(model.db, "g");
  const third = { from: day.from + 13 * hour, to: day.from + 14 * hour };
  for (const [host, session, role, belongs] of [
    ["host-a", "exp-a-1", "prover", day],
    ["host-b", "exp-a-2", "reviewer", day],
    ["host-c", "exp-a-3", "prover", third],
  ] as const) {
    model.db.run("INSERT INTO experiment_memberships VALUES ('exp-a', ?, ?, NULL, ?, ?, ?, ?)", [
      host,
      session,
      role,
      belongs.from,
      belongs === day ? null : belongs.to,
      '["experiment_path"]',
    ]);
    model.db.run(`INSERT INTO ${spans} VALUES (?, ?, ?, ?)`, [
      host,
      session,
      belongs.from,
      belongs.to,
    ]);
    model.db.run("INSERT INTO experiment_read_hosts VALUES (?)", [host]);
    model.db.run("INSERT INTO coverage VALUES ('transcripts', ?, ?, 'complete', NULL, ?)", [
      host,
      day.to,
      day.to,
    ]);
    model.db.run("INSERT INTO session_work_coverage VALUES (?, ?, ?)", [host, session, day.to]);
    // Every hour holds a different work time, so each quarter's sum is its own.
    for (let index = 0; belongs.from + index * hour < belongs.to; index += 1) {
      const start = belongs.from + index * hour;
      workHour(model, [host, session], start, hour - 1 - 1_000 * index);
      toolHour(model, [host, session], start);
      costHour(model, [host, session], start, 0.25);
    }
  }
  return model;
}

const crossingWindow = {
  fromNs: BigInt(day.from) * nanosPerMs + 250_000n,
  toNs: BigInt(day.to) * nanosPerMs - 250_000n,
};

const windowOf = (fromNs: bigint, toNs: bigint) => ({
  fromNs,
  toNs,
  from: Number(fromNs / nanosPerMs),
  to: Number(toNs / nanosPerMs),
});

test("a period read in one pass with its window holds the numbers of that period read alone", async () => {
  using model = crossingModel();
  const length = crossingWindow.toNs - crossingWindow.fromNs;
  // The quarters of `quartersOf`, as nanoseconds: 6 hours less an eighth of a millisecond each,
  // so every bound but the window's own falls inside a millisecond.
  const quarters = [0n, 1n, 2n, 3n].map((k) =>
    windowOf(
      crossingWindow.fromNs + (k * length) / 4n,
      crossingWindow.fromNs + ((k + 1n) * length) / 4n
    )
  );
  expect(quarters.map(({ fromNs }) => fromNs % nanosPerMs)).toEqual([
    250_000n,
    125_000n,
    0n,
    875_000n,
  ]);
  const selection = {
    project: null,
    experiment: "exp-a",
    label: null,
    window: windowOf(crossingWindow.fromNs, crossingWindow.toNs),
  };
  saveToolCut(model.db);
  const tools = await proveItemTools(model, verifyingStore, selection, AbortSignal.timeout(5_000));
  const onePass = readPeriodItems(model, selection, quarters, tools);
  expect(onePass.window).toEqual(
    readItemFromExperimentReader(model, selection, tools, { issues: true })
  );
  for (const [k, quarter] of quarters.entries())
    expect([k, onePass.periods[k]]).toEqual([
      k,
      readItemFromExperimentReader(model, { ...selection, window: quarter }, tools),
    ]);
  // The periods must differ from each other and from the whole window, or equality proves nothing.
  const work = [onePass.window, ...onePass.periods].map((facts) =>
    "reason" in facts.read ? facts.read.reason : facts.read.total.parts.work
  );
  expect(new Set(work).size).toBe(5);
});

// A cut note says that a session's work figure is not trustworthy without producing a work gap,
// so a reader that does not select the notes reports such a session's hours and parts as known.
const noCutNotes = "no cut-note table in this model";
const cutNotesUnread = "the model has cut notes and the v2 reader does not read them";
const cutNotesRead = "the model has cut notes and the v2 reader reads them";

function cutNoteVerdict(db: Model["db"], seam: string) {
  const table = db
    .query("SELECT 1 FROM sqlite_schema WHERE type = 'table' AND name = 'session_cut_notes'")
    .get();
  if (table === null) return noCutNotes;
  return /\bFROM\s+session_cut_notes\b/.test(seam) ? cutNotesRead : cutNotesUnread;
}

test("the v2 reader reads the cut notes whenever the read model holds them", () => {
  const seam = readFileSync(new URL("./v2-reader.ts", import.meta.url), "utf8");
  // The failing branch, run on purpose: a model that holds the table, which the migrations build.
  using scratch = experimentModel();
  expect(cutNoteVerdict(scratch.db, "SELECT host FROM session_spans")).toBe(cutNotesUnread);
  expect(cutNoteVerdict(scratch.db, "SELECT host FROM session_cut_notes")).toBe(cutNotesRead);
  scratch.db.run("DROP TABLE session_cut_notes");
  expect(cutNoteVerdict(scratch.db, seam)).toBe(noCutNotes);
  // The read model that the production migrations build.
  using model = experimentModel();
  expect(cutNoteVerdict(model.db, seam)).toBe(cutNotesRead);
});

/**
 * Two adjacent four-hour selections of one label. The experiment's record holds a standing
 * reading of 0 the hour before, then one reading in each hour, in which the grader counts 5 more
 * point theorems and 10 more proved functions: 20 and 40 in each selection. Four hours is the
 * period length the shipped calibration was fitted for. Each hour holds the same work unless
 * `varying` says otherwise, which gives the four periods the same share and a spread of 0. Its
 * membership is proved, so its measures have values.
 */
function provedComparisonModel(
  options: { callsThrough?: number; varying?: boolean; zeroCostAt?: number } = {}
) {
  const model = provedExperimentModel();
  withProject(model);
  const { db } = model;
  db.run("DELETE FROM experiment_memberships WHERE session_id <> 'measured'");
  prepared(model, experimentSurface, "g", day.to);
  db.run("INSERT INTO experiment_call_snapshot VALUES ('g', ?)", [options.callsThrough ?? day.to]);
  for (let index = 0; index < 8; index += 1) {
    const start = day.from + index * hour;
    workHour(model, measured, start, options.varying === true ? hour - index * 60_000 : hour);
    toolHour(model, measured, start);
    costHour(model, measured, start, index === options.zeroCostAt ? 0 : 0.5);
  }
  recordStored(model, {
    experiment: comparedLabel,
    recordExperiment: "forest-exp-a",
    readings: [-1, 0, 1, 2, 3, 4, 5, 6, 7].map((index) => ({
      at: day.from + index * hour + 1,
      step: index + 2,
      values: {
        "checked.points": 5 * (index + 1),
        "functions.proved": 10 * (index + 1),
        "functions.linked": 0,
        "functions.not_proved": 0,
        "functions.unmeasured": 0,
        "functions.judged": 1,
      },
    })),
  });
  return model;
}

const comparedLabel = "ACME/experiment:forest-exp-a";
const changeAt = "2026-12-26T04:00:00Z";
const adjacent = {
  experiment: comparedLabel,
  from: "2026-12-26T00:00:00Z",
  to: changeAt,
  compare_from: changeAt,
  compare_to: "2026-12-26T08:00:00Z",
};
const noGraderMinimum = "There is no measured minimum for grader counts.";

const compareOver = (model: Model, query: Record<string, string> = {}) =>
  get(model, comparisonPath, { ...adjacent, ...query });
const measureOf = (body: { measures: { measure: string }[] }, name: string) =>
  body.measures.find((entry) => entry.measure === name) as Record<string, unknown>;

test.each([
  ["before and after", { change_at: changeAt }],
  ["two-selection", {}],
])(
  "in the %s form, each proof rate divides the grader's count from the record and is not verifiable, for want of a measured minimum",
  async (_, query) => {
    using model = provedComparisonModel();
    const served = await compareOver(model, query);
    expect(served.status).toBe(200);
    // 20 point theorems and 40 proved functions in each selection, over $2 of model cost.
    for (const [rate, perDollar] of [
      ["points_per_dollar", 10],
      ["functions_per_dollar", 20],
    ] as const) {
      const measure = measureOf(served.body, rate);
      expect([rate, measure.baseline, measure.compared]).toEqual([rate, perDollar, perDollar]);
    }
    for (const rate of proofRateMeasures) {
      const measure = measureOf(served.body, rate);
      expect([rate, measure.verdict, measure.reason]).toEqual([
        rate,
        "not_verifiable",
        noGraderMinimum,
      ]);
    }
    // The missing minimum is a rule of the proof rates alone.
    expect(measureOf(served.body, "part_share:work").reason).not.toBe(noGraderMinimum);
  }
);

test("four equal periods give a spread of 0, and a difference of 0 is still not verifiable", async () => {
  using model = provedComparisonModel();
  const served = await compareOver(model, { change_at: changeAt });
  const work = measureOf(served.body, "part_share:work");
  expect([served.status, work.difference, work.spread]).toEqual([200, 0, 0]);
  // A difference of 0 is not evidence that nothing changed, and a spread of 0 gives the
  // difference nothing to stand against: that decides before the calibration does.
  expect([work.verdict, work.spread_reason, work.reason]).toEqual([
    "not_verifiable",
    null,
    "The spread is 0.",
  ]);
});

test("a zero-cost period makes the spread unknown while both whole proof rates are known", async () => {
  using model = provedComparisonModel({ zeroCostAt: 1 });
  const served = await compareOver(model, { change_at: changeAt });
  const costRate = measureOf(served.body, "points_per_dollar");
  expect(served.status).toBe(200);
  expect([costRate.baseline, costRate.compared, costRate.spread]).toEqual([20 / 1.5, 10, null]);
  const reason =
    "The spread is unknown: the period from 2026-12-26T01:00:00Z to 2026-12-26T02:00:00Z has no value (The model cost in the window is 0, and the measure divides by it.).";
  expect([costRate.verdict, costRate.spread_reason, costRate.reason]).toEqual([
    "not_verifiable",
    reason,
    noGraderMinimum,
  ]);
});

test("the native comparison reader carries known nanosecond counts for its window and periods", async () => {
  using model = provedComparisonModel();
  const read = verifiedComparisonReader(
    model as unknown as Parameters<typeof verifiedComparisonReader>[0]
  );
  for (const [from, to, expectedMs] of [
    [day.from, day.from + 4 * hour, 14_400_000],
    [day.from + hour, day.from + 2 * hour, 3_600_000],
  ] as const) {
    const item = await read(comparedLabel, from, to);
    const expectedNs = BigInt(expectedMs) * 1_000_000n;
    // The item holds each duration exactly, and writes it as the item route would.
    expect(
      [item.total.open_ms, item.total.parts.work, item.roles[0]?.parts.work].map((ms) =>
        JSON.stringify(ms)
      )
    ).toEqual([`${expectedMs}`, `${expectedMs}`, `${expectedMs}`]);
    expect(item.durationsNs?.open).toBe(expectedNs);
    expect(item.durationsNs?.parts?.get("work")).toBe(expectedNs);
    expect(item.durationsNs?.roleWork?.get("prover")).toBe(expectedNs);
    expect(item.total.parts.model_work).toBeNull();
    expect(item.durationsNs?.parts?.has("model_work")).toBe(false);
    expect(item.total.tools[0]?.work_ms).toBeNull();
    expect(item.durationsNs?.toolWork).toBeUndefined();
  }
});

const toolProofReason =
  "Tool time and model cost are unknown because the store could not verify the saved tool observation.";

test("the comparison checks each selection's saved tool time once over its whole window, and a failed check hides the tool time and cost of the window and of every period", async () => {
  using model = provedComparisonModel();
  saveToolCut(model.db);
  const { toolCut } = model.db
    .query<{ toolCut: number }, []>("SELECT tool_cut AS toolCut FROM experiment_read_window")
    .get() ?? { toolCut: Number.NaN };
  // The compared selection's last hour holds tool time saved at an older observation, which a
  // privacy fence in the store can remove; its other hours hold the newest observation.
  const older = toolCut - 1;
  model.db.run("UPDATE experiment_tool_hours SET observed_at = ? WHERE hour = ?", [
    older,
    day.from + 7 * hour,
  ]);
  const checks: number[] = [];
  let fenced: number | null = null;
  const store: StoreReader = async function* (sql, params, decode) {
    if (sql.includes("FROM events.activity_replica_status_v1"))
      yield decode(readyReplicaProjection);
    else if (sql.startsWith("/* experiment:tool-cut */")) {
      checks.push(Number(params.observed));
      if (params.observed === fenced) throw new Error("The tool observation is no longer visible.");
      yield decode({ rows: 0 });
    } else throw new Error(`Unexpected store read: ${sql.slice(0, 60)}`);
  };
  // The comparison asks for each selection's whole window, then for its 4 periods.
  const compare = async () => {
    const read = comparisonReader(model, store, AbortSignal.timeout(5_000));
    const items = [];
    for (const from of [day.from, day.from + 4 * hour]) {
      const to = from + 4 * hour;
      items.push(await read(comparedLabel, from, to));
      for (const [a, b] of quartersOf(from, to)) items.push(await read(comparedLabel, a, b));
    }
    return items.map(({ cost, total }) => [cost.usd, cost.usd_unknown, total.tools_unknown]);
  };
  const known = (usd: number) => [usd, null, null];
  const hidden = [null, toolProofReason, toolProofReason];
  expect(await compare()).toEqual([
    ...[known(2), known(0.5), known(0.5), known(0.5), known(0.5)],
    ...[known(2), known(0.5), known(0.5), known(0.5), known(0.5)],
  ]);
  // One check for each selection, of each observation its whole window holds.
  expect(checks).toEqual([toolCut, toolCut, older]);
  checks.length = 0;
  fenced = older;
  // The fence takes the compared selection's host out of the check, so no period of it shows tool
  // time or cost, though only its last hour held the fenced observation.
  expect(await compare()).toEqual([
    ...[known(2), known(0.5), known(0.5), known(0.5), known(0.5)],
    ...[hidden, hidden, hidden, hidden, hidden],
  ]);
  expect(checks).toEqual([toolCut, toolCut, older]);
  // Through the route, the measures that take the cost carry the check's reason, word for word.
  const served = await get(model, comparisonPath, { ...adjacent, change_at: changeAt }, store);
  expect(served.status).toBe(200);
  expect(measureOf(served.body, "points_per_dollar").compared_reason).toBe(toolProofReason);
});

test("while the store's session-change status is not ready it cannot verify the saved tool time, so the item's tool time and cost are unknown, as on the v1 page", async () => {
  using model = provedMeasuredDay();
  const ready = await get(model, idItem, window);
  expect([ready.status, ready.body.total.tools_unknown, ready.body.cost.usd]).toEqual([
    200,
    null,
    0.5,
  ]);
  const unready: StoreReader = async function* (sql, params, decode, signal) {
    if (sql.includes("FROM events.activity_replica_status_v1"))
      yield decode({ ...readyReplicaProjection, session_changes: "unknown" });
    else yield* verifyingStore(sql, params, decode, signal);
  };
  const served = await get(model, idItem, window, unready);
  expect(served.status).toBe(200);
  expect(served.body.total).toMatchObject({ tools: [], tools_unknown: toolProofReason });
  expect(served.body.cost).toMatchObject({ usd: null, usd_unknown: toolProofReason });
});

// While the refresh could not read the store's session invalidations, its receipt holds their
// replica notice, and the store's replica status still shows them not ready.
const invalidationsNotice =
  "events.session_invalidations. Replica status unavailable. Results may be incomplete.";
const rowsMayHaveChanged =
  "the store's session invalidations were unavailable, and a missed invalidation means a session's rows may have changed after the read";
const invalidationsUnready: StoreReader = async function* (sql, params, decode, signal) {
  if (sql.includes("FROM events.activity_replica_status_v1"))
    yield decode({ ...readyReplicaProjection, session_changes: "unknown" });
  else yield* verifyingStore(sql, params, decode, signal);
};

/**
 * The item of `provedMeasuredDay`, with its session rows: with its source ready, or, `missed`,
 * without the session invalidations.
 */
async function measuredItem(missed: boolean) {
  using model = provedMeasuredDay();
  if (missed)
    model.db.run(
      "INSERT INTO coverage VALUES ('events.session_invalidations', NULL, NULL, 'unknown', 'Replica status unavailable. Results may be incomplete.', NULL)"
    );
  const store = missed ? invalidationsUnready : verifyingStore;
  const served = await get(model, idItem, { ...window, include: "sessions" }, store);
  expect(served.status).toBe(200);
  return served.body;
}

test("with membership proved and the store's session invalidations ready, the item shows its hours, time open, split, tool time and cost", async () => {
  const { total, roles, sessions, cost, notes } = await measuredItem(false);
  expect(total).toMatchObject({
    sessions: 1,
    hours: 24,
    hours_unknown: null,
    open_ms_unknown: null,
    tools_unknown: null,
    unmeasured: 0,
  });
  expect([total.open_ms, total.parts.work]).toEqual([expect.any(Number), expect.any(Number)]);
  expect(roles[0]).toMatchObject({ sessions: 1, hours: 24, hours_unknown: null });
  expect(roles[0].parts.work).toEqual(expect.any(Number));
  expect(sessions[0]).toMatchObject({ hours: 24, hours_unknown: null, open_ms_unknown: null });
  expect(sessions[0].parts.work).toEqual(expect.any(Number));
  expect([cost.usd, cost.usd_unknown]).toEqual([0.5, null]);
  expect(notes).not.toContain(invalidationsNotice);
});

test("while the store's session invalidations are unavailable, the item's tool time and model cost are unknown in v1's words", async () => {
  const { total, roles, cost } = await measuredItem(true);
  const v1 =
    "Tool time and model cost are unknown because the store could not verify the saved tool observation.";
  expect([total.tools, total.tools_unknown]).toEqual([[], v1]);
  expect([cost.usd, cost.usd_unknown]).toEqual([null, v1]);
  expect([roles[0].tools, roles[0].tools_unknown, roles[0].usd, roles[0].usd_unknown]).toEqual([
    [],
    v1,
    null,
    v1,
  ]);
});

test("while the store's session invalidations are unavailable, the hours, time open and split of the total, each role and each session, and the comparison's part shares, are unknown with the reason", async () => {
  const ready = await measuredItem(false);
  const { total, roles, sessions } = await measuredItem(true);
  for (const [name, figures, before] of [
    ["total", total, ready.total],
    ["role", roles[0], ready.roles[0]],
    ["session", sessions[0], ready.sessions[0]],
  ] as const) {
    expect([name, figures.hours, figures.hours_unknown]).toEqual([name, null, rowsMayHaveChanged]);
    // Every part is null: a part the ready read knew has the reason, and one it did not know
    // keeps its own reason.
    type PartReason = { part: string; reason: string };
    const reasons = (split: { parts_unknown: PartReason[] }) =>
      Object.fromEntries(split.parts_unknown.map(({ part, reason }) => [part, reason]));
    const expected = Object.fromEntries(
      Object.entries(before.parts).map(([part, ms]) => [
        part,
        ms === null ? (reasons(before)[part] ?? "no reason in the ready read") : rowsMayHaveChanged,
      ])
    );
    expect(Object.values(expected)).toContain(rowsMayHaveChanged);
    expect([name, Object.values(figures.parts).filter((ms) => ms !== null)]).toEqual([name, []]);
    expect([name, reasons(figures)]).toEqual([name, expected]);
  }
  for (const [name, figures] of [
    ["total", total],
    ["session", sessions[0]],
  ] as const)
    expect([name, figures.open_ms, figures.open_ms_unknown]).toEqual([
      name,
      null,
      rowsMayHaveChanged,
    ]);
  // The comparison reads the same items, so its work share has the reason on both sides.
  using model = provedComparisonModel();
  const shown = measureOf(
    (await compareOver(model, { change_at: changeAt })).body,
    "part_share:work"
  );
  expect([shown.baseline_reason, shown.compared_reason]).toEqual([null, null]);
  model.db.run(
    "INSERT INTO coverage VALUES ('events.session_invalidations', NULL, NULL, 'unknown', 'Replica status unavailable. Results may be incomplete.', NULL)"
  );
  const served = await compareOver(model, { change_at: changeAt });
  expect(served.status).toBe(200);
  const work = measureOf(served.body, "part_share:work");
  expect([work.baseline, work.baseline_reason, work.compared, work.compared_reason]).toEqual([
    null,
    rowsMayHaveChanged,
    null,
    rowsMayHaveChanged,
  ]);
});

test("while the store's session invalidations are unavailable, the session counts stay known: they come from ties, which that source does not feed", async () => {
  const { total, roles } = await measuredItem(true);
  expect([total.sessions, total.sessions_unknown, total.unmeasured]).toEqual([1, null, 0]);
  expect([roles[0].sessions, roles[0].sessions_unknown, roles[0].unmeasured]).toEqual([1, null, 0]);
});

test("while the store's session invalidations are unavailable, the receipt's line reaches the notes word for word, once", async () => {
  const { notes } = await measuredItem(true);
  expect(notes.filter((note: string) => note === invalidationsNotice)).toHaveLength(1);
});

test("the shipped fit for the four-hour before-and-after work share names the experiments it could not judge, and its own reason as the verdict's", async () => {
  using model = provedComparisonModel({ varying: true });
  const served = await compareOver(model, { change_at: changeAt });
  const work = measureOf(served.body, "part_share:work");
  expect(work.spread).toBeGreaterThan(0);
  // One experiment has 20 judged pairs, so no fold counts and neither rate is measured.
  expect([work.false_alarm_rate, work.detection_rate]).toEqual([null, null]);
  expect([work.false_alarm_rate_reason, work.detection_rate_reason]).toEqual([
    "The false-alarm rate has not been measured.",
    "The detection rate has not been measured.",
  ]);
  expect(work.unjudged_experiments).toEqual([
    { experiment: "exp-a", judged_pairs: 19 },
    { experiment: "exp-b", judged_pairs: 2 },
    { experiment: "exp-c", judged_pairs: 10 },
    { experiment: "exp-d", judged_pairs: 33 },
  ]);
  expect([work.verdict, work.reason]).toEqual([
    "not_verifiable",
    "The held-out fit needs at least three held-out experiments with 20 or more judged pairs each.",
  ]);
});

test("the comparison gives a share for each of the 20 parts of the split", async () => {
  using model = provedComparisonModel();
  const served = await compareOver(model, { change_at: changeAt });
  const parts = [
    "work",
    "model_work",
    "failed_request_in_model",
    "waiting",
    "stalled",
    "interrupted",
    "outside_classifier",
    "residual_gap",
    "unknown",
    "build_wait",
    "ci_wait",
    "merge_queue_wait",
    "person_wait",
    "refused_model_call",
    "failed_model_request",
    "agent_wait",
    "command_wait",
    "idle",
    "interrupted_other",
    "cause_unknown",
  ];
  const given = served.body.measures
    .map((entry: { measure: string }) => entry.measure)
    .filter((name: string) => name.startsWith("part_share:"));
  expect(given.sort()).toEqual(parts.map((part) => `part_share:${part}`).sort());
  // The one part this model records carries a share of the agent time; the rest carry a reason.
  const work = measureOf(served.body, "part_share:work");
  expect([work.baseline_reason, work.compared_reason]).toEqual([null, null]);
  expect(work.baseline).toBeGreaterThan(0);
  expect(work.compared).toBeGreaterThan(0);
  for (const part of ["ci_wait", "cause_unknown"])
    expect([part, measureOf(served.body, `part_share:${part}`).baseline]).toEqual([part, null]);
});

test("tool use that only one selection has leaves the work share equal, and every tool share unknown", async () => {
  using model = provedComparisonModel();
  for (let index = 4; index < 8; index += 1)
    model.db.run(
      `INSERT INTO experiment_tool_hours (host, session_id, hour, class, ms, calls)
       VALUES (?, ?, ?, 'editor', 2000, 2)`,
      [...measured, day.from + index * hour]
    );
  const served = await compareOver(model, { change_at: changeAt });
  const work = measureOf(served.body, "part_share:work");
  expect([served.status, work.difference]).toEqual([200, 0]);
  // The item gives each class's open time and starts, and no tool work by class, so no tool share
  // has a value on either side of the change.
  const shares = served.body.measures.filter((entry: { measure: string }) =>
    entry.measure.startsWith("tool_share:")
  );
  expect(shares.map((entry: { measure: string }) => entry.measure).sort()).toEqual([
    "tool_share:bash",
    "tool_share:editor",
  ]);
  for (const share of shares) {
    expect([share.measure, share.baseline, share.compared]).toEqual([share.measure, null, null]);
    expect(share.baseline_reason).toContain("tool work");
  }
});

test("a period whose calls were not read gives that period its own tool reason, and the earlier periods keep theirs", async () => {
  using model = provedComparisonModel({ callsThrough: day.from + 3 * hour });
  const served = await compareOver(model, { change_at: changeAt });
  const [baseline] = served.body.selections;
  const reasons = baseline.periods.map((period: { tools_unknown: string | null }) =>
    period.tools_unknown === null ? null : "named"
  );
  expect([served.status, reasons]).toEqual([200, [null, null, null, "named"]]);
  expect(baseline.periods[3].tools_unknown).toContain(
    "Tool time and model cost are not read yet for this window."
  );
});

test("the model state is known while its two parts are not, each with the design's one reason", async () => {
  using model = provedComparisonModel();
  const served = await get(model, liveItem, {
    from: adjacent.from,
    to: adjacent.to,
    include: "sessions",
  });
  expect(served.status).toBe(200);
  const rows = [...served.body.sessions, ...served.body.roles];
  expect(rows.length).toBeGreaterThan(1);
  // model_work and failed_request_in_model would sum to the model state; this server reads no
  // model time net of failed requests, so both are null and the sum has nothing to check.
  const netUnknown = "session hours give no model time net of failed requests";
  for (const row of rows) {
    const named = row.session_id ?? row.role;
    expect([named, row.parts.model_work, row.parts.failed_request_in_model]).toEqual([
      named,
      null,
      null,
    ]);
    for (const part of ["model_work", "failed_request_in_model"])
      expect([
        named,
        part,
        row.parts_unknown.find((p: { part: string }) => p.part === part),
      ]).toEqual([named, part, { part, reason: netUnknown }]);
    expect([named, row.states.model]).toEqual([named, 4 * hour]);
  }
});

/**
 * The route's own reader, with a fit that meets both limits and with this test's own issue
 * contributions: the shipped fit qualifies none of its 40 cells, so with it the route reaches
 * neither `real` nor `too_small_to_tell`.
 */
const qualified: Design = {
  ...shippedDesign,
  calibration: [
    {
      measure: "part_share:work",
      form: "before_after",
      hours: 4,
      multiplier: 1,
      false_alarm: { events: 1, total: 20 },
      detection: { events: 10, total: 20 },
      reason: null,
      unjudged_experiments: [],
    },
  ],
};

const withIssues = (
  model: Model,
  before: readonly { numerator: number; denominator: number }[],
  after: readonly { numerator: number; denominator: number }[]
): ReadItem => {
  const reader = verifiedComparisonReader(
    model as unknown as Parameters<typeof verifiedComparisonReader>[0]
  );
  return async (ref, from, to) => ({
    ...(await reader(ref, from, to)),
    issues: { "part_share:work": from < Date.parse(changeAt) ? before : after },
  });
};

const sampled = (reader: ReadItem) =>
  readComparison(
    reader,
    {
      baseline: { ref: comparedLabel, from: day.from, to: day.from + 4 * hour },
      compared: { ref: comparedLabel, from: day.from + 4 * hour, to: day.from + 8 * hour },
      changeAt: day.from + 4 * hour,
    },
    qualified
  );

test("a share whose issue difference passes the threshold is real, and one that does not is too small to tell", async () => {
  // Unequal periods: a spread of 0 would decide `not_verifiable` before the issues are read.
  using model = provedComparisonModel({ varying: true });
  const apart = await sampled(
    withIssues(
      model,
      [
        { numerator: 1, denominator: 16 },
        { numerator: 3, denominator: 16 },
      ],
      [
        { numerator: 13, denominator: 16 },
        { numerator: 15, denominator: 16 },
      ]
    )
  );
  const real = apart.measures.find((entry) => entry.measure === "part_share:work");
  expect([real?.verdict, real?.reason]).toEqual(["real", null]);
  expect(real?.issue_difference).toBe(0.75);
  const together = await sampled(
    withIssues(
      model,
      [
        { numerator: 7, denominator: 16 },
        { numerator: 9, denominator: 16 },
      ],
      [
        { numerator: 7, denominator: 16 },
        { numerator: 9, denominator: 16 },
      ]
    )
  );
  const small = together.measures.find((entry) => entry.measure === "part_share:work");
  expect([small?.verdict, small?.reason, small?.issue_difference]).toEqual([
    "too_small_to_tell",
    null,
    0,
  ]);
  // The same reader, whose model holds no session split, reaches neither verdict.
  const alone = await sampled(verifiedComparisonReader(model as never));
  const blocked = alone.measures.find((entry) => entry.measure === "part_share:work");
  expect([blocked?.verdict, blocked?.reason]).toEqual([
    "not_verifiable",
    "Baseline: the session split of the hour from 2026-12-26T00:00:00.000Z is not read yet",
  ]);
});

// The codes the layers in front of every /api/v2 route answer; each route lists them too.
const everyRouteCodes = [
  "BUSY",
  "CANCELLED",
  "INTERNAL",
  "INVALID_QUERY",
  "QUERY_KEY_UNKNOWN",
  "STOPPING",
  "UNAUTHORIZED",
  "UNAVAILABLE",
  "WARMING",
];
const refusalStatus: Record<string, number> = {
  INVALID_PROJECT: 400,
  INVALID_LIMIT: 400,
  INVALID_OFFSET: 400,
  PROJECT_NOT_FOUND: 404,
  NOT_FOUND: 404,
  MODEL_BUILDING: 503,
  MODEL_UNAVAILABLE: 503,
};
const missingLabel = "/api/v2/projects/ACME/activity/experiments/experiment%3Anever-launched";

// Each route's own codes, each with a request that brings it. The model codes come last: they
// take the model's generation away. STALE_GENERATION is none of them, since no route takes a pin.
test.each([
  [
    "/api/v2/projects/{key}/activity/experiments",
    {
      INVALID_PROJECT: ["/api/v2/projects/acme/activity/experiments", window],
      PROJECT_NOT_FOUND: ["/api/v2/projects/NOPE/activity/experiments", window],
      INVALID_LIMIT: [collectionPath, { ...window, limit: "0" }],
      INVALID_OFFSET: [collectionPath, { ...window, offset: "-1" }],
      MODEL_BUILDING: [collectionPath, window],
      MODEL_UNAVAILABLE: [collectionPath, window],
    },
  ],
  [
    "/api/v2/projects/{key}/activity/experiments/{label}",
    {
      INVALID_PROJECT: [
        "/api/v2/projects/acme/activity/experiments/experiment%3Aforest-exp-a",
        window,
      ],
      PROJECT_NOT_FOUND: [
        "/api/v2/projects/NOPE/activity/experiments/experiment%3Aforest-exp-a",
        window,
      ],
      NOT_FOUND: [missingLabel, window],
      MODEL_BUILDING: [liveItem, window],
      MODEL_UNAVAILABLE: [liveItem, window],
    },
  ],
  [
    "/api/v2/activity/experiments/{id}",
    {
      NOT_FOUND: ["/api/v2/activity/experiments/never-launched", window],
      MODEL_BUILDING: ["/api/v2/activity/experiments/forest-exp-a", window],
      MODEL_UNAVAILABLE: ["/api/v2/activity/experiments/forest-exp-a", window],
    },
  ],
  [
    comparisonPath,
    {
      PROJECT_NOT_FOUND: [
        comparisonPath,
        { ...comparison, experiment: "NOPE/experiment:forest-exp-a" },
      ],
      NOT_FOUND: [comparisonPath, { ...comparison, experiment: "ACME/experiment:never-launched" }],
      MODEL_BUILDING: [comparisonPath, comparison],
      MODEL_UNAVAILABLE: [comparisonPath, comparison],
    },
  ],
] as const)(
  "%s lists exactly the codes of its own that a request can bring",
  async (route, requests) => {
    using model = experimentModel();
    withProject(model);
    const document = await get(model, "/api/v2/openapi");
    const listed = document.body.paths[route].get["x-refusal-codes"] as Record<string, number>;
    const own = Object.keys(listed).filter((code) => !everyRouteCodes.includes(code));
    expect(own.sort()).toEqual(Object.keys(requests).sort());
    expect(everyRouteCodes.filter((code) => !(code in listed))).toEqual([]);
    for (const [code, [path, query]] of Object.entries(requests) as [
      string,
      readonly [string, Record<string, string>],
    ][]) {
      if (code === "MODEL_BUILDING") model.db.run("UPDATE generation SET id = NULL");
      if (code === "MODEL_UNAVAILABLE")
        model.db.run(
          "UPDATE generation SET id = NULL, refresh_error = 'The Activity writer stopped.'"
        );
      const refused = await get(model, path, query);
      expect([code, refused.status, refused.body.code]).toEqual([code, refusalStatus[code], code]);
      expect([code, listed[code]]).toEqual([code, refusalStatus[code]]);
    }
  }
);

test("each route's document states how finely it reads a time, and the comparison refuses a finer bound in the same words", async () => {
  using model = experimentModel();
  withProject(model);
  const document = await get(model, "/api/v2/openapi");
  const described = (route: string, name: string) =>
    (document.body.paths[route].get.parameters as { name: string; description: string }[]).find(
      (parameter) => parameter.name === name
    )?.description;
  const nanosecond =
    "an RFC 3339 time with an offset, to the nanosecond, with up to nine fraction digits";
  const wholeMs =
    "in whole milliseconds, because a comparison cuts each selection into 4 exact periods";
  for (const route of [
    "/api/v2/projects/{key}/activity/experiments",
    "/api/v2/projects/{key}/activity/experiments/{label}",
    "/api/v2/activity/experiments/{id}",
  ])
    for (const name of ["from", "to"])
      expect([route, name, described(route, name)]).toEqual([
        route,
        name,
        expect.stringContaining(nanosecond),
      ]);
  for (const name of ["from", "to", "compare_from", "compare_to", "change_at"])
    expect([name, described(comparisonPath, name)]).toEqual([
      name,
      expect.stringContaining(wholeMs),
    ]);
  // The item reads the nanosecond its description promises; the comparison refuses it.
  const item = await get(model, liveItem, { ...window, to: "2026-12-26T23:00:00.000000001Z" });
  expect(item.status).toBe(200);
  const refused = await get(model, comparisonPath, {
    ...comparison,
    to: "2026-12-26T08:00:00.000000001Z",
    compare_to: "2026-12-26T16:00:00.000000001Z",
  });
  expect([refused.status, refused.body.code, refused.body.detail]).toEqual([
    400,
    "INVALID_QUERY",
    "from and to must name whole milliseconds: a comparison cuts each selection into 4 exact periods",
  ]);
  // Only the compared selection's bounds fall inside a millisecond, so the baseline's check passes
  // and the compared selection's must refuse it on its own.
  const compared = await get(model, comparisonPath, {
    ...comparison,
    compare_from: "2026-12-26T08:00:00.000000001Z",
    compare_to: "2026-12-26T16:00:00.000000001Z",
  });
  expect([compared.status, compared.body.code, compared.body.detail]).toEqual([
    400,
    "INVALID_QUERY",
    "compare_from and compare_to must name whole milliseconds: a comparison cuts each selection into 4 exact periods",
  ]);
});

test.each([
  [
    "from, beside a compare_from of the same length, with both ends whole",
    { from: "2026-12-26T00:00:00.000000001Z", compare_from: "2026-12-26T08:00:00.000000001Z" },
    "from and to must name whole milliseconds: a comparison cuts each selection into 4 exact periods",
  ],
  [
    "compare_from alone, so the selections differ in length",
    { compare_from: "2026-12-26T08:00:00.000000001Z" },
    "the two selections have different lengths: compare_to - compare_from must equal to - from",
  ],
] as const)(
  "the comparison refuses a start inside a millisecond: %s",
  async (_, bounds, detail) => {
    using model = experimentModel();
    withProject(model);
    const refused = await get(model, comparisonPath, { ...comparison, ...bounds });
    expect([refused.status, refused.body.code, refused.body.detail]).toEqual([
      400,
      "INVALID_QUERY",
      detail,
    ]);
  }
);

/**
 * One measured session with an hour of work, tool time and cost, its calls read through the day,
 * and its membership proved.
 */
function provedMeasuredDay() {
  const model = provedExperimentModel();
  model.db.run("DELETE FROM experiment_memberships WHERE session_id <> 'measured'");
  prepared(model, experimentSurface, "g", day.to);
  model.db.run("INSERT INTO experiment_call_snapshot VALUES ('g', ?)", [day.to]);
  workHour(model, measured, day.from + hour);
  toolHour(model, measured, day.from + hour);
  costHour(model, measured, day.from + hour, 0.5);
  return model;
}

const idItem = "/api/v2/activity/experiments/forest-exp-a";
const cutLimit =
  "Tool time may include writes after the cut. This affects totals by class and role, session tool times, model cost coverage, and the work and cost per point theorem and per proved function.";

test("the item's verified tool time has no tool-day cut-limit note, and no reason where no source is short", async () => {
  using model = provedMeasuredDay();
  const served = await get(model, idItem, window);
  expect(served.status).toBe(200);
  // The store verified the saved tool time at its cut (#16939), so it holds no write after the cut.
  expect(served.body.total.tools).not.toEqual([]);
  expect(served.body.notes).not.toContain(cutLimit);
  // The control: the page's reader without the store's check still words the limit so.
  expect(readExperimentItem(model).receipt.coverage).toContainEqual(
    expect.objectContaining({ source: toolDaySource, detail: cutLimit })
  );
  const { total, cost } = served.body;
  expect([
    total.sessions_unknown,
    total.hours_unknown,
    total.tools_unknown,
    cost.usd_unknown,
  ]).toEqual([null, null, null, null]);
});

test.each([
  ["just under the half", 1.0000024999999997, 1.000002],
  ["the half", 1.0000025, 1.000003],
  ["just over the half", 1.0000025000000003, 1.000003],
])(
  "a dollar amount %s rounds the same in the total, the role and the session",
  async (_name, usd, sent) => {
    using model = provedMeasuredDay();
    model.db.run("UPDATE experiment_cost_hours SET usd = ?", [usd]);
    const served = await get(model, idItem, { ...window, include: "sessions" });
    expect(served.status).toBe(200);
    const { cost, roles, sessions } = served.body;
    expect([cost.usd, roles[0].usd, sessions[0].usd]).toEqual([sent, sent, sent]);
  }
);

test.each([
  ["transcripts.sessions", "sessions_unknown"],
  ["events.session_batches", "sessions_unknown"],
  // The hours have no reason beside a known count, so their sources' notices are notes.
  ["transcripts.messages", "notes"],
  ["events.tool_call_days", "tools_unknown"],
  ["transcripts.usage", "usd_unknown"],
  ["events.dispatch_events", "notes"],
  ["events.graded_runs", null],
])(
  "a replica notice of %p reaches %p in the collection's words, and the number stays",
  async (source, member) => {
    using model = provedMeasuredDay();
    model.db.run(
      "INSERT INTO coverage VALUES (?, NULL, NULL, 'unknown', 'Replica status unavailable. Results may be incomplete.', NULL)",
      [source]
    );
    const served = await get(model, idItem, window);
    expect(served.status).toBe(200);
    const words = `${source}. Replica status unavailable. Results may be incomplete.`;
    const { total, cost, notes } = served.body;
    const reasons = {
      sessions_unknown: total.sessions_unknown,
      hours_unknown: total.hours_unknown,
      tools_unknown: total.tools_unknown,
      usd_unknown: cost.usd_unknown,
      notes: notes.includes(words) ? words : null,
    };
    expect(reasons).toEqual({
      sessions_unknown: null,
      hours_unknown: null,
      tools_unknown: null,
      usd_unknown: null,
      notes: null,
      ...(member === null ? {} : { [member]: words }),
    });
    // The session's span covers the day, so it publishes 24 hour rows.
    expect([total.sessions, total.hours, total.tools.length, cost.usd]).toEqual([1, 24, 1, 0.5]);
  }
);

test.each([
  ["Twelve sessions wait for the next refresh.", "Twelve sessions wait for the next refresh."],
  [null, "New sessions are being added to this data set."],
])(
  "new sessions being added (%p) reach sessions_unknown beside the count",
  async (detail, words) => {
    using model = provedMeasuredDay();
    model.db.run(
      "INSERT INTO coverage VALUES ('sessions being added', NULL, NULL, 'partial', ?, NULL)",
      [detail]
    );
    const served = await get(model, idItem, window);
    expect([served.status, served.body.total.sessions, served.body.total.sessions_unknown]).toEqual(
      [200, 1, words]
    );
  }
);

test("a span membership line that is not complete reaches sessions_unknown beside the count, as new sessions being added do", async () => {
  using model = provedMeasuredDay();
  const quiet = await get(model, idItem, window);
  model.db.run(
    "INSERT OR REPLACE INTO coverage VALUES ('experiment membership from spans', NULL, NULL, 'partial', ?, NULL)",
    [spanReadDetail]
  );
  const spans = await get(model, idItem, window);
  // Control: the sessions-being-added line reaches the same member.
  model.db.run("DELETE FROM coverage WHERE source = 'experiment membership from spans'");
  model.db.run(
    "INSERT INTO coverage VALUES ('sessions being added', NULL, NULL, 'partial', ?, NULL)",
    ["Twelve sessions wait for the next refresh."]
  );
  const adding = await get(model, idItem, window);
  expect(
    [quiet, spans, adding].map(({ status, body }) => [
      status,
      body.total.sessions,
      body.total.sessions_unknown,
    ])
  ).toEqual([
    [200, 1, null],
    [200, 1, spanReadDetail],
    [200, 1, "Twelve sessions wait for the next refresh."],
  ]);
});

test("saved history the replica check did not verify, and the store's failed check of the saved tool time, reach the notes word for word", async () => {
  using model = provedMeasuredDay();
  const unverified = "Saved history lacks replica verification. Results may be incomplete.";
  for (const surface of ["experiment", "pulls"])
    model.db.run("INSERT INTO coverage VALUES (?, NULL, NULL, 'unknown', ?, NULL)", [
      `${surface} history`,
      unverified,
    ]);
  const served = await get(model, idItem, window);
  expect(served.status).toBe(200);
  expect(served.body.notes).toEqual(
    expect.arrayContaining([`experiment history. ${unverified}`, `pulls history. ${unverified}`])
  );
  expect(served.body.notes).not.toContain(toolProofReason);
  // A note says the saved history may be incomplete, so the numbers stay.
  expect([served.body.total.sessions, served.body.total.hours, served.body.cost.usd]).toEqual([
    1, 24, 0.5,
  ]);
  // A store that answers the replica status but refuses the check of the saved tool time.
  const refusing: StoreReader = async function* (sql, _params, decode) {
    if (sql.includes("FROM events.activity_replica_status_v1"))
      yield decode(readyReplicaProjection);
    else throw new Error(`The store refused: ${sql.slice(0, 40)}`);
  };
  const { status, body } = await get(model, idItem, window, refusing);
  expect(status).toBe(200);
  expect([body.total.tools_unknown, body.cost.usd_unknown]).toEqual([
    toolProofReason,
    toolProofReason,
  ]);
  expect(body.notes.filter((note: string) => note === toolProofReason)).toHaveLength(1);
  // A history read refused for an open load across the window's start holds the host's tool time:
  // the page's line on the experiment's tool time and model cost then words the hold.
  model.db.run(
    `INSERT INTO experiment_read_refusals (kind, generation_id, observed_at, refusals)
     VALUES ('history', 'g', ?, ?)`,
    [
      day.to,
      JSON.stringify([
        {
          host: measured[0],
          status: "open_load",
          from: day.from - hour,
          to: day.from + hour,
          observedAt: day.to,
        },
      ]),
    ]
  );
  const held = await get(model, idItem, window, refusing);
  const hold =
    "Tool time and model cost are unknown because a load has not committed or a load started during the read on box-1.";
  expect([held.status, held.body.cost.usd_unknown]).toEqual([200, hold]);
  expect(held.body.notes.filter((note: string) => note === hold)).toHaveLength(1);
});

test("a notice of a member with a reason leaves the reason in the reader's words, and stands among the notes", async () => {
  using model = provedMeasuredDay();
  costHour(model, measured, day.from + 2 * hour, 1, 1);
  model.db.run(
    "INSERT INTO coverage VALUES ('transcripts.usage', NULL, NULL, 'unknown', 'Replica status unavailable. Results may be incomplete.', NULL)"
  );
  const served = await get(model, idItem, window);
  expect(served.status).toBe(200);
  expect([served.body.cost.usd, served.body.cost.usd_unknown]).toEqual([
    null,
    "The window has unpriced calls (1 model call with no price), so the model cost is unknown.",
  ]);
  expect(served.body.notes).toContain(
    "transcripts.usage. Replica status unavailable. Results may be incomplete."
  );
});

test.each([
  [
    "transcripts.sessions",
    "sessions_unknown",
    // An ID kept only from a repository's folder maps to no session, and the reader says why.
    (model: Model): string => {
      model.db.run(
        `INSERT INTO experiment_memberships VALUES ('exp-c', 'box-3', 'elsewhere', NULL, 'prover', ?, NULL, '["experiment_repository"]')`,
        [day.from]
      );
      return "/api/v2/activity/experiments/exp-c";
    },
    "no session of the data set has this ID's launcher transcript path, and the pipeline gives no mapping yet of an earlier launch's repositories and agent hosts to its sessions",
  ],
  [
    "events.tool_call_days",
    "tools_unknown",
    // The calls were read only through 03:00, so the reader's tool list misses the rest, and says why.
    (model: Model): string => {
      model.db.run("DELETE FROM experiment_call_snapshot");
      model.db.run("INSERT INTO experiment_call_snapshot VALUES ('g', ?)", [day.from + 3 * hour]);
      return idItem;
    },
    "Tool time and model cost are read only in part, from 26 Dec, 00:00 UTC to 26 Dec, 03:00 UTC, so they are not shown for this window.",
  ],
] as const)(
  "a notice of %p leaves the reader's own reason in %p, and stands among the notes",
  async (source, member, setUp, reason) => {
    using model = provedMeasuredDay();
    const path = setUp(model);
    model.db.run(
      "INSERT INTO coverage VALUES (?, NULL, NULL, 'unknown', 'Replica status unavailable. Results may be incomplete.', NULL)",
      [source]
    );
    const served = await get(model, path, window);
    expect(served.status).toBe(200);
    expect(served.body.total[member]).toBe(reason);
    expect(served.body.notes).toContain(
      `${source}. Replica status unavailable. Results may be incomplete.`
    );
  }
);

test("a notice of the sessions' source beside a read with no session in the window leaves the count null with the notice, never 0", async () => {
  using model = provedMeasuredDay();
  withProject(model);
  // The label's tie ends before the window, so the reader has no session of it there.
  labelTies(model, measured, [{ from: day.from - 2 * hour, to: day.from - hour }]);
  const quiet = await get(model, liveItem, window);
  model.db.run(
    "INSERT INTO coverage VALUES ('transcripts.sessions', NULL, NULL, 'unknown', 'Replica status unavailable. Results may be incomplete.', NULL)"
  );
  const served = await get(model, liveItem, window);
  const notice = "transcripts.sessions. Replica status unavailable. Results may be incomplete.";
  expect([quiet.status, quiet.body.total.sessions, quiet.body.total.sessions_unknown]).toEqual([
    200,
    0,
    null,
  ]);
  expect(served.status).toBe(200);
  expect(served.body.total).toMatchObject({
    sessions: null,
    sessions_unknown: notice,
    unmeasured: null,
    hours: null,
    hours_unknown: notice,
  });
  expect((await itemSchema(model)).safeParse(served.body).success).toBe(true);
});

// The fixture's generation is published 5 minutes after the day it holds, and `provedMeasuredDay`
// reads the calls at the day's end.
const generationPublished = "2026-12-27T00:05:00.000Z";
const callsRead = "2026-12-27T00:00:00.000Z";

test("the sessions and calls sources name the generation's publication once the read used a published hour, never the time the calls were read", async () => {
  using model = provedMeasuredDay();
  const served = await get(model, idItem, window);
  expect(served.status).toBe(200);
  const { sessions, calls } = served.body.sources;
  expect(sessions).toMatchObject({
    version: generationPublished,
    published_at: generationPublished,
    reason: null,
  });
  expect(calls).toEqual({
    observed_at: callsRead,
    version: generationPublished,
    published_at: generationPublished,
    reason: null,
  });
});

test("while the calls surface is of an older generation, the calls source names no publication and the sessions source still does", async () => {
  using model = provedMeasuredDay();
  prepared(model, experimentSurface, "older", day.to, "the calls refresh failed");
  const served = await get(model, idItem, window);
  expect(served.status).toBe(200);
  expect(served.body.sources.calls).toMatchObject({
    version: null,
    published_at: null,
    reason: "the calls refresh failed",
  });
  expect(served.body.sources.sessions).toMatchObject({
    version: generationPublished,
    published_at: generationPublished,
  });
});

test("with no published session hour in the window, the sessions and calls sources name no publication, with the reason", async () => {
  using model = provedMeasuredDay();
  withProject(model);
  // The label keeps its tie, whose session now has no span and so no published hour.
  model.db.run(`DELETE FROM ${sessionSpans(model.db, "g")} WHERE session_id = 'measured'`);
  const served = await get(model, liveItem, window);
  expect(served.status).toBe(200);
  const unread = {
    version: null,
    published_at: null,
    reason: "the read used no published session hour of the window",
  };
  const { total, sources } = served.body;
  expect([total.sessions, total.hours]).toEqual([1, null]);
  const { observed_at: _sessionsRead, ...sessionsSource } = sources.sessions;
  const { observed_at: _callsRead, ...callsSource } = sources.calls;
  expect([sessionsSource, callsSource]).toEqual([unread, unread]);
});

test("the Experiment surface serves only paths under /api/v2", () => {
  using model = experimentModel();
  const paths = routes({ model } as unknown as SurfaceDependencies).map(({ path }) => path);
  expect(paths.filter((path) => !path.startsWith("/api/v2/"))).toEqual([]);
  expect(paths.length).toBeGreaterThan(0);
});

const notTime = "Use an RFC 3339 timestamp with seconds and an offset.";
const leap = "leap seconds are not supported";

// The window cases the page's own routes were tested with that the probe route's cases in
// `http-v2.test.ts` do not hold: a bound's calendar, syntax and leap second are each read before
// what follows them, in `to` as in `from`.
test.each([
  ["to", "2026-04-31T00:00:00-08:00", "The date 2026-04-31 has an invalid day 31."],
  ["to", "2026-02-30T23:59:60.1234567891Z", "The date 2026-02-30 has an invalid day 30."],
  ["from", "2026-12-26T24:00:60Z", notTime],
  ["to", "2026-12-26T23:60:60.1234567891Z", notTime],
  ["from", "2026-12-26T23:59:60.1234567891+24:00", notTime],
  ["to", "2026-12-26T23:59:60+00:60", notTime],
  ["from", "2016-12-31T23:59:60Z", leap],
  ["to", "2026-12-26t09:00:60.125+05:30", leap],
  ["from", "2016-12-31T23:59:60.1234567890Z", leap],
  ["to", "2026-12-26T09:00:00.00000000101Z", "fractional seconds must be exact to a nanosecond"],
] as const)(
  "each experiment route refuses %s=%s in the parser's words, naming the key",
  async (key, time, detail) => {
    using model = experimentModel();
    withProject(model);
    for (const path of [collectionPath, liveItem, idItem]) {
      const refused = await get(model, path, { ...window, [key]: time });
      expect([
        path,
        refused.status,
        refused.body.code,
        refused.body.detail,
        refused.body.key,
      ]).toEqual([path, 400, "INVALID_QUERY", detail, key]);
    }
  }
);

test.each([
  ["a -00:00 offset", "2026-12-26T00:00:00.999750001-00:00", "2026-12-26T00:00:00.999750001Z"],
  [
    "a lower-case time with an offset",
    "2026-12-26t05:30:00.999750001+05:30",
    "2026-12-26T00:00:00.999750001Z",
  ],
  [
    "fifteen fraction digits padded with zeros",
    "2026-12-26t00:00:00.000000001000000z",
    "2026-12-26T00:00:00.000000001Z",
  ],
] as const)("each experiment route reads %s as the instant it names", async (_, given, instant) => {
  using model = experimentModel();
  withProject(model);
  for (const path of [collectionPath, liveItem, idItem]) {
    const served = await get(model, path, { ...window, from: given });
    expect([path, served.status, served.body.window?.from]).toEqual([path, 200, instant]);
  }
});

/** The session row of `session` in an item answered with `include=sessions`. */
const rowOf = (body: { sessions: { session_id: string }[] }, session: string) =>
  body.sessions.find(({ session_id }) => session_id === session);

test("a label counts a session only inside its label ties, not over the session's whole span", async () => {
  using model = provedExperimentModel();
  withProject(model);
  model.db.run("DELETE FROM experiment_memberships WHERE session_id <> 'measured'");
  const noon = day.from + 12 * hour;
  // The session runs from midnight to 13:00, and its only tie to the label from noon to 13:00.
  model.db.run("UPDATE session_spans SET to_at = ? WHERE session_id = 'measured'", [noon + hour]);
  labelTies(model, measured, [{ from: noon, to: noon + hour }]);
  const served = await get(model, liveItem, { ...window, include: "sessions" });
  expect(served.status).toBe(200);
  expect(served.body.sessions.map(({ session_id }: { session_id: string }) => session_id)).toEqual([
    "measured",
  ]);
  expect(served.body.sessions[0]).toMatchObject({ open_ms: 3_600_000, hours: 1 });
  expect([served.body.total.open_ms, served.body.total.hours]).toEqual([3_600_000, 1]);
  // The control: the launch's own row holds the session over its whole span.
  const launched = await get(model, "/api/v2/activity/experiments/forest-exp-a", {
    ...window,
    include: "sessions",
  });
  expect([launched.status, launched.body.sessions[0].open_ms]).toEqual([200, 13 * hour]);
});

test("a label's session takes its role and issue from the label's own ties, never from another project's", async () => {
  using model = experimentModel();
  withProject(model);
  model.db.run(
    "INSERT INTO issues VALUES ('ACME-2', 'ACME', 'Unlabelled', 'todo'), ('ABC-1', 'ABC', 'Another project', 'todo')"
  );
  // The label's own tie, a tie of the same project without the label, and another project's tie.
  model.db.run(
    `INSERT INTO memberships (issue_key, host, session_id, title, role, started_at, ended_at, evidence)
     VALUES ('ACME-1', 'box-1', 'measured', NULL, 'prover', ?1, NULL, '["title"]'),
       ('ACME-2', 'box-1', 'measured', NULL, 'builder', ?1, NULL, '["title"]'),
       ('ABC-1', 'box-1', 'measured', NULL, 'architect', ?1, NULL, '["title"]')`,
    [day.from]
  );
  const served = await get(model, liveItem, { ...window, include: "sessions" });
  expect(served.status).toBe(200);
  const row = rowOf(served.body, "measured") as unknown as { role: string; issue_key: string };
  expect([row.role, row.issue_key]).toEqual(["prover", "ACME-1"]);
  expect(served.body.roles.map(({ role }: { role: string }) => role)).toEqual([
    "prover",
    "reviewer",
  ]);
});

test("a label's session with two ties counts the tie hours, an overlap once, not the time between them", async () => {
  using model = provedExperimentModel();
  withProject(model);
  model.db.run("DELETE FROM experiment_memberships WHERE session_id <> 'measured'");
  // The label's ties of the session: 01:00 to 02:00, 05:00 to 06:00, and 05:30 to 07:00, which
  // overlaps the second. The writer's row spans them all.
  labelTies(model, measured, [
    { from: day.from + hour, to: day.from + 2 * hour },
    { issue: "ACME-2", from: day.from + 5 * hour, to: day.from + 6 * hour },
    { issue: "ACME-3", from: day.from + 5.5 * hour, to: day.from + 7 * hour },
  ]);
  const served = await get(model, liveItem, { ...window, include: "sessions" });
  expect(served.status).toBe(200);
  expect(rowOf(served.body, "measured")).toMatchObject({ open_ms: 3 * hour, hours: 3 });
  expect([served.body.total.open_ms, served.body.total.hours]).toEqual([3 * hour, 3]);
});

const sharedTime = "time also tied to an issue not proved to be in the project is left out";

test("a label's session leaves out its time also tied to an issue not proved to be in the project, and says so with a reason that names nothing of that issue", async () => {
  using model = provedMeasuredDay();
  withProject(model);
  model.db.run("INSERT INTO issues VALUES ('ABC-1', 'ABC', 'Another project', 'todo')");
  model.db.run("INSERT OR REPLACE INTO session_work_coverage VALUES (?, ?, ?)", [
    ...measured,
    day.to,
  ]);
  // The label's tie runs 01:00 to 05:00. A hidden issue's claim holds the session 02:00 to 03:00
  // and another project's claim 04:00 to 04:30, so 2.5 hours stay the label's.
  labelTies(model, measured, [{ from: day.from + hour, to: day.from + 5 * hour }]);
  model.db.run(
    `INSERT INTO memberships (issue_key, host, session_id, title, role, started_at, ended_at, evidence)
     VALUES ('HIDDEN-4', ?1, ?2, NULL, 'helper', ?3, ?4, '["claim"]'),
       ('ABC-1', ?1, ?2, NULL, 'helper', ?5, ?6, '["claim"]')`,
    [
      ...measured,
      day.from + 2 * hour,
      day.from + 3 * hour,
      day.from + 4 * hour,
      day.from + 4.5 * hour,
    ]
  );
  model.db.run("INSERT INTO experiment_cost_points VALUES (?, ?, ?, '[[0,0.5]]')", [
    ...measured,
    day.from + hour,
  ]);
  // Work, a charge and a tool call at 02:00, inside the hidden claim.
  workHour(model, measured, day.from + 2 * hour);
  costHour(model, measured, day.from + 2 * hour, 3);
  model.db.run("INSERT INTO experiment_cost_points VALUES (?, ?, ?, '[[0,3]]')", [
    ...measured,
    day.from + 2 * hour,
  ]);
  toolHour(model, measured, day.from + 2 * hour);
  const served = await get(model, liveItem, { ...window, include: "sessions" });
  expect(served.status).toBe(200);
  const kept = {
    open_ms: 2.5 * hour,
    open_ms_unknown: sharedTime,
    hours: 3,
    model_calls: 1,
    usd: 0.5,
    tools: [{ class: "bash", ms: 1000, work_ms: null, starts: 1 }],
  };
  expect(rowOf(served.body, "measured")).toMatchObject({ ...kept, parts: { work: hour } });
  expect(served.body.roles[0].top[0]).toMatchObject(kept);
  expect(served.body.total).toMatchObject({
    sessions: 1,
    open_ms: 2.5 * hour,
    open_ms_unknown: sharedTime,
    hours: 3,
  });
  expect(served.body.total.parts.work).toBe(hour);
  expect(served.body.cost).toMatchObject({ usd: 0.5, model_calls: 1 });
  expect(JSON.stringify(served.body)).not.toMatch(/HIDDEN|ABC/);
  // The control: the launch's own row holds the session over its whole span, with no such reason.
  const launched = await get(model, idItem, { ...window, include: "sessions" });
  expect(launched.body.cost).toMatchObject({ usd: 3.5, model_calls: 2 });
  expect(launched.body.total.open_ms_unknown).toBeNull();
});

test("a label's session whose time in the window is all also tied to an issue not proved to be in the project still counts, with no time and the reason", async () => {
  using model = provedMeasuredDay();
  withProject(model);
  labelTies(model, measured, [{ from: day.from + hour, to: day.from + 2 * hour }]);
  model.db.run(
    `INSERT INTO memberships (issue_key, host, session_id, title, role, started_at, ended_at, evidence)
     VALUES ('HIDDEN-4', ?, ?, NULL, 'helper', ?, NULL, '["title"]')`,
    [...measured, day.from]
  );
  const served = await get(model, liveItem, { ...window, include: "sessions" });
  expect(served.status).toBe(200);
  const none = {
    open_ms: 0,
    open_ms_unknown: sharedTime,
    hours: 0,
    hours_unknown: null,
    model_calls: 0,
    usd: 0,
    tools: [],
  };
  expect(rowOf(served.body, "measured")).toMatchObject({
    ...none,
    role: "prover",
    parts: { work: 0 },
  });
  expect(served.body.roles).toMatchObject([{ role: "prover", sessions: 1, usd: 0, top: [none] }]);
  expect(served.body.total).toMatchObject({
    sessions: 1,
    open_ms: 0,
    open_ms_unknown: sharedTime,
    hours: 0,
  });
  expect(served.body.cost).toMatchObject({ usd: 0, model_calls: 0 });
  expect(JSON.stringify(served.body)).not.toMatch(/HIDDEN/);
});

test("an open time that is not known keeps its own reason, never the reason of time left out", async () => {
  using model = provedMeasuredDay();
  withProject(model);
  labelTies(model, measured, [{ from: day.from + hour, to: day.from + 3 * hour }]);
  model.db.run(
    `INSERT INTO memberships (issue_key, host, session_id, title, role, started_at, ended_at, evidence)
     VALUES ('HIDDEN-4', ?, ?, NULL, 'helper', ?, ?, '["claim"]')`,
    [...measured, day.from + 2 * hour, day.from + 3 * hour]
  );
  // A tie on box-4, which has no span, so no published hour.
  labelTies(model, ["box-4", "pending"], [{ from: day.from, to: null }]);
  const served = await get(model, liveItem, { ...window, include: "sessions" });
  expect(served.status).toBe(200);
  expect(rowOf(served.body, "measured")).toMatchObject({
    open_ms: hour,
    open_ms_unknown: sharedTime,
  });
  expect(rowOf(served.body, "pending")).toMatchObject({ open_ms: null, open_ms_unknown: noHour });
  expect(served.body.total).toMatchObject({ open_ms: null, open_ms_unknown: noHour });
});

test("a label's session counts no model call, cost or tool call outside its ties", async () => {
  using model = provedMeasuredDay();
  withProject(model);
  // The label's one tie runs from 01:00 to 02:00; the session works from midnight.
  labelTies(model, measured, [{ from: day.from + hour, to: day.from + 2 * hour }]);
  model.db.run("INSERT INTO experiment_cost_points VALUES (?, ?, ?, '[[0,0.5]]')", [
    ...measured,
    day.from + hour,
  ]);
  // A charge and a tool call at midnight, before the tie.
  costHour(model, measured, day.from, 3);
  model.db.run("INSERT INTO experiment_cost_points VALUES (?, ?, ?, '[[0,3]]')", [
    ...measured,
    day.from,
  ]);
  toolHour(model, measured, day.from);
  const served = await get(model, liveItem, { ...window, include: "sessions" });
  expect(served.status).toBe(200);
  expect(served.body.cost).toMatchObject({ usd: 0.5, model_calls: 1 });
  expect(rowOf(served.body, "measured")).toMatchObject({
    usd: 0.5,
    model_calls: 1,
    tools: [{ class: "bash", ms: 1000, work_ms: null, starts: 1 }],
  });
  expect(served.body.total.tools).toEqual([{ class: "bash", ms: 1000, work_ms: null, starts: 1 }]);
  // The control: the launch's own row holds the session over its whole span, midnight included.
  const launched = await get(model, idItem, { ...window, include: "sessions" });
  expect(launched.body.cost).toMatchObject({ usd: 3.5, model_calls: 2 });
});

test("a label's session takes its issue from the labelled issue's tie, never from an unlabelled tie of the project", async () => {
  using model = experimentModel();
  withProject(model);
  model.db.run("INSERT INTO issues VALUES ('ACME-2', 'ACME', 'Labelled', 'todo')");
  // ACME-2 carries the label and ties the session as its builder; ACME-1, unlabelled, ties it too.
  model.db.run(
    `INSERT INTO memberships (issue_key, host, session_id, title, role, started_at, ended_at, evidence)
     VALUES ('ACME-1', 'box-1', 'measured', NULL, 'prover', ?1, NULL, '["title"]'),
       ('ACME-2', 'box-1', 'measured', NULL, 'builder', ?1, NULL, '["title"]')`,
    [day.from]
  );
  labelTies(model, measured, [{ issue: "ACME-2", role: "builder", from: day.from, to: null }]);
  const served = await get(model, liveItem, { ...window, include: "sessions" });
  expect(served.status).toBe(200);
  const row = rowOf(served.body, "measured") as unknown as { role: string; issue_key: string };
  expect([row.role, row.issue_key]).toEqual(["builder", "ACME-2"]);
});

test("a label's session takes its role and issue from its tie in the window, never from a tie of the label that ended before it", async () => {
  using model = experimentModel();
  withProject(model);
  model.db.run("INSERT INTO issues VALUES ('ACME-2', 'ACME', 'Labelled', 'todo')");
  // Both issues carry the label; ACME-1's tie, as an auditor, ended an hour before the window.
  labelTies(model, measured, [
    { issue: "ACME-1", role: "auditor", from: day.from - 3 * hour, to: day.from - hour },
    { issue: "ACME-2", role: "builder", from: day.from, to: null },
  ]);
  const served = await get(model, liveItem, { ...window, include: "sessions" });
  expect(served.status).toBe(200);
  const row = rowOf(served.body, "measured") as unknown as { role: string; issue_key: string };
  expect([row.role, row.issue_key]).toEqual(["builder", "ACME-2"]);
  expect(served.body.roles.map(({ role }: { role: string }) => role)).not.toContain("auditor");
});

test("the top-level item of an ID kept only from a repository's folder answers 200 with its sessions unknown and the reason, and an ID with no row at all is NOT_FOUND", async () => {
  using model = provedExperimentModel();
  const path = "/api/v2/activity/experiments/exp-b";
  const kept = await get(model, path, { ...window, include: "sessions" });
  const unmapped =
    "no session of the data set has this ID's launcher transcript path, and the pipeline gives no mapping yet of an earlier launch's repositories and agent hosts to its sessions";
  expect(kept.status).toBe(200);
  // The repository's row is evidence that the experiment exists, never a session of it.
  expect(kept.body.total).toMatchObject({
    sessions: null,
    sessions_unknown: unmapped,
    hours: null,
    hours_unknown: unmapped,
    open_ms: null,
    open_ms_unknown: unmapped,
    unmeasured: null,
    tools: [],
    tools_unknown: unmapped,
  });
  expect([kept.body.roles, kept.body.sessions]).toEqual([[], []]);
  expect(kept.body.cost).toMatchObject({
    usd: null,
    usd_unknown: unmapped,
    model_calls: null,
    calls_unknown: unmapped,
  });
  expect(kept.body.others).toMatchObject({
    sessions: null,
    sessions_unknown: unmapped,
    usd: null,
    usd_unknown: unmapped,
  });
  expect((await itemSchema(model)).safeParse(kept.body).success).toBe(true);
  const none = await get(model, "/api/v2/activity/experiments/exp-z", window);
  expect([none.status, none.body.code]).toEqual([404, "NOT_FOUND"]);
  model.db.run(
    `UPDATE experiment_memberships SET evidence = '["experiment_path"]' WHERE experiment_id = 'exp-b'`
  );
  const launched = await get(model, path, window);
  expect([launched.status, launched.body.total.sessions]).toEqual([200, 1]);
});

/** The collection's published schema, from the v2 document. */
async function collectionSchema(model: Model) {
  const document = await get(model, "/api/v2/openapi");
  return z.fromJSONSchema(
    document.body.paths["/api/v2/projects/{key}/activity/experiments"].get.responses["200"].content[
      "application/json"
    ].schema
  );
}

test("the collection over a window the model covers only in part sends total null with window_not_covered", async () => {
  using model = provedExperimentModel();
  withProject(model);
  const covered = await get(model, collectionPath, {
    from: "2026-12-26T00:00:00Z",
    to: "2026-12-26T12:00:00Z",
  });
  expect([covered.status, covered.body.total, covered.body.total_unknown]).toEqual([200, 2, null]);
  const partial = await get(model, collectionPath, {
    from: "2026-12-25T12:00:00Z",
    to: "2026-12-26T12:00:00Z",
  });
  expect([partial.status, partial.body.total, partial.body.total_unknown]).toEqual([
    200,
    null,
    {
      reason: "window_not_covered",
      detail: "The available window is 2026-12-26T00:00:00.000Z to 2026-12-26T12:00:00.000Z.",
    },
  ]);
  // The labels of the covered part are still listed, each with its count.
  expect(partial.body.items).toEqual(covered.body.items);
  expect(partial.body.window).toEqual({
    from: "2026-12-26T00:00:00.000Z",
    to: "2026-12-26T12:00:00.000Z",
  });
});

test("the collection over a window that runs past the model's end sends total null with window_not_covered", async () => {
  using model = provedExperimentModel();
  withProject(model);
  const covered = await get(model, collectionPath, {
    from: "2026-12-26T12:00:00Z",
    to: "2026-12-27T00:00:00Z",
  });
  expect([covered.status, covered.body.total, covered.body.total_unknown]).toEqual([200, 2, null]);
  const partial = await get(model, collectionPath, {
    from: "2026-12-26T12:00:00Z",
    to: "2026-12-27T12:00:00Z",
  });
  expect([partial.status, partial.body.total, partial.body.total_unknown]).toEqual([
    200,
    null,
    {
      reason: "window_not_covered",
      detail: "The available window is 2026-12-26T12:00:00.000Z to 2026-12-27T00:00:00.000Z.",
    },
  ]);
  expect(partial.body.items).toEqual(covered.body.items);
  expect(partial.body.window).toEqual({
    from: "2026-12-26T12:00:00.000Z",
    to: "2026-12-27T00:00:00.000Z",
  });
});

test("the collection leaves out a stored label whose ID names no experiment, and lists the rest", async () => {
  using model = provedExperimentModel();
  withProject(model);
  const before = await get(model, collectionPath, window);
  for (const id of ["bad_ID", "9lives", "a", `a${"b".repeat(30)}`])
    model.db.run(
      `INSERT INTO experiment_memberships VALUES (?, 'box-1', 'measured', NULL, 'prover', ?, NULL, '["issue_label"]')`,
      [`ACME/experiment:${id}`, day.from]
    );
  const after = await get(model, collectionPath, window);
  expect([after.status, after.body.total, after.body.items]).toEqual([
    200,
    before.body.total,
    before.body.items,
  ]);
  // The control: a stored label whose ID keeps the rule is listed.
  labelTies(model, measured, [{ from: day.from, to: null }], "ACME/experiment:exp-c");
  const listed = await get(model, collectionPath, window);
  expect(listed.body.total).toBe(before.body.total + 1);
  expect(listed.body.items).toContainEqual({
    label: "experiment:exp-c",
    experiment: "exp-c",
    sessions: 1,
    sessions_unknown: null,
  });
});

test("a listed collection item always names its experiment", async () => {
  using model = experimentModel();
  withProject(model);
  const served = await get(model, collectionPath, window);
  const schema = await collectionSchema(model);
  expect(schema.safeParse(served.body).success).toBe(true);
  const [first] = served.body.items;
  expect(
    schema.safeParse({ ...served.body, items: [{ ...first, experiment: null }] }).success
  ).toBe(false);
});

test("the collection lists a label with no tie in the window with a proved count of 0, as its item counts it", async () => {
  using model = provedExperimentModel();
  withProject(model);
  const before = await get(model, collectionPath, window);
  // The label's only tie ends an hour before the window.
  labelTies(
    model,
    ["box-9", "earlier"],
    [{ from: day.from - 2 * hour, to: day.from - hour }],
    "ACME/experiment:exp-c"
  );
  model.db.run("INSERT INTO session_spans VALUES ('box-9', 'earlier', ?, ?)", [
    day.from - 2 * hour,
    day.from - hour,
  ]);
  const item = await get(
    model,
    "/api/v2/projects/ACME/activity/experiments/experiment%3Aexp-c",
    window
  );
  expect([item.status, item.body.total.sessions, item.body.total.sessions_unknown]).toEqual([
    200,
    0,
    null,
  ]);
  const after = await get(model, collectionPath, window);
  expect([after.status, after.body.total, after.body.total_unknown]).toEqual([
    200,
    before.body.total + 1,
    null,
  ]);
  expect(after.body.items).toEqual([
    ...before.body.items,
    { label: "experiment:exp-c", experiment: "exp-c", sessions: 0, sessions_unknown: null },
  ]);
});

test.each([
  ["sessions being added", "partial", "New sessions wait for the next refresh.", ""],
  [
    "transcripts.sessions",
    "unknown",
    "Replica status unavailable. Results may be incomplete.",
    "transcripts.sessions. ",
  ],
])(
  "a notice of %p beside a label with no tie in the window leaves its count null with the notice on both routes, never 0",
  async (source, state, detail, prefix) => {
    using model = provedExperimentModel();
    withProject(model);
    // The label's only tie ends an hour before the window, so without the notice both routes
    // would count it 0.
    labelTies(
      model,
      ["box-9", "earlier"],
      [{ from: day.from - 2 * hour, to: day.from - hour }],
      "ACME/experiment:exp-c"
    );
    model.db.run("INSERT INTO session_spans VALUES ('box-9', 'earlier', ?, ?)", [
      day.from - 2 * hour,
      day.from - hour,
    ]);
    model.db.run("INSERT INTO coverage VALUES (?, NULL, NULL, ?, ?, NULL)", [
      source,
      state,
      detail,
    ]);
    const notice = `${prefix}${detail}`;
    const listed = await get(model, collectionPath, window);
    const item = await get(
      model,
      "/api/v2/projects/ACME/activity/experiments/experiment%3Aexp-c",
      window
    );
    expect(listed.status).toBe(200);
    expect(listed.body.items).toContainEqual({
      label: "experiment:exp-c",
      experiment: "exp-c",
      sessions: null,
      sessions_unknown: notice,
    });
    expect([item.status, item.body.total.sessions, item.body.total.sessions_unknown]).toEqual([
      200,
      null,
      notice,
    ]);
  }
);

test("the collection counts a label's tie whose session has no span in the window, as the item counts it", async () => {
  using model = provedExperimentModel();
  withProject(model);
  labelTies(model, ["box-1", "spanless"], [{ from: day.from, to: null }], "ACME/experiment:exp-c");
  const item = await get(
    model,
    "/api/v2/projects/ACME/activity/experiments/experiment%3Aexp-c",
    window
  );
  expect([item.status, item.body.total.sessions]).toEqual([200, 1]);
  const listed = await get(model, collectionPath, window);
  expect(listed.body.items).toContainEqual({
    label: "experiment:exp-c",
    experiment: "exp-c",
    sessions: 1,
    sessions_unknown: null,
  });
});

test("a project the store shows is found though no issue of it is in the model; a project with no evidence is PROJECT_NOT_FOUND", async () => {
  using model = provedExperimentModel();
  withProject(model);
  model.db.run("INSERT INTO visible_projects VALUES ('OTHER', 'OTHER-1')");
  const shown = await get(model, "/api/v2/projects/OTHER/activity/experiments", window);
  expect([shown.status, shown.body.items, shown.body.total]).toEqual([200, [], 0]);
  const label = await get(
    model,
    "/api/v2/projects/OTHER/activity/experiments/experiment%3Aexp-a",
    window
  );
  expect([label.status, label.body.code]).toEqual([404, "NOT_FOUND"]);
  // The control: a key with neither a shown project nor an issue.
  for (const path of [
    "/api/v2/projects/NOPE/activity/experiments",
    "/api/v2/projects/NOPE/activity/experiments/experiment%3Aexp-a",
  ]) {
    const missing = await get(model, path, window);
    expect([path, missing.status, missing.body.code]).toEqual([path, 404, "PROJECT_NOT_FOUND"]);
  }
});

test("the reader seam refuses an unknown project itself, over a covered window and one outside the model", async () => {
  using model = experimentModel();
  withProject(model);
  const page = { limit: 50, offset: 0 };
  for (const [from, to] of [
    [window.from, window.to],
    [outside.from, outside.to],
  ] as const) {
    const exact = decoded(from, to);
    expect(() => readCollectionFromExperimentReader(model, "NOPE", exact, page)).toThrow(
      expect.objectContaining({ code: "PROJECT_NOT_FOUND" })
    );
    expect(() =>
      readItemFromExperimentReader(
        model,
        {
          project: "NOPE",
          experiment: "forest-exp-a",
          label: "experiment:forest-exp-a",
          window: exact,
        },
        null
      )
    ).toThrow(expect.objectContaining({ code: "PROJECT_NOT_FOUND" }));
    // The control: the same reads of the project that exists are answered.
    expect(readCollectionFromExperimentReader(model, "ACME", exact, page).items).toBeArray();
  }
  for (const path of [collectionPath, itemPath.replace("ACME", "NOPE")]) {
    const refused = await get(model, path.replace("ACME", "NOPE"), outside);
    expect([path, refused.status, refused.body.code]).toEqual([path, 404, "PROJECT_NOT_FOUND"]);
  }
  const compared = await get(model, comparisonPath, {
    ...comparison,
    compare_experiment: "NOPE/experiment:forest-exp-a",
  });
  expect([compared.status, compared.body.code]).toEqual([404, "PROJECT_NOT_FOUND"]);
});

type OtherTie = { issue: string; claims?: readonly (readonly [number, number])[] };

/**
 * A session outside the experiment on `host`, open all day, tied to each issue of `ties` (by its
 * claim periods alone when it has some), with a bash call and `usd` of model cost in each hour of
 * `hours`.
 */
function otherSession(
  model: Model,
  [host, session]: readonly [string, string],
  ties: readonly OtherTie[],
  usd: number,
  hours: readonly number[] = [day.from + hour]
) {
  model.db.run(`INSERT INTO ${sessionSpans(model.db, "g")} VALUES (?, ?, ?, ?)`, [
    host,
    session,
    day.from,
    day.to,
  ]);
  for (const { issue, claims } of ties) {
    model.db.run(
      `INSERT INTO memberships (issue_key, host, session_id, title, role, started_at, ended_at, evidence)
       VALUES (?, ?, ?, NULL, 'helper', ?, NULL, ?)`,
      [issue, host, session, day.from, claims === undefined ? '["title"]' : '["claim"]']
    );
    for (const [from, to] of claims ?? [])
      model.db.run("INSERT INTO membership_claims VALUES (?, ?, ?, ?, ?)", [
        issue,
        host,
        session,
        from,
        to,
      ]);
  }
  for (const at of hours) {
    costHour(model, [host, session], at, usd);
    toolHour(model, [host, session], at);
  }
}

const toolWork = "session hours give no tool work by class";

test("others counts only the same hosts' sessions of the project's other issues, with their tool time and starts", async () => {
  using model = provedMeasuredDay();
  withProject(model);
  model.db.run("INSERT INTO issues VALUES ('ACME-9', 'ACME', 'Helper work', 'todo')");
  model.db.run("INSERT INTO issues VALUES ('OTHER-1', 'OTHER', 'Elsewhere', 'todo')");
  otherSession(model, ["box-1", "helper"], [{ issue: "ACME-9" }], 2);
  // Another project's session and an untied one, on the same host.
  otherSession(model, ["box-1", "stranger"], [{ issue: "OTHER-1" }], 5);
  otherSession(model, ["box-1", "untied"], [], 3);
  const served = await get(model, liveItem, window);
  expect(served.status).toBe(200);
  expect(served.body.others).toEqual({
    hosts: ["box-1"],
    sessions: 1,
    sessions_unknown: null,
    usd: 2,
    usd_unknown: null,
    tools: [{ class: "bash", ms: 1000, work_ms: null, starts: 1 }],
    tools_unknown: null,
    tools_work_unknown: toolWork,
  });
});

test("others takes the hosts of a label's ties whose hours are not published, and their sessions", async () => {
  using model = provedMeasuredDay();
  withProject(model);
  model.db.run("INSERT INTO issues VALUES ('ACME-9', 'ACME', 'Helper work', 'todo')");
  // The label's tie on box-4 has no span, so no published hour; box-4's calls are read.
  labelTies(model, ["box-4", "pending"], [{ from: day.from, to: null }]);
  model.db.run("INSERT INTO experiment_read_hosts VALUES ('box-4')");
  otherSession(model, ["box-4", "helper"], [{ issue: "ACME-9" }], 4);
  const served = await get(model, liveItem, window);
  expect(served.status).toBe(200);
  const { hosts, sessions, usd } = served.body.others;
  expect([hosts, sessions, usd]).toEqual([["box-1", "box-4"], 1, 4]);
});

test("others counts a session tied to two of the project's issues once", async () => {
  using model = provedMeasuredDay();
  withProject(model);
  model.db.run(
    "INSERT INTO issues VALUES ('ACME-8', 'ACME', 'One', 'todo'), ('ACME-9', 'ACME', 'Two', 'todo')"
  );
  otherSession(model, ["box-1", "helper"], [{ issue: "ACME-8" }, { issue: "ACME-9" }], 2);
  const served = await get(model, liveItem, window);
  const { sessions, usd, tools } = served.body.others;
  expect([sessions, usd, tools]).toEqual([
    1,
    2,
    [{ class: "bash", ms: 1000, work_ms: null, starts: 1 }],
  ]);
});

test("others counts a tie of the window as a session even when it gives no period in the window", async () => {
  using model = provedMeasuredDay();
  withProject(model);
  model.db.run(
    "INSERT INTO issues VALUES ('ACME-9', 'ACME', 'Helper work', 'todo'), ('OTHER-1', 'OTHER', 'Elsewhere', 'todo')"
  );
  model.db.run("UPDATE generation SET membership_claims_generation_id = id");
  otherSession(model, ["box-1", "helper"], [{ issue: "ACME-9" }], 2);
  // Its only claim ends before the window, so its tie gives no period in it.
  otherSession(model, ["box-1", "claimed"], [{ issue: "ACME-9", claims: [[0, day.from]] }], 0, []);
  const tie = (session: string, issue: string, from: number, to: number | null) =>
    model.db.run(
      `INSERT INTO memberships (issue_key, host, session_id, title, role, started_at, ended_at, evidence)
       VALUES (?, 'box-1', ?, NULL, 'helper', ?, ?, '["title"]')`,
      [issue, session, from, to]
    );
  // A session with no observed span; the controls: another project's, and one that ended before.
  tie("spanless", "ACME-9", day.from, null);
  tie("elsewhere", "OTHER-1", day.from, null);
  tie("earlier", "ACME-9", day.from - 2 * hour, day.from - hour);
  const served = await get(model, liveItem, window);
  expect(served.status).toBe(200);
  const { sessions, sessions_unknown, usd } = served.body.others;
  expect([sessions, sessions_unknown, usd]).toEqual([3, null, 2]);
});

test("others leave out the experiment's own session, also when it is tied to another issue of the project", async () => {
  using model = provedMeasuredDay();
  withProject(model);
  model.db.run("INSERT INTO issues VALUES ('ACME-9', 'ACME', 'Helper work', 'todo')");
  otherSession(model, ["box-1", "helper"], [{ issue: "ACME-9" }], 2);
  model.db.run(
    `INSERT INTO memberships (issue_key, host, session_id, title, role, started_at, ended_at, evidence)
     VALUES ('ACME-9', ?, ?, NULL, 'helper', ?, NULL, '["title"]')`,
    [...measured, day.from]
  );
  costHour(model, measured, day.from + 2 * hour, 3);
  const served = await get(model, liveItem, window);
  const { sessions, usd } = served.body.others;
  expect([sessions, usd]).toEqual([1, 2]);
});

test("others counts a session whose time is all shared with an issue not proved to be in the project, leaves the shared time out of its cost and tools, and gives a reason that names nothing of that issue", async () => {
  using model = provedMeasuredDay();
  withProject(model);
  model.db.run("INSERT INTO issues VALUES ('ACME-9', 'ACME', 'Helper work', 'todo')");
  model.db.run("UPDATE generation SET membership_claims_generation_id = id");
  // The helper's ACME-9 claim runs 01:00 to 03:00; a hidden issue's claim, 02:00 to 04:00.
  otherSession(
    model,
    ["box-1", "helper"],
    [
      { issue: "ACME-9", claims: [[day.from + hour, day.from + 3 * hour]] },
      { issue: "HIDDEN-4", claims: [[day.from + 2 * hour, day.from + 4 * hour]] },
    ],
    2,
    [day.from + hour, day.from + 2 * hour]
  );
  // A second session shares all its time with the hidden issue.
  otherSession(model, ["box-1", "shared"], [{ issue: "ACME-9" }, { issue: "HIDDEN-4" }], 7);
  const served = await get(model, liveItem, window);
  expect(served.status).toBe(200);
  const unattributed =
    "time the other sessions share with an issue that is not proved to be in this project is unattributed and not counted";
  expect(served.body.others).toEqual({
    hosts: ["box-1"],
    sessions: 2,
    sessions_unknown: unattributed,
    usd: 2,
    usd_unknown: unattributed,
    tools: [{ class: "bash", ms: 1000, work_ms: null, starts: 1 }],
    tools_unknown: unattributed,
    tools_work_unknown: toolWork,
  });
  expect(JSON.stringify(served.body)).not.toContain("HIDDEN");
  expect((await itemSchema(model)).safeParse(served.body).success).toBe(true);
});

test("the top-level item's others are the configured project's, and unknown with the reason while no project is set", async () => {
  using model = provedMeasuredDay();
  model.db.run("INSERT INTO issues VALUES ('ACME-9', 'ACME', 'Helper work', 'todo')");
  otherSession(model, ["box-1", "helper"], [{ issue: "ACME-9" }], 2);
  const configured = await withSettings({ ACTIVITY_EXPERIMENT_PROJECT: "ACME" }, () =>
    get(model, idItem, window)
  );
  expect([configured.body.others.sessions, configured.body.others.usd]).toEqual([1, 2]);
  const saved = process.env.ACTIVITY_EXPERIMENT_PROJECT;
  delete process.env.ACTIVITY_EXPERIMENT_PROJECT;
  try {
    const unset = await get(model, idItem, window);
    const reason =
      "ACTIVITY_EXPERIMENT_PROJECT names no project, so the sessions of the project's other issues are not known";
    const { sessions, sessions_unknown, usd, usd_unknown } = unset.body.others;
    expect([unset.status, sessions, sessions_unknown, usd, usd_unknown]).toEqual([
      200,
      null,
      reason,
      null,
      reason,
    ]);
  } finally {
    if (saved !== undefined) process.env.ACTIVITY_EXPERIMENT_PROJECT = saved;
  }
});

const noHour = "no hour of this session in the window is published in this data set";

test("a label's tie with no published hour in the window keeps its place, with null hours and calls and their reason, never 0", async () => {
  using model = provedMeasuredDay();
  withProject(model);
  const before = await get(model, liveItem, { ...window, include: "sessions" });
  expect([before.status, before.body.total.sessions, before.body.cost.model_calls]).toEqual([
    200, 1, 0,
  ]);
  // A tie whose session has no span, and a tie whose session's span ended before the window.
  labelTies(model, ["box-1", "spanless"], [{ from: day.from, to: null }]);
  labelTies(model, ["box-1", "ended"], [{ role: "reviewer", from: day.from - 2 * hour, to: null }]);
  model.db.run("INSERT INTO session_spans VALUES ('box-1', 'ended', ?, ?)", [
    day.from - 2 * hour,
    day.from - hour,
  ]);
  const served = await get(model, liveItem, { ...window, include: "sessions" });
  expect(served.status).toBe(200);
  expect(served.body.sessions.map(({ session_id }: { session_id: string }) => session_id)).toEqual([
    "ended",
    "measured",
    "spanless",
  ]);
  const facts = (row: Record<string, unknown> | undefined) => [
    row?.hours,
    row?.hours_unknown,
    row?.model_calls,
    row?.unpriced,
    row?.calls_unknown,
  ];
  for (const session of ["ended", "spanless"])
    expect([session, ...facts(rowOf(served.body, session))]).toEqual([
      session,
      null,
      noHour,
      null,
      null,
      noHour,
    ]);
  expect(facts(rowOf(served.body, "measured"))).toEqual([24, null, 0, 0, null]);
  expect(
    served.body.roles.map((role: Record<string, unknown>) => [
      role.role,
      role.sessions,
      ...facts(role),
    ])
  ).toEqual([
    ["prover", 2, null, noHour, null, null, noHour],
    ["reviewer", 1, null, noHour, null, null, noHour],
  ]);
  const { total, cost } = served.body;
  expect([total.sessions, total.hours, total.hours_unknown]).toEqual([3, null, noHour]);
  expect([cost.usd, cost.usd_unknown, cost.model_calls, cost.calls_unknown]).toEqual([
    null,
    noHour,
    null,
    noHour,
  ]);
  expect((await itemSchema(model)).safeParse(served.body).success).toBe(true);
});

test("a label's tie with no published hour counts in its role's and the total's unmeasured sessions, and leaves its role's cost unknown with the reason", async () => {
  using model = provedMeasuredDay();
  withProject(model);
  const before = await get(model, liveItem, window);
  // The tie's session has no span, and its work is not measured.
  labelTies(model, ["box-1", "spanless"], [{ from: day.from, to: null }]);
  model.db.run("INSERT INTO uncounted_work VALUES ('box-1', 'spanless', 'recovery_unavailable')");
  const served = await get(model, liveItem, window);
  expect(
    [before, served].map(({ status, body }) => [
      status,
      ...body.roles.map((role: Record<string, unknown>) => [
        role.role,
        role.sessions,
        role.unmeasured,
        role.usd === null,
        role.usd_unknown,
      ]),
      [body.total.sessions, body.total.unmeasured],
    ])
  ).toEqual([
    [200, ["prover", 1, 0, false, null], [1, 0]],
    [200, ["prover", 2, 1, true, noHour], [2, 1]],
  ]);
});

test("a proved item with no tie in the window counts 0 sessions, and sends its call counts null with the reason, though the calls were read", async () => {
  using model = provedMeasuredDay();
  withProject(model);
  labelTies(model, measured, [{ from: day.from - 2 * hour, to: day.from - hour }]);
  const served = await get(model, liveItem, window);
  expect(served.status).toBe(200);
  const noTie = "no session of the experiment is in the window";
  const { total, cost } = served.body;
  expect([total.sessions, total.sessions_unknown]).toEqual([0, null]);
  expect([cost.model_calls, cost.unpriced, cost.uncosted, cost.calls_unknown]).toEqual([
    null,
    null,
    null,
    noTie,
  ]);
  // The control: the launch's own row holds the session over the window, and its calls are read.
  const launched = await get(model, idItem, window);
  expect([
    launched.status,
    launched.body.cost.model_calls,
    launched.body.cost.calls_unknown,
  ]).toEqual([200, 0, null]);
});

/**
 * The model with one session, `measured`, open from 02:00 to 04:00 with no call row, and its
 * membership proved.
 */
function provedTwoQuietHours() {
  const model = provedExperimentModel();
  model.db.run("DELETE FROM experiment_memberships WHERE session_id <> 'measured'");
  model.db.run(
    `UPDATE ${sessionSpans(model.db, "g")} SET from_at = ?, to_at = ? WHERE session_id = 'measured'`,
    [day.from + 2 * hour, day.from + 4 * hour]
  );
  return model;
}

test("a session with no call row in hours the calls read covers sends 0 model calls", async () => {
  using model = provedTwoQuietHours();
  prepared(model, experimentSurface, "g", day.to);
  model.db.run("INSERT INTO experiment_call_snapshot VALUES ('g', ?)", [day.to]);
  const served = await get(model, idItem, { ...window, include: "sessions" });
  expect(served.status).toBe(200);
  const { cost, roles, sessions } = served.body;
  expect([sessions[0].hours, sessions[0].model_calls, sessions[0].calls_unknown]).toEqual([
    2,
    0,
    null,
  ]);
  expect([roles[0].model_calls, roles[0].unpriced, roles[0].calls_unknown]).toEqual([0, 0, null]);
  expect([cost.model_calls, cost.unpriced, cost.calls_unknown]).toEqual([0, 0, null]);
});

test("a session's hours outside what the calls read covers send null model calls with the read's reason, never 0", async () => {
  using model = provedTwoQuietHours();
  // The calls are read only through 01:00, before the session opens.
  prepared(model, experimentSurface, "g", day.from + hour);
  model.db.run("INSERT INTO experiment_call_snapshot VALUES ('g', ?)", [day.from + hour]);
  const served = await get(model, idItem, { ...window, include: "sessions" });
  expect(served.status).toBe(200);
  const reason =
    "Tool time and model cost are read only in part, from 26 Dec, 00:00 UTC to 26 Dec, 01:00 UTC, so they are not shown for this window.";
  const { cost, roles, sessions, total } = served.body;
  expect([total.hours, sessions[0].hours]).toEqual([2, 2]);
  expect([sessions[0].model_calls, sessions[0].unpriced, sessions[0].calls_unknown]).toEqual([
    null,
    null,
    reason,
  ]);
  expect([roles[0].model_calls, roles[0].unpriced, roles[0].calls_unknown]).toEqual([
    null,
    null,
    reason,
  ]);
  expect([cost.model_calls, cost.unpriced, cost.calls_unknown]).toEqual([null, null, reason]);
});

test("while the records of unmeasured work are not of this data set, each session count is null with a coded reason, and the hours, roles and session rows stay", async () => {
  using model = provedExperimentModel();
  withProject(model);
  const control = await get(model, liveItem, { ...window, include: "sessions" });
  expect([
    control.status,
    ...control.body.roles.map((role: Record<string, unknown>) => [
      role.role,
      role.sessions,
      role.sessions_unknown,
      role.unmeasured,
    ]),
  ]).toEqual([200, ["prover", 3, null, 1], ["reviewer", 1, null, 0]]);
  model.db.run("UPDATE generation SET uncounted_work_generation_id = NULL");
  const served = await get(model, liveItem, { ...window, include: "sessions" });
  expect(served.status).toBe(200);
  const detail = "the records of unmeasured work are not of this data set";
  const coded = { reason: "unmeasured_not_current", detail };
  expect(
    served.body.roles.map((role: Record<string, unknown>) => [
      role.role,
      role.sessions,
      role.sessions_unknown,
      role.unmeasured,
      role.hours,
    ])
  ).toEqual([
    ["prover", null, coded, null, 72],
    ["reviewer", null, coded, null, 24],
  ]);
  // The published hours do not depend on the records of unmeasured work.
  const { total } = served.body;
  expect([
    total.sessions,
    total.sessions_unknown,
    total.unmeasured,
    total.hours,
    total.hours_unknown,
  ]).toEqual([null, detail, null, 96, null]);
  // The rest of the read stands: each session row with its hours.
  expect(
    served.body.sessions.map(({ session_id, hours }: Record<string, unknown>) => [
      session_id,
      hours,
    ])
  ).toEqual([
    ["measured", 24],
    ["no-coverage", 24],
    ["uncounted", 24],
    ["unmeasured", 24],
  ]);
  // The schema's rule, which the route checks before it answers: an unknown unmeasured count
  // leaves the role's session count null.
  expect(experimentItemSchema.safeParse(served.body).success).toBe(true);
  const [prover, ...rest] = served.body.roles;
  const counted = {
    ...served.body,
    roles: [{ ...prover, sessions: 3, sessions_unknown: null }, ...rest],
  };
  expect(experimentItemSchema.safeParse(counted).success).toBe(false);
});

const labelMember = "ACME/experiment:forest-exp-a";
const topLevelItem = "/api/v2/activity/experiments/forest-exp-a";

test("partial readings send the run's reason as readings_unknown, and none once the record is read after the window", async () => {
  using model = provedExperimentModel();
  withProject(model);
  const lastRead = day.from + 20 * hour;
  recordStored(model, {
    experiment: labelMember,
    recordExperiment: "forest-exp-a",
    observedAt: lastRead,
    readings: [{ at: day.from + 6 * hour, step: 3, values: { "checked.points": 1 } }],
  });
  const source = readExperimentRecord(model.db, [labelMember], day.from, day.to, unlisted);
  const runReason = source.record.runs[0]?.reason ?? null;
  expect(runReason).toEqual(
    expect.stringContaining("so the window after that read is not read yet")
  );
  const served = await get(model, liveItem, window);
  expect(served.status).toBe(200);
  expect(experimentItemSchema.safeParse(served.body).success).toBe(true);
  expect(served.body.record.readings).toHaveLength(1);
  expect(served.body.record.reason).toBeNull();
  expect(served.body.record.readings_unknown).toBe(runReason);
  expect(served.body.sources.record.reason).toBe(source.source.reason);
  // The control: read after the window's end, the same reading is complete.
  recordStored(model, {
    experiment: labelMember,
    recordExperiment: "forest-exp-a",
    observedAt: day.to + hour,
  });
  const complete = await get(model, liveItem, window);
  expect(complete.body.record.readings_unknown).toBeNull();
  expect(complete.body.record.readings).toHaveLength(1);
});

test("an empty run name, run ID or repository reaches the answer as null, on the covered and the uncovered window", async () => {
  for (const [runId, runName, repository] of [
    ["", "", ""],
    [null, null, null],
  ] as const) {
    using model = provedExperimentModel();
    withProject(model);
    for (const experiment of [labelMember, "forest-exp-a"])
      recordStored(model, {
        experiment,
        recordExperiment: "forest-exp-a",
        runId,
        runName,
        repository,
        observedAt: Date.parse("2026-12-29T01:00:00Z"),
        readings: [
          { at: day.from + 6 * hour, step: 3, values: { "checked.points": 1 } },
          { at: Date.parse("2026-12-28T06:00:00Z"), step: 4, values: { "checked.points": 2 } },
        ],
      });
    // The control: the source gives the run as stored, so an empty text reaches the mapping.
    const [run] = readExperimentRecord(model.db, [labelMember], day.from, day.to, unlisted).record
      .runs;
    expect([run?.runId, run?.runName, run?.repository]).toEqual([runId, runName, repository]);
    for (const [path, at] of [
      [liveItem, window],
      [topLevelItem, outside],
    ] as const) {
      const served = await get(model, path, at);
      expect([path, served.status]).toEqual([path, 200]);
      expect(served.body.record).toMatchObject({ run_id: null, run_name: null, repository: null });
      expect(served.body.record.readings).toHaveLength(1);
    }
  }
});

test("a failed read with no good read before it sends its reason as record.reason and sources.record.reason", async () => {
  using model = provedExperimentModel();
  withProject(model);
  const missing = "MLflow is not configured: set ACTIVITY_MLFLOW_URL";
  recordStored(model, {
    experiment: labelMember,
    recordExperiment: "forest-exp-a",
    runId: null,
    runName: null,
    repository: null,
    observedAt: null,
    failedAt: day.to + hour,
    reason: missing,
    failure: "read",
  });
  const source = readExperimentRecord(model.db, [labelMember], day.from, day.to, unlisted);
  const served = await get(model, liveItem, window);
  expect(served.status).toBe(200);
  expect(served.body.record).toEqual({
    metrics: source.record.metrics,
    run_id: null,
    run_name: null,
    repository: null,
    readings: [],
    reason: source.record.runs[0]?.reason,
    readings_unknown: null,
  });
  expect(served.body.record.reason).toContain(missing);
  expect(served.body.sources.record).toEqual({
    observed_at: null,
    version: null,
    published_at: null,
    reason: source.source.reason,
  });
  expect(served.body.sources.record.reason).toContain(missing);
});

test("a window wholly outside the read model sends the record of the item's own member over that exact window, to the nanosecond", async () => {
  using model = experimentModel();
  withProject(model);
  const at = (text: string) => Date.parse(text);
  const readings = [
    { at: at("2026-12-27T23:00:00Z"), step: 1, values: { "checked.points": 1 } },
    { at: at("2026-12-28T00:00:00Z"), step: 2, values: { "checked.points": 2 } },
    { at: at("2026-12-28T06:00:00Z"), step: 3, values: { "checked.points": 3 } },
    { at: at("2026-12-29T00:00:00Z"), step: 4, values: { "checked.points": 4 } },
    { at: at("2026-12-29T00:30:00Z"), step: 5, values: { "checked.points": 5 } },
  ];
  for (const experiment of [labelMember, "forest-exp-a"])
    recordStored(model, {
      experiment,
      recordExperiment: "forest-exp-a",
      readings,
      observedAt: at("2026-12-29T01:00:00Z"),
    });
  const steps = async (path: string, from: string, to: string) => {
    const served = await get(model, path, { from, to });
    expect([path, from, to, served.status]).toEqual([path, from, to, 200]);
    expect(served.body.total.sessions).toBeNull();
    return {
      steps: served.body.record.readings.map((reading: { step: number }) => reading.step),
      version: served.body.sources.record.version,
      unknown: served.body.record.readings_unknown,
    };
  };
  for (const path of [liveItem, topLevelItem]) {
    expect(await steps(path, outside.from, outside.to)).toEqual({
      steps: [2, 3],
      version: "2026-12-28T06:00:00.000Z",
      unknown: null,
    });
    // Half a microsecond past each edge: the reading at the start is out, the one at the end in.
    expect(
      await steps(path, "2026-12-28T00:00:00.0000005Z", "2026-12-29T00:00:00.0000005Z")
    ).toEqual({ steps: [3, 4], version: "2026-12-29T00:00:00.000Z", unknown: null });
  }
  // Read inside the window: the readings say what they may miss.
  recordStored(model, {
    experiment: labelMember,
    recordExperiment: "forest-exp-a",
    observedAt: at("2026-12-28T12:00:00Z"),
  });
  const partial = await steps(liveItem, outside.from, outside.to);
  expect(partial.steps).toEqual([2, 3]);
  expect(partial.unknown).toEqual(expect.stringContaining("2026-12-28T12:00:00.000Z"));
});

test("an answer failure with no source reason gives the record's source the run's own reason", async () => {
  using model = provedExperimentModel();
  withProject(model);
  const noRun = "No run of the experiment has the ID.";
  recordStored(model, {
    experiment: labelMember,
    recordExperiment: "forest-exp-a",
    runId: null,
    runName: null,
    repository: null,
    observedAt: day.to + hour,
    reason: noRun,
    failure: "answer",
  });
  const source = readExperimentRecord(model.db, [labelMember], day.from, day.to, unlisted);
  // The control: the source itself gives no reason, so the run's reason must be the one sent.
  expect([source.source.reason, source.source.version]).toEqual([null, null]);
  const served = await get(model, liveItem, window);
  expect(served.status).toBe(200);
  expect(served.body.record.reason).toBe(source.record.runs[0]?.reason);
  expect(served.body.sources.record.reason).toBe(source.record.runs[0]?.reason);
  expect(served.body.sources.record.reason).toContain(noRun);
});

test("the item's record refuses a record of one experiment that gives no run or more than one", () => {
  using model = experimentModel();
  recordStored(model, {
    experiment: labelMember,
    recordExperiment: "forest-exp-a",
    readings: [{ at: day.from + hour, step: 1, values: { "checked.points": 1 } }],
    observedAt: day.to + hour,
  });
  const { record, proofs, source } = readExperimentRecord(
    model.db,
    [labelMember],
    day.from,
    day.to,
    unlisted
  );
  const [run] = record.runs;
  if (run === undefined) throw new Error("the stored record gave no run");
  // The control: one run answers, with its readings.
  expect(itemRecord(record, proofs, source).record.readings).toHaveLength(1);
  for (const runs of [[], [run, { ...run, runId: "a-second-run" }]])
    expect(() => itemRecord({ ...record, runs }, proofs, source)).toThrow(
      `The record of one experiment gave ${runs.length} runs.`
    );
});
