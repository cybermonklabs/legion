/** @stack real page A and page B edit through separate pinned Dispatch processes while a document lock holds storage. */

import { baseUrl } from "./api";
import { harnessProcessCount } from "./harness-processes";
import { expect, test } from "./test";
import { runStackControl, storeGateControl } from "./witness/stack-controls";

// SLOW(>=2s): two editors write under the document lock; fresh readers load the stored edits.
test("witness control:store-gate", async ({ browser }, testInfo) => {
  test.setTimeout(180_000);
  expect(harnessProcessCount).toBe(2);
  const answer = await fetch(new URL("/_proxy/reset", baseUrl), { method: "POST" });
  expect(answer.status).toBe(204);
  await runStackControl({ browser, testInfo }, storeGateControl, 2);
});
