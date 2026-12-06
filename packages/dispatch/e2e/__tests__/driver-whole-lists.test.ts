/** The driver's whole-list census, the twin of the client's in `web/src/__tests__/client.test.ts`
 *  ("every read of a list route through the client reads every row, or is one its view pages
 *  itself", and the census of how each whole list is kept): a row of a browser test reads what
 *  `e2e/api.ts` answers as Dispatch's whole list, so a read of one page of a list route there sees
 *  a list cut short at the route's default limit, and a read by offset of a list that a row of
 *  the test, or a stand-in it started, writes to while the driver reads can repeat a row or skip
 *  one. Both censuses put a read to the same Dispatch and judge it by the same rules
 *  (`web/src/__tests__/whole-list-census-support.ts`); each keeps its own table. */

import { afterAll, expect, spyOn, test } from "bun:test";
import { restoreEnvironment } from "@legion/test-fixtures/environment";
import { holdRefusedPort } from "@legion/test-fixtures/refused-port";

import {
  at,
  type CensusEntry,
  censusAnswer,
  censusScripts,
  changingAfterTheFirstRead,
  entryProblems,
  everyRowProblems,
  FIRST,
  type InstantCensus,
  type PageScript,
  podBeforeAfter,
  type ReadRoute,
  routeOf,
  type Settled,
  STEADY,
  scriptProblems,
  sentOf,
  v2ReadRoutes,
} from "../../web/src/__tests__/whole-list-census-support";
import { type InstantRead, ListChangedError } from "../../web/src/api/whole-list";
import type * as driverModule from "../api";
import { DRIVER_INSTANT_READS } from "../whole-list-census";

// e2e/api.ts reads its port when it loads (`baseUrlOf`), so the rows set it and then load the
// module, as packages/pi-legion/scripts/skill-scenarios/seed.test.ts does; PLAYWRIGHT_BASE_URL
// would point it somewhere else. Both go back to what the caller held once the file ends.
restoreEnvironment(["DISPATCH_E2E_PORT", "PLAYWRIGHT_BASE_URL"]);

/** How long the census lets one call run before it judges the call by the requests it made by
 *  then, as it judges a call that threw. Its Dispatch answers every request at once, so a call
 *  still out after this waits on something no answer of Dispatch's settles. */
const SETTLE_MS = 2_000;

/** What `start()` settled with within `SETTLE_MS`: its value, what it threw, or that it was still
 *  out. The census's own timer is cleared either way, so no call leaves it running. */
async function settledWithin(start: () => unknown): Promise<Settled> {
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
const DRIVER_WHOLE_LIST_CENSUS: Record<string, CensusEntry> = {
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
      "`/issues/{key}/decisions`: each `decision` block of the issue's documents and each " +
      "answered ask, in the order of the read's entries (an answer's time, else a " +
      "resolution's, else the version a decision's words last changed in); an answer adds a " +
      "row, and a write to a document moves, adds or removes a decision. Two rows can share a " +
      "`block_id` (a decision of each of two documents, or answered asks of the issue itself, " +
      "which name none), so a row is kept by its `ref`. The route takes no `as_of`",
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
  listHandoffs: {
    changes: true,
    how: "by key",
    why:
      "`/issues/{key}/handoffs?include=body`: newest first (sort=-created_at, then by phase and " +
      "the newest version); a handoff a session records lands at the front and moves every " +
      "later row. The route takes no `as_of`",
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
  listProjectArtifacts: {
    changes: true,
    how: "instant",
    why:
      "`/projects/{key}/artifacts?issue=none`: a project's own documents, files and images " +
      "oldest first; one uploaded lands after, an untouched one removed leaves, and a write " +
      "dated by its transaction's start can land before the rows already read. The route takes " +
      "`as_of`",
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
 *  instant the answer names; and every other request `{}` (`censusAnswer`). */
async function underScript<T>(
  routes: readonly ReadRoute[],
  script: PageScript,
  run: (driver: typeof driverModule, requests: SentRequest[]) => Promise<T>
): Promise<T> {
  const { driver, signIn } = await loadDriver();
  const requests: SentRequest[] = [];
  const answer = censusAnswer(routes, script);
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
    return answer(method, url);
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
      problems.push(
        ...everyRowProblems(name, reads, routes, settled, Object.hasOwn(ONE_PAGE_BY_DESIGN, name))
      );
    }
  });
  // The census went through the driver's reads, not a handful.
  expect(readers).toBeGreaterThan(30);
  expect(problems).toEqual([]);
});

/** The driver's census of reads at an instant, as the entry checks read it. */
const DRIVER_INSTANT_CENSUS: InstantCensus = {
  entries: DRIVER_INSTANT_READS,
  label: "DRIVER_INSTANT_READS",
};

/**
 * One whole-list function of the driver, read under each script of `censusScripts` (the steady
 * list, each change, each cut, and the pages that leave out members) as its class says it reads.
 * Answers what it found wrong, each line naming the function; none when the function reads as its
 * census entry says.
 */
async function censusReadProblems(
  name: string,
  how: Exclude<CensusEntry["how"], "after">,
  routes: readonly ReadRoute[],
  instant: { read: InstantRead; route: ReadRoute } | undefined
): Promise<string[]> {
  const problems: string[] = [];
  for (const [script, run] of censusScripts(instant, "/items/*/payload/body")) {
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
    const thrown = "error" in settled ? settled.error : undefined;
    problems.push(
      ...scriptProblems({
        how,
        name,
        refused: thrown instanceof Error && thrown.message.includes('"code":"QUERY_KEY_UNKNOWN"'),
        rejected: thrown instanceof ListChangedError,
        script,
        sent,
      })
    );
  }
  return problems;
}

/**
 * Every whole-list read of the driver is in `DRIVER_WHOLE_LIST_CENSUS` and reads as it says, over
 * every function `e2e/api.ts` exports as the client's census reads its methods: a function that
 * reads a list route whole - one its caller does not page (`ONE_PAGE_BY_DESIGN`) - has an entry,
 * and every entry is a function that does. Each is read under the scripts of `censusScripts`
 * (`web/src/__tests__/whole-list-census-support.ts`):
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
    const instant = entry.how === "instant" ? DRIVER_INSTANT_CENSUS.entries[name] : undefined;
    // A row holds a member its schema gives, or one only the route's description names: an
    // event's payload is `unknown` in the document, and the description lists what a cut takes
    // out of it.
    problems.push(
      ...entryProblems({
        census: DRIVER_INSTANT_CENSUS,
        entry,
        instant,
        lists,
        membersFromDescription: true,
        name,
        route,
      })
    );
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
