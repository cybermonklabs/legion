/** @stack real INFRA-1196's c-load-time on the one issue page, signed in as the person, on a seed
 *  of INFRA-1196's shape, at 1440 by 900 px with the processor slowed by 2 (chromium-load) and at
 *  390 px slowed by 4 (iphone-load): each view's first screen and largest paint by 2,500 ms, each
 *  act's first frame by 200 ms, a layout shift of at most 0.1 with the header's and the view row's
 *  boxes kept, and every word of every row in the document; each bound holds on the fourth
 *  smallest of five loads */

import { setTimeout as sleep } from "node:timers/promises";

import type { Browser, Page, Request } from "@playwright/test";
import {
  type ActCondition,
  type ActReading,
  installLoadProbe,
  type LoadReading,
  WORD_PATTERN,
} from "./issue-page-load-probe";
import { loadSeed } from "./issue-page-load-seed";
import { withIssuePage } from "./issue-page-option";
import { expect, test } from "./test";
import { signIn } from "./users";

const LOADS = 5;
const FIRST_SCREEN_MS = 2_500;
const ACT_MS = 200;
const SHIFT = 0.1;
const QUIET_MS = 1_000;
const LOAD_CAP_MS = 20_000;
const ACT_CAP_MS = 5_000;
const FONT_HELD_MS = 3_000;

const SLOWED: Readonly<Record<string, number>> = { "chromium-load": 2, "iphone-load": 4 };

interface View {
  readonly name: string;
  readonly tab: string;
  readonly words: readonly string[];
}

const VIEWS: readonly View[] = [
  { name: "Dashboard", tab: "dashboard", words: [] },
  {
    name: "Conversation",
    tab: "conversation",
    words: ["post", "reply", "ask", "answer", "requirement", "check", "ontext"],
  },
  { name: "Spec", tab: "spec", words: ["requirement"] },
  { name: "Verification", tab: "verification", words: ["requirement", "check"] },
  { name: "Decisions", tab: "decisions", words: ["answer"] },
  { name: "Plan", tab: "plan", words: ["task"] },
  { name: "Threads", tab: "threads", words: [] },
  { name: "Artifacts", tab: "artifacts", words: [] },
];

function fourthSmallest(readings: readonly number[]): number {
  const sorted = [...readings].sort((a, b) => a - b);
  return sorted[3] ?? Number.POSITIVE_INFINITY;
}

function shown(readings: readonly (number | null)[]): string {
  return readings.map((reading) => (reading === null ? "none" : Math.round(reading))).join(" ");
}

function slowedBy(): number {
  const rate = SLOWED[test.info().project.name];
  if (rate === undefined) {
    throw new Error(
      `run this file under --project=chromium-load or --project=iphone-load, not ${test.info().project.name}`
    );
  }
  return rate;
}

function heldLong(request: Request): boolean {
  const type = request.resourceType();
  const path = new URL(request.url()).pathname;
  return type === "websocket" || type === "eventsource" || path.endsWith("/stream");
}

interface Opened {
  readonly page: Page;
  readonly words: Set<string>;
  readonly ended: () => Promise<void>;
  readonly close: () => Promise<void>;
}

async function open(
  browser: Browser,
  path: string,
  { holdFont = false, width }: { holdFont?: boolean; width?: number } = {}
): Promise<Opened> {
  const context = await browser.newContext(
    width === undefined ? {} : { viewport: { height: 900, width } }
  );
  await signIn(context, "alice", { conversation: "rule" });
  await withIssuePage(context, "alice");
  await context.addInitScript(installLoadProbe);
  const page = await context.newPage();
  if (holdFont) {
    await page.route(/\.(?:woff2?|ttf|otf)(?:\?|$)/, async (route) => {
      await sleep(FONT_HELD_MS);
      await route.continue();
    });
  }
  const inFlight = new Set<Request>();
  let lastActivity = Date.now();
  const words = new Set<string>();
  const pattern = new RegExp(WORD_PATTERN, "g");
  page.on("request", (request) => {
    if (heldLong(request)) return;
    inFlight.add(request);
    lastActivity = Date.now();
  });
  const settled = (request: Request) => {
    if (!inFlight.delete(request)) return;
    lastActivity = Date.now();
  };
  page.on("requestfinished", (request) => {
    settled(request);
    if (!new URL(request.url()).pathname.startsWith("/api/")) return;
    request
      .response()
      .then((response) => response?.text())
      .then((body) => {
        for (const word of body?.match(pattern) ?? []) words.add(word);
      })
      .catch(() => undefined);
  });
  page.on("requestfailed", settled);
  const cdp = await context.newCDPSession(page);
  await cdp.send("Emulation.setCPUThrottlingRate", { rate: slowedBy() });
  await page.goto(path, { waitUntil: "commit" });
  const ended = async () => {
    const started = Date.now();
    for (;;) {
      const quiet = await page.evaluate(() => window.__loadProbe.quiet());
      if (
        inFlight.size === 0 &&
        Date.now() - lastActivity >= QUIET_MS &&
        quiet.now - quiet.quietSince >= QUIET_MS
      ) {
        return;
      }
      if (Date.now() - started > LOAD_CAP_MS) {
        throw new Error(
          `${path} did not end its load in ${LOAD_CAP_MS} ms: in flight ${[...inFlight].map((request) => new URL(request.url()).pathname).join(", ")}`
        );
      }
      await page.waitForTimeout(100);
    }
  };
  return { close: () => context.close(), ended, page, words };
}

async function loadOnce(
  browser: Browser,
  path: string,
  view: View,
  options: { holdFont?: boolean } = {}
): Promise<{ reading: LoadReading; missing: readonly string[] }> {
  const opened = await open(browser, path, options);
  try {
    await opened.ended();
    const reading = await opened.page.evaluate(
      ({ tab, pattern }) => window.__loadProbe.read(tab, pattern),
      { pattern: WORD_PATTERN, tab: view.tab }
    );
    const drawn = new Set([...reading.words, ...reading.hiddenWords]);
    const held = [...opened.words].filter((word) =>
      view.words.some((kind) => word.startsWith(kind) && /^[a-z]+\d{3}word$/.test(word))
    );
    const missing = held.filter((word) => !drawn.has(word) || reading.hiddenWords.includes(word));
    return { missing, reading };
  } finally {
    await opened.close();
  }
}

function issuePath(key: string, view: View): string {
  return `/issues/${key}/${view.tab}`;
}

test.describe("the one issue page's load time", () => {
  test.use({ seededByBlock: true });

  for (const view of VIEWS) {
    // SLOW(>=2s): five cold loads of the view, each waiting for the load's quiet second.
    test(`${view.name} on its own address: first screen and largest paint by 2,500 ms, a layout shift of at most 0.1 with the header's and the view row's boxes kept, and every word of its rows in the document @views`, async ({
      browser,
      blockState,
    }) => {
      test.setTimeout(LOADS * (LOAD_CAP_MS + 5_000));
      const { key } = await blockState(loadSeed);
      const loads: { reading: LoadReading; missing: readonly string[] }[] = [];
      for (let load = 0; load < LOADS; load += 1) {
        loads.push(await loadOnce(browser, issuePath(key, view), view));
      }
      const readings = loads.map((load) => load.reading);
      const width = test.info().project.name;
      console.log(
        `load view=${view.name} project=${width} first_screen=[${shown(readings.map((one) => one.firstScreen))}] lcp=[${shown(readings.map((one) => one.lcp))}] cls=[${readings.map((one) => one.cls.toFixed(3)).join(" ")}] moved=[${readings.map((one) => one.moved.length + one.rowsMoved.length).join(" ")}] missing_words=[${loads.map((load) => load.missing.length).join(" ")}] focus_in_sight=[${readings.map((one) => one.focusInSight).join(" ")}]`
      );
      for (const [index, reading] of readings.entries()) {
        console.log(
          `load view=${view.name} project=${width} load=${index + 1} frames=${JSON.stringify(reading.frames)} last_painted=${reading.lastPainted} lcp_element=${reading.lcpElement} shifts=${JSON.stringify(reading.shifts.slice(0, 4))} scrolls=${JSON.stringify(reading.scrolls)} reads=${JSON.stringify(index === 0 ? reading.reads : [])} long=${JSON.stringify(reading.longTasks)} paints=${JSON.stringify(reading.paints)} moved=${JSON.stringify([...reading.moved, ...reading.rowsMoved].slice(0, 6))} missing=${JSON.stringify(loads[index]?.missing.slice(0, 6))}`
        );
      }
      const soft = expect.soft;
      soft(
        fourthSmallest(readings.map((one) => one.firstScreen ?? Number.POSITIVE_INFINITY)),
        `${view.name}: the first screen's rows, painted at ${shown(readings.map((one) => one.firstScreen))} ms`
      ).toBeLessThanOrEqual(FIRST_SCREEN_MS);
      soft(
        fourthSmallest(readings.map((one) => one.lcp ?? Number.POSITIVE_INFINITY)),
        `${view.name}: the largest contentful paint, at ${shown(readings.map((one) => one.lcp))} ms`
      ).toBeLessThanOrEqual(FIRST_SCREEN_MS);
      soft(
        fourthSmallest(readings.map((one) => one.cls)),
        `${view.name}: the layout shift, ${readings.map((one) => one.cls.toFixed(3)).join(" ")}`
      ).toBeLessThanOrEqual(SHIFT);
      soft(
        fourthSmallest(readings.map((one) => one.moved.length)),
        `${view.name}: header and view row controls that moved: ${JSON.stringify(readings.map((one) => one.moved))}`
      ).toBe(0);
      soft(
        fourthSmallest(readings.map((one) => one.rowsMoved.length)),
        `${view.name}: rows in sight at the first drawing that moved: ${JSON.stringify(readings.map((one) => one.rowsMoved.slice(0, 4)))}`
      ).toBe(0);
      soft(
        fourthSmallest(loads.map((load) => load.missing.length)),
        `${view.name}: words of rows the page holds that are not in the document: ${JSON.stringify(loads.map((load) => load.missing.slice(0, 6)))}`
      ).toBe(0);
      if (view.tab === "conversation") {
        soft(
          readings.filter((one) => one.focusInSight === true).length,
          `${view.name}: the first focus row is in sight at the first drawing of the rows: ${readings.map((one) => one.focusInSight).join(" ")}`
        ).toBeGreaterThanOrEqual(LOADS - 1);
      }
    });
  }

  // SLOW(>=2s): three cold loads of Spec and of Dashboard on an issue with nothing to count.
  test("an issue with nothing to count keeps a layout shift of at most 0.1 on Spec and Dashboard @quiet", async ({
    browser,
    blockState,
  }) => {
    test.setTimeout(8 * (LOAD_CAP_MS + 5_000));
    const { quietKey } = await blockState(loadSeed);
    for (const view of VIEWS.filter((one) => one.tab === "spec" || one.tab === "dashboard")) {
      const readings: LoadReading[] = [];
      for (let load = 0; load < 3; load += 1) {
        readings.push((await loadOnce(browser, issuePath(quietKey, view), view)).reading);
      }
      console.log(
        `load view=${view.name} issue=quiet project=${test.info().project.name} cls=[${readings.map((one) => one.cls.toFixed(3)).join(" ")}] shifts=${JSON.stringify(readings.map((one) => one.shifts.slice(0, 4)))}`
      );
      expect
        .soft(
          [...readings.map((one) => one.cls)].sort((a, b) => a - b)[1],
          `${view.name} of the quiet issue: ${readings.map((one) => one.cls.toFixed(3)).join(" ")}`
        )
        .toBeLessThanOrEqual(SHIFT);
    }
  });

  // SLOW(>=2s): five cold loads of Conversation with the typeface held back 3 s.
  test("Conversation with the typeface held back for 3 s keeps a layout shift of at most 0.1 @typeface", async ({
    browser,
    blockState,
  }) => {
    test.setTimeout(LOADS * (LOAD_CAP_MS + 5_000));
    const { key } = await blockState(loadSeed);
    const view = VIEWS[1] as View;
    const readings: LoadReading[] = [];
    for (let load = 0; load < LOADS; load += 1) {
      readings.push(
        (await loadOnce(browser, issuePath(key, view), view, { holdFont: true })).reading
      );
    }
    console.log(
      `load view=Conversation typeface=held project=${test.info().project.name} cls=[${readings.map((one) => one.cls.toFixed(3)).join(" ")}] shifts=${JSON.stringify(readings.map((one) => one.shifts.slice(0, 3)))}`
    );
    expect(
      fourthSmallest(readings.map((one) => one.cls)),
      `the layout shift with the typeface held: ${readings.map((one) => one.cls.toFixed(3)).join(" ")}`
    ).toBeLessThanOrEqual(SHIFT);
  });

  // SLOW(>=2s): five loads, each pressing every view control from the view row's first drawing on.
  test("each act draws its first frame by 200 ms, from the view row's first drawing on, and no event or long task takes more than 200 ms @acts", async ({
    browser,
    blockState,
  }) => {
    test.setTimeout(LOADS * 60_000);
    const { key } = await blockState(loadSeed);
    const times = new Map<string, number[]>();
    const longest: number[] = [];
    const taken = (name: string, reading: ActReading) => {
      const { at, firstRead, lastAnswer, press, shownAt } = reading;
      if (at === null || press === null) {
        times.set(name, [...(times.get(name) ?? []), Number.POSITIVE_INFINITY]);
        console.log(`act ${name}: no frame showed its result (press ${press})`);
        return;
      }
      const total = at - press;
      const threeTimes =
        firstRead !== null && lastAnswer !== null && shownAt !== null
          ? Math.max(shownAt - press, firstRead - press, at - lastAnswer)
          : undefined;
      times.set(name, [...(times.get(name) ?? []), threeTimes ?? total]);
      console.log(
        `act ${name}: ${Math.round(total)} ms${threeTimes === undefined ? "" : ` (needs a read: shown ${Math.round((shownAt ?? press) - press)}, read sent ${Math.round((firstRead ?? press) - press)}, drawn ${Math.round(at - (lastAnswer ?? at))} after its answer)`}`
      );
    };
    const phone = (test.info().project.use.viewport?.width ?? 1440) < 1025;
    for (let load = 0; load < LOADS; load += 1) {
      const opened = await open(browser, `/issues/${key}/conversation`);
      const { page } = opened;
      try {
        const measure = async (name: string, condition: ActCondition, act: () => Promise<void>) => {
          await page.evaluate((watched) => window.__loadProbe.watch(watched), condition);
          await act();
          await expect
            .poll(() => page.evaluate(() => window.__loadProbe.act().at), { timeout: ACT_CAP_MS })
            .not.toBeNull()
            .catch(() => undefined);
          taken(name, await page.evaluate(() => window.__loadProbe.act()));
        };
        const tabs = page.getByTestId("issue-tabs");
        await expect(tabs).toBeVisible({ timeout: LOAD_CAP_MS });
        for (const view of [...VIEWS.slice(2), VIEWS[0] as View, VIEWS[1] as View]) {
          const name = new RegExp(`^${view.name}(?:\\s*\\d+)?$`);
          await measure(`press ${view.name}`, { kind: "view", tab: view.tab }, async () => {
            if (phone) {
              await tabs.locator("[data-tabs-menu]").click();
              await page.getByRole("menuitemradio", { name }).click();
            } else {
              await tabs.getByRole("tab", { name }).click();
            }
          });
        }
        await opened.ended();
        const parent = await page.evaluate(() => {
          const rows = [...document.querySelectorAll('[role="treeitem"][aria-expanded="true"]')];
          const inSight = rows.find((row) => {
            const rect = row.getBoundingClientRect();
            return rect.top > innerHeight / 4 && rect.bottom < innerHeight;
          });
          if (inSight === undefined) return null;
          const id = inSight.getAttribute("data-tree-row") ?? "";
          const children = [
            ...document.querySelectorAll(`[role="treeitem"][data-tree-parent="${CSS.escape(id)}"]`),
          ].map((row) => row.getAttribute("data-tree-row") ?? "");
          return { children, id };
        });
        if (parent === null || parent.children.length === 0) {
          throw new Error("no row with children stands in sight to fold");
        }
        await page.locator(`[data-tree-row="${parent.id}"]`).evaluate((row: HTMLElement) => {
          row.focus();
        });
        await measure("fold", { kind: "folded", rows: parent.children }, () =>
          page.keyboard.press("o")
        );
        await measure("unfold", { kind: "unfolded", rows: parent.children }, () =>
          page.keyboard.press("o")
        );
        const next = parent.children[0] ?? "";
        await measure("j", { kind: "selected", row: next }, () => page.keyboard.press("j"));
        await measure("k", { kind: "selected", row: parent.id }, () => page.keyboard.press("k"));
        if (phone) {
          await measure("Details", { kind: "details" }, () =>
            page.getByTestId("issue-details-control").click()
          );
        } else {
          await measure("Keys", { kind: "dialog" }, () =>
            tabs.getByRole("button", { exact: true, name: "Keys" }).click()
          );
        }
        const reading = await page.evaluate(
          ({ pattern }) => window.__loadProbe.read("conversation", pattern),
          { pattern: WORD_PATTERN }
        );
        longest.push(Math.max(reading.longestEvent, reading.longAfterViewRow));
        console.log(
          `act load=${load + 1} longest_event=${Math.round(reading.longestEvent)} longest_task_after_view_row=${Math.round(reading.longAfterViewRow)}`
        );
      } finally {
        await opened.close();
      }
    }
    for (const [name, readings] of times) {
      console.log(`act ${name} project=${test.info().project.name} ms=[${shown(readings)}]`);
      expect
        .soft(fourthSmallest(readings), `${name}: ${shown(readings)} ms`)
        .toBeLessThanOrEqual(ACT_MS);
    }
    expect
      .soft(fourthSmallest(longest), `the longest event or task per load: ${shown(longest)} ms`)
      .toBeLessThanOrEqual(ACT_MS);
  });

  // SLOW(>=2s): three widths of the row, then two pictures of it at 1440 px, each after its load's quiet second.
  test("the view row stands in one line with every tab whole at 1025, 1100 and 1280 px, and is pictured at 1440 px with counts and with none @room", async ({
    browser,
    blockState,
  }) => {
    test.skip(test.info().project.name !== "chromium-load", "the row's widths are desktop widths");
    test.setTimeout(5 * (LOAD_CAP_MS + 5_000));
    const { key, quietKey } = await blockState(loadSeed);
    for (const width of [1025, 1100, 1280]) {
      const opened = await open(browser, `/issues/${key}/conversation`, { width });
      try {
        await opened.ended();
        const row = await opened.page.evaluate(() =>
          [...document.querySelectorAll('[data-testid="issue-tabs"] [role="tab"]')].map((tab) => ({
            cut: tab.scrollWidth > tab.clientWidth + 1,
            name: (tab.textContent ?? "").trim(),
            off:
              tab.closest("[inert]") !== null || !tab.checkVisibility({ visibilityProperty: true }),
            place: Math.round(
              tab.querySelector("[data-count-room], [data-tab-count]")?.getBoundingClientRect()
                .width ?? 0
            ),
            right: Math.round(tab.getBoundingClientRect().right),
            top: Math.round(tab.getBoundingClientRect().top),
            width: Math.round(tab.getBoundingClientRect().width),
          }))
        );
        const more = await opened.page
          .getByTestId("issue-tabs")
          .locator("[data-tabs-menu]")
          .isVisible();
        const fit = await opened.page.evaluate(() => {
          const list = document.querySelector('[data-testid="issue-tabs"] [role="tablist"]');
          const box = list?.parentElement;
          const gap = list === null ? 0 : Number.parseFloat(getComputedStyle(list).columnGap) || 0;
          const tabs = list === null ? [] : [...list.querySelectorAll('[role="tab"]')];
          const needed = tabs.reduce((sum, tab) => sum + tab.getBoundingClientRect().width, 0);
          return {
            box: Math.round(box?.getBoundingClientRect().width ?? 0),
            list: Math.round(list?.getBoundingClientRect().width ?? 0),
            needed: Math.round(needed + gap * Math.max(tabs.length - 1, 0)),
          };
        });
        console.log(
          `room width=${width} more=${more} fit=${JSON.stringify(fit)} tabs=${JSON.stringify(row)}`
        );
        expect.soft(more, `at ${width} px the row draws no More menu`).toBe(false);
        expect
          .soft(
            row.filter((tab) => tab.off).map((tab) => tab.name),
            `at ${width} px every tab stands in the row`
          )
          .toEqual([]);
        expect
          .soft(
            new Set(row.map((tab) => tab.top)).size,
            `at ${width} px the tabs stand in one line`
          )
          .toBe(1);
        expect
          .soft(
            row.filter((tab) => tab.cut).map((tab) => tab.name),
            `at ${width} px no tab's name is cut`
          )
          .toEqual([]);
      } finally {
        await opened.close();
      }
    }
    for (const [name, issue] of [
      ["counts", key],
      ["no-counts", quietKey],
    ] as const) {
      const opened = await open(browser, `/issues/${issue}/dashboard`, { width: 1440 });
      try {
        await opened.ended();
        await opened.page.evaluate(() => window.scrollTo(0, 0));
        const band = await opened.page.getByTestId("issue-tabs").boundingBox();
        const picture = await opened.page.screenshot({
          clip: { height: (band?.y ?? 0) + (band?.height ?? 48) + 16, width: 1440, x: 0, y: 0 },
        });
        await test.info().attach(`row-${name}.png`, { body: picture, contentType: "image/png" });
        console.log(`png row-${name} ${picture.toString("base64")}`);
      } finally {
        await opened.close();
      }
    }
  });
});
