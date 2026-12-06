import { afterAll, beforeAll, expect, spyOn, test } from "bun:test";
import { writeFileSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { restoreEnvironment } from "@legion/test-fixtures/environment";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import type { Server } from "bun";

import { type ClassReport, main } from "../../scripts/search-speed";
import { nearestRank, searchQueryClasses } from "../../scripts/search-speed-input";
import { rowLimit, runBounded } from "./bounded-subprocess";

// Each row drives the command's own `main` against a stand-in Dispatch this file serves on
// loopback, and reads what reached the stand-in and the lines the command printed. The wall
// times are the machine's, so no row reads an exit status that a slow run could change: a row
// reads `failures`, and the exit status only where a failure decides it.

const script = fileURLToPath(new URL("../../scripts/search-speed.ts", import.meta.url));
const commit = "0123456789abcdef0123456789abcdef01234567";
const token = "stand-in-token";
const directory = temporaryDirectory("search-speed");
restoreEnvironment(["DISPATCH_SEARCH_QUERIES", "DISPATCH_EXPECTED_COMMIT", "DISPATCH_TOKEN_FILE"]);

/** Twenty queries of each class, as the private file holds them. The keys are issue keys, so
 *  the command checks that each answer leads with the key's own issue. */
const queries = Object.fromEntries(
  searchQueryClasses.map((queryClass) => [
    queryClass,
    Array.from({ length: 20 }, (_, index) =>
      queryClass === "keys" ? `CORE-${index + 1}` : `${queryClass} query ${index + 1}`
    ),
  ])
) as Record<(typeof searchQueryClasses)[number], string[]>;

/** The `took_ms` the stand-in answers for a query: its place in its class, 1 to 20. Each query
 *  is sent twice, so a class's 40 answers carry 1, 1, 2, 2 … 20, 20, whose 50th percentile by
 *  nearest rank is the 20th, 10, and whose 95th is the 38th, 19. */
const tookOf = new Map(
  Object.values(queries).flatMap((list) => list.map((q, index) => [q, index + 1] as const))
);

const filterNames = ["project", "status", "author", "updated_since"] as const;

interface StandIn {
  /** The rows the stand-in answers for a query. */
  readonly hits: (q: string) => { id: string; kind: string }[];
  /** The `filters` the stand-in answers for the filters a request sent. */
  readonly echo: (sent: Record<string, string>) => Record<string, string>;
}

/** What the stand-in answers unless a row says otherwise: a key's own issue first for a key, an
 *  issue for anything else, and every filter sent written back as the route writes it back,
 *  updated_since as another spelling of the same instant. */
const usual: StandIn = {
  hits: (q) => [{ id: q.startsWith("CORE-") ? q : "CORE-1", kind: "issue" }],
  echo: (sent) =>
    sent.updated_since === undefined
      ? sent
      : { ...sent, updated_since: new Date(sent.updated_since).toISOString() },
};
let standIn = usual;
/** Every path the stand-in was asked for, and the query of every search, since the last run. */
let asked: string[] = [];
let searches: URLSearchParams[] = [];

function answer(request: Request): Response {
  const url = new URL(request.url);
  asked.push(url.pathname);
  if (url.pathname === "/healthz") return Response.json({ commit });
  if (url.pathname !== "/api/v1/search/results") return new Response(null, { status: 404 });
  if (request.headers.get("authorization") !== `Bearer ${token}`)
    return new Response(null, { status: 401 });
  searches.push(url.searchParams);
  const q = url.searchParams.get("q") ?? "";
  const sent = Object.fromEntries(
    filterNames.flatMap((name) => {
      const value = url.searchParams.get(name);
      return value === null ? [] : [[name, value]];
    })
  );
  return Response.json({
    results: standIn.hits(q),
    total: null,
    total_capped: false,
    took_ms: tookOf.get(q),
    query: { operators: [], broadened: false },
    filters: standIn.echo(sent),
    degraded: null,
  });
}

let server: Server<undefined>;
beforeAll(() => {
  writeFileSync(join(directory, "queries.json"), JSON.stringify(queries));
  writeFileSync(join(directory, "token"), `${token}\n`);
  server = Bun.serve({ hostname: "127.0.0.1", port: 0, fetch: answer });
});
afterAll(() => server.stop(true));

/** Runs `main` with `--base` the stand-in and then `args`, the stand-in answering as `answers`
 *  says, and gives back the exit status, the report lines after the build's line, and the query
 *  of each search sent. */
async function run(
  args: string[],
  answers: Partial<StandIn> = {}
): Promise<{ status: number; lines: ClassReport[]; sent: URLSearchParams[] }> {
  process.env.DISPATCH_SEARCH_QUERIES = join(directory, "queries.json");
  process.env.DISPATCH_EXPECTED_COMMIT = commit;
  process.env.DISPATCH_TOKEN_FILE = join(directory, "token");
  standIn = { ...usual, ...answers };
  asked = [];
  searches = [];
  const printed: string[] = [];
  const log = spyOn(console, "log").mockImplementation((line: unknown) => {
    printed.push(String(line));
  });
  try {
    const status = await main(["--base", server.url.origin, ...args]);
    expect(JSON.parse(printed[0] ?? "null")).toEqual({ origin: server.url.origin, commit });
    return { status, lines: printed.slice(1).map((line) => JSON.parse(line)), sent: searches };
  } finally {
    log.mockRestore();
    standIn = usual;
  }
}

/** The tier and class of each line, in the order printed, and the lines one tier prints. */
const shape = (lines: readonly ClassReport[]): string[][] =>
  lines.map((line) => [line.mode, line.queryClass]);
const each = (mode: string): string[][] =>
  searchQueryClasses.map((queryClass) => [mode, queryClass]);

test("--mode keyword sends keywords_only=true alone, --mode whole sends none, and no --mode runs both", async () => {
  const keyword = await run(["--mode", "keyword"]);
  expect(shape(keyword.lines)).toEqual(each("keyword"));
  expect(keyword.sent).toHaveLength(200);
  expect(keyword.sent.every((query) => query.getAll("keywords_only").join() === "true")).toBe(true);

  const whole = await run(["--mode", "whole"]);
  expect(shape(whole.lines)).toEqual(each("whole"));
  expect(whole.sent).toHaveLength(200);
  expect(whole.sent.some((query) => query.has("keywords_only"))).toBe(false);

  const both = await run([]);
  expect(shape(both.lines)).toEqual([...each("keyword"), ...each("whole")]);
  expect(both.sent.map((query) => query.get("keywords_only"))).toEqual([
    ...Array(200).fill("true"),
    ...Array(200).fill(null),
  ]);
  for (const { lines } of [keyword, whole, both])
    for (const line of lines) expect([line.failures, line.degraded]).toEqual([0, 0]);
});

test("--count none sends count=none, and a run without it sends no count", async () => {
  const none = await run(["--mode", "keyword", "--count", "none"]);
  expect(none.sent).toHaveLength(200);
  expect(none.sent.every((query) => query.getAll("count").join() === "none")).toBe(true);
  expect(none.lines.map((line) => line.count)).toEqual(Array(5).fill("none"));

  const unset = await run(["--mode", "keyword"]);
  expect(unset.sent.some((query) => query.has("count"))).toBe(false);
  expect(unset.lines.map((line) => line.count)).toEqual(Array(5).fill(null));
});

test("each --filter reaches every request, and each line names the filters", async () => {
  const filters = {
    project: "CORE",
    status: "in_progress",
    author: "alice",
    updated_since: "2026-11-01T00:00:00Z",
  };
  const { lines, sent } = await run([
    "--mode",
    "whole",
    ...Object.entries(filters).flatMap(([name, value]) => ["--filter", `${name}=${value}`]),
  ]);
  expect(sent).toHaveLength(200);
  for (const query of sent)
    for (const [name, value] of Object.entries(filters))
      expect(query.getAll(name)).toEqual([value]);
  // The stand-in wrote updated_since back as 2026-11-01T00:00:00.000Z, the same instant.
  for (const line of lines) {
    expect(line.filters).toEqual(filters);
    expect(line.failures).toBe(0);
  }
});

test("an answer whose filters leave out a filter sent is a failure", async () => {
  const { status, lines } = await run(["--mode", "keyword", "--filter", "project=CORE"], {
    echo: () => ({}),
  });
  expect(lines.map((line) => line.failures)).toEqual(Array(5).fill(40));
  expect(status).toBe(1);
});

test("without a filter an empty page or another issue first is a failure, and under one neither is", async () => {
  const empty = await run(["--mode", "keyword"], { hits: () => [] });
  expect(empty.lines.map((line) => line.failures)).toEqual(Array(5).fill(40));
  expect(empty.status).toBe(1);

  const otherIssue = await run(["--mode", "keyword"], {
    hits: () => [{ id: "CORE-999", kind: "issue" }],
  });
  expect(otherIssue.lines.map((line) => [line.queryClass, line.failures])).toEqual(
    searchQueryClasses.map((queryClass) => [queryClass, queryClass === "keys" ? 40 : 0])
  );

  const filtered = await run(["--mode", "keyword", "--filter", "status=done"], {
    hits: () => [],
  });
  expect(filtered.lines.map((line) => line.failures)).toEqual(Array(5).fill(0));
});

test("each line gives took_ms's 50th and 95th percentile beside the wall time's", async () => {
  const { lines } = await run(["--mode", "whole"]);
  expect(lines).toHaveLength(5);
  for (const line of lines) {
    expect([line.n, line.tookP50Ms, line.tookP95Ms]).toEqual([40, 10, 19]);
    expect(line.p50Ms).toBeGreaterThan(0);
    expect(line.p50Ms).toBeLessThanOrEqual(line.p95Ms);
  }
  expect(nearestRank([5, 1, 4, 2, 3], 50)).toBe(3);
  expect(nearestRank([5, 1, 4, 2, 3], 95)).toBe(5);
  expect(() => nearestRank([], 50)).toThrow("No measurements.");
});

test(
  "an option, mode, count or filter the command does not take is refused before it sends anything",
  async () => {
    asked = [];
    const base = ["--base", server.url.origin];
    const refusals: [string[], string][] = [
      [[...base, "--bogus"], "--bogus"],
      [[...base, "stray"], "stray"],
      [[], "--base"],
      [[...base, "--mode", "fast"], '--mode takes keyword or whole, not "fast"'],
      [[...base, "--count", "capped"], '--count takes only none, not "capped"'],
      [[...base, "--filter", "kind=issue"], 'not "kind"'],
      [[...base, "--filter", "project"], '--filter project has no "="'],
      [[...base, "--filter", "project="], "--filter project= needs a value"],
      [[...base, "--filter", "updated_since=yesterday"], "needs an RFC 3339 time, not yesterday"],
      [[...base, "--filter", "project=A", "--filter", "project=B"], "--filter names project twice"],
    ];
    for (const [args, message] of refusals) await expect(main(args)).rejects.toThrow(message);
    expect(asked).toEqual([]);

    // The command itself prints the refusal and exits 1.
    const { code, stderr } = await runBounded({
      argv: [process.execPath, script, "--bogus"],
      bound: "short",
      from: import.meta.url,
    });
    expect([code, stderr]).toEqual([1, "Unknown option '--bogus'\n"]);
  },
  rowLimit("short")
);
