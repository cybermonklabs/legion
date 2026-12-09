/** c-effective's oracle reads the real exact-key route. It never reads the web unit fixture,
 *  derives a rank from links, or replaces a server answer. */
import type { APIRequestContext, Request } from "@playwright/test";

import {
  newIssueSettingsQuery,
  referenceTargetsQuery,
  userStateQuery,
  usersQuery,
} from "../web/src/api/queries";
import { listAddressGrammar } from "../web/src/features/issues-list/list-address";
import {
  issuesListQueryKey,
  issuesListRankQueryKey,
  listPageParameters,
} from "../web/src/features/issues-list/list-declaration";
import type { DeliveryRankAnswer } from "../web/src/features/issues-list/list-rank";
import { agentsQuery } from "../web/src/features/refs/agent-registry";
import { dashboardOrigin } from "./api";
import { type ListRead, type ListReads, listIdentity, scrollListToTop } from "./issues-list-seed";
import { SHELL_QUERIES } from "./issues-list-shell-queries";
import { settledValue } from "./settled";
import { expect, type Page } from "./test";

export type RankAnswer = DeliveryRankAnswer;
export type ReadRank = Extract<RankAnswer, { order: unknown }>;

export async function readRank(via: APIRequestContext, keys: readonly string[]): Promise<ReadRank> {
  const response = await via.post(`${dashboardOrigin}/api/v2/delivery-rank`, {
    data: { issues: keys },
    headers: { Origin: dashboardOrigin },
  });
  await expect(response).toBeOK();
  const answer = (await response.json()) as RankAnswer;
  expect(answer, "the real delivery-rank route answered an order, not unread").toHaveProperty(
    "order"
  );
  if (!("order" in answer)) throw new Error(JSON.stringify(answer));
  expect(answer.order.map((entry) => entry.issue).sort()).toEqual([...keys].sort());
  expect(Array.isArray(answer.stack_lending)).toBe(true);
  expect(answer.read_at).toMatch(/^\d{4}-\d\d-\d\dT/);
  return answer;
}

/** Absolute browser request start and response completion relative to that start, in milliseconds. */
export interface BrowserTiming {
  readonly startTime: number;
  readonly responseEnd: number;
}

export interface RankRead {
  readonly step: string;
  readonly list: string;
  readonly sentAt: number;
  readonly keys: readonly string[];
  readonly queryKey: readonly unknown[];
  readonly url: string;
  status?: number;
  answer?: RankAnswer;
  endedAt?: number;
  networkTiming?: BrowserTiming;
  page?: { list: string; offset: number; keys: string[]; networkTiming: BrowserTiming };
  failure?: string;
}

/** Every browser fetch/XHR, including shell reads, with its source-backed query key. */
export interface BrowserQueryRead {
  readonly step: string;
  readonly sentAt: number;
  readonly method: string;
  readonly url: string;
  readonly body: string | null;
  queryKey?: readonly unknown[] | string;
  status?: number;
  answer?: unknown;
  endedAt?: number;
  networkTiming?: BrowserTiming;
  list?: string;
  offset?: number;
  /** The answer of this exact Request, installed by watchListReads before this watcher. */
  pageAnswer?: ListRead;
  failure?: string;
}

export interface RankReads {
  readonly all: readonly RankRead[];
  readonly listQueries: readonly { step: string; url: string; queryKey: readonly unknown[] }[];
  readonly queryRequests: readonly BrowserQueryRead[];
  step(name: string): void;
  settled(): Promise<void>;
}

/** Derive the current list from the address, including a return with no new page GET. */
export function rankListIdentity(pageUrl: string): string {
  const url = new URL("/api/v2/issues", pageUrl);
  url.search = new URLSearchParams(
    listPageParameters(listAddressGrammar.read(new URL(pageUrl).searchParams), 0).map(
      ([name, value]) => [name, value]
    )
  ).toString();
  return listIdentity(url);
}

/** Accept only the declaration's exact page parameters or the exact rank body. */
function listRequest(url: URL, method: string, body: string | null, pageUrl: string) {
  if (method === "GET" && url.pathname === "/api/v2/issues" && body === null) {
    const value = url.searchParams.get("offset");
    if (value === null || !/^(0|[1-9]\d*)$/.test(value)) return undefined;
    const offset = Number(value);
    if (!Number.isSafeInteger(offset) || url.searchParams.getAll("offset").length !== 1)
      return undefined;
    const address = listAddressGrammar.read(new URL(pageUrl).searchParams);
    const expected = new URL(url);
    expected.search = new URLSearchParams(
      listPageParameters(address, offset).map(([name, parameter]) => [name, parameter])
    ).toString();
    if (listIdentity(url) !== listIdentity(expected)) return undefined;
    return {
      kind: "page" as const,
      list: listIdentity(url),
      offset,
      key: issuesListQueryKey(address, offset),
    };
  }
  if (method !== "POST" || url.pathname !== "/api/v2/delivery-rank" || url.search !== "")
    return undefined;
  let parsed: unknown;
  try {
    parsed = JSON.parse(body ?? "");
  } catch {
    return undefined;
  }
  if (
    parsed === null ||
    typeof parsed !== "object" ||
    Object.keys(parsed).length !== 1 ||
    !("issues" in parsed) ||
    !Array.isArray(parsed.issues) ||
    parsed.issues.length === 0 ||
    !parsed.issues.every((key) => typeof key === "string" && key !== "")
  )
    return undefined;
  return {
    kind: "rank" as const,
    issues: parsed.issues as string[],
    key: issuesListRankQueryKey(parsed.issues),
  };
}

/** The body is the exact query key's keys, not the currently mounted virtual rows. The list's
 *  address grammar and query-key factory also name each list request in the attached ledger. */
export function watchRankReads(page: Page, lists: ListReads): RankReads {
  let step = "setup";
  const all: RankRead[] = [];
  const listQueries: { step: string; url: string; queryKey: readonly unknown[] }[] = [];
  const queryRequests: BrowserQueryRead[] = [];
  const pending = new Map<Request, { trace: BrowserQueryRead; rank?: RankRead }>();
  page.on("request", (request) => {
    if (request.resourceType() !== "fetch" && request.resourceType() !== "xhr") return;
    const url = new URL(request.url());
    const method = request.method();
    const trace: BrowserQueryRead = {
      step,
      sentAt: Date.now(),
      method,
      url: request.url(),
      body: request.postData(),
    };
    const read = listRequest(url, method, trace.body, page.url());
    const query =
      method === "GET" && trace.body === null
        ? SHELL_QUERIES.find((query) => query.sends(url))
        : undefined;
    if (query !== undefined) {
      trace.queryKey = query.key.startsWith("[") ? (JSON.parse(query.key) as unknown[]) : query.key;
    } else if (method === "GET" && trace.body === null) {
      switch (url.pathname) {
        case "/api/v1/me/state":
          trace.queryKey = userStateQuery().queryKey;
          break;
        case "/api/v1/agents":
          trace.queryKey = agentsQuery().queryKey;
          break;
        case "/api/v1/users":
          trace.queryKey = usersQuery().queryKey;
          break;
        case "/api/v1/settings/new-issue":
          trace.queryKey = newIssueSettingsQuery().queryKey;
          break;
        case "/api/v1/reference-targets":
          trace.queryKey = referenceTargetsQuery(url.searchParams.getAll("ref")).queryKey;
          break;
      }
    }
    if (read?.kind === "page") {
      trace.queryKey = read.key;
      trace.list = read.list;
      trace.offset = read.offset;
      trace.pageAnswer = lists.all.at(-1);
      listQueries.push({ step, url: request.url(), queryKey: read.key });
    }
    let rank: RankRead | undefined;
    if (read?.kind === "rank") {
      rank = {
        step,
        sentAt: trace.sentAt,
        list: rankListIdentity(page.url()),
        keys: read.issues,
        queryKey: read.key,
        url: request.url(),
      };
      trace.queryKey = rank.queryKey;
      all.push(rank);
    }
    queryRequests.push(trace);
    pending.set(request, { trace, rank });
  });
  const end = async (request: Request, completed: boolean) => {
    const held = pending.get(request);
    if (!held) return;
    held.trace.networkTiming = request.timing();
    if (held.rank !== undefined) held.rank.networkTiming = held.trace.networkTiming;
    try {
      const response = completed ? await request.response() : null;
      held.trace.status = response?.status() ?? 0;
      if (response !== null) {
        const text = await response.text();
        held.trace.answer = response.headers()["content-type"]?.includes("application/json")
          ? (JSON.parse(text) as unknown)
          : text;
      }
      if (held.rank !== undefined) {
        held.rank.status = held.trace.status;
        if (response?.ok()) held.rank.answer = held.trace.answer as RankAnswer;
      }
    } catch (error) {
      held.trace.failure = String(error);
      if (held.rank !== undefined) held.rank.failure = String(error);
    } finally {
      held.trace.endedAt = Date.now();
      if (held.rank !== undefined) held.rank.endedAt = held.trace.endedAt;
      pending.delete(request);
    }
  };
  page.on("requestfinished", (request) => void end(request, true));
  page.on("requestfailed", (request) => void end(request, false));
  return {
    all,
    listQueries,
    queryRequests,
    step: (name) => {
      step = name;
    },
    settled: () =>
      expect.poll(() => pending.size, { message: "the browser query requests settle" }).toBe(0),
  };
}

/** Use each page's latest completed GET available at the POST's browser start. A pending
 *  refetch leaves the previous answer loaded. Node body observation timing is irrelevant. */
export function completedRankPages(
  rank: RankRead,
  pages: readonly BrowserQueryRead[]
): BrowserQueryRead[] {
  const startedAt = rank.networkTiming?.startTime ?? -1;
  if (startedAt <= 0) return [];
  const latest = new Map<number, BrowserQueryRead>();
  for (const page of pages) {
    const timing = page.networkTiming;
    if (
      page.list !== rank.list ||
      page.offset === undefined ||
      timing === undefined ||
      timing.startTime <= 0 ||
      timing.responseEnd < 0 ||
      page.pageAnswer?.page === undefined
    )
      continue;
    const completedAt = timing.startTime + timing.responseEnd;
    if (completedAt > startedAt) continue;
    const previous = latest.get(page.offset)?.networkTiming;
    if (previous === undefined || completedAt >= previous.startTime + previous.responseEnd) {
      latest.set(page.offset, page);
    }
  }
  return [...latest.values()].filter(
    (page) =>
      JSON.stringify((page.pageAnswer?.page?.items ?? []).map((issue) => issue.key)) ===
      JSON.stringify(rank.keys)
  );
}

/** Audit raw requests as well as recognized reads, so malformed methods, parameters and
 *  extra JSON members fail instead of disappearing from the ledger. */
export function expectRankReadPages(reads: RankReads) {
  for (const read of reads.queryRequests) {
    expect(
      read.queryKey,
      `${read.method} ${read.url}: every fetch/XHR has its source-backed query key or explicit non-query source`
    ).toBeDefined();
    expect(
      read.endedAt,
      `${read.method} ${read.url}: the response or failure was recorded`
    ).toBeDefined();
    if (read.offset !== undefined) {
      expect(read.pageAnswer?.url.href, "the page answer belongs to this exact GET").toBe(read.url);
      expect(read.pageAnswer?.list).toBe(read.list);
      expect(read.pageAnswer?.offset).toBe(read.offset);
    }
  }
  for (const read of reads.all) {
    expect(read.status, `${read.step}: rank request answered 200`).toBe(200);
    expect(read.answer).toHaveProperty("order");
    const matches = completedRankPages(read, reads.queryRequests);
    expect(
      matches,
      `${read.step}: rank keys name one exact page GET completed before the POST's browser start`
    ).toHaveLength(1);
    const match = matches[0]!;
    read.page = {
      list: match.list!,
      offset: match.offset!,
      keys: (match.pageAnswer!.page!.items ?? []).map((issue) => issue.key),
      networkTiming: match.networkTiming!,
    };
    expect(read.url).toMatch(/\/api\/v2\/delivery-rank$/);
  }
}

export interface RankPageOracle {
  readonly list: string;
  readonly offset: number;
  readonly keys: string[];
  readonly answer: ReadRank;
  readonly comparedKeys: string[];
  comparedCount: number;
}

/** Inspect a finite snapshot, not the pages prefetch adds during inspection. Each settled
 *  window must be contiguous, overlap the previous window and keep server order and geometry.
 *  Prefetch remains enabled. The caller labels its reads as oracle/setup traffic. */
export async function expectHeldRankPages(
  page: Page,
  pages: readonly RankPageOracle[],
  settle: () => Promise<void>
) {
  const keys = pages.flatMap((one) => one.keys);
  expect(new Set(keys).size, "the held pages have no repeated key").toBe(keys.length);
  expect(keys.length, "the held snapshot is not empty").toBeGreaterThan(0);
  await expect
    .poll(() => page.evaluate(() => document.visibilityState), {
      message: "full held-page inspection requires a shown tab",
    })
    .toBe("visible");
  await scrollListToTop(page);
  let compared = 0;
  let unchanged = 0;
  while (compared < keys.length) {
    await settle();
    // Query and measure in one browser task so rerenders cannot detach sampled rows.
    const drawn = await settledValue("the rank oracle's rendered window", () =>
      page.evaluate(() =>
        Array.from(document.querySelectorAll("[data-issue-key]"), (row) => ({
          key: row.getAttribute("data-issue-key"),
          index: Number(row.getAttribute("data-index")),
          top: row.getBoundingClientRect().top,
        }))
      )
    );
    expect(drawn.length, "the rendered window has rows").toBeGreaterThan(0);
    const first = drawn[0]!.index;
    expect(first, "the walk starts at zero and leaves no gap between windows").toBeLessThanOrEqual(
      compared === 0 ? 0 : compared - 1
    );
    expect(
      drawn.map((row) => row.index),
      "rendered indexes stay contiguous"
    ).toEqual(drawn.map((_row, at) => first + at));
    const topOrder = drawn.slice(1).map((row, at) => row.top > drawn[at]!.top);
    expect(topOrder, "rendered row tops keep their order").toEqual(topOrder.map(() => true));
    const snapshotRows = drawn.filter((row) => row.index < keys.length);
    expect(
      snapshotRows.map((row) => row.key),
      "every rendered snapshot row keeps its own server place"
    ).toEqual(snapshotRows.map((row) => keys[row.index]));
    const before = compared;
    for (const one of pages) {
      const shown = drawn
        .filter(
          (row) =>
            row.index >= compared &&
            row.index < keys.length &&
            row.index >= one.offset &&
            row.index < one.offset + one.keys.length
        )
        .map((row) => row.key!);
      await expectRankMarks(page, one.answer, shown);
      one.comparedKeys.push(...shown);
      one.comparedCount += shown.length;
    }
    compared = pages.reduce((count, one) => count + one.comparedCount, 0);
    unchanged = compared === before ? unchanged + 1 : 0;
    if (unchanged >= 2)
      throw new Error(`the rank walk stopped after ${compared} of ${keys.length} captured rows`);
    if (compared < keys.length) {
      await page
        .locator("[data-issue-key]")
        .last()
        .evaluate((row) => row.scrollIntoView({ block: "start" }));
    }
  }
  for (const one of pages) {
    expect(
      one.comparedKeys,
      `every captured key at offset ${one.offset} was compared in own order`
    ).toEqual(one.keys);
    expect(one.comparedCount).toBe(one.keys.length);
  }
  await scrollListToTop(page);
  await settle();
}

/** Compare all source, chain and dated stack marks, including their absence. The own-place row
 *  order is checked separately against the listing, never against this effective-rank order. */
export async function expectRankMarks(page: Page, answer: ReadRank, keys: readonly string[]) {
  if (keys.length === 0) return;
  expect(
    keys.filter((key) => !answer.order.some((entry) => entry.issue === key)),
    "the real server answered every requested key"
  ).toEqual([]);
  const expected = keys.map((key) => ({
    key,
    entry: answer.order.find((entry) => entry.issue === key)!,
    lending: answer.stack_lending.filter((lent) => lent.issue === key),
  }));
  const rows = page.locator(keys.map((key) => `[data-issue-key="${key}"]`).join(", "));
  const ownMarks = rows.getByText("Own rank", { exact: true });
  // Match Playwright's string text assertions: remove zero-width/soft hyphen characters,
  // trim and collapse whitespace in both the expected text and the DOM text.
  const normalize = (text: string) =>
    text
      .replace(/[\u200b\u00ad]/g, "")
      .trim()
      .replace(/\s+/g, " ");
  await expect
    .poll(
      async () => {
        const [drawn, visible, own, visibleOwn, inherited] = await Promise.all([
          rows.evaluateAll((elements) =>
            elements.map((row) => ({
              key: row.getAttribute("data-issue-key"),
              text: row.textContent ?? "",
              chain: Array.from(
                row.querySelectorAll('[data-layout-group="rank-chain"] > span'),
                (span) => span.textContent ?? ""
              ),
              lending: Array.from(
                row.querySelectorAll('[data-layout-group="rank-lending"] > span'),
                (span) => ({
                  text: span.textContent ?? "",
                  times: Array.from(span.querySelectorAll("time"), (time) =>
                    time.getAttribute("datetime")
                  ),
                })
              ),
            }))
          ),
          rows
            .filter({ visible: true })
            .evaluateAll((elements) => elements.map((row) => row.getAttribute("data-issue-key"))),
          ownMarks.evaluateAll((elements) =>
            elements.map((mark) => mark.closest("[data-issue-key]")?.getAttribute("data-issue-key"))
          ),
          ownMarks
            .filter({ visible: true })
            .evaluateAll((elements) =>
              elements.map((mark) =>
                mark.closest("[data-issue-key]")?.getAttribute("data-issue-key")
              )
            ),
          rows
            .getByText(/^Rank from /)
            .evaluateAll((elements) =>
              elements.map((mark) =>
                mark.closest("[data-issue-key]")?.getAttribute("data-issue-key")
              )
            ),
        ]);
        const failures: { key: string; field: string; actual: unknown; expected: unknown }[] = [];
        const compare = (key: string, field: string, actual: unknown, expected: unknown) => {
          if (JSON.stringify(actual) !== JSON.stringify(expected))
            failures.push({ key, field, actual, expected });
        };
        for (const { key, entry, lending } of expected) {
          const matches = drawn.filter((row) => row.key === key);
          compare(key, "row count", matches.length, 1);
          compare(key, "visible row count", visible.filter((issue) => issue === key).length, 1);
          const row = matches[0];
          if (row === undefined) continue;
          const ownCount = own.filter((issue) => issue === key).length;
          if (entry.inherits) {
            compare(
              key,
              `Rank from ${entry.rank_source}`,
              normalize(row.text).includes(normalize(`Rank from ${entry.rank_source}`)),
              true
            );
            compare(key, "Own rank count", ownCount, 0);
          } else {
            compare(key, "Own rank count", ownCount, 1);
            compare(
              key,
              "visible Own rank count",
              visibleOwn.filter((issue) => issue === key).length,
              1
            );
            compare(key, "Rank from count", inherited.filter((issue) => issue === key).length, 0);
          }
          compare(
            key,
            "rank-chain",
            row.chain.map(normalize),
            entry.rank_chain.map((link) => normalize(`${link.issue} blocked_by ${link.blocked_by}`))
          );
          compare(key, "rank-lending count", row.lending.length, lending.length);
          for (const [index, lent] of lending.entries()) {
            const mark = row.lending[index];
            if (mark === undefined) continue;
            const text = normalize(mark.text);
            for (const part of [
              `Rank lent by ${lent.lender}`,
              `stack ${lent.stack.repository}#${lent.stack.number}`,
              `trunk ${lent.stack.trunk}`,
              "pass",
            ]) {
              compare(
                key,
                `rank-lending[${index}] contains ${part}`,
                text.includes(normalize(part)),
                true
              );
            }
            compare(key, `rank-lending[${index}] time datetime`, mark.times, [lent.pass_at]);
          }
        }
        return failures;
      },
      { message: "every requested row matches its real server source, chain and dated lending" }
    )
    .toEqual([]);
}

/** Drive both TanStack focus and the refresh scheduler through the bubbling visibility seam. */
export async function setRankTabVisibility(page: Page, state: "hidden" | "visible") {
  await page.evaluate((next) => {
    Object.defineProperty(document, "visibilityState", { configurable: true, value: next });
    Object.defineProperty(document, "hidden", { configurable: true, value: next === "hidden" });
    document.dispatchEvent(new Event("visibilitychange", { bubbles: true }));
  }, state);
}
