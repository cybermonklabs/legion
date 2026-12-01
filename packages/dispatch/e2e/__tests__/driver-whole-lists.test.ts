/** The driver's whole-list census, the twin of the client's in `web/src/__tests__/client.test.ts`
 *  ("every read of a list route through the client reads every row, or is one its view pages
 *  itself", and the census of how each whole list is kept): a row of a browser test reads what
 *  `e2e/api.ts` answers as Dispatch's whole list, so a read of one page of a list route there sees
 *  a list cut short at the route's default limit, and a read by offset of a list that a row of
 *  the test, or a stand-in it started, writes to while the driver reads can repeat a row or skip
 *  one. */

import { afterAll, expect, spyOn, test } from "bun:test";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { restoreEnvironment } from "@legion/test-fixtures/environment";
import { holdRefusedPort } from "@legion/test-fixtures/refused-port";

import { type InstantRead, ListChangedError } from "../../web/src/api/whole-list";
import type * as driverModule from "../api";
import { DRIVER_INSTANT_READS } from "../whole-list-census";

// e2e/api.ts reads its port when it loads (`baseUrlOf`), so the rows set it and then load the
// module, as packages/pi-legion/scripts/skill-scenarios/seed.test.ts does; PLAYWRIGHT_BASE_URL
// would point it somewhere else. Both go back to what the caller held once the file ends.
restoreEnvironment(["DISPATCH_E2E_PORT", "PLAYWRIGHT_BASE_URL"]);

/** What the census reads of `dispatch-openapi-v2.json`: each route's GET, its query parameters,
 *  and the schema of its `200` answer, a `$ref` into `components.schemas` or the schema itself. */
interface OpenApiSchema {
  $ref?: string;
  anyOf?: OpenApiSchema[];
  items?: OpenApiSchema;
  properties?: Record<string, OpenApiSchema>;
}

interface OpenApiDocument {
  components: { schemas: Record<string, OpenApiSchema> };
  paths: Record<
    string,
    {
      get?: {
        description?: string;
        parameters?: { name: string }[];
        responses?: Record<string, { content?: Record<string, { schema?: OpenApiSchema }> }>;
      };
    }
  >;
}

/** One GET route of the `/api/v2` document: its path pattern, split into its segments, whether it
 *  is a list route, an operation whose `200` answer holds `items` and `limit` - the page `/api/v2`
 *  answers a list with - whether its query declares `as_of`, the cut it answers a read at, the
 *  members its description says a cut can leave out, each as the JSON Pointer the answer names it
 *  by in `Dispatch-As-Of-Absent`, and whether a row of its list holds a member, named by its path
 *  from the row (`holdsMember`). */
interface ReadRoute {
  asOf: boolean;
  holdsMember: (path: string) => boolean;
  leftOut: string[];
  list: boolean;
  route: string;
  segments: string[];
}

/** The members a route's description says its answer can leave out at a cut, as the JSON Pointers
 *  the answer names them by: the list after "can leave out these members, because the records at
 *  the cut do not give them:", none for a route whose description holds no such sentence. */
function leftOutAtACut(description: string): string[] {
  const sentence =
    /can leave out these members, because the records at the cut do not give them: (.*?)\. The answer names each member/u.exec(
      description.replace(/\s+/gu, " ")
    );
  return sentence === null ? [] : (sentence[1] ?? "").split(", ");
}

/** Every GET route of the `/api/v2` document, read from the contracts package's committed copy
 *  when the census runs, so a route the document gains or loses is in the census as it stands. */
function v2ReadRoutes(): ReadRoute[] {
  const document = JSON.parse(
    readFileSync(
      fileURLToPath(
        new URL("../../../contracts/schemas/dispatch-openapi-v2.json", import.meta.url)
      ),
      "utf8"
    )
  ) as OpenApiDocument;
  const resolved = (schema: OpenApiSchema | undefined): OpenApiSchema | undefined =>
    schema?.$ref === undefined
      ? schema
      : resolved(document.components.schemas[schema.$ref.replace("#/components/schemas/", "")]);
  return Object.entries(document.paths).flatMap(([route, operations]) => {
    if (operations.get === undefined) return [];
    const answer = operations.get.responses?.["200"]?.content?.["application/json"]?.schema;
    const properties = resolved(answer)?.properties ?? {};
    const list = "items" in properties && "limit" in properties;
    const row = resolved(resolved(properties.items)?.items);
    return [
      {
        asOf: (operations.get.parameters ?? []).some(({ name }) => name === "as_of"),
        holdsMember: (path) =>
          path.split("/").reduce<OpenApiSchema | undefined>((schema, segment) => {
            const shapes = [resolved(schema), ...(resolved(schema)?.anyOf ?? []).map(resolved)];
            for (const shape of shapes) {
              const member = segment === "*" ? shape?.items : shape?.properties?.[segment];
              if (member !== undefined) return resolved(member);
            }
            return undefined;
          }, row) !== undefined,
        leftOut: leftOutAtACut(operations.get.description ?? ""),
        list,
        route,
        segments: route.split("/"),
      },
    ];
  });
}

/** The route of `routes` that `pathname` is an instance of, a `{name}` segment taking any one
 *  segment, or undefined where none is. Where two match, the one with more literal segments wins,
 *  so a path is read as the more specific route's. */
function routeOf(routes: readonly ReadRoute[], pathname: string): ReadRoute | undefined {
  const wanted = pathname.split("/");
  let best: ReadRoute | undefined;
  let bestLiterals = -1;
  for (const held of routes) {
    if (held.segments.length !== wanted.length) continue;
    let literals = 0;
    const matches = held.segments.every((segment, index) => {
      if (segment.startsWith("{") && segment.endsWith("}")) return true;
      literals += 1;
      return segment === wanted[index];
    });
    if (matches && literals > bestLiterals) {
      best = held;
      bestLiterals = literals;
    }
  }
  return best;
}

/** How many rows the census's Dispatch holds on every list route: it answers them a page of one
 *  row at a time, so a read that holds every row has asked for two pages. */
const WHOLE_LIST_TOTAL = 2;

/** The rows an answer holds, as the census counts them: an array's length, or the length of the
 *  `items` array of an object that holds one. Anything else - one row picked out of a list, rows
 *  keyed by id, nothing at all - holds no rows the census can count: undefined. */
function rowsIn(answer: unknown): number | undefined {
  if (Array.isArray(answer)) return answer.length;
  const items = typeof answer === "object" && answer !== null ? Reflect.get(answer, "items") : null;
  return Array.isArray(items) ? items.length : undefined;
}

/** How long the census lets one call run before it judges the call by the requests it made by
 *  then, as it judges a call that threw. Its Dispatch answers every request at once, so a call
 *  still out after this waits on something no answer of Dispatch's settles. */
const SETTLE_MS = 2_000;

/** What `start()` settled with within `SETTLE_MS`: its value, what it threw, or that it was still
 *  out. The census's own timer is cleared either way, so no call leaves it running. */
async function settledWithin(
  start: () => unknown
): Promise<{ value: unknown } | { error: unknown } | { out: true }> {
  const late = Promise.withResolvers<{ out: true }>();
  const timer = setTimeout(late.resolve, SETTLE_MS, { out: true });
  try {
    return await Promise.race([
      // A function that throws before it returns a promise rejects here, as an async one would.
      Promise.resolve()
        .then(start)
        .then(
          (value) => ({ value }),
          (error: unknown) => ({ error })
        ),
      late.promise,
    ]);
  } finally {
    clearTimeout(timer);
  }
}

/** The functions that read a list route one page at a time by design, each with its reason. An
 *  entry is added only with its reason. */
const ONE_PAGE_BY_DESIGN: Record<string, string> = {
  getIssueArtifactText: "a lookup by `slug`, at most one row",
  getProjectArtifact: "a lookup by `slug`, at most one row",
  listMyAnswers: "takes its page from its caller (`page`)",
  search:
    "the palette's own read: the first page of ranked hits, which a row reads the hit it clicks " +
    "from, as the palette does",
};

/** How a whole-list read keeps its rows (`WholeListHow` in `web/src/api/whole-list.ts`, which the
 *  driver reads through as the dashboard's client does). */
type WholeListRead = "instant" | "by key" | "fixed" | "after";

/**
 * The census of the driver's whole-list reads: for each function of `e2e/api.ts` that reads a list
 * route whole, whether its list can change while its pages are read (a row moves or leaves its
 * place, whoever writes it: a row of a test, its page, or a stand-in it started, can write while
 * the driver reads), why - the route's order and filters, from its OpenAPI description or handler
 * - and how the read meets that (`how`), as the client's census (`WHOLE_LIST_CENSUS` in
 * `web/src/__tests__/client.test.ts`) says of the same routes:
 * - `instant`: the route takes `as_of`; the first page reads at the present and names the instant
 *   of its read, every later page reads at that instant, and each row is kept once by its key;
 * - `by key`: no cut serves the read - the route takes no `as_of`, or at a cut it leaves out a
 *   member the read goes by, or refuses the query - so every page reads at the present and each
 *   row is kept once by its key;
 * - `fixed`: the list cannot change while it is read, so its pages are read by `offset` alone;
 * - `after`: the list is a log on a key a row never changes, read by position on that key.
 * A write is dated by the start of its transaction, so a write that began before a read's instant
 * and ends during the read can reach a later page of a list at that instant: each row is kept
 * once by its key at a cut or not.
 */
const DRIVER_WHOLE_LIST_CENSUS: Record<
  string,
  { changes: boolean; how: WholeListRead; why: string }
> = {
  getAgentStates: {
    changes: true,
    how: "by key",
    why:
      "`/me/marks?kind=agent`: the caller's marks by id; a clear, a read or a pin a test or " +
      "its page writes, and an unread reply, adds a mark in its place. The route takes no " +
      "`as_of`",
  },
  getCommentHistory: {
    changes: true,
    how: "instant",
    why:
      "`/comments/{id}/corrections`: the bodies a comment's edits and deletes replaced, newest " +
      "first; an edit or a delete lands at the front, and a write dated by its transaction's " +
      "start can land before the rows already read. The route takes `as_of` and leaves out no " +
      "member at a cut",
  },
  getDocumentQuestions: {
    changes: true,
    how: "by key",
    why:
      "`/asks?source=artifact:<id>`: one row for each ask block of the document's latest " +
      "version; a new version adds, moves or drops a block. A query that names `source` is " +
      "400 AS_OF_NOT_SERVED at a cut, so no cut serves it",
  },
  getInbox: {
    changes: true,
    how: "by key",
    why:
      "`/asks`, the open asks the viewer can see by the priority their issue resolves to, " +
      "whose turn it is, then latest activity; a priority, an assignee, a reply or an answer " +
      "moves or drops an ask. No cut serves it: the read names include=mark, which is 400 " +
      "AS_OF_NOT_SERVED at a cut",
  },
  getIssueDecisions: {
    changes: true,
    how: "by key",
    why:
      "`/issues/{key}/decisions`: the sections of decisions.md in document order; a write to " +
      "the document moves, adds or removes a section. The route takes no `as_of`",
  },
  getIssueEvents: {
    changes: true,
    how: "instant",
    why:
      "`/issues/{key}/events`: the issue's events by seq, oldest first; an event lands after, " +
      "and a write dated by its transaction's start can land before the rows already read " +
      "(an event 249 s older than one with a lower id). The route takes `as_of`; an event of " +
      "a post deleted after the cut leaves out its body, which a row of the suite reads " +
      "(`event.payload.body`), so a page that leaves it out starts the read again at the present",
  },
  getIssueResults: {
    changes: true,
    how: "by key",
    why:
      "`/issues/{key}/checks`: the checks of the Verification document's newest version in " +
      "document order; a new version moves, adds or removes a check. The route takes `as_of`, " +
      "but at a cut it leaves out compared_with and pass_stands of every check, which a row " +
      "of the browser suite reads",
  },
  getMessageHistory: {
    changes: true,
    how: "instant",
    why:
      "`/messages/{id}/corrections`: the bodies a message's edits and deletes replaced, " +
      "newest first; an edit or a delete lands at the front, and a write dated by its " +
      "transaction's start can land before the rows already read. The route takes `as_of` " +
      "and leaves out no member at a cut",
  },
  getMyState: {
    changes: true,
    how: "by key",
    why:
      "`/me/marks?kind=issue`: the caller's marks by issue key; a mark a test or its page " +
      "writes adds a row in its place. The route takes no `as_of`",
  },
  getPriorityHistory: {
    changes: true,
    how: "by key",
    why:
      "`/priorities/{id}/acts`: newest first (sort=-at); an edit of the priority or a " +
      "statement of its advances relation adds an act at the front. The route takes no `as_of`",
  },
  listAgentMessages: {
    changes: true,
    how: "by key",
    why:
      "`/agents/{session_id}/messages`: a session's conversations, the one that moved last " +
      "first; each message moves its thread to the front. The route takes no `as_of`",
  },
  listAgents: {
    changes: true,
    how: "after",
    why:
      "`/agents`: a log on the session id, in the order of the id; a stand-in session joins " +
      "or leaves the list all the time, and the list answers no cut. Each page sends `after` " +
      "with the last session id the read holds and offset 0, until a page is short, so a " +
      "session that joins or leaves before the position moves no later page: the read keeps " +
      "no count against total and reads nothing again",
  },
  listArtifactComments: {
    changes: true,
    how: "instant",
    why:
      "`/artifacts/{id}/comments`: a project document's comments oldest first; a comment is " +
      "added, and a write dated by its transaction's start can land before the rows already " +
      "read. The route takes `as_of`",
  },
  listArtifactVersions: {
    changes: false,
    how: "fixed",
    why:
      "`/artifacts/{id}/versions`: a document's versions by number, oldest first " +
      "(sort=number); a version made takes the next number and lands after the last, and " +
      "none is removed or moved",
  },
  listBroadcasts: {
    changes: true,
    how: "by key",
    why:
      "`/broadcasts`: newest first; a broadcast sent lands at the front. The route takes no " +
      "`as_of`",
  },
  listComments: {
    changes: true,
    how: "instant",
    why:
      "`/issues/{key}/comments`: an issue's comments oldest first, `artifact` narrowing them " +
      "to one document's; a comment is added, and a write dated by its transaction's start " +
      "can land before the rows already read. The route takes `as_of`",
  },
  listIssueArtifacts: {
    changes: true,
    how: "instant",
    why:
      "`/issues/{key}/artifacts`: an issue's documents, files and images oldest first; one " +
      "uploaded lands after, an untouched one removed leaves, and a write dated by its " +
      "transaction's start can land before the rows already read. The route takes `as_of`",
  },
  listIssueAsks: {
    changes: true,
    how: "instant",
    why:
      "`/issues/{key}/asks`: an issue's asks oldest first, by state (all by default): an ask " +
      "that is answered leaves an open list, one asked lands after, and a write dated by its " +
      "transaction's start can land before the rows already read. The route takes `as_of`",
  },
  listIssueMessages: {
    changes: true,
    how: "instant",
    why:
      "`/issues/{key}/messages`: an issue's message threads oldest first; a message is sent, " +
      "and a write dated by its transaction's start can land before the rows already read. " +
      "The route takes `as_of`",
  },
  listIssues: {
    changes: true,
    how: "by key",
    why:
      "`/issues`: in the lifecycle order of the issue's status, then by rank, creation time " +
      "and key, under the filters; a status or a rank that changes moves a row across a " +
      "page, and an issue that no longer matches a filter leaves. The route takes `as_of`, " +
      "but at a cut it leaves out route_status of an issue with a route, which the page " +
      "draws on each Board card and table row (UnreachableRouteMarker), so no cut serves " +
      "the read",
  },
  listMyReplies: {
    changes: true,
    how: "by key",
    why:
      "`/me/threads`: the caller's threads, newest reply first, or newest dismissal first " +
      "under state=dismissed; a reply, a read mark or a dismissal moves or drops a row. The " +
      "route takes no `as_of` (its body names the snapshot's `as_of`, which no request sends " +
      "back)",
  },
  listPriorities: {
    changes: true,
    how: "by key",
    why:
      "`/priorities`: the live priorities in rank order; a move of a rank reorders them, and " +
      "a priority made or ended joins or leaves. The route takes no `as_of`",
  },
  listProjectDefaultAssignees: {
    changes: true,
    how: "by key",
    why:
      "`/projects?include=default_assignee`: the projects by key; a project made lands in " +
      "its place and moves every later row. The route takes no `as_of`",
  },
  listSessionAnswers: {
    changes: true,
    how: "instant",
    why:
      "`/agents/{session_id}/answers`: what people wrote that Dispatch delivered to one " +
      "session, newest first by `at`, then by id; each answer, comment, message and decline " +
      "lands as the outbox records its publish, and a write dated by its transaction's start " +
      "can land before the rows already read. The route takes `as_of`; at a cut it can leave " +
      "out `/items` and `/total`, which the read meets by taking the list again at the " +
      "present, and the question of each answer's ask, which no row of the suite reads, so a " +
      "page that leaves out only that is kept; this read names no `to`, which is 400 " +
      "AS_OF_NOT_SERVED at a cut",
  },
};

/** What the census's Dispatch answers of one page of a list route: the rows it holds (a number
 *  `n` is `censusRow(n)`), the `limit` and the `total` it states and, on a route that takes
 *  `as_of`, the instant it names in `Dispatch-As-Of` (`named`: the cut a read at one names, else
 *  `INSTANT`, and `null` for an answer that names none) and the members it names in
 *  `Dispatch-As-Of-Absent` (`absent`). A page the route refuses carries the code of its `400` and,
 *  for `QUERY_KEY_UNKNOWN`, the query key it names (`refusedKey`, the `key` member of that
 *  answer's body). */
interface ScriptedPage {
  readonly absent?: readonly string[];
  readonly limit: number;
  readonly named?: string | null;
  readonly refusal?: string;
  readonly refusedKey?: string;
  readonly rows: readonly number[];
  readonly total: number | null;
}

/** One request for a page of a list route, as the census's Dispatch reads it: which read of the
 *  list it is (`pass`: how many first pages of that path it has answered, an `after` page not a
 *  first), and the `offset`, `as_of` and `after` the request sent. */
interface ScriptedRequest {
  readonly after: string | null;
  readonly asOf: string | null;
  readonly offset: number;
  readonly pass: number;
}

type PageScript = (request: ScriptedRequest) => ScriptedPage;

/** The instant the census's Dispatch names in `Dispatch-As-Of` on each answer at the present of a
 *  route that takes `as_of`. */
const INSTANT = "2026-12-01T05:00:00.123456Z";

/** One row of the census's Dispatch, number `n`: every member a read goes by to key a row, each
 *  holding the row's own name, so a function's key finds its member whichever list it reads, and
 *  `last_seen` `n`. */
function censusRow(n: number) {
  const name = `row-${n}`;
  return {
    actor: { id: name, kind: "person" },
    asserted: true,
    at: name,
    block_id: name,
    created_at: name,
    direction: "from",
    field: "title",
    id: name,
    issue: "CORE-1",
    key: name,
    kind: "issue",
    last_seen: n,
    login: name,
    node: { id: name, kind: "issue" },
    ref: name,
    session_id: name,
    source_seq: n,
    thread_id: name,
    value: name,
  };
}

/** The list as it stands: two rows, a page of one row each. A page that starts after `row-n`
 *  (`after`) starts at the row `n` rows in, as one at `offset` n does. Every other script below
 *  is this one but for what it names. */
const STEADY: PageScript = ({ after, offset }) => {
  const place = after === null ? offset : Number(after.slice("row-".length));
  return {
    limit: 1,
    rows: place < WHOLE_LIST_TOTAL ? [place + 1] : [],
    total: WHOLE_LIST_TOTAL,
  };
};

/** What a read of a list that changes under it meets, each the first read's alone unless it
 *  says it is every read's. */
const CHANGES: Record<string, PageScript> = {
  // The page at offset 1 holds row 1 again: it moved down a place after the first page.
  repeats: (request) =>
    request.pass === 1 && request.offset === 1
      ? { limit: 1, rows: [1], total: WHOLE_LIST_TOTAL }
      : STEADY(request),
  // The pages count three rows and hold two: one left, and the total is read before the rows.
  miscounts: (request) => (request.pass === 1 ? { ...STEADY(request), total: 3 } : STEADY(request)),
  // a, b, c, d and e at limit 2, and b leaves after the first page: the page at offset 2 holds d
  // and e and counts four, so a, b, d and e are four rows, the last page's total, and no row
  // repeats; the first page counted five.
  leaves: ({ offset, pass }) =>
    pass === 1 && offset === 0
      ? { limit: 2, rows: [1, 2], total: 5 }
      : { limit: 2, rows: offset === 0 ? [1, 3] : offset === 2 ? [4, 5] : [], total: 4 },
  // Every read meets a repeated row.
  "never settles": (request) =>
    request.offset === 1 ? { limit: 1, rows: [1], total: WHOLE_LIST_TOTAL } : STEADY(request),
};

/** A page at an instant that names `pointers` in `Dispatch-As-Of-Absent`. A page read at the
 *  present is the steady list. */
const leavesOut =
  (pointers: readonly string[]): PageScript =>
  (request) =>
    request.asOf === null ? STEADY(request) : { ...STEADY(request), absent: pointers };

/** The scripts of a later page at a cut that a release before this change refuses `400
 *  QUERY_KEY_UNKNOWN`, named by the key the refusal names; the second is also one whose every
 *  later read at the present meets a repeated row. */
const REFUSED_UNKNOWN_AS_OF = "is refused QUERY_KEY_UNKNOWN naming as_of";
const REFUSED_UNKNOWN_AS_OF_AND_CHANGING =
  "is refused QUERY_KEY_UNKNOWN naming as_of, and the list never settles";
const REFUSED_UNKNOWN_OTHER = "is refused QUERY_KEY_UNKNOWN naming another key";

/** What a read of a list at an instant meets on a page after the first that no member it leaves
 *  out changes: the route refuses its `as_of`, or a release before the header names no instant.
 *  Each is the read at the instant's alone: a page read at the present is the steady list. A
 *  release before this change declares no `as_of` on a list route, so a later page at a cut that
 *  reaches one is refused `400 QUERY_KEY_UNKNOWN`, which names the key it refuses (`key`). */
const CUTS: Record<string, PageScript> = {
  "is refused AS_OF_NOT_SERVED": (request) =>
    request.asOf === null ? STEADY(request) : { ...STEADY(request), refusal: "AS_OF_NOT_SERVED" },
  "is refused INVALID_AS_OF": (request) =>
    request.asOf === null ? STEADY(request) : { ...STEADY(request), refusal: "INVALID_AS_OF" },
  [REFUSED_UNKNOWN_AS_OF]: (request) =>
    request.asOf === null
      ? STEADY(request)
      : { ...STEADY(request), refusal: "QUERY_KEY_UNKNOWN", refusedKey: "as_of" },
  // The read that follows the refusal counts toward the three: every read at the present then
  // meets a repeated row.
  [REFUSED_UNKNOWN_AS_OF_AND_CHANGING]: (request) => {
    if (request.asOf !== null) {
      return { ...STEADY(request), refusal: "QUERY_KEY_UNKNOWN", refusedKey: "as_of" };
    }
    return request.offset === 1
      ? { limit: 1, rows: [1], total: WHOLE_LIST_TOTAL }
      : STEADY(request);
  },
  // A refusal that names another key is no refusal of the cut: it is the error it is.
  [REFUSED_UNKNOWN_OTHER]: (request) =>
    request.asOf === null
      ? STEADY(request)
      : { ...STEADY(request), refusal: "QUERY_KEY_UNKNOWN", refusedKey: "state" },
  // A release before the header: the first answer names no instant.
  "names no instant": (request) => ({ ...STEADY(request), named: null }),
};

/** The script of a read not at an instant that names a member a cut leaves out: it never asks for
 *  a cut, whatever the route leaves out. */
const NAMES_A_MEMBER = "names a member left out";
/** A later page that leaves out a member a caller of the read draws (`drawn` of its entry). */
const LEAVES_OUT_DRAWN = "leaves out a member a caller reads:";
/** A later page that leaves out a member of the page itself, as `/total`. */
const LEAVES_OUT_PAGE = "leaves out a member of the page:";
/** A later page that leaves out only members no caller of the read draws. */
const LEAVES_OUT_UNDRAWN = "leaves out only members no caller reads";

/** The scripts a read at an instant meets that leave out members, from its census entry: each
 *  member a caller draws alone, a member of the page, and every other member of a row the route
 *  leaves out, all in one page. */
function memberScripts(read: InstantRead, route: ReadRoute): [string, PageScript][] {
  const drawn = read.drawn.map((member) => `/items/*/${member}`);
  const undrawn = route.leftOut.filter(
    (pointer) => !drawn.includes(pointer) && pointer.startsWith("/items/*/")
  );
  return [
    ...drawn.map((pointer): [string, PageScript] => [
      `${LEAVES_OUT_DRAWN} ${pointer}`,
      leavesOut([pointer]),
    ]),
    [`${LEAVES_OUT_PAGE} /total`, leavesOut(["/total"])],
    ...(undrawn.length === 0
      ? []
      : [[LEAVES_OUT_UNDRAWN, leavesOut(undrawn)] as [string, PageScript]]),
  ];
}

/** What a request of the census's reads sent beyond the route's own query, as one line:
 *  `offset`, `as_of` and `after`, `-` for each it left out. */
function sentOf(url: URL): string {
  const sent = (name: string) => url.searchParams.get(name) ?? "-";
  return `offset=${sent("offset")} as_of=${sent("as_of")} after=${sent("after")}`;
}

const FIRST = sentOf(new URL("http://x/"));
const at = (offset: number, instant = "-") => `offset=${offset} as_of=${instant} after=-`;

/** What each class sends for each script, page by page. Under `fixed` a list that changes is read
 *  as it came, and under `by key` and `instant` it is read again from its first page: three reads
 *  again at most, and the fourth read to find it changed rejects. */
function expectedSent(how: Exclude<WholeListRead, "after">, script: string): string[] {
  const cut = how === "instant" ? INSTANT : "-";
  const steady = [FIRST, at(1, cut)];
  const readAtThePresent = [FIRST, at(1)];
  if (script.startsWith(LEAVES_OUT_DRAWN) || script.startsWith(LEAVES_OUT_PAGE)) {
    return [...steady, ...readAtThePresent];
  }
  switch (script) {
    case "steady":
    case LEAVES_OUT_UNDRAWN:
      return steady;
    case "repeats":
      return how === "fixed" ? steady : [...steady, ...steady];
    case "miscounts":
      return how === "fixed" ? [...steady, at(2)] : [FIRST, at(1, cut), at(2, cut), ...steady];
    case "leaves":
      return how === "fixed" ? [FIRST, at(2)] : [FIRST, at(2, cut), FIRST, at(2, cut)];
    case "never settles":
      return how === "fixed" ? steady : Array.from({ length: 4 }, () => steady).flat();
    case "is refused AS_OF_NOT_SERVED":
    case "is refused INVALID_AS_OF":
    case REFUSED_UNKNOWN_AS_OF:
      return how === "instant" ? [...steady, ...readAtThePresent] : readAtThePresent;
    // The read that follows the refusal is the first of the three that a list that never settles
    // allows, so it and two more meet the repeated row, and the third finds the list changed.
    case REFUSED_UNKNOWN_AS_OF_AND_CHANGING:
      if (how === "instant") {
        return [...steady, ...Array.from({ length: 3 }, () => readAtThePresent).flat()];
      }
      return how === "fixed" ? steady : Array.from({ length: 4 }, () => steady).flat();
    // A refusal that names another key is the error it is, at the page that met it.
    case REFUSED_UNKNOWN_OTHER:
      return steady;
    case NAMES_A_MEMBER:
    case "names no instant":
      return readAtThePresent;
    default:
      throw new Error(`no expectation for the script ${script}`);
  }
}

/** The driver module, loaded once for the file with a port that refuses, so a request that got
 *  past a stub would be refused rather than reach anything. */
let driverLoad:
  | Promise<{ driver: typeof driverModule; release: () => void; signIn: string }>
  | undefined;

function loadDriver() {
  driverLoad ??= (async () => {
    const refused = holdRefusedPort();
    process.env.DISPATCH_E2E_PORT = String(refused.port);
    delete process.env.PLAYWRIGHT_BASE_URL;
    const driver: typeof driverModule = await import("../api");
    return {
      driver,
      release: () => refused.release(),
      signIn: new URL(driver.devSignInPath("census"), driver.baseUrl).pathname,
    };
  })();
  return driverLoad;
}

afterAll(async () => {
  (await driverLoad)?.release();
});

/** One request the driver sent to the census's Dispatch. */
interface SentRequest {
  method: string;
  url: URL;
}

/** Runs `run` with the driver's `fetch` stubbed as a Dispatch that answers the dev sign-in with a
 *  session cookie, so a call made as a person goes on to its own request; each GET of a list
 *  route of the `/api/v2` document as `script` says, on a route that takes `as_of` with the
 *  instant the answer names; and every other request `{}`. */
async function underScript<T>(
  routes: readonly ReadRoute[],
  script: PageScript,
  run: (driver: typeof driverModule, requests: SentRequest[]) => Promise<T>
): Promise<T> {
  const { driver, signIn } = await loadDriver();
  const requests: SentRequest[] = [];
  const passes = new Map<string, number>();
  const fetches = spyOn(globalThis, "fetch").mockImplementation((async (
    input: RequestInfo | URL,
    init?: RequestInit
  ) => {
    const url = new URL(input instanceof Request ? input.url : String(input));
    const method = (init?.method ?? "GET").toUpperCase();
    requests.push({ method, url });
    if (url.pathname === signIn) {
      return new Response(null, {
        headers: { "Set-Cookie": `${driver.sessionCookieName}=census; Path=/` },
        status: 302,
      });
    }
    const route = routeOf(routes, url.pathname);
    if (method !== "GET" || route?.list !== true) return Response.json({});
    const offset = Number(url.searchParams.get("offset") ?? "0");
    const after = url.searchParams.get("after");
    const cut = url.searchParams.get("as_of");
    if (offset === 0 && after === null) {
      passes.set(url.pathname, (passes.get(url.pathname) ?? 0) + 1);
    }
    const page = script({ after, asOf: cut, offset, pass: passes.get(url.pathname) ?? 1 });
    if (page.refusal !== undefined) {
      // `QUERY_KEY_UNKNOWN` is written as the server writes it (`queryKeyUnknownBody`,
      // decode_v2.go): the key it names beside a message that lists the keys the route declares,
      // `after` and `as_of` among them, so no read can tell the key from the message's words.
      const body =
        page.refusedKey === undefined
          ? { code: page.refusal, error: "the route does not answer this as_of" }
          : {
              code: page.refusal,
              declared: ["after", "as_of", "limit", "offset"],
              error: `this route does not declare the query key "${page.refusedKey}"; it declares after, as_of, limit, offset`,
              key: page.refusedKey,
            };
      return Response.json(body, { status: 400 });
    }
    const headers = new Headers();
    if (route.asOf) {
      const named = page.named === undefined ? (cut ?? INSTANT) : page.named;
      if (named !== null) headers.set("Dispatch-As-Of", named);
      if (page.absent !== undefined && page.absent.length > 0) {
        headers.set("Dispatch-As-Of-Absent", page.absent.join(","));
      }
    }
    return Response.json(
      { items: page.rows.map(censusRow), limit: page.limit, offset, total: page.total },
      { headers }
    );
  }) as typeof fetch);
  try {
    return await run(driver, requests);
  } finally {
    fetches.mockRestore();
    // The session cookies the stub's sign-in minted, which no later file's Dispatch issued.
    driver.forgetSessions();
  }
}

/** The stand-in for any argument of a function of the driver: a string where a path wants one
 *  (`owner/repo`), an empty JSON object where a body does, and options naming the login a call
 *  signs in as. */
function anything() {
  return Object.assign(new String("owner/repo"), {
    issue: "CORE-1",
    key: "census-key",
    login: "alice",
    toJSON: () => ({}),
  });
}

/** What the function `name` of the driver settled with, called with `anything()` for each
 *  argument it declares, and for four at least. */
function settledCall(driver: typeof driverModule, name: string) {
  const call = Reflect.get(driver, name) as (...args: unknown[]) => unknown;
  return settledWithin(() =>
    call(...Array.from({ length: Math.max(call.length, 4) }, () => anything()))
  );
}

/**
 * Every read of a list route through the driver reads the whole list, over every function
 * `e2e/api.ts` exports, found from the module itself rather than from a list, so a function added
 * later is in the census without anyone naming it. Each is called with one argument that stands
 * for any of them, as the client's census calls each method (`anything`). Its Dispatch is a stub
 * of `globalThis.fetch` (`underScript`): each GET of a list route of the `/api/v2` document is
 * answered with a page of one row, `limit` 1, and a `total` of `WHOLE_LIST_TOTAL` - no `offset`,
 * or `offset` 0, gets the first row, `offset` 1 the second, and a later one none.
 *
 * A function fails when it sends a GET to an `/api/v1` path, and when it reads a list route and its
 * answer holds fewer rows than the total (`rowsIn`), unless one page is all it reads by design
 * (`ONE_PAGE_BY_DESIGN`). A function that threw, that had not settled within `SETTLE_MS`, or whose
 * answer holds no rows `rowsIn` can count, is judged by the requests it made by then instead: it
 * read the whole of each list it read when it asked that list's path for its page at `offset` 1 too.
 */
test("every read of a list route through the driver reads every row, or is one its caller pages", async () => {
  const routes = v2ReadRoutes();
  /** The list route `pathname` reads, or undefined where it reads none. */
  const listOf = (pathname: string) => {
    const read = routeOf(routes, pathname);
    return read?.list === true ? read.route : undefined;
  };
  // The census holds the document's lists, not a handful: with none it would pass by matching none.
  expect(routes.filter(({ list }) => list).length).toBeGreaterThan(50);

  const problems: string[] = [];
  let readers = 0;
  await underScript(routes, STEADY, async (driver, requests) => {
    const signIn = (await loadDriver()).signIn;
    for (const [name, exported] of Object.entries(driver)) {
      if (typeof exported !== "function") continue;
      const before = requests.length;
      const settled = await settledCall(driver, name);
      const reads = requests
        .slice(before)
        .filter(({ method, url }) => method === "GET" && url.pathname !== signIn)
        .map(({ url }) => url);
      if (reads.length > 0) readers += 1;
      for (const { pathname } of reads) {
        if (/^\/api\/v1(\/|$)/u.test(pathname)) {
          problems.push(`${name}: GET ${pathname} reads /api/v1`);
        }
      }
      const lists = reads.filter(({ pathname }) => listOf(pathname) !== undefined);
      if (lists.length === 0 || Object.hasOwn(ONE_PAGE_BY_DESIGN, name)) continue;
      const read = [...new Set(lists.map(({ pathname }) => listOf(pathname)))].join(", ");
      const rows = "value" in settled ? rowsIn(settled.value) : undefined;
      if (rows !== undefined) {
        if (rows < WHOLE_LIST_TOTAL) {
          problems.push(`${name}: answered ${rows} of the ${WHOLE_LIST_TOTAL} rows of ${read}`);
        }
        continue;
      }
      const firstPageOnly = lists.some(
        ({ pathname }) =>
          !lists.some(
            (page) => page.pathname === pathname && page.searchParams.get("offset") === "1"
          )
      );
      if (firstPageOnly) {
        const outcome =
          "error" in settled
            ? `threw ${String(settled.error)}`
            : "out" in settled
              ? `had not settled within ${SETTLE_MS} ms`
              : "answered no rows to count";
        problems.push(`${name}: read the first page of ${read} alone, and ${outcome}`);
      }
    }
  });
  // The census went through the driver's reads, not a handful.
  expect(readers).toBeGreaterThan(30);
  expect(problems).toEqual([]);
});

/**
 * One whole-list function of the driver, read under each script of `CHANGES` and `CUTS`, under
 * the steady list, and under the pages that leave out members, as its class says it reads. A read
 * at an instant meets the pages that leave out each member a caller draws, and the one that
 * leaves out every other member the route leaves out of a row (`memberScripts`); any other read
 * meets a page that names a member and never asks for one at a cut. Answers what it found wrong,
 * each line naming the function; none when the function reads as its census entry says.
 */
async function censusReadProblems(
  name: string,
  how: Exclude<WholeListRead, "after">,
  routes: readonly ReadRoute[],
  instant: { read: InstantRead; route: ReadRoute } | undefined
): Promise<string[]> {
  const problems: string[] = [];
  const scripts: [string, PageScript][] = [
    ["steady", STEADY],
    ...Object.entries(CHANGES),
    ...Object.entries(CUTS),
    ...(instant === undefined
      ? [[NAMES_A_MEMBER, leavesOut(["/items/*/payload/body"])] as [string, PageScript]]
      : memberScripts(instant.read, instant.route)),
  ];
  for (const [script, run] of scripts) {
    const { sent, settled } = await underScript(routes, run, async (driver, requests) => {
      const settled = await settledCall(driver, name);
      return {
        sent: requests
          .filter(({ method }) => method === "GET")
          .map(({ url }) => url)
          .filter(({ pathname }) => routeOf(routes, pathname)?.list === true)
          .map(sentOf),
        settled,
      };
    });
    const wanted = expectedSent(how, script);
    if (sent.join("\n") !== wanted.join("\n")) {
      problems.push(
        `${name} (${how}), the list ${script}: sent ${sent.join(" | ")}; wanted ${wanted.join(" | ")}`
      );
    }
    const rejected = "error" in settled && settled.error instanceof ListChangedError;
    const mustReject =
      (script === "never settles" || script === REFUSED_UNKNOWN_AS_OF_AND_CHANGING) &&
      how !== "fixed";
    if (rejected !== mustReject) {
      problems.push(
        `${name} (${how}), the list ${script}: ${rejected ? "rejected" : "did not reject"} with ListChangedError`
      );
    }
    // A `QUERY_KEY_UNKNOWN` that names a key other than `as_of` is no refusal of the cut: the read
    // at an instant that meets it fails with that refusal, whatever words the message holds.
    const refused =
      "error" in settled &&
      settled.error instanceof Error &&
      settled.error.message.includes('"code":"QUERY_KEY_UNKNOWN"');
    const mustRefuse = script === REFUSED_UNKNOWN_OTHER && how === "instant";
    if (refused !== mustRefuse) {
      problems.push(
        `${name} (${how}), the list ${script}: ${refused ? "failed" : "did not fail"} with the refusal`
      );
    }
  }
  return problems;
}

/**
 * Every whole-list read of the driver is in `DRIVER_WHOLE_LIST_CENSUS` and reads as it says, over
 * every function `e2e/api.ts` exports as the client's census reads its methods: a function that
 * reads a list route whole - one its caller does not page (`ONE_PAGE_BY_DESIGN`) - has an entry,
 * and every entry is a function that does. Each is read under the scripts above:
 *
 * - `instant`: the first page sends no `as_of`, and every later page sends the instant the first
 *   answer named. `instant` and `by key`: a page whose rows repeat a key an earlier page held, a
 *   later page whose total is not the first page's, and a count of kept rows that is not the
 *   total each start the read again from its first page, and after the third read again the
 *   function rejects with `ListChangedError`. `instant`: a later page that the route refuses
 *   (`AS_OF_NOT_SERVED`, `INVALID_AS_OF`, or `QUERY_KEY_UNKNOWN` naming `as_of`, which a release
 *   before this change answers where its route declares no `as_of`), or that leaves out a member
 *   a caller of the read reads (`DRIVER_INSTANT_READS`, `e2e/whole-list-census.ts`: the members
 *   its entry names, each held to a member of the route's rows) or a member of the page itself,
 *   starts the read of the whole list again at the present with no `as_of`, and that read counts
 *   toward the three. So does a first answer that names no instant, which never sends one. A
 *   `QUERY_KEY_UNKNOWN` that names another key is no such refusal: the read fails with it, though
 *   its message lists `as_of`. A later page that leaves out only members no caller reads, every
 *   other member of a row the route's description lists, is kept, and the read stays at its
 *   instant.
 * - `by key`: no page sends `as_of`, whatever the route takes.
 * - `fixed`: no `as_of` and no read again.
 * - `after`: see its own row.
 */
test("every whole-list read of the driver is in the census and reads as the census says", async () => {
  const routes = v2ReadRoutes();
  const problems: string[] = [];
  const read = new Set<string>();
  const readsBy = new Map<string, URL[]>();
  await underScript(routes, STEADY, async (driver, requests) => {
    for (const name of Object.keys(driver)) {
      if (
        typeof Reflect.get(driver, name) !== "function" ||
        Object.hasOwn(ONE_PAGE_BY_DESIGN, name)
      ) {
        continue;
      }
      const before = requests.length;
      await settledCall(driver, name);
      const lists = requests
        .slice(before)
        .filter(({ method }) => method === "GET")
        .map(({ url }) => url)
        .filter(({ pathname }) => routeOf(routes, pathname)?.list === true);
      if (lists.length > 0) readsBy.set(name, lists);
    }
  });
  for (const [name, lists] of readsBy) {
    read.add(name);
    const entry = DRIVER_WHOLE_LIST_CENSUS[name];
    if (entry === undefined) {
      problems.push(`${name}: reads ${lists[0]?.pathname} whole and has no entry in the census`);
      continue;
    }
    const route = routeOf(routes, lists[0]?.pathname ?? "");
    if (new Set(lists.map(({ pathname }) => pathname)).size !== 1) {
      problems.push(`${name}: reads more than one list; the census names one read`);
    }
    const instant =
      entry.how === "instant"
        ? (DRIVER_INSTANT_READS as Record<string, InstantRead>)[name]
        : undefined;
    if (entry.how === "instant" && route?.asOf !== true) {
      problems.push(`${name}: is read at an instant, and ${route?.route} takes no as_of`);
    }
    if (entry.how === "instant" && instant === undefined) {
      problems.push(`${name}: is read at an instant and has no entry in DRIVER_INSTANT_READS`);
    }
    if (entry.how !== "instant" && Object.hasOwn(DRIVER_INSTANT_READS, name)) {
      problems.push(`${name}: is read ${entry.how} and has an entry in DRIVER_INSTANT_READS`);
    }
    if (instant !== undefined && route !== undefined) {
      if (instant.route !== route.route) {
        problems.push(
          `${name}: reads ${route.route}, and its DRIVER_INSTANT_READS entry says ${instant.route}`
        );
      }
      // A row holds a member its schema gives, or one only the route's description names: an
      // event's payload is `unknown` in the document, and the description lists what a cut takes
      // out of it.
      for (const member of instant.drawn) {
        if (!route.holdsMember(member) && !route.leftOut.includes(`/items/*/${member}`)) {
          problems.push(`${name}: reads ${member}, which a row of ${route.route} does not hold`);
        }
      }
      if (new Set(instant.drawn).size !== instant.drawn.length) {
        problems.push(`${name}: names a member twice`);
      }
    }
    if (entry.how === "after" && route?.route !== "/api/v2/agents") {
      problems.push(`${name}: is read by after, and only /api/v2/agents is a log on its key`);
    }
    if (entry.changes === (entry.how === "fixed")) {
      problems.push(
        `${name}: says its list ${entry.changes ? "changes" : "does not change"}, and is read ${entry.how}`
      );
    }
    if (entry.how === "by key") {
      const noCut = route?.asOf === true ? /at a cut/u : /takes no `as_of`/u;
      if (!noCut.test(entry.why)) {
        problems.push(
          `${name}: is read by key, and does not say why ${route?.asOf ? "no cut serves it" : "its route takes no `as_of`"}`
        );
      }
    }
    if (entry.why.length < 60) problems.push(`${name}: names no reason`);
    if (entry.how !== "after") {
      problems.push(
        ...(await censusReadProblems(
          name,
          entry.how,
          routes,
          instant !== undefined && route !== undefined ? { read: instant, route } : undefined
        ))
      );
    }
  }
  for (const name of Object.keys(DRIVER_WHOLE_LIST_CENSUS)) {
    if (!read.has(name)) problems.push(`${name}: is in the census and reads no list whole`);
  }
  for (const name of Object.keys(DRIVER_INSTANT_READS)) {
    if (!read.has(name)) {
      problems.push(`${name}: is in DRIVER_INSTANT_READS and reads no list whole`);
    }
  }
  // The census went through the driver's whole-list reads, not a handful.
  expect(read.size).toBeGreaterThan(20);
  expect(problems).toEqual([]);
});

/**
 * The agents list is read by position: a log on the session id, so each page after the first
 * sends `after` with the last session id the read holds and `offset` 0, and the read ends on a
 * page that comes back short. Sessions that join or leave move no later page, so the read holds no
 * count against `total` (a total that changes from page to page is no reason to read again) and
 * reads nothing again.
 */
test("the agents list is read by the last session id it holds, to a short page", async () => {
  const routes = v2ReadRoutes();
  const read = (script: PageScript) =>
    underScript(routes, script, async (driver, requests) => {
      const sessions = await driver.listAgents({ login: "alice" });
      return {
        sent: requests
          .filter(({ url }) => routeOf(routes, url.pathname)?.list === true)
          .map(({ url }) => sentOf(url)),
        sessions: sessions.map(({ session_id }) => session_id),
      };
    });

  // A page of one session, full, then another, then none: the total counts what the position
  // selects, so it falls as the read goes on.
  const byOne = await read(({ after }) =>
    after === null
      ? { limit: 1, rows: [1], total: 2 }
      : after === "row-1"
        ? { limit: 1, rows: [2], total: 1 }
        : { limit: 1, rows: [], total: 0 }
  );
  expect(byOne.sent).toEqual([
    FIRST,
    "offset=0 as_of=- after=row-1",
    "offset=0 as_of=- after=row-2",
  ]);
  expect(byOne.sessions).toEqual(["row-1", "row-2"]);

  // A page that holds fewer rows than its limit is the last, whatever the total says.
  const short = await read(({ after }) =>
    after === null ? { limit: 2, rows: [1, 2], total: 9 } : { limit: 2, rows: [3], total: 9 }
  );
  expect(short.sent).toEqual([FIRST, "offset=0 as_of=- after=row-2"]);
  expect(short.sessions).toEqual(["row-1", "row-2", "row-3"]);
});

/** What a read of the agents list sent and kept under `script`: each request, and the session ids
 *  it answered or what it threw. */
function readAgents(script: PageScript) {
  const routes = v2ReadRoutes();
  return underScript(routes, script, async (driver, requests) => {
    let sessions: string[] | undefined;
    let error: unknown;
    try {
      sessions = (await driver.listAgents({ login: "alice" })).map(({ session_id }) => session_id);
    } catch (thrown) {
      error = thrown;
    }
    return {
      error,
      sent: requests
        .filter(({ url }) => routeOf(routes, url.pathname)?.list === true)
        .map(({ url }) => sentOf(url)),
      sessions,
    };
  });
}

/** The agents as a pod of the release before this change answers them: `order` is its sessions,
 *  newest heartbeat first, a page of `limit` of them at the `offset` a request sends. It declares
 *  no `after`, so a request that sends one is refused `400 QUERY_KEY_UNKNOWN` naming `refuses`. */
const podBeforeAfter =
  (order: readonly number[], limit: number, refuses = "after"): PageScript =>
  ({ after, offset }) =>
    after === null
      ? { limit, rows: order.slice(offset, offset + limit), total: order.length }
      : { limit, refusal: "QUERY_KEY_UNKNOWN", refusedKey: refuses, rows: [], total: 0 };

/** `script`, but a read at the present after the first read of the list (`pass` 2 on) meets
 *  `row-2` again where its page at `offset` 2 should begin: the list changed under each read. */
const changingAfterTheFirstRead =
  (script: PageScript): PageScript =>
  (request) =>
    request.pass > 1 && request.offset === 2 && request.after === null
      ? { limit: 2, rows: [2], total: 3 }
      : script(request);

/**
 * A pod of the release before this change declares no `after`, and it refuses one `400
 * QUERY_KEY_UNKNOWN`. A read of the agents whose `after` is refused takes the whole list again by
 * offset at the present, keeping each session once by its key, and that read counts toward the
 * three. The refusal is told from another by the key it names: one that names another key, whose
 * message lists `after` all the same, fails the read.
 */
test("the agents list whose after is refused QUERY_KEY_UNKNOWN is read again by offset, each session once", async () => {
  const refused = await readAgents(podBeforeAfter([1, 2, 3], 2));
  expect(refused.error).toBeUndefined();
  expect(refused.sent).toEqual([FIRST, "offset=0 as_of=- after=row-2", FIRST, at(2)]);
  expect(refused.sessions).toEqual(["row-1", "row-2", "row-3"]);

  // The read after the refusal is the first of the three: a list that changes in each read of it
  // is read by offset three times, and the third finds it changed.
  const never = await readAgents(changingAfterTheFirstRead(podBeforeAfter([1, 2, 3], 2)));
  expect(never.error).toBeInstanceOf(ListChangedError);
  expect(never.sent).toEqual([
    FIRST,
    "offset=0 as_of=- after=row-2",
    ...Array.from({ length: 3 }, () => [FIRST, at(2)]).flat(),
  ]);

  // A refusal that names another key is the error it is: no read again.
  const other = await readAgents(podBeforeAfter([1, 2, 3], 2, "limit"));
  expect(String(other.error)).toContain('"code":"QUERY_KEY_UNKNOWN"');
  expect(other.sent).toEqual([FIRST, "offset=0 as_of=- after=row-2"]);
});

/**
 * A pod of the release before this change answers a page that sends no `after`, the first page
 * among them, newest heartbeat first. A first page of `limit` sessions whose ids do not ascend is
 * no page of a log on the session id, so the read takes the whole list again by offset at the
 * present, keeping each session once by its key, and that read counts toward the three. It sends
 * no `after`: a position read from a heartbeat-ordered page would skip each session whose id
 * sorts before the page's last id.
 */
test("the agents list whose first page of limit sessions does not ascend by id is read again by offset, each session once", async () => {
  const heartbeatFirst = podBeforeAfter([2, 1, 3], 2);
  const read = await readAgents(heartbeatFirst);
  expect(read.error).toBeUndefined();
  expect(read.sent).toEqual([FIRST, FIRST, at(2)]);
  expect(read.sessions).toEqual(["row-2", "row-1", "row-3"]);

  const never = await readAgents(changingAfterTheFirstRead(heartbeatFirst));
  expect(never.error).toBeInstanceOf(ListChangedError);
  expect(never.sent).toEqual([FIRST, ...Array.from({ length: 3 }, () => [FIRST, at(2)]).flat()]);
});

/**
 * Each later page of the read must start after the `after` it sent. A page whose first id does
 * not, whether it holds `limit` sessions or fewer, makes the read take the whole list again by
 * offset at the present, keeping each session once by its key, and that read counts toward the
 * three. A page whose own ids do not ascend is no log either.
 */
test("the agents list whose later page does not start after its after is read again by offset, each session once", async () => {
  // The page after `row-2` is answered once: a read that took it as it came and sent the same
  // `after` again would be answered nothing, so it ends rather than asks without end.
  const laterPage = (later: readonly number[]): PageScript => {
    let asked = 0;
    return (request) => {
      if (request.after === null) return podBeforeAfter([1, 2, 3], 2)(request);
      asked += 1;
      return { limit: 2, rows: asked === 1 ? later : [], total: 3 };
    };
  };
  const afterTheAfter = "offset=0 as_of=- after=row-2";
  for (const later of [[1, 3], [1], [3, 2]]) {
    const read = await readAgents(laterPage(later));
    expect(read.error, `a later page of ${later}`).toBeUndefined();
    expect(read.sent, `a later page of ${later}`).toEqual([FIRST, afterTheAfter, FIRST, at(2)]);
    expect(read.sessions, `a later page of ${later}`).toEqual(["row-1", "row-2", "row-3"]);
  }

  const never = await readAgents(changingAfterTheFirstRead(laterPage([1, 3])));
  expect(never.error).toBeInstanceOf(ListChangedError);
  expect(never.sent).toEqual([
    FIRST,
    afterTheAfter,
    ...Array.from({ length: 3 }, () => [FIRST, at(2)]).flat(),
  ]);
});

/**
 * A first page shorter than `limit` holds the whole list, and it needs no check: its sessions are
 * kept as they came, in whatever order, with no read again.
 */
test("the agents list whose first page is shorter than its limit is kept with no check", async () => {
  const read = await readAgents(podBeforeAfter([2, 1], 3));
  expect(read.error).toBeUndefined();
  expect(read.sent).toEqual([FIRST]);
  expect(read.sessions).toEqual(["row-2", "row-1"]);
});
