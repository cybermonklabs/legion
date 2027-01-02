"""The rest of the second change: replay, skill line, contracts, live test, fragments. Writes n2/ and n2.map."""
import os

D = "/tmp/cmdr2.q7Ot/"
N = D + "n2/"
C1 = dict(line.split(" ") for line in open(D + "c1.map").read().splitlines())
warn = []
new = {}


def load(path, name=None):
    if path in C1:
        return open(C1[path]).read()
    return open(D + "o/" + (name or os.path.basename(path))).read()


def sub(path, text, old, to, count=1):
    if text.count(old) != count:
        warn.append(f"{path}: {text.count(old)} not {count}: {old[:90]!r}")
    return text.replace(old, to)


def save(path, text):
    local = N + "x." + path.replace("/", "__")
    open(local, "w").write(text)
    new[path] = local


S = "packages/pi-legion/scripts/skill-scenarios/"

p = S + "dispatch-v2-reads.ts"
s = load(p)
s = sub(p, s, '  "/search-coverage": { v1: "/search/coverage" },\n', '''  "/search": {
    v1: "/search/results",
    under: "results",
    query: { from: "updated_since" },
  },
  "/search-coverage": { v1: "/search/coverage" },
''')
s = sub(p, s, "const WHOLE_LOG_KEYS = ", '''const OWNED_LOGS = {
  issue: { template: "/issues/{key}/events", param: "key" },
  artifact: { template: "/artifacts/{id}/events", param: "id" },
} as const;

/** An issue's or a document's log asked at `/events`, as the recorded read of that log takes it. */
export function ownedLog(url: URL) {
  const query = new URLSearchParams(url.searchParams);
  const owner = query.has("issue") ? "issue" : "artifact";
  const id = query.get(owner);
  if (id === null) return undefined;
  const { template, param } = OWNED_LOGS[owner];
  const byId = query.has("after") || query.has("before");
  query.delete(owner);
  const sort = query.get("sort");
  if (sort !== null) query.set("sort", sort.replace("id", "seq"));
  return { template, params: { [param]: id }, query: renamed(query, { after_seq: "after" }), byId };
}

const WHOLE_LOG_KEYS = ''')
s = sub(p, s, "function eventList(read: Read, template: string): Json {\n", '''function eventList(
  read: Read,
  template: string,
  aboveTheLast: "refused" | "empty" = "refused"
): Json {
''')
s = sub(p, s, "  if (after !== undefined && after > last)\n", '  if (aboveTheLast === "refused" && after !== undefined && after > last)\n')
s = sub(p, s, '''function eventLog(read: Read, template: string): Json {
  return { ...movedRead(read, template), total: null };
}
''', '''function eventLog(read: Read, template: string): Json {
  const log = ownedLog(read.url);
  if (log === undefined) return { ...movedRead(read, template), total: null };
  if (log.byId) throw new Ended(undefined);
  const asked = new URL(read.url);
  asked.search = String(log.query);
  if (!log.query.has("limit")) asked.searchParams.set("limit", String(V1_PAGE[log.template]));
  const own = new Read(asked, log.params, read.declared, read.v1);
  const page = eventList(own, log.template, "empty");
  const last = rows(page.items).at(-1);
  if (page.next === null || last === undefined || log.query.has("sort"))
    return { ...page, total: null };
  const following = new URL(read.url);
  following.searchParams.set("after_seq", String(last.seq));
  return { ...page, total: null, next: `${following.pathname}${following.search}` };
}
''')
s = sub(p, s, "function personHistory(read: Read, template: string): Json {\n", '''function searchHits(read: Read, template: string): Json {
  return without(searchResults(read, template), ["limit"]);
}

function personHistory(read: Read, template: string): Json {
''')
s = sub(p, s, '  "/search-results": searchResults,\n', '  "/search": searchHits,\n  "/search-results": searchResults,\n')
save(p, s)

p = S + "captured-v2.ts"
s = load(p)
s = sub(p, s, "  NO_V1_FORM,\n  renamed,\n", "  NO_V1_FORM,\n  ownedLog,\n  renamed,\n")
s = sub(p, s, '    case "/issues/{key}/events":\n', '''    case "/events": {
      const log = ownedLog(url);
      if (log === undefined) return { routes: [v1At(v1, params, query)] };
      if (log.byId) return { routes: [] };
      for (const name of ["sort", "limit", "offset"]) log.query.delete(name);
      const whole = v1At(log.template, log.params);
      return { routes: [...new Set([whole, v1At(log.template, log.params, log.query)])] };
    }
    case "/issues/{key}/events":
''')
save(p, s)

p = S + "dispatch-v2.test.ts"
s = load(p)
s = sub(p, s, '''    "/api/v1/issues/DEMO-1/events",
    page([event(1), event(2), event(3)], 200),
  ],
''', '''    "/api/v1/issues/DEMO-1/events",
    page([event(1), event(2), event(3)], 200),
  ],
  ...(
    [
      ["", [event(1), event(2), event(3)], 200, null],
      ["&after_seq=1&limit=1", [event(2)], 1, "&after_seq=2&limit=1"],
      ["&after_seq=9&limit=10", [], 10, null],
    ] as const
  ).map(
    ([query, items, limit, next]) =>
      [
        `/api/v2/events?issue=DEMO-1${query}`,
        "/api/v1/issues/DEMO-1/events",
        {
          items,
          total: null,
          limit,
          offset: 0,
          next: next === null ? null : `/api/v2/events?issue=DEMO-1${next}`,
        },
      ] as const
  ),
  [
    "/api/v2/search?q=stale",
    "/api/v1/search/results?q=stale",
    { items: [], total: 0, reachable: 0, offset: 0, next: null, filters: { project: ["DEMO"] } },
  ],
''')
s = sub(p, s, '''    `${issueAt}/events`,
    `${issueAt}/events?after=1&sort=-seq`,
''', '''    "/api/v2/events?issue=DEMO-1",
    "/api/v2/events?issue=DEMO-1&after_seq=1&limit=10",
    "/api/v2/events?issue=DEMO-1&sort=-id",
    `${issueAt}/events`,
    `${issueAt}/events?after=1&sort=-seq`,
''')
save(p, s)

s = sub(p, s, '''  capturedAnswer("/api/v1/issues/DEMO-1/handoffs", [handoff(2), handoff(1)]),
  ...[1, 2]''', '''  capturedAnswer("/api/v1/search/results?q=stale", {
    results: [],
    total: 0,
    reachable: 0,
    limit: 20,
    offset: 0,
    took_ms: 1,
    query: { operators: [], broadened: false },
    filters: { project: "DEMO" },
  }),
  capturedAnswer("/api/v1/issues/DEMO-1/handoffs", [handoff(2), handoff(1)]),
  ...[1, 2]''')
save(p, s)

p = "skills/legion-goal-check/SKILL.md"
s = load(p, "goal-check.md")
s = sub(p, s, '''with `dispatch api --path '/api/v2/issues/<KEY>/events?limit=200'`.
     `items` holds them oldest first, at most 200 at a time; while you hold fewer than `total`, read the next page with `&offset=<events held>`.
''', '''with `dispatch api --path '/api/v2/events?issue=<KEY>&limit=200'`.
     `items` holds them oldest first, at most 200 at a time; while `next` is not null, read the next page at the address in `next`.
''')
save(p, s)

p = "packages/contracts/src/dispatch-tools/dispatch_api.ts"
s = load(p)
s = sub(p, s, "/api/v2/issues/DSP-1/events?limit=200", "/api/v2/events?issue=DSP-1&limit=200")
save(p, s)

p = "packages/contracts/src/dispatch-tools-constants.ts"
s = load(p)
s = sub(p, s, 'paths["/api/v2/search-results"]', 'paths["/api/v2/search"]')
save(p, s)

p = "packages/envoy-client/src/__tests__/log-and-search.live.test.ts"
s = load(p)
s = sub(p, s, '''    expect(new Set(asked)).toEqual(
      new Set([`/api/v2/issues/${issue.key}/events`, `/api/v2/artifacts/${document}/events`])
    );
''', '''    expect(new Set(asked)).toEqual(new Set(["/api/v2/events"]));
''')
s = sub(p, s, '''        [last, 10],
''', '''        [last, 10],
        [last + 1, 10],
''')
s = sub(p, s, 'expect(new Set(asked)).toEqual(new Set(["/api/v2/search-results"]));', 'expect(new Set(asked)).toEqual(new Set(["/api/v2/search"]));')
s = sub(p, s, '''      new Set([
        `/api/v2/issues/${issue.key}/events`,
        `/api/v2/artifacts/${artifact.id}/events`,
        "/api/v2/search-results",
      ])
''', '''      new Set(["/api/v2/events", "/api/v2/search"])
''')
s = sub(p, s, '''    expect(new Set(asked)).toEqual(
      new Set(["/api/v2/events", "/api/v2/search"])
    );
''', '''    expect(new Set(asked)).toEqual(new Set(["/api/v2/events", "/api/v2/search"]));
''')
save(p, s)

STAMP = "20270102-120000"
TAIL = "time: 2027-01-02T12:00:00Z\ncustom:\n  Issue: INFRA-10462\n"
COMMAND = """kind: Changed
body: |-
  `dispatch read`, `dispatch doc-read` and `dispatch search` read events at `GET /api/v2/events` and search at `GET /api/v2/search`.
  They print what they printed before.
  They need a Dispatch server that serves `GET /api/v2/search`, and `GET /api/v2/events` with `issue` and `artifact`.
  `dispatch search --offset` past the first 50 hits makes one search for each 50 hits before the page.
""" + TAIL
for package in ("packages/claude-envoy", "packages/pi-envoy", "plugins/pi-dispatch"):
    save(f"{package}/.changes/unreleased/INFRA-10462-final-addresses-Changed-{STAMP}.yaml", COMMAND)
save(f"packages/envoy-client/.changes/unreleased/INFRA-10462-final-addresses-Changed-{STAMP}.yaml", """kind: Changed
body: |-
  `DispatchClient.getIssueEvents` and `getArtifactEvents` read `GET /api/v2/events`, and `search` reads `GET /api/v2/search`.
  A log read above its last event gives an empty list, as it did at `/api/v1`.
""" + TAIL)
save(f"packages/contracts/.changes/unreleased/INFRA-10462-final-addresses-Changed-{STAMP}.yaml", """kind: Changed
body: |-
  The example of the tool `dispatch_api` reads an issue's events at `GET /api/v2/events`.
""" + TAIL)

T = "packages/envoy-client/src/__tests__/"
known = {path.split("/")[-1]: path for path in [*open(D + "testpaths.txt").read().split(), *C1]}
known["fake-event-log.ts"] = T + "fake-event-log.ts"
for name in sorted(os.listdir(N)):
    if name.startswith("x."):
        continue
    if name not in known:
        warn.append(f"no path for {name}")
        continue
    new.setdefault(known[name], N + name)
open(D + "n2.map", "w").write("".join(f"{a} {b}\n" for a, b in sorted(new.items())))
print("\n".join(warn) or "no warning", len(new))
