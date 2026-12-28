import { expect } from "bun:test";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { z } from "zod";
import { healthPath, previewPath } from "./http";
import { processRow } from "./process-row";
import { startService } from "./service.fixture";

const directory = temporaryDirectories("activity-health");

async function readStartIdentity(): Promise<string> {
  const service = await startService(directory());
  try {
    const response = await service.get(healthPath);
    const { started } = z.object({ started: z.string().min(1) }).parse(await response.json());
    const preview = await service.get(previewPath);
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
