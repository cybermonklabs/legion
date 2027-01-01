import { DISPATCH_NAMES } from "@legion/contracts/dispatch-names";
import { capSearchQuery } from "../../lib/page-address";
import { compareTimestamps } from "../../lib/timestamps";
import { searchWords } from "../agents/agent-search";
import {
  DIMENSION_LABELS,
  dimensionValue,
  dimensionValueLabel,
  inFieldFilter,
  sortRows,
} from "../inbox/grouping";
import { matchesInboxSearch } from "../inbox/inbox-search";
import { type InboxListRow, rowId } from "../inbox/list-row";
import { INBOX_FILTER_VOCABULARY, type InboxSort } from "../refs/routes";
import { type HandoffRow, handoffSearchHaystack, type ThreadsRow } from "./handoff-rows";

export const THREADS_SECTIONS = ["all", "mine", "waiting", "agents"] as const;
export type ThreadsSection = (typeof THREADS_SECTIONS)[number];

export const THREADS_SECTION_LABELS: Record<ThreadsSection, string> = {
  agents: "Agents",
  all: "All",
  mine: "Mine",
  waiting: DISPATCH_NAMES.waiting_on_you,
};

export const THREADS_SORTS = ["newest", "urgency", "type"] as const satisfies readonly InboxSort[];
export type ThreadsSort = (typeof THREADS_SORTS)[number];

export const THREADS_STATES = ["open", "closed"] as const;
export type ThreadsState = (typeof THREADS_STATES)[number];

export const THREADS_FILTER_FIELDS = ["state", "urgency", "type"] as const;
export type ThreadsFilterField = (typeof THREADS_FILTER_FIELDS)[number];

const STATE_LABELS: Record<string, string> = { closed: "Closed", open: "Open" };

export const THREADS_FILTER_LABELS: Record<ThreadsFilterField, string> = {
  state: "State",
  type: DIMENSION_LABELS.type,
  urgency: DIMENSION_LABELS.urgency,
};

export function threadsFilterValues(field: ThreadsFilterField): readonly string[] {
  return field === "state" ? THREADS_STATES : (INBOX_FILTER_VOCABULARY[field] ?? []);
}

export function threadsValueLabel(field: ThreadsFilterField, value: string): string {
  return field === "state" ? (STATE_LABELS[value] ?? value) : dimensionValueLabel(field, value);
}

export type ClosedOf = (row: ThreadsRow) => boolean;

export type AtOf = (row: InboxListRow) => string;

export type FactsOf = (row: InboxListRow) => InboxListRow;

export type ThreadsFilters = Partial<Record<ThreadsFilterField, readonly string[]>>;

export interface ThreadsView {
  readonly filters: ThreadsFilters;
  readonly q: string;
  readonly section: ThreadsSection;
  readonly sort: ThreadsSort;
}

function chosenValues(params: URLSearchParams, field: ThreadsFilterField): string[] {
  const vocabulary = threadsFilterValues(field);
  const chosen: string[] = [];
  for (const part of (params.get(field) ?? "").split(",")) {
    const value = part.trim();
    if (vocabulary.includes(value) && !chosen.includes(value)) chosen.push(value);
  }
  return chosen;
}

export function threadsViewOf(search: string): ThreadsView {
  const params = new URLSearchParams(search);
  const filters: { -readonly [Field in ThreadsFilterField]?: readonly string[] } = {};
  for (const field of THREADS_FILTER_FIELDS) {
    const chosen = chosenValues(params, field);
    if (chosen.length > 0) filters[field] = chosen;
  }
  return {
    filters,
    q: capSearchQuery(params.get("q") ?? ""),
    section: THREADS_SECTIONS.find((one) => one === params.get("section")) ?? "all",
    sort: THREADS_SORTS.find((one) => one === params.get("sort")) ?? "newest",
  };
}

export function threadsSearch(search: string, view: ThreadsView): string {
  const params = new URLSearchParams(search);
  const write = (name: string, value: string, fallback = "") => {
    if (value === fallback) params.delete(name);
    else params.set(name, value);
  };
  write("q", view.q);
  write("section", view.section, "all");
  write("sort", view.sort, "newest");
  for (const field of THREADS_FILTER_FIELDS) write(field, (view.filters[field] ?? []).join(","));
  const written = params.toString();
  return written === "" ? "" : `?${written}`;
}

function inField(
  row: ThreadsRow,
  field: ThreadsFilterField,
  chosen: readonly string[] | undefined,
  viewer: string,
  closedOf: ClosedOf
): boolean {
  if (field === "state") {
    return chosen === undefined || chosen.includes(closedOf(row) ? "closed" : "open");
  }
  if (row.kind === "handoff") return chosen === undefined;
  return inFieldFilter(row, field, chosen, viewer);
}

function matchesThreadsSearch(row: ThreadsRow, words: readonly string[]): boolean {
  if (row.kind !== "handoff") return matchesInboxSearch(row, words);
  const haystack = handoffSearchHaystack(row.handoff);
  return words.every((word) => haystack.includes(word));
}

export function inThreadsFilters(
  row: ThreadsRow,
  filters: ThreadsFilters,
  viewer: string,
  closedOf: ClosedOf,
  except?: ThreadsFilterField
): boolean {
  return THREADS_FILTER_FIELDS.every(
    (field) => field === except || inField(row, field, filters[field], viewer, closedOf)
  );
}

function sortThreads(
  rows: readonly InboxListRow[],
  sort: Exclude<ThreadsSort, "newest">,
  viewer: string,
  atOf: AtOf,
  factsOf: FactsOf
): InboxListRow[] {
  const valueAt = (row: InboxListRow) => dimensionValue(factsOf(row), sort, viewer);
  const order = new Map<string, number>();
  for (const facts of sortRows(rows.map(factsOf), sort, viewer)) {
    const value = dimensionValue(facts, sort, viewer);
    if (!order.has(value)) order.set(value, order.size);
  }
  const rank = (row: InboxListRow) => order.get(valueAt(row)) ?? 0;
  return [...rows].sort(
    (left, right) =>
      rank(left) - rank(right) ||
      compareTimestamps(atOf(right), atOf(left)) ||
      rowId(left).localeCompare(rowId(right))
  );
}

export function shownThreads(
  rows: readonly ThreadsRow[],
  view: ThreadsView,
  viewer: string,
  closedOf: ClosedOf,
  atOf: AtOf,
  factsOf: FactsOf = (row) => row
): readonly ThreadsRow[] {
  const words = searchWords(view.q);
  const narrowed = rows.filter((row) => {
    const facts = row.kind === "handoff" ? row : factsOf(row);
    return (
      matchesThreadsSearch(facts, words) && inThreadsFilters(facts, view.filters, viewer, closedOf)
    );
  });
  if (view.sort === "newest") return narrowed;
  const posts = narrowed.filter((row): row is InboxListRow => row.kind !== "handoff");
  const handoffs = narrowed.filter((row): row is HandoffRow => row.kind === "handoff");
  return [...sortThreads(posts, view.sort, viewer, atOf, factsOf), ...handoffs];
}
