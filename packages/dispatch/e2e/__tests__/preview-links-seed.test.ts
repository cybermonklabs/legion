import { afterAll, beforeAll, beforeEach, describe, expect, test } from "bun:test";
import { settled, timeLeft } from "@legion/test-fixtures/wait";
import type { Server } from "bun";

import type { GraphEdge } from "../../web/src/api/types";
import {
  churnUntil,
  compareCounts,
  countsUnder,
  createdSpec,
  createStandIn,
  documentCounts,
  ensureProjects,
  type LinkCounts,
  type LinkSource,
  linkCounts,
  linkSources,
  PRIVATE_STAND_IN,
  Preview,
  parseOptions,
  parseTimedTuplesLine,
  parseTuplesLine,
  seededLine,
  seededStandIns,
  seedPlan,
  seedStandIn,
  specCount,
  standInProjects,
  standInSummary,
  TuplesLog,
  throughRateLimit,
  topUpDocuments,
  topUpSpec,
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
 * `PREVIEW-TUPLES` lines reach a target, its read of those lines by kubectl's time on each, the
 * record of each stand-in against production's, a rerun that has nothing to write, and the line it
 * ends with.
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
/** What the stand-in preview answers its reads with: the links into a stand-in, the blocks of each
 *  document by its id, and each issue's spec by the issue's key. */
const held: { edges: unknown[]; blocks: Record<string, number>; specs: Record<string, string> } = {
  blocks: {},
  edges: [],
  specs: {},
};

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
      if (request.method === "GET" && url.pathname === "/api/v1/references") {
        return Response.json({ edges: held.edges, node: { id: url.searchParams.get("to") } });
      }
      if (request.method === "GET" && url.pathname === "/api/v2/lens-kinds") {
        return Response.json({
          items: [{ id: "best-practice" }, { id: "security" }],
          limit: null,
          offset: 0,
          total: 2,
        });
      }
      const spec = held.specs[/^\/api\/v1\/issues\/([^/]+)$/.exec(url.pathname)?.[1] ?? ""];
      if (request.method === "GET" && spec !== undefined) {
        return Response.json({ key: url.pathname.split("/").at(-1), primary_artifact_id: spec });
      }
      const blocks =
        held.blocks[/^\/api\/v1\/artifacts\/([^/]+)\/blocks$/.exec(url.pathname)?.[1] ?? ""];
      if (request.method === "GET" && blocks !== undefined) {
        return Response.json(
          Array.from({ length: blocks }, (_, index) => ({ id: `b${index + 1}` }))
        );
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
          {
            artifact: {
              id: `00000000-0000-4000-8000-${String(made).padStart(12, "0")}`,
              slug: String(body?.name)
                .toLowerCase()
                .replaceAll(/[^a-z0-9]+/g, "-"),
            },
          },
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
  held.edges = [];
  held.blocks = {};
  held.specs = {};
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
    expect(() => createdSpec({ key: "ACMEPRIV-1" })).toThrow("the issue's answer names no spec");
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

  test("writes rounds until a PREVIEW-TUPLES line reaches the target, stops there, and records what each round wrote", async () => {
    const lines = [
      "PREVIEW-TUPLES ACME-12 1200",
      "PREVIEW-TUPLES ACME-12 3100",
      "PREVIEW-TUPLES ACME-12 5050",
    ];
    const rounds: number[] = [];
    const reached = await churnUntil({
      changeOnce: false,
      nextTuples: async () => parseTuplesLine(lines.shift() ?? "")?.tuples ?? 0,
      rounds: 200,
      target: 4890,
      write: async (round) => {
        rounds.push(round);
        return { removed: round * 50, retargeted: round * 50, written: 200 };
      },
    });
    expect(reached).toEqual({
      before: 1200,
      last: 5050,
      rounds: [
        { removed: 0, retargeted: 0, tuples: 3100, written: 200 },
        { removed: 50, retargeted: 50, tuples: 5050, written: 200 },
      ],
    });
    expect(rounds).toEqual([0, 1]);
    expect(lines).toEqual([]);
  });

  test("stops at its last round where the count never reaches the target", async () => {
    let writes = 0;
    const reached = await churnUntil({
      changeOnce: false,
      nextTuples: async () => 10,
      rounds: 3,
      target: 4890,
      write: async () => {
        writes += 1;
        return { removed: 0, retargeted: 0, written: 200 };
      },
    });
    expect(reached.last).toBe(10);
    expect(reached.rounds).toHaveLength(3);
    expect(writes).toBe(3);
  });

  test("writes no round where the first count read already meets the target and no change is asked", async () => {
    let reads = 0;
    let writes = 0;
    const reached = await churnUntil({
      changeOnce: false,
      nextTuples: async () => {
        reads += 1;
        return 5050;
      },
      rounds: 200,
      target: 4890,
      write: async () => {
        writes += 1;
        return { removed: 0, retargeted: 0, written: 200 };
      },
    });
    expect(reached).toEqual({ before: 5050, last: 5050, rounds: [] });
    expect([reads, writes]).toEqual([1, 0]);
  });

  test("where a change is asked, writes rounds past the target until one removes and retargets links", async () => {
    const writes: number[] = [];
    const reached = await churnUntil({
      changeOnce: true,
      nextTuples: async () => 5050 + writes.length * 150,
      rounds: 200,
      target: 4890,
      write: async (round) => {
        writes.push(round);
        return { removed: round * 50, retargeted: round * 50, written: 200 };
      },
    });
    expect(reached).toEqual({
      before: 5050,
      last: 5350,
      rounds: [
        { removed: 0, retargeted: 0, tuples: 5200, written: 200 },
        { removed: 50, retargeted: 50, tuples: 5350, written: 200 },
      ],
    });
    expect(writes).toEqual([0, 1]);
  });
});

/** A line of the preview's log as `kubectl logs --timestamps` prints it, at second `second` of one
 *  minute. */
function logLine(second: number, tuples: number): string {
  return `2026-12-19T02:03:${String(second).padStart(2, "0")}.352277354Z PREVIEW-TUPLES ACME-170 ${tuples}`;
}

/** One run of the stand-in log command: what it prints, as the test hands it out, and when it
 *  began. */
interface ScriptedRun {
  readonly began: ReturnType<typeof Promise.withResolvers<void>>;
  readonly stream: ReadableStream<Uint8Array>;
  readonly print: ReadableStreamDefaultController<Uint8Array>;
}

/** A stand-in for the command that prints the preview pod's log: each run of it is a `bun` process
 *  that prints what the test hands out as that run, in the order of the runs, and ends when the
 *  test ends that run. TuplesLog starts a run only after the one before it ended and was read, so
 *  a run that began says the run before it was read whole. */
function scriptedLog() {
  const runs: ScriptedRun[] = [];
  const run = (index: number): ScriptedRun => {
    const held = runs[index];
    if (held !== undefined) return held;
    let print: ReadableStreamDefaultController<Uint8Array> | undefined;
    const stream = new ReadableStream<Uint8Array>({
      start(controller) {
        print = controller;
      },
    });
    if (print === undefined) throw new Error("the stream gave no controller");
    const made = { began: Promise.withResolvers<void>(), print, stream };
    runs[index] = made;
    return made;
  };
  let requests = 0;
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch() {
      const answered = run(requests);
      requests += 1;
      answered.began.resolve();
      return new Response(answered.stream);
    },
  });
  const encoder = new TextEncoder();
  return {
    command: [
      process.execPath,
      "-e",
      `const answer = await fetch(${JSON.stringify(server.url.href)}); for await (const chunk of answer.body) process.stdout.write(chunk);`,
    ],
    /** Run `index`, counted from 1, prints `lines`, and ends unless it is a follow. */
    print(index: number, lines: readonly string[], { follow = false } = {}): void {
      const { print } = run(index - 1);
      print.enqueue(encoder.encode(lines.map((line) => `${line}\n`).join("")));
      if (!follow) print.close();
    },
    began: (index: number): Promise<void> =>
      settled(`run ${index} of the log command`, run(index - 1).began.promise),
    stop: (): void => {
      server.stop(true);
    },
  };
}

describe("the seeder's read of the preview's log", () => {
  test("reads the time kubectl prints before each line, and refuses a PREVIEW-TUPLES line with none", () => {
    expect(
      parseTimedTuplesLine("2026-12-19T02:03:43.352277354Z PREVIEW-TUPLES ACME-138 0")
    ).toEqual({ at: "2026-12-19T02:03:43.352277354Z", key: "ACME-138", tuples: 0 });
    expect(
      parseTimedTuplesLine(
        '2026-12-19T02:03:43.352277354Z time=2026-12-19T02:03:43Z msg="dispatch: request"'
      )
    ).toBeUndefined();
    expect(parseTimedTuplesLine("")).toBeUndefined();
    expect(() => parseTimedTuplesLine("PREVIEW-TUPLES ACME-138 0")).toThrow("--timestamps");
  });

  test("a run that prints fewer copies of a line than an earlier run printed, as after the kubelet rotated the log, still reads the later line after them", async () => {
    const scripted = scriptedLog();
    const log = new TuplesLog(scripted.command);
    try {
      scripted.print(1, [logLine(43, 1910), logLine(44, 1910), logLine(45, 1910)]);
      expect(await log.next("ACME-170", timeLeft())).toBe(1910);
      await scripted.began(2);
      const next = log.next("ACME-170", timeLeft());
      scripted.print(2, [logLine(45, 1910), logLine(46, 1910)]);
      expect(await next).toBe(1910);
    } finally {
      log.stop();
      scripted.stop();
    }
  });

  test("a run that prints the whole log again reads none of its earlier lines again", async () => {
    const scripted = scriptedLog();
    const log = new TuplesLog(scripted.command);
    try {
      scripted.print(1, [logLine(43, 1900)]);
      expect(await log.next("ACME-170", timeLeft())).toBe(1900);
      const next = log.next("ACME-170", timeLeft());
      scripted.print(2, [logLine(43, 1900)]);
      await scripted.began(3);
      scripted.print(3, [logLine(43, 1900), logLine(44, 1910)]);
      // Had the second run's copy counted, the read would have answered its 1900.
      expect(await next).toBe(1910);
    } finally {
      log.stop();
      scripted.stop();
    }
  });

  test("a run that prints only the lines after a time, as --since does, reads a count that did not move", async () => {
    const scripted = scriptedLog();
    const log = new TuplesLog(scripted.command);
    try {
      scripted.print(1, [logLine(43, 1910)]);
      expect(await log.next("ACME-170", timeLeft())).toBe(1910);
      const next = log.next("ACME-170", timeLeft());
      scripted.print(2, [logLine(50, 1910)]);
      expect(await next).toBe(1910);
    } finally {
      log.stop();
      scripted.stop();
    }
  });

  test("one long run, as a follow is, reads each line as it comes", async () => {
    const scripted = scriptedLog();
    const log = new TuplesLog(scripted.command);
    try {
      scripted.print(1, [logLine(43, 1900)], { follow: true });
      expect(await log.next("ACME-170", timeLeft())).toBe(1900);
      const second = log.next("ACME-170", timeLeft());
      scripted.print(1, [logLine(50, 1910)], { follow: true });
      expect(await second).toBe(1910);
      const third = log.next("ACME-170", timeLeft());
      scripted.print(1, [logLine(57, 1910)]);
      expect(await third).toBe(1910);
    } finally {
      log.stop();
      scripted.stop();
    }
  });

  test("a log printed without kubectl's times is refused, naming --timestamps", async () => {
    const scripted = scriptedLog();
    const log = new TuplesLog(scripted.command);
    try {
      scripted.print(1, ["PREVIEW-TUPLES ACME-170 1910"]);
      await expect(log.next("ACME-170", timeLeft())).rejects.toThrow("--timestamps");
    } finally {
      log.stop();
      scripted.stop();
    }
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
    const tuples = {
      before: 1200,
      last: 5050,
      rounds: [{ removed: 0, retargeted: 0, tuples: 5050, written: 200 }],
      target: 4890,
    };
    const line = seededLine({
      issues: [
        {
          documents: [],
          kinds: compareCounts(production, {}, after),
          spec: null,
          topped_up: [],
          stand_in: "ACME-12",
          tuples,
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
          documents: [],
          kinds: compareCounts(production, {}, production),
          spec: null,
          topped_up: [],
          stand_in: "ACME-12",
          tuples,
        },
      ],
      reader: "reader",
      seconds: 42,
      writer: "seeder",
    });
    expect(JSON.parse(met.slice("PREVIEW-LINKS-SEEDED ".length)).met).toBe(true);
  });
});

/** A stand-in's production sources under their stand-in projects, as the seeder holds them: the
 *  issue's own document, attached and citing it from two blocks; a document of the private
 *  stand-in project citing it from one; and a comment of another issue. */
const RERUN_SOURCES: LinkSource[] = [
  {
    document: "prod-plan",
    key: "dispatch://PRODA-481/artifact/plan-md",
    links: { "attached document": 1, "document block": 2 },
    newest: "2026-11-01T10:00:00Z",
    own: true,
    project: "ACME",
  },
  {
    document: "prod-notes",
    key: "dispatch://PRODB-7/artifact/notes-md",
    links: { "document block": 1 },
    newest: "2026-11-02T10:00:00Z",
    own: false,
    project: PRIVATE_STAND_IN,
  },
  {
    document: undefined,
    key: "dispatch://PRODA-9/comment/c1",
    links: { "comment block": 1 },
    newest: "2026-11-03T10:00:00Z",
    own: false,
    project: "ACME",
  },
];
const RERUN_COUNTS: LinkCounts = {
  "attached document": { ACME: 1 },
  "comment block": { ACME: 1 },
  "document block": { ACME: 2, [PRIVATE_STAND_IN]: 1 },
};

/** The stand-in documents an earlier run wrote, named as the seeder names them, and the document
 *  of that run's first round of tuples. */
const OWN_DOCUMENT = "dispatch://ACME-12/artifact/seeded-acme-12-20261218t120000z-1-md";
const PRIVATE_DOCUMENT = "dispatch://ACMEPRIV-1/artifact/seeded-acme-12-20261218t120000z-2-md";
const ROUND_DOCUMENT = "dispatch://ACME-90/artifact/tuples-acme-12-20261218t120000z-1-md";

function blockEdge(document: string, id: string, block: string, issue: string) {
  return {
    created_at: "2026-12-18T12:00:01Z",
    kind: "mentions",
    node: {
      block_id: block,
      document,
      id: `${id}#${block}`,
      issue_key: issue,
      kind: "block",
      parent: { id, kind: "artifact", ref: document },
      project: issue.split("-")[0],
      ref: `${document}#b-${block}`,
    },
  };
}

/** The link a document on the stand-in `ACME-12` makes by being attached to it. */
function attachedEdge(ref: string, id: string) {
  return {
    created_at: "2026-12-18T12:00:00Z",
    kind: "attached_to",
    node: {
      id,
      issue_key: "ACME-12",
      kind: "artifact",
      parent: { id: "ACME-12", kind: "issue", ref: "dispatch://ACME-12" },
      project: "ACME",
      ref,
    },
  };
}

/** The links into the stand-in `ACME-12` after the earlier run: production's, and two block links
 *  of its round of tuples. */
const SEEDED_EDGES = [
  attachedEdge(OWN_DOCUMENT, "pv-plan"),
  blockEdge(OWN_DOCUMENT, "pv-plan", "b1", "ACME-12"),
  blockEdge(OWN_DOCUMENT, "pv-plan", "b2", "ACME-12"),
  blockEdge(PRIVATE_DOCUMENT, "pv-notes", "b1", "ACMEPRIV-1"),
  {
    created_at: "2026-12-18T12:00:02Z",
    kind: "mentions",
    node: {
      block_id: "b1",
      id: "comment/c-1#b1",
      issue_key: "ACME-90",
      kind: "block",
      parent: { id: "c-1", kind: "comment", ref: "dispatch://ACME-90/comment/c-1" },
      project: "ACME",
      ref: "dispatch://ACME-90/comment/c-1#b-b1",
    },
  },
  blockEdge(ROUND_DOCUMENT, "pv-round", "b1", "ACME-90"),
  blockEdge(ROUND_DOCUMENT, "pv-round", "b2", "ACME-90"),
];

/** Production's blocks of each source document, by its production id. */
const PRODUCTION_BLOCKS: Record<string, number> = { "prod-notes": 4, "prod-plan": 6 };

/** Production's issue's own spec, attached to it when the issue was made, and the stand-in's own
 *  spec, which the stand-in holds from its create. */
const SPEC_SOURCE: LinkSource = {
  document: "prod-spec",
  key: "dispatch://PRODA-481/spec",
  links: { "attached document": 1 },
  newest: "2026-10-15T09:00:00Z",
  own: true,
  project: "ACME",
};
const SPEC_EDGE = attachedEdge("dispatch://ACME-12/spec", "pv-spec");

describe("the seeder's record of each stand-in against production", () => {
  const stand = (): Preview => new Preview(new URL(preview.url.origin), "dsession=seeder");
  const edges = (): GraphEdge[] => parseReferencesAnswer({ edges: SEEDED_EDGES });

  test("a rerun whose stand-in holds production's links, blocks and tuples writes nothing, reads production and the preview again, and records each as met", async () => {
    held.edges = SEEDED_EDGES;
    held.blocks = { "pv-notes": 4, "pv-plan": 6, "pv-round": 200 };
    const asked: string[] = [];
    const reads: string[] = [];
    const sourceIssues: string[] = [];
    const said: string[] = [];
    const seeded = await seedStandIn({
      churn: 200,
      counts: RERUN_COUNTS,
      decoy: "ACME-91",
      made: false,
      log: {
        next: async (key) => {
          reads.push(key);
          return 5050;
        },
      },
      preview: stand(),
      production: {
        blocks: async (id) => {
          asked.push(id);
          return PRODUCTION_BLOCKS[id] ?? null;
        },
      },
      run: "20261219T030000Z",
      say: (line) => said.push(line),
      sourceIssue: async (project) => {
        sourceIssues.push(project);
        return "ACME-90";
      },
      sources: RERUN_SOURCES,
      standIn: "ACME-12",
      target: 4890,
    });
    expect(seen.filter(({ method }) => method !== "GET")).toEqual([]);
    expect(sourceIssues).toEqual([]);
    expect(asked).toEqual(["prod-plan", "prod-notes"]);
    expect(reads).toEqual(["ACME-12"]);
    expect(said).toEqual(["ACME-12 lacks 0 sources"]);
    expect(seeded.seeding).toEqual({ refusals: [], unwritten: [], written: [] });
    expect(seeded.tuples).toEqual({ before: 5050, last: 5050, rounds: [], target: 4890 });

    const documents = await documentCounts(stand(), "ACME-12", seeded.documents, edges());
    expect(documents).toEqual([
      {
        document: OWN_DOCUMENT,
        links: 2,
        own: true,
        preview: 6,
        production: 6,
        project: "ACME",
        verdict: "met",
      },
      {
        document: PRIVATE_DOCUMENT,
        links: 1,
        own: false,
        preview: 4,
        production: 4,
        project: PRIVATE_STAND_IN,
        verdict: "met",
      },
    ]);
    // The round's document stands in for no production document, so its blocks are not read.
    expect(seen.filter(({ path }) => path.endsWith("/blocks")).map(({ path }) => path)).toEqual([
      "/api/v1/artifacts/pv-plan/blocks",
      "/api/v1/artifacts/pv-notes/blocks",
    ]);
    const issue = {
      documents,
      kinds: compareCounts(RERUN_COUNTS, seeded.before, linkCounts(edges())),
      spec: null,
      topped_up: [],
      stand_in: "ACME-12",
      tuples: seeded.tuples,
    };
    const line = seededLine({ issues: [issue], reader: "reader", seconds: 40, writer: "seeder" });
    expect(JSON.parse(line.slice("PREVIEW-LINKS-SEEDED ".length)).met).toBe(true);
    expect(standInSummary(issue)).toBe(
      "stand-in ACME-12: links 4 of 4 met; documents 2 of 2 met; tuples 5050 of target 4890 met, 0 rounds this run (0 block links written, 0 removed, 0 retargeted)"
    );
  });

  test("a stand-in this run made, whose plain links already pass its tuple target, still gets rounds until one removes and retargets links", async () => {
    held.edges = SEEDED_EDGES;
    held.blocks = { "pv-notes": 4, "pv-plan": 6 };
    const counts = [5050, 5058, 5064];
    const seeded = await seedStandIn({
      churn: 8,
      counts: RERUN_COUNTS,
      decoy: "ACME-91",
      log: { next: async () => counts.shift() ?? 0 },
      made: true,
      preview: stand(),
      production: { blocks: async (id) => PRODUCTION_BLOCKS[id] ?? null },
      run: "20261219T030000Z",
      say: () => undefined,
      sourceIssue: async () => "ACME-90",
      sources: RERUN_SOURCES,
      standIn: "ACME-12",
      target: 4890,
    });
    expect(
      seen
        .filter(({ method }) => method === "POST")
        .map(({ body, path }) => `${path} ${String(body?.name)}`)
    ).toEqual([
      "/api/v1/issues/ACME-90/artifacts tuples-acme-12-20261219t030000z-1.md",
      "/api/v1/issues/ACME-90/artifacts tuples-acme-12-20261219t030000z-2.md",
      "/api/v1/issues/ACME-90/artifacts tuples-acme-12-20261219t030000z-1.md",
    ]);
    expect(seeded.tuples).toEqual({
      before: 5050,
      last: 5064,
      rounds: [
        { removed: 0, retargeted: 0, tuples: 5058, written: 8 },
        { removed: 2, retargeted: 2, tuples: 5064, written: 8 },
      ],
      target: 4890,
    });
  });

  test("the closing line holds each source document's blocks against production's and each round of tuples as written, and a short document makes it unmet", async () => {
    held.edges = SEEDED_EDGES;
    held.blocks = { "pv-notes": 3, "pv-plan": 6 };
    const counts = [1200, 3100, 5050];
    const sourceIssues: string[] = [];
    const seeded = await seedStandIn({
      churn: 8,
      counts: RERUN_COUNTS,
      decoy: "ACME-91",
      made: false,
      log: { next: async () => counts.shift() ?? 0 },
      preview: stand(),
      production: { blocks: async (id) => PRODUCTION_BLOCKS[id] ?? null },
      run: "20261219T030000Z",
      say: () => undefined,
      sourceIssue: async (project) => {
        sourceIssues.push(project);
        return "ACME-90";
      },
      sources: RERUN_SOURCES,
      standIn: "ACME-12",
      target: 4890,
    });
    expect(sourceIssues).toEqual(["ACME", "ACME"]);
    // Each round adds a document of `churn` links; from the second on, the round before's
    // document is written again with a quarter of its links moved to the decoy.
    const writes = seen.filter(({ method }) => method === "POST");
    expect(writes.map(({ body, path }) => `${path} ${String(body?.name)}`)).toEqual([
      "/api/v1/issues/ACME-90/artifacts tuples-acme-12-20261219t030000z-1.md",
      "/api/v1/issues/ACME-90/artifacts tuples-acme-12-20261219t030000z-2.md",
      "/api/v1/issues/ACME-90/artifacts tuples-acme-12-20261219t030000z-1.md",
    ]);
    const moved = String(writes[2]?.body?.content)
      .split("\n\n")
      .filter((paragraph) => paragraph.endsWith("dispatch://ACME-91"));
    expect(moved).toHaveLength(2);
    expect(seeded.tuples).toEqual({
      before: 1200,
      last: 5050,
      rounds: [
        { removed: 0, retargeted: 0, tuples: 3100, written: 8 },
        { removed: 2, retargeted: 2, tuples: 5050, written: 8 },
      ],
      target: 4890,
    });

    const issue = {
      documents: await documentCounts(stand(), "ACME-12", seeded.documents, edges()),
      kinds: compareCounts(RERUN_COUNTS, seeded.before, linkCounts(edges())),
      spec: null,
      topped_up: [],
      stand_in: "ACME-12",
      tuples: seeded.tuples,
    };
    const line = seededLine({ issues: [issue], reader: "reader", seconds: 40, writer: "seeder" });
    expect(line).not.toContain("PROD");
    const report = JSON.parse(line.slice("PREVIEW-LINKS-SEEDED ".length));
    expect(report.met).toBe(false);
    expect(report.issues[0].documents[1]).toEqual({
      document: PRIVATE_DOCUMENT,
      links: 1,
      own: false,
      preview: 3,
      production: 4,
      project: PRIVATE_STAND_IN,
      verdict: "short",
    });
    expect(report.issues[0].tuples.rounds[1]).toEqual({
      removed: 2,
      retargeted: 2,
      tuples: 5050,
      written: 8,
    });
    expect(standInSummary(issue)).toBe(
      `stand-in ACME-12: links 4 of 4 met; documents 1 of 2 met (short: ${PRIVATE_DOCUMENT} with 3 of 4 blocks); tuples 5050 of target 4890 met, 2 rounds this run (16 block links written, 2 removed, 2 retargeted)`
    );
  });

  test("a document production refused this pod is held to its linking blocks, and one with no stand-in document is short", async () => {
    held.blocks = { "pv-plan": 2 };
    const documents = await documentCounts(
      stand(),
      "ACME-12",
      [
        { blocks: null, links: 2, own: true, project: "ACME" },
        { blocks: 4, links: 1, own: false, project: "BETA" },
      ],
      edges()
    );
    expect(
      documents.map(({ document, preview, production, verdict }) => ({
        document,
        preview,
        production,
        verdict,
      }))
    ).toEqual([
      { document: OWN_DOCUMENT, preview: 2, production: null, verdict: "met" },
      { document: null, preview: null, production: 4, verdict: "short" },
    ]);
  });

  test("a first run's documents leave out the issue's own spec, which a new stand-in holds already, so the stand-in's documents pair with production's", async () => {
    held.edges = [SPEC_EDGE, ...SEEDED_EDGES];
    held.blocks = { "pv-notes": 4, "pv-plan": 6, "pv-spec": 49 };
    const seeded = await seedStandIn({
      churn: 200,
      counts: { ...RERUN_COUNTS, "attached document": { ACME: 2 } },
      decoy: "ACME-91",
      made: false,
      log: undefined,
      preview: stand(),
      production: { blocks: async (id) => ({ ...PRODUCTION_BLOCKS, "prod-spec": 49 })[id] ?? null },
      run: "20261219T030000Z",
      say: () => undefined,
      sourceIssue: async () => "ACME-90",
      sources: [SPEC_SOURCE, ...RERUN_SOURCES],
      standIn: "ACME-12",
      target: 0,
    });
    expect(seen.filter(({ method }) => method !== "GET")).toEqual([]);
    expect(seeded.documents).toEqual([
      { blocks: 6, links: 2, own: true, project: "ACME" },
      { blocks: 4, links: 1, own: false, project: PRIVATE_STAND_IN },
    ]);
    const documents = await documentCounts(
      stand(),
      "ACME-12",
      seeded.documents,
      parseReferencesAnswer({ edges: held.edges })
    );
    expect(
      documents.map(({ document, preview, production }) => [document, production, preview])
    ).toEqual([
      [OWN_DOCUMENT, 6, 6],
      [PRIVATE_DOCUMENT, 4, 4],
    ]);
  });

  test("a spec that also cites its issue from a block stays among a first run's documents, in the place that run wrote it", async () => {
    const copy = "dispatch://ACME-12/artifact/seeded-acme-12-20261218t120000z-1-md";
    const plan = "dispatch://ACME-12/artifact/seeded-acme-12-20261218t120000z-2-md";
    const notes = "dispatch://ACMEPRIV-1/artifact/seeded-acme-12-20261218t120000z-3-md";
    const edges = [
      SPEC_EDGE,
      attachedEdge(copy, "pv-copy"),
      blockEdge(copy, "pv-copy", "b1", "ACME-12"),
      attachedEdge(plan, "pv-plan"),
      blockEdge(plan, "pv-plan", "b1", "ACME-12"),
      blockEdge(plan, "pv-plan", "b2", "ACME-12"),
      blockEdge(notes, "pv-notes", "b1", "ACMEPRIV-1"),
    ];
    held.edges = edges;
    held.blocks = { "pv-copy": 49, "pv-notes": 4, "pv-plan": 6 };
    const seeded = await seedStandIn({
      churn: 200,
      counts: {
        "attached document": { ACME: 2 },
        "comment block": { ACME: 1 },
        "document block": { ACME: 3, [PRIVATE_STAND_IN]: 1 },
      },
      decoy: "ACME-91",
      made: false,
      log: undefined,
      preview: stand(),
      production: { blocks: async (id) => ({ ...PRODUCTION_BLOCKS, "prod-spec": 49 })[id] ?? null },
      run: "20261219T030000Z",
      say: () => undefined,
      sourceIssue: async () => "ACME-90",
      sources: [
        { ...SPEC_SOURCE, links: { "attached document": 1, "document block": 1 } },
        ...RERUN_SOURCES,
      ],
      standIn: "ACME-12",
      target: 0,
    });
    // A new stand-in holds one attached document, its spec, so a first run wrote the spec's
    // citing block as a document of its own, oldest first.
    expect(seeded.documents).toEqual([
      { blocks: 49, links: 1, own: true, project: "ACME" },
      { blocks: 6, links: 2, own: true, project: "ACME" },
      { blocks: 4, links: 1, own: false, project: PRIVATE_STAND_IN },
    ]);
    const documents = await documentCounts(
      stand(),
      "ACME-12",
      seeded.documents,
      parseReferencesAnswer({ edges })
    );
    expect(
      documents.map(({ document, preview, production }) => [document, production, preview])
    ).toEqual([
      [copy, 49, 49],
      [plan, 6, 6],
      [notes, 4, 4],
    ]);
  });

  test("the stand-in's own spec is read on the preview and held to production's spec blocks, and a short one makes the line unmet", async () => {
    held.specs = { "ACME-12": "pv-spec" };
    held.blocks = { "pv-spec": 49 };
    expect(await specCount(stand(), "ACME-12", 49)).toEqual({
      preview: 49,
      production: 49,
      verdict: "met",
    });
    expect(seen.map(({ method, path }) => `${method} ${path}`)).toEqual([
      "GET /api/v1/issues/ACME-12",
      "GET /api/v1/artifacts/pv-spec/blocks",
    ]);
    held.blocks = { "pv-spec": 30 };
    const spec = await specCount(stand(), "ACME-12", 49);
    expect(spec).toEqual({ preview: 30, production: 49, verdict: "short" });
    expect((await specCount(stand(), "ACME-12", null)).verdict).toBe("met");
    const issue = {
      documents: [],
      kinds: compareCounts(RERUN_COUNTS, RERUN_COUNTS, RERUN_COUNTS),
      spec,
      topped_up: [],
      stand_in: "ACME-12",
      tuples: { before: null, last: null, rounds: [], target: 0 },
    };
    const line = seededLine({ issues: [issue], reader: "reader", seconds: 40, writer: "seeder" });
    expect(JSON.parse(line.slice("PREVIEW-LINKS-SEEDED ".length))).toMatchObject({
      issues: [{ spec: { preview: 30, production: 49, verdict: "short" } }],
      met: false,
    });
    expect(standInSummary(issue)).toBe(
      "stand-in ACME-12: links 4 of 4 met; documents 0 of 0 met; spec 30 of 49 blocks short; no tuple target"
    );
  });

  test("a paired stand-in document short of production's blocks gets the blocks it lacks, added at its end", async () => {
    held.edges = SEEDED_EDGES;
    held.blocks = { "pv-notes": 2, "pv-plan": 6 };
    const documents = [
      { blocks: 6, links: 2, own: true, project: "ACME" },
      { blocks: 4, links: 1, own: false, project: PRIVATE_STAND_IN },
    ];
    const counts = await documentCounts(stand(), "ACME-12", documents, edges());
    seen.length = 0;
    const toppedUp = await topUpDocuments({
      counts,
      documents,
      edges: edges(),
      from: 0,
      preview: stand(),
      run: "20261219T060000Z",
      say: () => undefined,
      sourceIssue: async () => "ACME-90",
      standIn: "ACME-12",
    });
    expect(toppedUp).toEqual([{ added: 2, document: PRIVATE_DOCUMENT, written: false }]);
    expect(seen.map(({ method, path }) => `${method} ${path}`)).toEqual([
      "POST /api/v1/artifacts/pv-notes/edits",
    ]);
    expect(seen[0]?.body).toMatchObject({
      ops: [
        {
          after: "end",
          markdown:
            "Added paragraph 1, which names no issue.\n\nAdded paragraph 2, which names no issue.",
          op: "insert",
        },
      ],
    });
    const issue = {
      documents: counts,
      kinds: compareCounts(RERUN_COUNTS, RERUN_COUNTS, RERUN_COUNTS),
      spec: null,
      stand_in: "ACME-12",
      topped_up: toppedUp,
      tuples: { before: null, last: null, rounds: [], target: 0 },
    };
    expect(
      JSON.parse(seededLine({ issues: [issue], reader: "r", seconds: 1, writer: "s" }).slice(21))
    ).toMatchObject({ issues: [{ topped_up: [{ added: 2, document: PRIVATE_DOCUMENT }] }] });
    expect(standInSummary(issue)).toContain("; topped up 1 documents with 2 blocks, wrote 0; ");
  });

  test("a production source document with no stand-in document gets one, with its links and blocks, where a first run puts it, which the record then pairs", async () => {
    held.edges = SEEDED_EDGES;
    held.blocks = { "pv-notes": 4, "pv-plan": 6 };
    const documents = [
      { blocks: 6, links: 2, own: true, project: "ACME" },
      { blocks: 4, links: 1, own: false, project: PRIVATE_STAND_IN },
      { blocks: 50, links: 1, own: false, project: "ACME" },
    ];
    const counts = await documentCounts(stand(), "ACME-12", documents, edges());
    expect(counts[2]).toMatchObject({ document: null, verdict: "short" });
    seen.length = 0;
    const sourceIssues: string[] = [];
    const toppedUp = await topUpDocuments({
      counts,
      documents,
      edges: edges(),
      from: 0,
      preview: stand(),
      run: "20261219T060000Z",
      say: () => undefined,
      sourceIssue: async (project) => {
        sourceIssues.push(project);
        return "ACME-90";
      },
      standIn: "ACME-12",
    });
    const written = "dispatch://ACME-90/artifact/seeded-acme-12-20261219t060000z-1-md";
    expect(toppedUp).toEqual([{ added: 50, document: written, written: true }]);
    expect(sourceIssues).toEqual(["ACME"]);
    expect(seen.map(({ body, method, path }) => `${method} ${path} ${String(body?.name)}`)).toEqual(
      ["POST /api/v1/issues/ACME-90/artifacts seeded-acme-12-20261219t060000z-1.md"]
    );
    const paragraphs = String(seen[0]?.body?.content).split("\n\n");
    expect([paragraphs.length, paragraphs[0], paragraphs[1]]).toEqual([
      50,
      "Link 1: dispatch://ACME-12",
      "Seeded paragraph 1, which names no issue.",
    ]);
    // Once the preview has indexed it, the written document pairs with the document it stands in
    // for.
    const id = `00000000-0000-4000-8000-${String(made).padStart(12, "0")}`;
    held.edges = [...SEEDED_EDGES, blockEdge(written, id, "b1", "ACME-90")];
    held.blocks = { ...held.blocks, [id]: 50 };
    const after = await documentCounts(
      stand(),
      "ACME-12",
      documents,
      parseReferencesAnswer({ edges: held.edges })
    );
    expect(after[2]).toMatchObject({ document: written, preview: 50, verdict: "met" });
  });

  test("a rerun whose stand-in documents all hold production's blocks tops up nothing", async () => {
    held.edges = SEEDED_EDGES;
    held.blocks = { "pv-notes": 4, "pv-plan": 6 };
    const documents = [
      { blocks: 6, links: 2, own: true, project: "ACME" },
      { blocks: 4, links: 1, own: false, project: PRIVATE_STAND_IN },
    ];
    const counts = await documentCounts(stand(), "ACME-12", documents, edges());
    const toppedUp = await topUpDocuments({
      counts,
      documents,
      edges: edges(),
      from: 0,
      preview: stand(),
      run: "20261219T060000Z",
      say: () => undefined,
      sourceIssue: async () => "ACME-90",
      standIn: "ACME-12",
    });
    expect(toppedUp).toEqual([]);
    expect(seen.filter(({ method }) => method !== "GET")).toEqual([]);
  });

  test("a stand-in's own spec short of production's spec blocks gets the blocks it lacks, and a met one nothing", async () => {
    held.specs = { "ACME-12": "pv-spec" };
    expect(
      await topUpSpec(stand(), "ACME-12", { preview: 49, production: 49, verdict: "met" })
    ).toBeUndefined();
    expect(seen).toEqual([]);
    const toppedUp = await topUpSpec(stand(), "ACME-12", {
      preview: 46,
      production: 49,
      verdict: "short",
    });
    expect(toppedUp).toEqual({ added: 3, document: "dispatch://ACME-12/spec", written: false });
    expect(seen.map(({ method, path }) => `${method} ${path}`)).toEqual([
      "GET /api/v1/issues/ACME-12",
      "POST /api/v1/artifacts/pv-spec/edits",
    ]);
    const ops = (seen[1]?.body?.ops ?? []) as { markdown: string }[];
    expect(ops[0]?.markdown.split("\n\n")).toHaveLength(3);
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
      "--timestamps",
      "pod/preview",
    ]);
    expect(options).toMatchObject({
      keys: [
        { key: "PRODA-481", tuples: 4890 },
        { key: "PRODA-1098", tuples: 0 },
      ],
      logCommand: ["kubectl", "logs", "--timestamps", "pod/preview"],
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

describe("the seeder's reads of production", () => {
  const RATE_LIMITED =
    "error: the secrets broker refused the projected service-account token AGENT_SECRETS_MACHINE_TOKEN_FILE names: HTTP 429 invalid_request: RATE_LIMITED: too many token requests; try again later; trading again in 10 s (1 failed, the first 0 s ago)";

  test("a read the broker rate-limits is sent again after the wait the refusal names, and its answer is read", async () => {
    const answers: ({ body: unknown } | { refusal: string })[] = [
      { refusal: RATE_LIMITED },
      { refusal: RATE_LIMITED.replace("in 10 s", "in 4 s") },
      { body: [1, 2, 3] },
    ];
    const waits: number[] = [];
    const answer = await throughRateLimit(
      async () => answers.shift() ?? { refusal: "no answer left" },
      async (ms) => {
        waits.push(ms);
      }
    );
    expect(answer).toEqual({ body: [1, 2, 3] });
    expect(waits).toEqual([10_000, 4_000]);
  });

  test("a read the broker could not be reached for is sent again after a minute, and its answer is read", async () => {
    const answers: ({ body: unknown } | { refusal: string })[] = [
      {
        refusal: "BROKER_UNAVAILABLE: the secrets broker cannot be reached; try again in a minute",
      },
      { body: [1] },
    ];
    const waits: number[] = [];
    const answer = await throughRateLimit(
      async () => answers.shift() ?? { refusal: "no answer left" },
      async (ms) => {
        waits.push(ms);
      }
    );
    expect(answer).toEqual({ body: [1] });
    expect(waits).toEqual([60_000]);
  });

  test("any other refusal is answered at once, and a rate limit that never lifts is answered as the refusal", async () => {
    const waits: number[] = [];
    const sleep = async (ms: number) => {
      waits.push(ms);
    };
    expect(
      await throughRateLimit(
        async () => ({ refusal: "ARTIFACT_NOT_FOUND: artifact not found" }),
        sleep
      )
    ).toEqual({ refusal: "ARTIFACT_NOT_FOUND: artifact not found" });
    expect(waits).toEqual([]);
    expect(await throughRateLimit(async () => ({ refusal: RATE_LIMITED }), sleep)).toEqual({
      refusal: RATE_LIMITED,
    });
    expect(waits.reduce((sum, ms) => sum + ms, 0)).toBeGreaterThanOrEqual(300_000);
  });
});
