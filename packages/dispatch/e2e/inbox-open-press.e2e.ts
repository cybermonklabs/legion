/** @stack real its claim is the time the real server and the built web app take to answer a
 *  press of each kind of Inbox row over owners as large as production's largest, which no
 *  recording can stand in for */
/*
 * The Inbox open press, recorded for each kind of row the Inbox opens (`inbox-open-press-seed.ts`
 * lists them). It is a measurement, not a row of the browser lane: it runs only when
 * `INBOX_OPEN_PRESS_OUT` names a directory, in Chromium on one worker, and asserts no time.
 *
 * For each kind it opens `INBOX_OPEN_PRESS_SAMPLES` fresh browser contexts, one at a time, each
 * signed in as alice with the user agent `inbox-open-press/<kind>/<sample>`, so that the server's
 * access log lines of each press are found by that user agent. Each context opens the Inbox at the
 * seed's decoy row, waits for its thread and for the page to fall quiet, and then presses two rows
 * of the kind, one after the other: `cold`, the first row, whose reads no earlier press made in
 * this context, and `warm`, the second row, whose owner's reads the first press may have cached.
 * Before a `cold` press of a comment or message kind, the session writes one more comment or
 * message on the owner, as on a busy issue, so the server rebuilds the list rather than answering
 * one it keeps.
 *
 * Each press is clicked as a person clicks a row, on its age. Its start is the click's event time
 * in the page, and its end is the first frame after the row's result is in the pane (the selector
 * the seed gives, the one the page's own `dispatch.inbox.open` mark waits for), read after a
 * `requestAnimationFrame` and a task. For each press it writes, under `<out>/<kind>/`:
 * - `<sample>-<press>.json`: the press's times, every resource the page read from the press to the
 *   draw with its Resource Timing, every JSON answer the page parsed with the time it took to read
 *   the body and to parse it (the page's `Response.prototype.json` is wrapped to measure that), and
 *   the `Dispatch-Timing-Id` of each timed read;
 * - `<sample>-<press>.cpuprofile`: the CPU profile of the press, sampled every 100 microseconds;
 * - `<sample>-<press>.trace.json`: the Chromium trace of the press (timeline, user timing).
 *
 * `e2e/acceptance/inbox-open-press-report.ts` reads them with the server's access log and the web
 * build's source maps, and prints the cause of each part of each kind's press time.
 */

import { mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import type { Browser, Page, Response as PlaywrightResponse } from "@playwright/test";

import { createArtifactComment, createComment, createMessage } from "./api";
import {
  PRESS_KINDS,
  type PressKind,
  type PressRow,
  type PressSeed,
  seedInboxOpenPress,
} from "./inbox-open-press-seed";
import { asSession, holdReadMarks } from "./inbox-threads";
import { test } from "./test";
import { signIn } from "./users";

const out = process.env.INBOX_OPEN_PRESS_OUT;
const samples = Number(process.env.INBOX_OPEN_PRESS_SAMPLES ?? "6");
const kinds = (process.env.INBOX_OPEN_PRESS_KINDS || PRESS_KINDS.join(",")).split(
  ","
) as PressKind[];
const AGENT = "inbox-open-press";
/** The longest a press may take before the run records it as over the bound, as the page's own
 *  mark does. */
const BOUND_MS = 15_000;
/** How long the page must have sent no read before a press. */
const QUIET_MS = 1_500;
const VIEWPORT = { height: 900, width: 1440 };

/** What the page records for the run, from its first script on (`instrument`, `armDraw`). */
interface PageRecord {
  readonly clicks: { type: string; t: number }[];
  readonly jsonReads: { url: string; start: number; read: number; parsed: number; chars: number }[];
  lastRequest: number;
}
interface Drawn {
  /** The frame in which the result was first visible, as the page's own `visible` reads it. */
  readonly found: number;
  /** A task after the next frame: the estimate of the result's paint. */
  readonly painted: number;
}
declare global {
  interface Window {
    __press: PageRecord;
    __drawn: Promise<Drawn>;
    /** The render time of the result's first painted element, from Element Timing. */
    __native: number | null;
  }
}

/** Measurement the page carries from its first script on: the press's event times and each JSON
 *  answer's read and parse. */
function instrument(): void {
  const state: PageRecord = { clicks: [], jsonReads: [], lastRequest: performance.now() };
  window.__press = state;
  for (const type of ["pointerdown", "click"]) {
    addEventListener(
      type,
      (event) => {
        if (event.isTrusted) state.clicks.push({ t: event.timeStamp, type });
      },
      { capture: true }
    );
  }
  // Every JSON body the page reads, with its URL where the response has one: the dashboard's
  // client reads each body through a stream of its own (`watchBody`, `api/client.ts`), in a
  // Response it builds, whose URL is empty, so the report matches a parse to its read by size.
  const json = Response.prototype.json;
  Response.prototype.json = async function measuredJson(this: Response) {
    if (this.url !== "" && !this.url.includes("/api/")) return json.call(this);
    const start = performance.now();
    const text = await this.text();
    const read = performance.now();
    const value = JSON.parse(text);
    state.jsonReads.push({ chars: text.length, parsed: performance.now(), read, start, url: this.url });
    return value;
  };
  new PerformanceObserver((list) => {
    for (const entry of list.getEntries()) {
      if (entry.name.includes("/api/")) state.lastRequest = performance.now();
    }
  }).observe({ buffered: false, type: "resource" });
}

/** Waits until the page has finished every read for `QUIET_MS`. */
async function quiet(page: Page): Promise<void> {
  await page.waitForFunction(
    (quietMs: number) => performance.now() - window.__press.lastRequest > quietMs,
    QUIET_MS,
    { polling: 250, timeout: 60_000 }
  );
}

/** Arms the watch for `selector`'s draw. It resolves a task after the frame that follows the
 *  first frame in which an element that matches the selector is visible, as the page's own
 *  `visible` (`lib/browser-timing-draws.ts`) reads it: not hidden, not pending its Markdown, and
 *  in the viewport and in the pane's scroller. It also marks every element of the result with
 *  `elementtiming` as it is added, so Element Timing reports the result's real first paint
 *  (`window.__native`), which the page's own mark does not wait for. */
async function armDraw(page: Page, selector: string): Promise<void> {
  await page.evaluate((target: string) => {
    const { promise, resolve } = Promise.withResolvers<Drawn>();
    window.__drawn = promise;
    window.__native = null;
    const marker = "inbox-open-press";
    new PerformanceObserver((list) => {
      for (const entry of list.getEntries() as (PerformanceEntry & {
        identifier: string;
        renderTime: number;
        loadTime: number;
      })[]) {
        if (entry.identifier === marker && window.__native === null) {
          window.__native = entry.renderTime || entry.loadTime;
        }
      }
    }).observe({ buffered: false, type: "element" });
    const tag = () => {
      for (const element of document.querySelectorAll(`${target}, ${target} *`)) {
        if (!element.hasAttribute("elementtiming")) element.setAttribute("elementtiming", marker);
      }
    };
    const tagger = new MutationObserver(tag);
    tagger.observe(document.documentElement, { childList: true, subtree: true });
    const visible = (element: Element) => {
      if (element.closest("[hidden], [aria-hidden=true], [data-markdown-pending]") !== null) {
        return false;
      }
      if (!element.checkVisibility({ opacityProperty: true, visibilityProperty: true })) {
        return false;
      }
      const rect = element.getBoundingClientRect();
      if (
        rect.width <= 0 ||
        rect.height <= 0 ||
        rect.bottom <= 0 ||
        rect.right <= 0 ||
        rect.top >= window.innerHeight ||
        rect.left >= window.innerWidth
      ) {
        return false;
      }
      const scroller = element.closest("[data-inbox-pane-scroller]");
      if (scroller === null) return true;
      const clip = scroller.getBoundingClientRect();
      return rect.bottom > clip.top && rect.top < clip.bottom;
    };
    const frame = () => {
      const shown = [...document.querySelectorAll(target)].some(visible);
      if (!shown) {
        requestAnimationFrame(frame);
        return;
      }
      const found = performance.now();
      requestAnimationFrame(() => {
        const channel = new MessageChannel();
        channel.port1.onmessage = () => {
          tagger.disconnect();
          performance.mark("inbox-open-press-drawn");
          resolve({ found, painted: performance.now() });
        };
        channel.port2.postMessage(0);
      });
    };
    requestAnimationFrame(frame);
  }, selector);
}

/** The write a busy owner takes before a cold press: one comment or message by the session. */
async function busyWrite(kind: PressKind, seed: PressSeed, number: number): Promise<void> {
  const body = `A write on the owner before press ${number}.`;
  if (kind === "issue-comment" || kind === "spec-comment" || kind === "answered-ask") {
    await createComment(seed.issue, { body }, asSession());
  } else if (kind === "document-comment") {
    await createArtifactComment(seed.documentId, { body }, asSession());
  } else if (kind === "issue-message") {
    await createMessage(seed.issue, { body }, asSession());
  }
}

/** Presses `row` and writes what the press did under `<directory>/<name>.*`. */
async function press(
  browser: Browser,
  page: Page,
  row: PressRow,
  directory: string,
  name: string
): Promise<void> {
  const cdp = await page.context().newCDPSession(page);
  const timed: { url: string; requestId: string | null; status: number }[] = [];
  const onResponse = (response: PlaywrightResponse) => {
    if (!response.url().includes("/api/")) return;
    timed.push({
      requestId: response.headers()["dispatch-timing-id"] ?? null,
      status: response.status(),
      url: response.url(),
    });
  };
  page.on("response", onResponse);
  await armDraw(page, row.drawn);
  await page.evaluate(() => {
    window.__press.clicks.length = 0;
    window.__press.jsonReads.length = 0;
    performance.clearResourceTimings();
  });
  await browser.startTracing(page, {
    categories: [
      "devtools.timeline",
      "disabled-by-default-devtools.timeline",
      "blink.user_timing",
      "v8.execute",
      "toplevel",
      "loading",
    ],
  });
  await cdp.send("Profiler.enable");
  await cdp.send("Profiler.setSamplingInterval", { interval: 100 });
  await cdp.send("Profiler.start");
  const clickedAt = Date.now();
  await page.locator(`[data-inbox-row="${row.row}"]`).locator("time").first().click();
  const drawn = await page.evaluate(
    (bound: number) =>
      Promise.race([
        window.__drawn,
        new Promise<null>((resolve) => setTimeout(() => resolve(null), bound)),
      ]),
    BOUND_MS
  );
  // Element Timing reports a paint after the frame it happened in; the reads the draw started
  // after it, such as a read mark, are outside the press, which the report bounds by the trace.
  await page.waitForTimeout(1_000);
  const { profile } = await cdp.send("Profiler.stop");
  const trace = await browser.stopTracing();
  page.off("response", onResponse);
  const measured = await page.evaluate(() => {
    const state = window.__press;
    return {
      native: window.__native,
      clicks: state.clicks,
      jsonReads: state.jsonReads,
      resources: performance
        .getEntriesByType("resource")
        .filter((entry) => entry.name.includes("/api/"))
        .map((entry) => {
          const timing = entry as PerformanceResourceTiming;
          return {
            decodedBodySize: timing.decodedBodySize,
            encodedBodySize: timing.encodedBodySize,
            fetchStart: timing.fetchStart,
            name: timing.name,
            requestStart: timing.requestStart,
            responseEnd: timing.responseEnd,
            responseStart: timing.responseStart,
            startTime: timing.startTime,
            transferSize: timing.transferSize,
          };
        }),
      timeOrigin: performance.timeOrigin,
    };
  });
  // A press over the bound: what the pane shows at the bound, so the report can say whether its
  // result was missing, hidden or out of the pane's view.
  const overBound =
    drawn !== null
      ? undefined
      : await page.evaluate((target: string) => {
          const scroller = document.querySelector("[data-inbox-pane-scroller]");
          const box = (element: Element | null) => {
            const rect = element?.getBoundingClientRect();
            return rect === undefined ? null : { bottom: rect.bottom, height: rect.height, top: rect.top };
          };
          return {
            matches: [...document.querySelectorAll(target)].map((element) => ({
              box: box(element),
              hiddenBy:
                element.closest("[hidden], [aria-hidden=true], [data-markdown-pending]")?.outerHTML.slice(0, 200) ??
                null,
              visible: element.checkVisibility({ opacityProperty: true, visibilityProperty: true }),
            })),
            paneText: document.querySelector("#inbox-pane")?.textContent?.slice(0, 600) ?? null,
            scroller: box(scroller),
            scrollTop: scroller?.scrollTop ?? null,
          };
        }, row.drawn);
  if (overBound !== undefined) {
    await page.screenshot({ path: join(directory, `${name}.png`) });
  }
  writeFileSync(
    join(directory, `${name}.json`),
    JSON.stringify({ clickedAt, drawn, overBound, row, timed, ...measured }, null, 1)
  );
  writeFileSync(join(directory, `${name}.cpuprofile`), JSON.stringify(profile));
  writeFileSync(join(directory, `${name}.trace.json`), trace);
  await cdp.detach();
}

test("the Inbox open press of each kind of row, recorded", async ({ browser, baseURL }) => {
  test.skip(out === undefined, "only e2e/acceptance/inbox-open-press.sh runs this");
  if (out === undefined || baseURL === undefined) return;
  test.setTimeout(3_600_000);
  const seedContext = await browser.newContext();
  const seed = await seedInboxOpenPress(seedContext, baseURL);
  await seedContext.close();
  mkdirSync(out, { recursive: true });
  writeFileSync(join(out, "seed.json"), JSON.stringify(seed, null, 1));
  console.log(
    `inbox-open-press seed: ${seed.comments} filler comments, the comment list ${seed.commentListBytes} bytes, the document's ${seed.documentCommentListBytes} bytes`
  );
  for (const kind of kinds) {
    const directory = join(out, kind);
    mkdirSync(directory, { recursive: true });
    for (let sample = 1; sample <= samples; sample += 1) {
      await busyWrite(kind, seed, sample);
      const context = await browser.newContext({
        userAgent: `${AGENT}/${kind}/${sample}`,
        viewport: VIEWPORT,
      });
      await signIn(context, "alice");
      await context.addInitScript(instrument);
      const page = await context.newPage();
      await holdReadMarks(page);
      await page.goto(`/?assignee=everyone&item=${encodeURIComponent(seed.decoy.row)}`);
      await page.locator(seed.decoy.drawn).waitFor({ timeout: 60_000 });
      await quiet(page);
      const [first, second] = seed.rows[kind];
      await press(browser, page, first, directory, `${sample}-cold`);
      await quiet(page);
      if (first.row === second.row) {
        // A kind with one row presses the decoy between its two presses.
        await page.locator(`[data-inbox-row="${seed.decoy.row}"]`).locator("time").first().click();
        await page.locator(seed.decoy.drawn).waitFor({ timeout: 60_000 });
        await quiet(page);
      }
      await press(browser, page, second, directory, `${sample}-warm`);
      await context.close();
    }
  }
});
