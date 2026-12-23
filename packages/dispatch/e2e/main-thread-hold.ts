import { relative } from "node:path";
import { fileURLToPath } from "node:url";
import { expect, type Page, test } from "@playwright/test";

declare global {
  interface Window {
    __mainThreadLongestGap?: number;
    __mainThreadResetAt?: number;
    __mainThreadResetGap?: () => void;
  }
}

const longestHoldMs = 1_000;

export interface Measured {
  readonly drawn: number;
  readonly held: number;
}

const packageRoot = fileURLToPath(new URL("..", import.meta.url));

function refuseASharedRun(): void {
  const info = test.info();
  const workers = info.config.workers;
  if (workers <= 1) {
    return;
  }
  const commandLine = info.config.argv.join(" ");
  const file = relative(packageRoot, info.file);
  throw new Error(
    `bun run e2e -- --project=${info.project.name} ${file} --workers=1` +
      `\n\nThat is how this row is measured, and this run has ${workers} workers. The hold it ` +
      "reads is the longest gap between two ticks of a heartbeat on the page's main thread, " +
      "and that gap is the page's own work only on a machine the run is not sharing: with " +
      `${workers} workers, what the other workers run goes into it as well, which is how a ` +
      "300 ms draw read 1,632 ms in CI run 41370867411 (sjawhar/legion#2612). To measure every " +
      "wall-clock row in all three engines, run `bun run e2e:clock`." +
      (commandLine === "" ? "" : `\n\nThis run's command line: ${commandLine}`)
  );
}

export async function measureDraw(
  page: Page,
  {
    drawn,
    open,
    reset,
  }: {
    readonly drawn: () => Promise<void>;
    readonly open: () => Promise<void>;
    readonly reset: RegExp;
  }
): Promise<Measured> {
  refuseASharedRun();

  await page.addInitScript(() => {
    let last = performance.now();
    window.__mainThreadLongestGap = 0;
    window.__mainThreadResetAt = last;
    window.__mainThreadResetGap = () => {
      last = performance.now();
      window.__mainThreadLongestGap = 0;
      window.__mainThreadResetAt = last;
    };
    const tick = () => {
      const now = performance.now();
      window.__mainThreadLongestGap = Math.max(window.__mainThreadLongestGap ?? 0, now - last);
      last = now;
      setTimeout(tick, 0);
    };
    setTimeout(tick, 0);
  });
  let started = false;
  await page.route(reset, async (route) => {
    if (!started && route.request().method() === "GET") {
      started = true;
      await page.evaluate(() => window.__mainThreadResetGap?.());
    }
    await route.continue();
  });

  await open();
  await drawn();
  if (!started) {
    throw new Error(`the page never asked for ${reset.source}`);
  }
  // `drawn` above waited for the formatted body, so the record read once here is the
  // measurement of that draw, which is what the row asserts.
  const measured = await page.evaluate(() => ({
    drawn: performance.now() - (window.__mainThreadResetAt ?? Number.NaN),
    gap: window.__mainThreadLongestGap,
  }));
  if (measured.gap === undefined) {
    throw new Error("the main-thread heartbeat never started");
  }
  return { drawn: measured.drawn, held: measured.gap };
}

export function record({ drawn, held }: Measured): void {
  test.info().annotations.push(
    { description: `${Math.round(held)} ms`, type: "longest main-thread hold" },
    {
      description: `${Math.round(drawn)} ms, as this row polled for it`,
      type: "time to the formatted body",
    }
  );
}

export function expectUnderTheBound({ held }: Measured): void {
  expect(
    held,
    `the page's own work held the main thread for ${Math.round(held)} ms while the card drew`
  ).toBeLessThan(longestHoldMs);
}
