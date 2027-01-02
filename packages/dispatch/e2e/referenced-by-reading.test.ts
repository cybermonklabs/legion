import { describe, expect, test } from "bun:test";
import {
  appendFileSync,
  existsSync,
  mkdtempSync,
  readdirSync,
  readFileSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

import type { GraphEdge } from "@legion/contracts";
import { asTheWholeReadNames } from "./page-links";
import {
  type AccessLogLine,
  expectedFirstPage,
  figures,
  linesByUserAgent,
  p90Failure,
  p90NotOverFailure,
  parseAccessLogLine,
  parseReferencesAnswer,
  readUserAgent,
  sourceProject,
  surfaceRows,
} from "./referenced-by-reading";
import { SHAPE_EDGES, SHAPES_ANSWER, SHAPES_ISSUE } from "./referenced-by-source-shapes";

const FIXTURES = join(import.meta.dir, "fixtures");

interface AccessLogCase {
  readonly file: string;
  readonly requestLines: number | undefined;
  readonly otherLines: number | undefined;
  readonly pods: readonly string[] | undefined;
  readonly container: string | undefined;
}

const ACCESS_LOGS: readonly AccessLogCase[] = [
  {
    container: undefined,
    file: "access-log-lines.txt",
    otherLines: 0,
    pods: [],
    requestLines: 105,
  },
  {
    container: "envoy-dispatch",
    file: "access-log-lines-all-pods.txt",
    otherLines: 14,
    pods: ["dispatch-0000000000-aaaaa", "dispatch-0000000000-bbbbb"],
    requestLines: 24,
  },
  {
    container: undefined,
    file: "access-log-lines-preview.txt",
    otherLines: undefined,
    pods: undefined,
    requestLines: undefined,
  },
];

function fixtureLines(file: string): string[] {
  const path = join(FIXTURES, file);
  if (!existsSync(path)) {
    throw new Error(
      `${file} is missing from e2e/fixtures: forty lines of a seeded preview's pod (\`kubectl logs pod/<pod>\`), scrubbed as production's captures are`
    );
  }
  return readFileSync(path, "utf8")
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
    expect(
      ACCESS_LOGS.map((row) => row.file).filter((file) => !captures.includes(file)),
      "a capture this file has a case for is missing from the fixtures"
    ).toEqual([]);
    expect(captures.sort()).toEqual(ACCESS_LOGS.map((row) => row.file).sort());
  });

  describe.each([...ACCESS_LOGS])("$file", (row) => {
    test("reads every request line with each field the reading reads, and skips every other line", () => {
      const lines = fixtureLines(row.file);
      const parsed = lines.map((line) => ({ line, read: parseAccessLogLine(line) }));
      const requests = parsed.filter(({ read }) => read !== undefined);
      expect(requests.length).toBeGreaterThan(0);
      if (row.requestLines !== undefined) expect(requests.length).toBe(row.requestLines);
      if (row.otherLines !== undefined) expect(lines.length - requests.length).toBe(row.otherLines);
      for (const { line, read } of parsed) {
        expect(read !== undefined).toBe(
          line.includes('msg="dispatch: request" ') ||
            line.includes('"message":"dispatch: request",')
        );
        if (read === undefined) continue;
        for (const field of NUMBER_FIELDS) expect(Number.isInteger(read[field])).toBe(true);
        expect(read.route.startsWith("/")).toBe(true);
        expect(read.path.startsWith("/")).toBe(true);
        expect(Number.isNaN(Date.parse(read.time))).toBe(false);
      }
    });

    test("names the pod and the container of each prefixed line", () => {
      const requests = requestLinesOf(row.file);
      if (row.pods !== undefined) {
        expect([...new Set(requests.flatMap((read) => read.pod ?? []))].sort()).toEqual([
          ...row.pods,
        ]);
      }
      for (const read of requests) expect(read.container).toBe(row.container);
    });
  });

  test("matches each of the record's 105 reads to its one line, and its figures are the record's", () => {
    const byAgent = linesByUserAgent(requestLinesOf("access-log-lines.txt"));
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
    expect(figures(timed("ACME-481"))).toEqual({ max: 3989, median: 2664.5, p90: 3054 });
    expect(figures(timed("ACME-1196"))).toEqual({ max: 2595, median: 1904.5, p90: 2302 });
    expect(figures(timed("ACME-1098"))).toEqual({ max: 1348, median: 734.5, p90: 1161 });
  });

  test("matches a read of this script's own to its one line by its user agent, among other readers' lines", () => {
    const agent = readUserAgent("20261218T120000Z", "reference-rows", "header", "ACME-481", 1);
    const line = (userAgent: string, elapsed: number) =>
      `time=2026-12-18T12:00:01.000Z level=INFO msg="dispatch: request" method=GET route=/api/v2/reference-rows path=/api/v2/reference-rows user_agent="${userAgent}" status=200 elapsed_ms=${elapsed} bytes=100 db_ms=1 db_calls=1 db_wait_ms=0 roster_wait_ms=0`;
    const other = readUserAgent("20261218T120000Z", "reference-rows", "header", "ACME-481", 2);
    const byAgent = linesByUserAgent(
      [line("Bun/1.4.4", 7), line(agent, 41), line(other, 55)].flatMap(
        (text) => parseAccessLogLine(text) ?? []
      )
    );
    expect(byAgent.get(agent)?.map((read) => read.elapsed_ms)).toEqual([41]);
    expect(byAgent.get(other)?.map((read) => read.elapsed_ms)).toEqual([55]);
  });

  test("reads a line of production's command whole: its prefix, its user agent and every field", () => {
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

  test("reads a user agent that holds a space", () => {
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
    expect(parseAccessLogLine(line('"tab\\there \\u00e9"'))?.user_agent).toBe("tab\there é");
  });

  test("skips a line whose message only starts with the request line's, a line that is none, a line whose status is no number and a line whose quote never closes", () => {
    expect(
      parseAccessLogLine(
        'time=2026-11-30T15:56:07.768Z level=WARN msg="dispatch: request authenticated with a previous shared agent token" entry=1 user_agent=agent/1 path=/api/v1/whoami'
      )
    ).toBeUndefined();
    expect(parseAccessLogLine("PREVIEW-TUPLES ACME-12 4890")).toBeUndefined();
    expect(
      parseAccessLogLine(
        'time=2026-11-30T15:56:07.768Z level=INFO msg="dispatch: request" method=GET route=/api/v1/references path=/api/v1/references user_agent=a status=two elapsed_ms=49 bytes=18779 db_ms=48 db_calls=15 db_wait_ms=0 roster_wait_ms=0'
      )
    ).toBeUndefined();
    expect(
      parseAccessLogLine(
        'time=2026-11-30T15:56:07.768Z level=INFO msg="dispatch: request" method=GET route=/api/v1/references path=/api/v1/references user_agent="a b status=200 elapsed_ms=49 bytes=18779 db_ms=48 db_calls=15 db_wait_ms=0 roster_wait_ms=0'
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

const ISSUE = SHAPES_ISSUE;
const ANSWER = SHAPES_ANSWER;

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

  test("leaves out the rows of a project the reader may not read, and keeps every other", () => {
    const edges = parseReferencesAnswer({
      ...ANSWER,
      edges: SHAPE_EDGES.map((edge) =>
        edge.node.id === "ACME-673" || edge.node.id.startsWith("ACME/doc-2")
          ? { ...edge, node: { ...edge.node, issue_key: undefined, project: "ACMEPRIV" } }
          : edge
      ),
    });
    expect(edges.filter((edge) => sourceProject(edge) === "ACMEPRIV").length).toBe(2);
    const withheld = new Set(["ACMEPRIV"]);
    expect(nodesOf(surfaceRows(edges, ISSUE, "header", withheld))).toEqual(
      HEADER_ROWS.filter((id) => id !== "ACME-673" && !id.startsWith("ACME/doc-2"))
    );
    expect(nodesOf(surfaceRows(edges, ISSUE, "header"))).toEqual(HEADER_ROWS);
    expect(expectedFirstPage(surfaceRows(edges, ISSUE, "details", withheld), 20).count).toBe(8);
  });

  test("reads a source's project from its node, else from its issue, else none", () => {
    const [first] = SHAPE_EDGES as [GraphEdge, ...GraphEdge[]];
    expect(sourceProject({ ...first, node: { ...first.node, project: "BETA" } })).toBe("BETA");
    expect(
      sourceProject({ ...first, node: { ...first.node, issue_key: "GAMMA-3", project: undefined } })
    ).toBe("GAMMA");
    expect(
      sourceProject({ ...first, node: { ...first.node, issue_key: undefined, project: undefined } })
    ).toBe("-");
  });

  test("counts a source's citing nodes over all its rows where the page's end cuts it", () => {
    const rows = surfaceRows(parseReferencesAnswer(ANSWER), ISSUE, "header");
    const page = expectedFirstPage(rows, 7);
    expect(nodesOf(page.items)).toEqual(HEADER_ROWS.slice(0, 7));
    expect(page.more).toBe(true);
    expect(page.count).toBe(11);
    expect(page.sources.at(-1)).toEqual({
      key: "dispatch://ACME-481/artifact/plan-md",
      nodes: 2,
      rows: 2,
    });
    expect(page.sources.map((source) => source.nodes)).toEqual([1, 1, 1, 1, 1, 1, 2]);
    expect(expectedFirstPage(rows, 20).more).toBe(false);
  });

  test("leaves out an edge of a kind, or from a node kind, the page does not draw", () => {
    const [first] = SHAPE_EDGES as [GraphEdge, ...GraphEdge[]];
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

test("a page's links take the names of the whole read, and a page that holds one of those names already is refused", () => {
  const [shape] = SHAPE_EDGES as [GraphEdge, ...GraphEdge[]];
  const link = (kind: string, source: GraphEdge["node"]["kind"]): GraphEdge => ({
    ...shape,
    kind,
    node: { ...shape.node, kind: source },
  });
  expect(
    asTheWholeReadNames([
      link("needs", "issue"),
      link("needs", "component"),
      link("part_of", "artifact"),
      link("replies_to", "comment"),
    ]).map(({ kind }) => kind)
  ).toEqual(["blocked_by", "depends_on", "attached_to", "replies_to"]);
  expect(() => asTheWholeReadNames([link("mentions", "issue"), link("blocked_by", "issue")])).toThrow(
    "blocked_by"
  );
});

describe("the reading's timing verdict", () => {
  const [shape] = SHAPE_EDGES as [GraphEdge, ...GraphEdge[]];
  const waiting: GraphEdge = {
    ...shape,
    kind: "blocked_by",
    node: { ...shape.node, id: "ACME-14", kind: "issue", ref: "dispatch://ACME-14" },
  };

  test("accepts a p90 at the bound despite a slower last read, and rejects a p90 just over it", () => {
    const atBound = [10, 10, 10, 10, 10, 10, 10, 10, 200, 900];
    expect(p90Failure("FIRST-PAGE", "ACME-12 header", atBound, 200)).toBeUndefined();
    expect(p90Failure("FIRST-PAGE", "ACME-12 details", [199.5], 200)).toBeUndefined();
    expect(
      p90Failure("COUNT-READ", "ACME-12", [10, 10, 10, 10, 10, 10, 10, 10, 201, 900], 200)
    ).toBe("COUNT-READ-OVER-200 ACME-12 p90=201");
    expect(p90Failure("COUNT-READ", "ACME-12", [200.5], 200)).toBe(
      "COUNT-READ-OVER-200 ACME-12 p90=200.5"
    );
  });

  test("rejects missing, negative and non-finite timings rather than qualifying them", () => {
    for (const values of [[], [-1], [Number.NaN], [Number.POSITIVE_INFINITY]]) {
      expect(p90Failure("COUNT-READ", "ACME-12", values, 200)).toMatch(
        /^COUNT-READ-UNTIMED ACME-12 /
      );
    }
  });

  test("holds the control to a p90 over its floor: just over it passes, at it fails despite a slower last read, and a missing timing fails", () => {
    expect(
      p90NotOverFailure("WHOLE-READ", "ACME-12", [10, 10, 10, 10, 10, 10, 10, 10, 201, 900], 200)
    ).toBeUndefined();
    expect(
      p90NotOverFailure("WHOLE-READ", "ACME-12", [10, 10, 10, 10, 10, 10, 10, 10, 200, 900], 200)
    ).toBe("WHOLE-READ-NOT-OVER-200 ACME-12 p90=200");
    expect(p90NotOverFailure("WHOLE-READ", "ACME-12", [], 200)).toBe(
      "WHOLE-READ-UNTIMED ACME-12 elapsed_ms=none"
    );
  });

  for (const row of [
    { header: 200, details: 200, headerCount: 200, detailsCount: 200, whole: 201, failure: null },
    {
      header: 201,
      details: 200,
      headerCount: 200,
      detailsCount: 200,
      whole: 201,
      failure: "FIRST-PAGE-OVER-200 ACME-12 header p90=201",
    },
    {
      header: 200,
      details: 201,
      headerCount: 200,
      detailsCount: 200,
      whole: 201,
      failure: "FIRST-PAGE-OVER-200 ACME-12 details p90=201",
    },
    {
      header: 200,
      details: 200,
      headerCount: 201,
      detailsCount: 200,
      whole: 201,
      failure: "COUNT-READ-OVER-200 ACME-12 header p90=201",
    },
    {
      header: 200,
      details: 200,
      headerCount: 200,
      detailsCount: 201,
      whole: 201,
      failure: "COUNT-READ-OVER-200 ACME-12 details p90=201",
    },
    {
      header: 200,
      details: 200,
      headerCount: 200,
      detailsCount: 200,
      whole: 200,
      failure: "WHOLE-READ-NOT-OVER-200 ACME-12 p90=200",
    },
  ]) {
    test(row.failure === null
      ? "the command qualifies all required p90s at 200 ms, the control's whole read over 200 ms and the other issue's not, prints the control's line, and still names slower reads"
      : `the command fails its aggregate verdict and exit for ${row.failure}`, async () => {
      const directory = mkdtempSync(join(tmpdir(), "referenced-by-reading-"));
      const logPath = join(directory, "access.log");
      writeFileSync(logPath, "");
      const server = Bun.serve({
        hostname: "127.0.0.1",
        port: 0,
        fetch(request) {
          const url = new URL(request.url);
          if (url.pathname === "/auth/_dev/signin") {
            return new Response(null, {
              headers: { "Set-Cookie": "dsession=reader; Path=/", Location: "/" },
              status: 302,
            });
          }
          const agent = request.headers.get("User-Agent") ?? "";
          const n = Number(agent.slice(agent.lastIndexOf("#") + 1));
          const timed: Record<string, number> =
            url.searchParams.get("to") === "dispatch://ACME-12"
              ? {
                  "/api/v2/reference-row-count":
                    url.searchParams.get("surface") === "header"
                      ? row.headerCount
                      : row.detailsCount,
                  "/api/v2/reference-rows":
                    url.searchParams.get("surface") === "header" ? row.header : row.details,
                  "/api/v1/references": row.whole,
                }
              : {};
          const bound = timed[url.pathname];
          const elapsed = bound === undefined ? 10 : n === 10 ? 900 : n === 9 ? bound : 10;
          appendFileSync(
            logPath,
            `time=2026-12-18T12:00:01.000Z level=INFO msg="dispatch: request" method=GET route=${url.pathname} path=${url.pathname} user_agent="${agent}" status=200 elapsed_ms=${elapsed} bytes=100 db_ms=1 db_calls=1 db_wait_ms=0 roster_wait_ms=0\n`
          );
          if (url.pathname === "/api/v2/reference-row-count") {
            return Response.json({ count: 1 });
          }
          if (url.pathname === "/api/v2/reference-rows") {
            const { more, sources } = expectedFirstPage([waiting], 20);
            return Response.json({ items: [{ ...waiting, kind: "needs" }], more, sources });
          }
          if (url.pathname === "/api/v1/references") return Response.json({ edges: [waiting] });
          return new Response(null, { status: 404 });
        },
      });
      try {
        const child = Bun.spawn(
          [
            process.execPath,
            join(import.meta.dir, "referenced-by-reading.ts"),
            server.url.origin,
            "ACME-13",
            "ACME-12",
            "--control",
            "ACME-12",
            "--warmups",
            "0",
            "--reads",
            "10",
            "--log-wait",
            "5",
            "--",
            process.execPath,
            "-e",
            `process.stdout.write(require("node:fs").readFileSync(${JSON.stringify(logPath)}, "utf8"))`,
          ],
          { stderr: "pipe", stdout: "pipe" }
        );
        const [stdout, stderr, exit] = await Promise.all([
          new Response(child.stdout).text(),
          new Response(child.stderr).text(),
          child.exited,
        ]);
        const lines = stdout.split("\n");
        const closing = lines.find((line) => line.startsWith("REFERENCED-BY-READING "));
        expect(closing, `${stdout}\n${stderr}`).toBeDefined();
        const report = JSON.parse((closing ?? "").slice("REFERENCED-BY-READING ".length));
        expect(exit, `${stdout}\n${stderr}`).toBe(row.failure === null ? 0 : 1);
        expect(report.ok).toBe(row.failure === null);
        expect(lines.filter((line) => line.includes("-OVER-"))).toEqual(
          row.failure === null ? [] : [row.failure]
        );
        expect(lines.filter((line) => line.startsWith("WHOLE-READ-CONTROL "))).toEqual([
          `WHOLE-READ-CONTROL ACME-12 p90=${row.whole} over-200=${row.whole > 200}`,
        ]);
        expect(report.issues["ACME-12"].header.figures).toEqual({
          max: 900,
          median: 10,
          p90: row.header,
        });
        expect(report.issues["ACME-12"].details.figures).toEqual({
          max: 900,
          median: 10,
          p90: row.details,
        });
        expect(report.issues["ACME-12"].header.count.figures).toEqual({
          max: 900,
          median: 10,
          p90: row.headerCount,
        });
        expect(report.issues["ACME-12"].details.count.figures).toEqual({
          max: 900,
          median: 10,
          p90: row.detailsCount,
        });
        expect(report.issues["ACME-12"].whole.figures).toEqual({
          max: 900,
          median: 10,
          p90: row.whole,
        });
        expect(report.issues["ACME-13"].whole.figures).toEqual({ max: 10, median: 10, p90: 10 });
        expect(lines).toContain("SLOW ACME-12 header #10 elapsed_ms=900");
        expect(lines).toContain("SLOW ACME-12 details #10 elapsed_ms=900");
      } finally {
        server.stop(true);
        rmSync(directory, { force: true, recursive: true });
      }
    }, 30_000);
  }

  for (const { control, refusal, what } of [
    {
      control: [],
      refusal: "name the control issue: --control <KEY>, one of the issues read",
      what: "no --control",
    },
    {
      control: ["--control"],
      refusal: "Option '--control <value>' argument missing",
      what: "a --control that names no issue",
    },
    {
      control: ["--control", "ACME-99"],
      refusal: "--control ACME-99 is none of the issues read",
      what: "a --control that names none of the issues read",
    },
  ]) {
    test(`the command refuses ${what} as a usage error, before any read`, async () => {
      const child = Bun.spawn(
        [
          process.execPath,
          join(import.meta.dir, "referenced-by-reading.ts"),
          "http://127.0.0.1:9",
          "ACME-12",
          "ACME-13",
          ...control,
          "--",
          "true",
        ],
        { stderr: "pipe", stdout: "pipe" }
      );
      const [stdout, stderr, exit] = await Promise.all([
        new Response(child.stdout).text(),
        new Response(child.stderr).text(),
        child.exited,
      ]);
      expect(exit, stderr).toBe(2);
      expect(stdout).toBe("");
      expect(stderr).toContain(`referenced-by-reading: ${refusal}\n`);
      expect(stderr).toContain("--control <KEY>");
    });
  }
});
