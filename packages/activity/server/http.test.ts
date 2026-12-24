import { expect, test } from "bun:test";
import { z } from "zod";
import { errorSchema, issueKeySchema, selectionFrom, selectionParams } from "../shared/contract";
import { createHandler, defineRoute } from "./http";

const caller = new Headers({ "Tailscale-User-Login": "operator@example.com" });
const path = "http://localhost/api/probe";
const cut = Date.parse("2025-02-14T11:41:00.000Z");

test("round-trips both roots and the exact window without widening the scope", () => {
  const selected = selectionFrom(new URLSearchParams("root=DEMO-1&related=OTHER-7&hours=168"), cut);
  expect(selected).toEqual({
    scope: { kind: "roots", roots: ["DEMO-1", "OTHER-7"] },
    window: { from: "2025-02-07T11:41:00.000Z", to: "2025-02-14T11:41:00.000Z" },
  });
  expect(selectionFrom(selectionParams(selected), cut + 2_400)).toEqual(selected);
  expect(() => selectionFrom(new URLSearchParams("root=DEMO-1&scope=all"), cut)).toThrow();
  expect(() => selectionFrom(new URLSearchParams("project=DEMO&project=OTHER"), cut)).toThrow();
  expect(() =>
    selectionFrom(new URLSearchParams("from=2025-04-31T00:00:00Z&to=2025-05-02T00:00:00Z"), cut)
  ).toThrow();
});

test.each([
  ["experiment=test-trial", "experiment"],
  ["rot=DEMO-1", "rot"],
  ["root=DEMO-1&experiment=test-trial", "experiment"],
  ["root=DEMO-1&project=DEMO&experiment=test-trial", "experiment"],
  ["%3Cscript%3E=test", "<script>"],
  ["=test", ""],
  ["cursor=next", "cursor"],
  ["generation=current", "generation"],
  ["issue=DEMO-1", "issue"],
])("rejects an undeclared query before the handler can read data: %s", async (query, field) => {
  let calls = 0;
  const handle = createHandler([
    defineRoute({
      path: "/api/probe",
      schema: z.null(),
      handle: () => {
        calls++;
        return null;
      },
    }),
    defineRoute({
      path: "/api/other",
      parameters: [
        { name: "cursor", description: "The continuation." },
        { name: "generation", description: "The selected generation." },
        { name: "issue", description: "The detail issue." },
      ],
      schema: z.null(),
      handle: () => null,
    }),
  ]);
  const response = await handle(new Request(`${path}?${query}`, { headers: caller }));
  expect(calls).toBe(0);
  expect(response.status).toBe(400);
  const { error } = errorSchema.parse(await response.json());
  expect(error).toEqual({
    code: "invalid_selection",
    field,
    message: "Remove the unsupported query parameter.",
  });
});

test("the browser selection parser rejects fields outside the shared selection and window", () => {
  for (const query of ["experiment=test-trial", "root=DEMO-1&cursor=next"]) {
    expect(() => selectionFrom(new URLSearchParams(query), cut)).toThrow(
      "Remove the unsupported query parameter."
    );
  }
});

test("passes declared query parameters and the selected scope and window to the route", async () => {
  const handle = createHandler([
    defineRoute({
      path: "/api/probe",
      parameters: [
        { name: "cursor", description: "The continuation." },
        { name: "generation", description: "The selected generation." },
        { name: "issue", description: "The detail issue." },
      ],
      schema: z.object({
        project: z.string().nullable(),
        window: z.object({ from: z.string(), to: z.string() }),
        cursor: z.string().nullable(),
        generation: z.string().nullable(),
        issue: z.string().nullable(),
      }),
      handle: ({ url, selection }) => ({
        project: selection.scope.kind === "project" ? selection.scope.project : null,
        window: selection.window,
        cursor: url.searchParams.get("cursor"),
        generation: url.searchParams.get("generation"),
        issue: url.searchParams.get("issue"),
      }),
    }),
  ]);
  const response = await handle(
    new Request(
      `${path}?project=DEMO&from=2025-02-13T11:41:00Z&to=2025-02-14T11:41:00Z` +
        "&cursor=next&generation=current&issue=DEMO-1",
      { headers: caller }
    )
  );
  expect(response.status).toBe(200);
  expect(await response.json()).toEqual({
    project: "DEMO",
    window: { from: "2025-02-13T11:41:00.000Z", to: "2025-02-14T11:41:00.000Z" },
    cursor: "next",
    generation: "current",
    issue: "DEMO-1",
  });
});

test("preserves the bare and explicit all-project selections", () => {
  for (const query of ["", "scope=all"]) {
    expect(selectionFrom(new URLSearchParams(query), cut)).toEqual({
      scope: { kind: "all" },
      window: { from: "2025-02-13T11:41:00.000Z", to: "2025-02-14T11:41:00.000Z" },
    });
  }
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
  const denied = await handle(new Request(`${path}?experiment=test-trial`));
  expect(denied.status).toBe(401);
  expect(await denied.json()).toMatchObject({ error: { code: "identity_required" } });
  expect(calls).toBe(0);
  expect(await (await handle(new Request(path, { headers: caller }))).json()).toEqual({ calls: 1 });
});

test("reports the packaged revision and opaque edge login only to authenticated callers", async () => {
  const handle = createHandler([], { revision: "frozen-build" });
  const url = "http://localhost/api/preview";
  expect((await handle(new Request(url))).status).toBe(401);
  const spoof = new Headers({ "Tailscale-User-Login": "untrusted, operator" });
  expect((await handle(new Request(url, { headers: spoof }))).status).toBe(401);
  const headers = new Headers({ "Tailscale-User-Login": "operator" });
  const reply = await handle(new Request(url, { headers }));
  expect(reply.headers.get("Cache-Control")).toBe("no-store");
  expect(await reply.json()).toEqual({ revision: "frozen-build", caller: "operator" });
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

test("a single deadline cancels the signal an asynchronous route passes to its source", async () => {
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
  expect(response.status).toBe(504);
  expect(cancelled).toBe(true);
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
