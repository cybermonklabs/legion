/** @stack stub
 *  The layout rule read on every page: each route of `e2e/layout-routes.ts`, over the review
 *  corpus and the stress layer of `e2e/layout-seed.ts`, at every width and in every state, by
 *  `checkLayout` (`e2e/layout-check.ts`), which loads the page fresh at each width, or resizes it
 *  above 1280 px for a route marked `reuseWide`. A route marked `fillsWidth` is also read at 2560
 *  and 3840 px, and every reading of it holds the page's content column to the room beside
 *  navigation and open panels. A layout reading is what the browser draws from the page's GET
 *  answers and the frames its document and live sockets carry, with no write of the row's own
 *  read back, so each row runs against its recording rather than against a harness
 *  (packages/dispatch/e2e/stub/README.md, "The stubbed layer"): the HAR answers the HTTP reads,
 *  and `e2e/layout-sockets.ts` answers the sockets from the frames the recording run kept.
 *
 *  A row fails on any breach a reading finds, on a group the route must mark and the page does
 *  not, on a page that drew too little, and on a reading after a count of document loads its
 *  place does not make, which holds where each state is read (`expectedDocumentLoads`). Each
 *  reading prints one `LAYOUT …` line to stdout.
 *  Re-record after a change to the stress layer or to what a page reads:
 *  `bun run e2e:stub:record -- layout-rule.stub`. */
import { expectTimeout } from "./expect-timeout";
import { checkLayout, layoutRowTimeoutMs, layoutWidthsOf } from "./layout-check";
import { layoutRoutes } from "./layout-routes";
import { seedLayoutStress } from "./layout-seed";
import { answerIssueReadMarks, routeLayoutSockets } from "./layout-sockets";
import { stubbed } from "./stub/stub-test";

// The seed runs in a recording run alone, against the harness; a replay hands each row the
// scene that run wrote.
const test = stubbed(() => seedLayoutStress({ boundMs: expectTimeout }));

// The pages format dates and numbers in the browser's language and time zone, so the text widths
// a reading measures would move with the host's; these pin them, as `going-operators.e2e.ts`
// pins its time zone.
test.use({ locale: "en-US", timezoneId: "UTC" });

for (const route of layoutRoutes) {
  const widths = layoutWidthsOf(route);
  const fills = route.fillsWidth === true ? " and its column fills the width" : "";
  // SLOW(>=2s): a drawn page at each of its widths, loaded fresh at each or resized above
  // 1280 px, and loaded again for each of its states after the first that does not continue the
  // state before it, each settled and measured.
  test(`${route.name} breaks no layout rule${fills} from ${widths[0]} to ${widths.at(-1)} px @pr`, async ({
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
