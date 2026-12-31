import { mkdirSync } from "node:fs";
import { dirname, join, relative } from "node:path";

import type { Browser, Locator, Page } from "@playwright/test";

import {
  assertScreenClean,
  type Harness,
  newViewerContext,
  pageErrors,
  REPO,
  type Theme,
  type Viewport,
  WORK,
  waitForSettled,
  withinStepTimeout,
} from "./harness";

export const SHOTS_ROOT = join(REPO, "docs/site/public/media");

export interface Shot<Seeded> {
  readonly id: string;
  readonly alt: string;
  readonly route: string | ((seeded: Seeded) => string);
  readonly viewport: Viewport;
  readonly size?: { readonly width: number; readonly height: number };
  readonly prepare?: (seeded: Seeded) => Promise<void>;
  readonly theme: Theme;
  readonly ready: (page: Page, seeded: Seeded) => Promise<void>;
  readonly steps?: (page: Page, seeded: Seeded) => Promise<void>;
  readonly element?: (page: Page, seeded: Seeded) => Locator;
  readonly allowEmpty?: readonly string[];
}

export interface ShotSet<Seeded> {
  readonly set: string;
  readonly seed: () => Promise<Seeded>;
  readonly shots: readonly Shot<Seeded>[];
  readonly allowEmpty?: readonly string[];
}

async function recordTimeElements(
  page: Page,
  element: Locator | undefined,
  set: string,
  id: string,
  seededAt: string
): Promise<void> {
  const capturedAt = new Date().toISOString();
  const origin = (await element?.boundingBox()) ?? { x: 0, y: 0 };
  const {
    ratio,
    pageText,
    elements: times,
  } = await page.evaluate(() => ({
    ratio: window.devicePixelRatio,
    pageText: document.body.innerText,
    elements: [...document.querySelectorAll("time")].map((el) => {
      const box = el.getClientRects().length === 0 ? null : el.getBoundingClientRect();
      return {
        dateTime: el.getAttribute("datetime"),
        title: el.getAttribute("title"),
        text: el.innerText.trim(),
        viewport: box && { x: box.x, y: box.y, width: box.width, height: box.height },
      };
    }),
  }));
  const elements = times.map((one) => ({
    ...one,
    image: one.viewport && {
      x: Math.round((one.viewport.x - origin.x) * ratio),
      y: Math.round((one.viewport.y - origin.y) * ratio),
      width: Math.round(one.viewport.width * ratio),
      height: Math.round(one.viewport.height * ratio),
    },
  }));
  const out = join(WORK, "time-elements", `${set}-${id}.json`);
  mkdirSync(dirname(out), { recursive: true });
  await Bun.write(
    out,
    `${JSON.stringify(
      {
        set,
        id,
        seededAt,
        capturedAt,
        elapsedSeconds: (Date.parse(capturedAt) - Date.parse(seededAt)) / 1000,
        devicePixelRatio: ratio,
        origin,
        elements,
        pageText,
      },
      null,
      2
    )}\n`
  );
}

export async function runShotSet<Seeded>(
  harness: Harness,
  browser: Browser,
  set: ShotSet<Seeded>,
  only?: ReadonlySet<string>
): Promise<string[]> {
  if (!set.shots.some((shot) => only === undefined || only.has(shot.id))) return [];
  let last = performance.now();
  const seeded = await withinStepTimeout(
    () => `${set.set}: the reset and seed`,
    harness.reset().then(() => set.seed())
  );
  console.log("census docs seed ms", set.set, performance.now() - last);
  const seededAt = new Date().toISOString();
  const failures: string[] = [];
  for (const shot of set.shots) {
    last = performance.now();
    const mark = (phase: string) => {
      const now = performance.now();
      console.log("census docs shot phase", set.set, shot.id, phase, now - last);
      last = now;
    };
    let doing = "its prepare";
    const capture = async () => {
      await shot.prepare?.(seeded);
      if (only !== undefined && !only.has(shot.id)) return;
      mark("prepare");
      const out = join(SHOTS_ROOT, set.set, `${shot.id}.png`);
      mkdirSync(dirname(out), { recursive: true });
      doing = "opening its page";
      const context = await newViewerContext(browser, harness.baseURL, shot);
      const page = await context.newPage();
      const errors = pageErrors(page);
      try {
        await page.goto(typeof shot.route === "string" ? shot.route : shot.route(seeded));
        mark("context and navigation");
        doing = "its ready";
        await shot.ready(page, seeded);
        mark("ready");
        doing = "its steps";
        await shot.steps?.(page, seeded);
        mark("steps");
        doing = "waiting for the page to settle";
        await waitForSettled(page);
        mark("settle");
        doing = "the screen check and the capture";
        await assertScreenClean(page, errors, [
          ...(set.allowEmpty ?? []),
          ...(shot.allowEmpty ?? []),
        ]);
        mark("screen checks");
        const options = { animations: "disabled", caret: "hide", path: out } as const;
        const element = shot.element?.(page, seeded);
        await (element ?? page).screenshot(options);
        mark("screenshot");
        await recordTimeElements(page, element, set.set, shot.id, seededAt);
        mark("time elements");
        console.log(`${set.set}/${shot.id}: ${relative(REPO, out)}`);
      } catch (error) {
        doing = "keeping what its page showed";
        const failed = join(WORK, "failed-shots", `${set.set}-${shot.id}.png`);
        await page.screenshot({ path: failed }).catch(() => undefined);
        failures.push(
          `${set.set}/${shot.id}: ${error instanceof Error ? error.message : String(error)} ` +
            `(the page as it was: ${relative(REPO, failed)})`
        );
      } finally {
        doing = "closing its page";
        await context.close();
        mark("close");
      }
    };
    await withinStepTimeout(() => `${set.set}/${shot.id}, in ${doing}`, capture());
  }
  return failures;
}
