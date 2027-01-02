import type { IssueSummary } from "@legion/contracts";
import { MAX_ISSUE_PAGE_LIMIT } from "@legion/contracts/dispatch-api-constants";

import { inIssueListOrder, isQueued } from "../lib/issue-order";
import { api } from "./client";
import { ISSUE_PAGE_ROWS, type IssueFilters, type IssuePage } from "./issue-pages";
import { sameRead } from "./read-purpose";

export interface ListingFirstPage extends IssuePage {
  readonly firstPageRows: number;
  readonly queueRows?: number;
}

const firstInServerOrder = (filters: IssueFilters) =>
  api.listIssuePage({ ...filters, limit: ISSUE_PAGE_ROWS, sort: "status" });

async function firstInQueue(filters: IssueFilters) {
  const same = sameRead();
  const rows: IssueSummary[] = [];
  let page = await api.listIssuePage({
    ...filters,
    limit: MAX_ISSUE_PAGE_LIMIT,
    sort: "rank",
    status: ["todo"],
  });
  for (;;) {
    rows.push(...(page.items ?? []).filter(isQueued));
    const { next } = page;
    if (next === null || rows.length >= ISSUE_PAGE_ROWS) return { ends: next === null, rows };
    page = await same(() => api.nextIssuePage(next));
  }
}

export async function listingFirstPage(filters: IssueFilters): Promise<ListingFirstPage> {
  const page = await firstInServerOrder(filters);
  return { ...page, firstPageRows: page.items?.length ?? 0 };
}

export async function queuedListingFirstPage(filters: IssueFilters): Promise<ListingFirstPage> {
  const [page, queue] = await Promise.all([firstInServerOrder(filters), firstInQueue(filters)]);
  const first = page.items ?? [];
  const rows = new Map([...first, ...queue.rows].map((row) => [row.key, row]));
  return {
    ...page,
    firstPageRows: first.length,
    items: [...rows.values()].sort(inIssueListOrder),
    queueRows:
      queue.rows.length + (queue.ends ? first.filter((issue) => !isQueued(issue)).length : 0),
  };
}
