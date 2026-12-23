import { expect, test } from "bun:test";
import type { Page } from "@playwright/test";

import { spendPageTimeUntil } from "../agents";

test("spendPageTimeUntil brings what the page's timers bring by moving the page's clock, and waits on no wall clock", async () => {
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
  await spendPageTimeUntil(page, async () => pageTime >= 30_000, "the view never said so");
  expect(waited, "the helper waited on the wall clock").toEqual([]);
  expect(moved, "the helper did not move the page's clock in its steps").toEqual([
    10_000, 10_000, 10_000,
  ]);
});
