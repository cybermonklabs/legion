import { expect, test } from "bun:test";
import { createSources } from "./sources";
import { createReader } from "./sources/store";
import { registerSurfaces } from "./surface-registry";
import * as timeline from "./surfaces/timeline";

// A store whose door refuses the refresh's first query, as during a replica restart, then answers
// every query with no rows.
function restartingStore() {
  let requests = 0;
  const server = Bun.serve({
    hostname: "127.0.0.1",
    port: 0,
    fetch() {
      requests++;
      return requests === 1 ? new Response("", { status: 503 }) : new Response("");
    },
  });
  return { server, requests: () => requests };
}

test("a refresh retries a store read the door refused at its start, and the generation still publishes", async () => {
  for (const retry of [true, false]) {
    const store = restartingStore();
    const env = { ACTIVITY_TRANSCRIPT_STORE_URL: store.server.url.href };
    const reader = createReader(env, retry ? { retry: { delaysMs: [1, 1, 1, 1] } } : {});
    const writer = registerSurfaces([timeline], reader).openWriter(":memory:");
    try {
      const to = Date.UTC(2026, 11, 24);
      const refresh = writer.refresh(
        createSources(env, reader),
        { from: to - 3_600_000, to, observedAt: to },
        new AbortController().signal
      );
      if (retry) {
        const generation = await refresh;
        expect(writer.current()?.id).toBe(generation.id);
        expect(writer.current()?.refreshError).toBeNull();
        expect(store.requests()).toBeGreaterThan(2);
      } else {
        // The control: without retry the same refusal fails the refresh and publishes nothing.
        const failure = await refresh.then(
          () => undefined,
          (error: Error) => error
        );
        expect(failure?.message).toBe("Activity refresh failed while reading issues.");
        expect(store.requests()).toBe(1);
        expect(writer.current()).toBeNull();
      }
    } finally {
      writer.close();
      await store.server.stop(true);
    }
  }
});
