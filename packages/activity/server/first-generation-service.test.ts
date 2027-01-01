import { afterAll, beforeAll, expect, test } from "bun:test";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { until } from "@legion/test-fixtures/wait";
import { errorSchema } from "../shared/contract";
import { type ApiRoute, apiRoutes } from "../shared/routes";
import { summarySchema } from "../shared/timeline";
import { firstGenerationEntry } from "./first-generation.fixture";
import { start } from "./index";
import { serviceSettings } from "./service.fixture";
import { storeAnswer, withReplicaFixture } from "./sources/store.fixture";

// One real service, with its read workers and writer, on an empty read model. Its store holds the
// writer's first data query until `failFirst`, then refuses it, so the first refresh fails; the next
// try's queries wait for `answerRest`, then get no rows, so the first generation publishes. The
// rows below follow that one read model in order.
const caller = { "Tailscale-User-Login": "operator@example.com" };
const failFirst = Promise.withResolvers<void>();
const answerRest = Promise.withResolvers<void>();
let queries = 0;
const store = Bun.serve({
  hostname: "127.0.0.1",
  port: 0,
  fetch: withReplicaFixture(async () => {
    queries++;
    if (queries === 1) {
      await failFirst.promise;
      // A 400 is no restart of the store's door, so the writer does not retry the query.
      return new Response("refused", { status: 400 });
    }
    await answerRest.promise;
    return storeAnswer("");
  }),
});
let service: { url: URL; stop(): Promise<void> } | undefined;

// Hooks run in the order they are added: the service stops before its directory goes, and the
// directory exists before the service starts. It holds the read model for all the rows below.
afterAll(async () => {
  failFirst.resolve();
  answerRest.resolve();
  await service?.stop();
  await store.stop(true);
});
// A busy shared disk must not set the time of a row that writes SQLite files.
const directory = temporaryDirectory("activity-first-generation-service", {
  root: memoryRoot({ need: 4 * 1024 * 1024 }),
});
beforeAll(async () => {
  const settings = await serviceSettings(directory, store.url);
  // The next try starts 1 s after the failed one.
  const started = await start({ ...settings, ACTIVITY_REFRESH_SECONDS: "1" }, firstGenerationEntry);
  service = { url: started.server.url, stop: started.stop };
  await started.ready;
  // Each row checks that this one service start answers it, so no row needs another row's reading.
  serviceStart = startIdentity((await health()).body);
  expect(serviceStart).toEqual(expect.stringMatching(/\S/u));
});

async function get(route: ApiRoute, query = "") {
  if (!service) throw new Error("The service did not start.");
  const url = new URL(route, service.url);
  url.search = query;
  const response = await fetch(url, { headers: caller });
  return { status: response.status, body: (await response.json()) as unknown };
}
const health = () => get(apiRoutes.health);
const read = () => get(apiRoutes.timelineSummary, "hours=24");
const detail = (body: unknown) => String((body as { detail?: unknown } | null)?.detail);
const state = (body: unknown) => (body as { state?: unknown } | null)?.state;
const error = (body: unknown) => errorSchema.safeParse(body).data?.error;
const startIdentity = (body: unknown) => (body as { started?: unknown } | null)?.started;
let serviceStart: unknown;

test("while the first refresh runs, health and data reads say warming with the writer's stage", async () => {
  const step = /Step [1-9]\d* of [1-9]\d*: reading project visibility\./;
  const warming = await until("health to name the writer's stage", async () => {
    const answer = await health();
    return step.test(detail(answer.body)) && answer;
  });
  expect([warming.status, state(warming.body)]).toEqual([503, "warming"]);
  expect(startIdentity(warming.body)).toBe(serviceStart);
  expect(detail(warming.body)).toStartWith("Activity is preparing its first data set. ");
  const data = await read();
  expect([data.status, error(data.body)]).toEqual([
    503,
    { code: "warming", message: detail(warming.body) },
  ]);
});

test("once the first refresh fails, health and data reads say so, with the reason and the next try", async () => {
  failFirst.resolve();
  const reason =
    "Activity could not prepare its first data set. Activity refresh failed while reading project visibility.";
  // The read model records the reason before the writer's report of the next try arrives, so the
  // words gain the next try a moment later. The next try starts 1 s after the failure, so they
  // name its time or say that it runs.
  const words =
    /^Activity could not prepare its first data set\. Activity refresh failed while reading project visibility\. (The next try starts at \d\d:\d\d UTC|A new try is running: step \d+ of \d+: [a-z ]+)\.$/;
  const failed = await until(
    "health to say the refresh failed and when it runs again",
    async () => {
      const answer = await health();
      return state(answer.body) === "unavailable" && words.test(detail(answer.body)) && answer;
    }
  );
  expect(failed.status).toBe(503);
  expect(startIdentity(failed.body)).toBe(serviceStart);
  const data = await read();
  expect(data.status).toBe(503);
  expect(error(data.body)?.code).toBe("model_unavailable");
  expect(error(data.body)?.message).toStartWith(reason);
});

test("once the first generation is published, health says ready and data reads answer", async () => {
  // Run alone, this row also lets the first query fail, as the row before it does.
  failFirst.resolve();
  answerRest.resolve();
  const ready = await until("the first generation", async () => {
    const answer = await health();
    return answer.status === 200 && answer;
  });
  expect(state(ready.body)).toBe("ready");
  expect(startIdentity(ready.body)).toBe(serviceStart);
  const data = await read();
  expect(data.status).toBe(200);
  const { receipt } = summarySchema.parse(data.body);
  expect(receipt.refreshError).toBeNull();
  expect(Date.parse(receipt.window.to) - Date.parse(receipt.window.from)).toBe(24 * 60 * 60_000);
  expect(Date.parse(receipt.publishedAt)).toBeGreaterThanOrEqual(Date.parse(receipt.window.to));
});
