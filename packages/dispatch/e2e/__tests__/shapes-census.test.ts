/** The census of production (`e2e/shapes/census.ts`, dispatch://INFRA-7740/spec R1) and the file it
 *  writes, `e2e/shapes/census.json`, which `e2e/shapes.ts` reads.
 *
 *  The rows that read the committed file hold what R1 says the file holds, and three rows hold the
 *  routes of `shapes/read.ts` to the committed OpenAPI document of `/api/v2`. The other rows run the
 *  census against a `Bun.serve` stand-in that answers each read from an answer captured from
 *  production (`fixtures/shapes-census/`, whose README names the command that captured each file
 *  and the jq filter that reduced it) and records each request it was sent. The stand-in's event
 *  log is the two captured pages of `GET /api/v2/events` around the UTC midnight that began
 *  2026-12-04, where the event of id 2003615, dated 2026-12-03T23:59:59.533844Z, stands above the
 *  events of ids 2003606 to 2003614, each dated on 2026-12-04.
 */

import { afterAll, expect, test } from "bun:test";
import { existsSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { loopbackHost } from "@legion/test-fixtures/loopback-host";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import type { Server } from "bun";

import {
  type Census,
  type CensusRead,
  countDayEvents,
  takeCensus,
  validateCensus,
} from "../shapes/census";
import { dispatchReader, ROUTES, routePattern } from "../shapes/read";
import { rowLimit, runBounded } from "./bounded-subprocess";

const dispatchPackage = fileURLToPath(new URL("../..", import.meta.url));
const scratch = temporaryDirectory("shapes-census");

/** Every count path of `census.json`, a list's entries written `[]`: the five entries of the
 *  INFRA-3862-shaped subject issue, the projects, the Inbox, the roster, the day's events, the
 *  priorities, the INFRA-1196-shaped issue's kinds and the three copies' kinds. */
const CENSUS_KINDS = [
  "subject_issue.comments",
  "subject_issue.candidates",
  "subject_issue.asks",
  "subject_issue.block_asks",
  "subject_issue.spec_bytes",
  "project_issues",
  "project_open_issues",
  "projects[].issues",
  "projects[].open_issues",
  "roster_agents",
  "other_open_asks",
  "reader_waiting_asks",
  "day_events",
  "priorities",
  "largest_issue.requirements",
  "largest_issue.decisions",
  "largest_issue.questions",
  "largest_issue.headings",
  "largest_issue.paragraphs",
  "largest_issue.tables",
  "largest_issue.checks",
  "largest_issue.plan_tasks",
  "largest_issue.children",
  "largest_issue.asks",
  "largest_issue.answered_asks",
  "largest_issue.resolved_asks",
  "largest_issue.posts",
  "largest_issue.replies",
  "largest_issue.text_comments",
  "largest_issue.messages",
  "copies.most_comments.comments",
  "copies.most_comments.asks",
  "copies.most_comments.messages",
  "copies.most_comments.documents",
  "copies.most_comments.document_blocks",
  "copies.most_comments.largest_document_blocks",
  "copies.most_comments.files",
  "copies.most_parts.comments",
  "copies.most_parts.asks",
  "copies.most_parts.messages",
  "copies.most_parts.documents",
  "copies.most_parts.document_blocks",
  "copies.most_parts.largest_document_blocks",
  "copies.most_parts.files",
  "copies.p99_parts.comments",
  "copies.p99_parts.asks",
  "copies.p99_parts.messages",
  "copies.p99_parts.documents",
  "copies.p99_parts.document_blocks",
  "copies.p99_parts.largest_document_blocks",
  "copies.p99_parts.files",
] as const;

/** The issue keys a committed file may name: those `main` and #7051 already name. */
const NAMED_KEYS: readonly string[] = [
  "INFRA-663",
  "INFRA-3149",
  "INFRA-1098",
  "INFRA-1196",
  "INFRA-3862",
  "INFRA-7103",
  "INFRA-7690",
  "INFRA-6727",
  "INFRA-6722",
  "INFRA-7740",
];

/** The string fields a census file holds; every other value is a count. */
const STRING_FIELDS: readonly string[] = [
  "date",
  "source",
  "taken_at",
  "release_commit",
  "method",
  "path",
  "query",
];

/** The committed census, read afresh by each row that reads it. */
function committedCensus(): unknown {
  return JSON.parse(readFileSync(new URL("../shapes/census.json", import.meta.url), "utf8"));
}

/** `value[name]` where `value` is an object, else undefined. */
function at(value: unknown, name: string): unknown {
  return typeof value === "object" && value !== null ? Reflect.get(value, name) : undefined;
}

/** The value at a dotted path (`copies.most_parts.files`), undefined where any step is missing. */
function atPath(value: unknown, path: string): unknown {
  return path.split(".").reduce<unknown>((node, name) => at(node, name), value);
}

/** Whether `value` is a whole number of 0 or more. */
function isCount(value: unknown): boolean {
  return typeof value === "number" && Number.isSafeInteger(value) && value >= 0;
}

/** Every entry path of a census (an object holding `count`), the census's own `census` member
 *  apart, each list index written `[]` and each element's path beside it. */
function entryPaths(node: unknown, path: readonly string[] = []): { kind: string; path: string }[] {
  if (Array.isArray(node)) {
    return node.flatMap((element, index) =>
      entryPaths(element, [...path, String(index)]).map((found) => ({
        kind: found.kind.replace(`${path.join(".")}.${index}`, `${path.join(".")}[]`),
        path: found.path,
      }))
    );
  }
  if (typeof node === "object" && node !== null) {
    if ("count" in node) return [{ kind: path.join("."), path: path.join(".") }];
    return Object.entries(node)
      .filter(([name]) => path.length > 0 || name !== "census")
      .flatMap(([name, child]) => entryPaths(child, [...path, name]));
  }
  return [{ kind: path.join("."), path: path.join(".") }];
}

/** Every string of a census with the name of the field that holds it. */
function strings(node: unknown, field = ""): { field: string; text: string }[] {
  if (typeof node === "string") return [{ field, text: node }];
  if (Array.isArray(node)) return node.flatMap((element) => strings(element, field));
  if (typeof node === "object" && node !== null) {
    return Object.entries(node).flatMap(([name, child]) => strings(child, name));
  }
  return [];
}

/** A census file's faults as `census.json holds counts only` names them: a login, a URL other
 *  than a `dispatch://` link, a host name, a string field that is no date, source, census time,
 *  commit or read, and an issue key `main` and #7051 do not name. */
function nonCounts(census: unknown): string[] {
  const faults: string[] = [];
  for (const { field, text } of strings(census)) {
    if (!STRING_FIELDS.includes(field)) faults.push(`the field ${field} holds a string`);
    // The `@v<n>` of a dispatch:// link names a version, as #7051's sources write
    // dispatch://INFRA-7690/spec@v4, and is no login.
    const withoutLinks = text.replace(/dispatch:\/\/\S+/g, "dispatch-link");
    if (/[A-Za-z0-9._%+-]+@[A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)+/.test(withoutLinks)) {
      faults.push(`${field} holds a login: ${JSON.stringify(text)}`);
    }
    if (/:\/\//.test(withoutLinks)) faults.push(`${field} holds a URL: ${JSON.stringify(text)}`);
    if (/\b(?:[a-z0-9-]+\.)+(?:com|net|org|io|dev|app|cloud|internal|local|ai|co)\b/i.test(text)) {
      faults.push(`${field} holds a host name: ${JSON.stringify(text)}`);
    }
    for (const key of text.match(/\b[A-Z][A-Z0-9]*-\d+\b/g) ?? []) {
      if (!NAMED_KEYS.includes(key)) faults.push(`${field} names the key ${key}`);
    }
  }
  return faults;
}

/** The faults of `census.json holds every kind the shapes take`: each kind `CENSUS_KINDS` names
 *  that is missing or not a whole number of 0 or more, and each path the list does not name. */
function inventoryFaults(census: unknown): string[] {
  const faults: string[] = [];
  for (const kind of CENSUS_KINDS) {
    const [list, part] = kind.split("[].");
    if (part !== undefined) {
      const entries = atPath(census, list ?? "");
      if (!Array.isArray(entries)) {
        faults.push(`${list} is no list`);
        continue;
      }
      entries.forEach((entry, index) => {
        if (!isCount(at(at(entry, part), "count"))) {
          faults.push(`${list}.${index}.${part} is missing or no count of 0 or more`);
        }
      });
    } else if (!isCount(at(atPath(census, kind), "count"))) {
      faults.push(`${kind} is missing or no count of 0 or more`);
    }
  }
  for (const { kind, path } of entryPaths(census)) {
    if (!(CENSUS_KINDS as readonly string[]).includes(kind)) {
      faults.push(`${path} is no kind CENSUS_KINDS names`);
    }
  }
  return faults;
}

const fixtures = new URL("./fixtures/shapes-census/", import.meta.url);

/** One captured answer, as `fixtures/shapes-census/README.md` reduced it. */
function fixture(name: string): unknown {
  return JSON.parse(readFileSync(new URL(`${name}.json`, fixtures), "utf8"));
}

/** The project `projects.json` lists as KEY-10: the largest, whose issues the stand-in answers
 *  from `project-issues-largest.json`; every other project's from `project-issues-other.json`. */
const LARGEST_PROJECT = "KEY-10";

/** The fixture that answers each read the census makes, by the route's pattern and the query as
 *  the census records it. The answers of one route hold no key, so they answer every issue. */
const ANSWERS: Readonly<Record<string, string>> = {
  "/api/v2/deploys?repo=cybermonklabs/legion": "deploys",
  "/api/v2/projects?limit=200": "projects",
  "/api/v2/asks?limit=200&state=open": "asks-open",
  "/api/v2/agents?limit=1": "agents",
  "/api/v2/priorities?limit=1": "priorities",
  "/api/v2/issues/{key}/artifacts?include=blocks&limit=20": "issue-artifacts-0",
  "/api/v2/issues/{key}/artifacts?include=blocks&limit=20&offset=20": "issue-artifacts-20",
  "/api/v2/issues/{key}/artifacts?include=blocks&limit=20&offset=40": "issue-artifacts-40",
  "/api/v2/issues/{key}/checks?limit=1": "issue-checks",
  "/api/v2/issues?limit=1&parent={key}": "issue-children",
  "/api/v2/issues/{key}/asks?limit=1&state=all": "issue-asks-all",
  "/api/v2/issues/{key}/asks?limit=1&state=answered": "issue-asks-answered",
  "/api/v2/issues/{key}/asks?limit=1&state=resolved": "issue-asks-resolved",
  "/api/v2/issues/{key}/comments?limit=200": "issue-comments-0",
  "/api/v2/issues/{key}/comments?limit=200&offset=200": "issue-comments-200",
  "/api/v2/issues/{key}/comments?limit=200&offset=400": "issue-comments-400",
  "/api/v2/issues/{key}/comments?limit=1": "issue-comments-total",
  "/api/v2/issues/{key}/messages?limit=1": "issue-messages",
  "/api/v2/issues/{key}/decisions?limit=1": "issue-decisions",
};

/** The route patterns the stand-in serves, most specific first. */
const PATTERNS = [
  "/api/v2/projects/{key}/issues",
  "/api/v2/issues/{key}/artifacts",
  "/api/v2/issues/{key}/checks",
  "/api/v2/issues/{key}/asks",
  "/api/v2/issues/{key}/comments",
  "/api/v2/issues/{key}/messages",
  "/api/v2/issues/{key}/decisions",
  "/api/v2/deploys",
  "/api/v2/projects",
  "/api/v2/asks",
  "/api/v2/agents",
  "/api/v2/priorities",
  "/api/v2/events",
  "/api/v2/issues",
];

/** The query parameters whose value names a row: an event id or an issue key. */
const NAMING: Readonly<Record<string, string>> = { after: "{id}", before: "{id}", parent: "{key}" };

/** The bearer the stand-in takes; any other request is answered 401. */
const STAND_IN_TOKEN = "stand-in-bearer";

/** One event of the stand-in's log. */
interface LoggedEvent {
  readonly id: number;
  readonly created_at: string;
}

/** The stand-in's event log: the two captured pages, by id. */
function eventLog(): LoggedEvent[] {
  return ["events-before-midnight", "events-after-midnight"]
    .flatMap((name) => at(fixture(name), "items") as LoggedEvent[])
    .sort((one, other) => one.id - other.id);
}

/** One request the stand-in was sent: its method, the route pattern it matched (its path where it
 *  matched none), its query as the census records one, the path and query it was sent with, and
 *  the status it answered. */
interface Recorded {
  readonly method: string;
  readonly pattern: string;
  readonly query: string;
  readonly sent: string;
  readonly status: number;
}

interface StandIn {
  readonly url: string;
  readonly requests: Recorded[];
  stop(): void;
}

/** A page of the event log as `GET /api/v2/events` answers one (`v2_logs.go:247-270`): `after`
 *  with `limit`, or `sort=-id` with `limit`; an `after` above the newest id is 400. */
function eventsAnswer(query: URLSearchParams): Response {
  const log = eventLog();
  const limit = Number(query.get("limit") ?? 1000);
  const after = query.get("after");
  if (query.get("sort") === "-id") {
    return Response.json({ items: log.slice(-limit).reverse(), limit, offset: 0, total: null });
  }
  if (after === null) return Response.json({ code: "INVALID_QUERY" }, { status: 400 });
  if (Number(after) > (log.at(-1)?.id ?? 0)) {
    return Response.json({ code: "POSITION_INVALID" }, { status: 400 });
  }
  const items = log.filter((event) => event.id > Number(after)).slice(0, limit);
  return Response.json({ items, limit, offset: 0, total: null });
}

/** A stand-in Dispatch that answers each read from its captured fixture, or from `replaced`,
 *  keyed as `ANSWERS` keys a read, and records each request it is sent. */
function startStandIn(replaced: Readonly<Record<string, unknown>> = {}): StandIn {
  const requests: Recorded[] = [];
  const answer = (request: Request): { response: Response; pattern: string; query: string } => {
    const url = new URL(request.url);
    const matched = PATTERNS.find((pattern) =>
      new RegExp(`^${pattern.replaceAll("{key}", "[^/]+")}$`).test(url.pathname)
    );
    const pattern = matched ?? url.pathname;
    const query = [...url.searchParams]
      .sort(([one], [other]) => one.localeCompare(other))
      .map(([name, value]) => `${name}=${NAMING[name] ?? value}`)
      .join("&");
    if (request.headers.get("authorization") !== `Bearer ${STAND_IN_TOKEN}`) {
      return { pattern, query, response: Response.json({ code: "UNAUTHORIZED" }, { status: 401 }) };
    }
    const read = `${pattern}?${query}`.replace(/\?$/, "");
    if (read in replaced) return { pattern, query, response: Response.json(replaced[read]) };
    if (pattern === "/api/v2/events") {
      return { pattern, query, response: eventsAnswer(url.searchParams) };
    }
    if (pattern === "/api/v2/projects/{key}/issues") {
      const projectKey = url.pathname.split("/")[4];
      const which = projectKey === LARGEST_PROJECT ? "largest" : "other";
      const name =
        query === "limit=1&open=true"
          ? `project-open-issues-${which}`
          : query === "limit=1"
            ? `project-issues-${which}`
            : undefined;
      if (name !== undefined) return { pattern, query, response: Response.json(fixture(name)) };
    }
    const name = ANSWERS[read];
    if (name !== undefined) return { pattern, query, response: Response.json(fixture(name)) };
    return {
      pattern,
      query,
      response: Response.json({ code: "NOT_CAPTURED", read }, { status: 404 }),
    };
  };
  const server: Server<undefined> = Bun.serve({
    hostname: loopbackHost(),
    port: 0,
    fetch(request) {
      const url = new URL(request.url);
      const { pattern, query, response } = answer(request);
      requests.push({
        method: request.method,
        pattern,
        query,
        sent: `${url.pathname}${url.search}`,
        status: response.status,
      });
      return response;
    },
  });
  return { requests, stop: () => server.stop(true), url: server.url.href.replace(/\/$/, "") };
}

/** The stand-in's records, each distinct `{method, path, query, status}` with how many requests
 *  had it, as a census's `reads` holds them, in one order. */
function tally(records: readonly Recorded[]): CensusRead[] {
  const reads = new Map<string, CensusRead>();
  for (const { method, pattern, query, status } of records) {
    const key = JSON.stringify([method, pattern, query, status]);
    const seen = reads.get(key);
    reads.set(key, { method, path: pattern, query, status, times: (seen?.times ?? 0) + 1 });
  }
  return [...reads.values()].sort((one, other) =>
    JSON.stringify(one).localeCompare(JSON.stringify(other))
  );
}

/** When the census runs on the stand-in: midday of 2026-12-04, so its day is 2026-12-03, the day
 *  that ends at the captured midnight. */
const STAND_IN_TAKEN_AT = new Date("2026-12-04T12:00:00Z");

/** One census of the stand-in, which the rows that read its counts share, and the stand-in it ran
 *  against. */
let shared: Promise<{ census: Census; standIn: StandIn }> | undefined;

function sharedCensus(): Promise<{ census: Census; standIn: StandIn }> {
  shared ??= (async () => {
    const standIn = startStandIn();
    const reader = dispatchReader({ baseUrl: standIn.url, token: STAND_IN_TOKEN });
    return { census: await takeCensus(reader, STAND_IN_TAKEN_AT), standIn };
  })();
  return shared;
}

afterAll(async () => {
  if (shared !== undefined) (await shared.catch(() => undefined))?.standIn.stop();
});

test("census.json names its census time, its release commit and each read", () => {
  const census = committedCensus();
  const takenAt = atPath(census, "census.taken_at");
  expect(
    typeof takenAt === "string" && /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}Z$/.test(takenAt)
  ).toBe(true);
  expect(Number.isNaN(Date.parse(String(takenAt)))).toBe(false);
  expect(String(atPath(census, "census.release_commit"))).toMatch(/^[0-9a-f]{40}$/);
  const reads = atPath(census, "census.reads");
  expect(Array.isArray(reads) && reads.length > 0, "census.reads holds at least one read").toBe(
    true
  );
  const wrong = (reads as unknown[]).flatMap((read) => {
    const shown = `${at(read, "method")} ${at(read, "path")}?${at(read, "query")}`;
    return [
      ...(at(read, "method") === "GET" ? [] : [`${shown} is no GET`]),
      ...(at(read, "status") === 200 ? [] : [`${shown} answered ${at(read, "status")}`]),
      ...((at(read, "times") as number) >= 1 && isCount(at(read, "times"))
        ? []
        : [`${shown} ran ${at(read, "times")} times`]),
    ];
  });
  expect(wrong).toEqual([]);
});

test("census.json holds every kind the shapes take, each a count of 0 or more", () => {
  expect(inventoryFaults(committedCensus())).toEqual([]);
});

test("the subject issue keeps its entries of 2026-11-29", () => {
  const subject = at(committedCensus(), "subject_issue");
  const kept = { asks: 57, block_asks: 3, candidates: 152, comments: 463, spec_bytes: 45_793 };
  for (const [kind, count] of Object.entries(kept)) {
    const entry = at(subject, kind);
    expect({ count: at(entry, "count"), date: at(entry, "date") }, kind).toEqual({
      count,
      date: "2026-11-29",
    });
    expect(String(at(entry, "source")), kind).toContain("dispatch://INFRA-7690/spec");
  }
  // R1's 60 asks of the INFRA-3862-shaped issue.
  expect(kept.asks + kept.block_asks).toBe(60);
});

test("the roster and the largest project are at least INFRA-7103's counts", () => {
  const census = committedCensus();
  const floors = { project_issues: 6_369, roster_agents: 1_616 };
  for (const [kind, floor] of Object.entries(floors)) {
    const entry = at(census, kind);
    const count = at(entry, "count");
    const source = String(at(entry, "source"));
    expect(isCount(count), `${kind} holds a count`).toBe(true);
    expect(count as number, kind).toBeGreaterThanOrEqual(floor);
    // Each source states what production answered, `total N`; below the floor the count is the
    // floor, and the source says so.
    const read = Number(/\btotal (\d+)\b/.exec(source)?.[1] ?? Number.NaN);
    expect(Number.isNaN(read), `${kind}'s source states the total it read`).toBe(false);
    if (read < floor) {
      expect(count, kind).toBe(floor);
      expect(source, kind).toMatch(/\bfloor\b/);
      expect(source, kind).toContain("INFRA-7103");
    } else {
      expect(count, kind).toBe(read);
    }
  }
});

test("census.json holds counts only", () => {
  // The scan finds each fault it names.
  expect(
    nonCounts({
      a: { source: "person@example.com reads https://dispatch.example.com/x for ACME-12" },
      title: "a title",
    })
  ).toEqual([
    'source holds a login: "person@example.com reads https://dispatch.example.com/x for ACME-12"',
    'source holds a URL: "person@example.com reads https://dispatch.example.com/x for ACME-12"',
    'source holds a host name: "person@example.com reads https://dispatch.example.com/x for ACME-12"',
    "source names the key ACME-12",
    "the field title holds a string",
  ]);
  expect(nonCounts({ source: "dispatch://INFRA-7690/spec@v4 R1" })).toEqual([]);
  expect(nonCounts(committedCensus())).toEqual([]);
});

test("validateCensus refuses each fault by name", () => {
  const committed = committedCensus();
  expect(() => validateCensus(committed)).not.toThrow();
  const firstRead = atPath(committed, "census.reads") as { path: string }[];
  const faults: [string, (census: Record<string, unknown>) => void, string[]][] = [
    [
      "a read with method POST",
      (census) => {
        Reflect.set((atPath(census, "census.reads") as object[])[0] ?? {}, "method", "POST");
      },
      ["POST", firstRead[0]?.path ?? "a path"],
    ],
    [
      "a missing agents count",
      (census) => Reflect.deleteProperty(census, "roster_agents"),
      ["roster_agents"],
    ],
    [
      "a count of -1",
      (census) => Reflect.set(at(census, "priorities") as object, "count", -1),
      ["priorities"],
    ],
    [
      "no taken_at",
      (census) => Reflect.deleteProperty(at(census, "census") as object, "taken_at"),
      ["taken_at"],
    ],
    [
      "no release_commit",
      (census) => Reflect.deleteProperty(at(census, "census") as object, "release_commit"),
      ["release_commit"],
    ],
  ];
  for (const [fault, plant, named] of faults) {
    const copy = structuredClone(committed) as Record<string, unknown>;
    plant(copy);
    let message = "";
    try {
      validateCensus(copy);
    } catch (error) {
      message = error instanceof Error ? error.message : String(error);
    }
    for (const name of named) expect(message, `${fault} is refused naming ${name}`).toContain(name);
  }
  // shapes.ts refuses the file it loads through the same function.
  const shapes = readFileSync(new URL("../shapes.ts", import.meta.url), "utf8");
  expect(shapes).toMatch(/import \{[^}]*\bvalidateCensus\b[^}]*\} from "\.\/shapes\/census";/);
  expect(shapes).toMatch(/\bvalidateCensus\(census\);/);
});

test(
  "the census with no bearer prints UNKNOWN for each kind and writes no file",
  async () => {
    const standIn = startStandIn();
    try {
      const empty = join(scratch, "empty-token");
      writeFileSync(empty, "");
      const out = join(scratch, "no-bearer.json");
      const run = await runBounded({
        argv: ["bun", "e2e/shapes/census.ts", "--out", out],
        bound: "short",
        cwd: dispatchPackage,
        env: {
          DISPATCH_TOKEN_FILE: empty,
          DISPATCH_URL: standIn.url,
          HOME: process.env.HOME ?? "",
          PATH: process.env.PATH ?? "",
        },
        from: import.meta.url,
      });
      expect(run.code, `${run.named} exited ${run.code}`).not.toBe(0);
      const unknown = run.stdout.split("\n").filter((line) => line.startsWith("UNKNOWN"));
      expect(unknown.sort()).toEqual(CENSUS_KINDS.map((kind) => `UNKNOWN ${kind}`).sort());
      expect(run.stderr).toContain("DISPATCH_TOKEN_FILE");
      expect(existsSync(out), "the census wrote no file").toBe(false);
      expect(standIn.requests, "the stand-in was sent no request").toEqual([]);
    } finally {
      standIn.stop();
    }
  },
  rowLimit("short")
);

test("the census sends GET alone, through one request function", async () => {
  const standIn = startStandIn();
  try {
    const reader = dispatchReader({ baseUrl: standIn.url, token: STAND_IN_TOKEN });
    await expect(reader.request("HEAD", "/api/v2/agents", { limit: 1 })).rejects.toThrow(
      "census sends GET alone, not HEAD /api/v2/agents"
    );
    expect(standIn.requests, "the refused HEAD reached no server").toEqual([]);
    const outcome = await takeCensus(reader, STAND_IN_TAKEN_AT).then(
      (census) => ({ census }),
      (error: unknown) => ({ error })
    );
    // Read before the census's own outcome, so a census that sent another method fails here,
    // naming that method, whatever the census made of the answer.
    expect(
      standIn.requests
        .filter((request) => request.method !== "GET")
        .map((request) => `${request.method} ${request.sent}`)
    ).toEqual([]);
    if ("error" in outcome) throw outcome.error;
    expect(standIn.requests.length).toBeGreaterThan(0);
    expect(
      [...outcome.census.census.reads].sort((one, other) =>
        JSON.stringify(one).localeCompare(JSON.stringify(other))
      )
    ).toEqual(tally(standIn.requests));
    expect(() => validateCensus(outcome.census)).not.toThrow();
  } finally {
    standIn.stop();
  }
});

test("each route is the GET its operationId names in the contract, as its reads record it", () => {
  expect(ROUTES).toEqual({
    agents: "/api/v2/agents",
    asks: "/api/v2/asks",
    deploys: "/api/v2/deploys",
    events: "/api/v2/events",
    issues: "/api/v2/issues",
    issueArtifacts: "/api/v2/issues/{key}/artifacts",
    issueAsks: "/api/v2/issues/{key}/asks",
    issueChecks: "/api/v2/issues/{key}/checks",
    issueComments: "/api/v2/issues/{key}/comments",
    issueMessages: "/api/v2/issues/{key}/messages",
    priorities: "/api/v2/priorities",
    projects: "/api/v2/projects",
    projectIssues: "/api/v2/projects/{key}/issues",
  });
});

test("an operationId the contract does not hold is refused by name", () => {
  expect(() => routePattern("getApiV2Nowhere")).toThrow(
    "dispatch-openapi-v2.json holds no operation getApiV2Nowhere"
  );
});

test("an operation that is not a GET is refused by its operationId", () => {
  expect(() => routePattern("postApiV2Issues")).toThrow(
    "the operation postApiV2Issues of dispatch-openapi-v2.json is POST /api/v2/issues, and the " +
      "census sends GET alone"
  );
});

/** Each kind of the census of the stand-in, with the count worked out by hand from the fixtures. */
const STAND_IN_KINDS: readonly [string, number][] = [
  // project-issues-largest.json: total 8136, the project KEY-10 (INFRA); above the floor 6,369.
  ["project_issues", 8_136],
  // project-open-issues-largest.json: total 2537.
  ["project_open_issues", 2_537],
  // agents.json: total 1263, below INFRA-7103's roster of 1,616, which the count takes.
  ["roster_agents", 1_616],
  // asks-open.json: total 134, less the subject issue's 60 asks.
  ["other_open_asks", 74],
  // asks-open.json: person-3 waits on 40 of the 134 rows, the most of any person.
  ["reader_waiting_asks", 40],
  // The day 2026-12-03: the 200 events of events-before-midnight.json, and of
  // events-after-midnight.json the event of id 2003615, dated 2026-12-03T23:59:59.533844Z.
  ["day_events", 201],
  // priorities.json: total 14.
  ["priorities", 14],
  // issue-artifacts-0.json's spec, its one item with primary true: 4 requirement blocks.
  ["largest_issue.requirements", 4],
  // No decision block in the spec.
  ["largest_issue.decisions", 0],
  // No ask block in the spec.
  ["largest_issue.questions", 0],
  // The spec's 8 heading blocks, 31 paragraph blocks and no table block.
  ["largest_issue.headings", 8],
  ["largest_issue.paragraphs", 31],
  ["largest_issue.tables", 0],
  // issue-checks.json: total 50.
  ["largest_issue.checks", 50],
  // The item of role plan in issue-artifacts-0.json: 1 plan_task block.
  ["largest_issue.plan_tasks", 1],
  // issue-children.json: total 78.
  ["largest_issue.children", 78],
  // issue-asks-all.json, issue-asks-answered.json and issue-asks-resolved.json: 63, 50 and 13.
  ["largest_issue.asks", 63],
  ["largest_issue.answered_asks", 50],
  ["largest_issue.resolved_asks", 13],
  // The 494 comments of issue-comments-0, -200 and -400.json: 226 with neither reply_to nor
  // anchor, 266 with a reply_to, and 2 with an anchor and no reply_to.
  ["largest_issue.posts", 226],
  ["largest_issue.replies", 266],
  ["largest_issue.text_comments", 2],
  // issue-messages.json: total 12.
  ["largest_issue.messages", 12],
  // Each copy reads the same answers: issue-comments-total.json total 9537; issue-asks-all.json
  // 63; issue-messages.json 12; the 42 items of issue-artifacts-0, -20 and -40.json, 30 of kind
  // doc holding 766 blocks, the largest (the item of role plan) 316, and 12 of kind file.
  ...["most_comments", "most_parts", "p99_parts"].flatMap((copy): [string, number][] => [
    [`copies.${copy}.comments`, 9_537],
    [`copies.${copy}.asks`, 63],
    [`copies.${copy}.messages`, 12],
    [`copies.${copy}.documents`, 30],
    [`copies.${copy}.document_blocks`, 766],
    [`copies.${copy}.largest_document_blocks`, 316],
    [`copies.${copy}.files`, 12],
  ]),
];

test.each(STAND_IN_KINDS)(
  "the census reads each kind from the captured answers: %s",
  async (kind, count) => {
    const { census } = await sharedCensus();
    expect(at(atPath(census, kind), "count")).toBe(count);
  }
);

test("the census reads each kind from the captured answers: projects", async () => {
  const { census } = await sharedCensus();
  // projects.json lists 25 projects. Every one but KEY-10 reads project-issues-other.json, total
  // 3042, and project-open-issues-other.json, total 2746.
  expect(
    census.projects.map((project) => [project.issues.count, project.open_issues.count])
  ).toEqual(Array.from({ length: 24 }, () => [3_042, 2_746]));
});

test("the census counts only spec decision blocks, not a legacy document or answered asks", async () => {
  // The Decisions route's captured total is 23. Neither it nor blocks in a non-primary document
  // contribute: only the two decision blocks added to the spec count.
  const page = structuredClone(fixture("issue-artifacts-0")) as {
    items: Record<string, unknown>[];
  };
  const spec = page.items.find((item) => item.kind === "doc" && item.primary);
  expect(spec, "the first page holds the spec").toBeDefined();
  if (spec !== undefined) {
    spec.blocks = [...(spec.blocks as unknown[]), { type: "decision" }, { type: "decision" }];
  }
  const plain = page.items.find(
    (item) => item.kind === "doc" && item.role === null && !item.primary
  );
  expect(plain, "the first page holds a plain document").toBeDefined();
  if (plain !== undefined) {
    plain.role = "decisions";
    plain.blocks = [{ type: "decision" }];
  }
  const standIn = startStandIn({ "/api/v2/issues/{key}/artifacts?include=blocks&limit=20": page });
  try {
    const reader = dispatchReader({ baseUrl: standIn.url, token: STAND_IN_TOKEN });
    const census = await takeCensus(reader, STAND_IN_TAKEN_AT);
    expect(census.largest_issue.decisions.count).toBe(2);
    expect(standIn.requests.filter((request) => request.pattern.endsWith("/decisions"))).toEqual(
      []
    );
  } finally {
    standIn.stop();
  }
});

test("the largest Inbox reads waiting_on_person", async () => {
  // The captured page holds two people with different counts, and more rows with one
  // waiting_on value (human, 128) than with one person (person-3, 40): waiting_on says whose
  // turn it is, not who waits.
  const items = at(fixture("asks-open"), "items") as {
    waiting_on: string;
    waiting_on_person: string;
  }[];
  const most = (values: string[]) =>
    Math.max(...[...new Set(values)].map((value) => values.filter((one) => one === value).length));
  expect(most(items.map((item) => item.waiting_on_person))).toBe(40);
  expect(most(items.map((item) => item.waiting_on))).toBe(128);
  expect(new Set(items.map((item) => item.waiting_on_person)).size).toBeGreaterThan(1);
  const { census } = await sharedCensus();
  expect(census.reader_waiting_asks.count).toBe(40);
});

test("the release commit is the commit of the dispatch row", async () => {
  const deploys = fixture("deploys") as {
    items: { program: string; commit: string }[];
    total: number;
  };
  const dispatchRow = deploys.items.find((row) => row.program === "dispatch");
  expect(deploys.items.length, "the answer holds other programs' rows").toBeGreaterThan(1);
  expect(
    deploys.items.filter((row) => row.program !== "dispatch" && row.commit !== dispatchRow?.commit)
      .length,
    "another program's row holds another commit"
  ).toBeGreaterThan(0);
  const { census } = await sharedCensus();
  expect(census.census.release_commit).toBe("7db24532eaa3c8c4a61b0e116f3ee6e60ffbc83f");
  expect(census.census.release_commit).toBe(dispatchRow?.commit ?? "");
  const withNone = { ...deploys, items: deploys.items.filter((row) => row.program !== "dispatch") };
  withNone.total = withNone.items.length;
  const withTwo = { ...deploys, items: [...deploys.items, { ...dispatchRow }] };
  withTwo.total = withTwo.items.length;
  for (const [answer, rows] of [
    [withNone, 0],
    [withTwo, 2],
  ] as const) {
    const standIn = startStandIn({ "/api/v2/deploys?repo=cybermonklabs/legion": answer });
    try {
      const reader = dispatchReader({ baseUrl: standIn.url, token: STAND_IN_TOKEN });
      await expect(takeCensus(reader, STAND_IN_TAKEN_AT)).rejects.toThrow(
        `${rows} rows of the program dispatch`
      );
    } finally {
      standIn.stop();
    }
  }
});

test("the day's events count each event by its date, wherever its id is", async () => {
  const minute = 60_000;
  const day = 86_400_000;
  const midnight = Date.parse("2026-12-04T00:00:00Z");
  const log = eventLog();
  const dated = (id: number) => Date.parse(log.find((event) => event.id === id)?.created_at ?? "");
  // The captured pages cross the midnight, and an event of 2026-12-03 stands above events of
  // 2026-12-04.
  expect(dated(2003615)).toBeLessThan(midnight);
  expect(dated(2003606)).toBeGreaterThanOrEqual(midnight);
  expect(log.length).toBe(400);
  const standIn = startStandIn();
  try {
    const reader = dispatchReader({ baseUrl: standIn.url, token: STAND_IN_TOKEN });
    /** The `after` of each page the scan read, `after={id}&limit=1000`, in order. */
    const scans = () =>
      standIn.requests
        .filter((request) => request.query === "after={id}&limit=1000")
        .map((request) =>
          Number(new URL(request.sent, "http://stand-in").searchParams.get("after"))
        );

    // 2026-12-04, with a bound of a minute. The event of 2026-12-03 above the day's first events
    // is not counted: 199 of the 200 events of events-after-midnight.json.
    const next = await countDayEvents(reader.request, {
      boundMs: minute,
      end: midnight + day,
      start: midnight,
    });
    expect(next).toBe(199);
    // The scan starts at an event dated before the day's start less the bound, and stops at the
    // empty page past the end of the log, since no event is dated at or after the day's end plus
    // the bound.
    const nextScans = scans();
    expect(dated(nextScans[0] ?? 0)).toBeLessThan(midnight - minute);
    expect(nextScans.at(-1)).toBe(log.at(-1)?.id);
    expect(nextScans.length).toBe(2);

    // 2026-12-03, with a bound of a minute. The event of the day above the next day's first
    // events is counted: the 200 events of events-before-midnight.json and the event of id
    // 2003615. No event is dated before the day's start less the bound, so the scan starts at
    // the log's start, and it stops at the first event dated at or after the day's end plus the
    // bound, 2003691 at 2026-12-04T00:01:00.11855Z, inside its first page: it reads no other.
    standIn.requests.length = 0;
    const previous = await countDayEvents(reader.request, {
      boundMs: minute,
      end: midnight,
      start: midnight - day,
    });
    expect(previous).toBe(201);
    expect(scans()).toEqual([0]);
  } finally {
    standIn.stop();
  }
});
