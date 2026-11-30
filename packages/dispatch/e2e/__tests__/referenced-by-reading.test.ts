import { describe, expect, test } from "bun:test";
import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";

import shapes from "../../../envoy/internal/dispatch/refs/testdata/referenced-by-source-shapes.json";
import { sourceKey } from "../../web/src/features/refs/referenced-by-sources";
import { newestTimeFirst } from "../../web/src/lib/timestamps";
import { linkCounts, linkSources, seedPlan } from "../preview-links-seed";
import {
  type AccessLogLine,
  expectedFirstPage,
  figures,
  linesByUserAgent,
  parseAccessLogLine,
  parseReferencesAnswer,
  readUserAgent,
  surfaceRows,
} from "../referenced-by-reading";

/**
 * `referenced-by-reading.ts` times the first page of an issue's Referenced by list by the access
 * log of the server that answered it, and `preview-links-seed.ts` fills a preview up to
 * production's links. Both read what production writes: the access log, whose lines this file
 * reads from captures of production (scrubbed, `fixtures/access-log-lines*.txt`), and
 * `GET /api/v1/references`' answer, whose edges it reads from the shapes the Go case
 * `TestReferencedBySourceKeysAreTheDrawnGroups` reads (`refs/testdata/referenced-by-source-shapes.json`,
 * read where it is).
 */

const FIXTURES = join(import.meta.dir, "fixtures");

/** One capture of the access log, and what it holds: its request lines, its other lines (a
 *  line of another message, or of another container), and the pods its prefixes name. A new
 *  capture is one more row here. */
interface AccessLogCase {
  readonly file: string;
  readonly requestLines: number;
  readonly otherLines: number;
  readonly pods: readonly string[];
}

const ACCESS_LOGS: readonly AccessLogCase[] = [
  // The record's 105 reads of today's whole read, from one pod's container, with no prefix.
  { file: "access-log-lines.txt", otherLines: 0, pods: [], requestLines: 105 },
  // Five minutes of c-production's own command, two pods and their containers, each line with
  // its `[pod/<pod>/<container>]` prefix.
  {
    file: "access-log-lines-all-pods.txt",
    otherLines: 14,
    pods: ["dispatch-0000000000-aaaaa", "dispatch-0000000000-bbbbb"],
    requestLines: 24,
  },
];

function fixtureLines(file: string): string[] {
  return readFileSync(join(FIXTURES, file), "utf8")
    .split("\n")
    .filter((line) => line !== "");
}

function requestLinesOf(file: string): AccessLogLine[] {
  return fixtureLines(file).flatMap((line) => parseAccessLogLine(line) ?? []);
}

const NUMBER_FIELDS = [
  "status",
  "elapsed_ms",
  "bytes",
  "db_ms",
  "db_calls",
  "db_wait_ms",
  "roster_wait_ms",
] as const;

describe("the access-log parser", () => {
  test("has a case for every access-log capture in the fixtures", () => {
    const captures = readdirSync(FIXTURES).filter((name) => /^access-log-lines.*\.txt$/.test(name));
    expect(captures.sort()).toEqual(ACCESS_LOGS.map((row) => row.file).sort());
  });

  describe.each([...ACCESS_LOGS])("$file", (row) => {
    test("reads every request line with each field the reading reads, and skips every other line", () => {
      const lines = fixtureLines(row.file);
      const parsed = lines.map((line) => ({ line, read: parseAccessLogLine(line) }));
      const requests = parsed.filter(({ read }) => read !== undefined);
      expect(requests.length).toBe(row.requestLines);
      expect(lines.length - requests.length).toBe(row.otherLines);
      for (const { line, read } of parsed) {
        expect(read !== undefined).toBe(line.includes('msg="dispatch: request" '));
        if (read === undefined) continue;
        for (const field of NUMBER_FIELDS) expect(Number.isInteger(read[field])).toBe(true);
        expect(read.method).toBe("GET");
        expect(read.route.startsWith("/api/v1/")).toBe(true);
        expect(read.path.startsWith("/api/v1/")).toBe(true);
        expect(read.user_agent).not.toBe("");
        expect(Number.isNaN(Date.parse(read.time))).toBe(false);
      }
    });

    test("names the pod and the container of each prefixed line", () => {
      const requests = requestLinesOf(row.file);
      expect([...new Set(requests.flatMap((read) => read.pod ?? []))].sort()).toEqual([
        ...row.pods,
      ]);
      for (const read of requests) {
        expect(read.container).toBe(row.pods.length === 0 ? undefined : "envoy-dispatch");
      }
    });
  });

  test("matches each of the record's 105 reads to its one line, and its figures are the record's", () => {
    const byAgent = linesByUserAgent(requestLinesOf("access-log-lines.txt"));
    // The record's reads: 5 warm-up reads (#-4 to #0) and 30 timed ones of each issue, each with
    // a user agent of its own.
    const reads = ["ACME-481", "ACME-1196", "ACME-1098"].flatMap((key) =>
      Array.from({ length: 35 }, (_, index) => ({
        agent: `acme-6838-cause/20261130T135740Z refs ${key} #${index - 4}`,
        key,
        n: index - 4,
      }))
    );
    expect(reads.map(({ agent }) => byAgent.get(agent)?.length ?? 0)).toEqual(reads.map(() => 1));
    expect([...byAgent.keys()].sort()).toEqual(reads.map(({ agent }) => agent).sort());
    const timed = (key: string) =>
      reads
        .filter((read) => read.key === key && read.n >= 1)
        .map(({ agent }) => byAgent.get(agent)?.[0]?.elapsed_ms ?? Number.NaN);
    // The record's part 1: median / p90 / max of elapsed_ms over the 30 timed reads.
    expect(figures(timed("ACME-481"))).toEqual({ max: 3989, median: 2664.5, p90: 3054 });
    expect(figures(timed("ACME-1196"))).toEqual({ max: 2595, median: 1904.5, p90: 2302 });
    expect(figures(timed("ACME-1098"))).toEqual({ max: 1348, median: 734.5, p90: 1161 });
  });

  test("reads a line of c-production's command whole: its prefix, a bare user agent and every field", () => {
    const [first] = requestLinesOf("access-log-lines-all-pods.txt");
    expect(first).toEqual({
      bytes: 18779,
      container: "envoy-dispatch",
      db_calls: 15,
      db_ms: 48,
      db_wait_ms: 0,
      elapsed_ms: 49,
      method: "GET",
      path: "/api/v1/issues/BETA-1941",
      pod: "dispatch-0000000000-aaaaa",
      roster_wait_ms: 0,
      route: "/api/v1/issues/{key}",
      status: 200,
      time: "2026-11-30T15:56:07.768Z",
      user_agent: "Python-urllib/3.13",
    });
  });

  test("reads a user agent written quoted, where it holds a space", () => {
    const agents = requestLinesOf("access-log-lines-all-pods.txt").map((read) => read.user_agent);
    expect(agents).toContain("dispatch/21.41.1 (@sjawhar/pi-envoy)");
    expect(agents).toContain(
      "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/158.0.0.0 Safari/537.36"
    );
  });

  test("reads a user agent the log clipped at 256 bytes, quoted or bare, with its escapes", () => {
    const line = (agent: string) =>
      `time=2026-11-30T15:56:07.768Z level=INFO msg="dispatch: request" method=GET route=/api/v1/references path=/api/v1/references caller_kind=token user_agent=${agent} status=200 elapsed_ms=49 bytes=18779 db_ms=48 db_calls=15 db_wait_ms=0 roster_wait_ms=0`;
    const spaced = `${"a b ".repeat(63)}a\\"bc`;
    expect(parseAccessLogLine(line(`"${spaced}"`))?.user_agent).toBe(`${"a b ".repeat(63)}a"bc`);
    expect(parseAccessLogLine(line(`"${spaced}"`))?.user_agent.length).toBe(256);
    expect(parseAccessLogLine(line("x".repeat(256)))?.user_agent).toBe("x".repeat(256));
    expect(parseAccessLogLine(line('"tab\\there \\u00e9\\x41"'))?.user_agent).toBe("tab\there éA");
  });

  test("skips a line whose message only starts with the request line's", () => {
    expect(
      parseAccessLogLine(
        'time=2026-11-30T15:56:07.768Z level=WARN msg="dispatch: request authenticated with a previous shared agent token" entry=1 user_agent=agent/1 path=/api/v1/whoami'
      )
    ).toBeUndefined();
  });

  test("gives each read a user agent of its own that the log keeps whole", () => {
    const agent = readUserAgent("20261130T135740Z", "reference-rows", "details", "ACME-481", -4);
    expect(agent).toBe(
      "referenced-by-reading/20261130T135740Z reference-rows details ACME-481 #-4"
    );
    expect(new TextEncoder().encode(agent).length).toBeLessThanOrEqual(256);
  });
});

/** The issue the shapes point at, and its edges as `GET /api/v1/references?to=dispatch://ACME-481`
 *  answers them: every shape and the two edges of the one source, newest first. */
const ISSUE = "ACME-481";
const SHAPE_EDGES = [
  ...shapes.shapes.map((shape) => shape.edge),
  ...Object.values(shapes.same_source),
].sort((a, b) => newestTimeFirst(a.created_at, b.created_at));
const ANSWER = {
  edges: SHAPE_EDGES,
  node: { id: ISSUE, kind: "issue", ref: `dispatch://${ISSUE}` },
};

/** Each row of a list by its node, newest first. */
function nodesOf(rows: readonly { readonly node: { readonly id: string } }[]): string[] {
  return rows.map((row) => row.node.id);
}

const HEADER_ROWS = [
  "comment/a3f7e8c2-e13a-4bfe-b93c-0031b61ab205#b1",
  "ACME-6776/verification-md#a9940d8f-da3d-4542-9a22-bb3350c5f56d",
  "ask/39adf780-d65a-42ed-a550-5800ff1ea8db#b1",
  "bc6f7399-35af-4b39-9685-1fa3cb66e553",
  "message/e9e1f350-77aa-480d-a309-c119bfc7649e#b1",
  "ACME-6779",
  // The document attached to the issue, and its block, are one source: the block, its newest
  // link, places the source, and the attachment follows it.
  "ACME-481/plan-md#e4b3d9f6-cecc-4bec-9a40-9486c0fd8471",
  "21e2855f-7e97-4386-9862-b5ca187cfadc",
  "ACME/doc-2#4a40a372-3739-495d-9cc1-bc2c9ec601c4",
  "comment/b55d46a9-e485-456f-8213-e525043d8341#b1",
  "ACME-673",
];

describe("the reading of GET /api/v1/references' answer", () => {
  test("lists today's header's rows: every drawn edge, source by source, newest source first", () => {
    const edges = parseReferencesAnswer(ANSWER);
    expect(edges.length).toBe(11);
    expect(nodesOf(surfaceRows(edges, ISSUE, "header"))).toEqual(HEADER_ROWS);
  });

  test("lists Details' rows without the issue's own asks, comments and messages", () => {
    const rows = surfaceRows(parseReferencesAnswer(ANSWER), ISSUE, "details");
    expect(nodesOf(rows)).toEqual(HEADER_ROWS.filter((id) => !id.startsWith("comment/a3f7e8c2")));
  });

  test("counts a source's citing nodes over all its rows where the page's end cuts it", () => {
    const rows = surfaceRows(parseReferencesAnswer(ANSWER), ISSUE, "header");
    const page = expectedFirstPage(rows, 7);
    expect(nodesOf(page.items)).toEqual(HEADER_ROWS.slice(0, 7));
    expect(page.more).toBe(true);
    expect(page.count).toBe(11);
    expect(page.sources.at(-1)).toEqual({ key: "dispatch://ACME-481/artifact/plan-md", nodes: 2 });
    expect(page.sources.map((source) => source.nodes)).toEqual([1, 1, 1, 1, 1, 1, 2]);
    expect(expectedFirstPage(rows, 20).more).toBe(false);
  });

  test("leaves out an edge of a kind, or from a node kind, the page does not draw", () => {
    const [first] = SHAPE_EDGES;
    const newer = [
      { ...first, kind: "a-kind-a-newer-build-names" },
      { ...first, node: { ...first.node, id: "D-1", kind: "decision" } },
    ];
    const edges = parseReferencesAnswer({ ...ANSWER, edges: [...newer, ...SHAPE_EDGES] });
    expect(nodesOf(surfaceRows(edges, ISSUE, "header"))).toEqual(HEADER_ROWS);
  });

  test("refuses an answer that is not one", () => {
    expect(() => parseReferencesAnswer({ node: ANSWER.node })).toThrow();
    expect(() => parseReferencesAnswer({ ...ANSWER, edges: [{ kind: "mentions" }] })).toThrow();
    expect(parseReferencesAnswer({ ...ANSWER, edges: null })).toEqual([]);
  });
});

describe("the seeder's reading of production's links", () => {
  test("counts the links by source kind and source project", () => {
    expect(linkCounts(parseReferencesAnswer(ANSWER))).toEqual({
      "ask part": { ACME: 1 },
      "attached document": { ACME: 2 },
      blocker: { ACME: 1 },
      "child issue": { ACME: 1 },
      "comment block": { ACME: 2 },
      "document block": { ACME: 3 },
      "message block": { ACME: 1 },
    });
  });

  test("counts a source of another project under that project", () => {
    const edges = SHAPE_EDGES.map((edge) =>
      edge.node.id.startsWith("ACME/doc-2")
        ? { ...edge, node: { ...edge.node, project: "BETA" } }
        : edge
    );
    expect(linkCounts(parseReferencesAnswer({ ...ANSWER, edges }))["document block"]).toEqual({
      ACME: 2,
      BETA: 1,
    });
  });

  test("groups the links into the sources the list draws, each with its links of each kind", () => {
    const sources = linkSources(parseReferencesAnswer(ANSWER), ISSUE);
    expect(sources.length).toBe(10);
    expect(sources.find((source) => source.key === "dispatch://ACME-481/artifact/plan-md")).toEqual(
      {
        key: "dispatch://ACME-481/artifact/plan-md",
        links: { "attached document": 1, "document block": 1 },
        newest: "2026-11-30T07:06:05.252748Z",
        own: true,
        project: "ACME",
      }
    );
    expect(sources.filter((source) => source.own).map((source) => source.key)).toEqual([
      "dispatch://ACME-481/comment/a3f7e8c2-e13a-4bfe-b93c-0031b61ab205",
      "dispatch://ACME-481/artifact/doc-1",
      "dispatch://ACME-481/artifact/plan-md",
    ]);
  });

  test("writes, oldest first, the sources a preview that copied the issue lacks, up to production's counts", () => {
    const edges = parseReferencesAnswer(ANSWER);
    const sources = linkSources(edges, ISSUE);
    // A preview that holds the issue's own comment, its two documents and its child, as the
    // preview's loader copies an issue: the child at its own key.
    const held = new Set(
      sources
        .filter((source) => source.own || source.key === "dispatch://ACME-6779")
        .map((source) => source.key)
    );
    const previewCounts = linkCounts(edges.filter((edge) => held.has(sourceKey(edge))));
    const plan = seedPlan(
      sources,
      linkCounts(edges),
      previewCounts,
      new Set(["dispatch://ACME-6779"])
    );
    expect(plan.map((entry) => [entry.key, entry.links])).toEqual([
      ["dispatch://ACME-673", { blocker: 1 }],
      [
        "dispatch://ACME/artifact/doc-3/comment/b55d46a9-e485-456f-8213-e525043d8341",
        { "comment block": 1 },
      ],
      ["dispatch://ACME/artifact/doc-2", { "document block": 1 }],
      ["dispatch://ACME-3369/message/e9e1f350-77aa-480d-a309-c119bfc7649e", { "message block": 1 }],
      ["dispatch://ACME-1196/ask/39adf780-d65a-42ed-a550-5800ff1ea8db", { "ask part": 1 }],
      ["dispatch://ACME-6776/artifact/verification-md", { "document block": 1 }],
    ]);
  });

  test("writes nothing where the preview holds production's counts", () => {
    const edges = parseReferencesAnswer(ANSWER);
    expect(
      seedPlan(linkSources(edges, ISSUE), linkCounts(edges), linkCounts(edges), new Set())
    ).toEqual([]);
  });
});
