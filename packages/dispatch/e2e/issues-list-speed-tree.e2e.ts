/** c-fast-tree: Roots only and Whole subtree of t0 at both R2 widths.
 *  The builds Job writes the database and manifest before Playwright starts. Without both
 *  inputs every describe skips, so the ordinary browser lane takes no performance readings.
 *  Each page is read as W7 reads it, using offset zero for the first and the server cursor
 *  from the preceding row for each later page.
 *  @stack real list pages, delivery-rank explanations and live events come from the server */
import { readFileSync } from "node:fs";
import { isAbsolute } from "node:path";
import { setTimeout as sleep } from "node:timers/promises";

import { readIssuesAcrossAddress } from "../web/src/features/issues-across/issues-across-address";
import {
  cursorAtDepth,
  appDuration,
  type DeliveryRankRead,
  type ListAddress,
  LIST_LIMIT,
  listPath,
  type MeasuredPage,
  measuredPages,
  nearestRank,
  type PageRead,
  readDeliveryRankPage,
  readerContext,
  readInput,
  readListPage,
  type ShapeCounts,
  SpeedLog,
  shapeCounts,
  underR2,
  WIDTHS,
  type Width,
  workMode,
} from "./issues-list-speed";
import {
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
import type { SpeedTreeManifest } from "./seed-speed-tree";
import {
  type Browser,
  type BrowserContext,
  test as dispatchTest,
  expect,
  type Page,
  type Request,
  type Response,
  type TestInfo,
} from "./test";
import { expectQueriesSettled, LOAD_QUIET_MS, watchApiRequests } from "./traffic";

const test = dispatchTest.extend({
  // The automatic fixture keeps its ordering but never empties the Job's seeded database.
  // biome-ignore lint/correctness/noEmptyPattern: retaining the seed needs no other fixture.
  freshDatabase: async ({}, use) => {
    await use(undefined);
  },
});

const CONTROLS = ["a-subtree-server", "b-all-loaded-keys", "c-rank-blocks-first-row"] as const;
type Control = (typeof CONTROLS)[number];
const control: Control | undefined = (() => {
  const value = (process.env.DISPATCH_E2E_SPEED_TREE_CONTROL ?? "").trim();
  if (value === "") return undefined;
  const known = CONTROLS.find((candidate) => candidate === value);
  if (known === undefined) {
    throw new Error(`unknown DISPATCH_E2E_SPEED_TREE_CONTROL=${value}; use ${CONTROLS.join(", ")}`);
  }
  return known;
})();
const manifestPath = (process.env.DISPATCH_E2E_SPEED_TREE_MANIFEST ?? "").trim();
const hasShape = (process.env.DISPATCH_E2E_SPEED_SHAPE ?? "").trim() !== "";
const SKIP = "c-fast-tree needs DISPATCH_E2E_SPEED_SHAPE, its tree manifest and its selected mode";
const LISTS = ["roots", "subtree"] as const;
type ListName = (typeof LISTS)[number];
type Visit = "first" | "later";
const READS = 50;
const LOADS = 20;
const SCROLL_ROWS = 3 * LIST_LIMIT;
const WAIT_MS = 30_000;
const HOURS = 60 * 60_000;
const BOUNDS = {
  serverMs: 300,
  browserRatio: 1.25,
  screenMs: 2_500,
  pressMs: 200,
  workRatio: 1.2,
};

function runs(mode: Control | undefined): boolean {
  return hasShape && manifestPath !== "" && control === mode;
}

function isolated(testInfo: TestInfo, mode?: Control): void {
  expect(testInfo.config.workers, "c-fast-tree takes the machine alone: --workers=1").toBe(1);
  if (mode !== undefined) {
    expect(
      process.env.DISPATCH_E2E_SPEED_SCRATCH,
      "the matching scratch source build is required"
    ).toBe(mode);
  }
}

function manifest(): SpeedTreeManifest {
  if (!isAbsolute(manifestPath)) {
    throw new Error("DISPATCH_E2E_SPEED_TREE_MANIFEST must be an absolute JSON file path");
  }
  const value = JSON.parse(readFileSync(manifestPath, "utf8")) as SpeedTreeManifest;
  for (const field of [
    "rootsTotal",
    "browserRootsTotal",
    "subtreeTotal",
    "treeIssues",
    "inheritedIssues",
    "seedIssues",
    "totalIssues",
  ] as const) {
    expect(Number.isSafeInteger(value[field]), `${field} is a whole count`).toBe(true);
    expect(value[field], `${field} is positive`).toBeGreaterThan(0);
  }
  expect(value.rootKey, "the manifest names t0's real issue key").toMatch(/^[A-Z][A-Z0-9]*-\d+$/);
  expect(value.maxDepth).toBe(4);
  expect([1, 10]).toContain(value.scale);
  expect(value.subtreeTotal).toBe(2_031 * value.scale);
  expect(value.treeIssues).toBe(value.subtreeTotal + 1);
  expect(value.totalIssues).toBe(value.seedIssues + 2_600 * value.scale);
  expect(value.inheritedIssues).toBeGreaterThanOrEqual(1_500 * value.scale);
  expect(Array.isArray(value.projects)).toBe(true);
  expect(new Set(value.projects).size).toBeGreaterThanOrEqual(3);
  for (const name of LISTS) {
    expect(value.witnesses[name].length, `${name} has first-screen rank witnesses`).toBeGreaterThan(
      0
    );
    measuredPages(name === "roots" ? value.rootsTotal : value.subtreeTotal);
  }
  return value;
}

function countsFor(tree: SpeedTreeManifest): ShapeCounts {
  const counts = shapeCounts(tree.scale);
  expect(counts.issues, "shape counts describe dispatch-seed before the API addition").toBe(
    tree.seedIssues
  );
  expect(counts.projects).toBeGreaterThanOrEqual(tree.projects.length);
  return { ...counts, issues: tree.totalIssues };
}

interface Target {
  readonly name: ListName;
  readonly route: string;
  readonly total: number;
  /** The list's address in board order with no grouping. */
  readonly address: ListAddress;
}

function target(name: ListName, tree: SpeedTreeManifest): Target {
  if (name === "roots") {
    expect(tree.browserRootsTotal, "W7 Roots must include the original full roots population").toBe(
      tree.rootsTotal
    );
  }
  const query = new URLSearchParams(
    name === "roots" ? { roots: "1" } : { parent: tree.rootKey, subtree: "1" }
  );
  return {
    address: readIssuesAcrossAddress(query),
    name,
    route: `/issues?${query}`,
    total: name === "roots" ? tree.rootsTotal : tree.subtreeTotal,
  };
}

function sameKeys(left: readonly string[], right: readonly string[]): boolean {
  return left.length === right.length && left.every((key, index) => key === right[index]);
}

function issueKeys(value: unknown): string[] {
  if (!Array.isArray(value) || !value.every((key) => typeof key === "string" && key !== "")) {
    throw new Error("keys must be an array of nonempty strings");
  }
  if (new Set(value).size !== value.length) throw new Error("keys must not repeat an issue");
  return value;
}

/** Browser request start is absolute; responseEnd is milliseconds relative to that start. */
interface BrowserTiming {
  readonly startTime: number;
  readonly responseEnd: number;
}

interface AnsweredPage {
  readonly url: string;
  readonly list: string;
  readonly cursor: string | undefined;
  /** Undefined for direct depth reads with no preceding page in this browser. */
  readonly place: number | undefined;
  readonly triage: boolean;
  status?: number;
  /** The complete list page in its wire order. */
  keys?: readonly string[];
  next?: string | null;
  networkTiming?: BrowserTiming;
}
interface RankRequest {
  readonly body: string | null;
  /** Canonical list from the address when the POST was sent, not the last observed GET. */
  readonly list: string;
  keys?: readonly string[];
  status?: number;
  inherited?: readonly string[];
  networkTiming?: BrowserTiming;
}
interface PageTraffic {
  readonly pages: readonly AnsweredPage[];
  readonly ranks: readonly RankRequest[];
  readonly errors: readonly string[];
}

function searchKey(query: URLSearchParams): string {
  const sorted = new URLSearchParams(query);
  sorted.sort();
  return sorted.toString();
}

function listIdentity(url: URL): string {
  const query = new URLSearchParams(url.search);
  query.delete("limit");
  query.delete("offset");
  query.delete("cursor");
  return searchKey(query);
}

function placeOf(pages: readonly AnsweredPage[], index: number): number | undefined {
  const { list } = pages[index]!;
  let place = 0;
  for (let at = index; at >= 0; place += 1) {
    const { cursor } = pages[at]!;
    if (cursor === undefined) return place;
    at = pages.findLastIndex(
      (page, earlier) => earlier < at && page.list === list && page.next === cursor
    );
  }
  return undefined;
}

/** Captures actual wire bodies and browser clocks. Page eligibility is decided after collection
 *  by completion before the POST started, not by headers or Node's body-read completion. */
function watchPageKeys(page: Page, list: Target, projects: number) {
  const pages: AnsweredPage[] = [];
  const ranks: RankRequest[] = [];
  const errors: string[] = [];
  const byRequest = new Map<Request, AnsweredPage | RankRequest>();
  const pending = new Set<Request>();
  const bodies: Promise<void>[] = [];
  let lastActivity = Date.now();
  const sent = (request: Request): void => {
    const url = new URL(request.url());
    if (!["/api/v2/issues", "/api/v2/delivery-rank"].includes(url.pathname)) return;
    lastActivity = Date.now();
    pending.add(request);
    try {
      if (url.pathname === "/api/v2/issues") {
        const triage = url.searchParams.get("status") === "triage";
        const address: ListAddress = triage ? { ...list.address, view: "triage" } : list.address;
        const cursor = url.searchParams.get("cursor") ?? undefined;
        const expected = new URL(listPath(address, cursor), url.origin);
        if (
          request.method() !== "GET" ||
          cursor === "" ||
          searchKey(url.searchParams) !== searchKey(expected.searchParams)
        ) {
          throw new Error(`not one board-ordered, ungrouped page: ${url}`);
        }
        const at = pages.length;
        const record: AnsweredPage = {
          cursor,
          list: listIdentity(url),
          get place() {
            return placeOf(pages, at);
          },
          triage,
          url: request.url(),
        };
        pages.push(record);
        byRequest.set(request, record);
      } else {
        const pageUrl = new URL(page.url());
        // Depth rows mount only this icon; their explicit target is their sole list identity.
        // Mounted app rows instead use the current address, including cached view returns.
        const address =
          pageUrl.pathname === "/favicon.svg"
            ? list.address
            : readIssuesAcrossAddress(pageUrl.searchParams);
        const current = new URL(listPath(address), pageUrl);
        const record: RankRequest = {
          list: listIdentity(current),
          body: request.postData(),
        };
        ranks.push(record);
        byRequest.set(request, record);
        if (request.method() !== "POST" || url.search !== "") {
          throw new Error(`not the page-key POST: ${request.method()} ${url}`);
        }
        const parsed = JSON.parse(record.body ?? "") as { issues?: unknown };
        if (
          parsed === null ||
          typeof parsed !== "object" ||
          Object.keys(parsed).join() !== "issues"
        ) {
          throw new Error("the rank body must contain only issues");
        }
        record.keys = issueKeys(parsed.issues);
        if (record.keys.length === 0) throw new Error("the rank body names no keys");
      }
    } catch (error) {
      errors.push(String(error));
    }
  };
  page.on("request", sent);
  const answered = (response: Response): void => {
    if (response.status() >= 400) errors.push(`${response.status()} ${response.url()}`);
    const record = byRequest.get(response.request());
    if (record === undefined) return;
    record.status = response.status();
    bodies.push(
      (async () => {
        if (response.status() !== 200) throw new Error(`${response.status()} ${response.url()}`);
        const body = await response.json();
        if ("triage" in record) {
          const items = Array.isArray(body.items) ? body.items : undefined;
          const keys = issueKeys(items?.map((item: { key: unknown }) => item?.key));
          if (
            body.offset !== 0 ||
            body.limit !== LIST_LIMIT ||
            keys.length > LIST_LIMIT ||
            !(
              body.next_cursor === null ||
              (typeof body.next_cursor === "string" && body.next_cursor !== "")
            ) ||
            !Array.isArray(body.visible_projects) ||
            body.visible_projects.length !== projects ||
            (!record.triage && body.total !== list.total)
          ) {
            throw new Error(
              `invalid list envelope: total ${body.total}, expected ${list.total} for ${response.url()}`
            );
          }
          record.keys = keys;
          record.next = body.next_cursor;
        } else {
          if (
            typeof body.read_at !== "string" ||
            body.unread !== undefined ||
            !Array.isArray(body.order) ||
            !Array.isArray(body.stack_lending) ||
            !body.order.every(
              (entry: { inherits: unknown }) => typeof entry?.inherits === "boolean"
            )
          ) {
            throw new Error("the rank endpoint answered unread or invalid metadata");
          }
          const keys = issueKeys(body.order.map((entry: { issue: unknown }) => entry?.issue));
          if (!sameKeys([...keys].sort(), [...(record.keys ?? [])].sort())) {
            throw new Error("the rank answer does not cover exactly its request's keys");
          }
          record.inherited = body.order
            .filter((entry: { inherits: boolean }) => entry.inherits)
            .map((entry: { issue: string }) => entry.issue);
        }
      })().catch((error: unknown) => {
        errors.push(String(error));
      })
    );
  };
  page.on("response", answered);
  const finished = (request: Request): void => {
    const record = byRequest.get(request);
    if (record !== undefined) {
      const { startTime, responseEnd } = request.timing();
      record.networkTiming = { startTime, responseEnd };
    }
    if (pending.delete(request)) lastActivity = Date.now();
  };
  const failed = (request: Request): void => {
    if (pending.has(request)) errors.push(`${request.failure()?.errorText} ${request.url()}`);
    finished(request);
  };
  const scriptError = (error: Error): void => {
    errors.push(error.message);
  };
  page.on("requestfinished", finished);
  page.on("requestfailed", failed);
  page.on("pageerror", scriptError);
  return {
    pages,
    ranks,
    async finish(): Promise<PageTraffic> {
      await expect
        .poll(() => pending.size === 0 && Date.now() - lastActivity >= LOAD_QUIET_MS, {
          timeout: WAIT_MS,
          message: "list and rank reads must finish before their page-key assertions",
        })
        .toBe(true);
      await Promise.all(bodies);
      page.off("request", sent);
      page.off("response", answered);
      page.off("requestfinished", finished);
      page.off("requestfailed", failed);
      page.off("pageerror", scriptError);
      return { errors, pages, ranks };
    },
  };
}

/** Each page keeps its latest completed GET in this POST's canonical list: a page of the list's
 *  chain by its place, and a direct depth read by its server cursor. A pending refetch leaves
 *  the previous completed page available. */
function completedRankPages(rank: RankRequest, pages: readonly AnsweredPage[]): AnsweredPage[] {
  const startedAt = rank.networkTiming?.startTime ?? -1;
  if (startedAt <= 0) return [];
  const latest = new Map<string, AnsweredPage>();
  for (const page of pages) {
    const timing = page.networkTiming;
    if (
      page.list !== rank.list ||
      page.status !== 200 ||
      page.keys === undefined ||
      timing === undefined ||
      timing.startTime <= 0 ||
      timing.responseEnd < 0
    ) {
      continue;
    }
    const completedAt = timing.startTime + timing.responseEnd;
    if (completedAt > startedAt) continue;
    const place = page.place;
    const slot = place === undefined ? `cursor=${page.cursor}` : `place=${place}`;
    const previous = latest.get(slot)?.networkTiming;
    if (previous === undefined || completedAt >= previous.startTime + previous.responseEnd) {
      latest.set(slot, page);
    }
  }
  return [...latest.values()];
}

/** A control may invert only the per-page assertion, never transport or answer validity. */
function expectPageKeys(traffic: PageTraffic, joinedControl = false): void {
  expect(traffic.errors, "no endpoint or script error may impersonate a source fault").toEqual([]);
  expect(traffic.pages.length, "the page really read the selected list").toBeGreaterThan(0);
  expect(traffic.ranks.length, "the page really read delivery-rank").toBeGreaterThan(0);
  for (const read of [...traffic.pages, ...traffic.ranks]) {
    const timing = read.networkTiming;
    expect(timing, "every captured read has its completed browser timing").toBeDefined();
    expect(Number.isFinite(timing?.startTime), "the browser start is finite").toBe(true);
    expect(timing!.startTime, "the browser start is absolute").toBeGreaterThan(0);
    expect(Number.isFinite(timing?.responseEnd), "the browser completion is finite").toBe(true);
    expect(timing!.responseEnd, "the browser completed the read").toBeGreaterThanOrEqual(0);
  }
  for (const page of traffic.pages) {
    expect(page.status, page.url).toBe(200);
    expect(page.keys, "every answered page has its complete ordered keys").toBeDefined();
  }
  let joined = 0;
  for (const rank of traffic.ranks) {
    expect(rank.status, "every captured rank request answered successfully").toBe(200);
    expect(rank.keys).toBeDefined();
    expect(rank.inherited, "every rank request returned usable metadata").toBeDefined();
    const keys = rank.keys!;
    const answered = completedRankPages(rank, traffic.pages);
    const matching = answered.filter((answer) => sameKeys([...(answer.keys ?? [])].sort(), keys));
    const matches = matching.length > 0;
    if (joinedControl && !matches) {
      const distinct = new Map(answered.map((answer) => [JSON.stringify(answer.keys), answer]));
      const covered = [...distinct.values()].filter((answer) =>
        answer.keys?.every((key) => keys.includes(key))
      );
      expect(keys.length, "the caught fault names more than one page").toBeGreaterThan(LIST_LIMIT);
      expect(
        covered.length,
        "the request contains at least two answered pages"
      ).toBeGreaterThanOrEqual(2);
      const union = new Set(covered.flatMap((answer) => answer.keys ?? []));
      expect([...keys].sort(), "no invented keys impersonate all-loaded-keys").toEqual(
        [...union].sort()
      );
      joined += 1;
    } else {
      expect(keys.length, "a rank request names at most one page").toBeLessThanOrEqual(LIST_LIMIT);
      expect(matches, `rank request ${JSON.stringify(keys)} names exactly one answered page`).toBe(
        true
      );
      expect(matching, "exactly one currently loaded page matches the rank keys").toHaveLength(1);
    }
  }
  if (joinedControl) {
    expect(joined, "the per-page check caught the planted joined request").toBeGreaterThan(0);
  }
}

function timingProblem(read: DeliveryRankRead): string | undefined {
  if (read.problem !== undefined) return read.problem;
  if (read.status !== 200 || read.bytes.body <= 0) return "not a 200 with a body";
  const server = appDuration(read.serverTiming);
  if (server === undefined || !Number.isFinite(server)) return "no Server-Timing app duration";
  if (read.entryServerMs === undefined || Math.abs(read.entryServerMs - server) > 0.001) {
    return "Resource Timing and the response disagree on the server time";
  }
  if (read.browserMs === undefined || !Number.isFinite(read.browserMs) || read.browserMs < 0) {
    return "no valid browser time for this fetch";
  }
  return undefined;
}

/** Validate the count, unique keys and continuation for this exact measured position. */
function pageProblem(read: PageRead, position: MeasuredPage, list: Target): string | undefined {
  const timing = timingProblem(read);
  if (timing !== undefined) return timing;
  const rows = position.rows;
  const hasMore = position.depth + rows < list.total;
  if (
    read.rows !== rows ||
    read.offset !== 0 ||
    read.limit !== LIST_LIMIT ||
    (hasMore ? !read.nextCursor : read.nextCursor !== null) ||
    read.total !== list.total ||
    read.keys?.length !== rows ||
    new Set(read.keys).size !== rows
  ) {
    return "the page's rows, keys or envelope differ from the measured position";
  }
  return undefined;
}

/** No mounted app, no writer, and no pooling across widths, lists or page positions. */
async function pagesAtDepth(
  browser: Browser,
  testInfo: TestInfo,
  width: Width,
  name: ListName,
  mode?: "a-subtree-server"
): Promise<void> {
  isolated(testInfo, mode);
  const tree = manifest();
  expect(tree.scale, "page-depth proof uses the ten-times tree").toBe(10);
  const counts = countsFor(tree);
  const list = target(name, tree);
  const positions = measuredPages(list.total);
  if (name === "subtree") {
    expect(
      positions.map((page) => page.position),
      "the subtree exercises a partial last page"
    ).toEqual(["first", "deep", "terminal"]);
  }
  const log = new SpeedLog(testInfo, `tree-pages-${name}-${width.name}`, {
    control: mode ?? "head",
    list: name,
    width: width.name,
  });
  const context = await readerContext(browser, width);
  try {
    const page = await context.newPage();
    await underR2(page, width);
    const traffic = watchPageKeys(page, list, counts.projects);
    let listAnswers = 0;
    let listTimed = 0;
    let rankAnswers = 0;
    let rankTimed = 0;
    const headers: Promise<void>[] = [];
    const validators: string[] = [];
    page.on("request", (request) => {
      const path = new URL(request.url()).pathname;
      if (path !== "/api/v2/issues" && path !== "/api/v2/delivery-rank") return;
      const sent = request.headers();
      if (sent["if-none-match"] !== undefined || sent["if-modified-since"] !== undefined) {
        validators.push(request.url());
      }
    });
    page.on("response", (response) => {
      const path = new URL(response.url()).pathname;
      if (path !== "/api/v2/issues" && path !== "/api/v2/delivery-rank") return;
      if (path === "/api/v2/issues") listAnswers += 1;
      else rankAnswers += 1;
      headers.push(
        response.headerValue("server-timing").then((header) => {
          if (appDuration(header) === undefined) return;
          if (path === "/api/v2/issues") listTimed += 1;
          else rankTimed += 1;
        })
      );
    });
    await page.goto("/favicon.svg");
    const cursors: (string | undefined)[] = [];
    for (const position of positions) {
      cursors.push(
        position.depth === 0
          ? undefined
          : await cursorAtDepth(context.request, list.address, position.depth, list.total)
      );
    }
    const samples = positions.map(() => ({
      listServer: [] as number[],
      listBrowser: [] as number[],
      rankServer: [] as number[],
      rankBrowser: [] as number[],
      problems: [] as string[],
      statuses: [] as number[],
      rankStatuses: [] as number[],
    }));
    for (let round = 0; round < READS; round += 1) {
      for (const [index, position] of positions.entries()) {
        const cursor = cursors[index];
        // This completed HTTP read measures one response, not an instantaneous DOM state.
        const read = await readListPage(page, listPath(list.address, cursor));
        const problem = pageProblem(read, position, list);
        const into = samples[index]!;
        into.statuses.push(read.status);
        log.line({ kind: "page-read", round, ...position, cursor: cursor ?? null, ...read, problem });
        if (problem !== undefined) into.problems.push(problem);
        else {
          into.listServer.push(appDuration(read.serverTiming)!);
          into.listBrowser.push(read.browserMs!);
        }
        // W7 sends the full page's keys in lexicographic order.
        const own = read.keys === undefined ? undefined : [...read.keys].sort();
        // The wire capture below checks this POST's body against this exact page, not just
        // any page of the run. A missing list body cannot become an empty-rank reading.
        expect(own, "each measured list read supplies the next rank POST's keys").toBeDefined();
        const before = traffic.ranks.length;
        // This completed POST measures one response, not an instantaneous DOM state.
        const rank = await readDeliveryRankPage(page, own!);
        const rankProblem =
          timingProblem(rank) ??
          (sameKeys([...(rank.keys ?? [])].sort(), own!)
            ? undefined
            : "rank answer named another set of keys");
        log.line({
          kind: "rank-read",
          round,
          ...position,
          cursor: cursor ?? null,
          ...rank,
          problem: rankProblem,
        });
        into.rankStatuses.push(rank.status);
        if (rankProblem !== undefined) into.problems.push(rankProblem);
        else {
          into.rankServer.push(appDuration(rank.serverTiming)!);
          into.rankBrowser.push(rank.browserMs!);
        }
        expect(traffic.ranks.length, "one actual POST for each measured page read").toBe(
          before + 1
        );
        expect(
          traffic.ranks[before]?.keys,
          "this POST names exactly this read's sorted page keys"
        ).toEqual(own);
      }
    }
    const captured = await traffic.finish();
    await Promise.all(headers);
    const reads = READS * positions.length;
    const summary = positions.map((position, index) => {
      const taken = samples[index]!;
      return {
        ...position,
        cursor: cursors[index] ?? null,
        problems: taken.problems,
        statuses: taken.statuses,
        rankStatuses: taken.rankStatuses,
        readings: taken.listServer.length,
        rankReadings: taken.rankServer.length,
        serverP95: nearestRank(taken.listServer, 0.95),
        browserP95: nearestRank(taken.listBrowser, 0.95),
        rankServerP95: nearestRank(taken.rankServer, 0.95),
        rankBrowserP95: nearestRank(taken.rankBrowser, 0.95),
      };
    });
    log.json(`tree-pages-summary-${name}-${width.name}`, {
      reads,
      listAnswers,
      listTimed,
      rankAnswers,
      rankTimed,
      positions: summary,
    });
    expect(validators, "no measured fetch sends a stored validator").toEqual([]);
    expectPageKeys(captured);
    expect(listAnswers).toBe(reads);
    expect(listTimed, "the server timed every list answer").toBe(reads);
    expect(rankAnswers).toBe(reads);
    expect(rankTimed, "the server timed every rank answer").toBe(reads);
    const first = summary[0]!;
    for (const at of summary) {
      const where = `${name} ${width.name} ${at.position} depth=${at.depth}`;
      expect.soft(at.problems, where).toEqual([]);
      expect.soft(at.readings, `${where}: 50 valid list readings`).toBe(READS);
      expect
        .soft(at.statuses, `${where}: every list response is 200`)
        .toEqual(Array(READS).fill(200));
      expect.soft(at.rankReadings, `${where}: 50 valid rank readings`).toBe(READS);
      expect
        .soft(at.rankStatuses, `${where}: every rank response is 200`)
        .toEqual(Array(READS).fill(200));
      expect
        .soft(at.rankServerP95, `${where}: delivery-rank server p95`)
        .toBeLessThanOrEqual(BOUNDS.serverMs);
      if (mode === "a-subtree-server") {
        expect
          .soft(at.serverP95, `${where}: the scratch server fails even the first page`)
          .toBeGreaterThan(BOUNDS.serverMs);
      } else if (at.position !== "first") {
        expect.soft(at.serverP95, `${where}: list server p95`).toBeLessThanOrEqual(BOUNDS.serverMs);
        expect
          .soft(at.browserP95, `${where}: browser p95 relative to this list's first page`)
          .toBeLessThanOrEqual(BOUNDS.browserRatio * first.browserP95);
      }
    }
  } finally {
    await context.close();
  }
}

/** Wait after measureLoad so the pending metadata cannot move the first-row time. */
async function inheritedMarks(page: Page): Promise<void> {
  const mark = page
    .locator("[data-issue-row]")
    .getByText(/^Ranked by /)
    .first();
  await expect(mark).toBeVisible({ timeout: WAIT_MS });
  await expect(mark).toBeInViewport();
  await expect(mark.getByRole("link")).toHaveCount(1);
}

async function presses(page: Page): Promise<Record<string, PressReading>> {
  const [first, second, third] = await settledRowKeys(page);
  if (third === undefined) throw new Error("the first screen needs three rows for its presses");
  // The settled first row is mounted; this measures its actual click point outside every link.
  const point = await pointOutsideLinks(page, first!);
  if (point === undefined) throw new Error(`no point outside links in ${first}`);
  const click = await timePress(page, { type: "pointerdown" }, { key: first!, kind: "focus" }, () =>
    page.mouse.click(point.x, point.y)
  );
  const j = await timePress(
    page,
    { key: "j", type: "keydown" },
    { key: second!, kind: "focus" },
    () => page.keyboard.press("j")
  );
  const shiftJ = await timePress(
    page,
    { key: "J", shiftKey: true, type: "keydown" },
    { above: third, below: second!, kind: "order" },
    () => page.keyboard.press("Shift+J")
  );
  const before = await settledRowKeys(page);
  const view = await timePress(
    page,
    { type: "pointerdown" },
    { before, kind: "view", name: "Triage" },
    () =>
      page
        .getByRole("group", { name: "Issues view" })
        .getByRole("button", { exact: true, name: "Triage" })
        .click()
  );
  return { click, j, shiftJ, view };
}

interface LoadRecord extends LoadReading {
  readonly visit: Visit;
  readonly presses: Readonly<Record<string, PressReading>>;
}

async function loadOnce(
  context: BrowserContext,
  width: Width,
  list: Target,
  projects: number,
  blocked: boolean
) {
  const page = await context.newPage();
  let held = 0;
  try {
    await underR2(page, width);
    await installProbes(page);
    const traffic = watchPageKeys(page, list, projects);
    if (blocked) {
      await page.route(
        (url) => url.pathname === "/api/v2/delivery-rank",
        async (route) => {
          if (route.request().method() === "POST") {
            held += 1;
            // Control (c) delays this real rank POST three seconds before it reaches the server.
            await sleep(3_000);
          }
          await route.continue();
        }
      );
    }
    await page.goto(list.route, { waitUntil: "commit" });
    const reading = await measureLoad(page, WAIT_MS);
    await inheritedMarks(page);
    const timed: Record<string, PressReading> = blocked ? {} : await presses(page);
    return { ...reading, held, presses: timed, traffic: await traffic.finish() };
  } finally {
    await page.close();
  }
}

function percentile75(values: readonly (number | null | undefined)[]): number {
  return nearestRank(
    values.map((value) => value ?? Number.POSITIVE_INFINITY),
    0.75
  );
}

async function loadsAndPresses(
  browser: Browser,
  testInfo: TestInfo,
  width: Width,
  name: ListName,
  mode?: "c-rank-blocks-first-row"
): Promise<void> {
  isolated(testInfo, mode);
  const tree = manifest();
  expect(tree.scale, "first-screen proof uses the ten-times tree").toBe(10);
  const counts = countsFor(tree);
  const list = target(name, tree);
  const log = new SpeedLog(testInfo, `tree-loads-${name}-${width.name}`, {
    control: mode ?? "head",
    list: name,
    width: width.name,
  });
  const writer = await startLiveWriter(
    counts,
    20_261_209 + WIDTHS.indexOf(width) * 2 + LISTS.indexOf(name)
  );
  const loads: LoadRecord[] = [];
  let failure: unknown;
  try {
    const take = async (context: BrowserContext, visit: Visit | "prime", index: number) => {
      const load = await loadOnce(context, width, list, counts.projects, mode !== undefined);
      log.line({ kind: "load", index, visit, ...load });
      expectPageKeys(load.traffic);
      expect(load.rowsDrawn, "every measured load drew a real first row").toBe(true);
      for (const metric of [load.elementTimingMs, load.lcpMs, load.cls]) {
        expect(metric, "Element Timing, LCP and CLS are present").not.toBeNull();
        expect(Number.isFinite(metric), "every load metric is finite").toBe(true);
      }
      if (mode !== undefined) {
        expect(load.held, "a real POST took the three-second delay").toBeGreaterThan(0);
      } else {
        for (const name of ["click", "j", "shiftJ", "view"]) {
          expect(
            Number.isFinite(load.presses[name]?.ms),
            `${name} has a measured effect frame`
          ).toBe(true);
        }
      }
      if (visit !== "prime") loads.push({ ...load, visit });
    };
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
  } catch (error) {
    failure = error ?? new Error("a measured load failed without an error");
  }
  const tally = await writer.stop();
  log.line({ kind: "writer", ...tally });
  if (failure !== undefined) throw failure;
  const verdicts = (["first", "later"] as const).map((visit) => {
    const samples = loads.filter((load) => load.visit === visit);
    return {
      visit,
      loads: samples.length,
      missingElementTiming: samples.filter((load) => load.elementTimingMs === null).length,
      elementTimingP75: percentile75(samples.map((load) => load.elementTimingMs)),
      lcpP75: percentile75(samples.map((load) => load.lcpMs)),
      clsP75: nearestRank(
        samples.map((load) => load.cls),
        0.75
      ),
      presses: Object.fromEntries(
        ["click", "j", "shiftJ", "view"].map((name) => [
          name,
          percentile75(samples.map((load) => load.presses[name]?.ms)),
        ])
      ),
    };
  });
  log.json(`tree-loads-summary-${name}-${width.name}`, { verdicts, writer: tally });
  expect
    .soft(tally.perSecond, "the writer sustained at least 95% of 9.2 events/s")
    .toBeGreaterThanOrEqual(0.95 * WRITER_EVENTS_PER_SECOND);
  for (const verdict of verdicts) {
    expect.soft(verdict.loads).toBe(LOADS);
    expect
      .soft(verdict.missingElementTiming, "missing Element Timing cannot prove either mode")
      .toBe(0);
    if (mode !== undefined) {
      expect
        .soft(verdict.elementTimingP75, "waiting for rank fails the first-row bound")
        .toBeGreaterThan(BOUNDS.screenMs);
    } else {
      expect.soft(verdict.elementTimingP75).toBeLessThanOrEqual(BOUNDS.screenMs);
      expect.soft(verdict.lcpP75).toBeLessThanOrEqual(BOUNDS.screenMs);
      for (const name of ["click", "j", "shiftJ", "view"]) {
        expect.soft(verdict.presses[name]).toBeLessThanOrEqual(BOUNDS.pressMs);
      }
    }
  }
}

interface WorkFile {
  readonly mode: "baseline" | "compare";
  readonly list: ListName;
  readonly width: Width["name"];
  readonly counts: ShapeCounts;
  readonly tree: SpeedTreeManifest;
  readonly loads: readonly (Work & { readonly visit: Visit })[];
}

function expectWorkFile(file: WorkFile): void {
  for (const field of ["projects", "issues", "asks", "sessions"] as const) {
    expect(Number.isSafeInteger(file.counts[field]), `${field} is a whole count`).toBe(true);
    expect(file.counts[field]).toBeGreaterThan(0);
  }
  expect(file.counts.issues, "the work counts include the API-written addition").toBe(
    file.tree.totalIssues
  );
  expect(file.tree.totalIssues).toBe(file.tree.seedIssues + 2_600 * file.tree.scale);
  expect(file.tree.subtreeTotal).toBe(2_031 * file.tree.scale);
  expect(file.loads).toHaveLength(2 * LOADS);
  for (const visit of ["first", "later"] as const) {
    expect(file.loads.filter((load) => load.visit === visit)).toHaveLength(LOADS);
  }
  for (const load of file.loads) {
    for (const field of ["requests", "apiRequests", "listReads", "bytes", "busyMs"] as const) {
      expect(Number.isFinite(load[field]), `${field} must be finite`).toBe(true);
      expect(load[field]).toBeGreaterThanOrEqual(0);
    }
  }
}

function median(file: WorkFile, visit: Visit, field: "requests" | "bytes" | "busyMs"): number {
  return nearestRank(
    file.loads.filter((load) => load.visit === visit).map((load) => load[field]),
    0.5
  );
}

async function workAtSize(
  browser: Browser,
  testInfo: TestInfo,
  width: Width,
  name: ListName
): Promise<void> {
  isolated(testInfo);
  const tree = manifest();
  const counts = countsFor(tree);
  const list = target(name, tree);
  const mode = workMode();
  expect(tree.scale, "baseline and compare must seed the tree at their matching sizes").toBe(
    mode === "baseline" ? 1 : 10
  );
  const base =
    mode === "compare"
      ? readInput<WorkFile>("DISPATCH_E2E_SPEED_WORK_BASE", `tree-work-${name}-${width.name}.json`)
      : undefined;
  if (base !== undefined) {
    expect(base.mode).toBe("baseline");
    expect(base.list).toBe(name);
    expect(base.width).toBe(width.name);
    expect(base.tree.scale).toBe(1);
    expectWorkFile(base);
    expect(base.counts.issues * 10, "the entire database has ten times as many issues").toBe(
      counts.issues
    );
    expect(base.tree.seedIssues * 10, "dispatch-seed itself was sized ten times larger").toBe(
      tree.seedIssues
    );
    expect(base.tree.subtreeTotal * 10, "the measured subtree itself is ten times larger").toBe(
      tree.subtreeTotal
    );
  }
  const log = new SpeedLog(testInfo, `tree-work-${name}-${width.name}`, {
    control: "head",
    list: name,
    mode,
    width: width.name,
  });
  const loads: (Work & { visit: Visit })[] = [];
  const take = async (context: BrowserContext, visit: Visit | "prime", index: number) => {
    const page = await context.newPage();
    try {
      const cdp = await underR2(page, width);
      const work = await watchWork(page, cdp);
      const requests = watchApiRequests(page);
      const pages = watchPageKeys(page, list, counts.projects);
      await page.goto(list.route, { waitUntil: "commit" });
      await expectQueriesSettled(page, requests, async () => {
        await page.locator("[data-issue-row]").first().waitFor({ state: "visible", timeout: WAIT_MS });
        await inheritedMarks(page);
        await scrollListRows(page, SCROLL_ROWS, WAIT_MS);
      });
      const traffic = await pages.finish();
      const done = await work();
      log.line({ kind: "work", index, visit, ...done, traffic });
      expectPageKeys(traffic);
      const placed = traffic.pages.filter((page) => page.place !== undefined);
      expect(
        new Set(placed.map((page) => page.place)).size,
        "the scroll loaded at least three pages"
      ).toBeGreaterThanOrEqual(3);
      for (const field of ["requests", "apiRequests", "listReads", "bytes", "busyMs"] as const) {
        expect(Number.isFinite(done[field]), `${visit}: ${field} must be finite`).toBe(true);
        expect(done[field]).toBeGreaterThanOrEqual(0);
      }
      if (visit !== "prime") loads.push({ ...done, visit });
    } finally {
      await page.close();
    }
  };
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
  const file: WorkFile = { counts, list: name, loads, mode, tree, width: width.name };
  log.json(`tree-work-${name}-${width.name}`, file);
  expectWorkFile(file);
  if (base === undefined) return;
  for (const visit of ["first", "later"] as const) {
    const requests = median(file, visit, "requests");
    const requestsToday = median(base, visit, "requests");
    const bytesRatio = median(file, visit, "bytes") / median(base, visit, "bytes");
    const busyRatio = median(file, visit, "busyMs") / median(base, visit, "busyMs");
    log.line({ kind: "work-compare", visit, requests, requestsToday, bytesRatio, busyRatio });
    expect(Number.isFinite(bytesRatio), "a zero or missing baseline proves nothing").toBe(true);
    expect(Number.isFinite(busyRatio), "a zero or missing baseline proves nothing").toBe(true);
    expect.soft(requests, `${visit}: same requests at ten times`).toBe(requestsToday);
    expect.soft(bytesRatio, `${visit}: bytes at ten times`).toBeLessThanOrEqual(BOUNDS.workRatio);
    expect
      .soft(busyRatio, `${visit}: busy time at ten times`)
      .toBeLessThanOrEqual(BOUNDS.workRatio);
  }
}

async function joinedKeysControl(
  browser: Browser,
  testInfo: TestInfo,
  width: Width,
  name: ListName
): Promise<void> {
  isolated(testInfo, "b-all-loaded-keys");
  const tree = manifest();
  expect(tree.scale, "the joined-key control uses the ten-times tree").toBe(10);
  const list = target(name, tree);
  const context = await readerContext(browser, width);
  const log = new SpeedLog(testInfo, `tree-joined-${name}-${width.name}`, {
    control: "b-all-loaded-keys",
    list: name,
    width: width.name,
  });
  try {
    const page = await context.newPage();
    await underR2(page, width);
    const requests = watchApiRequests(page);
    const pages = watchPageKeys(page, list, countsFor(tree).projects);
    await page.goto(list.route, { waitUntil: "commit" });
    await expectQueriesSettled(page, requests, async () => {
      await page.locator("[data-issue-row]").first().waitFor({ state: "visible", timeout: WAIT_MS });
      await inheritedMarks(page);
      await scrollListRows(page, SCROLL_ROWS, WAIT_MS);
    });
    const traffic = await pages.finish();
    log.line({ kind: "joined-keys-control", ...traffic });
    const placed = traffic.pages.filter((page) => page.place !== undefined);
    expect(new Set(placed.map((page) => page.place)).size).toBeGreaterThanOrEqual(2);
    expectPageKeys(traffic, true);
  } finally {
    await context.close();
  }
}

// The list names, widths and modes are declared without opening a manifest or starting a writer.
test.describe("c-fast-tree pages at depth", () => {
  test.skip(!runs(undefined), SKIP);
  for (const width of WIDTHS) {
    for (const name of LISTS) {
      // SLOW(>=2s): each measured page and its rank POST are read fifty times under R2.
      test(`${name} pages and delivery-rank at ${width.name}`, async ({ browser }, testInfo) => {
        test.setTimeout(2 * HOURS);
        await pagesAtDepth(browser, testInfo, width, name);
      });
    }
  }
});

test.describe("c-fast-tree loads and presses", () => {
  test.skip(!runs(undefined), SKIP);
  for (const width of WIDTHS) {
    for (const name of LISTS) {
      // SLOW(>=2s): twenty first and twenty later loads plus a prime run with the live writer.
      test(`${name} screens and presses at ${width.name}`, async ({ browser }, testInfo) => {
        test.setTimeout(2 * HOURS);
        await loadsAndPresses(browser, testInfo, width, name);
      });
    }
  }
});

test.describe("c-fast-tree work at today's size and at ten times", () => {
  test.skip(!runs(undefined), SKIP);
  for (const width of WIDTHS) {
    for (const name of LISTS) {
      // SLOW(>=2s): forty-one loads scroll three hundred rows without a writer at each size.
      test(`${name} load and scroll work at ${width.name}`, async ({ browser }, testInfo) => {
        test.setTimeout(2 * HOURS);
        await workAtSize(browser, testInfo, width, name);
      });
    }
  }
});

test.describe("c-fast-tree control (a): subtree server", () => {
  test.skip(!runs("a-subtree-server"), SKIP);
  for (const width of WIDTHS) {
    // SLOW(>=2s): fifty reads of each subtree position carry the scratch server's 400 ms delay.
    test(`subtree server bounds fail at ${width.name}`, async ({ browser }, testInfo) => {
      test.setTimeout(2 * HOURS);
      await pagesAtDepth(browser, testInfo, width, "subtree", "a-subtree-server");
    });
  }
});

test.describe("c-fast-tree control (b): all loaded keys", () => {
  test.skip(!runs("b-all-loaded-keys"), SKIP);
  for (const width of WIDTHS) {
    for (const name of LISTS) {
      // SLOW(>=2s): a real load and scroll expose the scratch dashboard's joined rank POST.
      test(`${name} joined rank keys at ${width.name}`, async ({ browser }, testInfo) => {
        test.setTimeout(10 * 60_000);
        await joinedKeysControl(browser, testInfo, width, name);
      });
    }
  }
});

test.describe("c-fast-tree control (c): rank blocks first row", () => {
  test.skip(!runs("c-rank-blocks-first-row"), SKIP);
  for (const width of WIDTHS) {
    for (const name of LISTS) {
      // SLOW(>=2s): forty-one loads delay real rank POSTs three seconds with the writer on.
      test(`${name} rank-blocked screens fail at ${width.name}`, async ({ browser }, testInfo) => {
        test.setTimeout(2 * HOURS);
        await loadsAndPresses(browser, testInfo, width, name, "c-rank-blocks-first-row");
      });
    }
  }
});
