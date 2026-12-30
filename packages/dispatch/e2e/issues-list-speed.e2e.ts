/** @stack real list pages, response timings, and live events from the seeded server */
import { setTimeout as sleep } from "node:timers/promises";

import {
  appDuration,
  BOUNDS,
  defaultListAddress,
  expectIsolatedSpeedRun,
  expectSpeedPopulation,
  FIRST_ROW_WAIT_MS,
  HOURS,
  type ListAddress,
  type ListKey,
  listName,
  listOfUrl,
  LOADS,
  type MeasuredPage,
  measuredPages,
  nearestRank,
  p75,
  type PagePosition,
  pageReadingProblem,
  READS,
  readerContext,
  readInput,
  readListPage,
  readSpeedPopulation,
  requireSpeedBaseline,
  sampleListPositions,
  sampleVisits,
  SCROLL_ROWS,
  seedCounts,
  seededSpeedTest as test,
  seedShape,
  type ShapeCounts,
  shapeCounts,
  type SpeedControl,
  speedHead,
  speedLists,
  SpeedLog,
  type SpeedPopulation,
  speedRuns,
  speedSeedReceipt,
  type Visit,
  underR2,
  WIDTHS,
  type Width,
  workMode,
} from "./issues-list-speed";
import {
  compareWork,
  expectWorkReading,
  expectWorkSamples,
  holdNextListRead,
  installProbes,
  type LoadReading,
  measureLoad,
  measureScrollWork,
  observeLiveEvents,
  type Presses,
  type PressReading,
  pressAfterLoad,
  watchSpeedEvents,
  type Work,
} from "./issues-list-speed-page";
import { expectLoggedEventRate, startLiveWriter } from "./issues-list-writer";
import { type Browser, type BrowserContext, expect, type Page, type TestInfo } from "./test";

const READ_PAGE = "/favicon.svg";


const VIEW_HOLD_MS = 1_000;

/** The page reads of one width, each read of one measured page of one list. */
type ReadMode = "head" | "b-server" | "b-browser" | "c-validator" | "index-removed";

/** One measured page of one list, as the summary keeps it: its depth, the rows of the list
 *  before it, the position it was read after (none for the first page) and its own rows. */
interface PositionSummary {
  readonly position: PagePosition;
  readonly depth: number;
  readonly cursor: string | null;
  readonly boundaryKey?: string;
  readonly rows: number;
  /** The reads that were a 200 with their whole body and both times: the readings. */
  readonly readings: number;
  /** Every answer by its status, a reading or not. */
  readonly statuses: Readonly<Record<string, number>>;
  readonly serverP95: number;
  readonly browserP95: number;
}

interface ListSummary {
  readonly list: string;
  readonly positions: readonly PositionSummary[];
}

interface PagesSummary {
  readonly width: Width["name"];
  readonly total: number;
  readonly pages: readonly MeasuredPage[];
  readonly population: SpeedPopulation;
  readonly reads: number;
  readonly answers: number;
  readonly timedAnswers: number;
  readonly lists: readonly ListSummary[];
}


/** The measured page `position` of `list` in a summary. */
function positionOf(summary: PagesSummary, list: string, position: PagePosition): PositionSummary {
  const found = summary.lists
    .find((entry) => entry.list === list)
    ?.positions.find((entry) => entry.position === position);
  if (found === undefined) throw new Error(`the summary has no ${position} page of ${list}`);
  return found;
}

/** Holds each measured later page's answer where Chromium has its headers and before the page
 *  sees a byte of it, for twice its list's first-page browser p95 at the head: control (b)'s
 *  browser fault. The server's timer has stopped by then, since the server writes its headers
 *  with its last write (`withServerTiming`). A later page is read after a position, and the
 *  first page, read from the start, is never intercepted. */
async function holdDeepAnswers(
  page: Page,
  lists: readonly ListKey[],
  head: PagesSummary
): Promise<{ errors: string[]; held: number }> {
  const cdp = await page.context().newCDPSession(page);
  const holds = new Map(
    lists.map((list) => [listName(list), 2 * positionOf(head, listName(list), "first").browserP95])
  );
  const recorded = { errors: [] as string[], held: 0 };
  cdp.on("Fetch.requestPaused", async (paused) => {
    const list = listOfUrl(new URL(paused.request.url));
    const hold = list === undefined ? undefined : holds.get(listName(list));
    try {
      if (hold === undefined || !Number.isFinite(hold) || hold <= 0) {
        throw new Error(`no baseline hold for ${paused.request.url}`);
      }
      // The hold is control (b)'s browser fault: twice the first page's p95, after the server.
      await sleep(hold);
      recorded.held += 1;
      await cdp.send("Fetch.continueResponse", { requestId: paused.requestId });
    } catch (error) {
      recorded.errors.push(String(error));
      await cdp.send("Fetch.continueRequest", { requestId: paused.requestId }).catch(() => {});
    }
  });
  await cdp.send("Fetch.enable", {
    patterns: [{ requestStage: "Response", urlPattern: "*/api/v2/issues*cursor=*" }],
  });
  return recorded;
}

/** Reads the matrix at `width` with `mode`'s fault, writes every reading as it is taken and the
 *  summary, and asserts what `mode` claims. */
async function readPagesAtDepth(
  browser: Browser,
  testInfo: TestInfo,
  width: Width,
  mode: ReadMode
): Promise<void> {
  expectIsolatedSpeedRun(testInfo, mode === "b-server");
  const counts = shapeCounts(10);
  const lists = speedLists();
  const log = new SpeedLog(testInfo, `pages-${width.name}`, { scenario: "pages", width: width.name });
  const head =
    mode === "b-browser" || mode === "b-server"
      ? readInput<PagesSummary>("DISPATCH_E2E_SPEED_BASELINE", `pages-summary-${width.name}.json`)
      : undefined;
  const context = await readerContext(browser, width);
  try {
    const population = await readSpeedPopulation(context.request, counts);
    log.line({ kind: "verified-population", ...population });
    const projects = new Set(population.projects.map(({ project }) => project));
    const pages = measuredPages(population.open);
    if (head !== undefined) {
      requireSpeedBaseline(head, {
        head: speedHead(),
        control: "head",
        scratch: "",
        scenario: "pages",
        shape: seedShape(10),
        width: width.name,
        seedReport: speedSeedReceipt().sha256,
        population,
        total: population.open,
        pages,
        reads: lists.length * pages.length * READS,
        answers: lists.length * pages.length * READS,
        timedAnswers: lists.length * pages.length * READS,
      });
      for (const list of lists) {
        for (const measured of pages) {
          const baseline = positionOf(head, listName(list), measured.position);
          expect(baseline.depth).toBe(measured.depth);
          expect(baseline.rows).toBe(measured.rows);
          expect(baseline.readings).toBe(READS);
          expect(baseline.serverP95).toBeGreaterThan(0);
          expect(baseline.browserP95).toBeGreaterThan(0);
        }
      }
    }
    const page = await context.newPage();
    await underR2(page, width);
    let answers = 0;
    let timedAnswers = 0;
    const headersRead: Promise<void>[] = [];
    page.on("response", (response) => {
      if (new URL(response.url()).pathname !== "/api/v2/issues") return;
      answers += 1;
      headersRead.push(
        response.headerValue("server-timing").then((header) => {
          if (appDuration(header) !== undefined) timedAnswers += 1;
        })
      );
    });
    const browserFault = mode === "b-browser" && head !== undefined
      ? await holdDeepAnswers(page, lists, head)
      : undefined;

    await page.goto(READ_PAGE);
    const validators = new Map<string, string>();
    let reads = 0;
    const summaries: ListSummary[] = [];
    for (const list of lists) {
      const address: ListAddress = { ...defaultListAddress, ...list };
      const taken = pages.map(() => ({
        browser: [] as number[],
        server: [] as number[],
        statuses: {} as Record<string, number>,
        cursor: null as string | null,
        boundaryKey: undefined as string | undefined,
      }));
      await sampleListPositions(context.request, address, pages, population.open, async ({
        boundaryKey, cursor, index, measured, path, round,
      }) => {
          const validator = mode === "c-validator" ? validators.get(path) : undefined;
          reads += 1;
          const read = await readListPage(page, path, validator);
          if (mode === "c-validator" && read.status === 200 && read.etag !== undefined) {
            validators.set(path, read.etag);
          }
          const problem = pageReadingProblem(read, measured, population.open, projects, boundaryKey);
          const serverMs = appDuration(read.serverTiming);
          log.line({
            cursor,
            boundaryKey,
            firstKey: read.keys?.[0],
            browserMs: read.browserMs,
            bytes: read.bytes,
            depth: measured.depth,
            kind: "page-read",
            list: listName(list),
            position: measured.position,
            problem,
            round,
            rows: read.rows,
            serverMs,
            status: read.status,
            validator: validator !== undefined,
          });
          const into = taken[index]!;
          into.cursor = cursor;
          into.boundaryKey = boundaryKey;
          into.statuses[read.status] = (into.statuses[read.status] ?? 0) + 1;
          if (problem === undefined && serverMs !== undefined && read.browserMs !== undefined) {
            into.server.push(serverMs);
            into.browser.push(read.browserMs);
          }
      });
      summaries.push({
        list: listName(list),
        positions: pages.map((measured, at) => ({
          cursor: taken[at]!.cursor,
          boundaryKey: taken[at]!.boundaryKey,
          browserP95: nearestRank(taken[at].browser, 0.95),
          depth: measured.depth,
          position: measured.position,
          readings: taken[at].server.length,
          rows: measured.rows,
          serverP95: nearestRank(taken[at].server, 0.95),
          statuses: taken[at].statuses,
        })),
      });
    }
    await Promise.all(headersRead);
    const summary: PagesSummary = {
      answers,
      lists: summaries,
      pages,
      population,
      reads,
      timedAnswers,
      total: population.open,
      width: width.name,
    };
    log.json(`pages-summary-${width.name}`, summary);

    if (browserFault !== undefined) {
      log.line({ kind: "browser-hold", ...browserFault });
      expect(browserFault.errors, "the browser fault held every answer it caught").toEqual([]);
      expect(browserFault.held, "the fault held every deep answer and no first answer").toBe(
        lists.length * (pages.length - 1) * READS
      );
    }
    expect.soft(answers, "every answer of the list's route is a read this row sent").toBe(reads);
    expect.soft(timedAnswers, "the server timed every answer of the list's route").toBe(reads);
    for (const { list, positions } of summaries) {
      const first = positionOf(summary, list, "first");
      for (const at of positions) {
        const where = `${list} at ${width.name}, the ${at.position} page (depth ${at.depth})`;
        if (mode === "c-validator") {
          const others = Object.keys(at.statuses).filter(
            (status) => status !== "200" && status !== "304"
          );
          expect(others, `${where}: answered nothing but 200 and 304`).toEqual([]);
          expect(at.statuses["200"] ?? 0, `${where}: one valid priming answer`).toBe(1);
          expect(at.statuses["304"] ?? 0, `${where}: stored validators got real 304s`).toBe(READS - 1);
          expect(at.readings, `${where}: the priming 200 had its body and times`).toBe(1);
        }
        expect.soft(at.readings, `${where}: every read is a 200 with its body`).toBe(READS);
        if (mode === "c-validator" || mode === "index-removed") continue;
        if (at.position === "first") {
          if (mode === "b-server" && head !== undefined) {
            const headServer = positionOf(head, list, "first").serverP95;
            expect(Math.abs(at.serverP95 - headServer), `${where}: first-page server p95 within 10% of the head`)
              .toBeLessThanOrEqual(0.1 * headServer);
          }
          continue;
        }
        const browserBound = BOUNDS.deepBrowserRatio * first.browserP95;
        if (mode !== "b-browser") {
          if (mode === "b-server") {
            expect(at.serverP95, `${where}: the timed server fault added 400 ms`).toBeGreaterThanOrEqual(400);
          }
          expect.soft(at.serverP95, `${where}: server p95`).toBeLessThanOrEqual(BOUNDS.deepServerMs);
        }
        if (mode !== "b-server") {
          expect
            .soft(at.browserP95, `${where}: browser p95, the first page's ${first.browserP95}`)
            .toBeLessThanOrEqual(browserBound);
        }
        if (mode === "b-browser" && head !== undefined) {
          const headServer = positionOf(head, list, at.position).serverP95;
          expect
            .soft(
              Math.abs(at.serverP95 - headServer),
              `${where}: the server p95 ${at.serverP95} within 10% of the head's ${headServer}`
            )
            .toBeLessThanOrEqual(0.1 * headServer);
        }
      }
    }
  } finally {
    await context.close();
  }
}

interface LoadRecord extends LoadReading {
  readonly visit: Visit;
  readonly presses: Readonly<Record<string, PressReading>>;
}

async function loadOnce(
  context: BrowserContext,
  width: Width,
  presses: Presses,
  holdsView: boolean,
  waitMs: number,
  since: number,
) {
  const page = await context.newPage();
  const errors: string[] = [];
  page.on("pageerror", (error) => errors.push(error.message));
  page.on("response", (response) => {
    if (response.status() >= 400) errors.push(`${response.status()} ${response.url()}`);
  });
  try {
    await underR2(page, width);
    await installProbes(page);
    const events = await watchSpeedEvents(page, since);
    const hold = holdsView ? await holdNextListRead(page, VIEW_HOLD_MS) : undefined;
    await page.goto("/issues", { waitUntil: "commit" });
    const load = await measureLoad(page, waitMs);
    const timed = load.rowsDrawn ? await pressAfterLoad(page, presses, hold) : {};
    const liveDuringReading = await events();
    const live = await observeLiveEvents(events);
    return {
      ...load,
      errors,
      liveDuringReading,
      live,
      presses: timed,
    };
  } finally {
    await page.close();
  }
}

/** The controls that plant their fault in the loads. */
type LoadControl = Extract<
  SpeedControl,
  "a-whole-list" | "d-no-element-timing" | "e-head" | "e-late-view"
>;

/** The 20 first-visit and 20 later-visit loads at `width` with the writer running, written as
 *  they are taken, and what `control` claims of them. */
async function loadAndPress(
  browser: Browser,
  testInfo: TestInfo,
  width: Width,
  control: LoadControl | undefined
): Promise<void> {
  expectIsolatedSpeedRun(testInfo, control !== undefined && control !== "e-head");
  const counts = shapeCounts(10);
  const log = new SpeedLog(testInfo, `loads-${width.name}`, { width: width.name });
  const holdsView = control === "e-head" || control === "e-late-view";
  const presses: Presses = control === undefined ? "all" : holdsView ? "view" : "none";
  const writer = await startLiveWriter(counts, WIDTHS.indexOf(width) + 20_261_206);
  const loads: LoadRecord[] = [];
  let failure: unknown;
  try {
    const takeLoad = async (context: BrowserContext, visit: Visit | "prime", index: number) => {
      if (visit === "first" && index === 0) {
        log.line({ kind: "verified-population", ...await readSpeedPopulation(context.request, counts) });
      }
      const waitMs = control === "a-whole-list" ? 10 * 60_000 : FIRST_ROW_WAIT_MS;
      const load = await loadOnce(context, width, presses, holdsView, waitMs, writer.since);
      log.line({ index, kind: "load", visit, ...load });
      expect(load.errors, "no endpoint or script error may impersonate the planted fault").toEqual(
        []
      );
      expect(load.rowsDrawn, "every load actually drew an issue row").toBe(true);
      expect(load.lcpMs, "every load reports LCP").not.toBeNull();
      expect(Number.isFinite(load.lcpMs), "the load's LCP is finite").toBe(true);
      if (control !== "d-no-element-timing") {
        expect(load.elementTimingMs, "every load reports first-row Element Timing").not.toBeNull();
        expect(Number.isFinite(load.elementTimingMs), "the first-row time is finite").toBe(true);
      }
      const expectedPresses =
        presses === "all" ? ["click", "j", "shiftJ", "view"] : presses === "view" ? ["view"] : [];
      for (const name of expectedPresses) {
        expect(Number.isFinite(load.presses[name]?.ms), `${name} has a measured effect frame`).toBe(
          true
        );
      }
      if (visit !== "prime") loads.push({ ...load, visit });
    };
    await sampleVisits(browser, width, takeLoad);
  } catch (error) {
    failure = error ?? new Error("a load failed with no error");
  }
  const tally = await writer.stop();
  log.line({ kind: "writer", ...tally });
  if (failure !== undefined) throw failure;

  const verdicts = (["first", "later"] as const).map((visit) => {
    const of = loads.filter((load) => load.visit === visit);
    const pressNames = [...new Set(of.flatMap((load) => Object.keys(load.presses)))];
    return {
      clsP75: nearestRank(
        of.map((load) => load.cls),
        0.75
      ),
      elementTimingP75: p75(of.map((load) => load.elementTimingMs)),
      lcpP75: p75(of.map((load) => load.lcpMs)),
      loads: of.length,
      missingElementTiming: of.filter((load) => load.elementTimingMs === null).length,
      presses: Object.fromEntries(
        pressNames.map((name) => [name, p75(of.map((load) => load.presses[name]?.ms))])
      ),
      visit,
    };
  });
  log.json(`loads-summary-${width.name}`, { verdicts, writer: tally });

  expectLoggedEventRate(tally);
  for (const verdict of verdicts) {
    const where = `${width.name}, ${verdict.visit} visits`;
    const view = verdict.presses.view ?? Number.POSITIVE_INFINITY;
    expect.soft(verdict.loads, `${where}: every load counted, none skipped`).toBe(LOADS);
    if (!holdsView) {
      expect.soft(verdict.missingElementTiming, `${where}: loads with no Element Timing`).toBe(0);
      if (control !== "d-no-element-timing") {
        expect.soft(verdict.elementTimingP75, `${where}: first row Element Timing p75`)
          .toBeLessThanOrEqual(BOUNDS.firstScreenMs);
        expect.soft(verdict.lcpP75, `${where}: largest contentful paint p75`)
          .toBeLessThanOrEqual(BOUNDS.firstScreenMs);
      } else {
        expect(verdict.missingElementTiming, `${where}: every load lacks Element Timing`).toBe(LOADS);
      }
    }
    if (holdsView) {
      expect.soft(view, `${where}: change of view p75`).toBeLessThanOrEqual(BOUNDS.pressMs);
    } else if (control === undefined) {
      for (const name of ["click", "j", "shiftJ", "view"]) {
        expect
          .soft(verdict.presses[name] ?? Number.POSITIVE_INFINITY, `${where}: ${name} p75`)
          .toBeLessThanOrEqual(BOUNDS.pressMs);
      }
    }
  }
}

interface WorkFile {
  readonly counts: ShapeCounts;
  readonly loads: readonly (Work & { readonly visit: Visit })[];
  readonly population: SpeedPopulation;
  readonly mode: "baseline" | "compare";
}


/** The loads of bare /issues and the scroll of the view all through three pages at `width`,
 *  with no writer, each load's work written as it is taken; and, at ten times, the comparison
 *  with today's size: the same requests, at most 1.2 times the bytes and the busy time. */
async function workAtSize(
  browser: Browser,
  testInfo: TestInfo,
  width: Width,
  control: "a-whole-list" | undefined
): Promise<void> {
  expectIsolatedSpeedRun(testInfo, control !== undefined);
  const mode = workMode();
  const counts = shapeCounts(mode === "baseline" ? 1 : 10);
  const base =
    mode === "compare"
      ? readInput<WorkFile>("DISPATCH_E2E_SPEED_WORK_BASE", `work-${width.name}.json`)
      : undefined;
  if (base !== undefined) {
    requireSpeedBaseline(base, {
      head: speedHead(),
      control: "head",
      scratch: "",
      scenario: "work",
      shape: seedShape(1),
      width: width.name,
      mode: "baseline",
      counts: seedCounts(1),
    });
    expectSpeedPopulation(base.population, base.counts);
    expectWorkSamples(base, `${width.name} baseline`);
  }
  const log = new SpeedLog(testInfo, `work-${width.name}`, { scenario: "work", mode, width: width.name });
  if (control !== undefined) expect(mode, "the whole-list fault uses the head's 1× baseline").toBe("compare");
  const waitMs = control === undefined ? FIRST_ROW_WAIT_MS : 10 * 60_000;
  const loads: (Work & { visit: Visit })[] = [];
  let population: SpeedPopulation | undefined;
  const takeWork = async (context: BrowserContext, visit: Visit | "prime", index: number) => {
    if (visit === "first" && index === 0) {
      population = await readSpeedPopulation(context.request, counts);
      log.line({ kind: "verified-population", ...population });
    }
    const page = await context.newPage();
    try {
      const cdp = await underR2(page, width);
      const done = await measureScrollWork(page, cdp, "/issues", SCROLL_ROWS, waitMs);
      log.line({ index, kind: "work", visit, ...done });
      if (visit === "prime") expectWorkReading(done, `${width.name} prime`);
      if (visit !== "prime") loads.push({ ...done, visit });
    } finally {
      await page.close();
    }
  };
  await sampleVisits(browser, width, takeWork);
  if (population === undefined) throw new Error("the work arm did not observe its signed population");
  const file: WorkFile = { counts, loads, mode, population };
  log.json(`work-${width.name}`, file);

  expectWorkSamples(file, `${width.name} actual`);
  // Only an explicitly selected baseline run may finish without a comparison.
  if (base === undefined) return;
  const comparisons = compareWork(file, base);
  log.json(`work-compare-${width.name}`, { comparisons });
  for (const compared of comparisons) {
    const where = `${width.name}, ${compared.visit} visits`;
    if (control === "a-whole-list") {
      const holds =
        compared.sameRequests &&
        compared.bytesRatio <= BOUNDS.workRatio &&
        compared.busyRatio <= BOUNDS.workRatio;
      expect.soft(holds, `${where}: work comparison`).toBe(true);
      continue;
    }
    expect.soft(compared.requests, `${where}: requests at ten times`).toEqual(compared.requestsToday);
    expect
      .soft(compared.bytesRatio, `${where}: bytes at ten times over today's`)
      .toBeLessThanOrEqual(BOUNDS.workRatio);
    expect
      .soft(compared.busyRatio, `${where}: main-thread busy time at ten times over today's`)
      .toBeLessThanOrEqual(BOUNDS.workRatio);
  }
}

// ---------------------------------------------------------------------------------------------
// The rows.

const SKIP =
  "c-fast runs only in a Job that seeded a shape (DISPATCH_E2E_SPEED_SHAPE) and its mode";

test.describe("pages at depth", () => {
  test.skip(!speedRuns(undefined), SKIP);
  for (const width of WIDTHS) {
    // SLOW(>=2s): 16 lists x 3 pages x 50 reads, each under R2's 150 ms latency and 9,216 kbit/s.
    test(`reads the first, deepest full and terminal page of the 16 lists 50 times each at ${width.name}, slowed ${width.cpu}x`, async ({
      browser,
    }, testInfo) => {
      test.setTimeout(3 * HOURS);
      await readPagesAtDepth(browser, testInfo, width, "head");
    });
  }
});

test.describe("loads and presses", () => {
  test.skip(!speedRuns(undefined), SKIP);
  for (const width of WIDTHS) {
    // SLOW(>=2s): 41 loads of /issues under R2 and four presses after each, with the writer on.
    test(`20 first and 20 later loads of /issues at ${width.name} draw the first row and answer each press`, async ({
      browser,
    }, testInfo) => {
      test.setTimeout(2 * HOURS);
      await loadAndPress(browser, testInfo, width, undefined);
    });
  }
});

test.describe("work at today's size and at ten times", () => {
  test.skip(!speedRuns(undefined), SKIP);
  for (const width of WIDTHS) {
    // SLOW(>=2s): 41 loads of /issues under R2, each scrolled through three pages and left quiet.
    test(`the loads and the scroll of the view all at ${width.name} cost the tab the same work`, async ({
      browser,
    }, testInfo) => {
      test.setTimeout(2 * HOURS);
      await workAtSize(browser, testInfo, width, undefined);
    });
  }
});

test.describe("control (a): every issue read before the first draw", () => {
  test.skip(!speedRuns("a-whole-list"), SKIP);
  for (const width of WIDTHS) {
    // SLOW(>=2s): 41 loads that each read every issue before they draw, each cut at 10 minutes.
    test(`loads at ${width.name} fail the first-screen bound`, async ({ browser }, testInfo) => {
      test.setTimeout(8 * HOURS);
      await loadAndPress(browser, testInfo, width, "a-whole-list");
    });
    // SLOW(>=2s): 41 loads that each read every issue before they draw, then the scroll.
    test(`work at ${width.name} fails the work comparison`, async ({ browser }, testInfo) => {
      test.setTimeout(8 * HOURS);
      await workAtSize(browser, testInfo, width, "a-whole-list");
    });
  }
});

test.describe("control (b): server fault on each measured deep page", () => {
  test.skip(!speedRuns("b-server"), SKIP);
  for (const width of WIDTHS) {
    // SLOW(>=2s): the whole matrix of page reads, each deep one 400 ms slower at the server.
    test(`a server 400 ms slower on each deep page fails its server bound at ${width.name}`, async ({
      browser,
    }, testInfo) => {
      test.setTimeout(3 * HOURS);
      await readPagesAtDepth(browser, testInfo, width, "b-server");
    });
  }
});

test.describe("control (b): browser fault on each measured deep page", () => {
  test.skip(!speedRuns("b-browser"), SKIP);
  for (const width of WIDTHS) {
    // SLOW(>=2s): the whole matrix of page reads, each deep answer held twice the first p95.
    test(`an answer held after the server on each deep page fails its browser bound at ${width.name}`, async ({
      browser,
    }, testInfo) => {
      test.setTimeout(3 * HOURS);
      await readPagesAtDepth(browser, testInfo, width, "b-browser");
    });
  }
});

test.describe("control (c): stored validators", () => {
  test.skip(!speedRuns("c-validator"), SKIP);
  for (const width of WIDTHS) {
    // SLOW(>=2s): the whole matrix of page reads, each after the first sent with its ETag.
    test(`reads sent with their stored ETag get 304s and lack 50 readings at ${width.name}`, async ({
      browser,
    }, testInfo) => {
      test.setTimeout(3 * HOURS);
      await readPagesAtDepth(browser, testInfo, width, "c-validator");
    });
  }
});

test.describe("control (d): a load with no Element Timing", () => {
  test.skip(!speedRuns("d-no-element-timing"), SKIP);
  for (const width of WIDTHS) {
    // SLOW(>=2s): 41 loads of /issues under R2 whose first row carries no elementtiming.
    test(`loads with no Element Timing of the first row fail at ${width.name}`, async ({
      browser,
    }, testInfo) => {
      test.setTimeout(2 * HOURS);
      await loadAndPress(browser, testInfo, width, "d-no-element-timing");
    });
  }
});

test.describe("control (e): the head paints a held view", () => {
  test.skip(!speedRuns("e-head"), SKIP);
  for (const width of WIDTHS) {
    // SLOW(>=2s): 41 loads of /issues under R2, each changed to a view whose read is held 1 s.
    test(`a change to a view whose read is held 1 s shows it within 200 ms at ${width.name}`, async ({
      browser,
    }, testInfo) => {
      test.setTimeout(2 * HOURS);
      await loadAndPress(browser, testInfo, width, "e-head");
    });
  }
});

test.describe("control (e): a view drawn only once its read answers", () => {
  test.skip(!speedRuns("e-late-view"), SKIP);
  for (const width of WIDTHS) {
    // SLOW(>=2s): 41 loads of /issues under R2, each changed to a view drawn after its read.
    test(`a change to a view drawn only after its held read fails the press bound at ${width.name}`, async ({
      browser,
    }, testInfo) => {
      test.setTimeout(2 * HOURS);
      await loadAndPress(browser, testInfo, width, "e-late-view");
    });
  }
});

test.describe("diagnostic: an order's index removed", () => {
  test.skip(!speedRuns("index-removed"), SKIP);
  for (const width of WIDTHS) {
    // SLOW(>=2s): the page reads of the order whose index the Job removed, reported alone.
    test(`the page reads with the order's index removed are reported at ${width.name}`, async ({
      browser,
    }, testInfo) => {
      test.setTimeout(3 * HOURS);
      await readPagesAtDepth(browser, testInfo, width, "index-removed");
    });
  }
});
