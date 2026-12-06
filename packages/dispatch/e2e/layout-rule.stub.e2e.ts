/** @stack stub
 *  The layout rule read on every page: each route of `e2e/layout-routes.ts`, over the review
 *  corpus and the stress layer of `e2e/layout-seed.ts`, at every width and in every state, by
 *  `checkLayout` (`e2e/layout-check.ts`). A layout reading is what the browser draws from the
 *  page's GET answers and the frames its document and live sockets carry, with no write of the
 *  row's own read back. Routes listed in `answers/rows/layout-rule.ts` use typed builders;
 *  the other routes still replay their HTTP and socket recordings
 *  (packages/dispatch/e2e/stub/README.md, "The stubbed layer").
 *
 *  A row fails on any breach a reading finds, on a group the route must mark and the page does
 *  not, and on a page that drew too little. Each reading prints one `LAYOUT …` line to stdout.
 *  Re-record after a change to the stress layer or to what a page reads:
 *  `bun run e2e:stub:record -- layout-rule.stub`. */
import type { Page, TestInfo } from "@playwright/test";

import { expectTimeout } from "./expect-timeout";
import { checkLayout, layoutRowTimeoutMs } from "./layout-check";
import { type LayoutSeed, layoutRoutes } from "./layout-routes";
import { seedLayoutStress } from "./layout-seed";
import { answerIssueReadMarks, routeLayoutSockets } from "./layout-sockets";
import { layoutRuleRows } from "./stub/answers/rows/layout-rule";
import { stubbed } from "./stub/stub-test";

const test = stubbed<LayoutSeed>();
const recordedTest = stubbed(() => seedLayoutStress({ boundMs: expectTimeout }));
const builderTitles = new Set(layoutRuleRows.map((row) => row.title));

// The pages format dates and numbers in the browser's language and time zone, so the text widths
// a reading measures would move with the host's; these pin them, as `going-operators.e2e.ts`
// pins its time zone.
test.use({ locale: "en-US", timezoneId: "UTC" });

for (const route of layoutRoutes) {
  const title = `${route.name} breaks no layout rule from 360 to 1920 px @pr`;
  const usesBuilders = builderTitles.has(title);
  // SLOW(>=2s): a load of a drawn page at each of five widths, and again for each of its states,
  // each settled and measured.
  const run = async (
    { page, scene }: { page: Page; scene: LayoutSeed },
    testInfo: TestInfo
  ): Promise<void> => {
    // The budget follows the row's readings (`layoutRowTimeoutMs`): twice a reading's cost on CI.
    test.setTimeout(layoutRowTimeoutMs(route));
    if (usesBuilders) {
      await checkLayout(page, route, scene);
      return;
    }
    const keep = await routeLayoutSockets(page, testInfo);
    await answerIssueReadMarks(page);
    try {
      await checkLayout(page, route, scene);
    } finally {
      // A recording run keeps what the sockets carried even when the row's own judgement fails,
      // as its HAR is kept: a recording is made before the judgement that reads it.
      keep();
    }
  };
  if (usesBuilders) test(title, run);
  else recordedTest(title, run);
}
