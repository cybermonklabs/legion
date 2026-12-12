/** @stack real measures trusted acts on the browser's one performance clock.
 * Every row needs the quiet single-worker runner; missing paint evidence fails. */

import { type Browser, devices, type Page } from "@playwright/test";
import { FIRST_LOAD_ACTS, runFirstLoadAct } from "./first-load-acts";
import { type FirstLoadSeed, seedFirstLoad } from "./first-load-fixture";
import { resetDatabase } from "./seed";
import { test } from "./test";
import { asUser } from "./users";

const TIMING_VARIANTS = [
  {
    title: "Desktop Chrome 1440x900 CPU2",
    device: "Desktop Chrome",
    viewport: { width: 1440, height: 900 },
    rate: 2,
  },
  {
    title: "iPhone13 390x844 CPU4",
    device: "iPhone 13",
    viewport: { width: 390, height: 844 },
    rate: 4,
  },
] as const;

async function withVariant(
  browser: Browser,
  variant: (typeof TIMING_VARIANTS)[number],
  body: (page: Page) => Promise<void>
): Promise<void> {
  const context = await asUser(browser, "alice", {
    ...devices[variant.device],
    viewport: variant.viewport,
  });
  try {
    await body(await context.newPage());
  } finally {
    await context.close();
  }
}

/** A read-only group resets once, before its shared seed, never between its cold browser contexts. */
const readOnlyTest = test.extend({
  // biome-ignore lint/correctness/noEmptyPattern: the group owns its one reset in beforeAll.
  freshDatabase: async ({}, use) => {
    await use(undefined);
  },
});

function timingRows(rows: typeof test, readOnly: boolean, sharedSeed?: () => FirstLoadSeed): void {
  for (const variant of TIMING_VARIANTS) {
    for (const act of FIRST_LOAD_ACTS) {
      if ((act.readOnly === true) !== readOnly) continue;
      for (const pending of [false, true]) {
        // SLOW(>=2s): cold real stack, an explicit device context and named timing evidence.
        rows(
          `${variant.title}: ${act.title}: ${pending ? "timed while initial reads remain outstanding" : "timed after load settling"}`,
          async ({ browser }, info) => {
            rows.setTimeout(180_000);
            await withVariant(browser, variant, (page) =>
              runFirstLoadAct(page, act, info, true, pending, variant, sharedSeed?.())
            );
          }
        );
      }
    }
  }
}

readOnlyTest.describe("read-only acts", () => {
  let seed: FirstLoadSeed;
  readOnlyTest.beforeAll(async () => {
    await resetDatabase();
    seed = await seedFirstLoad();
  });
  timingRows(readOnlyTest, true, () => seed);
});

test.describe("isolated acts", () => {
  timingRows(test, false);
});
