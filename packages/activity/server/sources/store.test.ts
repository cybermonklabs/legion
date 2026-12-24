import { expect, spyOn, test } from "bun:test";
import { z } from "zod";
import { createHandler, defineRoute } from "../http";
import { createReader, type StoreReader } from "./store";

const valueSchema = z.strictObject({ value: z.number() });
const decode = (row: unknown) => valueSchema.parse(row);

test("a second query uses the original deadline after a slow identity response", async () => {
  let identityCalls = 0;
  let elapsedMs = 0;
  const queries: {
    query: FormDataEntryValue | null;
    cap: number;
    authorization: string | null;
  }[] = [];
  const store = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request) {
      const url = new URL(request.url);
      if (url.pathname === "/identity") {
        // Advance the same handler clock when the second identity response arrives.
        if (++identityCalls === 2) elapsedMs = 900;
        return new Response("test-token\n");
      }
      const form = await request.formData();
      queries.push({
        query: form.get("query"),
        cap: Number(url.searchParams.get("max_execution_time")),
        authorization: request.headers.get("Authorization"),
      });
      return new Response('{"value":1}\n');
    },
  });
  const clock = spyOn(performance, "now").mockImplementation(() => elapsedMs);
  try {
    const read: StoreReader = createReader({
      TRANSCRIPT_STORE_URL: store.url.href,
      ACTIVITY_TRANSCRIPT_STORE_IDENTITY_URL: new URL("/identity", store.url).href,
    });
    const fetchHandler = createHandler(
      [
        defineRoute({
          path: "/api/probe",
          schema: z.array(valueSchema),
          async handle({ signal }) {
            const first = await Array.fromAsync(read("SELECT 1 AS value", {}, decode, signal));
            const second = await Array.fromAsync(read("SELECT 2 AS value", {}, decode, signal));
            const tighter = await Array.fromAsync(
              read("SELECT 3 AS value", {}, decode, signal, 1.5)
            );
            return [...first, ...second, ...tighter];
          },
        }),
      ],
      { deadlineMs: 3_500 }
    );
    const response = await fetchHandler(
      new Request("http://localhost/api/probe", {
        headers: { "Tailscale-User-Login": "operator@example.com" },
      })
    );
    expect(response.status).toBe(200);
    expect(await response.json()).toEqual([{ value: 1 }, { value: 1 }, { value: 1 }]);
    expect(queries.map(({ query, authorization }) => [query, authorization])).toEqual([
      ["SELECT 1 AS value", "Bearer test-token"],
      ["SELECT 2 AS value", "Bearer test-token"],
      ["SELECT 3 AS value", "Bearer test-token"],
    ]);
    expect(queries.map(({ cap }) => cap)).toEqual([3, 2, 1]);
  } finally {
    clock.mockRestore();
    await store.stop(true);
  }
});

test.each([9_000, 9_999, 10_001])(
  "does not send the second query when identity arrives at %i ms of a 10000 ms deadline",
  async (tokenAtMs) => {
    let elapsedMs = 0;
    let identities = 0;
    let queries = 0;
    const store = Bun.serve({
      hostname: "127.0.0.1",
      port: 0,
      fetch(request) {
        if (new URL(request.url).pathname === "/identity") {
          if (++identities === 2) elapsedMs = tokenAtMs;
          return new Response("test-token");
        }
        queries++;
        return new Response('{"value":1}\n');
      },
    });
    // Advance the monotonic clock without firing the timer. Both fetches still use loopback.
    const clock = spyOn(performance, "now").mockImplementation(() => elapsedMs);
    try {
      const read = createReader({
        TRANSCRIPT_STORE_URL: store.url.href,
        ACTIVITY_TRANSCRIPT_STORE_IDENTITY_URL: new URL("/identity", store.url).href,
      });
      const fetchHandler = createHandler(
        [
          defineRoute({
            path: "/api/probe",
            schema: z.null(),
            async handle({ signal }) {
              await Array.fromAsync(read("SELECT 1 AS value", {}, decode, signal));
              await Array.fromAsync(read("SELECT 2 AS value", {}, decode, signal));
              return null;
            },
          }),
        ],
        { deadlineMs: 10_000 }
      );
      const response = await fetchHandler(
        new Request("http://localhost/api/probe", {
          headers: { "Tailscale-User-Login": "operator@example.com" },
        })
      );
      expect(response.status).toBe(504);
      expect(await response.json()).toMatchObject({ error: { code: "deadline" } });
      expect(identities).toBe(2);
      expect(queries).toBe(1);
    } finally {
      clock.mockRestore();
      await store.stop(true);
    }
  }
);

test("reads outside an HTTP request use 30 seconds unless the caller sets a tighter cap", async () => {
  const caps: (string | null)[] = [];
  const store = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch(request) {
      caps.push(new URL(request.url).searchParams.get("max_execution_time"));
      return new Response('{"value":1}\n');
    },
  });
  try {
    const read = createReader({ TRANSCRIPT_STORE_URL: store.url.href });
    const { signal } = new AbortController();
    const query = (cap?: number) =>
      Array.fromAsync(read("SELECT 1 AS value", {}, decode, signal, cap));
    expect(await query()).toEqual([{ value: 1 }]);
    expect(await query(1.75)).toEqual([{ value: 1 }]);
    expect(await query(60)).toEqual([{ value: 1 }]);
    await expect(query(0)).rejects.toBeInstanceOf(RangeError);
    await expect(query(0.75)).rejects.toBeInstanceOf(RangeError);
    expect(caps).toEqual(["30", "1", "30"]);
  } finally {
    await store.stop(true);
  }
});
