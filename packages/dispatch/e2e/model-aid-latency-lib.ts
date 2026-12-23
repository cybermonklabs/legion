import { setTimeout as sleep } from "node:timers/promises";

import type { Locator, Page, Route, TestInfo } from "./test";

export interface AnswerWatch {
  readonly words: string;
  readonly whole: string;
  readonly failed: { readonly selector: string; readonly text?: string };
}

export type Press =
  | {
      readonly outcome: "shown";
      readonly firstWordMs: number;
      readonly wholeMs: number;
      readonly pressedAt: number;
      readonly wordsAt: number;
    }
  | { readonly outcome: "failed"; readonly failedMs: number; readonly timedOut?: true };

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

function rank(values: readonly number[], q: number): number | undefined {
  const sorted = [...values].sort((a, b) => a - b);
  return sorted[Math.max(Math.ceil(q * sorted.length), 1) - 1];
}

export interface Figures {
  readonly presses: readonly Press[];
  readonly shown: number;
  readonly failed: number;
  readonly firstWord: { readonly p50?: number; readonly p90?: number };
  readonly whole: { readonly p50?: number; readonly p90?: number };
}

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

export interface Bars {
  readonly firstWordMs: number;
  readonly wholeMs: number;
}

export interface Miss {
  readonly check: string;
  readonly ms: number | undefined;
  readonly bar: number;
}

export function barsMissed(figures: Figures, bars: Bars): Miss[] {
  return [
    { bar: bars.firstWordMs, check: "first-word p90", ms: figures.firstWord.p90 },
    { bar: bars.wholeMs, check: "whole-answer p90", ms: figures.whole.p90 },
  ].filter((miss) => miss.ms === undefined || miss.ms > miss.bar);
}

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
