import os
import sys

D = "/tmp/cmdr2.q7Ot/"
OUT = D + "c1/"
os.makedirs(OUT, exist_ok=True)
E = "packages/envoy-client/src/"
TESTS = E + "__tests__/"
C = "packages/contracts/src/"
warn = []
paths = {}


def edit(source, path, *pairs, cuts=()):
    text = open(D + source).read()
    for first, last, new in cuts:
        if text.count(first) != 1 or last not in text[text.index(first):]:
            warn.append(f"{path}: cut {text.count(first)}: {first[:70]!r}")
            continue
        i = text.index(first)
        text = text[:i] + new + text[text.index(last, i):]
    for pair in pairs:
        old, new, count = (*pair, 1)[:3]
        if text.count(old) != count:
            warn.append(f"{path}: {text.count(old)} not {count}: {old[:90]!r}")
        text = text.replace(old, new)
    put(path, text)


def put(path, text):
    name = path.replace("/", "__")
    open(OUT + name, "w").write(text)
    paths[path] = OUT + name


edit(
    "h/dispatch-http.ts",
    E + "dispatch-http.ts",
    (
        """    const request = { q: query, ...options };
    if (read.asOf !== undefined) {
      return this.#read(["api", "v1", "search", "results"], request, read);
    }
    const { items, ...answer } = await this.#read<SearchResultsV2>(
      ["api", "v2", "search-results"],
      request,
      read
    );
""",
        """    const { project = "", ...filters } = options;
    const { items, ...answer } = await this.#read<SearchResultsV2>(
      ["api", "v2", "search-results"],
      { q: query, ...(project.trim() === "" ? {} : { project }), ...filters },
      read
    );
""",
    ),
    (
        """    if (read.asOf !== undefined) {
      return this.#read(["api", "v1", ...owner, "events"], query, read);
    }
""",
        "",
    ),
    (
        "gives no answer as of that time: this Dispatch server answers no read at a past time there. ${said}`;\n",
        """gives no answer as of that time: this Dispatch server answers no read at a past time there. ${said}`;
    case "QUERY_KEY_UNKNOWN":
      return refusal.queryKey === "as_of"
        ? `${route} cannot be read as of ${cut} yet: this Dispatch server is older than as_of on that route, and it read nothing. Try again after Dispatch is updated. ${said}`
        : undefined;
""",
    ),
)
edit(
    "h/issues.ts",
    E + "dispatch-commands/issues.ts",
    (
        "        ...(project ? { project } : {}),\n        ...(limit === undefined ? {} : { limit }),\n        ...(offset === undefined",
        "        ...(project === undefined ? {} : { project }),\n        ...(limit === undefined ? {} : { limit }),\n        ...(offset === undefined",
    ),
)
edit(
    "o/search-answer.ts",
    E + "search-answer.ts",
    (
        'import { linkFor } from "./dispatch-commands/links";\n',
        'import { linkFor } from "./dispatch-commands/links";\nimport type { SearchRead } from "./dispatch-http";\n',
    ),
    ('  | Omit<SearchResponse, "filters">\n', "  | SearchRead\n"),
)
edit(
    "o/search-answer.test.ts",
    TESTS + "search-answer.test.ts",
    (
        'import { type SearchAnswerRead, searchAnswer } from "../search-answer";\n',
        'import type { SearchRead } from "../dispatch-http";\nimport { type SearchAnswerRead, searchAnswer } from "../search-answer";\n',
    ),
    ("Exclude<SearchAnswerRead, SearchResponse>", "Exclude<SearchAnswerRead, SearchRead>"),
)
edit(
    "t/dispatch-execute.test.ts",
    TESTS + "dispatch-execute.test.ts",
    (
        """    ...notRun.map(
      ([code, refusal]) =>
        [
          "dispatch_search",
          code,
          "/api/v2/search-results?",
          { query: "astrolabe", kind: ["issue"] },
          refusal,
        ] as const
    ),
""",
        "",
    ),
    (
        'if (pathname === "/api/v1/issues/DSP-42/events") return answer(events);',
        'if (pathname === "/api/v2/issues/DSP-42/events") return answer(pageOf(events));',
    ),
)
edit(
    "t/dispatch-http.test.ts",
    TESTS + "dispatch-http.test.ts",
    (
        'import { fakeSearchPage, fakeSearchResponse } from "./fake-search-response";\n',
        'import { fakeSearchPage } from "./fake-search-response";\n',
    ),
    (
        'test("a search of the present reads search-results, and its items are the results"',
        'test("a search reads search-results, and its items are the results"',
    ),
    (
        '  test("a search of the past reads the route that answers a past time", async () => {\n    const body = fakeSearchResponse([foundDocument], secondPage);\n    const answered = jsonResponse(body);\n',
        """  test("a search with a blank project names no project", async () => {
    for (const project of ["", "   "]) {
      const { fetchImpl, requests } = fakeFetch([jsonResponse(fakeSearchPage([]))]);
      const client = new DispatchClient(
        "http://dispatch.test",
        bearerCredential("secret"),
        fetchImpl
      );
      await client.search("astrolabe", { project });
      expect(requests.map(({ url }) => new URL(url).pathname + new URL(url).search)).toEqual([
        "/api/v2/search-results?q=astrolabe",
      ]);
    }
  });

  test("a search at a past time asks the same address with the time", async () => {
    const page = fakeSearchPage([foundDocument], secondPage);
    const answered = jsonResponse(page);
""",
    ),
    (
        """    expect<unknown>(found).toEqual(body);
    expect(requests.map(({ url }) => new URL(url).pathname + new URL(url).search)).toEqual([
      "/api/v1/search/results?q=astrolabe&project=LEGION&as_of""",
        """    const { items, ...answer } = page;
    expect<unknown>(found).toEqual({ ...answer, results: items });
    expect(requests.map(({ url }) => new URL(url).pathname + new URL(url).search)).toEqual([
      "/api/v2/search-results?q=astrolabe&project=LEGION&as_of""",
    ),
    (
        'test("the event log of an issue or a document is a page at the present and a list at a past time"',
        'test("the event log of an issue or a document is a page, now and at a past time"',
    ),
    (
        """      const past = jsonResponse(events);
      past.headers.set(DISPATCH_AS_OF_HEADER, "2026-11-10T12:00:00.000000Z");
      const { fetchImpl, requests } = fakeFetch([
        jsonResponse({ items: events, total: 1, limit: 10, offset: 0 }),
        past,
      ]);
""",
        """      const page = { items: events, total: 1, limit: 10, offset: 0 };
      const past = jsonResponse(page);
      past.headers.set(DISPATCH_AS_OF_HEADER, "2026-11-10T12:00:00.000000Z");
      const { fetchImpl, requests } = fakeFetch([jsonResponse(page), past]);
""",
    ),
    ("        `/api/v1${path}?after=4&limit=10&as_of", "        `/api/v2${path}?after=4&limit=10&as_of"),
)
edit(
    "t/as-of-stand-in.ts",
    TESTS + "as-of-stand-in.ts",
    (
        'import { fakeSearchPage, fakeSearchResponse } from "./fake-search-response";\n',
        'import { fakeSearchPage } from "./fake-search-response";\n',
    ),
    (
        '  "/api/v1/issues/{key}/events",\n  "/api/v1/artifacts/{id}/events",\n',
        '  "/api/v2/issues/{key}/events",\n  "/api/v2/artifacts/{id}/events",\n',
    ),
    ('  "/api/v1/search/results",\n', '  "/api/v2/search-results",\n'),
    (
        'const NO_HISTORY_ROUTES = [\n  "/api/v2/issues/{key}/events",\n  "/api/v2/search-results",\n',
        "const NO_HISTORY_ROUTES = [\n",
    ),
    (
        '    body: fakeSearchResponse([presentOnly(searchHit(), when, ["href", "snippet"]) as SearchResult]),\n    absent: ["/results/*/href", "/results/*/snippet"],\n',
        '    body: fakeSearchPage([presentOnly(hit, when, ["href", "snippet"]) as SearchResult]),\n    absent: ["/items/*/href", "/items/*/snippet"],\n',
    ),
    (
        """function searchHit() {
  return {
    kind: "ask",
""",
        """function searchResults(when: When): Answered {
  const hit = {
    kind: "ask",
""",
    ),
    (
        """    ask: { state: "open" },
  };
}

function searchResults(when: When): Answered {
  return {
""",
        """    ask: { state: "open" },
  };
  return {
""",
    ),
    (
        """    case "GET /api/v1/search/results":
      return searchResults(when);
    case "GET /api/v2/search-results":
      return { body: fakeSearchPage([searchHit() as SearchResult]) };
""",
        """    case "GET /api/v2/search-results":
      return searchResults(when);
""",
    ),
    cuts=[
        ('    case "GET /api/v1/issues/{key}/events": {', '    case "GET /api/v2/issues/{key}/events": {', "")
    ],
)
edit(
    "t/dispatch-as-of-calls.test.ts",
    TESTS + "dispatch-as-of-calls.test.ts",
    (
        'import { fakeSearchPage, fakeSearchResponse } from "./fake-search-response";\n',
        'import { fakeSearchPage } from "./fake-search-response";\n',
    ),
    (
        '    case "GET /api/v1/search/results":\n      return Response.json(fakeSearchResponse([]));\n',
        "",
    ),
    cuts=[
        (
            '  {\n    routes: ["GET /api/v1/issues/{key}/events"],',
            '  { routes: ["GET /api/v1/events/log"]',
            """  {
    routes: ["GET /api/v2/issues/{key}/events"],
    kind: "answers",
    calledBy: [
      "read: an issue a session claims and routes",
      "read: an issue named owner/repo#n",
      "read: an issue's log, with bodies its events cut",
    ],
    calledAtACutBy: ["doc-read: --version"],
  },
  { routes: ["GET /api/v2/artifacts/{id}/events"], kind: "answers" },
""",
        ),
        (
            '  {\n    routes: ["GET /api/v1/search/results"],',
            '  {\n    routes: ["GET /api/v1/agents/{session_id}/answers"],',
            """  {
    routes: ["GET /api/v2/search-results"],
    kind: "answers",
    calledBy: ["search: a query"],
  },
""",
        ),
        ('    case "GET /api/v1/issues/{key}/events": {', '    case "GET /api/v2/issues/{key}/events": {', ""),
    ],
)
edit(
    "t/dispatch-as-of.test.ts",
    TESTS + "dispatch-as-of.test.ts",
    (
        """  const noHistory = routesCalled(present, "no history");
  const answers = [
    ...routesCalled(present, "answers"),
    ...noHistory.flatMap((route) => READ_AT_A_CUT_FROM[route] ?? []),
  ];
""",
        "",
    ),
    (
        "noHistoryAtThePresent: noHistory.filter((route) => READ_AT_A_CUT_FROM[route] === undefined),",
        'noHistoryAtThePresent: routesCalled(present, "no history").sort(),',
    ),
    (
        "    answersAtTheCut: answers.sort(),\n",
        '    answersAtTheCut: routesCalled(present, "answers").sort(),\n',
    ),
    cuts=[("const READ_AT_A_CUT_FROM", "function said(run: Run)", "")],
)
LAST = """    }).toEqual({ code: 1, start: true, words: true });
  });
});
"""
edit(
    "t/as-of-refusals.test.ts",
    TESTS + "as-of-refusals.test.ts",
    (
        LAST,
        LAST[: -len("});\n")]
        + """
  test("a search of a server older than as_of on its route says that, and that nothing was read", async () => {
    const said =
      'this route does not declare the query key "as_of"; it declares author, from, keywords_only, kind, limit, number_project, offset, project, q, session, status, to';
    const run = await standIn.run([...READ_FORMS.search, "--as-of", CUT], {
      refuseAtCut: () =>
        Response.json({ code: "QUERY_KEY_UNKNOWN", error: said, key: "as_of" }, { status: 400 }),
    });
    expect(run.code, output(run)).toBe(1);
    expect(output(run)).toMatch(
      /^QUERY_KEY_UNKNOWN: GET \\S*\\/api\\/v2\\/search-results\\S* cannot be read as of 2026-11-10T12:00:00Z yet: this Dispatch server is older than as_of on that route, and it read nothing\\. Try again after Dispatch is updated\\. Dispatch said: /u
    );
    expect(output(run)).toContain(said);
    expect(run.calls.filter((call) => call.route !== "GET /api/v1/whoami")).toHaveLength(1);
  });

  test("a query key other than as_of that the server does not know keeps the server's own words", async () => {
    const run = await standIn.run([...READ_FORMS.search, "--as-of", CUT], {
      refuseAtCut: () =>
        Response.json(
          { code: "QUERY_KEY_UNKNOWN", error: "no query key kind here", key: "kind" },
          { status: 400 }
        ),
    });
    expect(run.code, output(run)).toBe(1);
    expect(output(run)).toStartWith("QUERY_KEY_UNKNOWN: no query key kind here");
  });
});
""",
    ),
)
edit(
    "o/kac.recordings.ts",
    "packages/envoy-client/test/kind-at-cut/recordings.ts",
    (
        "const ISSUE_READ = /^\\/api\\/v2(\\/issues\\/[^/]+)$/;\n",
        """const ISSUE_READ = /^\\/api\\/v2(\\/issues\\/[^/]+)$/;
const EVENT_LOG = /^\\/api\\/v2(\\/(?:issues|artifacts)\\/[^/]+\\/events)$/;

function asEventPageV2(exchange: Exchange, url: URL): Exchange {
  const items = jsonBody<readonly unknown[]>(exchange);
  const limit = Number(url.searchParams.get("limit"));
  const absent = absentOf(exchange).map((pointer) => `/items${pointer}`);
  const kept = exchange.headers.flatMap((name, at) =>
    at % 2 === 1 || name.toLowerCase() === DISPATCH_AS_OF_ABSENT_HEADER.toLowerCase()
      ? []
      : [name, exchange.headers[at + 1] ?? ""]
  );
  return {
    ...exchange,
    route: `${url.pathname}${url.search}`,
    headers: absent.length === 0 ? kept : [...kept, DISPATCH_AS_OF_ABSENT_HEADER, absent.join(",")],
    body_base64: Buffer.from(
      JSON.stringify({ items, total: items.length, limit, offset: 0 })
    ).toString("base64"),
  };
}
""",
    ),
    (
        "    const key = routeKey(method, route);\n    const exchange = recorded.get(key);\n",
        """    const key = routeKey(method, route);
    const eventLog = EVENT_LOG.exec(url.pathname)?.[1];
    if (eventLog !== undefined && !recorded.has(key)) {
      return asEventPageV2(lookup(method, `/api/v1${eventLog}${url.search}`), url);
    }
    const exchange = recorded.get(key);
""",
    ),
)
edit(
    "t/log-and-search.live.test.ts",
    TESTS + "log-and-search.live.test.ts",
    (
        """      const asked = new URLSearchParams({ q: query });
      for (const [name, value] of Object.entries(rest)) asked.set(name, String(value));
      for (const named of kind) asked.append("kind", named);
      return `/api/v1/search/results?${asked}`;
""",
        """      const members = new URLSearchParams({ q: query });
      for (const [name, value] of Object.entries(rest)) members.set(name, String(value));
      for (const named of kind) members.append("kind", named);
      return `/api/v1/search/results?${members}`;
""",
    ),
    (
        "    asked.length = 0;\n    const measured = { took_ms: 0, search_id: \"\", filters: {} };\n",
        "    asked.length = 0;\n",
    ),
    (
        "const asked: string[] = [];\n",
        'const measured = { took_ms: 0, search_id: "", filters: {} };\n\nconst asked: string[] = [];\n',
    ),
    (
        'import type { DispatchEvent, SearchResponse } from "@legion/contracts";\n',
        'import {\n  DISPATCH_AS_OF_SEARCH_NOT_FILLED,\n  type DispatchEvent,\n  type SearchResponse,\n} from "@legion/contracts";\n',
    ),
    (
        'import { DispatchClient, DispatchServiceError, type SearchOptions } from "../dispatch-http";\n',
        'import {\n  type AsOfRead,\n  DispatchClient,\n  DispatchServiceError,\n  type SearchOptions,\n} from "../dispatch-http";\n',
    ),
    (
        """    if (stack === undefined) throw new Error("the Dispatch stack did not start");
    const [clock] = await stack.readDatabase<[{ readonly now: Date }]>(
      (database) => database`select now() as now`
    );
    const now = clock.now.toISOString();
    await comment("The astrolabe lamp went out.");
""",
        """    const now = await databaseTime();
    await comment("The astrolabe lamp went out.");
""",
    ),
    (
        "  beforeAll(async () => {\n    stack = await startDispatchStack(",
        """  async function databaseTime(): Promise<string> {
    if (stack === undefined) throw new Error("the Dispatch stack did not start");
    const [clock] = await stack.readDatabase<[{ readonly now: Date }]>(
      (database) => database`select now() as now`
    );
    return clock.now.toISOString();
  }

  beforeAll(async () => {
    stack = await startDispatchStack(""",
    ),
    (
        """    expect(then.stdout).not.toContain("went out.");
  });
""",
        """    expect(then.stdout).not.toContain("went out.");
  });

  test("each log and a search at a past time answer what the v1 routes answer then, without a later comment", async () => {
    const { artifact } = await asPerson<{ artifact: { id: string } }>(
      "POST",
      `/api/v1/projects/${PROJECT}/artifacts`,
      { name: "log.md", content: "# Log\\n\\nThe astrolabe lamp was trimmed.\\n" }
    );
    const cut = await databaseTime();
    const past = { asOf: cut };
    const atCut = `as_of=${encodeURIComponent(cut)}`;
    await comment("The binnacle came later.");
    await asPerson("POST", `/api/v1/artifacts/${artifact.id}/comments`, {
      body: "The binnacle came later here too.",
    });
    asked.length = 0;
    for (const [path, read] of [
      [`issues/${issue.key}`, (at: AsOfRead) => client.getIssueEvents(issue.key, 0, 200, at)],
      [
        `artifacts/${artifact.id}`,
        (at: AsOfRead) => client.getArtifactEvents(artifact.id, 0, 200, at),
      ],
    ] as const) {
      const now = await read({});
      const then = await read(past);
      expect(then.length, path).toBeGreaterThan(0);
      expect(then.map(({ seq }) => seq)).toEqual(now.slice(0, then.length).map(({ seq }) => seq));
      expect(JSON.stringify(now), path).toContain("binnacle");
      expect(JSON.stringify(then), path).not.toContain("binnacle");
      expect<unknown>(then.map(asInV1), path).toEqual(
        await asMachine("GET", `/api/v1/${path}/events?after=0&limit=200&${atCut}`)
      );
    }

    await until(
      "a search at the present finds both later comments",
      async () => (await client.search("binnacle")).total >= 2
    );
    for (const query of ["astrolabe", "binnacle"]) {
      const then = await until("the table of past text reaches the cut", () =>
        client.search(query, {}, past).catch((error: unknown) => {
          if (
            error instanceof DispatchServiceError &&
            error.code === DISPATCH_AS_OF_SEARCH_NOT_FILLED
          )
            return undefined;
          throw error;
        })
      );
      expect(then.total > 0, query).toBe(query === "astrolabe");
      const v1 = await asMachine<SearchResponse>(
        "GET",
        `/api/v1/search/results?q=${query}&${atCut}`
      );
      expect<unknown>({ ...then, ...measured }, query).toEqual({ ...v1, ...measured });
    }
    expect(new Set(asked)).toEqual(
      new Set([
        `/api/v2/issues/${issue.key}/events`,
        `/api/v2/artifacts/${artifact.id}/events`,
        "/api/v2/search-results",
      ])
    );
  });
""",
    ),
)
edit(
    "o/dispatch-api-constants.ts",
    C + "dispatch-api-constants.ts",
    cuts=[
        (
            "/** The members `GET /api/v1/search` carried before",
            "/** The code of the `401` Dispatch itself answers a request whose sign-in it reads",
            "",
        )
    ],
)
edit(
    "o/dispatch-api.test.ts",
    C + "dispatch-api.test.ts",
    ("  everyBuildReadsSearch,\n", ""),
    ("  SEARCH_MEMBERS_EVERY_BUILD_READS,\n", ""),
)
text = open(paths[C + "dispatch-api.test.ts"]).read()
put(
    C + "dispatch-api.test.ts",
    text[: text.index('\ntest("a search of the members every build reads stays on')],
)
edit(
    "o/export-surface.main.json",
    C + "export-surface.main.json",
    ('    "SEARCH_MEMBERS_EVERY_BUILD_READS": "constant",\n', ""),
    ('    "everyBuildReadsSearch": "function",\n', ""),
)
edit(
    "o/dispatch-tools-constants.ts",
    C + "dispatch-tools-constants.ts",
    (
        'import type { GraphNode, paths } from "./dispatch-api.generated";\nimport { SEARCH_RESULT_KINDS } from "./dispatch-api-constants";\n',
        'import type { GraphNode } from "./dispatch-api.generated";\nimport { SEARCH_RESULT_KINDS } from "./dispatch-api-constants";\nimport type { paths } from "./dispatch-api-v2.generated";\n',
    ),
    ('paths["/api/v1/search/results"]', 'paths["/api/v2/search-results"]'),
)

STAMP = "20270102-093000"
TAIL = "time: 2027-01-02T09:30:00Z\ncustom:\n  Issue: INFRA-10462\n"
COMMAND = (
    """kind: Changed
body: |-
  `dispatch read`, `dispatch doc-read` and `dispatch search` read events and search results at `/api/v2` at a past time too, with `--as-of` or with a token that carries a past time.
  They print what they printed before.
  They need a Dispatch server that takes `as_of` at `GET /api/v2/issues/{key}/events`, `GET /api/v2/artifacts/{id}/events` and `GET /api/v2/search-results`.
  An older server refuses the read, and the refusal says that the server is older and that it read nothing.
"""
    + TAIL
)
for package in ("packages/claude-envoy", "packages/pi-envoy", "plugins/pi-dispatch"):
    put(f"{package}/.changes/unreleased/INFRA-10462-command-as-of-Changed-{STAMP}.yaml", COMMAND)
put(
    f"packages/envoy-client/.changes/unreleased/INFRA-10462-command-as-of-Changed-{STAMP}.yaml",
    """kind: Changed
body: |-
  `DispatchClient.getIssueEvents`, `getArtifactEvents` and `search` read the same `/api/v2` addresses with `asOf` as without it.
  `search` sends no `project` for one of white space only, which `/api/v2` refuses.
"""
    + TAIL,
)
put(
    f"packages/contracts/.changes/unreleased/INFRA-10462-command-as-of-Removed-{STAMP}.yaml",
    """kind: Removed
body: |-
  `everyBuildReadsSearch` and `SEARCH_MEMBERS_EVERY_BUILD_READS` are gone: every search goes to one address, so nothing chooses between two.
"""
    + TAIL,
)
open(D + "c1.map", "w").write("".join(f"{a} {b}\n" for a, b in paths.items()))
print("\n".join(warn) or "no warning", len(paths))
sys.exit(1 if warn else 0)
