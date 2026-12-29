import { expect, test } from "bun:test";
import { z } from "zod";
import { createHandler } from "../../http";
import type { Model } from "../../model";
import type { SurfaceDependencies } from "../../surface-modules";
import { exactWindow } from "../../v2-query";
import { routes } from "./index";
import { experimentModel } from "./read.fixture";
import { type Known, perProof, publishedHours, sentUsd } from "./v2";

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
