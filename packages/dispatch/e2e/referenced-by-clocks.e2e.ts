/** The time each step of the click on Referenced by takes on the page's own clock with the
 *  processor slowed, as today's header and the new page's Details draw the list, for a reader who
 *  may read every source and one who may not, and the time the new page takes to name its count.
 *  Each case follows INFRA-1196's R43: the processor slowed by 2 at 1440 px and by 4 at 390 px,
 *  five loads with an empty browser cache, and a bound that the fourth smallest of the five
 *  readings meets. Its rows read the clock, so they run one at a time with the machine to
 *  themselves: in chromium-alone at 1440 px and in iphone-alone at 390 px. What the click reads
 *  and draws is e2e/referenced-by-pages.e2e.ts's.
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

const LOADS = 5;

const JUDGED_LOAD = 4;

const CLOCKS = ["answer-to-rows", "click-to-region", "click-to-send"] as const;

type ClockReadings = Record<(typeof CLOCKS)[number], number>;

const COUNTED_SHOW_MORE = new RegExp(
  `^${CONTROL_LABELS.show_more} \\(\\d+ ${CONTROL_LABELS.show_more_left}\\)$`,
  "u"
);

async function slowTheProcessor(page: Page, testInfo: TestInfo): Promise<void> {
  const cpu = await page.context().newCDPSession(page);
  await cpu.send("Emulation.setCPUThrottlingRate", { rate: widthOf(testInfo) === 390 ? 4 : 2 });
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

async function readThreeClocks(
  page: Page,
  testInfo: TestInfo,
  surface: ListSurface,
  login: Reader,
  what: string
): Promise<ClockReadings> {
  const clocks = await readActClocks(page, what);
  const readings: ClockReadings = {
    "answer-to-rows": clocks.rows - clocks.answered,
    "click-to-region": clocks.region - clocks.click,
    "click-to-send": clocks.sent - clocks.click,
  };
  const said = `REFERENCED-BY-CLOCKS ${surface} ${widthOf(testInfo)} ${login} ${CLOCKS.map(
    (clock) => `${clock} ${readings[clock].toFixed(1)}`
  ).join(" ")}`;
  console.log(said);
  testInfo.annotations.push({ description: said, type: "act-clocks" });
  return readings;
}

async function clockOneLoad(
  browser: Browser,
  testInfo: TestInfo,
  seeded: ReferencedBySeed,
  surface: ListSurface,
  login: Reader,
  what: string
): Promise<ClockReadings> {
  const context = await asUser(browser, login);
  try {
    const page = await context.newPage();
    await page.setViewportSize(viewportAt(widthOf(testInfo)));
    await slowTheProcessor(page, testInfo);
    await installActClocks(page, PAGE_ROUTE);
    const control = await listControl(page, seeded, surface);
    await armActClocks(
      page,
      LIST_PANELS[surface],
      surface === "details" ? COUNTED_SHOW_MORE : undefined
    );
    await control.click();
    const readings = await readThreeClocks(page, testInfo, surface, login, what);
    if (surface === "details") await noteCountTime(page, testInfo, login, what);
    return readings;
  } finally {
    await context.close();
  }
}

async function holdThreeClocks(
  browser: Browser,
  testInfo: TestInfo,
  seeded: ReferencedBySeed,
  surface: ListSurface,
  login: Reader
): Promise<void> {
  const what = `${surface}'s list as ${login} at ${widthOf(testInfo)} px`;
  const loads: ClockReadings[] = [];
  for (let load = 1; load <= LOADS; load++) {
    loads.push(
      await clockOneLoad(browser, testInfo, seeded, surface, login, `${what}, load ${load}`)
    );
  }
  for (const clock of CLOCKS) {
    const taken = loads.map((readings) => readings[clock]).sort((a, b) => a - b);
    const said = taken.map((ms) => ms.toFixed(1)).join(", ");
    expect
      .soft(
        taken[JUDGED_LOAD - 1],
        `${what}: the fourth smallest ${clock} of ${said} ms is past ${CLOCK_LIMIT_MS} ms`
      )
      .toBeLessThanOrEqual(CLOCK_LIMIT_MS);
  }
}

// SLOW(>=2s): fifty links seeded, then two readers each load the issue five times on a slowed
// processor.
test("today's header holds the three clocks of INFRA-1196's R43 on the click on Referenced by", async ({
  browser,
}, testInfo) => {
  test.setTimeout(180_000);
  const seeded = await seedReferencedBy();
  for (const login of READERS) await holdThreeClocks(browser, testInfo, seeded, "header", login);
});

// SLOW(>=2s): fifty links seeded, then two readers each load the issue five times on a slowed
// processor.
test("the new page's References holds the three clocks of INFRA-1196's R43 on the click on Referenced by", async ({
  browser,
}, testInfo) => {
  test.setTimeout(180_000);
  const seeded = await seedReferencedBy();
  for (const login of READERS) await holdThreeClocks(browser, testInfo, seeded, "details", login);
});
