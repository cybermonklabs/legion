/** The driver's whole-list census, the twin of the client's in `web/src/__tests__/client.test.ts`
 *  ("every read of a list route through the client reads every row, or is one its view pages
 *  itself"): a row of a browser test reads what `e2e/api.ts` answers as Dispatch's whole list, so a
 *  read of one page of a list route there sees a list cut short at the route's default limit. */

import { expect, spyOn, test } from "bun:test";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { restoreEnvironment } from "@legion/test-fixtures/environment";
import { holdRefusedPort } from "@legion/test-fixtures/refused-port";

import type * as driverModule from "../api";

// e2e/api.ts reads its port when it loads (`baseUrlOf`), so the row sets it and then loads the
// module, as packages/pi-legion/scripts/skill-scenarios/seed.test.ts does; PLAYWRIGHT_BASE_URL
// would point it somewhere else. Both go back to what the caller held once the row ends.
restoreEnvironment(["DISPATCH_E2E_PORT", "PLAYWRIGHT_BASE_URL"]);

/** What the census reads of `dispatch-openapi-v2.json`: each route's GET, and the schema of its
 *  `200` answer, a `$ref` into `components.schemas` or the schema itself. */
interface OpenApiSchema {
  $ref?: string;
  properties?: Record<string, unknown>;
}

interface OpenApiDocument {
  components: { schemas: Record<string, OpenApiSchema> };
  paths: Record<
    string,
    {
      get?: {
        responses?: Record<string, { content?: Record<string, { schema?: OpenApiSchema }> }>;
      };
    }
  >;
}

/** One GET route of the `/api/v2` document: its path pattern, split into its segments, and
 *  whether it is a list route, an operation whose `200` answer holds `items` and `limit` - the
 *  page `/api/v2` answers a list with. */
interface ReadRoute {
  list: boolean;
  route: string;
  segments: string[];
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
    return [{ list, route, segments: route.split("/") }];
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
  getIssueEvents: "takes its page from its caller (`page`)",
  listMyAnswers: "takes its page from its caller (`page`)",
  listMyReplies: "takes its page from its caller (`page`)",
  search:
    "the palette's own read: the first page of ranked hits, which a row reads the hit it clicks " +
    "from, as the palette does",
};

/**
 * Every read of a list route through the driver reads the whole list, over every function
 * `e2e/api.ts` exports, found from the module itself rather than from a list, so a function added
 * later is in the census without anyone naming it. Each is called with one argument that stands
 * for any of them, as the client's census calls each method: a string where a path wants one
 * (`owner/repo`), an empty JSON object where a body does, and options naming the login a call signs
 * in as. Its Dispatch is a stub of `globalThis.fetch`: it answers the dev sign-in with a session
 * cookie, so a call made as a person goes on to its own request; each GET of a list route of the
 * `/api/v2` document with a page of one row, `limit` 1, and a `total` of `WHOLE_LIST_TOTAL` - no
 * `offset`, or `offset` 0, gets the first row, `offset` 1 the second, and a later one none; and
 * every other request `{}`.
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

  // A port the row holds bound and never listening, so a request that got past the stub would be
  // refused rather than reach anything.
  const refused = holdRefusedPort();
  process.env.DISPATCH_E2E_PORT = String(refused.port);
  delete process.env.PLAYWRIGHT_BASE_URL;
  const driver: typeof driverModule = await import("../api");
  const signIn = new URL(driver.devSignInPath("census"), driver.baseUrl).pathname;
  const requests: { method: string; url: URL }[] = [];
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
    if (method !== "GET" || listOf(url.pathname) === undefined) return Response.json({});
    const offset = Number(url.searchParams.get("offset") ?? "0");
    return Response.json({
      items: offset < WHOLE_LIST_TOTAL ? [{ id: `row-${offset + 1}` }] : [],
      limit: 1,
      offset,
      total: WHOLE_LIST_TOTAL,
    });
  }) as typeof fetch);
  const anything = Object.assign(new String("owner/repo"), {
    issue: "CORE-1",
    key: "census-key",
    login: "alice",
    toJSON: () => ({}),
  });
  const problems: string[] = [];
  let readers = 0;
  try {
    for (const [name, exported] of Object.entries(driver)) {
      if (typeof exported !== "function") continue;
      const call = exported as (...args: unknown[]) => unknown;
      const before = requests.length;
      const settled = await settledWithin(() =>
        call(...Array.from({ length: Math.max(call.length, 4) }, () => anything))
      );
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
  } finally {
    fetches.mockRestore();
    // The session cookies the stub's sign-in minted, which no later file's Dispatch issued.
    driver.forgetSessions();
    refused.release();
  }
  // The census went through the driver's reads, not a handful.
  expect(readers).toBeGreaterThan(30);
  expect(problems).toEqual([]);
});
