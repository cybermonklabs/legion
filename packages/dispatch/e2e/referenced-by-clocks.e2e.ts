/** The time each step of the click on Referenced by takes on the page's own clock with the
 *  processor slowed four times, as today's header and the new page's Details draw the list, for a
 *  reader who may read every source and one who may not, and the time the new page takes to name
 *  its count. Its rows read the clock, so they run one at a time with the machine to themselves:
 *  in chromium-alone at 1440 px and in iphone-alone at 390 px. What the click reads and draws is
 *  e2e/referenced-by-pages.e2e.ts's.
 *
 *  @stack real The clocks read the real server's answers to the first page's read and to the
 *  count's reaching the page. */

import { CONTROL_LABELS } from "../web/src/features/issue-page/page-words";
import { armActClocks, installActClocks, readActClocks, readCountTime } from "./act-clocks";
import { viewportAt } from "./issue-page";
import {
  LIST_PANELS,
  type ListSurface,
  listControl,
  PAGE_ROUTE,
  READERS,
  type Reader,
  type ReferencedBySeed,
  seedReferencedBy,
  widthOf,
} from "./referenced-by-seed";
import { type Browser, expect, type Page, type TestInfo, test } from "./test";
import { asUser } from "./users";

const CLOCK_LIMIT_MS = 200;

const COUNTED_SHOW_MORE = new RegExp(
  `^${CONTROL_LABELS.show_more} \\(\\d+ ${CONTROL_LABELS.show_more_left}\\)$`,
  "u"
);

async function slowTheProcessor(page: Page): Promise<() => Promise<void>> {
  const cpu = await page.context().newCDPSession(page);
  await cpu.send("Emulation.setCPUThrottlingRate", { rate: 4 });
  return async () => {
    await cpu.send("Emulation.setCPUThrottlingRate", { rate: 1 });
    await cpu.detach();
  };
}

async function slowedPage(
  browser: Browser,
  testInfo: TestInfo,
  login: Reader
): Promise<{
  page: Page;
  close: () => Promise<void>;
}> {
  const context = await asUser(browser, login);
  try {
    const page = await context.newPage();
    await page.setViewportSize(viewportAt(widthOf(testInfo)));
    const restore = await slowTheProcessor(page);
    return {
      close: async () => {
        try {
          await restore();
        } catch {
        } finally {
          await context.close();
        }
      },
      page,
    };
  } catch (error) {
    await context.close();
    throw error;
  }
}

async function noteCountTime(
  page: Page,
  testInfo: TestInfo,
  login: Reader,
  what: string
): Promise<void> {
  const counted = await readCountTime(page, what);
  const said = `REFERENCED-BY-COUNT-TIME details ${widthOf(testInfo)} ${Math.round(counted)}`;
  console.log(`${said} ${login}`);
  testInfo.annotations.push({ description: `${said} ${login}`, type: "count-time" });
}

async function holdThreeClocks(
  page: Page,
  testInfo: TestInfo,
  surface: ListSurface,
  login: Reader,
  what: string
): Promise<void> {
  const clocks = await readActClocks(page, what);
  const readings = {
    "answer-to-rows": clocks.rows - clocks.answered,
    "click-to-region": clocks.region - clocks.click,
    "click-to-send": clocks.sent - clocks.click,
  };
  const width = widthOf(testInfo);
  const said = `REFERENCED-BY-CLOCKS ${surface} ${width} ${login} ${Object.entries(readings)
    .map(([name, ms]) => `${name} ${ms.toFixed(1)}`)
    .join(" ")}`;
  console.log(said);
  testInfo.annotations.push({ description: said, type: "act-clocks" });
  for (const [name, ms] of Object.entries(readings)) {
    expect
      .soft(ms, `${what}: ${name} took ${ms.toFixed(1)} ms, past ${CLOCK_LIMIT_MS} ms`)
      .toBeLessThanOrEqual(CLOCK_LIMIT_MS);
  }
}

async function clockTheClick(
  browser: Browser,
  testInfo: TestInfo,
  seeded: ReferencedBySeed,
  surface: ListSurface,
  login: Reader
): Promise<void> {
  const what = `${surface}'s list as ${login} at ${widthOf(testInfo)} px`;
  const { close, page } = await slowedPage(browser, testInfo, login);
  try {
    await installActClocks(page, PAGE_ROUTE);
    const control = await listControl(page, seeded, surface);
    await armActClocks(
      page,
      LIST_PANELS[surface],
      surface === "details" ? COUNTED_SHOW_MORE : undefined
    );
    await control.click();
    await holdThreeClocks(page, testInfo, surface, login, what);
    if (surface === "details") await noteCountTime(page, testInfo, login, what);
  } finally {
    await close();
  }
}

// SLOW(>=2s): fifty links seeded, then two readers each load the issue on a slowed processor.
test("today's header holds the three clocks of INFRA-1196's R43 on the click on Referenced by", async ({
  browser,
}, testInfo) => {
  test.setTimeout(60_000);
  const seeded = await seedReferencedBy();
  for (const login of READERS) await clockTheClick(browser, testInfo, seeded, "header", login);
});

// SLOW(>=2s): fifty links seeded, then two readers each load the issue on a slowed processor.
test("the new page's References holds the three clocks of INFRA-1196's R43 on the click on Referenced by", async ({
  browser,
}, testInfo) => {
  test.setTimeout(60_000);
  const seeded = await seedReferencedBy();
  for (const login of READERS) await clockTheClick(browser, testInfo, seeded, "details", login);
});
