import { expect } from "bun:test";
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root";
import { memoryRoot } from "@legion/test-fixtures/memory-root";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { z } from "zod";
import { apiRoutes } from "../shared/routes";
import { processRow } from "./process-row";
import { probeServiceEntry, startService } from "./service.fixture";

const directory = temporaryDirectories("activity-health", {
  root: memoryRoot({ need: 4 * 1024 * 1024 }),
});
const entries = temporaryDirectories("activity-health-entry", { root: bunModuleRoot() });

// The health and preview answers are the service's own, so its processes load no Activity surface
// module, which took most of each one's start.
async function readStartIdentity(): Promise<string> {
  const service = await startService(directory(), await probeServiceEntry(entries()));
  try {
    const response = await service.get(apiRoutes.health);
    const { started } = z.object({ started: z.string().min(1) }).parse(await response.json());
    const preview = await service.get(apiRoutes.preview);
    expect(await preview.json()).toMatchObject({ started });
    return started;
  } finally {
    await service.stop();
  }
}

processRow("two service starts report distinct start identities", async () => {
  const starts = [readStartIdentity(), readStartIdentity()] as const;
  try {
    const [first, second] = await Promise.all(starts);
    expect(first).not.toBe(second);
  } finally {
    await Promise.allSettled(starts);
  }
});
