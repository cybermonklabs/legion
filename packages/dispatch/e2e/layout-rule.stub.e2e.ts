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
      // The page's timers run on Playwright's clock once the row fixes its time. A native beat
      // reports each second in which the clock's own timers did not run, with the clock's state.
      const nativeSetTimeout = window.setTimeout.bind(window);
      const nativeNow = performance.now.bind(performance);
      let lastFake = nativeNow();
      let started = false;
      let reported = 0;
      const fakeBeat = () => {
        lastFake = nativeNow();
        window.setTimeout(fakeBeat, 100);
      };
      /** The private state of Playwright 1.64.1's clock controller this beat reads. */
      interface ClockState {
        readonly _currentRealTimeTimer?: { readonly callAt: number; readonly promise?: unknown };
        readonly _duringTick: boolean;
        readonly _now: { readonly isFixedTime: boolean; readonly ticks: number };
        readonly _realTime?: unknown;
        readonly _timers: Map<number, { readonly callAt: number; readonly func: unknown; readonly type: string }>;
      }
      const beat = () => {
        const clock = (globalThis as unknown as { __pwClock?: { controller: ClockState } })
          .__pwClock?.controller;
        if (clock !== undefined && !started) {
          started = true;
          lastFake = nativeNow();
          window.setTimeout(fakeBeat, 100);
        }
        const now = nativeNow();
        if (clock !== undefined && started && now - lastFake > 1000 && now - reported > 1000) {
          reported = now;
          const timers = [...clock._timers.values()].sort((a, b) => a.callAt - b.callAt);
          const current = clock._currentRealTimeTimer;
          console.debug(
            `DIAG stall ${Math.round(now - lastFake)} ms at ${Math.round(now)}: ticks=${Math.round(clock._now.ticks)} fixed=${clock._now.isFixedTime} realTime=${clock._realTime !== undefined} loop=${current === undefined ? "none" : current.promise === undefined ? `armed@${Math.round(current.callAt)}` : "running"} duringTick=${clock._duringTick} timers=${timers.length} first=${timers
              .slice(0, 6)
              .map((t) => `${t.type}@${Math.round(t.callAt)}:${String(t.func).replace(/\s+/g, " ").slice(0, 100)}`)
              .join(" | ")}`
          );
        }
        nativeSetTimeout(beat, 250);
      };
      nativeSetTimeout(beat, 250);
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
