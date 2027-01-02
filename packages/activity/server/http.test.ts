import { expect, test } from "bun:test";
import { z } from "zod";
import { issueKeySchema, selectionFrom, selectionParams } from "../shared/contract";
import { createHandler, defineRoute, warmingHandler } from "./http";
import { createReader } from "./sources/store";

const caller = new Headers({ "Tailscale-User-Login": "operator@example.com" });
const path = "http://localhost/api/probe";

test("round-trips both roots and the rolling selector without narrowing or widening either", () => {
  const selected = selectionFrom(new URLSearchParams("root=DEMO-1&related=OTHER-7&hours=168"));
  expect(selected).toEqual({
    scope: { kind: "roots", roots: ["DEMO-1", "OTHER-7"] },
    window: { hours: 168 },
  });
  const params = selectionParams(selected);
  expect([...params]).toEqual([
    ["hours", "168"],
    ["root", "DEMO-1"],
    ["related", "OTHER-7"],
  ]);
  expect(selectionFrom(params)).toEqual(selected);
  expect(() => selectionFrom(new URLSearchParams("root=DEMO-1&scope=all"))).toThrow();
  expect(() => selectionFrom(new URLSearchParams("project=DEMO&project=OTHER"))).toThrow();
  expect(() =>
    selectionFrom(new URLSearchParams("from=2025-04-31T00:00:00Z&to=2025-05-02T00:00:00Z"))
  ).toThrow();
});

test("allows Timeline experiment selectors and only the fields declared by the route", async () => {
  const handle = createHandler([
    defineRoute({
      experiments: true,
      path: "/api/probe",
      parameters: [{ name: "cursor", description: "The next page." }],
      schema: z.object({ experiments: z.array(z.string()), cursor: z.string().nullable() }),
      handle: ({ url, selection }) => ({
        experiments: selection.scope.kind === "experiments" ? selection.scope.ids : [],
        cursor: url.searchParams.get("cursor"),
      }),
    }),
    defineRoute({
      path: "/api/other",
      parameters: [{ name: "experimentId", description: "The selected experiment." }],
      schema: z.null(),
      handle: () => null,
    }),
  ]);
  const allowed = await handle(
    new Request(`${path}?experiment=trial-a&experiment=trial-b&cursor=next`, { headers: caller })
  );
  expect(allowed.status).toBe(200);
  expect(await allowed.json()).toEqual({ experiments: ["trial-a", "trial-b"], cursor: "next" });
  const invalid = await handle(new Request(`${path}?experimentId=trial-a`, { headers: caller }));
  expect(invalid.status).toBe(400);
  expect(await invalid.json()).toMatchObject({
    error: { code: "invalid_selection", field: "experimentId" },
  });
});

test.each([
  ["rot=DEMO-1", "rot"],
  ["%3Cscript%3E=test", "<script>"],
  ["=test", ""],
  ["cursor=next", "cursor"],
  ["generation=current", "generation"],
  ["issue=DEMO-1", "issue"],
  ["experiment=trial-a", "experiment"],
  ["experiment=trial-a&hours=168", "experiment"],
  ["scope=experiments", "scope"],
])("rejects an invalid query field before invoking the route: %s", async (query, field) => {
  let calls = 0;
  const handle = createHandler([
    defineRoute({ path: "/api/probe", schema: z.number(), handle: () => ++calls }),
  ]);
  const response = await handle(new Request(`${path}?${query}`, { headers: caller }));
  expect(response.status).toBe(400);
  expect(await response.json()).toMatchObject({ error: { code: "invalid_selection", field } });
  expect(calls).toBe(0);
});

test("denies an unauthenticated request before invoking the route", async () => {
  let calls = 0;
  const handle = createHandler([
    defineRoute({
      path: "/api/probe",
      schema: z.object({ calls: z.number() }),
      handle: () => ({ calls: ++calls }),
    }),
  ]);
  expect((await handle(new Request(`${path}?rot=DEMO-1`))).status).toBe(401);
  expect(calls).toBe(0);
  expect(await (await handle(new Request(path, { headers: caller }))).json()).toEqual({ calls: 1 });
});

test("reports the packaged revision and opaque edge login only to authenticated callers", async () => {
  const handle = createHandler([], {
    revision: "frozen-build",
    guide: "# Activity",
    asset: () => new Response("<main>Activity</main>"),
  });
  const url = "http://localhost/api/preview";
  const unauthenticated = await handle(new Request(url));
  expect(unauthenticated.status).toBe(401);
  expect(unauthenticated.headers.get("Activity-Revision")).toBeNull();
  const spoof = new Headers({ "Tailscale-User-Login": "untrusted, operator" });
  const rejected = await handle(new Request(url, { headers: spoof }));
  expect(rejected.status).toBe(401);
  expect(rejected.headers.get("Activity-Revision")).toBeNull();
  const headers = new Headers({ "Tailscale-User-Login": "operator" });
  const reply = await handle(new Request(url, { headers }));
  expect(reply.headers.get("Cache-Control")).toBe("no-store");
  expect(reply.headers.get("Activity-Revision")).toBe("frozen-build");
  expect(await reply.json()).toEqual({ revision: "frozen-build", caller: "operator" });
  for (const [pathname, status] of [
    ["/api", 200],
    ["/api/openapi.json", 200],
    ["/timeline", 200],
    ["/api/missing", 404],
  ] as const) {
    const response = await handle(new Request(new URL(pathname, url), { headers }));
    expect(response.status).toBe(status);
    expect(response.headers.get("Activity-Revision")).toBe("frozen-build");
  }
  for (const healthHeaders of [undefined, headers]) {
    const health = await handle(new Request(new URL("/healthz", url), { headers: healthHeaders }));
    expect(health.status).toBe(200);
    expect(health.headers.get("Activity-Revision")).toBeNull();
  }
});

test("refuses malformed route data and documents the success shape", async () => {
  const handle = createHandler([
    defineRoute({
      path: "/api/probe",
      schema: z.object({ key: issueKeySchema }),
      handle: () => ({ key: "not-a-key" }),
    }),
  ]);
  const invalid = await handle(new Request(path, { headers: caller }));
  expect(invalid.status).toBe(500);
  expect(await invalid.json()).toMatchObject({ error: { code: "invalid_response" } });
  const document = await (
    await handle(new Request("http://localhost/api/openapi.json", { headers: caller }))
  ).json();
  expect(document).toMatchObject({
    paths: {
      "/api/probe": {
        get: {
          responses: {
            "200": {
              content: { "application/json": { schema: { type: "object", required: ["key"] } } },
            },
          },
        },
      },
    },
  });
});

test("documents a route's request schema without consuming its body", async () => {
  const requestSchema = z.strictObject({ changeAt: z.iso.datetime() });
  const handle = createHandler([
    defineRoute({
      path: "/api/probe",
      method: "POST",
      requestSchema,
      schema: requestSchema,
      handle: async ({ request }) => requestSchema.parse(await request.json()),
    }),
  ]);
  const payload = { changeAt: "2026-01-01T00:00:00.000Z" };
  const response = await handle(
    new Request(path, {
      method: "POST",
      headers: {
        "Tailscale-User-Login": "operator@example.com",
        "Content-Type": "application/json",
      },
      body: JSON.stringify(payload),
    })
  );
  expect(response.status).toBe(200);
  expect(await response.json()).toEqual(payload);
  const document = await (
    await handle(new Request("http://localhost/api/openapi.json", { headers: caller }))
  ).json();
  expect(document.paths["/api/probe"].post.requestBody).toMatchObject({
    required: true,
    content: { "application/json": { schema: { type: "object", required: ["changeAt"] } } },
  });
});

test("a single deadline cancels the signal an asynchronous route passes to its source, and answers 503 busy, never 504", async () => {
  let cancelled = false;
  const handle = createHandler(
    [
      defineRoute({
        path: "/api/probe",
        schema: z.null(),
        async handle({ signal }) {
          const { promise, reject } = Promise.withResolvers<never>();
          signal.addEventListener(
            "abort",
            () => {
              cancelled = true;
              reject(signal.reason);
            },
            { once: true }
          );
          await promise;
        },
      }),
    ],
    { deadlineMs: 20 }
  );
  const response = await handle(new Request(path, { headers: caller }));
  expect([response.status, response.headers.get("Retry-After"), await response.json()]).toEqual([
    503,
    "2",
    {
      error: {
        code: "busy",
        message: "Activity took too long to answer this read. Try again in a few seconds.",
      },
    },
  ]);
  expect(cancelled).toBe(true);
});

test("the HTTP deadline caps a real store request and aborts it while it waits for a response", async () => {
  let cap = 0;
  const disconnected = Promise.withResolvers<void>();
  const store = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch(request) {
      request.signal.addEventListener("abort", () => disconnected.resolve(), { once: true });
      cap = Number(new URL(request.url).searchParams.get("max_execution_time"));
      return disconnected.promise.then(() => new Response('{"ok":true}\n'));
    },
  });
  const read = createReader({ TRANSCRIPT_STORE_URL: store.url.href });
  const service = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch: createHandler(
      [
        defineRoute({
          path: "/api/probe",
          schema: z.null(),
          async handle({ signal }) {
            await Array.fromAsync(read("SELECT true AS ok", {}, (row) => row, signal));
            return null;
          },
        }),
      ],
      { deadlineMs: 1_500 }
    ),
  });
  try {
    const response = await fetch(new URL("/api/probe", service.url), { headers: caller });
    // A read past its deadline answers 503 busy, never 504.
    expect([response.status, response.headers.get("Retry-After")]).toEqual([503, "2"]);
    expect(await response.json()).toMatchObject({ error: { code: "busy" } });
    expect(cap).toBe(1);
    const guard = AbortSignal.timeout(2_000);
    const expired = Promise.withResolvers<boolean>();
    guard.addEventListener("abort", () => expired.resolve(false), { once: true });
    expect(await Promise.race([disconnected.promise.then(() => true), expired.promise])).toBe(true);
  } finally {
    disconnected.resolve();
    await service.stop(true);
    await store.stop(true);
  }
});

test("a disconnected HTTP caller cancels the source before the service deadline", async () => {
  const ready = Promise.withResolvers<void>();
  const cancelled = Promise.withResolvers<void>();
  const fetchHandler = createHandler(
    [
      defineRoute({
        path: "/api/probe",
        schema: z.null(),
        async handle({ request, signal }) {
          ready.resolve();
          const result = Promise.withResolvers<null>();
          signal.addEventListener(
            "abort",
            () => {
              if (request.signal.aborted) cancelled.resolve();
              result.resolve(null);
            },
            { once: true }
          );
          return result.promise;
        },
      }),
    ],
    { deadlineMs: 2_000 }
  );
  const server = Bun.serve({ hostname: "127.0.0.1", port: 0, fetch: fetchHandler });
  const callerAbort = new AbortController();
  const result = fetch(new URL("/api/probe", server.url), {
    headers: caller,
    signal: callerAbort.signal,
  }).catch((cause) => cause);
  try {
    await ready.promise;
    callerAbort.abort();
    expect(await result).toBeInstanceOf(DOMException);
    const guard = AbortSignal.timeout(1_000);
    const observed = Promise.withResolvers<boolean>();
    guard.addEventListener("abort", () => observed.resolve(false), { once: true });
    expect(await Promise.race([cancelled.promise.then(() => true), observed.promise])).toBe(true);
  } finally {
    await server.stop(true);
  }
});

test("while the read model loads, data requests wait with a reason and readiness says warming", async () => {
  const handle = warmingHandler({
    revision: "frozen-build",
    progress: () => 0.426,
    asset: () => new Response("<!doctype html>", { headers: { "Content-Type": "text/html" } }),
  });
  const health = await handle(new Request("http://localhost/healthz"));
  expect(health.headers.get("Activity-Revision")).toBeNull();
  expect([health.status, health.headers.get("Retry-After"), await health.json()]).toEqual([
    503,
    "5",
    { state: "warming", progress: 0.42 },
  ]);
  const data = await handle(new Request(path, { headers: caller }));
  expect(data.headers.get("Activity-Revision")).toBe("frozen-build");
  expect([data.status, data.headers.get("Retry-After"), await data.json()]).toEqual([
    503,
    "5",
    {
      error: {
        code: "warming",
        message: "Activity is loading its data (42%). Try again in a few seconds.",
      },
    },
  ]);
  const rejected = await handle(new Request(path));
  expect(rejected.status).toBe(401);
  expect(rejected.headers.get("Activity-Revision")).toBeNull();
  const preview = await handle(new Request("http://localhost/api/preview", { headers: caller }));
  expect(preview.headers.get("Activity-Revision")).toBe("frozen-build");
  expect(await preview.json()).toEqual({
    revision: "frozen-build",
    caller: "operator@example.com",
  });
  const page = await handle(new Request("http://localhost/timeline", { headers: caller }));
  expect(page.headers.get("Activity-Revision")).toBe("frozen-build");
  expect([page.status, await page.text()]).toEqual([200, "<!doctype html>"]);
  // Once ready, readiness answers without a caller and data requests reach their routes.
  const ready = createHandler([]);
  const answer = await ready(new Request("http://localhost/healthz"));
  expect([answer.status, await answer.json()]).toEqual([200, { state: "ready" }]);
});

const labelRoute = defineRoute({
  path: "/api/things/{key}/labels/{label}",
  usesSelection: false,
  schema: z.strictObject({ key: z.string(), label: z.string() }),
  handle: ({ params }) => ({ key: params.key ?? "", label: params.label ?? "" }),
});
const get = (handle: (request: Request) => Promise<Response>, pathname: string) =>
  handle(new Request(new URL(pathname, "http://localhost"), { headers: caller }));

test("a templated route serves its path and gets each segment percent-decoded as params", async () => {
  const handle = createHandler([labelRoute]);
  for (const label of ["experiment%3Aexp-a", "experiment:exp-a"]) {
    const response = await get(handle, `/api/things/ACME/labels/${label}`);
    expect([response.status, await response.json()]).toEqual([
      200,
      { key: "ACME", label: "experiment:exp-a" },
    ]);
  }
});

test.each([
  ["a segment that does not decode", "/api/things/ACME/labels/experiment%E0%A4%A"],
  ["an empty segment", "/api/things//labels/experiment:exp-a"],
  ["one segment too many", "/api/things/ACME/labels/experiment:exp-a/more"],
])(
  "a template does not match %s, and the same route serves a matching path",
  async (_, pathname) => {
    const handle = createHandler([labelRoute]);
    const missed = await get(handle, pathname);
    expect([missed.status, await missed.json()]).toEqual([
      404,
      { error: { code: "not_found", message: "This request path does not exist." } },
    ]);
    expect((await get(handle, "/api/things/ACME/labels/experiment:exp-a")).status).toBe(200);
  }
);

test("a literal path wins over a template that also matches it, whichever is declared first", async () => {
  const routes = [
    defineRoute({
      path: "/api/things/{key}",
      usesSelection: false,
      schema: z.string(),
      handle: ({ params }) => `template ${params.key}`,
    }),
    defineRoute({
      path: "/api/things/all",
      usesSelection: false,
      schema: z.string(),
      handle: () => "literal",
    }),
  ];
  for (const handle of [createHandler(routes), createHandler(routes.toReversed())]) {
    expect(await (await get(handle, "/api/things/all")).json()).toBe("literal");
    expect(await (await get(handle, "/api/things/ACME")).json()).toBe("template ACME");
  }
});

test("among templates, a literal segment wins at the first segment where two differ, whatever else is declared", async () => {
  const template = (path: string, method: "GET" | "POST" = "GET") =>
    defineRoute({ path, method, usesSelection: false, schema: z.string(), handle: () => path });
  const [late, early] = ["/api/x/{a}/{b}/c", "/api/x/{a}/c/{b}"];
  // Shorter templates, and one of another method, sit between the two that match the path.
  const others = [
    template("/api/x/{a}"),
    template("/api/x/{a}/c"),
    template("/api/x/{a}/{b}/{c}", "POST"),
  ];
  for (const routes of [
    [template(late), ...others, template(early)],
    [template(early), ...others, template(late)],
    [...others, template(late), template(early)],
  ])
    expect(await (await get(createHandler(routes), "/api/x/v/c/c")).json()).toBe(early);
});

test("createHandler refuses two routes with one method and one template, whatever their parameters are named", () => {
  const route = (path: string, method: "GET" | "POST" = "GET") =>
    defineRoute({ path, method, usesSelection: false, schema: z.null(), handle: () => null });
  expect(() => createHandler([route("/api/things/{a}"), route("/api/things/{b}")])).toThrow(
    "Invalid or duplicate activity route: GET /api/things/{b}"
  );
  // Another method or another literal segment is another route.
  expect(() =>
    createHandler([route("/api/things/{a}"), route("/api/things/{b}", "POST")])
  ).not.toThrow();
  expect(() => createHandler([route("/api/things/{a}"), route("/api/other/{a}")])).not.toThrow();
});
