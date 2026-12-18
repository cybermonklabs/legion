/** What check c-fast of the Issues list contract measures with, beside its spec
 *  (`e2e/issues-list-speed.e2e.ts`): the run's inputs, the R2 machine and network contract, the
 *  16 lists of the view all, the read the list sends for one page of one of them (the first page
 *  from the start, a later one after a position) and the untimed read that finds that position,
 *  one timed read of one page, the readings' files and the percentiles the bounds are read at.
 *
 *  Every reading names its list, its width, its answer's status, the page's depth (the rows of
 *  the list before it), the position it was read after (none for a first page), its rows, bytes,
 *  server time and browser time.
 *
 *  Every reading is one JSON line, appended to a file under the row's `testInfo.outputPath()`,
 *  to the same file under `DISPATCH_E2E_SPEED_OUT` where the Job names a directory it keeps, and
 *  to the row's stdout, as it is taken: a run that dies part way keeps every reading it took.
 *
 *  The inputs (all read from the environment of the Playwright run):
 *
 *  - `DISPATCH_E2E_SPEED_SHAPE`: the seeded shape the run measures (`seed-24x221230`). Unset,
 *    every row of the spec skips, which is what the browser lane in CI runs.
 *  - `DISPATCH_E2E_SPEED_COUNTS`: that shape's counts, `projects=24,issues=221230,asks=80000,
 *    sessions=2000`, from dispatch-seed's report. The rows check the server's answers against them.
 *  - `DISPATCH_E2E_SPEED_CONTROL`: one control of c-fast v12, or unset for the head's readings.
 *  - `DISPATCH_E2E_SPEED_SCRATCH`: the Job's scratch source build for a source-fault control.
 *  - `DISPATCH_E2E_SPEED_OUT`: a directory the Job keeps, which every reading is appended to too.
 *  - `DISPATCH_E2E_SPEED_BASELINE`: the directory of the head's `pages-summary-<width>.json`,
 *    which the browser fault of control (b) reads its hold and its server baseline from.
 *  - `DISPATCH_E2E_SPEED_WORK_MODE`: required for work rows: `baseline` captures today's size
 *    without comparing; `compare` requires `DISPATCH_E2E_SPEED_WORK_BASE`. Both the head and
 *    control (a) take a baseline run followed by a comparison run.
 *  - `DISPATCH_E2E_SPEED_WORK_BASE`: the directory of the `work-<width>.json` that a run at
 *    today's size wrote, which a run at ten times compares its work with.
 *  - `DISPATCH_E2E_SPEED_SORTS`: the sorts the index diagnostic reads; refused anywhere else, so
 *    no run that decides anything reads fewer than the 16 lists.
 */
import { appendFileSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { dirname, isAbsolute, join } from "node:path";

import {
  type APIRequestContext,
  type Browser,
  type BrowserContext,
  type BrowserContextOptions,
  type CDPSession,
  devices,
  type Page,
  type TestInfo,
} from "@playwright/test";

import {
  controlSet,
  defaultListAddress,
  type ListAddress,
  type ListGrouping,
  type ListSort,
  listPageParameters,
} from "../web/src/features/issues-list/list-declaration";
import { listPosition } from "../web/src/features/issues-list/list-order";
import type { IssueListV2Page } from "./api";
import { signIn } from "./users";

/** The controls of c-fast v12 (verification.md, its `negative_control`), each a run of its own,
 *  and the diagnostic of an order's index removed. */
const CONTROLS = [
  "a-whole-list",
  "b-server",
  "b-browser",
  "c-validator",
  "d-no-element-timing",
  "e-head",
  "e-late-view",
  "index-removed",
] as const;

export type SpeedControl = (typeof CONTROLS)[number];

/** The seeded shape this run measures, or "" when the run seeded none. */
const speedShape = (process.env.DISPATCH_E2E_SPEED_SHAPE ?? "").trim();

/** The control this run plants, or undefined for the head's own readings. A value that names no
 *  control is refused when the spec is loaded, `--list` included, rather than read as the head. */
const speedControl: SpeedControl | undefined = (() => {
  const value = (process.env.DISPATCH_E2E_SPEED_CONTROL ?? "").trim();
  if (value === "") return undefined;
  const control = CONTROLS.find((known) => known === value);
  if (control === undefined) {
    throw new Error(
      `DISPATCH_E2E_SPEED_CONTROL=${value} names no control of c-fast; it takes ${CONTROLS.join(", ")}`
    );
  }
  return control;
})();

/** Whether this run reads with `control` planted (undefined: the head's own readings). Every
 *  describe of the spec skips unless the run names a shape and exactly its control, so one
 *  invocation is one mode and a head run never meets a planted fault. */
export function speedRuns(control: SpeedControl | undefined): boolean {
  return speedShape !== "" && speedControl === control;
}

/** The counts of the seeded shape, as dispatch-seed's report gives them. */
export interface ShapeCounts {
  readonly projects: number;
  readonly issues: number;
  readonly asks: number;
  readonly sessions: number;
}

/** `DISPATCH_E2E_SPEED_COUNTS` read whole: every count present, each a whole number above 0. */
export function shapeCounts(): ShapeCounts {
  const given = new Map(
    (process.env.DISPATCH_E2E_SPEED_COUNTS ?? "")
      .split(",")
      .map((pair) => pair.trim().split("="))
      .filter((pair) => pair.length === 2)
      .map(([name, value]) => [name.trim(), Number(value)] as const)
  );
  const count = (name: keyof ShapeCounts): number => {
    const value = given.get(name);
    if (value === undefined || !Number.isInteger(value) || value < 1) {
      throw new Error(
        `DISPATCH_E2E_SPEED_COUNTS must name ${name}=<a whole number above 0> (projects, issues, asks and sessions, from dispatch-seed's report)`
      );
    }
    return value;
  };
  return {
    asks: count("asks"),
    issues: count("issues"),
    projects: count("projects"),
    sessions: count("sessions"),
  };
}

/** A directory the environment names, which must be absolute. */
function directoryOf(variable: string): string | undefined {
  const value = (process.env[variable] ?? "").trim();
  if (value === "") return undefined;
  if (!isAbsolute(value))
    throw new Error(`${variable} must be an absolute directory, not ${value}`);
  return value;
}

/** The JSON file `name` of the directory `variable` names, which the row needs. */
export function readInput<T>(variable: string, name: string): T {
  const directory = directoryOf(variable);
  if (directory === undefined) {
    throw new Error(`this run needs ${variable}, the directory that holds ${name}`);
  }
  return JSON.parse(readFileSync(join(directory, name), "utf8")) as T;
}

/** Work rows must explicitly capture a baseline or compare with one; neither mode is inferred
 *  from a missing directory or from the seeded size. */
export function workMode(): "baseline" | "compare" {
  const mode = (process.env.DISPATCH_E2E_SPEED_WORK_MODE ?? "").trim();
  if (mode !== "baseline" && mode !== "compare") {
    throw new Error("work rows need DISPATCH_E2E_SPEED_WORK_MODE=baseline or compare");
  }
  const base = directoryOf("DISPATCH_E2E_SPEED_WORK_BASE");
  if (mode === "baseline" && base !== undefined) {
    throw new Error("baseline mode must not set DISPATCH_E2E_SPEED_WORK_BASE");
  }
  if (mode === "compare" && base === undefined) {
    throw new Error("compare mode needs DISPATCH_E2E_SPEED_WORK_BASE");
  }
  return mode;
}

/** The R2 network contract: 150 ms of latency and 9,216 kbit/s each way on every request. The
 *  rate is converted as Lighthouse converts its own (`throughputKbps * 1024 / 8` bytes a second),
 *  since 9,216 is Lighthouse's desktop 10,240 kbit/s times its DevTools factor of 0.9. */
const R2 = {
  bytesPerSecond: (9_216 * 1024) / 8,
  kbitPerSecond: 9_216,
  latencyMs: 150,
} as const;

/** One width of R2 and the processor slowdown that goes with it. */
export interface Width {
  readonly name: "1440x900" | "390x844";
  readonly cpu: 2 | 4;
  readonly context: BrowserContextOptions;
}

const phone = devices["iPhone 13"];

/** The two widths of R2: the desktop slowed 2 times and the phone slowed 4 times. The phone is
 *  the `iphone` project's device in Chromium, at R2's 390x844. */
export const WIDTHS: readonly Width[] = [
  { context: { viewport: { height: 900, width: 1440 } }, cpu: 2, name: "1440x900" },
  {
    context: {
      deviceScaleFactor: phone.deviceScaleFactor,
      hasTouch: phone.hasTouch,
      isMobile: phone.isMobile,
      screen: { height: 844, width: 390 },
      userAgent: phone.userAgent,
      viewport: { height: 844, width: 390 },
    },
    cpu: 4,
    name: "390x844",
  },
];

/** Slows `page` to R2 before it loads anything: the network of R2 on every request and the
 *  processor of `width`. The session is the caller's, which reads the network events of it. */
export async function underR2(page: Page, width: Width): Promise<CDPSession> {
  const cdp = await page.context().newCDPSession(page);
  await cdp.send("Network.enable");
  await cdp.send("Network.emulateNetworkConditions", {
    downloadThroughput: R2.bytesPerSecond,
    latency: R2.latencyMs,
    offline: false,
    uploadThroughput: R2.bytesPerSecond,
  });
  await cdp.send("Emulation.setCPUThrottlingRate", { rate: width.cpu });
  return cdp;
}

/** The reader every row signs in as: alice, whom every seeded project is visible to (each row
 *  checks that the answer's `visible_projects` names all of them). */
const SPEED_READER = "alice";

/** A new context at `width`, signed in as the reader. */
export async function readerContext(browser: Browser, width: Width): Promise<BrowserContext> {
  const context = await browser.newContext(width.context);
  await signIn(context, SPEED_READER);
  return context;
}

/** The sorts and groupings the list's controls offer, in their declared order. */
const SORTS = controlSet.sort.options.map(({ value }) => value);
const GROUPS = controlSet.group.options.map(({ value }) => value);

export interface ListKey {
  readonly sort: ListSort;
  readonly group: ListGrouping;
}

/** The list's own page limit. */
export const LIST_LIMIT = 100;

/** The 16 lists of the view all with no filter, or the sorts `DISPATCH_E2E_SPEED_SORTS` names
 *  for the index diagnostic, which decides nothing. */
export function speedLists(): readonly ListKey[] {
  const named = (process.env.DISPATCH_E2E_SPEED_SORTS ?? "")
    .split(",")
    .map((sort) => sort.trim())
    .filter((sort) => sort !== "");
  if (named.length > 0 && speedControl !== "index-removed") {
    throw new Error(
      "DISPATCH_E2E_SPEED_SORTS is the index diagnostic's alone: every other run reads all 16 lists"
    );
  }
  const unknown = named.filter((sort) => !SORTS.some((known) => known === sort));
  if (unknown.length > 0) throw new Error(`DISPATCH_E2E_SPEED_SORTS names no sort ${unknown}`);
  return SORTS.filter((sort) => named.length === 0 || named.includes(sort)).flatMap((sort) =>
    GROUPS.map((group) => ({ group, sort }))
  );
}

/** The list's name in a reading: `sort=-created group=status`. */
export function listName(list: ListKey): string {
  return `sort=${list.sort} group=${list.group}`;
}

/** The read the list at `address` sends for one page (`listPageParameters`): its filters, order
 *  and grouping; for the first page its limit, from the start; for a later page one row more,
 *  after `after`, the position of the next-to-last row the list holds before the page, so the
 *  answer begins with the last row the list holds before it. No page read sends an offset. */
export function listPath(address: ListAddress, after?: string): string {
  const parameters = listPageParameters(address, after === undefined ? 0 : 1, after);
  return `/api/v2/issues?${new URLSearchParams(parameters.map(([name, value]) => [name, value]))}`;
}

/** The position the list reads the page `depth` rows into the list at `address` after: the
 *  position (`listPosition`) of the row at `depth - 2`, the next-to-last row the list holds
 *  before the page. It is found by one untimed read by offset of the same filters and order with
 *  limit 1, through `via`, the reader's own request client, so it reaches none of the page's
 *  timings, answer counts or held answers. */
export async function afterPosition(
  via: APIRequestContext,
  address: ListAddress,
  depth: number
): Promise<string> {
  const query = new URLSearchParams(
    listPageParameters(address, 0).map(([name, value]) => [name, name === "limit" ? "1" : value])
  );
  query.set("offset", String(depth - 2));
  const response = await via.get(`/api/v2/issues?${query}`);
  if (!response.ok()) {
    throw new Error(`the position read ${query} answered ${response.status()}`);
  }
  const row = ((await response.json()) as IssueListV2Page).items?.[0];
  if (row === undefined) throw new Error(`the position read ${query} answered no row`);
  return listPosition(row, address);
}

/** The list a read of `url` belongs to, for a reading of a request the page made. */
export function listOfUrl(url: URL): ListKey | undefined {
  const sort = SORTS.find((known) => known === url.searchParams.get("sort"));
  const group = GROUPS.find((known) => known === (url.searchParams.get("group") ?? "none"));
  return sort === undefined || group === undefined ? undefined : { group, sort };
}

export type PagePosition = "first" | "deep" | "terminal";

/** One page c-fast reads 50 times: the first, the deepest full one and the terminal one, each
 *  with its depth, the rows of the list before it, and its own rows, which a later page's answer
 *  holds after the row it overlaps. */
export interface MeasuredPage {
  readonly position: PagePosition;
  readonly depth: number;
  readonly rows: number;
}

/** The measured pages of a list of `total` rows at the list's limit: the first page, the
 *  deepest full page, and, where the last page holds fewer rows than the limit, that terminal
 *  page. A list too short to have a full page below its first has no deep page to measure. */
export function measuredPages(total: number): MeasuredPage[] {
  const last = Math.floor((total - 1) / LIST_LIMIT) * LIST_LIMIT;
  const terminalRows = total - last;
  const deepest = terminalRows === LIST_LIMIT ? last : last - LIST_LIMIT;
  if (deepest < LIST_LIMIT) {
    throw new Error(`a list of ${total} rows has no full page below its first to measure`);
  }
  const pages: MeasuredPage[] = [
    { depth: 0, position: "first", rows: LIST_LIMIT },
    { depth: deepest, position: "deep", rows: LIST_LIMIT },
  ];
  if (terminalRows < LIST_LIMIT)
    pages.push({ depth: last, position: "terminal", rows: terminalRows });
  return pages;
}

/** The rows the read the list sends for `page` answers: its own rows, and for a later page first
 *  the row it overlaps, the last row the list holds before it. */
export function answeredRows(page: MeasuredPage): number {
  return page.depth === 0 ? page.rows : page.rows + 1;
}

/** The `app` duration of a `Server-Timing` header (`app;dur=12.345`), or undefined. */
export function appDuration(header: string | null | undefined): number | undefined {
  for (const metric of (header ?? "").split(",")) {
    const [name, ...params] = metric.split(";").map((part) => part.trim());
    if (name !== "app") continue;
    for (const param of params) {
      const duration = /^dur=(\d+(?:\.\d+)?)$/.exec(param);
      if (duration !== null) return Number(duration[1]);
    }
  }
  return undefined;
}

/** One page read as the page reads it: its status, what its body holds, its bytes, the
 *  server's time from the answer's own `Server-Timing` and from its Resource Timing entry, and
 *  the browser's time, `responseEnd - requestStart` of that entry. `problem` names what is
 *  missing for it to be a reading. */
export interface PageRead {
  readonly status: number;
  readonly rows?: number;
  readonly keys?: readonly string[];
  readonly total?: number;
  readonly offset?: number;
  readonly limit?: number;
  readonly visibleProjects?: number;
  readonly etag?: string;
  readonly serverTiming?: string;
  readonly entryServerMs?: number;
  readonly browserMs?: number;
  readonly bytes: {
    readonly body: number;
    readonly transfer?: number;
    readonly encoded?: number;
    readonly decoded?: number;
  };
  readonly problem?: string;
}

/** Reads one page from the page's own origin with `fetch(..., { cache: "no-store" })`, so no
 *  stored validator goes with it and each answer is the server's own, or with `validator` as
 *  `If-None-Match`, which is control (c)'s stored validator, the only way the run sends one. The
 *  Resource Timing entry is the one of this fetch alone: the buffer is emptied before it is sent
 *  and the entry of its own URL is the one taken. */
export function readListPage(page: Page, path: string, validator?: string): Promise<PageRead> {
  return page.evaluate(
    async ({ path, validator }) => {
      performance.clearResourceTimings();
      const url = new URL(path, location.href).href;
      // The entry of this fetch, or undefined where none arrives within 30 s, which leaves the
      // read with no browser time: a missing measurement, which fails the row.
      const found = Promise.withResolvers<PerformanceResourceTiming | undefined>();
      const observer = new PerformanceObserver((list) => {
        const own = list.getEntries().find((candidate) => candidate.name === url);
        if (own !== undefined) found.resolve(own as PerformanceResourceTiming);
      });
      observer.observe({ type: "resource" });
      const timer = setTimeout(() => found.resolve(undefined), 30_000);
      const stop = (): void => {
        clearTimeout(timer);
        observer.disconnect();
      };
      const entry = found.promise.finally(stop);
      const headers: Record<string, string> = {};
      if (validator !== undefined) headers["If-None-Match"] = validator;
      let response: Response;
      let text: string;
      try {
        // A read that has not answered in a minute ends as a failed read, not a hung row.
        response = await fetch(url, {
          cache: "no-store",
          credentials: "same-origin",
          headers,
          signal: AbortSignal.timeout(60_000),
        });
        text = await response.text();
      } catch (error) {
        stop();
        return { bytes: { body: 0 }, problem: `the fetch failed: ${String(error)}`, status: 0 };
      }
      const timing = await entry;
      const answer = {
        browserMs:
          timing !== undefined && timing.requestStart > 0
            ? timing.responseEnd - timing.requestStart
            : undefined,
        bytes: {
          body: new TextEncoder().encode(text).byteLength,
          decoded: timing?.decodedBodySize,
          encoded: timing?.encodedBodySize,
          transfer: timing?.transferSize,
        },
        entryServerMs: timing?.serverTiming.find((metric) => metric.name === "app")?.duration,
        etag: response.headers.get("etag") ?? undefined,
        serverTiming: response.headers.get("server-timing") ?? undefined,
        status: response.status,
      };
      if (response.status !== 200) return answer;
      try {
        const body = JSON.parse(text) as {
          items?: { key?: unknown }[];
          limit?: number;
          offset?: number;
          total?: number;
          visible_projects?: unknown[] | null;
        };
        return {
          ...answer,
          keys:
            Array.isArray(body.items) &&
            body.items.every((item) => typeof item?.key === "string" && item.key !== "")
              ? body.items.map((item) => item.key as string)
              : undefined,
          limit: body.limit,
          offset: body.offset,
          rows: Array.isArray(body.items) ? body.items.length : undefined,
          total: body.total,
          visibleProjects: Array.isArray(body.visible_projects)
            ? body.visible_projects.length
            : undefined,
        };
      } catch (error) {
        return { ...answer, problem: `the body is no JSON: ${String(error)}` };
      }
    },
    { path, validator }
  );
}

/** A delivery-rank read for one page, with its returned keys and inherited marks. */
export interface DeliveryRankRead
  extends Pick<
    PageRead,
    "status" | "serverTiming" | "entryServerMs" | "browserMs" | "bytes" | "problem"
  > {
  readonly keys?: readonly string[];
  readonly inheritedKeys?: readonly string[];
}

/** Reads only this page's keys, with no stored validator. Its Resource Timing entry belongs
 *  to this POST alone; list and rank reads are sequential so neither clears the other's entry. */
export function readDeliveryRankPage(
  page: Page,
  keys: readonly string[]
): Promise<DeliveryRankRead> {
  return page.evaluate(async (keys) => {
    performance.clearResourceTimings();
    const url = new URL("/api/v2/delivery-rank", location.href).href;
    const found = Promise.withResolvers<PerformanceResourceTiming | undefined>();
    const observer = new PerformanceObserver((list) => {
      const own = list.getEntries().find((candidate) => candidate.name === url);
      if (own !== undefined) found.resolve(own as PerformanceResourceTiming);
    });
    observer.observe({ type: "resource" });
    const timer = setTimeout(() => found.resolve(undefined), 30_000);
    const stop = (): void => {
      clearTimeout(timer);
      observer.disconnect();
    };
    const entry = found.promise.finally(stop);
    let response: Response;
    let text: string;
    try {
      response = await fetch(url, {
        body: JSON.stringify({ issues: keys }),
        cache: "no-store",
        credentials: "same-origin",
        headers: { "Content-Type": "application/json" },
        method: "POST",
        signal: AbortSignal.timeout(60_000),
      });
      text = await response.text();
    } catch (error) {
      stop();
      return { bytes: { body: 0 }, problem: `the rank fetch failed: ${String(error)}`, status: 0 };
    }
    const timing = await entry;
    const answer = {
      browserMs:
        timing !== undefined && timing.requestStart > 0
          ? timing.responseEnd - timing.requestStart
          : undefined,
      bytes: {
        body: new TextEncoder().encode(text).byteLength,
        decoded: timing?.decodedBodySize,
        encoded: timing?.encodedBodySize,
        transfer: timing?.transferSize,
      },
      entryServerMs: timing?.serverTiming.find((metric) => metric.name === "app")?.duration,
      serverTiming: response.headers.get("server-timing") ?? undefined,
      status: response.status,
    };
    if (response.status !== 200) return answer;
    try {
      const body = JSON.parse(text) as {
        read_at?: unknown;
        unread?: unknown;
        order?: { issue?: unknown; inherits?: unknown }[];
      };
      if (
        typeof body.read_at !== "string" ||
        body.unread !== undefined ||
        !Array.isArray(body.order) ||
        !body.order.every(
          (item) => typeof item?.issue === "string" && typeof item.inherits === "boolean"
        )
      ) {
        return { ...answer, problem: "the rank answer is unread or has no complete order" };
      }
      return {
        ...answer,
        inheritedKeys: body.order
          .filter((item) => item.inherits === true)
          .map((item) => item.issue as string),
        keys: body.order.map((item) => item.issue as string),
      };
    } catch (error) {
      return { ...answer, problem: `the rank body is no JSON: ${String(error)}` };
    }
  }, keys);
}

/** The `q` quantile of `values` by nearest rank: the value at rank ceil(q * n) of the sorted
 *  values, so a p95 of 50 readings is the 48th and a p75 of 20 is the 15th. NaN of no values. */
export function nearestRank(values: readonly number[], q: number): number {
  if (values.length === 0) return Number.NaN;
  const sorted = [...values].sort((a, b) => a - b);
  return sorted[Math.min(sorted.length, Math.max(1, Math.ceil(q * sorted.length))) - 1];
}

/** Where a row's readings go: one JSON line each, appended under the row's output, under the
 *  Job's directory where it names one, and to stdout, each as it is taken. */
export class SpeedLog {
  readonly #files: readonly string[];
  readonly #directories: readonly string[];
  readonly #common: Readonly<Record<string, unknown>>;

  constructor(testInfo: TestInfo, name: string, common: Readonly<Record<string, unknown>>) {
    const kept = directoryOf("DISPATCH_E2E_SPEED_OUT");
    this.#directories = [dirname(testInfo.outputPath(`${name}.jsonl`)), ...(kept ? [kept] : [])];
    for (const directory of this.#directories) mkdirSync(directory, { recursive: true });
    this.#files = this.#directories.map((directory) => join(directory, `${name}.jsonl`));
    this.#common = {
      control: speedControl ?? "head",
      head: process.env.DISPATCH_E2E_SPEED_HEAD ?? "",
      scratch: process.env.DISPATCH_E2E_SPEED_SCRATCH ?? "",
      shape: speedShape,
      ...common,
    };
  }

  /** Appends one reading to every file and to stdout. */
  line(reading: Readonly<Record<string, unknown>>): void {
    const text = JSON.stringify({ at: new Date().toISOString(), ...this.#common, ...reading });
    for (const file of this.#files) appendFileSync(file, `${text}\n`);
    console.log(`issues-list-speed ${text}`);
  }

  /** Writes `name`.json beside the lines, and prints it. */
  json(name: string, value: object): void {
    const text = JSON.stringify({ ...this.#common, ...value }, null, 2);
    for (const directory of this.#directories) writeFileSync(join(directory, `${name}.json`), text);
    console.log(`issues-list-speed ${name} ${JSON.stringify(value)}`);
  }
}
