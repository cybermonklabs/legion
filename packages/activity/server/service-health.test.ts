import { expect } from "bun:test";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { z } from "zod";
import { healthPath, previewPath } from "./http";
import { processRow } from "./process-row";
import { startService } from "./service.fixture";

const directory = temporaryDirectories("activity-health");

processRow("two service starts report distinct start identities", async () => {
  const starts: string[] = [];
  for (let n = 0; n < 2; n++) {
    const service = await startService(await directory());
    try {
      const response = await service.get(healthPath);
      const { started } = z.object({ started: z.string().min(1) }).parse(await response.json());
      const preview = await service.get(previewPath);
      expect(await preview.json()).toMatchObject({ started });
      starts.push(started);
    } finally {
      await service.stop();
    }
  }
  expect(starts[0]).not.toBe(starts[1]);
});
