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

/** How this run takes its shots, as docs/site/BUILD.bazel sets it for its two targets:
 *  - `check` (//docs/site:screenshots): each page's clock is fixed at the instant its page opens,
 *    so nothing a shot's checks read off the clock moves while they run; no time elements are
 *    written, and the images stay in the test's copy.
 *  - `publish` (//docs/site:screenshots_publish): the page's own clock, with each image and its
 *    time elements under the test's undeclared outputs, which docs-site.yaml publishes.
 *  - unset: a run by hand, on the page's own clock, into this checkout's public/media. */
const MODE = process.env.DOCS_SHOTS_MODE;
if (MODE !== undefined && MODE !== "check" && MODE !== "publish") {
  throw new Error(`DOCS_SHOTS_MODE is ${MODE}: check, publish or unset`);
}
const OUTPUTS = process.env.TEST_UNDECLARED_OUTPUTS_DIR;
if (MODE === "publish" && OUTPUTS === undefined) {
  throw new Error("DOCS_SHOTS_MODE=publish writes under TEST_UNDECLARED_OUTPUTS_DIR, which is unset");
}

/** Every set writes `<SHOTS_ROOT>/<set>/<id>.png`, which the site serves at
 *  `/legion/media/<set>/<id>.png`: the checkout's public/media, gitignored, or a publication's
 *  outputs. */
export const SHOTS_ROOT =
  MODE === "publish" && OUTPUTS !== undefined
    ? join(OUTPUTS, "media")
    : join(REPO, "docs/site/public/media");

export interface Shot<Seeded> {
  readonly id: string;
  readonly alt: string;
  readonly route: string | ((seeded: Seeded) => string);
  readonly viewport: Viewport;
  /** Overrides the desktop viewport's 1440x900 (CSS pixels), for a shot of what a window of
   *  another width shows. A phone is always the iPhone 13 profile. */
  readonly size?: { readonly width: number; readonly height: number };
  /** Server-side writes that bring the seeded data to the state this shot shows, before the page
   *  opens. Shots run in the order declared, so a set can follow one record through a journey. */
  readonly prepare?: (seeded: Seeded) => Promise<void>;
  readonly theme: Theme;
  readonly ready: (page: Page, seeded: Seeded) => Promise<void>;
  readonly steps?: (page: Page, seeded: Seeded) => Promise<void>;
  readonly element?: (page: Page, seeded: Seeded) => Locator;
  /** Empty states, by `aria-label`, this shot may show; any other one fails it. */
  readonly allowEmpty?: readonly string[];
}

export interface ShotSet<Seeded> {
  readonly set: string;
  readonly seed: () => Promise<Seeded>;
  readonly shots: readonly Shot<Seeded>[];
  readonly allowEmpty?: readonly string[];
}

/** Every `<time>` the page shows when a shot is taken, written beside nothing the site serves:
 *  `<WORK>/time-elements/<set>-<id>.json`, which `docs-site.yaml` uploads with the shots. A check
 *  (DOCS_SHOTS_MODE=check) writes none: its page's clock is fixed, and no image of it is kept.
 *
 *  The pages' images are made rather than committed, so the only way to ask whether two builds
 *  render them the same is to compare two runs' images; and the dashboard draws its times as
 *  relative labels from the clock over rows seeded at run time, so two runs of one commit differ
 *  wherever a label crossed a rounding boundary between them. That is what this file tells apart
 *  from a difference in shape at identical text, which is what a changed font looks like: a
 *  region that moved is the clock only where it lies inside one of these boxes AND that
 *  element's text differs between the two runs. Reading the pixels cannot show the second half.
 *
 *  Each box is given twice: `viewport`, as Playwright reports it in CSS pixels, and `image`, the
 *  same box in the pixels of the PNG this shot wrote — scaled by the device pixel ratio and, for
 *  a shot of one element, with that element's own origin taken off, so a reader compares it with
 *  a difference box without doing arithmetic. */
async function recordTimeElements(
  page: Page,
  element: Locator | undefined,
  set: string,
  id: string,
  seededAt: string
): Promise<void> {
  const capturedAt = new Date().toISOString();
  const origin = (await element?.boundingBox()) ?? { x: 0, y: 0 };
  // One `evaluate`, and not a locator call per attribute, because this reading has to be a
  // snapshot: the page goes on deriving its relative labels from the clock after the screenshot
  // is written, so a scan spread over one round trip per attribute could record text the PNG
  // does not hold, which is the one thing the file exists to be right about. An `evaluate` runs
  // as a single JS task, so no text, box or node identity moves inside it.
  const {
    ratio,
    pageText,
    elements: times,
  } = await page.evaluate(() => ({
    ratio: window.devicePixelRatio,
    // Every word the page showed, beside the time elements, because a `<time>` is not the only
    // thing on these pages a run can render differently: a pair of runs of one commit was
    // measured differing in five images whose every `<time>` carried the same text, three of
    // them on pages holding no `<time>` at all (runs 42405578277 attempts 1 and 2). With this,
    // a reader of two runs can say whether a difference is text that moved or the same text
    // drawn differently, and only the second is what a changed font looks like.
    pageText: document.body.innerText,
    // `getBoundingClientRect()` answers a zero box for an element with no box at all, where
    // Playwright's own `boundingBox()` answers null; `getClientRects()` is what tells the two
    // apart, and a reader of this file needs that difference kept. `querySelectorAll` sees the
    // main frame alone, which is every frame a locator saw here too.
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
  const seeded = await withinStepTimeout(
    () => `${set.set}: the reset and seed`,
    harness.reset().then(() => set.seed())
  );
  // When this set's rows were written, which with each shot's own capture instant is the
  // elapsed time every relative label on the page is a function of. Both go into the
  // time-element file below, so the arithmetic reads one file and no log.
  const seededAt = new Date().toISOString();
  const failures: string[] = [];
  for (const shot of set.shots) {
    let doing = "its prepare";
    const capture = async () => {
      await shot.prepare?.(seeded);
      if (only !== undefined && !only.has(shot.id)) return;
      const out = join(SHOTS_ROOT, set.set, `${shot.id}.png`);
      mkdirSync(dirname(out), { recursive: true });
      doing = "opening its page";
      const context = await newViewerContext(browser, harness.baseURL, shot);
      // Date.now and new Date() answer this instant on every page of the context, and the timers
      // run on, so the polls and sockets the page needs still run.
      if (MODE === "check") await context.clock.setFixedTime(new Date());
      const page = await context.newPage();
      const errors = pageErrors(page);
      try {
        await page.goto(typeof shot.route === "string" ? shot.route : shot.route(seeded));
        doing = "its ready";
        await shot.ready(page, seeded);
        doing = "its steps";
        await shot.steps?.(page, seeded);
        doing = "waiting for the page to settle";
        await waitForSettled(page);
        doing = "the screen check and the capture";
        await assertScreenClean(page, errors, [
          ...(set.allowEmpty ?? []),
          ...(shot.allowEmpty ?? []),
        ]);
        const options = { animations: "disabled", caret: "hide", path: out } as const;
        const element = shot.element?.(page, seeded);
        await (element ?? page).screenshot(options);
        if (MODE !== "check") {
          await recordTimeElements(page, element, set.set, shot.id, seededAt);
        }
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
      }
    };
    await withinStepTimeout(() => `${set.set}/${shot.id}, in ${doing}`, capture());
  }
  return failures;
}
