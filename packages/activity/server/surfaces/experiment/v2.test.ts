import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { z } from "zod";
import { workTimeClassification } from "../../../shared/timeline";
import { createHandler } from "../../http";
import type { Model } from "../../model";
import type { SurfaceDependencies } from "../../surface-modules";
import { exactWindow } from "../../v2-query";
import { routes } from "./index";
import {
  costHour,
  day,
  experimentModel,
  hour,
  measured,
  prepared,
  read as readExperimentItem,
  sessionOf,
  toolHour,
  workHour,
} from "./read.fixture";
import { experimentSurface } from "./storage";
import { listTotal } from "./v2";
import { type Known, perProof, publishedHours, sentUsd } from "./v2-item";

const caller = { "Tailscale-User-Login": "operator@example.com" };
const window = { from: "2026-12-26T00:00:00Z", to: "2026-12-27T00:00:00Z" };
const collectionPath = "/api/v2/projects/ACME/activity/experiments";
const itemPath = "/api/v2/projects/ACME/activity/experiments/experiment%3Aexp-a";
const comparisonPath = "/api/v2/activity/experiment-comparison";

function withProject(model: Model) {
  model.db.run(
    "INSERT INTO issues (issue_key, project, title, status) VALUES ('ACME-1', 'ACME', 'An issue', 'todo')"
  );
  return model;
}

async function get(model: Model, path: string, query: Record<string, string | string[]> = {}) {
  const url = new URL(path, "http://activity.test");
  for (const [key, values] of Object.entries(query))
    for (const value of [values].flat()) url.searchParams.append(key, value);
  const response = await createHandler(routes({ model } as unknown as SurfaceDependencies))(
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

test("per_proof divides the sent work and the sent cost by the delivered proofs", () => {
  expect(perProof(known(1_001), known(0.123457), known(2))).toEqual({
    work_ms: 500,
    work_ms_reason: null,
    usd: 0.061729,
    usd_reason: null,
    proofs: 2,
  });
  expect(perProof(known(9), known(0.000001), known(3))).toMatchObject({ work_ms: 3, usd: 0 });
  // 0.000249 / 2 is 0.0001245, which a binary quotient rounds down to 0.000124.
  expect(perProof(known(1), known(0.000249), known(2))).toMatchObject({ usd: 0.000125 });
});

test("per_proof is null with the count's reason before a total's, and with the total's alone", () => {
  const noProof = "no delivered proof in the window";
  expect(perProof(unknown("work not read"), known(1), known(0))).toEqual({
    work_ms: null,
    work_ms_reason: noProof,
    usd: null,
    usd_reason: noProof,
    proofs: 0,
  });
  expect(perProof(known(10), known(1), unknown("merges not covered"))).toEqual({
    work_ms: null,
    work_ms_reason: "merges not covered",
    usd: null,
    usd_reason: "merges not covered",
    proofs: null,
  });
  expect(perProof(unknown("work not read"), unknown("calls not read"), known(4))).toEqual({
    work_ms: null,
    work_ms_reason: "work not read",
    usd: null,
    usd_reason: "calls not read",
    proofs: 4,
  });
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
  using model = experimentModel();
  withProject(model);
  model.db.run(
    "INSERT INTO coverage VALUES ('sessions being added', NULL, NULL, 'partial', 'New sessions wait for the next refresh.', NULL)"
  );
  const served = await get(model, collectionPath, window);
  expect(served.status).toBe(200);
  expect(served.body.items).toEqual([
    {
      label: "experiment:linux-exp-a",
      experiment: "linux-exp-a",
      sessions: null,
      sessions_unknown: "New sessions wait for the next refresh.",
    },
    {
      label: "experiment:linux-exp-b",
      experiment: "linux-exp-b",
      sessions: null,
      sessions_unknown: "New sessions wait for the next refresh.",
    },
  ]);
});

test("the collection lists each experiment of the window under its label, as the schema publishes it", async () => {
  using model = experimentModel();
  withProject(model);
  const served = await get(model, collectionPath, { ...window, limit: "1", offset: "1" });
  expect(served).toEqual({
    status: 200,
    body: {
      items: [
        {
          label: "experiment:linux-exp-b",
          experiment: "linux-exp-b",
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

test("total is null with unverified_candidate beside zero confirmed experiments, never 0", () => {
  const candidate = { membershipRefused: null, unverifiedCandidates: ["experiment:exp-b"] };
  expect(listTotal(0, candidate)).toEqual({
    total: null,
    total_unknown: {
      reason: "unverified_candidate",
      detail: "experiment:exp-b is linked to the project and not verified.",
    },
  });
  expect(listTotal(2, { ...candidate, membershipRefused: "the replica refused the read" })).toEqual(
    {
      total: null,
      total_unknown: { reason: "membership_refused", detail: "the replica refused the read" },
    }
  );
  expect(listTotal(0, { membershipRefused: null, unverifiedCandidates: [] })).toEqual({
    total: 0,
    total_unknown: null,
  });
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
])("the label route reads the label %p by LINUX-3995's rule", async (label, status) => {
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

test("include takes sessions and no other value", async () => {
  using model = experimentModel();
  withProject(model);
  const refused = await get(model, itemPath, { ...window, include: "roles" });
  expect([refused.status, refused.body.code]).toEqual([400, "INVALID_QUERY"]);
  const accepted = await get(model, itemPath, { ...window, include: "sessions" });
  expect(accepted.body.code).not.toBe("INVALID_QUERY");
});

test("an experiment with no membership in the data set is NOT_FOUND; one with no session in the window answers 200 with null counts", async () => {
  using model = experimentModel();
  withProject(model);
  const missing = await get(model, itemPath, window);
  expect([missing.status, missing.body.code]).toEqual([404, "NOT_FOUND"]);
  model.db.run(
    "INSERT INTO experiment_memberships VALUES ('exp-a', 'box-9', 'earlier', NULL, 'prover', ?, ?, 'experiment_path')",
    [day.from - 2 * hour, day.from - hour]
  );
  const quiet = await get(model, itemPath, window);
  expect(quiet.status).toBe(200);
  expect([quiet.body.total.sessions, quiet.body.total.sessions_unknown]).toEqual([
    null,
    "no session of the experiment is in the window",
  ]);
});

const comparison = {
  experiment: "ACME/experiment:exp-a",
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

test("the comparison answers UNAVAILABLE while its module is not merged, and refuses session", async () => {
  using model = experimentModel();
  withProject(model);
  const valid = await get(model, comparisonPath, {
    ...comparison,
    change_at: "2026-12-26T08:00:00Z",
  });
  expect([valid.status, valid.body.code, valid.body.detail]).toEqual([
    503,
    "UNAVAILABLE",
    "the comparison module (T3's server/compare/) is not merged into this server yet",
  ]);
  const refused = await get(model, comparisonPath, { ...comparison, session: "abc" });
  expect([refused.status, refused.body.code]).toEqual([400, "QUERY_KEY_UNKNOWN"]);
  const missing = await get(model, comparisonPath, {
    ...comparison,
    experiment: "NOPE/experiment:exp-a",
  });
  expect([missing.status, missing.body.code]).toEqual([404, "PROJECT_NOT_FOUND"]);
});

const liveItem = "/api/v2/projects/ACME/activity/experiments/experiment%3Alinux-exp-a";

async function itemSchema(model: Model) {
  const document = await get(model, "/api/v2/openapi");
  return z.fromJSONSchema(
    document.body.paths["/api/v2/projects/{key}/activity/experiments/{label}"].get.responses["200"]
      .content["application/json"].schema
  );
}

test("the label item answers from the experiment reader, valid against the v2 document's schema", async () => {
  using model = experimentModel();
  withProject(model);
  const served = await get(model, liveItem, window);
  expect(served.status).toBe(200);
  const schema = await itemSchema(model);
  expect(schema.safeParse(served.body).success).toBe(true);
  expect(schema.safeParse({ ...served.body, experiment: 7 }).success).toBe(false);
  expect(served.body).toMatchObject({
    experiment: "linux-exp-a",
    label: "experiment:linux-exp-a",
    window: { from: "2026-12-26T00:00:00.000Z", to: "2026-12-27T00:00:00.000Z" },
    record: null,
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
  using model = experimentModel();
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
  using model = experimentModel();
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

test("work, states and tool time keep each nanosecond a window bound cuts, in the session, its role and the total", async () => {
  using model = experimentModel();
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
  db.run("INSERT INTO experiment_tool_hours VALUES (?, ?, ?, 'first', 1000, 1)", [
    ...measured,
    day.from,
  ]);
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
  // The failing branch, run on purpose: a scratch model that holds the table.
  using scratch = experimentModel();
  scratch.db.run("CREATE TABLE session_cut_notes (host TEXT, session_id TEXT)");
  expect(cutNoteVerdict(scratch.db, "SELECT host FROM session_spans")).toBe(cutNotesUnread);
  expect(cutNoteVerdict(scratch.db, "SELECT host FROM session_cut_notes")).toBe(cutNotesRead);
  scratch.db.run("DROP TABLE session_cut_notes");
  expect(cutNoteVerdict(scratch.db, seam)).toBe(noCutNotes);
  // The read model that the production migrations build.
  using model = experimentModel();
  expect(cutNoteVerdict(model.db, seam)).toBeOneOf([noCutNotes, cutNotesRead]);
});
