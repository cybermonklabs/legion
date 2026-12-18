/** @stack stub
 *  The layout rule read on every page: each route of `e2e/layout-routes.ts`, over the review
 *  corpus and the stress layer of `e2e/layout-seed.ts`, at every width and in every state, by
 *  `checkLayout` (`e2e/layout-check.ts`), which loads the page fresh at each width, or resizes it
 *  at 1440 and 1920 px for a route marked `reuseWide`. A layout reading is what the browser draws
 *  from the page's GET answers and the frames its document and live sockets carry, with no write
 *  of the row's own read back, and the builders state each of them from what the review corpus
 *  and the stress layer write (`e2e/stub/answers/rows/layout-rule.ts` lists each route's), so the
 *  rows need no harness (packages/dispatch/e2e/stub/README.md, "The stubbed layer").
 *
 *  A row fails on any breach a reading finds, on a group the route must mark and the page does
 *  not, and on a page that drew too little. Each reading prints one `LAYOUT …` line to stdout. */
import { checkLayout, layoutRowTimeoutMs } from "./layout-check";
import { type LayoutSeed, layoutRoutes } from "./layout-routes";
import { stubbed } from "./stub/stub-test";

const test = stubbed<LayoutSeed>();

// The pages format dates and numbers in the browser's language and time zone, so the text widths
// a reading measures would move with the host's; these pin them, as `going-operators.e2e.ts`
// pins its time zone.
test.use({ locale: "en-US", timezoneId: "UTC" });

for (const route of layoutRoutes) {
  // SLOW(>=2s): a drawn page at each of five widths, loaded fresh at each or resized at the widest
  // two, and loaded again for each of its states after the first, each settled and measured.
  test(`${route.name} breaks no layout rule from 360 to 1920 px @pr`, async ({ page, scene }) => {
    // The budget follows the row's readings (`layoutRowTimeoutMs`): twice a reading's cost on CI.
    test.setTimeout(layoutRowTimeoutMs(route));
    await checkLayout(page, route, scene);
  });
}
