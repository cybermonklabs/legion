/** What a latency row of a model aid measures and how it judges it, shared by every such file
 *  (`e2e/model-aid-latency.e2e.ts`): the page's own stamps of one press, from the key that pressed
 *  to the first frame that shows the answer's words and the whole answer; the p50 and p90 of the
 *  presses that showed words; the bars a row missed; and the control that delays every read
 *  that can carry the words, which a bar that can fail must fail. */

import { setTimeout as sleep } from "node:timers/promises";

import type { Locator, Page, Route, TestInfo } from "./test";

/** Where a press's answer is drawn. Each selector is read inside the watched root, or the whole
 *  page where there is none, at every animation frame from before the press. */
export interface AnswerWatch {
  /** The element whose text is the answer's words: its first change from the text it held as the
   *  press was armed, to a text that is not empty, is the first word. */
  readonly words: string;
  /** An element that is there once the whole answer is drawn. */
  readonly whole: string;
  /** An element, and words it holds where given, that say the press failed. */
  readonly failed: { readonly selector: string; readonly text?: string };
}

/** One press as the page drew it. Times are milliseconds from the press's keydown; `pressedAt`
 *  and `wordsAt` are the epoch milliseconds of the keydown and of the first word's render, on the
 *  clock the stand-in model stamps its calls with. A press that showed neither its words nor a
 *  failure within its limit is a failed one that timed out, at that limit. */
export type Press =
  | {
      readonly outcome: "shown";
      readonly firstWordMs: number;
      readonly wholeMs: number;
      readonly pressedAt: number;
      readonly wordsAt: number;
    }
  | { readonly outcome: "failed"; readonly failedMs: number; readonly timedOut?: true };

/** The page's own record of the press it was armed for (`armPress`). */
interface Stamps {
  pressAt?: number;
  firstWordAt?: number;
  wholeAt?: number;
  failedAt?: number;
}

declare global {
  interface Window {
    __modelAidPress?: Stamps;
  }
}

/**
 * Arms the page's measure of the next press, installed before the press: it stamps the press's
 * keydown, then reads the page at each animation frame, the step that comes right before the frame
 * is painted, and stamps the first frame that shows words that differ from those drawn now, the
 * frame that shows the whole answer, and a frame that shows a failure. Text drawn into a hidden
 * element, or one of no size, is not shown, so it counts only from the frame that shows it. Each
 * selector is read inside `root`, or inside the page's body where there is none. Each stamp is
 * `performance.timeOrigin + performance.now()` in that frame, on the wall clock the stand-in model
 * stamps its replies with.
 */
export async function armPress(
  page: Page,
  root: Locator | undefined,
  watch: AnswerWatch
): Promise<void> {
  await (root ?? page.locator("body")).evaluate((scope, spec) => {
    const shows = (element: Element | null): element is Element => {
      if (element === null) return false;
      const box = element.getBoundingClientRect();
      return (
        box.width > 0 &&
        box.height > 0 &&
        element.checkVisibility({ opacityProperty: true, visibilityProperty: true })
      );
    };
    const baseline = scope.querySelector(spec.words)?.textContent ?? "";
    const stamps: Stamps = {};
    window.__modelAidPress = stamps;
    window.addEventListener(
      "keydown",
      (event) => {
        stamps.pressAt = performance.timeOrigin + event.timeStamp;
      },
      { capture: true, once: true }
    );
    const failed = () => {
      const element = scope.querySelector(spec.failed.selector);
      return (
        shows(element) &&
        (spec.failed.text === undefined || (element.textContent ?? "").includes(spec.failed.text))
      );
    };
    const frame = () => {
      if (stamps.pressAt !== undefined) {
        const now = performance.timeOrigin + performance.now();
        if (failed()) {
          stamps.failedAt = now;
          return;
        }
        const words = scope.querySelector(spec.words);
        const text = words?.textContent ?? "";
        if (stamps.firstWordAt === undefined && text !== "" && text !== baseline && shows(words)) {
          stamps.firstWordAt = now;
        }
        if (stamps.firstWordAt !== undefined && shows(scope.querySelector(spec.whole))) {
          stamps.wholeAt = now;
          return;
        }
      }
      requestAnimationFrame(frame);
    };
    requestAnimationFrame(frame);
  }, watch);
}

/** Waits for the armed press to end, in its words or its failure, for at most `timeoutMs`, and
 *  answers how it ended: a press that shows neither by then ends as a failed one that timed out,
 *  so the row goes on to its other presses and prints them all. */
export async function pressEnded(page: Page, timeoutMs: number): Promise<Press> {
  const ended = await page
    .waitForFunction(
      () => {
        const stamps = window.__modelAidPress;
        return stamps?.wholeAt !== undefined || stamps?.failedAt !== undefined;
      },
      undefined,
      { polling: 100, timeout: timeoutMs }
    )
    .then(
      () => true,
      (error: unknown) => {
        if (error instanceof Error && error.name === "TimeoutError") return false;
        throw error;
      }
    );
  const stamps = await page.evaluate(() => window.__modelAidPress);
  const { failedAt, firstWordAt, pressAt, wholeAt } = stamps ?? {};
  if (pressAt === undefined) throw new Error("the armed press saw no keydown");
  if (!ended) return { failedMs: timeoutMs, outcome: "failed", timedOut: true };
  if (failedAt !== undefined)
    return { failedMs: Math.round(failedAt - pressAt), outcome: "failed" };
  if (firstWordAt === undefined || wholeAt === undefined)
    throw new Error("the press drew no words");
  return {
    firstWordMs: Math.round(firstWordAt - pressAt),
    outcome: "shown",
    pressedAt: pressAt,
    wholeMs: Math.round(wholeAt - pressAt),
    wordsAt: firstWordAt,
  };
}

/** The value at rank ceil(q n) of `values` sorted, or undefined for none. */
function rank(values: readonly number[], q: number): number | undefined {
  const sorted = [...values].sort((a, b) => a - b);
  return sorted[Math.max(Math.ceil(q * sorted.length), 1) - 1];
}

/** A row's figures: its presses, and the p50 and p90 of the shown ones' times. */
export interface Figures {
  readonly presses: readonly Press[];
  readonly shown: number;
  readonly failed: number;
  readonly firstWord: { readonly p50?: number; readonly p90?: number };
  readonly whole: { readonly p50?: number; readonly p90?: number };
}

/** The figures of `presses`: only a press that showed words enters a time, so a failed press is
 *  counted as failed and never as a fast one. */
export function figuresOf(presses: readonly Press[]): Figures {
  const shown = presses.flatMap((press) => (press.outcome === "shown" ? [press] : []));
  const firstWords = shown.map((press) => press.firstWordMs);
  const wholes = shown.map((press) => press.wholeMs);
  return {
    failed: presses.length - shown.length,
    firstWord: { p50: rank(firstWords, 0.5), p90: rank(firstWords, 0.9) },
    presses,
    shown: shown.length,
    whole: { p50: rank(wholes, 0.5), p90: rank(wholes, 0.9) },
  };
}

/** Prints a row's table, one line a press and one of its figures, and attaches it to the row. */
export async function reportFigures(
  testInfo: TestInfo,
  label: string,
  figures: Figures
): Promise<void> {
  const lines = [
    `${label}: press | outcome | first word ms | whole ms`,
    ...figures.presses.map((press, index) => {
      if (press.outcome === "shown") {
        return `${index + 1} | shown | ${press.firstWordMs} | ${press.wholeMs}`;
      }
      const ended = press.timedOut ? "timed out, showing nothing" : "failed";
      return `${index + 1} | ${ended} after ${press.failedMs} ms | - | -`;
    }),
    `${label}: shown ${figures.shown}, failed ${figures.failed}; first word p50 ${figures.firstWord.p50} p90 ${figures.firstWord.p90}; whole p50 ${figures.whole.p50} p90 ${figures.whole.p90}`,
  ];
  console.log(lines.join("\n"));
  await testInfo.attach(`${label}.txt`, {
    body: `${lines.join("\n")}\n`,
    contentType: "text/plain",
  });
}

/** A row's bars: the most its first-word and whole-answer p90 may be. */
export interface Bars {
  readonly firstWordMs: number;
  readonly wholeMs: number;
}

/** One bar a row missed: what it measures, the value read, undefined where none was, and the bar. */
export interface Miss {
  readonly check: string;
  readonly ms: number | undefined;
  readonly bar: number;
}

/** The bars of `bars` that `figures` miss: a p90 over its bar, or none read at all. */
export function barsMissed(figures: Figures, bars: Bars): Miss[] {
  return [
    { bar: bars.firstWordMs, check: "first-word p90", ms: figures.firstWord.p90 },
    { bar: bars.wholeMs, check: "whole-answer p90", ms: figures.whole.p90 },
  ].filter((miss) => miss.ms === undefined || miss.ms > miss.bar);
}

/**
 * The delayed-delivery control: once `start` is called, every read `carries` names is held for
 * `delayMs` before it goes on, so the words reach the page that much later. A row that measures
 * under it must fail its bar, or the bar cannot fail. Its route is added before the page loads, as
 * a route must be (`docs/testing/a-dispatch-browser-row.md`), and holds nothing until `start`.
 */
export async function delayWordReads(
  page: Page,
  delayMs: number,
  carries: (path: string) => boolean
): Promise<{ readonly start: () => void }> {
  let delaying = false;
  await page.route(
    (url) => carries(url.pathname),
    async (route: Route) => {
      if (delaying && route.request().method() === "GET") {
        // The hold is the measure: words that reach the page this much past the bar must fail it.
        await sleep(delayMs);
      }
      await route.continue();
    }
  );
  return {
    start: () => {
      delaying = true;
    },
  };
}
