import { expect, test } from "bun:test";
import type { z } from "zod";
import {
  experimentCollectionSchema,
  type experimentItemSchema,
} from "../../../shared/experiment-api";
import { createHandler } from "../../http";
import { proveMembership } from "../../membership-coverage.fixture";
import type { Model } from "../../model";
import { modelCostUnverified, noToolHistory } from "./contract";
import { routes } from "./index";
import { mergeFactsSurface } from "./merges";
import {
  day,
  experimentModel,
  hour,
  measured,
  mergesRead,
  prepared,
  pullMerged,
  recordStored,
  workHour,
} from "./read.fixture";
import { comparisonReader } from "./v2";

/*
 * Each figure that sums, counts or ranks an experiment's sessions is null with one reason until
 * the store shows its membership records complete through the window's end. Each test reads the
 * model as production leaves it, with no such proof, and a control whose membership is proved
 * (`proveMembership`), so a figure the gate lets through, and one it holds back that does not
 * depend on membership, each fail a test here.
 */

const notProved =
  "the store does not yet show whether its records of which sessions belong to the experiment are complete, so a sum over its sessions could leave some out";
const window = { from: "2026-12-26T00:00:00Z", to: "2026-12-27T00:00:00Z" };
const collection = "/api/v2/projects/ACME/activity/experiments";
const item = "/api/v2/projects/ACME/activity/experiments/experiment%3Aforest-exp-a";
const label = "ACME/experiment:forest-exp-a";

/** The project ACME, with each launched experiment also its label, on the same sessions. */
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
}

/**
 * The label's one session, `measured`, with two hours of work, two pull requests merged in the
 * day, and a record in which the grader counts 2 more point theorems and 4 more proved functions
 * over the day, so that every figure of the proved control is known.
 */
function oneSession() {
  const model = experimentModel();
  model.db.run("DELETE FROM experiment_memberships WHERE session_id <> 'measured'");
  withProject(model);
  for (const start of [day.from + hour, day.from + 9 * hour]) workHour(model, measured, start);
  mergesRead(model);
  model.db.run("UPDATE experiment_merge_reads SET project = 'ACME'");
  prepared(model, mergeFactsSurface("ACME"), "g", day.to + hour);
  pullMerged(model, 1, day.from + 2 * hour);
  pullMerged(model, 2, day.from + 10 * hour);
  recordStored(model, {
    experiment: label,
    recordExperiment: "forest-exp-a",
    readings: (
      [
        [day.from - hour, 0],
        [day.from + 10 * hour, 2],
      ] as const
    ).map(([at, points], index) => ({
      at,
      step: index + 1,
      values: {
        "checked.points": points,
        "functions.proved": 2 * points,
        "functions.linked": 0,
        "functions.not_proved": 0,
        "functions.unmeasured": 0,
        "functions.judged": 1,
      },
    })),
  });
  return model;
}

async function get(model: Model, path: string, query: Record<string, string>) {
  const url = new URL(path, "http://activity.test");
  for (const [key, value] of Object.entries(query)) url.searchParams.append(key, value);
  const response = await createHandler(routes({ model }))(
    new Request(url, { headers: { "Tailscale-User-Login": "operator@example.com" } })
  );
  expect(response.status).toBe(200);
  return response.json();
}

/** The item of `oneSession` as production reads it, and as the proved control reads it. */
async function itemPair() {
  using model = oneSession();
  const unproved = await get(model, item, { ...window, include: "sessions" });
  proveMembership(model);
  const proved = await get(model, item, { ...window, include: "sessions" });
  return { unproved, proved };
}

type Role = z.output<typeof experimentItemSchema>["roles"][number];

const prover = (answer: { roles: Role[] }) =>
  answer.roles.find(({ role }) => role === "prover") as Role;

test("while membership is not proved, the item total's count, hours, time open and split are null with the reason; proved, they are known; its tools are unknown with no tool history either way", async () => {
  const { unproved, proved } = await itemPair();
  expect(unproved.total).toMatchObject({
    sessions: null,
    sessions_unknown: notProved,
    hours: null,
    hours_unknown: notProved,
    open_ms: null,
    open_ms_unknown: notProved,
    unmeasured: null,
    tools: [],
    tools_unknown: noToolHistory,
    tools_work_unknown: null,
    parts_may_include: [],
  });
  expect(Object.values(unproved.total.parts).every((ms) => ms === null)).toBe(true);
  expect(unproved.total.parts_unknown).toContainEqual({ part: "work", reason: notProved });
  expect(proved.total).toMatchObject({
    sessions: 1,
    sessions_unknown: null,
    hours: 24,
    open_ms: expect.any(Number),
    unmeasured: 0,
    tools: [],
    tools_unknown: noToolHistory,
  });
  expect(proved.total.parts.work).toEqual(expect.any(Number));
});

test("while membership is not proved, each role's count, hours and split are null with the reason; proved, they are known; its tools are unknown with no tool history either way", async () => {
  const { unproved, proved } = await itemPair();
  const role = prover(unproved);
  expect(role).toMatchObject({
    sessions: null,
    sessions_unknown: { reason: "membership_not_proved", detail: notProved },
    hours: null,
    hours_unknown: notProved,
    unmeasured: null,
    states: {},
    tools: [],
    tools_unknown: noToolHistory,
    tools_work_unknown: null,
  });
  expect(role.parts.work).toBeNull();
  expect(role.parts_unknown).toContainEqual({ part: "work", reason: notProved });
  expect(prover(proved)).toMatchObject({
    sessions: 1,
    sessions_unknown: null,
    hours: 24,
    unmeasured: 0,
    tools: [],
    tools_unknown: noToolHistory,
  });
  expect(prover(proved).parts.work).toEqual(expect.any(Number));
});

test("each role's cost and model calls are null with the cost reason, whether membership is proved or not", async () => {
  const { unproved, proved } = await itemPair();
  const unknown = {
    usd: null,
    usd_unknown: modelCostUnverified,
    model_calls: null,
    unpriced: null,
    calls_unknown: modelCostUnverified,
  };
  expect(prover(unproved)).toMatchObject(unknown);
  expect(prover(proved)).toMatchObject(unknown);
});

test("the item's cost and model calls are null with the cost reason, whether membership is proved or not", async () => {
  const { unproved, proved } = await itemPair();
  const unknown = {
    usd: null,
    usd_unknown: modelCostUnverified,
    model_calls: null,
    unpriced: null,
    uncosted: null,
    calls_unknown: modelCostUnverified,
  };
  expect(unproved.cost).toEqual(unknown);
  expect(proved.cost).toEqual(unknown);
});

test("the other sessions' hosts, count, cost and tools are unknown with their reasons, whether membership is proved or not", async () => {
  const { unproved, proved } = await itemPair();
  const unknown = {
    hosts: [],
    sessions: null,
    sessions_unknown: noToolHistory,
    usd: null,
    usd_unknown: modelCostUnverified,
    tools: [],
    tools_unknown: noToolHistory,
    tools_work_unknown: null,
  };
  expect(unproved.others).toEqual(unknown);
  expect(proved.others).toEqual(unknown);
});

test("while membership is not proved, each role's top sessions are not ranked, with the reason in top_unknown; proved, they are", async () => {
  const { unproved, proved } = await itemPair();
  expect(prover(unproved)).toMatchObject({ top: [], top_unknown: notProved });
  expect(prover(proved)).toMatchObject({
    top: [expect.objectContaining({ session_id: "measured" })],
    top_unknown: null,
  });
});

test("while membership is not proved, per_proof's work is null with the reason beside each known grader count; proved, it is known; its cost is null with the cost reason either way", async () => {
  const { unproved, proved } = await itemPair();
  // No grade listing is read here, so each count keeps the reason that none checks its pushes, and
  // per_proof carries it beside each number.
  const unchecked = proved.proofs.points.reason;
  expect(unchecked).toContain("the CI grades do not name the window's pushes");
  const beside = `${notProved}; ${unchecked}`;
  const cost = { usd: null, usd_reason: `${modelCostUnverified.replace(/\.$/, "")}; ${unchecked}` };
  const unknown = { work_ms: null, work_ms_reason: beside, ...cost };
  expect(unproved.per_proof).toEqual({
    points: { ...unknown, added: 2 },
    functions: { ...unknown, added: 4 },
  });
  const known = { work_ms: expect.any(Number), work_ms_reason: unchecked, ...cost };
  expect(proved.per_proof).toMatchObject({
    points: { ...known, added: 2 },
    functions: { ...known, added: 4 },
  });
});

test("while membership is not proved, the session rows, merged pull requests, grader counts, grades, sources and the other sessions' hosts are the proved control's", async () => {
  const { unproved, proved } = await itemPair();
  const kept = (answer: Record<string, unknown> & { others: { hosts: string[] } }) => ({
    sessions: answer.sessions,
    merged_pulls: answer.merged_pulls,
    proofs: answer.proofs,
    grades: answer.grades,
    sources: answer.sources,
    hosts: answer.others.hosts,
  });
  expect(kept(unproved)).toEqual(kept(proved));
  // Each kept figure holds a known value, so a gate that nulled one would show.
  expect(unproved.sessions).toMatchObject([
    {
      session_id: "measured",
      hours: 24,
      usd: null,
      usd_unknown: modelCostUnverified,
      tools: [],
      tools_unknown: noToolHistory,
    },
  ]);
  expect(unproved.sessions[0].parts.work).toEqual(expect.any(Number));
  expect(unproved.merged_pulls).toMatchObject({ merges: 2, reason: null });
  const unchecked = expect.stringContaining("the CI grades do not name the window's pushes");
  expect(unproved.proofs).toMatchObject({
    points: { added: 2, reason: unchecked },
    functions: { added: 4, reason: unchecked },
  });
  expect(unproved.grades).toEqual({
    measures: [],
    reason: "the selected experiment's scoped grades have not been read",
  });
  expect(unproved.sources.sessions.published_at).toEqual(expect.any(String));
});

test("membership proved 1 ms short of the window's end leaves every count null with the reason; proved through the end, it is known", async () => {
  using model = oneSession();
  proveMembership(model, day.to - 1);
  const short = await get(model, item, window);
  expect(short.total).toMatchObject({ sessions: null, sessions_unknown: notProved });
  proveMembership(model, day.to);
  const whole = await get(model, item, window);
  expect(whole.total).toMatchObject({ sessions: 1, sessions_unknown: null });
});

test("while membership is not proved, the reason names each of the item's hosts whose transcripts are not loaded to the window's end, with the times", async () => {
  using model = experimentModel();
  withProject(model);
  model.db.run(
    "UPDATE coverage SET state = 'partial', through = ?, complete_through = NULL WHERE source = 'transcripts' AND host = 'box-1'",
    [day.from + 19 * hour]
  );
  model.db.run("INSERT INTO transcript_holds VALUES ('box-1', ?)", [day.from + 20 * hour]);
  model.db.run(
    "UPDATE coverage SET state = 'unknown', through = NULL, complete_through = NULL WHERE source = 'transcripts' AND host = 'box-2'"
  );
  const answer = await get(model, item, window);
  const named = `${notProved}; sessions could be missing from these hosts, whose transcripts are not loaded to the window's end: box-1 (held since 26 Dec, 20:00 UTC; last committed load 26 Dec, 19:00 UTC), box-2 (no committed load)`;
  expect(answer.total.hours_unknown).toBe(named);
  expect(prover(answer).top_unknown).toBe(named);
  // A host with no load record at all is named as such.
  model.db.run("DELETE FROM coverage WHERE source = 'transcripts' AND host = 'box-2'");
  const unrecorded = await get(model, item, window);
  expect(unrecorded.total.hours_unknown).toEndWith("box-2 (no load record)");
});

test("membership proved for one of the experiment's two sources leaves every count null with the reason, whether the other is unknown or has no record", async () => {
  using model = oneSession();
  proveMembership(model, day.to, ["memberships"]);
  const unknown = await get(model, item, window);
  expect(unknown.total).toMatchObject({ sessions: null, sessions_unknown: notProved });
  model.db.run("DELETE FROM coverage WHERE source = 'experiment membership'");
  const unrecorded = await get(model, item, window);
  expect(unrecorded.total).toMatchObject({ sessions: null, sessions_unknown: notProved });
});

test("the top-level item counts a session that only a pod's span tag names, and does not call the ID unlaunched", async () => {
  using model = oneSession();
  proveMembership(model);
  // A pod's span names the launch of one more session, which no transcript path holds.
  model.db.run(
    `INSERT INTO experiment_memberships
       (experiment_id, host, session_id, title, role, started_at, ended_at, evidence)
     VALUES ('forest-exp-a', 'box-1', 'span-only', NULL, 'prover', ?, ?, '["experiment_tag"]')`,
    [day.from + hour, day.from + 2 * hour]
  );
  model.db.run("INSERT INTO session_spans VALUES ('box-1', 'span-only', ?, ?)", [
    day.from + hour,
    day.from + 2 * hour,
  ]);
  const answer = await get(model, "/api/v2/activity/experiments/forest-exp-a", {
    ...window,
    include: "sessions",
  });
  expect(answer.total.sessions_unknown).toBe(null);
  expect(answer.total.sessions).toBe(2);
  expect(
    answer.sessions.map(({ session_id }: { session_id: string }) => session_id).sort()
  ).toEqual(["measured", "span-only"]);
});

test("while membership is not proved, the collection's counts and total are null with the reason, and it is ordered by label; proved, by sessions", async () => {
  using model = experimentModel();
  withProject(model);
  const unproved = await get(model, collection, window);
  expect(unproved).toMatchObject({
    items: [
      { label: "experiment:exp-b", sessions: null, sessions_unknown: notProved },
      { label: "experiment:forest-exp-a", sessions: null, sessions_unknown: notProved },
    ],
    total: null,
    total_unknown: { reason: "membership_not_proved", detail: notProved },
  });
  proveMembership(model);
  const proved = await get(model, collection, window);
  expect(proved).toMatchObject({
    items: [
      { label: "experiment:forest-exp-a", sessions: 4, sessions_unknown: null },
      { label: "experiment:exp-b", sessions: 1, sessions_unknown: null },
    ],
    total: 2,
    total_unknown: null,
  });
});

test("while membership is not proved, a label with no session in the window has a null count with the reason, never 0; proved, it counts 0", async () => {
  using model = experimentModel();
  withProject(model);
  // ACME-1 labels exp-c on one session, whose tie ended an hour before the window, so the
  // reader counts the label 0.
  const ended = [day.from - 2 * hour, day.from - hour];
  model.db.run(
    "INSERT INTO experiment_label_ties VALUES ('ACME/experiment:exp-c', 'ACME-1', 'box-1', 'earlier', 'prover', ?, ?)",
    ended
  );
  model.db.run(
    `INSERT INTO experiment_memberships VALUES ('ACME/experiment:exp-c', 'box-1', 'earlier', NULL, 'prover', ?, ?, '["issue_label"]')`,
    ended
  );
  const unproved = experimentCollectionSchema.parse(await get(model, collection, window));
  proveMembership(model);
  const proved = experimentCollectionSchema.parse(await get(model, collection, window));
  expect(unproved.items).toContainEqual({
    label: "experiment:exp-c",
    experiment: "exp-c",
    sessions: null,
    sessions_unknown: notProved,
  });
  expect(proved.items).toContainEqual({
    label: "experiment:exp-c",
    experiment: "exp-c",
    sessions: 0,
    sessions_unknown: null,
  });
});

test("while membership is not proved, the window's issue samples of each part carry the reason; proved, they carry another", async () => {
  using model = oneSession();
  const read = (into: Model) =>
    comparisonReader(into as never)(label, day.from, day.from + 4 * hour);
  const unproved = await read(model);
  expect(unproved.issues?.["part_share:work"]).toEqual({ reason: notProved });
  proveMembership(model);
  const proved = await read(model);
  expect(proved.issues?.["part_share:work"]).not.toEqual({ reason: notProved });
});
