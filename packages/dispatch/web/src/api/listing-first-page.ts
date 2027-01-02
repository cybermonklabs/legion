import { inIssueListOrder, isQueued } from "../lib/issue-order";
import { api } from "./client";
import { ISSUE_PAGE_ROWS, type IssueFilters, type IssuePage } from "./issue-pages";

export interface ListingFirstPage extends IssuePage {
  readonly firstPageRows: number;
  readonly queueRows?: number;
}

const firstInServerOrder = (filters: IssueFilters) =>
  api.listIssuePage({ ...filters, limit: ISSUE_PAGE_ROWS, sort: "status" });

const firstInQueue = (filters: IssueFilters) =>
  api.listIssuePage({
    ...filters,
    label: [...(filters.label ?? []), "legion"],
    limit: ISSUE_PAGE_ROWS,
    sort: "rank",
    status: ["todo"],
  });

export async function listingFirstPage(filters: IssueFilters): Promise<ListingFirstPage> {
  const page = await firstInServerOrder(filters);
  return { ...page, firstPageRows: page.items?.length ?? 0 };
}

export async function queuedListingFirstPage(filters: IssueFilters): Promise<ListingFirstPage> {
  const [page, queue] = await Promise.all([firstInServerOrder(filters), firstInQueue(filters)]);
  const first = page.items ?? [];
  const queued = queue.items ?? [];
  const rows = new Map([...first, ...queued].map((row) => [row.key, row]));
  return {
    ...page,
    firstPageRows: first.length,
    items: [...rows.values()].sort(inIssueListOrder),
    queueRows:
      queued.length + (queue.next === null ? first.filter((issue) => !isQueued(issue)).length : 0),
  };
}
