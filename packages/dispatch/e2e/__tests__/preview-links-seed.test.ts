import { afterAll, beforeAll, beforeEach, describe, expect, test } from "bun:test";
import type { Server } from "bun";

import {
  churnUntil,
  compareCounts,
  countsUnder,
  createdSpec,
  ensureProjects,
  linkCounts,
  linkSources,
  PRIVATE_STAND_IN,
  Preview,
  parseOptions,
  parseTuplesLine,
  seededLine,
  seededStandIns,
  seedPlan,
  standInProjects,
  waitUntilPrivate,
  writePlan,
} from "../preview-links-seed";
import { parseReferencesAnswer } from "../referenced-by-reading";
import { SHAPES_ANSWER } from "./source-shapes";

/**
 * `preview-links-seed.ts` fills a seeded preview with stand-ins of production's issues. Its first
 * run against a preview has no smaller case than a preview, since the tuples it waits on are the
 * preview's own database's; this file holds what it decides without one: how it counts
 * production's links (over the shapes the Go case `TestReferencedBySourceKeysAreTheDrawnGroups`
 * reads, their projects named as production's are, so a stand-in's name is told from them), the
 * map of projects, the writes it plans for a stand-in and sends to a stand-in preview of this
 * file's own, the private stand-in project and its wait, its stop once the preview's
 * `PREVIEW-TUPLES` lines reach a target, and the line it ends with.
 */

/** The shapes' answer with every key of their one project named as a production project's:
 *  `PRODA`, and `ACME/doc-2`'s project, a project document's, `PRODB`. */
const PRODUCTION = parseReferencesAnswer(
  JSON.parse(
    JSON.stringify(SHAPES_ANSWER)
      .replaceAll('"project":"ACME"', '"project":"PRODA"')
      .replaceAll("ACME/doc-2", "PRODB/doc-2")
      .replaceAll("ACME", "PRODA")
  )
).map((edge) =>
  edge.node.id.startsWith("PRODB/doc-2")
    ? { ...edge, node: { ...edge.node, project: "PRODB" } }
    : edge
);
const ISSUE = "PRODA-481";
const PRODUCTION_PROJECTS = ["PRODA", "PRODB"];

describe("the seeder's reading of production's links", () => {
  test("counts the links by source kind and source project", () => {
    expect(linkCounts(PRODUCTION)).toEqual({
      "ask part": { PRODA: 1 },
      "attached document": { PRODA: 2 },
      blocker: { PRODA: 1 },
      "child issue": { PRODA: 1 },
      "comment block": { PRODA: 2 },
      "document block": { PRODA: 2, PRODB: 1 },
      "message block": { PRODA: 1 },
    });
  });

  test("groups the links into the sources the list draws, each with its links and its document", () => {
    const sources = linkSources(PRODUCTION, ISSUE);
    expect(sources.length).toBe(10);
    expect(
      sources.find((source) => source.key === "dispatch://PRODA-481/artifact/plan-md")
    ).toEqual({
      document: "21e2855f-7e97-4386-9862-b5ca187cfadc",
      key: "dispatch://PRODA-481/artifact/plan-md",
      links: { "attached document": 1, "document block": 1 },
      newest: "2026-11-30T07:06:05.252748Z",
      own: true,
      project: "PRODA",
    });
    expect(sources.filter((source) => source.own).map((source) => source.key)).toEqual([
      "dispatch://PRODA-481/comment/a3f7e8c2-e13a-4bfe-b93c-0031b61ab205",
      "dispatch://PRODA-481/artifact/doc-1",
      "dispatch://PRODA-481/artifact/plan-md",
    ]);
  });

  test("names the first key's project ACME, the next by its links the private ACMEPRIV, and each other in turn", () => {
    expect(standInProjects("PRODA", { "-": 4, PRODA: 9, PRODB: 1, PRODC: 3, PRODD: 1 })).toEqual({
      "-": "-",
      PRODA: "ACME",
      PRODB: "BETA",
      PRODC: PRIVATE_STAND_IN,
      PRODD: "GAMMA",
    });
    expect(standInProjects("PRODA", { PRODA: 9 })).toEqual({ "-": "-", PRODA: "ACME" });
  });
});

describe("the seeder's plan for a stand-in", () => {
  const map = standInProjects("PRODA", { PRODA: 10, PRODB: 1 });
  const sources = linkSources(PRODUCTION, ISSUE).map((source) => ({
    ...source,
    project: map[source.project] ?? source.project,
  }));
  const production = countsUnder(linkCounts(PRODUCTION), map);

  test("holds production's counts under the stand-in projects alone", () => {
    expect(production["document block"]).toEqual({ ACME: 2, [PRIVATE_STAND_IN]: 1 });
    expect(JSON.stringify(production)).not.toMatch(/PRODA|PRODB/u);
  });

  test("writes every source an empty stand-in lacks, oldest first, with production's links and blocks", () => {
    const plan = seedPlan(sources, production, {}, (source) =>
      source.document === undefined ? 0 : 7
    );
    // Oldest first by each source's newest link, as production's sources stand in time.
    expect(plan.map((entry) => [entry.key, entry.project, entry.links, entry.blocks])).toEqual([
      ["dispatch://PRODA-673", "ACME", { blocker: 1 }, 0],
      [
        "dispatch://PRODA/artifact/doc-3/comment/b55d46a9-e485-456f-8213-e525043d8341",
        "ACME",
        { "comment block": 1 },
        0,
      ],
      ["dispatch://PRODA/artifact/doc-2", PRIVATE_STAND_IN, { "document block": 1 }, 7],
      [
        "dispatch://PRODA-481/artifact/plan-md",
        "ACME",
        { "attached document": 1, "document block": 1 },
        7,
      ],
      ["dispatch://PRODA-6779", "ACME", { "child issue": 1 }, 0],
      [
        "dispatch://PRODA-3369/message/e9e1f350-77aa-480d-a309-c119bfc7649e",
        "ACME",
        { "message block": 1 },
        0,
      ],
      ["dispatch://PRODA-481/artifact/doc-1", "ACME", { "attached document": 1 }, 7],
      [
        "dispatch://PRODA-1196/ask/39adf780-d65a-42ed-a550-5800ff1ea8db",
        "ACME",
        { "ask part": 1 },
        0,
      ],
      ["dispatch://PRODA-6776/artifact/verification-md", "ACME", { "document block": 1 }, 7],
      [
        "dispatch://PRODA-481/comment/a3f7e8c2-e13a-4bfe-b93c-0031b61ab205",
        "ACME",
        { "comment block": 1 },
        0,
      ],
    ]);
  });

  test("writes only what a stand-in still lacks, and nothing where it holds production's counts", () => {
    const short = structuredClone(production);
    short["comment block"] = { ACME: 1 };
    const plan = seedPlan(sources, production, short);
    expect(plan.map((entry) => entry.links)).toEqual([{ "comment block": 1 }]);
    expect(seedPlan(sources, production, production)).toEqual([]);
  });
});

/** One request the stand-in preview saw. */
interface Seen {
  readonly method: string;
  readonly path: string;
  readonly cookie: string | null;
  readonly body: Record<string, unknown> | undefined;
}

const seen: Seen[] = [];
let preview: Server<undefined>;
let made = 0;

beforeAll(() => {
  preview = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      const url = new URL(request.url);
      const text = await request.text();
      const body = text === "" ? undefined : (JSON.parse(text) as Record<string, unknown>);
      seen.push({
        body,
        cookie: request.headers.get("cookie"),
        method: request.method,
        path: `${url.pathname}${url.search}`,
      });
      made += 1;
      if (request.method === "GET" && url.pathname === "/api/v1/projects") {
        return Response.json([{ key: "ACME", name: "Stand-in ACME" }]);
      }
      if (request.method === "POST" && url.pathname === "/api/v1/issues") {
        return Response.json(
          {
            key: `${String(body?.project)}-${made}`,
            primary_artifact_id: `00000000-0000-4000-8000-${String(made).padStart(12, "0")}`,
          },
          { status: 201 }
        );
      }
      if (request.method === "POST" && url.pathname.endsWith("/artifacts")) {
        return Response.json(
          { artifact: { id: `00000000-0000-4000-8000-${String(made).padStart(12, "0")}` } },
          { status: 201 }
        );
      }
      if (request.method === "POST") return Response.json({ id: `made-${made}` }, { status: 201 });
      return Response.json({ code: "NOT_FOUND", error: "not found" }, { status: 404 });
    },
  });
});

afterAll(() => {
  preview.stop(true);
});

beforeEach(() => {
  seen.length = 0;
});

describe("the seeder's writes to a stand-in preview", () => {
  const stand = (): Preview => new Preview(new URL(preview.url.origin), "dsession=seeder");

  test("makes each stand-in project the preview lacks, the private one among them", async () => {
    await ensureProjects(stand(), ["ACME", PRIVATE_STAND_IN, "BETA", "-"]);
    expect(seen.map(({ body, method, path }) => [method, path, body?.key])).toEqual([
      ["GET", "/api/v1/projects", undefined],
      ["POST", "/api/v1/projects", PRIVATE_STAND_IN],
      ["POST", "/api/v1/projects", "BETA"],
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
    // The blocker and the child stand in their project; the attached document that also cites
    // the issue from a block holds production's three blocks, one of them the link; and the
    // private project's document is written on its first issue.
    expect(seen[0]?.body).toMatchObject({ blocked_by: ["ACME-12"], project: "ACME" });
    expect(String(seen[3]?.body?.content).split("\n\n")).toEqual([
      "Link 1: dispatch://ACME-12",
      "Seeded paragraph 1, which names no issue.",
      "Seeded paragraph 2, which names no issue.",
    ]);
    expect(seen[4]?.body).toMatchObject({ parent: "ACME-12", project: "ACME" });
    // No write names production: every key in every body is a stand-in's.
    expect(JSON.stringify(seen)).not.toMatch(/PRODA|PRODB/u);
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
    // The probe the seeder sends is the reader's own read of the private issue's spec, by the id
    // the issue's create answered: a document is held to the projects its reader reads, an issue
    // read by its key is not.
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
    expect(() => createdSpec({ key: "ACMEPRIV-1" })).toThrow("the create's answer names no spec");
  });
});

describe("the seeder's tuple writes", () => {
  test("reads the preview Job's PREVIEW-TUPLES lines, and no other", () => {
    expect(parseTuplesLine("PREVIEW-TUPLES ACME-12 4890")).toEqual({
      key: "ACME-12",
      tuples: 4890,
    });
    expect(parseTuplesLine("PREVIEW-TUPLES ACME-12 many")).toBeUndefined();
    expect(parseTuplesLine('time=2026-12-18T12:00:00Z msg="dispatch: request"')).toBeUndefined();
  });

  test("writes rounds until a PREVIEW-TUPLES line reaches the target, and stops there", async () => {
    const lines = [
      "PREVIEW-TUPLES ACME-12 1200",
      "PREVIEW-TUPLES ACME-12 3100",
      "PREVIEW-TUPLES ACME-12 5050",
    ];
    const rounds: number[] = [];
    const reached = await churnUntil({
      nextTuples: async () => parseTuplesLine(lines.shift() ?? "")?.tuples ?? 0,
      rounds: 200,
      target: 4890,
      write: async (round) => {
        rounds.push(round);
      },
    });
    expect(reached).toEqual({ rounds: 2, tuples: 5050 });
    expect(rounds).toEqual([0, 1]);
    expect(lines).toEqual([]);
  });

  test("stops at its last round where the count never reaches the target", async () => {
    let writes = 0;
    const reached = await churnUntil({
      nextTuples: async () => 10,
      rounds: 3,
      target: 4890,
      write: async () => {
        writes += 1;
      },
    });
    expect(reached).toEqual({ rounds: 3, tuples: 10 });
    expect(writes).toBe(3);
  });
});

describe("the seeder's closing comparison and its line", () => {
  const map = standInProjects("PRODA", { PRODA: 10, PRODB: 1 });
  const production = countsUnder(linkCounts(PRODUCTION), map);

  test("a stand-in project one link short of production in one source kind is short there and met elsewhere", () => {
    const after = structuredClone(production);
    after["comment block"] = { ACME: 1 };
    const rows = compareCounts(production, {}, after);
    expect(rows["comment block"]?.ACME).toEqual({
      added: 1,
      after: 1,
      before: 0,
      production: 2,
      verdict: "short",
    });
    const verdicts = Object.entries(rows).flatMap(([kind, projects]) =>
      Object.entries(projects).map(([project, row]) => `${kind} ${project} ${row.verdict}`)
    );
    expect(verdicts.filter((verdict) => verdict.endsWith("short"))).toEqual([
      "comment block ACME short",
    ]);
    expect(verdicts).toContain(`document block ${PRIVATE_STAND_IN} met`);
  });

  test("prints one line that names every stand-in and no production project", () => {
    const after = structuredClone(production);
    after["comment block"] = { ACME: 1 };
    const line = seededLine({
      issues: [
        {
          kinds: compareCounts(production, {}, after),
          stand_in: "ACME-12",
          tuples: { last: 5050, rounds: 2, target: 4890 },
        },
      ],
      reader: "reader",
      seconds: 42,
      writer: "seeder",
    });
    expect(line.startsWith("PREVIEW-LINKS-SEEDED ")).toBe(true);
    for (const project of PRODUCTION_PROJECTS) expect(line).not.toContain(project);
    const report = JSON.parse(line.slice("PREVIEW-LINKS-SEEDED ".length));
    expect(report).toMatchObject({
      met: false,
      private_project: PRIVATE_STAND_IN,
      reader: "reader",
      writer: "seeder",
    });
    // A second run reuses the stand-ins the line names.
    expect(seededStandIns(`a progress line\n${line}\n`)).toEqual(["ACME-12"]);
    const met = seededLine({
      issues: [
        {
          kinds: compareCounts(production, {}, production),
          stand_in: "ACME-12",
          tuples: { last: 5050, rounds: 2, target: 4890 },
        },
      ],
      reader: "reader",
      seconds: 42,
      writer: "seeder",
    });
    expect(JSON.parse(met.slice("PREVIEW-LINKS-SEEDED ".length)).met).toBe(true);
  });
});

describe("the seeder's command line", () => {
  test("reads each key with its tuple target, its two people and the log command", () => {
    const options = parseOptions([
      "http://preview.example/",
      "PRODA-481=4890",
      "PRODA-1098",
      "--",
      "kubectl",
      "logs",
      "pod/preview",
    ]);
    expect(options).toMatchObject({
      keys: [
        { key: "PRODA-481", tuples: 4890 },
        { key: "PRODA-1098", tuples: 0 },
      ],
      logCommand: ["kubectl", "logs", "pod/preview"],
      reader: "reader",
      writer: "seeder",
    });
  });

  test("refuses a tuple target with no log command, one person as both, and a key that is none", () => {
    expect(() => parseOptions(["http://preview.example/", "PRODA-481=4890"])).toThrow(
      "name the preview's log command after --"
    );
    expect(() =>
      parseOptions(["http://preview.example/", "PRODA-481", "--login", "reader"])
    ).toThrow("the reader is another person than the writer");
    expect(() => parseOptions(["http://preview.example/", "prod-481"])).toThrow("is no issue key");
  });
});
