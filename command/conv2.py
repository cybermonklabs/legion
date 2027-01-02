import os
import re

T = "/tmp/cmdr2.q7Ot/t/"
N = "/tmp/cmdr2.q7Ot/n2/"
os.makedirs(N, exist_ok=True)
warn = []


C1 = {p.split(" ")[0].split("/")[-1]: p.split(" ")[1] for p in open("/tmp/cmdr2.q7Ot/c1.map").read().splitlines()}


def load(f):
    return open(C1.get(f, T + f)).read()


def save(f, s):
    open(N + f, "w").write(s)


def sub(f, s, old, new, count=1):
    if s.count(old) != count:
        warn.append(f"{f}: {s.count(old)} not {count}: {old[:90]!r}")
    return s.replace(old, new)


def imported(f, s, names):
    line = f'import {{ {", ".join(names)} }} from "./fake-event-log";\n'
    spots = [m for m in re.finditer(r'^(?:import .*|\} from ".*");\n', s, re.M) if 'from "./' in m.group(0)]
    after = [m for m in spots if re.search(r'from "(\./[^"]+)"', m.group(0)).group(1) < "./fake-event-log"]
    if after:
        at = after[-1].end()
    elif spots:
        at = spots[0].start()
    else:
        at = [m for m in re.finditer(r'^(?:import .*|\} from ".*");\n', s, re.M)][-1].end()
    return s[:at] + line + s[at:]


def logs(s, bare):
    s = re.sub(r'\b(target|url)\.pathname === "/api/v2/issues/([A-Z]+-\d+)/events"', r'eventLogOf(\1) === "\2"', s)
    s = re.sub(r"\btarget\.pathname === `/api/v2/issues/\$\{key\}/events`", "eventLogOf(target) === key", s)
    s = re.sub(r'(?<![.\w])pathname === "/api/v[12]/issues/([A-Z]+-\d+)/events"', rf'eventLogOf({bare}) === "\1"', s)
    lines = s.split("\n")
    for n, line in enumerate(lines):
        if "eventLogOf(" in line:
            for k in range(n, min(n + 6, len(lines))):
                if "pageOf(" in lines[k]:
                    lines[k] = lines[k].replace("pageOf(", "eventPage(", 1)
                    break
                if re.search(r"\{ items: (\w+|\[\]), total: [\w.]+, limit: \d+, offset: 0 \}", lines[k]):
                    lines[k] = re.sub(r"\{ items: (\w+|\[\]), total: [\w.]+, limit: \d+, offset: 0 \}", r"eventPage(\1)", lines[k])
                    break
    return "\n".join(lines)


def searches(s):
    s = s.replace("/api/v2/search-results?q=astrolabe\"", "/api/v2/search?q=astrolabe&limit=20\"")
    s = s.replace("/api/v2/search-results?q=the\"", "/api/v2/search?q=the&limit=20\"")
    return s.replace("/api/v2/search-results", "/api/v2/search")


save(
    "fake-event-log.ts",
    '''export function eventLogOf(address: RequestInfo | URL): string | null {
  const { pathname, searchParams } = new URL(String(address));
  return pathname === "/api/v2/events" ? searchParams.get("issue") : null;
}

export function eventPage<Event>(items: readonly Event[]) {
  return { items, total: null, limit: 200, offset: 0, next: null };
}
''',
)

f = "fake-search-response.ts"
s = load(f)
s = sub(f, s, 'import type { SearchResultsV2 } from "@legion/contracts/dispatch-api-v2";\n', 'import type { SearchPage } from "../dispatch-http";\n')
i = s.index("export function fakeSearchPage(")
s = s[:i] + '''export function fakeSearchPage(
  hits: readonly SearchResult[],
  { next = null, ...overrides }: SearchResponseOverrides & { readonly next?: string | null } = {}
): SearchPage {
  const { results, filters: _, limit: __, ...answer } = fakeSearchResponse(hits, overrides);
  return { ...answer, items: results as SearchPage["items"], next, filters: { project: [] } };
}
'''
save(f, s)

f = "dispatch-execute.test.ts"
s = searches(logs(load(f), "url"))
s = sub(f, s, 'if (request.pathname.endsWith("/events")) return response([]);', 'if (request.pathname === "/api/v2/events") return response(eventPage([]));')
s = sub(f, s, '["/api/v2/issues/DSP-42", "/api/v2/issues/DSP-42/events"]', '["/api/v2/issues/DSP-42", "/api/v2/events"]')
s = sub(f, s, '"http://dispatch.test/api/v2/issues/DSP-42/events"', '"http://dispatch.test/api/v2/events"')
s = sub(f, s, "response({ results: [], took_ms: 3 });", "response({ items: [], next: null, took_ms: 3 });")
s = sub(
    f,
    s,
    '''    const answers = [
      fakeSearchPage([hit("c-21"), hit("c-22")], {
        total: 250,
        reachable: 120,
        limit: 2,
        offset: 20,
        took_ms: 9,
      }),
      fakeSearchPage([], { total: 250, reachable: 120, limit: 2, offset: 120, took_ms: 4 }),
    ];
''',
    '''    const page = (first: number, count: number, next: string | null, took_ms: number) =>
      fakeSearchPage(
        Array.from({ length: count }, (_, at) => hit(`c-${first + at}`)),
        { total: 250, reachable: 120, limit: count, offset: first - 1, took_ms, next }
      );
    const answers = [
      page(1, 22, "/api/v2/search?q=astrolabe&limit=22&page_token=t22", 9),
      page(1, 50, "/api/v2/search?q=astrolabe&limit=50&page_token=t50", 4),
      page(51, 50, "/api/v2/search?q=astrolabe&limit=50&page_token=t100", 4),
      page(101, 20, null, 4),
    ];
''',
)
s = sub(f, s, '    const page = await search({ query: "astrolabe", limit: 2, offset: 20 });\n    expect(page.text)', '    const second = await search({ query: "astrolabe", limit: 2, offset: 20 });\n    expect(second.text)')
s = sub(
    f,
    s,
    '''      "/api/v2/search?q=astrolabe&limit=2&offset=20",
      "/api/v2/search?q=astrolabe&limit=2&offset=120",
''',
    '''      "/api/v2/search?q=astrolabe&limit=22",
      "/api/v2/search?q=astrolabe&limit=50",
      "/api/v2/search?q=astrolabe&limit=50&page_token=t50",
      "/api/v2/search?q=astrolabe&limit=22&page_token=t100",
''',
)
save(f, imported(f, s, ["eventLogOf", "eventPage"]))

f = "approval-readers.test.ts"
s = sub(f, load(f), "GET /api/v2/issues/READER-1/events?after=0&limit=50", "GET /api/v2/events?issue=READER-1&after_seq=0&limit=50")
save(f, s)

f = "dispatch-cli.test.ts"
s = searches(logs(load(f), "request.url")).replace('searchParams.get("after")', 'searchParams.get("after_seq")')
save(f, imported(f, s, ["eventLogOf"] + (["eventPage"] if "eventPage(" in s else [])))

f = "dispatch-command-surface.test.ts"
s = searches(load(f))
s = sub(f, s, '    if (segments[1] === "v2" && rest === "events") return page();\n', "", 2)
s = sub(f, s, '    case "GET /api/v2/search":\n', '    case "GET /api/v2/events":\n      return response(eventPage([]));\n    case "GET /api/v2/search":\n')
save(f, imported(f, s, ["eventPage"]))

f = "dispatch-due-date.test.ts"
s = sub(f, load(f), '      if (part === "/events") return Response.json({ items: [], total: 0, limit: 10, offset: 0 });\n', "")
s = sub(f, s, "      const [, version, key, part] =", '      if (pathname === "/api/v2/events") return Response.json(eventPage([]));\n      const [, version, key, part] =')
save(f, imported(f, s, ["eventPage"]))

f = "dispatch-resolved-priority.test.ts"
s = sub(f, load(f), '      if (version === "v2" && part === "/events") {\n        return Response.json({ items: [], total: 0, limit: 10, offset: 0 });\n      }\n', "")
s = sub(f, s, "    const issue = pathname.match(", '    if (pathname === "/api/v2/events") return Response.json(eventPage([]));\n    const issue = pathname.match(')
save(f, imported(f, s, ["eventPage"]))

f = "dispatch-served-origins.test.ts"
s = logs(load(f), "url")
s = sub(f, s, "`${configured}/api/v2/issues/CORE-42/events`", "`${configured}/api/v2/events`")
save(f, imported(f, s, ["eventLogOf", "eventPage"]))

f = "dispatch-stdin-path-text.test.ts"
save(f, searches(load(f)))

f = "dispatch-token-files.test.ts"
s = sub(f, load(f), '  "/api/v2/issues/DSP-1/events": { items: [], total: 0, limit: 10, offset: 0 },\n', '  "/api/v2/events": eventPage([]),\n')
save(f, imported(f, s, ["eventPage"]))

f = "priorities-command.test.ts"
s = logs(load(f), "request.url")
save(f, imported(f, s, ["eventLogOf", "eventPage"]))

f = "dispatch-images.test.ts"
s = load(f).replace('pathname === "/api/v2/issues/DSP-41/events"', 'pathname === "/api/v2/events"')
s = s.replace("json({ items: events, total: events.length, limit: 200, offset: 0 })", "json(eventPage(events))")
save(f, imported(f, s, ["eventPage"]))

f = "dispatch-http.test.ts"
s = load(f)
s = sub(f, s, '"/api/v2/artifacts/artifact-1/events?after=0&limit=200"', '"/api/v2/events?artifact=artifact-1&after_seq=0&limit=200"')
s = sub(f, s, '"/api/v2/issues/DSP-1/events?after=4&limit=10"', '"/api/v2/events?issue=DSP-1&after_seq=4&limit=10"')
s = sub(f, s, '"/api/v2/issues/DSP-1/events?after=0&limit=10"', '"/api/v2/events?issue=DSP-1&after_seq=0&limit=10"')
s = sub(f, s, '"/api/v2/issues/DSP-42/events?after=0&limit=10"', '"/api/v2/events?issue=DSP-42&after_seq=0&limit=10"')
i = s.index('  const secondPage = { total: 1, reachable: 1, limit: 5, offset: 10, took_ms: 12 };')
j = s.index('  test("lists this session\'s open asks with an optional server baseline"')
s = s[:i] + '''  const addresses = (requests: readonly { readonly url: RequestInfo | URL }[]) =>
    requests.map(({ url }) => {
      const { pathname, search } = new URL(String(url));
      return pathname + search;
    });
  const hits = (first: number, count: number) =>
    Array.from({ length: count }, (_, at) => ({ ...foundDocument, id: `artifact-${first + at}` }));
  const counted = { total: 250, reachable: 120, limit: 20, offset: 0, took_ms: 12 };
  const next = (token: string) => `/api/v2/search?q=astrolabe&limit=50&page_token=${token}`;
  const searching = (...answers: readonly Response[]) => {
    const { fetchImpl, requests } = fakeFetch([...answers]);
    const client = new DispatchClient(
      "http://dispatch.test",
      bearerCredential("secret"),
      fetchImpl
    );
    return { client, requests };
  };

  test("a later page that ends within one answer is one search, and the answer keeps its place", async () => {
    const page = {
      ...fakeSearchPage(hits(1, 15), { ...counted, next: next("t15") }),
      total_capped: true,
      degraded: "meaning_timeout",
      rerank_fallback: "failed" as const,
      query: { operators: ["or"], broadened: true, words_left_out: 2 },
      search_id: "search-1",
    };
    const { client, requests } = searching(jsonResponse(page));

    const found = await client.search("astrolabe sextant", {
      project: "LEGION",
      limit: 5,
      offset: 10,
      kind: ["document", "ask"],
    });

    const { items, next: _, ...answer } = page;
    expect<unknown>(found).toEqual({
      ...answer,
      offset: 10,
      limit: 5,
      results: items.slice(10),
    });
    expect(addresses(requests)).toEqual([
      "/api/v2/search?q=astrolabe+sextant&project=LEGION&kind=document&kind=ask&limit=15",
    ]);
    expect(requests[0]?.init).toMatchObject({
      method: "GET",
      headers: { Authorization: "Bearer secret", Accept: "application/json" },
    });
  });

  test("a later page beyond one answer follows the server's pages to its place", async () => {
    const { client, requests } = searching(
      jsonResponse(fakeSearchPage(hits(1, 50), { ...counted, next: next("t50") })),
      jsonResponse(fakeSearchPage(hits(51, 15), { ...counted, offset: 50, next: next("t65") }))
    );

    const found = await client.search("astrolabe", { limit: 5, offset: 60 });

    expect(found).toMatchObject({ total: 250, reachable: 120, offset: 60, limit: 5 });
    expect(found.results.map(({ id }) => id)).toEqual(hits(61, 5).map(({ id }) => id));
    expect(addresses(requests)).toEqual([
      "/api/v2/search?q=astrolabe&limit=50",
      "/api/v2/search?q=astrolabe&limit=15&page_token=t50",
    ]);
  });

  test("a page above the last hit is empty and keeps the count", async () => {
    const { client, requests } = searching(
      jsonResponse(fakeSearchPage(hits(1, 3), { ...counted, total: 3, reachable: 3 }))
    );

    expect(await client.search("astrolabe", { offset: 40 })).toMatchObject({
      total: 3,
      reachable: 3,
      offset: 40,
      limit: 20,
      results: [],
    });
    expect(addresses(requests)).toEqual(["/api/v2/search?q=astrolabe&limit=50"]);
  });

  test("a blank project is no project", async () => {
    for (const project of ["", "   "]) {
      const { client, requests } = searching(jsonResponse(fakeSearchPage([])));
      await client.search("astrolabe", { project });
      expect(addresses(requests)).toEqual(["/api/v2/search?q=astrolabe&limit=20"]);
    }
  });

  test("a search of the past asks the same address with its time on each page", async () => {
    const at = (body: unknown) => {
      const answered = jsonResponse(body);
      answered.headers.set(DISPATCH_AS_OF_HEADER, "2026-11-10T12:00:00.000000Z");
      return answered;
    };
    const { client, requests } = searching(
      at(fakeSearchPage(hits(1, 50), { ...counted, next: `${next("t50")}&as_of=2026-11-10T12%3A00%3A00Z` })),
      at(fakeSearchPage(hits(51, 10), { ...counted, offset: 50 }))
    );

    const found = await client.search(
      "astrolabe",
      { project: "LEGION", limit: 10, offset: 50 },
      { asOf: "2026-11-10T12:00:00Z" }
    );

    expect(found.results.map(({ id }) => id)).toEqual(hits(51, 10).map(({ id }) => id));
    expect(addresses(requests)).toEqual([
      "/api/v2/search?q=astrolabe&project=LEGION&limit=50&as_of=2026-11-10T12%3A00%3A00Z",
      "/api/v2/search?q=astrolabe&project=LEGION&limit=10&page_token=t50&as_of=2026-11-10T12%3A00%3A00Z",
    ]);
  });

  test("the event log of an issue or a document is one address, now and at a past time", async () => {
    const events = [{ id: 7, seq: 5, type: "issue.updated", payload: {} }];
    const reads = [
      [
        "issue=DSP-1",
        (client: DispatchClient, read?: AsOfRead) => client.getIssueEvents("DSP-1", 4, 10, read),
      ],
      [
        "artifact=artifact-1",
        (client: DispatchClient, read?: AsOfRead) =>
          client.getArtifactEvents("artifact-1", 4, 10, read),
      ],
    ] as const;
    for (const [filter, read] of reads) {
      const past = jsonResponse(eventPage(events));
      past.headers.set(DISPATCH_AS_OF_HEADER, "2026-11-10T12:00:00.000000Z");
      const { client, requests } = searching(jsonResponse(eventPage(events)), past);

      expect<unknown>(await read(client)).toEqual(events);
      expect<unknown>(await read(client, { asOf: "2026-11-10T12:00:00Z" })).toEqual(events);
      expect(addresses(requests)).toEqual([
        `/api/v2/events?${filter}&after_seq=4&limit=10`,
        `/api/v2/events?${filter}&after_seq=4&limit=10&as_of=2026-11-10T12%3A00%3A00Z`,
      ]);
    }
  });

''' + s[j:]
save(f, imported(f, s, ["eventPage"]))

f = "ask-census.test.ts"
s = re.sub(r"/api/v2/issues/LEGION-470/events\?after=", "/api/v2/events?issue=LEGION-470&after_seq=", load(f))
s = sub(f, s, "Response.json({ items: [], total: 0, limit: 200, offset: 0 })", "Response.json({ items: [], total: null, next: null })")
save(f, s)

f = "ask-census-json.test.ts"
s = sub(f, load(f), 'if (url.pathname === "/api/v2/issues/TEST-1/events") {', 'if (url.pathname === "/api/v2/events" && url.searchParams.get("issue") === "TEST-1") {')
s = sub(f, s, 'url.searchParams.get("after") ===', 'url.searchParams.get("after_seq") ===')
s = sub(f, s, "Response.json({ items, total: items.length, limit: 200, offset: 0 })", "Response.json({ items, total: null, next: null })")
save(f, s)

f = "command-surface.json"
s = load(f).replace("/api/v2/issues/DSP-1/events?limit=200", "/api/v2/events?issue=DSP-1&limit=200")
s = s.replace("/api/v2/issues/DSP-1/events?after=0&limit=10", "/api/v2/events?issue=DSP-1&after_seq=0&limit=10")
save(f, searches(s))


f = "dispatch-cli.test.ts"
s = open(N + f).read()
s = re.sub(r'"\?after=(\d+)&limit=(\d+)"', r'"?issue=DSP-4&after_seq=\1&limit=\2"', s)
s = sub(f, s, '"?q=broker+token"', '"?q=broker+token&limit=20"')
s = sub(f, s, "        total: eventLog.served - after,\n        limit,\n        offset: 0,\n", "        total: null,\n        limit,\n        offset: 0,\n        next: null,\n")
save(f, s)

f = "as-of-stand-in.ts"
s = load(f)
s = sub(f, s, 'import { fakeSearchPage } from "./fake-search-response";\n', 'import { eventPage } from "./fake-event-log";\nimport { fakeSearchPage } from "./fake-search-response";\n')
s = sub(f, s, '  "/api/v2/issues/{key}/events",\n  "/api/v2/artifacts/{id}/events",\n  "/api/v1/events/log",\n', '  "/api/v2/events",\n')
s = sub(f, s, "/api/v2/search-results", "/api/v2/search", 2)
i = s.index('    case "GET /api/v2/issues/{key}/events": {')
j = s.index('    case "GET /api/v1/issues/{key}/comments":', i)
s = s[:i] + '''    case "GET /api/v2/events": {
      const after = Number(query.get("after_seq") ?? 0);
      return query.get("issue") === ISSUE
        ? { body: eventPage(EVENTS.filter((event) => event.seq > after)) }
        : undefined;
    }
''' + s[j:]
save(f, s)

f = "dispatch-as-of-calls.test.ts"
s = load(f)
s = sub(f, s, 'import { fakeSearchPage } from "./fake-search-response";\n', 'import { eventPage } from "./fake-event-log";\nimport { fakeSearchPage } from "./fake-search-response";\n')
s = sub(f, s, 'routes: ["GET /api/v2/issues/{key}/events"]', 'routes: ["GET /api/v2/events"]')
s = sub(f, s, '  { routes: ["GET /api/v2/artifacts/{id}/events"], kind: "answers" },\n  { routes: ["GET /api/v1/events/log"], kind: "answers" },\n', "")
s = sub(f, s, "GET /api/v2/search-results", "GET /api/v2/search", 2)
i = s.index('    case "GET /api/v2/issues/{key}/events": {')
j = s.index('    case "GET /api/v1/issues/{key}/comments":', i)
s = s[:i] + '''    case "GET /api/v2/events": {
      const after = Number(query.get("after_seq") ?? 0);
      const limit = Number(query.get("limit") ?? 200);
      const above = EVENTS.filter((event) => event.seq > after);
      return answer(query.get("issue") === ISSUE ? eventPage(above.slice(0, limit)) : undefined);
    }
''' + s[j:]
save(f, s)

f = "as-of-refusals.test.ts"
s = load(f)
s = sub(f, s, "\\/api\\/v2\\/search-results\\S*", "\\/api\\/v2\\/search\\S*")
s = sub(f, s, "number_project, offset, project,", "number_project, page_token, project,")
save(f, s)

f = "recordings.ts"
s = load(f)
i = s.index("const EVENT_LOG = ")
j = s.index("\n", i)
s = s[:i] + 'const EVENT_LOG = "/api/v2/events";' + s[j:]
s = sub(f, s, "{ items, total: items.length, limit, offset: 0 }", "{ items, total: null, limit, offset: 0, next: null }")
s = sub(f, s, '''    const eventLog = EVENT_LOG.exec(url.pathname)?.[1];
    if (eventLog !== undefined && !recorded.has(key)) {
      return asEventPageV2(lookup(method, `/api/v1${eventLog}${url.search}`), url);
    }
''', '''    if (url.pathname === EVENT_LOG && !recorded.has(key)) {
      const { issue, after_seq: after = "0", ...query } = Object.fromEntries(url.searchParams);
      const members = new URLSearchParams({ after, ...query });
      return asEventPageV2(lookup(method, `/api/v1/issues/${issue}/events?${members}`), url);
    }
''')
save(f, s)

f = "dispatch-http.ts"
s = load(f)
s = sub(f, s, "  type SearchResultsV2,\n", "")
s = sub(f, s, 'export type SearchRead = Omit<SearchResponse, "filters">;\n', '''export type SearchPage =
  paths["/api/v2/search"]["get"]["responses"][200]["content"]["application/json"];

const SEARCH_PAGE_DEFAULT = 20;
const SEARCH_PAGE_MAX = 50;

export type SearchRead = Omit<SearchResponse, "filters">;
''')
i = s.index('    const { project = "", ...filters } = options;')
j = s.index("  async related(project: string")
s = s[:i] + '''    const { offset = 0, limit = SEARCH_PAGE_DEFAULT, project = "", ...filters } = options;
    const request = { q: query, ...(project.trim() === "" ? {} : { project }), ...filters };
    const end = offset + limit;
    const hits: SearchRead["results"] = [];
    let after: { readonly page_token?: string } = {};
    for (;;) {
      const { items, next, ...answer } = await this.#read<SearchPage>(
        ["api", "v2", "search"],
        { ...request, limit: Math.min(SEARCH_PAGE_MAX, end - hits.length), ...after },
        read
      );
      hits.push(...(items ?? []));
      const token = new URL(next ?? "", this.#baseUrl).searchParams.get("page_token");
      if (hits.length >= end || token === null) {
        return { ...answer, offset, limit, results: hits.slice(offset) };
      }
      after = { page_token: token };
    }
  }

''' + s[j:]
s = sub(f, s, '''    return this.#eventPage(
      ["issues", await this.#resolveIssue(issue, read)],
      { after, limit },
      read
    );
''', '''    return this.#eventPage(
      { issue: await this.#resolveIssue(issue, read), after_seq: after, limit },
      read
    );
''')
s = sub(f, s, '''    owner: readonly ["issues" | "artifacts", string],
    query: { readonly after: number; readonly limit: number },
''', '''    query: ({ readonly issue: string } | { readonly artifact: string }) & {
      readonly after_seq: number;
      readonly limit: number;
    },
''')
s = sub(f, s, '      ["api", "v2", ...owner, "events"],\n', '      ["api", "v2", "events"],\n')
s = sub(f, s, '    return this.#eventPage(["artifacts", id], { after, limit }, read);\n', "    return this.#eventPage({ artifact: id, after_seq: after, limit }, read);\n")
save(f, s)

print("\n".join(warn) or "no warning")
