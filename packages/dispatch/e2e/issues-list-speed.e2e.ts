/**
 * Check c-fast of the Issues list contract: the Issues list at
 * /issues at ten times today's issues.
 *
 * Every row skips unless the run names the shape it seeded (`DISPATCH_E2E_SPEED_SHAPE`), so the
 * browser lane in CI lists the rows and runs none: the readings take a seed of 221,230 issues in
 * 24 projects, which dispatch-seed writes in a Job of the deployment's build cluster, and the
 * R2 machine and network contract. `e2e/README.md`, "The Issues list's speed check",
 * gives the commands that Job runs; `e2e/issues-list-speed.ts` names every input.
 *
 * The rows read the seed the Job wrote and write nothing but what they measure, so this file
 * keeps the seed: its `freshDatabase` is a fixture that empties nothing.
 *
 * The describes, each a run of its own (one invocation, one mode):
 *
 * - "pages at depth": the page reads of c-fast, with no writer and no list mounted, at each width:
 *   the 16 lists of the view all with no filter, each list's first page, deepest full page and
 *   terminal page 50 times each. The first timed request uses offset zero. For each later page,
 *   an untimed offset read of the preceding row supplies its server cursor. No list rendering
 *   shares the timed requests.
 * - "loads and presses": 20 first-visit and 20 later-visit loads of bare /issues at each width,
 *   with the live events of `e2e/issues-list-writer.ts`, and the four presses after each load.
 * - "work at today's size and at ten times": the same loads with the scroll of the view all and no
 *   writer, the tab's requests, bytes and main-thread busy time. `DISPATCH_E2E_SPEED_WORK_MODE`
 *   explicitly captures a baseline or compares against `DISPATCH_E2E_SPEED_WORK_BASE`.
 * - "control (a)" to "control (e)" and the index diagnostic: each runs only where
 *   `DISPATCH_E2E_SPEED_CONTROL` names it, and passes only where it observes the failure the
 *   verification names. Controls (a), (b)'s server fault, (d) and (e)'s late view read a server or
 *   a dashboard built from a scratch copy of the head that carries the fault, which the Job builds
 *   and names in `DISPATCH_E2E_SPEED_SCRATCH`; (b)'s browser fault and (c) are made by this file.
 *   Every other check of a reading still fails such a run, so a control never passes on a
 *   failure it did not plant.
 *
 * @stack real the server answers each page the list reads from the seeded database, with its
 * timing in `Server-Timing`, and its live socket delivers the writer's events to the page
 */
import { setTimeout as sleep } from "node:timers/promises";

import {
  appDuration,
  cursorAtDepth,
  defaultListAddress,
  LIST_LIMIT,
  type ListAddress,
  type ListKey,
  listName,
  listOfUrl,
  listPath,
  type MeasuredPage,
  measuredPages,
  nearestRank,
  type PagePosition,
  type PageRead,
  readerContext,
  readInput,
  readListPage,
  type ShapeCounts,
  type SpeedControl,
  SpeedLog,
  shapeCounts,
  speedLists,
  speedRuns,
  underR2,
  WIDTHS,
  type Width,
  workMode,
} from "./issues-list-speed";
import {
  holdNextListRead,
  installProbes,
  type LoadReading,
  measureLoad,
  type PressReading,
  pointOutsideLinks,
  scrollListRows,
  settledRowKeys,
  timePress,
  type Work,
  watchWork,
} from "./issues-list-speed-page";
import { startLiveWriter, WRITER_EVENTS_PER_SECOND } from "./issues-list-writer";
import {
  type Browser,
  type BrowserContext,
  test as dispatchTest,
  expect,
  type Page,
  type TestInfo,
} from "./test";
import { expectQueriesSettled, watchApiRequests } from "./traffic";

/** The suite's `test` with the seed kept: the reset of every other row would empty the shape the
 *  Job seeded through dispatch-seed, which no row of this file writes again. */
const test = dispatchTest.extend({
  // The inherited automatic fixture keeps its ordering, but its body empties nothing.
  // biome-ignore lint/correctness/noEmptyPattern: keeping the seed takes no other fixture.
  freshDatabase: async ({}, use) => {
    await use(undefined);
  },
});

/** The timing and work bounds each measured run must meet. */
const BOUNDS = {
  /** The p75 of a press's time to its result frame, at each width and visit. */
  pressMs: 200,
  /** The p75 of the first row's Element Timing and of the largest contentful paint. */
  firstScreenMs: 2_500,
  /** A measured deep page's server p95. */
  deepServerMs: 300,
  /** A measured deep page's browser p95, as a multiple of its list's first-page browser p95. */
  deepBrowserRatio: 1.25,
  /** The tab's bytes and busy time at ten times, as a multiple of today's. */
  workRatio: 1.2,
} as const;

/** Readings of each measured page of each list at each width. */
const READS = 50;

/** Loads of each visit at each width. */
const LOADS = 20;

/** A page of the app's origin that mounts no list and runs no script of the app: its own icon,
 *  which the server serves from the dashboard's files. The page reads are sent from it, so no
 *  read but the row's own reaches the list's route, and no shell query shares R2's link. */
const READ_PAGE = "/favicon.svg";

/** How long a load may take to draw its first row before it counts as a load with no first
 *  screen: twelve times the bound, so no load that could pass is cut short. */
const FIRST_ROW_WAIT_MS = 30_000;

/** The rows the work comparison scrolls through: three of the list's pages. */
const SCROLL_ROWS = 3 * LIST_LIMIT;

/** How long control (e) holds the read of a view the load has not read. */
const VIEW_HOLD_MS = 1_000;

/** The view control (e) and the head's presses change to: one the load of bare /issues, which
 *  opens the view all, has not read. */
const NEW_VIEW = "Triage";

/** The writer's rate the loads and presses must have had, of R2's 9.2 a second. */
const WRITER_FLOOR = 0.95 * WRITER_EVENTS_PER_SECOND;

/** The hours a row may run, for `test.setTimeout`. */
const HOURS = 60 * 60_000;

/** c-fast's readings are timings of one machine, so a run of more than one worker is refused. */
function refuseSharedRun(testInfo: TestInfo): void {
  expect(testInfo.config.workers, "c-fast's readings take the machine alone: --workers=1").toBe(1);
}

/** Fault controls read an explicitly selected scratch source build, never an init-script fault. */
function expectScratchCopy(control: SpeedControl): void {
  expect(
    process.env.DISPATCH_E2E_SPEED_SCRATCH,
    `control ${control} needs the Job's matching scratch source build`
  ).toBe(control);
}

// ---------------------------------------------------------------------------------------------
// Page reads.

/** The page reads of one width, each read of one measured page of one list. */
type ReadMode = "head" | "b-server" | "b-browser" | "c-validator" | "index-removed";

/** One measured page of one list, as the summary keeps it: its depth, the rows of the list
 *  before it, the position it was read after (none for the first page) and its own rows. */
interface PositionSummary {
  readonly position: PagePosition;
  readonly depth: number;
  readonly cursor: string | null;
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
  readonly reads: number;
  readonly answers: number;
  readonly timedAnswers: number;
  readonly lists: readonly ListSummary[];
}

/** What keeps a 200 response from counting as a reading of the exact seeded population. */
function readingProblem(read: PageRead, page: MeasuredPage, counts: ShapeCounts) {
  if (read.problem !== undefined) return read.problem;
  if (read.status !== 200) return `answered ${read.status}`;
  if (read.bytes.body <= 0) return "answered an empty body";
  if (read.rows !== page.rows) return `held ${read.rows} rows, not ${page.rows}`;
  if (read.keys?.length !== page.rows || new Set(read.keys).size !== page.rows) {
    return "did not hold its distinct issue keys";
  }
  if (read.limit !== LIST_LIMIT) return `answered limit ${read.limit}, not ${LIST_LIMIT}`;
  const hasMore = page.depth + page.rows < counts.issues;
  if (hasMore ? !read.nextCursor : read.nextCursor !== null) return "answered the wrong continuation";
  if (read.total !== counts.issues) return `counted ${read.total} issues, not ${counts.issues}`;
  if (read.offset !== 0) return `answered offset ${read.offset}, not 0`;
  if (read.visibleProjects !== counts.projects) {
    return `named ${read.visibleProjects} visible projects, not ${counts.projects}`;
  }
  const serverMs = appDuration(read.serverTiming);
  if (serverMs === undefined) return "carried no Server-Timing app duration";
  if (read.entryServerMs === undefined || Math.abs(read.entryServerMs - serverMs) > 0.001) {
    return `its Resource Timing server time ${read.entryServerMs} is not its answer's ${serverMs}`;
  }
  if (read.browserMs === undefined) return "has no Resource Timing entry with a request start";
  return undefined;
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
  refuseSharedRun(testInfo);
  if (mode === "b-server") expectScratchCopy(mode);
  const counts = shapeCounts(10);
  const lists = speedLists();
  const pages = measuredPages(counts.issues);
  const log = new SpeedLog(testInfo, `pages-${width.name}`, { width: width.name });
  const head =
    mode === "b-browser"
      ? readInput<PagesSummary>("DISPATCH_E2E_SPEED_BASELINE", `pages-summary-${width.name}.json`)
      : undefined;
  const context = await readerContext(browser, width);
  try {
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
    const browserFault = head === undefined ? undefined : await holdDeepAnswers(page, lists, head);

    await page.goto(READ_PAGE);
    const validators = new Map<string, string>();
    let reads = 0;
    const summaries: ListSummary[] = [];
    for (const list of lists) {
      const address: ListAddress = { ...defaultListAddress, ...list };
      const cursors: (string | undefined)[] = [];
      for (const measured of pages) {
        cursors.push(
          measured.depth === 0
            ? undefined
            : await cursorAtDepth(context.request, address, measured.depth, counts.issues)
        );
      }
      const taken = pages.map(() => ({
        browser: [] as number[],
        server: [] as number[],
        statuses: {} as Record<string, number>,
      }));
      for (let round = 0; round < READS; round += 1) {
        for (const [at, measured] of pages.entries()) {
          const cursor = cursors[at];
          const path = listPath(address, cursor);
          const validator = mode === "c-validator" ? validators.get(path) : undefined;
          reads += 1;
          // One timed read: its answer is the reading, which is recorded whatever it holds.
          const read = await readListPage(page, path, validator);
          if (mode === "c-validator" && read.status === 200 && read.etag !== undefined) {
            validators.set(path, read.etag);
          }
          const problem = readingProblem(read, measured, counts);
          const serverMs = appDuration(read.serverTiming);
          log.line({
            cursor: cursor ?? null,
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
          const into = taken[at];
          into.statuses[read.status] = (into.statuses[read.status] ?? 0) + 1;
          if (problem === undefined && serverMs !== undefined && read.browserMs !== undefined) {
            into.server.push(serverMs);
            into.browser.push(read.browserMs);
          }
        }
      }
      summaries.push({
        list: listName(list),
        positions: pages.map((measured, at) => ({
          cursor: cursors[at] ?? null,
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
      reads,
      timedAnswers,
      total: counts.issues,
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
          expect.soft(others, `${where}: answered nothing but 200 and 304`).toEqual([]);
          expect.soft(at.statuses["200"] ?? 0, `${where}: one valid priming answer`).toBe(1);
          expect
            .soft(at.statuses["304"] ?? 0, `${where}: stored validators got real 304s`)
            .toBe(READS - 1);
          expect
            .soft(
              at.readings,
              `${where}: only the priming 200 counts, so it lacks ${READS} readings`
            )
            .toBe(1);
          continue;
        }
        expect.soft(at.readings, `${where}: every read is a 200 with its body`).toBe(READS);
        if (at.position === "first" || mode === "index-removed") continue;
        const browserBound = BOUNDS.deepBrowserRatio * first.browserP95;
        if (mode === "head") {
          expect
            .soft(at.serverP95, `${where}: server p95`)
            .toBeLessThanOrEqual(BOUNDS.deepServerMs);
          expect
            .soft(at.browserP95, `${where}: browser p95, the first page's ${first.browserP95}`)
            .toBeLessThanOrEqual(browserBound);
        } else if (mode === "b-server") {
          expect
            .soft(at.serverP95, `${where}: the server fault fails the server bound`)
            .toBeGreaterThan(BOUNDS.deepServerMs);
        } else if (head !== undefined) {
          expect
            .soft(at.browserP95, `${where}: the browser fault fails the browser bound`)
            .toBeGreaterThan(browserBound);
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

// ---------------------------------------------------------------------------------------------
// Loads and presses.

type Visit = "first" | "later";

/** Which presses a load is followed by: the four of c-fast, the change of view alone (control
 *  (e)), or none (controls (a) and (d), which read the first screen). */
type Presses = "all" | "view" | "none";

interface LoadRecord extends LoadReading {
  readonly visit: Visit;
  readonly presses: Readonly<Record<string, PressReading>>;
}

/** The four presses after a load, each timed to the first frame of its effect: a click on the
 *  first row outside its links (the row shown focused), `j` (the focus on the next row),
 *  `Shift+J` (that row in its new place, below the row that followed it) and a change to a view
 *  the load has not read (the view selected, and its cached rows or its loading state). */
async function pressAfterLoad(
  page: Page,
  presses: Presses,
  hold: { arm(): void; finished(): Promise<void> } | undefined
): Promise<Record<string, PressReading>> {
  const timed: Record<string, PressReading> = {};
  if (presses === "all") {
    const [first, second, third] = await settledRowKeys(page);
    if (third === undefined) throw new Error("the first screen holds fewer than three rows");
    // Where the click lands: a point of the first row that no link or control of it covers.
    const point = await pointOutsideLinks(page, first);
    if (point === undefined) throw new Error(`the row ${first} has no point outside its links`);
    timed.click = await timePress(
      page,
      { type: "pointerdown" },
      { key: first, kind: "focus" },
      () => page.mouse.click(point.x, point.y)
    );
    timed.j = await timePress(
      page,
      { key: "j", type: "keydown" },
      { key: second, kind: "focus" },
      () => page.keyboard.press("j")
    );
    timed.shiftJ = await timePress(
      page,
      { key: "J", shiftKey: true, type: "keydown" },
      { above: third, below: second, kind: "order" },
      () => page.keyboard.press("Shift+J")
    );
  }
  if (presses !== "none") {
    const before = await settledRowKeys(page);
    hold?.arm();
    timed.view = await timePress(
      page,
      { type: "pointerdown" },
      { before, kind: "view", name: NEW_VIEW },
      () =>
        page
          .getByRole("group", { name: "Issues view" })
          .getByRole("button", { exact: true, name: NEW_VIEW })
          .click()
    );
    await hold?.finished();
  }
  return timed;
}

/** One load of bare /issues in a new page of `context` at `width`, under R2, and the presses
 *  after it; a load whose first row never drew is pressed no further. */
async function loadOnce(
  context: BrowserContext,
  width: Width,
  presses: Presses,
  holdsView: boolean,
  waitMs: number
): Promise<
  LoadReading & { readonly presses: Record<string, PressReading>; readonly errors: string[] }
> {
  const page = await context.newPage();
  const errors: string[] = [];
  page.on("pageerror", (error) => errors.push(error.message));
  page.on("response", (response) => {
    if (response.status() >= 400) errors.push(`${response.status()} ${response.url()}`);
  });
  try {
    await underR2(page, width);
    await installProbes(page);
    const hold = holdsView ? await holdNextListRead(page, VIEW_HOLD_MS) : undefined;
    await page.goto("/issues", { waitUntil: "commit" });
    const load = await measureLoad(page, waitMs);
    return {
      ...load,
      errors,
      presses: load.rowsDrawn ? await pressAfterLoad(page, presses, hold) : {},
    };
  } finally {
    await page.close();
  }
}

/** The p75 of `values`, a missing one counted as no time at all, which no bound holds. */
function p75(values: readonly (number | null | undefined)[]): number {
  return nearestRank(
    values.map((value) => value ?? Number.POSITIVE_INFINITY),
    0.75
  );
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
  refuseSharedRun(testInfo);
  const counts = shapeCounts(10);
  const log = new SpeedLog(testInfo, `loads-${width.name}`, { width: width.name });
  if (control !== undefined && control !== "e-head") expectScratchCopy(control);
  const holdsView = control === "e-head" || control === "e-late-view";
  const presses: Presses = control === undefined ? "all" : holdsView ? "view" : "none";
  const writer = await startLiveWriter(counts, WIDTHS.indexOf(width) + 20_261_206);
  const loads: LoadRecord[] = [];
  // The writer stops, and its tally is written, whatever the loads did; their failure, if any,
  // is raised after it.
  let failure: unknown;
  try {
    const takeLoad = async (context: BrowserContext, visit: Visit | "prime", index: number) => {
      const waitMs = control === "a-whole-list" ? 10 * 60_000 : FIRST_ROW_WAIT_MS;
      const load = await loadOnce(context, width, presses, holdsView, waitMs);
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
    for (let index = 0; index < LOADS; index += 1) {
      const context = await readerContext(browser, width);
      try {
        await takeLoad(context, "first", index);
      } finally {
        await context.close();
      }
    }
    const context = await readerContext(browser, width);
    try {
      // The later visits' context visits /issues once first, so each later visit is a return.
      await takeLoad(context, "prime", 0);
      for (let index = 0; index < LOADS; index += 1) await takeLoad(context, "later", index);
    } finally {
      await context.close();
    }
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

  expect
    .soft(tally.perSecond, `the writer kept ${WRITER_EVENTS_PER_SECOND} events a second`)
    .toBeGreaterThanOrEqual(WRITER_FLOOR);
  for (const verdict of verdicts) {
    const where = `${width.name}, ${verdict.visit} visits`;
    const view = verdict.presses.view ?? Number.POSITIVE_INFINITY;
    expect.soft(verdict.loads, `${where}: every load counted, none skipped`).toBe(LOADS);
    const firstScreenHolds =
      verdict.missingElementTiming === 0 &&
      verdict.elementTimingP75 <= BOUNDS.firstScreenMs &&
      verdict.lcpP75 <= BOUNDS.firstScreenMs;
    if (control === "a-whole-list") {
      expect.soft(firstScreenHolds, `${where}: control (a) fails the first screen`).toBe(false);
    } else if (control === "d-no-element-timing") {
      expect.soft(firstScreenHolds, `${where}: control (d) fails the first screen`).toBe(false);
      expect
        .soft(verdict.missingElementTiming, `${where}: every load lacks Element Timing`)
        .toBe(LOADS);
    } else if (control === "e-late-view") {
      expect
        .soft(view, `${where}: a view drawn once its read answers fails the press bound`)
        .toBeGreaterThan(BOUNDS.pressMs);
    } else if (control === "e-head") {
      expect.soft(view, `${where}: change of view p75`).toBeLessThanOrEqual(BOUNDS.pressMs);
    } else {
      expect.soft(verdict.missingElementTiming, `${where}: loads with no Element Timing`).toBe(0);
      expect
        .soft(verdict.elementTimingP75, `${where}: first row Element Timing p75`)
        .toBeLessThanOrEqual(BOUNDS.firstScreenMs);
      expect
        .soft(verdict.lcpP75, `${where}: largest contentful paint p75`)
        .toBeLessThanOrEqual(BOUNDS.firstScreenMs);
      for (const name of ["click", "j", "shiftJ", "view"]) {
        expect
          .soft(verdict.presses[name] ?? Number.POSITIVE_INFINITY, `${where}: ${name} p75`)
          .toBeLessThanOrEqual(BOUNDS.pressMs);
      }
    }
  }
}

// ---------------------------------------------------------------------------------------------
// Work at two sizes.

interface WorkFile {
  readonly counts: ShapeCounts;
  readonly loads: readonly (Work & { readonly visit: Visit })[];
  readonly mode: "baseline" | "compare";
}

/** A missing or invalid metric is not evidence of a source fault. */
function expectWorkReading(work: Work, where: string): void {
  for (const field of ["requests", "apiRequests", "listReads", "bytes", "busyMs"] as const) {
    expect(Number.isFinite(work[field]), `${where}: ${field} is a finite reading`).toBe(true);
    expect(work[field], `${where}: ${field} is nonnegative`).toBeGreaterThanOrEqual(0);
  }
}

/** Both sizes need every first/later sample and numeric metrics, including imported JSON. */
function expectWorkFile(file: WorkFile, where: string): void {
  for (const field of ["projects", "issues", "asks", "sessions"] as const) {
    expect(Number.isInteger(file.counts[field]), `${where}: ${field} is a whole count`).toBe(true);
    expect(file.counts[field], `${where}: ${field} is positive`).toBeGreaterThan(0);
  }
  expect(Array.isArray(file.loads), `${where}: the work readings are present`).toBe(true);
  expect(file.loads, `${where}: every load counted, none skipped`).toHaveLength(2 * LOADS);
  for (const visit of ["first", "later"] as const) {
    expect(
      file.loads.filter((load) => load.visit === visit),
      `${where}: every ${visit} load counted, none skipped`
    ).toHaveLength(LOADS);
  }
  for (const [index, load] of file.loads.entries()) {
    expectWorkReading(load, `${where}, ${load.visit} sample ${index}`);
  }
}

/** The median of `field` over the loads of `visit` in `file`. */
function workMedian(file: WorkFile, visit: Visit, field: "requests" | "bytes" | "busyMs"): number {
  return nearestRank(
    file.loads.filter((load) => load.visit === visit).map((load) => load[field]),
    0.5
  );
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
  refuseSharedRun(testInfo);
  const mode = workMode();
  const counts = shapeCounts(mode === "baseline" ? 1 : 10);
  const base =
    mode === "compare"
      ? readInput<WorkFile>("DISPATCH_E2E_SPEED_WORK_BASE", `work-${width.name}.json`)
      : undefined;
  if (base !== undefined) {
    expect(base.mode, "the work base was explicitly captured in baseline mode").toBe("baseline");
    expectWorkFile(base, `${width.name} baseline`);
    expect(base.counts.issues * 10, "the base was read at a tenth of this run's issues").toBe(
      counts.issues
    );
  }
  const log = new SpeedLog(testInfo, `work-${width.name}`, { mode, width: width.name });
  if (control !== undefined) expectScratchCopy(control);
  // The scratch copy of control (a) reads every issue before it draws, which takes minutes.
  const waitMs = control === undefined ? FIRST_ROW_WAIT_MS : 10 * 60_000;
  const loads: (Work & { visit: Visit })[] = [];
  const takeWork = async (context: BrowserContext, visit: Visit | "prime", index: number) => {
    const page = await context.newPage();
    try {
      const cdp = await underR2(page, width);
      await installProbes(page);
      const work = await watchWork(page, cdp);
      const traffic = watchApiRequests(page);
      await page.goto("/issues", { waitUntil: "commit" });
      await expectQueriesSettled(page, traffic, async () => {
        await page.locator("[data-issue-row]").first().waitFor({ state: "visible", timeout: waitMs });
        await scrollListRows(page, SCROLL_ROWS, waitMs);
      });
      const done = await work();
      log.line({ index, kind: "work", visit, ...done });
      if (visit === "prime") expectWorkReading(done, `${width.name} prime`);
      if (visit !== "prime") loads.push({ ...done, visit });
    } finally {
      await page.close();
    }
  };
  for (let index = 0; index < LOADS; index += 1) {
    const context = await readerContext(browser, width);
    try {
      await takeWork(context, "first", index);
    } finally {
      await context.close();
    }
  }
  const context = await readerContext(browser, width);
  try {
    // The later visits' context visits /issues once first, so each later visit is a return.
    await takeWork(context, "prime", 0);
    for (let index = 0; index < LOADS; index += 1) await takeWork(context, "later", index);
  } finally {
    await context.close();
  }
  const file: WorkFile = { counts, loads, mode };
  log.json(`work-${width.name}`, file);

  expectWorkFile(file, `${width.name} actual`);
  // Only an explicitly selected baseline run may finish without a comparison.
  if (base === undefined) return;
  const comparisons = (["first", "later"] as const).map((visit) => ({
    busyRatio: workMedian(file, visit, "busyMs") / workMedian(base, visit, "busyMs"),
    bytesRatio: workMedian(file, visit, "bytes") / workMedian(base, visit, "bytes"),
    requests: workMedian(file, visit, "requests"),
    requestsToday: workMedian(base, visit, "requests"),
    visit,
  }));
  log.json(`work-compare-${width.name}`, { comparisons });
  for (const compared of comparisons) {
    const where = `${width.name}, ${compared.visit} visits`;
    expect(Number.isFinite(compared.requests), `${where}: actual requests are finite`).toBe(true);
    expect(Number.isFinite(compared.requestsToday), `${where}: baseline requests are finite`).toBe(
      true
    );
    expect(Number.isFinite(compared.bytesRatio), `${where}: the bytes ratio is finite`).toBe(true);
    expect(Number.isFinite(compared.busyRatio), `${where}: the busy-time ratio is finite`).toBe(
      true
    );
    if (control === "a-whole-list") {
      const holds =
        compared.requests === compared.requestsToday &&
        compared.bytesRatio <= BOUNDS.workRatio &&
        compared.busyRatio <= BOUNDS.workRatio;
      expect.soft(holds, `${where}: control (a) fails the work comparison`).toBe(false);
      continue;
    }
    expect.soft(compared.requests, `${where}: requests at ten times`).toBe(compared.requestsToday);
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
      test.setTimeout(2 * HOURS);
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
