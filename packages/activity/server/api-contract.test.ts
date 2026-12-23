import { expect, test } from "bun:test";
import { translateApiTimestamps } from "../shared/wire-time";
import { createGateway } from "./gateway";
import { createHandler } from "./index";
import type { Store } from "./store";
import { compactRows } from "./store-formats";

const store: Store = {
  async query<Row>(name: string) {
    if (name === "tree.scope")
      return [{ key: "DEMO-1", parentKey: null, title: "Demo", status: "todo" }] as Row[];
    if (name === "timeline.markers")
      return [
        {
          id: "close",
          at: 1767225600000,
          issueKey: "DEMO-1",
          source: "dispatch",
          kind: "issue.closed",
          detail: "",
          ref: "",
          repository: "",
          number: "0",
        },
      ] as Row[];
    return [];
  },
};
const handle = createHandler(store);
function request(path: string) {
  return new Request(`http://127.0.0.1${path}`);
}

test("Timeline defaults both bounds and sends record timestamps in UTC", async () => {
  const response = await handle(request("/api/timeline?root=DEMO-1&related="));
  expect(response.status).toBe(200);
  const body = await response.json();
  expect(Date.parse(body.window.to) - Date.parse(body.window.from)).toBe(86_400_000);
  expect(body.markers[0].at).toBe("2026-01-01T00:00:00.000Z");
});

test("validation names the invalid field, its receipt, and the stage", async () => {
  const response = await handle(request("/api/timeline?from=not-a-date"));
  expect(response.status).toBe(400);
  const payload = await response.json();
  expect(payload.stage).toBe("validation");
  expect(payload.message).toContain("from must be an ISO 8601 time");
  expect(payload.message).toContain('"not-a-date"');
});

test("published documentation covers query usage and runs the generated default timeline request", async () => {
  const reference = await handle(request("/api"));
  expect(reference.headers.get("content-type")).toContain("text/html");
  expect(await reference.text()).toContain("/api/openapi.json");
  const spec = await (await handle(request("/api/openapi.json"))).json();
  expect(spec.paths["/api/timeline"].get.parameters).toEqual(
    expect.arrayContaining([
      expect.objectContaining({
        name: "from",
        required: false,
        description: expect.stringContaining("24 hours"),
      }),
    ])
  );
  expect(spec.paths["/api/rounds"].get).toBeDefined();
  expect(spec.paths["/api/ask"].post.requestBody.required).toBe(true);
});

test("gateway gives a JSON stage when the app disappears during rollout", async () => {
  const gateway = createGateway("http://127.0.0.1:8788", async () => {
    throw new Error("EOF");
  });
  const response = await gateway(request("/api/rounds"));
  expect(response.status).toBe(502);
  expect(await response.json()).toMatchObject({
    stage: "upstream",
    message: expect.stringContaining("not reachable"),
  });
});

test("gateway returns a JSON failure if a read drops after upstream headers", async () => {
  const gateway = createGateway(
    "http://127.0.0.1:8788",
    async () =>
      new Response(
        new ReadableStream({
          start(controller) {
            controller.enqueue(new TextEncoder().encode('{"rows":'));
            controller.error(new Error("connection reset"));
          },
        }),
        { headers: { "Content-Type": "application/json" } }
      )
  );
  const response = await gateway(request("/api/rounds"));
  expect(response.status).toBe(502);
  expect(await response.json()).toMatchObject({ stage: "upstream" });
});

test("wire conversion leaves durations intact and browser decoding restores internal times", () => {
  const body = {
    treeRangeMs: [1767225600000, 1767225601000],
    issues: [{ rangeMs: [100, 200] }],
    throughput: { chart: [[1767225600000, 3, 4]] },
  };
  const encoded = translateApiTimestamps("/api/when-done", structuredClone(body), "encode");
  expect(encoded).toEqual({
    treeRange: ["2026-01-01T00:00:00.000Z", "2026-01-01T00:00:01.000Z"],
    issues: [{ rangeMs: [100, 200] }],
    throughput: { chart: [["2026-01-01T00:00:00.000Z", 3, 4]] },
  });
  expect(translateApiTimestamps("/api/when-done", encoded, "decode")).toEqual(body);
});

test("native SQL timestamp output uses column types and preserves literal strings", () => {
  const rows = compactRows();
  expect(rows('["observed","body","steps"]')).toBeUndefined();
  expect(
    rows(`["Nullable(DateTime64(3, 'UTC'))","String","Array(Tuple(DateTime64(3, 'UTC'), String))"]`)
  ).toBeUndefined();
  expect(
    rows(
      '["2026-01-01 00:00:00.000","2026-01-01 00:00:00.000",[["2026-01-01 00:00:01.000","done"]]]'
    )
  ).toEqual({
    observed: "2026-01-01T00:00:00.000Z",
    body: "2026-01-01 00:00:00.000",
    steps: [["2026-01-01T00:00:01.000Z", "done"]],
  });
});
