import { expect, test } from "@playwright/test";
import { shared } from "./shared";
import { witness } from "./witness";

// This intentionally repeats a dynamic import: a static import cannot witness a settled cache hit.
await witness("cache-hit", () => import("./shared"));

test("second file reuses the shared module (--list)", async () => {
  await witness("second-row", async () => {
    expect(shared).toBe(42);
    // A static import would move this work outside the row and could not prove its exclusion.
    await witness("row-import", () => import("./row-dependency"));
  });
});
