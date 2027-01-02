import type { IssueSummary } from "@legion/contracts";
import { MAX_ISSUE_PAGE_LIMIT } from "@legion/contracts/dispatch-api-constants";

import { inIssueListOrder } from "../lib/issue-order";
import { issueStatuses, openIssueStatuses } from "../lib/issue-status";
import type { Query } from "./paths";
import { claimAhead, readContext, readingAs } from "./read-purpose";
import { pageSlots } from "./whole-list";

export const ISSUE_PAGE_ROWS = 200;

const withPageSlot = pageSlots(8);

export type IssuePageQuery = Query<"/api/v2/issues", "get">;

export type IssueFilters = Omit<
  IssuePageQuery,
  "changed_after" | "continuation" | "include" | "limit" | "offset" | "page_token" | "sort"
>;

export interface IssuePage {
  readonly items: IssueSummary[] | null;
  readonly next: string | null;
  readonly total: number | null;
}

export interface IssuePages {
  readonly first: (query: IssuePageQuery, signal: AbortSignal) => Promise<IssuePage>;
  readonly next: (address: string, signal: AbortSignal) => Promise<IssuePage>;
}

const statusesIn = ({ open, status }: IssueFilters): readonly string[] =>
  status?.length ? [...new Set(status)] : open === true ? openIssueStatuses : issueStatuses;

function closeWindows(filters: IssueFilters, from: string, rows: number): IssueFilters[] {
  const start = Date.parse(from);
  const end = filters.closed_to === undefined ? Date.now() : Date.parse(filters.closed_to);
  const count = Math.max(1, Math.min(Math.ceil(rows / MAX_ISSUE_PAGE_LIMIT), end - start));
  const edge = (place: number) =>
    new Date(start + Math.floor(((end - start) * place) / count)).toISOString();
  return Array.from({ length: count }, (_, place) => ({
    ...filters,
    closed_from: place === 0 ? from : edge(place),
    closed_to: place + 1 < count ? edge(place + 1) : filters.closed_to,
  }));
}

export async function everyIssue(
  pages: IssuePages,
  filters: IssueFilters,
  signal?: AbortSignal
): Promise<IssueSummary[]> {
  const context = readContext();
  const failed = new AbortController();
  const ends = signal === undefined ? failed.signal : AbortSignal.any([signal, failed.signal]);
  const rows = new Map<string, IssueSummary>();

  const read = async (ask: () => Promise<IssuePage>): Promise<IssuePage> => {
    try {
      await claimAhead(context);
      const page = await withPageSlot(async () => {
        try {
          ends.throwIfAborted();
          return await readingAs(context, ask);
        } catch (error) {
          failed.abort(error);
          throw error;
        }
      });
      if (page.total === null) throw new Error("The issue list did not report a total.");
      for (const row of page.items ?? []) {
        const held = rows.get(row.key);
        if (held === undefined || held.last_seq <= row.last_seq) rows.set(row.key, row);
      }
      return page;
    } catch (error) {
      failed.abort(error);
      throw error;
    }
  };
  const firstOf = (query: IssuePageQuery) =>
    read(() => pages.first({ ...query, limit: MAX_ISSUE_PAGE_LIMIT }, ends));
  const after = (address: string) => read(() => pages.next(address, ends));

  const toTheEnd = async (first: IssuePage) => {
    for (let { next } = first; next !== null; ) next = (await after(next)).next;
  };
  const fromBothEnds = async (part: IssueFilters, first: IssuePage) => {
    if (first.next === null) return;
    if ((first.total ?? 0) <= 2 * MAX_ISSUE_PAGE_LIMIT) return toTheEnd(first);
    const seen = new Set((first.items ?? []).map(({ key }) => key));
    const total = first.total ?? 0;
    let met = false;
    let out = 2;
    const walk = async (start: Promise<IssuePage>) => {
      let page = await start;
      for (;;) {
        out -= 1;
        for (const { key } of page.items ?? []) {
          met ||= seen.has(key);
          seen.add(key);
        }
        met ||= page.next === null || seen.size >= total;
        const coming = out * MAX_ISSUE_PAGE_LIMIT;
        if (met || page.next === null || (out > 0 && seen.size + coming >= total)) return;
        out += 1;
        page = await after(page.next);
      }
    };
    await Promise.all([walk(after(first.next)), walk(firstOf({ ...part, sort: "-created" }))]);
  };
  const byCloseTime = async (part: IssueFilters) => {
    const first = await firstOf({ ...part, sort: "closed_at" });
    const from = first.items?.at(-1)?.closed_at;
    if (first.next === null || from == null) return first;
    const left = (first.total ?? 0) - MAX_ISSUE_PAGE_LIMIT;
    await Promise.all(
      closeWindows(part, from, left).map(async (window) =>
        toTheEnd(await firstOf({ ...window, sort: "closed_at" }))
      )
    );
    return first;
  };

  const readPart = async (part: IssueFilters, status: string | undefined) => {
    if (status === "done") return byCloseTime(part);
    const first = await firstOf({ ...part, sort: "created" });
    if (status !== undefined) await fromBothEnds(part, first);
    return first;
  };

  const statuses = statusesIn(filters);
  for (let walk = 0; walk < 3; walk += 1) {
    rows.clear();
    const first =
      walk === 0
        ? await readPart(filters, statuses.length === 1 ? statuses[0] : undefined)
        : await firstOf({ ...filters, sort: "created" });
    if (first.next === null && rows.size === first.total) {
      return [...rows.values()].sort(inIssueListOrder);
    }
    if (walk === 0 && statuses.length > 1) {
      await Promise.all(
        statuses.map((status) => readPart({ ...filters, status: [status] }, status))
      );
    }
    if (walk > 0) await fromBothEnds(filters, first);
    const counted = await read(() => pages.first({ ...filters, limit: 0, sort: "created" }, ends));
    if (counted.total === null) throw new Error("The issue list did not report a total.");
    if (rows.size === counted.total) return [...rows.values()].sort(inIssueListOrder);
  }
  throw new Error("The issues kept changing while they were read. Try again.");
}
