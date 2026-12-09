/** `bun run shapes:verify` (`e2e/shapes/verify.ts`): the comparison of each kind of
 *  a shape with what a stack's server read back (`compareShape`), and the reads that give each
 *  count (`readShape`), run against a `Bun.serve` stand-in.
 *
 *  The stand-in answers each read that only verify makes from an answer captured from a stack of
 *  the harness on the `ci` shape (`fixtures/shapes-verify/`, whose README names the command that
 *  captured each file), by the key the stack's subjects file names, and each read the census makes
 *  too from captured answers of production (`fixtures/shapes-census/`), whatever key it names, as the
 *  census's own stand-in answers them (`shapes-census.test.ts`). Its event log is the captured page
 *  of the day's events: the `ci` stack's 1,000 newest events, each dated on the subjects'
 *  `events_day` with a roster session as its actor.
 */

import { afterAll, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { loopbackHost } from "@legion/test-fixtures/loopback-host";
import type { Server } from "bun";

import { e2eAgentToken } from "../api";
import { readShapeSubjects } from "../harness-shape";
import { ci, empty, type ShapeCounts } from "../shapes";
import { dispatchReader } from "../shapes/read";
import {
  compareShape,
  countRosterDayEvents,
  readShape,
  type ShapeReading,
  wantedKinds,
} from "../shapes/verify";

const verifyFixtures = new URL("./fixtures/shapes-verify/", import.meta.url);
const censusFixtures = new URL("./fixtures/shapes-census/", import.meta.url);

/** One captured answer of `directory`. */
function fixture(directory: URL, name: string): unknown {
  return JSON.parse(readFileSync(new URL(`${name}.json`, directory), "utf8"));
}

/** The subjects file of the `ci` stack the answers were captured from, and of an `empty` one. */
const subjects = readShapeSubjects(fileURLToPath(new URL("subjects.json", verifyFixtures)));
const emptySubjects = readShapeSubjects(
  fileURLToPath(new URL("subjects-empty.json", verifyFixtures))
);

/** The answers captured from the `ci` stack, by the path and query the read sends, its values
 *  decoded. `subjects.json` names the keys: A is SHAPE-1, its spec's artifact the id below, the
 *  reader alice, and the copies SHAPE-5 to SHAPE-7. SHAPE-5's comments and messages, the copy of
 *  INFRA-663's, answer each copy's. */
const CAPTURED: Readonly<Record<string, string>> = {
  "/api/v2/issues/SHAPE-1/comments?limit=200": "subject-comments",
  "/api/v2/asks?limit=1&source=artifact:3e15f91c-879d-49a5-8d80-dd2fde9410d9": "subject-block-asks",
  "/api/v2/issues/SHAPE-1/artifacts?include=text&slug=spec": "subject-spec",
  "/api/v2/asks?limit=200&state=open&waiting_on=alice": "reader-waiting-asks",
  ...Object.fromEntries(
    ["SHAPE-5", "SHAPE-6", "SHAPE-7"].flatMap((key) => [
      [`/api/v2/issues/${key}/comments?limit=200`, "copy-comments"],
      [`/api/v2/issues/${key}/messages?limit=200`, "copy-messages"],
    ])
  ),
};

/** Captured answers of production, by the route's pattern and the query with each value that names a
 *  row written as its name, as the census records a read. They hold no key, so they answer every
 *  issue's read: the INFRA-1196-shaped issue's, each copy's and A's. */
const CENSUS: Readonly<Record<string, string>> = {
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
  "/api/v2/issues/{key}/messages?limit=1": "issue-messages",
  "/api/v2/issues/{key}/decisions?limit=1": "issue-decisions",
};

/** The route patterns whose second segment from the end is a key. */
const PATTERNS = [
  "/api/v2/projects/{key}/issues",
  "/api/v2/issues/{key}/artifacts",
  "/api/v2/issues/{key}/checks",
  "/api/v2/issues/{key}/asks",
  "/api/v2/issues/{key}/comments",
  "/api/v2/issues/{key}/messages",
  "/api/v2/issues/{key}/decisions",
];

/** The query parameters whose value names a row: an event id or an issue key. */
const NAMING: Readonly<Record<string, string>> = { after: "{id}", before: "{id}", parent: "{key}" };

/** One event of the stand-in's log. */
interface LoggedEvent {
  readonly id: number;
  readonly created_at: string;
  readonly actor: { readonly kind: string; readonly id: string };
}

/** The captured page of the day's events, newest first: a fixture of this file's own, which holds
 *  its `items` as `LoggedEvent`s. */
const capturedEvents: readonly LoggedEvent[] = (() => {
  const page = fixture(verifyFixtures, "day-events");
  const items =
    typeof page === "object" && page !== null && "items" in page && Array.isArray(page.items)
      ? page.items
      : [];
  return items as LoggedEvent[];
})();

interface StandIn {
  readonly url: string;
  /** Each request's path and query as it was sent, and the status it answered. */
  readonly requests: { readonly sent: string; readonly status: number }[];
  stop(): void;
}

/** A page of `log` as `GET /api/v2/events?sort=-id` answers one: newest first, below `before`
 *  where it is given. */
function eventsAnswer(log: readonly LoggedEvent[], query: URLSearchParams): Response {
  if (query.get("sort") !== "-id") return Response.json({ code: "NOT_CAPTURED" }, { status: 404 });
  const limit = Number(query.get("limit") ?? 1000);
  const before = Number(query.get("before") ?? Number.POSITIVE_INFINITY);
  const items = [...log]
    .sort((one, other) => other.id - one.id)
    .filter((event) => event.id < before)
    .slice(0, limit);
  return Response.json({ items, limit, offset: 0, total: null });
}

/** A stand-in Dispatch that takes the harness's agent bearer alone. With `empty` it answers every
 *  list as an empty Dispatch does; else it answers each read from its captured answer, and its
 *  event log is the captured page of the day's events with `below` under it. */
function startStandIn({
  below = [],
  answers = {},
  empty: emptyAnswers = false,
}: {
  readonly below?: readonly LoggedEvent[];
  readonly answers?: Readonly<Record<string, unknown>>;
  readonly empty?: boolean;
} = {}): StandIn {
  const requests: { sent: string; status: number }[] = [];
  const log = [...capturedEvents, ...below];
  const answer = (request: Request): Response => {
    if (request.headers.get("authorization") !== `Bearer ${e2eAgentToken}`) {
      return Response.json({ code: "UNAUTHORIZED" }, { status: 401 });
    }
    const url = new URL(request.url);
    const sorted = [...url.searchParams].sort(([one], [other]) => one.localeCompare(other));
    const sent = `${url.pathname}?${sorted.map(([name, value]) => `${name}=${value}`).join("&")}`;
    if (sent in answers) return Response.json(answers[sent]);
    if (emptyAnswers) {
      const limit = Number(url.searchParams.get("limit") ?? 50);
      const total = url.pathname === "/api/v2/events" ? null : 0;
      return Response.json({ items: [], limit, offset: 0, total });
    }
    if (url.pathname === "/api/v2/events") return eventsAnswer(log, url.searchParams);
    const captured = CAPTURED[sent];
    if (captured !== undefined) return Response.json(fixture(verifyFixtures, captured));
    const pattern =
      PATTERNS.find((each) =>
        new RegExp(`^${each.replace("{key}", "[^/]+")}$`).test(url.pathname)
      ) ?? url.pathname;
    const query = sorted.map(([name, value]) => `${name}=${NAMING[name] ?? value}`).join("&");
    if (pattern === "/api/v2/projects/{key}/issues") {
      // P reads production's largest project; every other project, M among them, its second.
      const which = url.pathname.split("/")[4] === subjects.project ? "largest" : "other";
      const open = query === "limit=1&open=true" ? "open-" : "";
      return Response.json(fixture(censusFixtures, `project-${open}issues-${which}`));
    }
    const census = CENSUS[`${pattern}?${query}`];
    if (census !== undefined) return Response.json(fixture(censusFixtures, census));
    return Response.json({ code: "NOT_CAPTURED", sent }, { status: 404 });
  };
  const server: Server<undefined> = Bun.serve({
    hostname: loopbackHost(),
    port: 0,
    fetch(request) {
      const url = new URL(request.url);
      const response = answer(request);
      requests.push({ sent: `${url.pathname}${url.search}`, status: response.status });
      return response;
    },
  });
  return { requests, stop: () => server.stop(true), url: server.url.href.replace(/\/$/, "") };
}

/** One reading of the stand-in, which the rows that read its counts share, and the stand-in. */
let shared: Promise<{ reading: ShapeReading; standIn: StandIn }> | undefined;

function sharedReading(): Promise<{ reading: ShapeReading; standIn: StandIn }> {
  shared ??= (async () => {
    const standIn = startStandIn();
    const reader = dispatchReader({ baseUrl: standIn.url, token: e2eAgentToken });
    return { reading: await readShape(reader.request, subjects), standIn };
  })();
  return shared;
}

afterAll(async () => {
  if (shared !== undefined) (await shared.catch(() => undefined))?.standIn.stop();
});

/** Each kind verify reads, with the count worked out by hand from the captured answers. */
const READ_KINDS: readonly [string, number][] = [
  // projects.json: total 25.
  ["projects", 25],
  // P (SHAPE) reads project-issues-largest.json, total 8136, and project-open-issues-largest.json,
  // total 2537.
  ["project_issues", 8_136],
  ["project_open_issues", 2_537],
  // subjects.json lists 24 projects between P and M, SHAPE2 to SHAPE25, and each reads
  // project-issues-other.json, total 3042, and project-open-issues-other.json, total 2746.
  ...Array.from({ length: 24 }, (_, index): [string, number][] => [
    [`other_projects[${index}].issues`, 3_042],
    [`other_projects[${index}].open_issues`, 2_746],
  ]).flat(),
  // M (MARK) reads them too.
  ["marker_project.issues", 3_042],
  ["marker_project.open_issues", 2_746],
  // asks-open.json: total 134. None of its rows names an issue_key, so none is on a subject issue.
  ["inbox_open_asks", 134],
  ["other_open_asks", 134],
  // reader-waiting-asks.json: total 3.
  ["reader_waiting_asks", 3],
  // agents.json: total 1263.
  ["roster_agents", 1_263],
  // day-events.json: 1,000 events, ids 1501 down to 502, each dated on 2026-12-31 with a session of
  // subjects.json's roster as its actor; the log holds none below them.
  ["day_events", 1_000],
  // priorities.json: total 14.
  ["priorities", 14],
  // SHAPE-4 reads INFRA-7690's artifacts, issue-artifacts-0, -20 and -40.json: its spec, its one
  // item with primary true, holds 4 requirement blocks, no decision block, no ask block, 8 heading
  // blocks, 31 paragraph blocks and no table block; the item of role plan holds 1 plan_task block.
  ["largest_issue.requirements", 4],
  ["largest_issue.decisions", 0],
  ["largest_issue.questions", 0],
  ["largest_issue.headings", 8],
  ["largest_issue.paragraphs", 31],
  ["largest_issue.tables", 0],
  // issue-checks.json: total 50. issue-children.json: total 78.
  ["largest_issue.checks", 50],
  ["largest_issue.plan_tasks", 1],
  ["largest_issue.children", 78],
  // issue-asks-all.json, issue-asks-answered.json and issue-asks-resolved.json: 63, 50 and 13, so
  // 0 open.
  ["largest_issue.asks", 63],
  ["largest_issue.answered_asks", 50],
  ["largest_issue.resolved_asks", 13],
  ["largest_issue.open_asks", 0],
  // The 494 comments of issue-comments-0, -200 and -400.json: 226 with neither reply_to nor
  // anchor, 266 with a reply_to, and 2 with an anchor and no reply_to.
  ["largest_issue.posts", 226],
  ["largest_issue.replies", 266],
  ["largest_issue.text_comments", 2],
  // issue-messages.json: total 12.
  ["largest_issue.messages", 12],
  // Each copy: copy-comments.json, total 95, whose first comment, the oldest, has one reply; 63
  // asks (issue-asks-all.json), and of reader-waiting-asks.json's rows the one on the copy;
  // copy-messages.json, total 2, one of them from alice and one from f550e93f, the first session of
  // the roster: 1 message and 1 thread; 78 children (issue-children.json); and INFRA-7690's 42
  // artifacts, 30 of kind doc holding 766 blocks, the largest (the item of role plan) 316, and 12
  // of kind file.
  ...["most_comments", "most_parts", "p99_parts"].flatMap((copy): [string, number][] => [
    [`copies.${copy}.comments`, 95],
    [`copies.${copy}.asks`, 63],
    [`copies.${copy}.messages`, 1],
    [`copies.${copy}.documents`, 30],
    [`copies.${copy}.document_blocks`, 766],
    [`copies.${copy}.largest_document_blocks`, 316],
    [`copies.${copy}.files`, 12],
    [`copies.${copy}.children`, 78],
    [`copies.${copy}.replies`, 1],
    [`copies.${copy}.threads`, 1],
    [`copies.${copy}.waiting_asks`, 1],
  ]),
  // subject-comments.json: total 24; 12 bodies write a # candidate, 6 a question block's
  // (`see #q1 for the decision.`) and 6 an issue number (`the fix landed in #6225.`).
  ["subject_issue.comments", 24],
  ["subject_issue.candidates", 12],
  // A's asks are its 63 (issue-asks-all.json) less the 3 its question blocks open
  // (subject-block-asks.json, total 3).
  ["subject_issue.asks", 60],
  ["subject_issue.block_asks", 3],
  // subject-spec.json: the markdown of the one document at the slug spec, 4,096 bytes.
  ["subject_issue.spec_bytes", 4_096],
];

test.each(READ_KINDS)(
  "verify reads each kind from the captured answers: %s",
  async (kind, count) => {
    const { reading } = await sharedReading();
    expect(reading[kind]).toBe(count);
  }
);

test("verify reads each kind from the captured answers: no kind beyond the table", async () => {
  const { reading } = await sharedReading();
  expect(Object.keys(reading).sort()).toEqual(READ_KINDS.map(([kind]) => kind).sort());
});

test("verify counts spec decision blocks alone even while a legacy decisions document stands", async () => {
  const page = structuredClone(fixture(censusFixtures, "issue-artifacts-0")) as {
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
  const standIn = startStandIn({
    answers: {
      [`/api/v2/issues/${subjects.largest_issue}/artifacts?include=blocks&limit=20`]: page,
    },
  });
  try {
    const reader = dispatchReader({ baseUrl: standIn.url, token: e2eAgentToken });
    const reading = await readShape(reader.request, subjects);
    expect(reading["largest_issue.decisions"]).toBe(2);
    expect(standIn.requests.filter((request) => request.sent.includes("/decisions?"))).toEqual([]);
  } finally {
    standIn.stop();
  }
});

test("the day's events stop at the first event that is not the roster's in the day", async () => {
  const page = capturedEvents;
  const last = page.at(-1);
  // The captured page is the day's alone, so what the count reads below it decides where it stops.
  expect(page.length).toBe(1_000);
  expect(
    page.filter(
      (event) =>
        !event.created_at.startsWith(`${subjects.events_day}T`) ||
        event.actor.kind !== "session" ||
        !subjects.roster_sessions.includes(event.actor.id)
    )
  ).toEqual([]);
  const firstSession = subjects.roster_sessions[0] ?? "";
  // One more event below the page, dated in the day before the page's last event.
  const below = (actor: LoggedEvent["actor"]): LoggedEvent => ({
    actor,
    created_at: `${subjects.events_day}T00:00:00.000001Z`,
    id: (last?.id ?? 0) - 1,
  });
  const count = async (event: LoggedEvent) => {
    const standIn = startStandIn({ below: [event] });
    try {
      const reader = dispatchReader({ baseUrl: standIn.url, token: e2eAgentToken });
      const counted = await countRosterDayEvents(reader.request, {
        day: subjects.events_day,
        roster: subjects.roster_sessions,
      });
      return { counted, pages: standIn.requests.map((request) => request.sent) };
    } finally {
      standIn.stop();
    }
  };

  // With a person as its actor, the count is the page's 1,000 events, and it reads no page below
  // the one that holds that event.
  const person = await count(below({ id: "alice", kind: "user" }));
  expect(person.counted).toBe(1_000);
  expect(person.pages).toEqual([
    "/api/v2/events?limit=1000&sort=-id",
    `/api/v2/events?before=${last?.id}&limit=1000&sort=-id`,
  ]);

  // With a roster session as its actor, it counts one more, and reads on to the log's end.
  const session = await count(below({ id: firstSession, kind: "session" }));
  expect(session.counted).toBe(1_001);
  expect(session.pages.at(-1)).toBe(
    `/api/v2/events?before=${(last?.id ?? 0) - 1}&limit=1000&sort=-id`
  );
});

/** A reading of `shape` that read every kind back equal. */
function equalReading(shape: ShapeCounts): Record<string, number> {
  return Object.fromEntries(wantedKinds(shape));
}

test("equal counts pass", () => {
  const wanted = wantedKinds(ci);
  const verdict = compareShape(ci, equalReading(ci));
  expect(verdict.exit).toBe(0);
  expect(verdict.lines).toEqual([
    ...wanted.map(([kind, count]) => `shapes-verify ${kind} want ${count} read ${count}`),
    `shapes-verify: each of the ${wanted.length} kinds is equal`,
  ]);
  // Every kind of ci is in the lines, the subject issue's, P's, the copies' and the day's events
  // among them, each at its count.
  for (const line of [
    "shapes-verify subject_issue.spec_bytes want 4096 read 4096",
    "shapes-verify project_issues want 81 read 81",
    "shapes-verify other_projects[23].open_issues want 1 read 1",
    "shapes-verify inbox_open_asks want 12 read 12",
    "shapes-verify day_events want 1258 read 1258",
    "shapes-verify largest_issue.open_asks want 1 read 1",
    "shapes-verify copies.most_parts.document_blocks want 547 read 547",
  ]) {
    expect(verdict.lines).toContain(line);
  }
});

test("a count that differs is named with both counts", () => {
  const verdict = compareShape(ci, {
    ...equalReading(ci),
    inbox_open_asks: 11,
    "copies.most_parts.document_blocks": 548,
  });
  expect(verdict.exit).toBe(1);
  expect(verdict.lines).toContain("shapes-verify inbox_open_asks want 12 read 11");
  expect(verdict.lines.filter((line) => /^shapes-verify (DIFFERS|UNKNOWN)\b/.test(line))).toEqual([
    "shapes-verify DIFFERS inbox_open_asks want 12 read 11",
    "shapes-verify DIFFERS copies.most_parts.document_blocks want 547 read 548",
  ]);
  expect(verdict.lines.at(-1)).toBe(`shapes-verify: 2 of ${wantedKinds(ci).length} kinds differ`);
});

test("zero rows of a kind the shape holds is UNKNOWN and fails", () => {
  const { roster_agents: _, ...unread } = equalReading(ci);
  const verdict = compareShape(ci, {
    ...unread,
    "largest_issue.decisions": 0,
    priorities: 2,
  });
  expect(verdict.exit).toBe(2);
  expect(verdict.lines).toContain("shapes-verify roster_agents want 16 read nothing");
  expect(verdict.lines.filter((line) => /^shapes-verify (DIFFERS|UNKNOWN)\b/.test(line))).toEqual([
    "shapes-verify UNKNOWN roster_agents want 16 read nothing",
    "shapes-verify UNKNOWN largest_issue.decisions want 1 read 0",
    "shapes-verify DIFFERS priorities want 1 read 2",
  ]);
  expect(verdict.lines.at(-1)).toBe(
    `shapes-verify: UNKNOWN: 2 of ${wantedKinds(ci).length} kinds read zero rows of a kind the ` +
      "shape holds, or were not read"
  );
  // A read of nothing at all is UNKNOWN, whatever the shape.
  for (const shape of [ci, empty]) {
    expect(compareShape(shape, {})).toEqual({
      exit: 2,
      lines: ["shapes-verify: UNKNOWN: nothing was read"],
    });
  }
});

test("the empty shape read as empty passes, and read as ci is named kind by kind", async () => {
  const standIn = startStandIn({ empty: true });
  let reading: ShapeReading;
  try {
    const reader = dispatchReader({ baseUrl: standIn.url, token: e2eAgentToken });
    reading = await readShape(reader.request, emptySubjects);
  } finally {
    standIn.stop();
  }
  // The empty shape names no subject, so verify reads only what needs none.
  expect(
    [
      ...new Set(standIn.requests.map((request) => new URL(request.sent, standIn.url).pathname)),
    ].sort()
  ).toEqual([
    "/api/v2/agents",
    "/api/v2/asks",
    "/api/v2/events",
    "/api/v2/priorities",
    "/api/v2/projects",
  ]);

  const asEmpty = compareShape(empty, reading);
  expect(asEmpty.exit).toBe(0);
  expect(asEmpty.lines).toEqual([
    ...wantedKinds(empty).map(([kind]) => `shapes-verify ${kind} want 0 read 0`),
    `shapes-verify: each of the ${wantedKinds(empty).length} kinds is equal`,
  ]);

  const asCi = compareShape(ci, reading);
  expect(asCi.exit).toBe(2);
  expect(asCi.lines.filter((line) => line.startsWith("shapes-verify UNKNOWN "))).toEqual(
    wantedKinds(ci).map(
      ([kind, count]) =>
        `shapes-verify UNKNOWN ${kind} want ${count} read ${reading[kind] === undefined ? "nothing" : 0}`
    )
  );
});
