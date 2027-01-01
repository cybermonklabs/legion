import { describe, expect, test } from "bun:test";

import {
  countsUnder,
  PRIVATE_STAND_IN,
  seedPlan,
  standInProjects,
  withPrivateDocument,
} from "./plan";
import { linkCounts, linkSources } from "./production";
import { ISSUE, PRODUCTION } from "./production-shapes";
import { held, made, preview, seen, stand, useStubPreview } from "./stub-preview";
import { waitUntilPrivate } from "./tuples";
import { createdSpec, createStandIn, ensureProjects, Preview, writePlan } from "./writes";

useStubPreview();

describe("the seeder's writes to a stand-in preview", () => {
  test("makes each stand-in project the preview lacks, the private one among them", async () => {
    await ensureProjects(stand(), ["ACME", PRIVATE_STAND_IN, "BETA", "-"]);
    expect(seen.map(({ body, method, path }) => [method, path, body?.key])).toEqual([
      ["GET", "/api/v2/projects?limit=200&offset=0", undefined],
      ["POST", "/api/v1/projects", PRIVATE_STAND_IN],
      ["POST", "/api/v1/projects", "BETA"],
    ]);
  });

  test("finds a project the preview holds past the first page of its list", async () => {
    held.projects = [...Array.from({ length: 200 }, (_, index) => `A${index}`), "BETA"];
    await ensureProjects(stand(), ["BETA", "GAMMA"]);
    expect(seen.map(({ body, method, path }) => [method, path, body?.key])).toEqual([
      ["GET", "/api/v2/projects?limit=200&offset=0", undefined],
      ["GET", "/api/v2/projects?limit=200&offset=199", undefined],
      ["POST", "/api/v1/projects", "GAMMA"],
    ]);
  });

  test("writes each source through the API as its person: the issue's own on the stand-in, every other on an issue of its stand-in project", async () => {
    const map = standInProjects("PRODA", { PRODA: 10, PRODB: 1 });
    const sources = linkSources(PRODUCTION, ISSUE).map((source) => ({
      ...source,
      project: map[source.project] ?? source.project,
    }));
    const plan = seedPlan(sources, countsUnder(linkCounts(PRODUCTION), map), {}, (source) =>
      source.document === undefined ? 0 : 3
    );
    const sourceIssues: Record<string, string> = {
      ACME: "ACME-90",
      [PRIVATE_STAND_IN]: "ACMEPRIV-1",
    };
    const seeding = await writePlan(
      stand(),
      "ACME-12",
      plan,
      async (project) => sourceIssues[project] ?? "missing",
      "20261218T120000Z"
    );
    expect(seeding.refusals).toEqual([]);
    expect(seeding.unwritten).toEqual([]);
    expect(seen.every((request) => request.cookie === "dsession=seeder")).toBe(true);
    expect(seen.map(({ method, path }) => `${method} ${path}`)).toEqual([
      "POST /api/v1/issues",
      "POST /api/v1/issues/ACME-90/comments",
      "POST /api/v1/issues/ACMEPRIV-1/artifacts",
      "POST /api/v1/issues/ACME-12/artifacts",
      "POST /api/v1/issues",
      "POST /api/v1/issues/ACME-90/messages",
      "POST /api/v1/issues/ACME-12/artifacts",
      "POST /api/v1/issues/ACME-90/asks",
      "POST /api/v1/issues/ACME-90/artifacts",
      "POST /api/v1/issues/ACME-12/comments",
    ]);
    expect(seen[0]?.body).toMatchObject({ blocked_by: ["ACME-12"], project: "ACME" });
    expect(String(seen[3]?.body?.content).split("\n\n")).toEqual([
      "Link 1: dispatch://ACME-12",
      "Seeded paragraph 1, which names no issue.",
      "Seeded paragraph 2, which names no issue.",
    ]);
    expect(seen[4]?.body).toMatchObject({ parent: "ACME-12", project: "ACME" });
    expect(JSON.stringify(seen)).not.toMatch(/PRODA|PRODB/u);
  });

  test("writes the private stand-in project's own document on that project's issue, its one block a link to the stand-in", async () => {
    const { counts, sources } = withPrivateDocument([], {});
    const seeding = await writePlan(
      stand(),
      "ACME-12",
      seedPlan(sources, counts, {}),
      async (project) => (project === PRIVATE_STAND_IN ? "ACMEPRIV-1" : "missing"),
      "20261218T120000Z"
    );
    expect(seen.map(({ body, method, path }) => [method, path, body?.content])).toEqual([
      ["POST", "/api/v1/issues/ACMEPRIV-1/artifacts", "Link 1: dispatch://ACME-12"],
    ]);
    expect(seeding.written).toEqual([{ links: { "document block": 1 }, on: "ACMEPRIV-1" }]);
  });

  test("makes a new stand-in whose spec holds as many blocks as production's spec, none of them a link", async () => {
    const standIn = await createStandIn(stand(), 1, 3);
    expect(seen.map(({ method, path }) => `${method} ${path}`)).toEqual(["POST /api/v1/issues"]);
    expect(standIn).toBe(`ACME-${made}`);
    const { spec, ...rest } = seen[0]?.body ?? {};
    expect(rest).toEqual({
      force: true,
      project: "ACME",
      title: "Stand-in issue 2 of the seeded preview",
    });
    expect(String(spec).split("\n\n")).toEqual([
      "Seeded paragraph 1, which names no issue.",
      "Seeded paragraph 2, which names no issue.",
      "Seeded paragraph 3, which names no issue.",
    ]);
  });

  test("writes a lens on the stand-in for each part_of link from a lens, of the first kind the preview's catalogue holds", async () => {
    const seeding = await writePlan(
      stand(),
      "ACME-12",
      [
        {
          blocks: 0,
          document: undefined,
          key: "dispatch://PRODA-481/lens/l-1",
          links: { "part_of from lens": 2 },
          newest: "2026-11-30T10:00:00Z",
          own: true,
          production: { "part_of from lens": 2 },
          project: "ACME",
        },
      ],
      async () => "ACME-90",
      "20261219T030000Z"
    );
    expect(seeding).toEqual({
      refusals: [],
      unwritten: [],
      written: [
        { links: { "part_of from lens": 1 }, on: "ACME-12" },
        { links: { "part_of from lens": 1 }, on: "ACME-12" },
      ],
    });
    expect(seen.map(({ method, path }) => `${method} ${path}`)).toEqual([
      "GET /api/v2/lens-kinds",
      "POST /api/v1/issues/ACME-12/lenses",
      "POST /api/v1/issues/ACME-12/lenses",
    ]);
    expect(seen[1]?.body).toEqual({
      kind: "best-practice",
      on: "dispatch://ACME-12",
      verdict: "A seeded lens on the stand-in.",
    });
  });

  test("waits until the reader is refused the private stand-in project's first spec, and says so when it never is", async () => {
    const answers = [200, 200, 404];
    let clock = 0;
    const slept: number[] = [];
    await waitUntilPrivate({
      intervalMs: 10_000,
      now: () => clock,
      sleep: async (ms) => {
        slept.push(ms);
        clock += ms;
      },
      status: async () => answers.shift() ?? 0,
      timeoutMs: 300_000,
      what: "the reader's read",
    });
    expect(slept).toEqual([10_000, 10_000]);
    clock = 0;
    await expect(
      waitUntilPrivate({
        intervalMs: 10_000,
        now: () => clock,
        sleep: async (ms) => {
          clock += ms;
        },
        status: async () => 200,
        timeoutMs: 300_000,
        what: "the reader's read",
      })
    ).rejects.toThrow(
      `answered 200, not 404, for 300 s: the preview Job makes ${PRIVATE_STAND_IN} private`
    );
    const made = await stand().send("POST", "issues", {
      project: PRIVATE_STAND_IN,
      title: "first",
    });
    const spec = createdSpec(made);
    expect(
      await new Preview(new URL(preview.url.origin), "dsession=reader").status(`artifacts/${spec}`)
    ).toBe(404);
    expect(seen.at(-1)).toMatchObject({
      cookie: "dsession=reader",
      method: "GET",
      path: `/api/v1/artifacts/${spec}`,
    });
    expect(() => createdSpec({ key: "ACMEPRIV-1" })).toThrow("the issue's answer names no spec");
  });
});
