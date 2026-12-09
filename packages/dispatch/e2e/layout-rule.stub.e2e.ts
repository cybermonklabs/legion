/** @stack stub
 *  The layout rule read on every page: each route of `e2e/layout-routes.ts`, over the review
 *  corpus and the stress layer of `e2e/layout-seed.ts`, at every width and in every state, by
 *  `checkLayout` (`e2e/layout-check.ts`). A layout reading is what the browser draws from the
 *  page's GET answers and the frames its document and live sockets carry, with no write of the
 *  row's own read back, so each row runs against its recording rather than against a harness
 *  (packages/dispatch/e2e/stub/README.md, "The stubbed layer"): the HAR answers the HTTP reads,
 *  and `e2e/layout-sockets.ts` answers the sockets from the frames the recording run kept.
 *
 *  A row fails on any breach a reading finds, on a group the route must mark and the page does
 *  not, and on a page that drew too little. Each reading prints one `LAYOUT …` line to stdout.
 *  Re-record after a change to the stress layer or to what a page reads:
 *  `bun run e2e:stub:record -- layout-rule.stub`. */
import { expectTimeout } from "./expect-timeout";
import { checkLayout, layoutRowTimeoutMs } from "./layout-check";
import { layoutCases } from "./layout-routes";
import { seedLayoutStress } from "./layout-seed";
import { answerIssueReadMarks, routeLayoutSockets } from "./layout-sockets";
import { stubbed } from "./stub/stub-test";

// The seed runs in a recording run alone, against the harness; a replay hands each row the
// scene that run wrote.
const stubTest = stubbed(() => seedLayoutStress({ boundMs: expectTimeout }));

// The pages format dates and numbers in the browser's language and time zone, so the text widths
// a reading measures would move with the host's; these pin them, as `going-operators.e2e.ts`
// pins its time zone.
stubTest.use({ locale: "en-US", timezoneId: "UTC" });
// Only the two unmodified rows reserve a classic scrollbar. Every pair uses the default context.
const testWithClassicScrollbar = stubTest.extend({
  launchOptions: { ignoreDefaultArgs: ["--hide-scrollbars"] },
});

for (const layoutCase of layoutCases) {
  const test = layoutCase.scrollbar === "classic" ? testWithClassicScrollbar : stubTest;
  // SLOW(>=2s): fresh candidate/reference loads and reader actions at the descriptor's widths.
  test(layoutCase.title, async ({ page, scene }, testInfo) => {
    test.setTimeout(layoutRowTimeoutMs(layoutCase));
    // DIAG ONLY, never pushed: the page's breadcrumbs, its long tasks and errors, with times.
    page.on("console", (message) => {
      if (message.text().startsWith("DIAG")) console.log(`PAGE ${Date.now()} ${message.text()}`);
    });
    page.on("pageerror", (error) => console.log(`PAGE ${Date.now()} PAGEERROR ${error.message}`));
    await page.context().addInitScript(() => {
      new PerformanceObserver((list) => {
        for (const entry of list.getEntries()) {
          if (entry.duration >= 300) {
            console.debug(`DIAG longtask ${Math.round(entry.startTime)} ${Math.round(entry.duration)}`);
          }
        }
      }).observe({ buffered: true, type: "longtask" });
      window.addEventListener("error", (event) => console.debug(`DIAG error ${event.message}`));
    });
    const keep = await routeLayoutSockets(page, testInfo);
    await answerIssueReadMarks(page);
    try {
      await checkLayout(page, layoutCase, scene);
    } finally {
      // A recording run keeps what the sockets carried even when the row's own judgement fails,
      // as its HAR is kept: a recording is made before the judgement that reads it.
      keep();
    }
  });
}
