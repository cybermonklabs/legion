/** What a latency row of a model aid measures and how it judges it, shared by every such file
 *  (`e2e/model-aid-latency.e2e.ts`): the page's own stamps of one press, from the key that pressed
 *  to the first render of the answer's words and of the whole answer; the p50 and p90 of the
 *  presses that showed words; the bars a row holds them to; and the control that delays every read
 *  that can carry the words, which a bar that can fail must fail. */

import { setTimeout as sleep } from "node:timers/promises";

import { expect, type Locator, type Page, type Route, type TestInfo } from "./test";

/** Where a press's answer is drawn. Each selector is read inside the watched root, or the whole
 *  page where there is none, at every change of the page. */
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
 *  clock the stand-in model stamps its calls with. */
export type Press =
  | {
      readonly outcome: "shown";
      readonly firstWordMs: number;
      readonly wholeMs: number;
      readonly pressedAt: number;
      readonly wordsAt: number;
    }
  | { readonly outcome: "failed"; readonly failedMs: number };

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
 * Arms the page's measure of the next press: a MutationObserver over the page, installed before
 * the press, that stamps the press's keydown, the first render whose words differ from those
 * drawn now, the render that draws the whole answer, and a failure's render. Each stamp is
 * `performance.timeOrigin + performance.now()` at the change, so it is the render's own time and
 * reads on the wall clock the stand-in model stamps its replies with.
 */
export async function armPress(
  page: Page,
  root: Locator | undefined,
  watch: AnswerWatch
): Promise<void> {
  const element = root === undefined ? null : await root.elementHandle();
  await page.evaluate(
    ([scopeElement, spec]) => {
      const scope: ParentNode = scopeElement ?? document;
      const words = () => scope.querySelector(spec.words)?.textContent ?? "";
      const baseline = words();
      const stamps: Stamps = {};
      window.__modelAidPress = stamps;
      const now = () => performance.timeOrigin + performance.now();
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
          element !== null &&
          (spec.failed.text === undefined || (element.textContent ?? "").includes(spec.failed.text))
        );
      };
      const observer = new MutationObserver(() => {
        if (stamps.pressAt === undefined) return;
        if (failed()) {
          stamps.failedAt = now();
          observer.disconnect();
          return;
        }
        const text = words();
        if (stamps.firstWordAt === undefined && text !== "" && text !== baseline) {
          stamps.firstWordAt = now();
        }
        if (stamps.firstWordAt !== undefined && scope.querySelector(spec.whole) !== null) {
          stamps.wholeAt = now();
          observer.disconnect();
        }
      });
      observer.observe(document.body, {
        attributes: true,
        characterData: true,
        childList: true,
        subtree: true,
      });
    },
    [element, watch] as const
  );
}

/** Waits for the armed press to end, in its words or its failure, for at most `timeoutMs`, and
 *  answers how it ended. */
export async function pressEnded(page: Page, timeoutMs: number): Promise<Press> {
  await page.waitForFunction(
    () => {
      const stamps = window.__modelAidPress;
      return stamps?.wholeAt !== undefined || stamps?.failedAt !== undefined;
    },
    undefined,
    { polling: 100, timeout: timeoutMs }
  );
  const stamps = await page.evaluate(() => window.__modelAidPress);
  const { failedAt, firstWordAt, pressAt, wholeAt } = stamps ?? {};
  if (pressAt === undefined) throw new Error("the armed press saw no keydown");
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
    ...figures.presses.map((press, index) =>
      press.outcome === "shown"
        ? `${index + 1} | shown | ${press.firstWordMs} | ${press.wholeMs}`
        : `${index + 1} | failed after ${press.failedMs} ms | - | -`
    ),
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

/** Holds a row to its bars: no press failed, and each p90 at most its bar. */
export function expectBars(figures: Figures, bars: Bars): void {
  expect(figures.failed, "a press failed").toBe(0);
  expect(figures.firstWord.p90, "first-word p90").toBeLessThanOrEqual(bars.firstWordMs);
  expect(figures.whole.p90, "whole-answer p90").toBeLessThanOrEqual(bars.wholeMs);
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
      if (delaying && route.request().method() === "GET") await sleep(delayMs);
      await route.continue();
    }
  );
  return {
    start: () => {
      delaying = true;
    },
  };
}
