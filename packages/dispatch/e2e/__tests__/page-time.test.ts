import { expect, test } from "bun:test";
import type { Page } from "@playwright/test";

import { spendPageTimeUntil } from "../agents";

// Like e2e/__tests__/traffic.test.ts, this file drives a helper of the suite through a stand-in
// for the part of a page the helper touches, so it starts no browser. The rows of the agent list,
// the agent view and the refused claim (`agent-list-refilling.e2e.ts`, `agent-view.e2e.ts`,
// `claim-refilling.e2e.ts`) wait through `spendPageTimeUntil` for a view to say what the page's
// own timers bring - a poll, a retry, a `Retry-After` - and dropped the longer budgets their waits
// on the wall clock needed. A helper that waited on the wall clock instead would still pass those
// rows on a quick machine, a few seconds under the suite's 60 s budget, so this row holds the
// helper itself: the page's time is spent by moving the page's clock, and no wall time is waited.
test("spendPageTimeUntil brings what the page's timers bring by moving the page's clock, and waits on no wall clock", async () => {
  // The page's own time, which only the page's clock moves.
  let pageTime = 0;
  const moved: number[] = [];
  const waited: number[] = [];
  const page = {
    clock: {
      fastForward: async (ms: number) => {
        pageTime += ms;
        moved.push(ms);
      },
      setSystemTime: async () => undefined,
    },
    waitForTimeout: async (ms: number) => {
      waited.push(ms);
    },
  } as unknown as Page;
  // The view says so once 30 s of the page's time have passed, as a list says it is refilling
  // once its poll and the read's two retries are out.
  await spendPageTimeUntil(page, async () => pageTime >= 30_000, "the view never said so");
  expect(waited, "the helper waited on the wall clock").toEqual([]);
  expect(moved, "the helper did not move the page's clock in its steps").toEqual([
    10_000, 10_000, 10_000,
  ]);
});
