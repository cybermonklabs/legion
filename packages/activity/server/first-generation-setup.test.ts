import { afterAll, beforeAll, expect, test } from "bun:test";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { until } from "@legion/test-fixtures/wait";
import { z } from "zod";
import { errorSchema } from "../shared/contract";
import { type ApiRoute, apiRoutes } from "../shared/routes";
import { firstGenerationEntry } from "./first-generation.fixture";
import { start } from "./index";
import { serviceSettings } from "./service.fixture";
import { storeAnswer, withReplicaFixture } from "./sources/store.fixture";

// The real service starts on an empty read model. Its invalid surface setting fails after the
// replica check and before the refresh reads source data.
const caller = { "Tailscale-User-Login": "operator@example.com" };
const store = Bun.serve({
  hostname: "127.0.0.1",
  port: 0,
  fetch: withReplicaFixture(() => storeAnswer("")),
});
let service: { url: URL; stop(): Promise<void> } | undefined;

// Hooks run in the order they are added: the service stops before its directory goes.
afterAll(async () => {
  await service?.stop();
  await store.stop(true);
});
// A busy shared disk must not set the time of a row that writes SQLite files.
const directory = temporaryDirectory("activity-first-generation-setup", {
  root: memoryRoot({ need: 4 * 1024 * 1024 }),
});
beforeAll(async () => {
  const settings = {
    ...(await serviceSettings(directory, store.url)),
    ACTIVITY_CHANGE_EFFECT_REPOSITORIES: "not a repository name",
  };
  const started = await start(settings, firstGenerationEntry);
  service = { url: started.server.url, stop: started.stop };
  await started.ready;
});

async function get(route: ApiRoute, query = "") {
  if (!service) throw new Error("The service did not start.");
  const url = new URL(route, service.url);
  url.search = query;
  const response = await fetch(url, { headers: caller });
  return { status: response.status, body: (await response.json()) as unknown };
}

test("a refresh whose setup fails shows as failed, with a fixed reason and the next try", async () => {
  const words =
    /^Activity could not prepare its first data set\. Activity refresh failed while reading the surface settings\. The next try starts at \d\d:\d\d UTC\.$/;
  const failed = z.object({ state: z.literal("unavailable"), detail: z.string().regex(words) });
  const health = await until("health to say the refresh failed", async () => {
    const answer = await get(apiRoutes.health);
    const body = failed.safeParse(answer.body);
    return body.success && { status: answer.status, detail: body.data.detail };
  });
  expect(health.status).toBe(503);
  const read = await get(apiRoutes.timelineSummary, "hours=24");
  expect(read.status).toBe(503);
  expect(errorSchema.parse(read.body).error).toEqual({
    code: "model_unavailable",
    message: health.detail,
  });
});
