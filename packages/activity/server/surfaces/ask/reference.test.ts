import { expect, test } from "bun:test";
import { z } from "zod";
import { apiRoutes } from "../../../shared/routes";
import { callerHeader, createHandler, defineRoute, warmingHandler } from "../../http";
import { createReader } from "../../sources/store";
import { storeAnswer } from "../../sources/store.fixture";

const headers = { [callerHeader]: "operator@example.com" };
const origin = "http://localhost";

test("publishes an authenticated guide and describes the real POST input", async () => {
  const handle = createHandler(
    [
      defineRoute({
        path: "/api/probe",
        method: "POST",
        requestSchema: z.strictObject({ question: z.string() }),
        schema: z.null(),
        handle: () => null,
      }),
    ],
    { guide: `# Activity API\nSee \`${apiRoutes.openapi}\`.` }
  );
  expect((await handle(new Request(`${origin}${apiRoutes.guide}`))).status).toBe(401);
  const guide = await handle(new Request(`${origin}${apiRoutes.guide}`, { headers }));
  expect(guide.status).toBe(200);
  expect(guide.headers.get("Content-Type")).toContain("text/markdown");
  expect(await guide.text()).toContain(apiRoutes.openapi);

  const document = await handle(new Request(`${origin}${apiRoutes.openapi}`, { headers }));
  expect(document.status).toBe(200);
  expect(await document.json()).toMatchObject({
    paths: {
      "/api/probe": {
        post: {
          requestBody: {
            required: true,
            content: {
              "application/json": {
                schema: {
                  type: "object",
                  properties: { question: { type: "string" } },
                  required: ["question"],
                  additionalProperties: false,
                },
              },
            },
          },
        },
      },
    },
  });
});

// Fails if OpenAPI lists a route's own error statuses on every route, or leaves them out.
test("OpenAPI lists a route's declared failures on that route only", async () => {
  const handle = createHandler([
    defineRoute({
      path: "/api/busy",
      schema: z.string(),
      failures: { 429: "Too many active questions" },
      handle: () => "busy",
    }),
    defineRoute({ path: "/api/plain", schema: z.string(), handle: () => "plain" }),
  ]);
  const document = await (
    await handle(new Request(`${origin}${apiRoutes.openapi}`, { headers }))
  ).json();
  expect(document.paths["/api/busy"].get.responses[429].description).toBe(
    "Too many active questions"
  );
  expect(document.paths["/api/plain"].get.responses[429]).toBeUndefined();
  expect(document.paths["/api/plain"].get.responses[499]).toBeDefined();
});

// Fails if GET /api serves the web page while the service loads its data (review-final B8).
test(`GET ${apiRoutes.guide} serves the agent guide while the service warms`, async () => {
  const handle = warmingHandler({
    guide: "# Activity for agents",
    progress: () => 0.5,
    asset: () => new Response("<!doctype html>", { headers: { "Content-Type": "text/html" } }),
  });
  const response = await handle(new Request(`${origin}${apiRoutes.guide}`, { headers }));
  expect(response.headers.get("content-type")).toStartWith("text/markdown");
  expect(await response.text()).toBe("# Activity for agents");
});

test("a route without the selection documents and accepts only its declared query fields", async () => {
  const handle = createHandler([
    defineRoute({
      path: "/api/probe",
      usesSelection: false,
      parameters: [{ name: "id", required: true, description: "The probe ID." }],
      schema: z.string(),
      handle: ({ url }) => url.searchParams.get("id") ?? "",
    }),
  ]);
  const accepted = await handle(new Request(`${origin}/api/probe?id=one`, { headers }));
  expect(await accepted.json()).toBe("one");
  for (const field of ["root", "hours", "extra"]) {
    const refused = await handle(new Request(`${origin}/api/probe?id=one&${field}=x`, { headers }));
    expect(refused.status).toBe(400);
    expect(await refused.json()).toMatchObject({ error: { code: "invalid_selection", field } });
  }
  const document = await (
    await handle(new Request(`${origin}${apiRoutes.openapi}`, { headers }))
  ).json();
  expect(
    document.paths["/api/probe"].get.parameters.map(({ name }: { name: string }) => name)
  ).toEqual(["id"]);
});

test("tags only the selected store query and keeps its execution bound", async () => {
  const observed: URL[] = [];
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      await request.formData();
      observed.push(new URL(request.url));
      return storeAnswer('{"ok":1}\n');
    },
  });
  try {
    const reader = createReader({ ACTIVITY_TRANSCRIPT_STORE_URL: server.url.toString() });
    const signal = new AbortController().signal;
    for await (const _ of reader(
      "SELECT 1 AS ok",
      {},
      z.object({ ok: z.literal(1) }).parse,
      signal,
      3,
      "ask-reference-1"
    )) {
    }
    for await (const _ of reader(
      "SELECT 1 AS ok",
      {},
      z.object({ ok: z.literal(1) }).parse,
      signal
    )) {
    }
    expect(
      observed.map(({ searchParams }) => [
        searchParams.get("query_id"),
        searchParams.get("max_execution_time"),
      ])
    ).toEqual([
      ["ask-reference-1", "3"],
      [null, "30"],
    ]);
  } finally {
    await server.stop(true);
  }
});
