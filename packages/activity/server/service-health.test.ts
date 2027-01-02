import { expect, spyOn } from "bun:test";
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { z } from "zod";
import { apiRoutes } from "../shared/routes";
import { start } from "./index";
import { processRow } from "./process-row";
import { probeServiceEntry, serviceSettings } from "./service.fixture";
import { storeAnswer } from "./sources/store.fixture";
import * as warm from "./warm";

const directory = temporaryDirectories("activity-health", {
  root: memoryRoot({ need: 4 * 1024 * 1024 }),
});
const entries = temporaryDirectories("activity-health-entry", { root: bunModuleRoot() });
const headers = { "Tailscale-User-Login": "operator@example.com" };

// A service answers health and the preview with its start's identity from its first answer,
// while it still warms its read model. The row holds that warm-up, so neither start starts a read
// worker or the writer: those eight processes took most of the row on a busy host.
async function readStartIdentity(): Promise<string> {
  const store = Bun.serve({ hostname: "127.0.0.1", port: 0, fetch: () => storeAnswer("") });
  try {
    const service = await start(
      await serviceSettings(directory(), store.url),
      await probeServiceEntry(entries())
    );
    try {
      const get = (route: string) => fetch(new URL(route, service.server.url), { headers });
      const response = await get(apiRoutes.health);
      const { started } = z.object({ started: z.string().min(1) }).parse(await response.json());
      const preview = await get(apiRoutes.preview);
      expect(await preview.json()).toMatchObject({ started });
      return started;
    } finally {
      await service.stop();
    }
  } finally {
    await store.stop(true);
  }
}

processRow("two service starts report distinct start identities", async () => {
  // A warm-up that ends only when its service stops.
  const warmUp = spyOn(warm, "warmFile").mockImplementation((_path, _onProgress, signal) => {
    const ended = Promise.withResolvers<void>();
    signal.addEventListener("abort", () => ended.reject(signal.reason), { once: true });
    return ended.promise;
  });
  const starts = [readStartIdentity(), readStartIdentity()] as const;
  try {
    const [first, second] = await Promise.all(starts);
    expect(first).not.toBe(second);
  } finally {
    await Promise.allSettled(starts);
    warmUp.mockRestore();
  }
});
