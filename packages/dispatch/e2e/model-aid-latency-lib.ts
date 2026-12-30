import { setTimeout as sleep } from "node:timers/promises";
import type { Locator, Page, TestInfo } from "./test";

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
    __barRun?: RunStamps;
  }
}

/** Holds each read of a stream the path pattern names for `ms` before it goes to the server. */
export async function delayWordReads(page: Page, stream: RegExp, ms: number): Promise<void> {
  await page.route(stream, async (route) => {
    if (route.request().method() === "GET") await sleep(ms);
    await route.continue();
  });
}

/** What stageStreamEvents holds: the stream's URL pattern and each event name's stage in ms. */
export interface StreamStages {
  readonly flags: string;
  readonly held: Readonly<Record<string, number>>;
  readonly source: string;
}

/**
 * Wraps `target.fetch` so that each event of a stream the pattern names passes no sooner than its
 * stage after the stream opened, and never before an earlier event. Events end at a blank line,
 * after LF or CRLF line ends. It runs in the page, so it uses nothing from outside its own body.
 */
export function stageFetch(stages: StreamStages, target: { fetch: typeof fetch } = window): void {
  const pattern = new RegExp(stages.source, stages.flags);
  const pageFetch = target.fetch.bind(target);
  const until = (at: number) =>
    new Promise<void>((resolve) => setTimeout(resolve, Math.max(0, at - performance.now())));
  const staged = async (input: RequestInfo | URL, init?: RequestInit) => {
    const response = await pageFetch(input, init);
    const url = input instanceof Request ? input.url : String(input);
    if (!pattern.test(url) || response.body === null) return response;
    const opened = performance.now();
    const reader = response.body.getReader();
    const decoder = new TextDecoder();
    const encoder = new TextEncoder();
    const ready: string[] = [];
    let rest = "";
    const body = new ReadableStream<Uint8Array>({
      cancel: (reason) => reader.cancel(reason),
      async pull(controller) {
        while (ready.length === 0) {
          const read = await reader.read();
          if (read.done) {
            if (rest !== "") controller.enqueue(encoder.encode(rest));
            controller.close();
            return;
          }
          rest += decoder.decode(read.value, { stream: true });
          for (let end = /\r?\n\r?\n/u.exec(rest); end !== null; end = /\r?\n\r?\n/u.exec(rest)) {
            const cut = end.index + end[0].length;
            ready.push(rest.slice(0, cut));
            rest = rest.slice(cut);
          }
        }
        // The stream pulls one event at a time, so no event passes before an earlier one.
        const event = ready.shift() ?? "";
        const name = /^event: ?(.*)$/mu.exec(event)?.[1] ?? "";
        await until(opened + (stages.held[name] ?? 0));
        controller.enqueue(encoder.encode(event));
      },
    });
    return new Response(body, {
      headers: response.headers,
      status: response.status,
      statusText: response.statusText,
    });
  };
  target.fetch = staged as typeof fetch;
}

/**
 * Holds each event of a stream the URL pattern names inside the page, until its stage: an event
 * named in `stages` passes no sooner than that many ms after its stream opened, and never before
 * an earlier event. One hold can thus delay a run's first step, another its first word and a third
 * its whole answer, so a control can tell the three apart. An event named in no stage passes as
 * soon as the events before it have. It wraps the page's fetch, so call it before the page loads.
 */
export async function stageStreamEvents(
  page: Page,
  stream: RegExp,
  stages: Readonly<Record<string, number>>
): Promise<void> {
  await page.addInitScript(stageFetch, {
    flags: stream.flags,
    held: stages,
    source: stream.source,
  });
}

/** The selectors of what a command-bar run paints, each matched inside the page. */
export interface RunWatch {
  readonly step?: string;
  readonly words?: string;
  readonly row?: string;
  readonly ended: string;
  readonly failed: string;
}

export type RunPress =
  | {
      readonly outcome: "shown";
      readonly first_step_ms?: number;
      readonly first_word_ms?: number;
      readonly first_row_ms?: number;
      readonly whole_ms: number;
    }
  | { readonly outcome: "failed"; readonly failedMs: number; readonly timedOut?: true };

export type RunTime = "first_step_ms" | "first_word_ms" | "first_row_ms" | "whole_ms";

interface RunStamps {
  pressAt?: number;
  stepAt?: number;
  wordAt?: number;
  rowAt?: number;
  endAt?: number;
  failedAt?: number;
}

/**
 * Arms the page for one press of Enter that starts a run. A MutationObserver stamps, with
 * performance.now(), the first moment each watched part is in the page and drawn: a step, a word
 * of the answer, a row of the plan, the run's end or its failure.
 */
export async function armRun(page: Page, watch: RunWatch): Promise<void> {
  await page.evaluate((spec) => {
    const shows = (element: Element): boolean => {
      const box = element.getBoundingClientRect();
      return (
        box.width > 0 &&
        box.height > 0 &&
        element.checkVisibility({ opacityProperty: true, visibilityProperty: true })
      );
    };
    const drawn = (selector: string | undefined, worded = false): boolean =>
      selector !== undefined &&
      [...document.querySelectorAll(selector)].some(
        (element) => shows(element) && (!worded || (element.textContent ?? "").trim() !== "")
      );
    const stamps: RunStamps = {};
    window.__barRun = stamps;
    const press = (event: KeyboardEvent) => {
      if (event.key !== "Enter") return;
      stamps.pressAt = performance.timeOrigin + event.timeStamp;
      window.removeEventListener("keydown", press, { capture: true });
    };
    window.addEventListener("keydown", press, { capture: true });
    const observer = new MutationObserver(() => {
      if (stamps.pressAt === undefined) return;
      const now = performance.timeOrigin + performance.now();
      if (drawn(spec.failed)) {
        stamps.failedAt = now;
        observer.disconnect();
        return;
      }
      if (stamps.stepAt === undefined && drawn(spec.step)) stamps.stepAt = now;
      if (stamps.wordAt === undefined && drawn(spec.words, true)) stamps.wordAt = now;
      if (stamps.rowAt === undefined && drawn(spec.row)) stamps.rowAt = now;
      if (drawn(spec.ended, true)) {
        stamps.endAt = now;
        observer.disconnect();
      }
    });
    observer.observe(document.body, {
      attributes: true,
      characterData: true,
      childList: true,
      subtree: true,
    });
  }, watch);
}

/** Waits for the armed run to end or fail, and gives its times from the press of Enter. */
export async function runEnded(page: Page, timeoutMs: number): Promise<RunPress> {
  const ended = await page
    .waitForFunction(
      () => window.__barRun?.endAt !== undefined || window.__barRun?.failedAt !== undefined,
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
  const stamps = await page.evaluate(() => window.__barRun);
  const { endAt, failedAt, pressAt, rowAt, stepAt, wordAt } = stamps ?? {};
  if (pressAt === undefined) throw new Error("the armed run saw no Enter");
  if (!ended) return { failedMs: timeoutMs, outcome: "failed", timedOut: true };
  if (failedAt !== undefined)
    return { failedMs: Math.round(failedAt - pressAt), outcome: "failed" };
  return {
    outcome: "shown",
    whole_ms: Math.round((endAt ?? pressAt) - pressAt),
    ...(stepAt === undefined ? {} : { first_step_ms: Math.round(stepAt - pressAt) }),
    ...(wordAt === undefined ? {} : { first_word_ms: Math.round(wordAt - pressAt) }),
    ...(rowAt === undefined ? {} : { first_row_ms: Math.round(rowAt - pressAt) }),
  };
}

export interface RunFigures {
  readonly presses: readonly RunPress[];
  readonly shown: number;
  readonly failed: number;
  readonly times: Readonly<
    Record<
      RunTime,
      { readonly n: number; readonly p50?: number; readonly p90?: number; readonly p95?: number }
    >
  >;
}

export function runFiguresOf(presses: readonly RunPress[]): RunFigures {
  const shown = presses.flatMap((press) => (press.outcome === "shown" ? [press] : []));
  const figure = (name: RunTime) => {
    const values = shown.flatMap((press) => (press[name] === undefined ? [] : [press[name]]));
    return {
      n: values.length,
      p50: rank(values, 0.5),
      p90: rank(values, 0.9),
      p95: rank(values, 0.95),
    };
  };
  return {
    failed: presses.length - shown.length,
    presses,
    shown: shown.length,
    times: {
      first_row_ms: figure("first_row_ms"),
      first_step_ms: figure("first_step_ms"),
      first_word_ms: figure("first_word_ms"),
      whole_ms: figure("whole_ms"),
    },
  };
}

export async function reportRunFigures(
  testInfo: TestInfo,
  label: string,
  figures: RunFigures,
  names: readonly RunTime[]
): Promise<void> {
  const lines = [
    `${label}: run | outcome | ${names.join(" | ")}`,
    ...figures.presses.map((press, index) => {
      if (press.outcome === "shown") {
        return `${index + 1} | shown | ${names.map((name) => press[name] ?? "-").join(" | ")}`;
      }
      const ended = press.timedOut ? "timed out" : "failed";
      return `${index + 1} | ${ended} after ${press.failedMs} ms | ${names.map(() => "-").join(" | ")}`;
    }),
    `${label}: shown ${figures.shown}, failed ${figures.failed}; ${names
      .map((name) => {
        const { n, p50, p90, p95 } = figures.times[name];
        return `${name} n ${n} p50 ${p50} p90 ${p90} p95 ${p95}`;
      })
      .join("; ")}`,
  ];
  console.log(lines.join("\n"));
  await testInfo.attach(`${label}.txt`, {
    body: `${lines.join("\n")}\n`,
    contentType: "text/plain",
  });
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
