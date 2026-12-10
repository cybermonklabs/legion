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
    const keep = await routeLayoutSockets(page, testInfo);
    await answerIssueReadMarks(page);
    // DIAG ONLY, never pushed: each window scroll with its caller, and each flip of the band.
    page.on("console", (message) => {
      if (message.text().startsWith("DIAG_BAND")) console.log(message.text());
    });
    await page.context().addInitScript(() => {
      const log = (line: string) => console.log(`DIAG_BAND ${Math.round(performance.now())} ${line}`);
      // DIAG ONLY, control: the browser's scroll anchoring off on the page's scroller.
      document.addEventListener("DOMContentLoaded", () => {
        const style = document.createElement("style");
        style.textContent = "html, body { overflow-anchor: none !important; }";
        document.head.append(style);
      });
      const where = () => (new Error().stack ?? "").split("\n").slice(2, 7).map((l) => l.trim().slice(0, 140)).join(" <- ");
      let flips = 0;
      const wrap = (owner: object, name: string) => {
        const original = (owner as Record<string, unknown>)[name] as (...args: unknown[]) => unknown;
        (owner as Record<string, unknown>)[name] = function (this: unknown, ...args: unknown[]) {
          if (flips < 40 && (this === window || this === document.documentElement || name === "scrollIntoView"))
            log(`call ${name} ${JSON.stringify(args).slice(0, 120)} y=${window.scrollY} ${where()}`);
          return original.apply(this, args);
        };
      };
      wrap(window, "scrollTo");
      wrap(window, "scrollBy");
      wrap(window, "scroll");
      wrap(Element.prototype, "scrollIntoView");
      wrap(Element.prototype, "scrollTo");
      wrap(Element.prototype, "scrollBy");
      const top = Object.getOwnPropertyDescriptor(Element.prototype, "scrollTop");
      if (top?.set !== undefined) {
        const set = top.set;
        Object.defineProperty(Element.prototype, "scrollTop", {
          ...top,
          set(this: Element, value: number) {
            if (flips < 40 && this === document.documentElement)
              log(`set scrollTop ${value} y=${window.scrollY} ${where()}`);
            set.call(this, value);
          },
        });
      }
      let last = -1;
      window.addEventListener("scroll", () => {
        if (flips < 40 && window.scrollY !== last) log(`scroll y=${window.scrollY} from ${last}`);
        last = window.scrollY;
      });
      new MutationObserver((records) => {
        for (const record of records) {
          const header = record.target as Element;
          if (record.attributeName !== "data-condensed") continue;
          flips += 1;
          if (flips > 40) continue;
          const band = document.querySelector("[data-identity-block]")?.getBoundingClientRect();
          log(
            `flip ${flips} condensed=${header.getAttribute("data-condensed")} y=${window.scrollY} width=${window.innerWidth} band=${band?.height} anchor=${getComputedStyle(document.documentElement).overflowAnchor}`
          );
        }
      }).observe(document, { attributes: true, attributeFilter: ["data-condensed"], subtree: true });
    });
    try {
      await checkLayout(page, layoutCase, scene);
    } finally {
      // A recording run keeps what the sockets carried even when the row's own judgement fails,
      // as its HAR is kept: a recording is made before the judgement that reads it.
      keep();
    }
  });
}
