/** @stack real list pages, delivery-rank explanations, and live events from the seeded server */
import { readFileSync } from "node:fs";
import { isAbsolute } from "node:path";
import { setTimeout as sleep } from "node:timers/promises";

import { ISSUE_LIST_PAGE_LIMIT as LIST_LIMIT } from "../web/src/api/issue-list";
import { readIssuesAcrossAddress } from "../web/src/features/issues-across/issues-across-address";
import { issueProject } from "../web/src/lib/issue-key";
import { patchIssue } from "./api";
import {
  appDuration,
  BOUNDS,
  expectIsolatedSpeedRun,
  expectSpeedPopulation,
  FIRST_ROW_WAIT_MS as WAIT_MS,
  HOURS,
  type ListAddress,
  listPath,
  LOADS,
  measuredPages,
  nearestRank,
  p75,
  pageReadingProblem,
  READS,
  readDeliveryRankPage,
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
  speedHead,
  SpeedLog,
  type SpeedPopulation,
  timingProblem,
  underR2,
  type Visit,
  WIDTHS,
  type Width,
  workMode,
} from "./issues-list-speed";
import {
  compareWork,
  expectWorkReading,
  expectWorkSamples,
  installProbes,
  type LoadReading,
  measureLoad,
  measureScrollWork,
  observeLiveEvents,
  type PressReading,
  pressAfterLoad,
  scrollListRows,
  watchSpeedEvents,
  type Work,
} from "./issues-list-speed-page";
import { expectLoggedEventRate, startLiveWriter } from "./issues-list-writer";
import type { SpeedTreeManifest } from "./seed-speed-tree";
import { type Browser, type BrowserContext, expect, type Page, type Request, type Response, type TestInfo } from "./test";
import { expectQueriesSettled, LOAD_QUIET_MS, watchApiRequests } from "./traffic";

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

function runs(mode: Control | undefined): boolean {
  return hasShape && manifestPath !== "" && control === mode;
}

function manifest(): SpeedTreeManifest {
  if (!isAbsolute(manifestPath)) {
    throw new Error("DISPATCH_E2E_SPEED_TREE_MANIFEST must be an absolute JSON file path");
  }
  const value = JSON.parse(readFileSync(manifestPath, "utf8")) as SpeedTreeManifest;
  expect(value.head, "the tree was seeded on the reviewed source").toBe(speedHead());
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
  expect(value.browserRootsTotal).toBeLessThanOrEqual(value.rootsTotal);
  for (const name of LISTS) {
    expect(value.witnesses[name].length, `${name} has first-screen rank witnesses`).toBeGreaterThan(
      0
    );
    measuredPages(name === "roots" ? value.browserRootsTotal : value.subtreeTotal);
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

async function readTreePopulation(browser: Browser, width: Width, counts: ShapeCounts, log: SpeedLog) {
  const context = await readerContext(browser, width);
  try {
    const population = await readSpeedPopulation(context.request, counts);
    log.line({ kind: "verified-population", ...population });
    return population;
  } finally {
    await context.close();
  }
}

interface Target {
  readonly name: ListName;
  readonly route: string;
  readonly total: number;
  /** The list's address in board order with no grouping. */
  readonly address: ListAddress;
}

function target(name: ListName, tree: SpeedTreeManifest): Target {
  const query = new URLSearchParams(
    name === "roots" ? { roots: "1" } : { parent: tree.rootKey, subtree: "1" }
  );
  return {
    address: readIssuesAcrossAddress(query),
    name,
    route: `/issues?${query}`,
    total: name === "roots" ? tree.browserRootsTotal : tree.subtreeTotal,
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
  readonly cancelled: readonly { list: string; url: string }[];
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
    let earlier = at - 1;
    while (earlier >= 0) {
      const page = pages[earlier]!;
      if (page.list === list && page.next === cursor) break;
      earlier -= 1;
    }
    at = earlier;
  }
  return undefined;
}

/** Captures actual wire bodies and browser clocks. Page eligibility is decided after collection
 *  by completion before the POST started, not by headers or Node's body-read completion. */
function watchPageKeys(page: Page, list: Target, projects: ReadonlySet<string>) {
  const pages: AnsweredPage[] = [];
  const ranks: RankRequest[] = [];
  const errors: string[] = [];
  const byRequest = new Map<Request, AnsweredPage | RankRequest>();
  const pending = new Set<Request>();
  const bodies: Promise<void>[] = [];
  const failures = new Map<Request, string>();
  const bodyErrors = new Map<Request, string>();
  let leavingList: string | undefined;
  const pendingAtSwitch = new Set<Request>();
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
        const expected = new URL(listPath(address, cursor === undefined ? 0 : { offset: 0, cursor }), url.origin);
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
            keys.some((key) => !projects.has(issueProject(key))) ||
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
        bodyErrors.set(response.request(), String(error));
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
    if (pending.delete(request)) {
      lastActivity = Date.now();
      failures.set(request, request.failure()?.errorText ?? "no failure reason");
    }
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
    armViewChange(): void {
      const url = new URL(page.url());
      const address = readIssuesAcrossAddress(url.searchParams);
      leavingList = listIdentity(new URL(listPath(address), url));
      for (const request of pending) pendingAtSwitch.add(request);
    },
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
      const switchedToTriage = readIssuesAcrossAddress(new URL(page.url()).searchParams).view === "triage";
      const excluded = new Set<AnsweredPage | RankRequest>();
      const cancelled: { list: string; url: string }[] = [];
      for (const [request, error] of failures) {
        const read = byRequest.get(request);
        if (
          error === "net::ERR_ABORTED" &&
          switchedToTriage &&
          pendingAtSwitch.has(request) &&
          read !== undefined &&
          read.list === leavingList &&
          (read.status === undefined || read.status === 200)
        ) {
          excluded.add(read);
          cancelled.push({ list: read.list, url: request.url() });
        } else {
          errors.push(`${error} ${request.url()}`);
        }
      }
      for (const [request, error] of bodyErrors) {
        const read = byRequest.get(request);
        if (read === undefined || !excluded.has(read)) errors.push(error);
      }
      return {
        errors,
        cancelled,
        pages: pages.filter((read) => !excluded.has(read)),
        ranks: ranks.filter((read) => !excluded.has(read)),
      };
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
    expect.soft(keys.length, "a rank request names at most one page").toBeLessThanOrEqual(LIST_LIMIT);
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

/** No mounted app, no writer, and no pooling across widths, lists or page positions. */
async function pagesAtDepth(
  browser: Browser,
  testInfo: TestInfo,
  width: Width,
  name: ListName,
  mode?: "a-subtree-server"
): Promise<void> {
  expectIsolatedSpeedRun(testInfo, mode !== undefined);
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
    const population = await readSpeedPopulation(context.request, counts);
    log.line({ kind: "verified-population", ...population });
    const page = await context.newPage();
    await underR2(page, width);
    const projects = new Set(population.projects.map(({ project }) => project));
    const traffic = watchPageKeys(page, list, projects);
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
    const samples = positions.map(() => ({
      listServer: [] as number[],
      listBrowser: [] as number[],
      rankServer: [] as number[],
      rankBrowser: [] as number[],
      problems: [] as string[],
      statuses: [] as number[],
      rankStatuses: [] as number[],
      cursor: null as string | null,
      boundaryKey: undefined as string | undefined,
    }));
    await sampleListPositions(context.request, list.address, positions, list.total, async ({
      boundaryKey, cursor, index, measured: position, path, round,
    }) => {
        const read = await readListPage(page, path);
        const problem = pageReadingProblem(read, position, list.total, projects, boundaryKey);
        const into = samples[index]!;
        into.cursor = cursor;
        into.boundaryKey = boundaryKey;
        into.statuses.push(read.status);
        log.line({ kind: "page-read", round, ...position, cursor, boundaryKey, firstKey: read.keys?.[0], ...read, problem });
        if (problem !== undefined) into.problems.push(problem);
        else {
          into.listServer.push(appDuration(read.serverTiming)!);
          into.listBrowser.push(read.browserMs!);
        }
        expect(read.keys, "each measured list read supplies the next rank POST's keys").toBeDefined();
        const own = [...read.keys!].sort();
        const before = traffic.ranks.length;
        const rank = await readDeliveryRankPage(page, read.keys!);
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
          "the measured rank POST carried the selected page keys on the wire"
        ).toEqual(own);
    });
    const captured = await traffic.finish();
    await Promise.all(headers);
    const reads = READS * positions.length;
    const summary = positions.map((position, index) => {
      const taken = samples[index]!;
      return {
        ...position,
        cursor: taken.cursor,
        boundaryKey: taken.boundaryKey,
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
        .toBeLessThanOrEqual(BOUNDS.deepServerMs);
      if (mode !== undefined || at.position !== "first") {
        if (mode !== undefined) {
          expect(at.serverP95, `${where}: the timed subtree fault added 400 ms`).toBeGreaterThanOrEqual(400);
        }
        expect.soft(at.serverP95, `${where}: list server p95`).toBeLessThanOrEqual(BOUNDS.deepServerMs);
      }
      if (mode === undefined && at.position !== "first") {
        expect
          .soft(at.browserP95, `${where}: browser p95 relative to this list's first page`)
          .toBeLessThanOrEqual(BOUNDS.deepBrowserRatio * first.browserP95);
      }
    }
  } finally {
    await context.close();
  }
}

async function inheritedMarks(page: Page): Promise<void> {
  const mark = page
    .locator("[data-issue-row]")
    .getByText(/^Ranked by /)
    .first();
  await expect(mark).toBeVisible({ timeout: WAIT_MS });
  await expect(mark).toBeInViewport();
  await expect(mark.getByRole("link")).toHaveCount(1);
}

interface LoadRecord extends LoadReading {
  readonly visit: Visit;
  readonly presses: Readonly<Record<string, PressReading>>;
}

async function loadOnce(
  context: BrowserContext,
  width: Width,
  list: Target,
  projects: ReadonlySet<string>,
  blocked: boolean,
  since: number,
) {
  const page = await context.newPage();
  let held = 0;
  try {
    await underR2(page, width);
    await installProbes(page);
    const events = await watchSpeedEvents(page, since);
    const traffic = watchPageKeys(page, list, projects);
    if (blocked) {
      await page.route(
        (url) => url.pathname === "/api/v2/delivery-rank",
        async (route) => {
          if (route.request().method() === "POST") {
            held += 1;
            await sleep(3_000);
          }
          await route.continue();
        }
      );
    }
    await page.goto(list.route, { waitUntil: "commit" });
    const reading = await measureLoad(page, WAIT_MS);
    await inheritedMarks(page);
    const timed = blocked ? {} : await pressAfterLoad(page, "all", undefined, traffic.armViewChange);
    const liveDuringReading = await events();
    const live = await observeLiveEvents(events);
    return { ...reading, held, liveDuringReading, live, presses: timed, traffic: await traffic.finish() };
  } finally {
    await page.close();
  }
}

async function loadsAndPresses(
  browser: Browser,
  testInfo: TestInfo,
  width: Width,
  name: ListName,
  mode?: "c-rank-blocks-first-row"
): Promise<void> {
  expectIsolatedSpeedRun(testInfo, mode !== undefined);
  const tree = manifest();
  expect(tree.scale, "first-screen proof uses the ten-times tree").toBe(10);
  const counts = countsFor(tree);
  const list = target(name, tree);
  const log = new SpeedLog(testInfo, `tree-loads-${name}-${width.name}`, {
    control: mode ?? "head",
    list: name,
    width: width.name,
  });
  const population = await readTreePopulation(browser, width, counts, log);
  const projects = new Set(population.projects.map(({ project }) => project));
  const writer = await startLiveWriter(
    counts,
    20_261_209 + WIDTHS.indexOf(width) * 2 + LISTS.indexOf(name)
  );
  const loads: LoadRecord[] = [];
  let failure: unknown;
  try {
    const take = async (context: BrowserContext, visit: Visit | "prime", index: number) => {
      const load = await loadOnce(context, width, list, projects, mode !== undefined, writer.since);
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
    await sampleVisits(browser, width, take);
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
      elementTimingP75: p75(samples.map((load) => load.elementTimingMs)),
      lcpP75: p75(samples.map((load) => load.lcpMs)),
      clsP75: nearestRank(
        samples.map((load) => load.cls),
        0.75
      ),
      presses: Object.fromEntries(
        ["click", "j", "shiftJ", "view"].map((name) => [
          name,
          p75(samples.map((load) => load.presses[name]?.ms)),
        ])
      ),
    };
  });
  log.json(`tree-loads-summary-${name}-${width.name}`, { verdicts, writer: tally });
  expectLoggedEventRate(tally);
  for (const verdict of verdicts) {
    expect.soft(verdict.loads).toBe(LOADS);
    expect
      .soft(verdict.missingElementTiming, "missing Element Timing cannot prove either mode")
      .toBe(0);
    const where = `${name} ${width.name}, ${verdict.visit} visits`;
    expect.soft(verdict.elementTimingP75, `${where}: first row Element Timing p75`)
      .toBeLessThanOrEqual(BOUNDS.firstScreenMs);
    expect.soft(verdict.lcpP75, `${where}: largest contentful paint p75`)
      .toBeLessThanOrEqual(BOUNDS.firstScreenMs);
    if (mode === undefined) {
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
  readonly population: SpeedPopulation;
  readonly loads: readonly (Work & { readonly visit: Visit })[];
}

function expectTreeWorkFile(file: WorkFile): void {
  expect(file.counts.issues, "the work counts include the API-written addition").toBe(file.tree.totalIssues);
  expect(file.tree.totalIssues).toBe(file.tree.seedIssues + 2_600 * file.tree.scale);
  expect(file.tree.subtreeTotal).toBe(2_031 * file.tree.scale);
  expectSpeedPopulation(file.population, file.counts);
  expectWorkSamples(file, `${file.list} ${file.width} ${file.mode}`);
}

async function workAtSize(
  browser: Browser,
  testInfo: TestInfo,
  width: Width,
  name: ListName
): Promise<void> {
  expectIsolatedSpeedRun(testInfo);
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
    const seed = seedCounts(1);
    requireSpeedBaseline(base, {
      head: speedHead(),
      control: "head",
      scratch: "",
      scenario: "tree-work",
      shape: seedShape(1),
      list: name,
      width: width.name,
      mode: "baseline",
      counts: { ...seed, issues: seed.issues + 2_600 },
    });
    expect(base.tree.scale).toBe(1);
    expect(base.tree.head).toBe(speedHead());
    expectTreeWorkFile(base);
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
    scenario: "tree-work",
    width: width.name,
  });
  const population = await readTreePopulation(browser, width, counts, log);
  const projects = new Set(population.projects.map(({ project }) => project));
  const loads: (Work & { visit: Visit })[] = [];
  const take = async (context: BrowserContext, visit: Visit | "prime", index: number) => {
    const page = await context.newPage();
    try {
      const cdp = await underR2(page, width);
      const pages = watchPageKeys(page, list, projects);
      const done = await measureScrollWork(page, cdp, list.route, SCROLL_ROWS, WAIT_MS, () =>
        inheritedMarks(page)
      );
      const traffic = await pages.finish();
      log.line({ kind: "work", index, visit, ...done, traffic });
      expectPageKeys(traffic);
      const placed = traffic.pages.filter((page) => page.place !== undefined);
      expect(
        new Set(placed.map((page) => page.place)).size,
        "the scroll loaded at least three pages"
      ).toBeGreaterThanOrEqual(3);
      expectWorkReading(done, `${visit}: work reading`);
      if (visit !== "prime") loads.push({ ...done, visit });
    } finally {
      await page.close();
    }
  };
  await sampleVisits(browser, width, take);
  const file: WorkFile = { counts, list: name, loads, mode, population, tree, width: width.name };
  log.json(`tree-work-${name}-${width.name}`, file);
  expectTreeWorkFile(file);
  if (base === undefined) return;
  for (const comparison of compareWork(file, base)) {
    const { visit, requests, requestsToday, bytesRatio, busyRatio } = comparison;
    log.line({ kind: "work-compare", ...comparison });
    expect.soft(requests, `${visit}: same requests at ten times`).toEqual(requestsToday);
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
  expectIsolatedSpeedRun(testInfo, true);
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
    const population = await readSpeedPopulation(context.request, countsFor(tree));
    log.line({ kind: "verified-population", ...population });
    const page = await context.newPage();
    await underR2(page, width);
    const requests = watchApiRequests(page);
    const pages = watchPageKeys(page, list, new Set(population.projects.map(({ project }) => project)));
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

const cancellationSmoke = process.env.DISPATCH_E2E_SPEED_SMOKE;
if (cancellationSmoke === "cancel" || cancellationSmoke === "abort-selected") {
  test("scale cancellation smoke keeps completed pages and fails a cancelled selected view", async ({ browser }) => {
    const context = await readerContext(browser, WIDTHS[0]!);
    try {
      const route = "/issues?roots=1";
      const address = readIssuesAcrossAddress(new URLSearchParams("roots=1"));
      const signed = await context.request.get(listPath(address));
      expect(signed.status()).toBe(200);
      const { total, items } = await signed.json();
      const key: string = items[0].key;
      const projectAnswer = await context.request.get("/api/v1/projects");
      expect(projectAnswer.status()).toBe(200);
      const roster: { key: string }[] = await projectAnswer.json();
      const projects = new Set(roster.map(({ key }) => key));
      expect([...projects].sort()).toEqual(["SEED1", "SEED2", "SEED3"]);
      const page = await context.newPage();
      const live = await watchSpeedEvents(page);
      const traffic = watchPageKeys(page, { address, total, route, name: "roots" }, projects);
      const held = Promise.withResolvers<Request>();
      const release = Promise.withResolvers<void>();
      let intercept = false;
      await page.route("**/api/v2/issues?**", async (routed) => {
        const triage = new URL(routed.request().url()).searchParams.get("status") === "triage";
        if (triage && cancellationSmoke === "abort-selected") {
          await routed.abort("aborted");
          return;
        }
        if (intercept && !triage) {
          intercept = false;
          held.resolve(routed.request());
          await release.promise;
        }
        await routed.continue().catch((error: Error) => {
          if (routed.request().failure()?.errorText !== "net::ERR_ABORTED") throw error;
        });
      });
      try {
        await page.goto(route);
        await expect(page.locator("[data-issue-row]").first()).toBeVisible();
        await expect.poll(async () => (await live()).started).toBe(true);
        await expect.poll(() => traffic.ranks[0]?.networkTiming?.responseEnd).toBeGreaterThanOrEqual(0);
        intercept = true;
        const observed = page.waitForRequest((request) =>
          new URL(request.url()).pathname === "/api/v2/issues" &&
          new URL(request.url()).searchParams.get("open") === "true"
        );
        await patchIssue(key, { title: `Scale cancellation smoke ${cancellationSmoke}` });
        await observed;
        const oldRequest = await held.promise;
        const cancelled = page.waitForEvent("requestfailed", { predicate: (request) => request === oldRequest });
        traffic.armViewChange();
        await page.getByRole("group", { name: "Issues view" }).getByRole("button", { name: "Triage" }).click();
        expect((await cancelled).failure()?.errorText).toBe("net::ERR_ABORTED");
        release.resolve();
        const finished = await traffic.finish();
        expect(finished.cancelled.map(({ url }) => url), "only the superseded read was cancelled")
          .toEqual([oldRequest.url()]);
        expectPageKeys(finished);
      } finally {
        release.resolve();
      }
    } finally {
      await context.close();
    }
  });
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
