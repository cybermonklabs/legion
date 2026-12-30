import { execFileSync } from "node:child_process";
import { createHash } from "node:crypto";
import { appendFileSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { dirname, isAbsolute, join, resolve } from "node:path";
import { isDeepStrictEqual } from "node:util";
import { fileURLToPath } from "node:url";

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
  ISSUE_LIST_PAGE_LIMIT,
  issueListPageQuery,
  type IssuesPage,
  type ListPosition,
  nextIssueListPosition,
} from "../web/src/api/issue-list";
import { type Json200, type Op, routeUrl } from "../web/src/api/paths";
import {
  acrossParams,
  type IssuesAcrossParams,
  readIssuesAcrossAddress,
} from "../web/src/features/issues-across/issues-across-address";
import { pageRankKey } from "../web/src/features/issues-across/issues-across-rank";
import { userPreferenceStorageKey } from "../web/src/features/shell/userPreference";
import { issueProject } from "../web/src/lib/issue-key";
import { dashboardOrigin } from "./api";
import { test as dispatchTest, expect } from "./test";
import { signIn } from "./users";

export const seededSpeedTest = dispatchTest.extend({
  // biome-ignore lint/correctness/noEmptyPattern: keeping the seed takes no other fixture.
  freshDatabase: async ({}, use) => {
    await use(undefined);
  },
});

export const BOUNDS = {
  pressMs: 200,
  firstScreenMs: 2_500,
  deepServerMs: 300,
  deepBrowserRatio: 1.25,
  workRatio: 1.2,
} as const;
export const READS = 50;
export const LOADS = 20;
export const FIRST_ROW_WAIT_MS = 30_000;
export const SCROLL_ROWS = 3 * ISSUE_LIST_PAGE_LIMIT;
export const HOURS = 60 * 60_000;
export type Visit = "first" | "later";

let reviewedTree: string | undefined;

export function speedHead(): string {
  const head = process.env.DISPATCH_E2E_SPEED_HEAD ?? "";
  if (!/^[0-9a-f]{40}$/.test(head)) {
    throw new Error("DISPATCH_E2E_SPEED_HEAD must name the full reviewed source tree");
  }
  if (head !== reviewedTree) {
    const cwd = resolve(dirname(fileURLToPath(import.meta.url)), "../../..");
    execFileSync("git", ["diff", "--quiet", "--"], { cwd });
    const actual = execFileSync("git", ["write-tree"], { cwd, encoding: "utf8" }).trim();
    if (actual !== head) throw new Error(`the staged source tree is ${actual}, expected ${head}`);
    reviewedTree = actual;
  }
  return head;
}

export function speedScratch(): string {
  const scratch = process.env.DISPATCH_E2E_SPEED_SCRATCH ?? "";
  if (scratch !== "" && !/^[0-9a-f]{64}$/.test(scratch)) {
    throw new Error("DISPATCH_E2E_SPEED_SCRATCH must be the SHA-256 of the applied fault patch");
  }
  return scratch;
}

export function requireSpeedBaseline(value: unknown, expected: Readonly<Record<string, unknown>>): void {
  for (const [field, wanted] of Object.entries(expected)) {
    const actual = value === null || typeof value !== "object" ? undefined : Reflect.get(value, field);
    if (!isDeepStrictEqual(actual, wanted)) {
      throw new Error(`baseline ${field} does not match: got ${JSON.stringify(actual)}, expected ${JSON.stringify(wanted)}`);
    }
  }
}

export function expectIsolatedSpeedRun(testInfo: TestInfo, scratch = false): void {
  expect(testInfo.config.workers, "scale readings take the machine alone: --workers=1").toBe(1);
  expect(speedScratch() !== "", "the invocation uses the expected source arm").toBe(scratch);
}

export async function sampleVisits(
  browser: Browser,
  width: Width,
  take: (context: BrowserContext, visit: Visit | "prime", index: number) => Promise<void>
): Promise<void> {
  for (let index = 0; index < LOADS; index += 1) {
    const context = await readerContext(browser, width);
    try {
      await take(context, "first", index);
    } finally {
      await context.close();
    }
  }
  const context = await readerContext(browser, width);
  try {
    await take(context, "prime", 0);
    for (let index = 0; index < LOADS; index += 1) await take(context, "later", index);
  } finally {
    await context.close();
  }
}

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

export function seedCounts(scale: 1 | 10): ShapeCounts {
  return { asks: 80_000, issues: 22_123 * scale, projects: 24, sessions: 2_000 };
}

export function seedShape(scale: 1 | 10): string {
  return `seed-24x${seedCounts(scale).issues}`;
}

export function speedSeedReceipt(): {
  readonly sha256: string;
  readonly counts: ShapeCounts;
  readonly issueLinks: number;
  readonly eventActorSessions: number;
} {
  const path = process.env.DISPATCH_E2E_SPEED_SEED_REPORT ?? "";
  if (!isAbsolute(path)) throw new Error("DISPATCH_E2E_SPEED_SEED_REPORT must name the absolute dispatch-seed report");
  const report = readFileSync(path, "utf8");
  if (!/^\s*database size .+, wall time .+$/m.test(report)) {
    throw new Error("the dispatch-seed report does not record a completed seed");
  }
  const counts = {
    projects: Number(report.match(/^\s*projects +(\d+)$/m)?.[1]),
    issues: Number(report.match(/^\s*issues +(\d+)$/m)?.[1]),
    asks: Number(report.match(/^\s*asks +(\d+)$/m)?.[1]),
    sessions: Number(report.match(/^\s*filler event sessions +(\d+)$/m)?.[1]),
  };
  const issueLinks = Number(report.match(/^\s*issue_links +(\d+)$/m)?.[1]);
  const eventActorSessions = Number(
    report.match(/^\s*events with a session actor +\d+ of \d+ over (\d+) sessions$/m)?.[1]
  );
  return { sha256: createHash("sha256").update(report).digest("hex"), counts, issueLinks, eventActorSessions };
}

/** Insist on the production-shaped seed for the selected arm. */
export function shapeCounts(scale: 1 | 10): ShapeCounts {
  const given = new Map(
    (process.env.DISPATCH_E2E_SPEED_COUNTS ?? "")
      .split(",")
      .map((pair) => pair.trim().split("="))
      .filter((pair) => pair.length === 2)
      .map(([name, value]) => [name.trim(), Number(value)] as const)
  );
  const counts = seedCounts(scale);
  if (speedShape !== seedShape(scale)) {
    throw new Error(`DISPATCH_E2E_SPEED_SHAPE must be ${seedShape(scale)} for the ${scale}x arm`);
  }
  for (const [name, expected] of Object.entries(counts)) {
    if (given.get(name) !== expected) {
      throw new Error(
        `DISPATCH_E2E_SPEED_COUNTS must report ${name}=${expected} from dispatch-seed for the ${scale}x arm`
      );
    }
  }
  const receipt = speedSeedReceipt();
  requireSpeedBaseline(receipt.counts, { ...counts });
  if (scale === 1) {
    requireSpeedBaseline(receipt, { issueLinks: 19_800, eventActorSessions: 22_539 });
  }
  return counts;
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

const SPEED_READER = "alice";

/** Prime the reader's existing opt-in without visiting a page in the timed first-visit context. */
export async function readerContext(browser: Browser, width: Width): Promise<BrowserContext> {
  const context = await browser.newContext({
    ...width.context,
    baseURL: dashboardOrigin,
    storageState: {
      cookies: [],
      origins: [
        {
          origin: dashboardOrigin,
          localStorage: [
            { name: userPreferenceStorageKey(SPEED_READER, "issues.across"), value: "on" },
          ],
        },
      ],
    },
  });
  await signIn(context, SPEED_READER);
  return context;
}

export interface SpeedPopulation {
  readonly projects: readonly { project: string; total: number }[];
  readonly total: number;
  readonly open: number;
}

function seedProjects(count: number): string[] {
  return Array.from({ length: count }, (_, index) => `SEED${index + 1}`).sort();
}

export function expectSpeedPopulation(population: SpeedPopulation, counts: ShapeCounts): void {
  expect(population.projects.map(({ project }) => project), "the signed census includes every seed project")
    .toEqual(seedProjects(counts.projects));
  expect(population.projects.every(({ total }) => Number.isSafeInteger(total) && total > 0))
    .toBe(true);
  expect(population.projects.reduce((sum, { total }) => sum + total, 0)).toBe(counts.issues);
  expect(population.total).toBe(counts.issues);
  expect(Number.isSafeInteger(population.open)).toBe(true);
  expect(population.open).toBeGreaterThan(0);
  expect(population.open).toBeLessThan(population.total);
}

/** Verify the signed reader's corpus through the project and issue routes outside timed reads. */
export async function readSpeedPopulation(
  via: APIRequestContext,
  counts: ShapeCounts
): Promise<SpeedPopulation> {
  const identity = await via.get("/auth/whoami");
  if (identity.status() !== 200 || (await identity.json()).login !== SPEED_READER) {
    throw new Error(`the scale corpus must be read under ${SPEED_READER}'s cookie`);
  }
  const response = await via.get("/api/v1/projects");
  if (response.status() !== 200) throw new Error(`the scale project list answered ${response.status()}`);
  const projects = (await response.json()) as Json200<Op<"/api/v1/projects", "get">>;
  const keys = Array.isArray(projects) ? projects.map(({ key }) => key).sort() : [];
  const seeded = seedProjects(counts.projects);
  if (JSON.stringify(keys) !== JSON.stringify(seeded)) {
    throw new Error(`the reader sees projects ${keys.join(", ")}, expected ${seeded.join(", ")}`);
  }
  const seen: { project: string; total: number }[] = [];
  for (const project of keys) {
    const sample = await via.get(`/api/v1/issues?limit=1&project=${project}`);
    if (sample.status() !== 200) throw new Error(`${project}'s issue page answered ${sample.status()}`);
    const { issues, total } = (await sample.json()) as {
      issues: { key: string }[];
      total: number;
    };
    if (!Number.isSafeInteger(total) || total < 1 || issues?.length !== 1 ||
        issueProject(issues[0]!.key) !== project) {
      throw new Error(`${project} did not return an issue of its own and a positive count`);
    }
    seen.push({ project, total });
  }
  const total = seen.reduce((sum, project) => sum + project.total, 0);
  if (total !== counts.issues) {
    throw new Error(`the reader sees ${total} seeded issues, expected ${counts.issues}`);
  }
  const closed = await via.get("/api/v1/issues?limit=1&status=done");
  if (closed.status() !== 200) throw new Error(`the done-issue list answered ${closed.status()}`);
  const done: unknown = (await closed.json()).total;
  if (typeof done !== "number" || !Number.isSafeInteger(done) || done < 1 || done >= total) {
    throw new Error(`the scale corpus must contain both done and open issues, got ${String(done)} done`);
  }
  return { projects: seen, total, open: total - done };
}

const SORTS = ["rank", "priority", "updated", "created"] as const;
const GROUPS = [undefined, "project", "status", "priority"] as const;

export type ListAddress = IssuesAcrossParams;
export const defaultListAddress = readIssuesAcrossAddress(new URLSearchParams());

export interface ListKey {
  readonly sort: (typeof SORTS)[number];
  readonly group: (typeof GROUPS)[number];
}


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
  const selected = named.map((sort) =>
    sort === "-updated" ? "updated" : sort === "-created" ? "created" : sort
  );
  const unknown = selected.filter((sort) => !SORTS.some((known) => known === sort));
  if (unknown.length > 0) throw new Error(`DISPATCH_E2E_SPEED_SORTS names no sort ${unknown}`);
  return SORTS.filter((sort) => selected.length === 0 || selected.includes(sort)).flatMap((sort) =>
    GROUPS.map((group) => ({ group, sort }))
  );
}

/** The list's name in a reading: `sort=-created group=status`. */
export function listName(list: ListKey): string {
  const { sort } = acrossParams({ ...defaultListAddress, ...list });
  return `sort=${sort} group=${list.group ?? "none"}`;
}

export function listPath(address: ListAddress, position: ListPosition = 0): string {
  return routeUrl("/api/v2/issues", {}, issueListPageQuery(ISSUE_LIST_PAGE_LIMIT, position, acrossParams(address)));
}

interface DepthPosition {
  readonly position: ListPosition;
  readonly boundaryKey?: string;
}

export async function positionAtDepth(
  via: APIRequestContext,
  address: ListAddress,
  depth: number,
  total: number
): Promise<DepthPosition> {
  if (depth === 0) return { position: 0 };
  const offset = depth - 1;
  const path = routeUrl("/api/v2/issues", {}, issueListPageQuery(1, offset, acrossParams(address)));
  const response = await via.get(path);
  if (response.status() !== 200) {
    throw new Error(`the cursor seed at depth ${depth} answered ${response.status()}: ${path}`);
  }
  const answer = (await response.json()) as IssuesPage;
  if (answer.total !== total) {
    throw new Error(
      `the cursor seed at depth ${depth} counted ${answer.total}, expected ${total}: ${path}`
    );
  }
  const boundaryKey = answer.items?.[0]?.key;
  const position = nextIssueListPosition(answer);
  if (
    answer.offset !== offset ||
    answer.limit !== 1 ||
    answer.items?.length !== 1 ||
    !boundaryKey ||
    typeof position !== "object" ||
    position.offset !== depth ||
    !position.cursor
  ) {
    throw new Error(`the cursor seed at depth ${depth} did not return its row and list position: ${path}`);
  }
  return { position, boundaryKey };
}

/** The list a wire URL belongs to, including the descending timestamp sorts. */
export function listOfUrl(url: URL): ListKey | undefined {
  const sort = SORTS.find((known) =>
    acrossParams({ ...defaultListAddress, sort: known }).sort === url.searchParams.get("sort")
  );
  const group = GROUPS.find((known) => known === (url.searchParams.get("group") ?? undefined));
  return sort === undefined || (group === undefined && url.searchParams.has("group"))
    ? undefined
    : { group, sort };
}

export type PagePosition = "first" | "deep" | "terminal";

/** One page c-fast reads 50 times, with its depth and number of rows. */
export interface MeasuredPage {
  readonly position: PagePosition;
  readonly depth: number;
  readonly rows: number;
}

/** The measured pages of a list of `total` rows at the list's limit: the first page, the
 *  deepest full page, and, where the last page holds fewer rows than the limit, that terminal
 *  page. A list too short to have a full page below its first has no deep page to measure. */
export function measuredPages(total: number): MeasuredPage[] {
  const last = Math.floor((total - 1) / ISSUE_LIST_PAGE_LIMIT) * ISSUE_LIST_PAGE_LIMIT;
  const terminalRows = total - last;
  const deepest = terminalRows === ISSUE_LIST_PAGE_LIMIT ? last : last - ISSUE_LIST_PAGE_LIMIT;
  if (deepest < ISSUE_LIST_PAGE_LIMIT) {
    throw new Error(`a list of ${total} rows has no full page below its first to measure`);
  }
  const pages: MeasuredPage[] = [
    { depth: 0, position: "first", rows: ISSUE_LIST_PAGE_LIMIT },
    { depth: deepest, position: "deep", rows: ISSUE_LIST_PAGE_LIMIT },
  ];
  if (terminalRows < ISSUE_LIST_PAGE_LIMIT)
    pages.push({ depth: last, position: "terminal", rows: terminalRows });
  return pages;
}

export async function sampleListPositions(
  via: APIRequestContext,
  address: ListAddress,
  pages: readonly MeasuredPage[],
  total: number,
  read: (sample: {
    measured: MeasuredPage;
    index: number;
    round: number;
    path: string;
    cursor: string | null;
    boundaryKey: string | undefined;
  }) => Promise<void>
): Promise<void> {
  const positions: DepthPosition[] = [];
  for (const page of pages) positions.push(await positionAtDepth(via, address, page.depth, total));
  for (let round = 0; round < READS; round += 1) {
    for (const [index, measured] of pages.entries()) {
      const { position, boundaryKey } = positions[index]!;
      await read({
        measured,
        index,
        round,
        path: listPath(address, position),
        cursor: typeof position === "number" ? null : position.cursor,
        boundaryKey,
      });
    }
  }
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
  readonly etag?: string;
  readonly serverTiming?: string;
  readonly entryServerMs?: number;
  readonly nextCursor?: string | null | undefined;
  readonly browserMs?: number;
  readonly bytes: {
    readonly body: number;
    readonly transfer?: number;
    readonly encoded?: number;
    readonly decoded?: number;
  };
  readonly problem?: string;
}

export function timingProblem(
  read: Pick<PageRead, "status" | "bytes" | "problem" | "serverTiming" | "entryServerMs" | "browserMs">
): string | undefined {
  if (read.problem !== undefined) return read.problem;
  if (read.status !== 200) return `answered ${read.status}`;
  if (read.bytes.body <= 0) return "answered an empty body";
  const serverMs = appDuration(read.serverTiming);
  if (serverMs === undefined || !Number.isFinite(serverMs)) return "no Server-Timing app duration";
  if (read.entryServerMs === undefined || Math.abs(read.entryServerMs - serverMs) > 0.001) {
    return "Resource Timing and the response disagree on the server time";
  }
  if (read.browserMs === undefined || !Number.isFinite(read.browserMs) || read.browserMs < 0) {
    return "no valid browser time for this fetch";
  }
  return undefined;
}

export function pageReadingProblem(
  read: PageRead,
  page: MeasuredPage,
  total: number,
  projects: ReadonlySet<string>,
  boundaryKey: string | undefined
): string | undefined {
  const timing = timingProblem(read);
  if (timing !== undefined) return timing;
  if (read.rows !== page.rows) return `held ${read.rows} rows, not ${page.rows}`;
  if (read.keys?.length !== page.rows || new Set(read.keys).size !== page.rows) {
    return "did not hold its distinct issue keys";
  }
  if (read.limit !== ISSUE_LIST_PAGE_LIMIT) return `answered limit ${read.limit}, not ${ISSUE_LIST_PAGE_LIMIT}`;
  const hasMore = page.depth + page.rows < total;
  if (hasMore ? !read.nextCursor : read.nextCursor !== null) return "answered the wrong continuation";
  if (read.total !== total) return `counted ${read.total} issues, not ${total}`;
  if (read.offset !== 0) return `answered offset ${read.offset}, not 0`;
  if (read.keys.some((key) => !projects.has(issueProject(key)))) {
    return "included a key outside the signed reader's seeded projects";
  }
  if (boundaryKey !== undefined && read.keys.includes(boundaryKey)) {
    return `the continuation repeated its boundary issue ${boundaryKey}`;
  }
  return undefined;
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
          next_cursor?: string | null;
          offset?: number;
          total?: number;
        };
        return {
          ...answer,
          keys:
            Array.isArray(body.items) &&
            body.items.every((item) => typeof item?.key === "string" && item.key !== "")
              ? body.items.map((item) => item.key as string)
              : undefined,
          limit: body.limit,
          nextCursor: body.next_cursor,
          offset: body.offset,
          rows: Array.isArray(body.items) ? body.items.length : undefined,
          total: body.total,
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
  const queryKey = pageRankKey(SPEED_READER, { items: keys.map((key) => ({ key })) });
  if (queryKey === undefined) throw new Error("the measured list page has no rank request");
  return page.evaluate(async (issues) => {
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
        body: JSON.stringify({ issues }),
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
  }, [...queryKey[2]]);
}

/** The `q` quantile of `values` by nearest rank: the value at rank ceil(q * n) of the sorted
 *  values, so a p95 of 50 readings is the 48th and a p75 of 20 is the 15th. NaN of no values. */
export function nearestRank(values: readonly number[], q: number): number {
  if (values.length === 0) return Number.NaN;
  const sorted = [...values].sort((a, b) => a - b);
  return sorted[Math.min(sorted.length, Math.max(1, Math.ceil(q * sorted.length))) - 1];
}

export function p75(values: readonly (number | null | undefined)[]): number {
  return nearestRank(values.map((value) => value ?? Number.POSITIVE_INFINITY), 0.75);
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
      head: speedHead(),
      scratch: speedScratch(),
      shape: speedShape,
      seedReport: speedSeedReceipt().sha256,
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
