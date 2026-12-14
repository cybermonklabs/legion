/** @stack stub
 *  The layout rule read on every page: each route of `e2e/layout-routes.ts`, over the review
 *  corpus and the stress layer of `e2e/layout-seed.ts`, at every width and in every state, by
 *  `checkLayout` (`e2e/layout-check.ts`), which loads the page fresh at each width, or resizes it
 *  at 1440 and 1920 px for a route marked `reuseWide`. A layout reading is what the browser draws
 *  from the page's GET answers and the frames its document and live sockets carry, with no write
 *  of the row's own read back, so each row runs against its recording rather than against a
 *  harness (packages/dispatch/e2e/stub/README.md, "The stubbed layer"): the HAR answers the HTTP
 *  reads, and `e2e/layout-sockets.ts` answers the sockets from the frames the recording run kept.
 *
 *  A row fails on any breach a reading finds, on a group the route must mark and the page does
 *  not, on a page that drew too little, and on a fact its route holds each reading to
 *  (`LayoutRoute.holds`). Each reading prints one `LAYOUT …` line to stdout, and one
 *  `LAYOUT-FACTS …` line for a route that holds such facts.
 *  Re-record after a change to the stress layer or to what a page reads:
 *  `bun run e2e:stub:record -- layout-rule.stub`. The math routes need a server that creates the
 *  math nodes, which that script starts (`DISPATCH_TEST_CREATE_STAGED=1`, e2e/stub/README.md); the
 *  dashboard stays the ordinary build, which draws a stored formula. */
import { expectTimeout } from "./expect-timeout";
import { checkLayout, layoutRowTimeoutMs } from "./layout-check";
import { layoutRoutes } from "./layout-routes";
import { requireFormulaAsMath, seedLayoutStress } from "./layout-seed";
import { answerIssueReadMarks, routeLayoutSockets } from "./layout-sockets";
import { stubbed } from "./stub/stub-test";

// The seed runs in a recording run alone, against the harness; a replay hands each row the
// scene that run wrote. The math routes read a formula the server reads as a math node.
const test = stubbed(async () => {
  const seed = await seedLayoutStress({ boundMs: expectTimeout });
  await requireFormulaAsMath(seed);
  return seed;
});

// The pages format dates and numbers in the browser's language and time zone, so the text widths
// a reading measures would move with the host's; these pin them, as `going-operators.e2e.ts`
// pins its time zone.
test.use({ locale: "en-US", timezoneId: "UTC" });

for (const route of layoutRoutes) {
  // SLOW(>=2s): a drawn page at each of five widths, loaded fresh at each or resized at the widest
  // two, and loaded again for each of its states after the first, each settled and measured.
  test(`${route.name} breaks no layout rule from 360 to 1920 px @pr`, async ({
    page,
    scene,
  }, testInfo) => {
    // The budget follows the row's readings (`layoutRowTimeoutMs`): twice a reading's cost on CI.
    test.setTimeout(layoutRowTimeoutMs(route));
    const keep = await routeLayoutSockets(page, testInfo);
    await answerIssueReadMarks(page);
    try {
      await checkLayout(page, route, scene);
    } finally {
      // A recording run keeps what the sockets carried even when the row's own judgement fails,
      // as its HAR is kept: a recording is made before the judgement that reads it.
      keep();
    }
  });
}
