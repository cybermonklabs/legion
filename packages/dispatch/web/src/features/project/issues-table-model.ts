import { rankItem, rankings } from "@tanstack/match-sorter-utils";
import type { ColumnFiltersState, SortingState } from "@tanstack/react-table";
import type { Actor, IssueSummary, UpdateIssueInput } from "../../api/types";
import type { LayoutColumns } from "../../components/table-layout";
import { inWindow, readWindow } from "../../lib/closed-window";
import { copyAddress, type TableAddressView } from "../../lib/page-address";
import { compareTimestamps } from "../../lib/timestamps";
import { issuePriority } from "../issue/issue-priority";
import type { IssueListQuery } from "../refs/routes";
import { type IssueStatus, issueStatuses, openIssueStatuses, statusText } from "./board-model";

export interface Item {
  readonly issue: IssueSummary;
  readonly queue?: number;
  readonly epic: string;
  readonly epicKey?: string;
  readonly author: string;
  readonly claimedBy: string;
  readonly claimFree: boolean;
  readonly search: string;
}

export const ISSUE_ROW_ATTRIBUTE = "data-issue-row";
export const ISSUE_GROUP_ATTRIBUTE = "data-issue-group";
export const ISSUE_LINK_ATTRIBUTE = "data-issue-link";

export const AGES = ["Today", "This week", "This month", "Older"] as const;
export const ALL_ROWS = Number.MAX_SAFE_INTEGER;
export const PAGE_SIZES = [25, 50, 100, 250, ALL_ROWS];
export const runningIssueStatuses: readonly IssueStatus[] = [
  "in_progress",
  "testing",
  "needs_review",
  "retro",
];
export const UNCLAIMED_FACET = "Nobody or lapsed";
export const NOBODY_FACET = "Nobody";

export type ColumnFilterSpec =
  | {
      readonly kind: "picks";
      readonly values: (item: Item) => string[];
      readonly group?: (item: Item) => string;
      readonly order?: readonly string[];
      readonly show?: (value: string) => string;
      readonly match?: "all";
      readonly param?: string;
      readonly always?: readonly string[];
      readonly normalize?: (value: string) => string;
    }
  | { readonly kind: "text"; readonly value: (item: Item) => string }
  | { readonly kind: "range"; readonly at: (item: Item) => string | null };

export type ColumnId =
  | "select"
  | "priority"
  | "queue"
  | "key"
  | "title"
  | "closed"
  | "status"
  | "epic"
  | "assignee"
  | "author"
  | "labels"
  | "claim"
  | "asks"
  | "created"
  | "updated";

export interface ColumnSpec {
  readonly id: ColumnId;
  readonly size: number;
  readonly min: number;
  readonly compactMin?: number;
  readonly pinned?: boolean;
  readonly sortable?: boolean;
  readonly filter?: ColumnFilterSpec;
}

const one = (
  value: (item: Item) => string,
  rest: { order?: readonly string[]; show?: (value: string) => string; groups?: boolean } = {}
): ColumnFilterSpec => ({
  kind: "picks",
  values: (item) => [value(item)],
  ...(rest.groups === false ? {} : { group: value }),
  ...(rest.order === undefined ? {} : { order: rest.order }),
  ...(rest.show === undefined ? {} : { show: rest.show }),
});

export const priorityName = (value: string) => (value === "" ? "No priority" : `P${value}`);
export function ageOf(iso: string): string {
  const days = (Date.now() - new Date(iso).getTime()) / 86_400_000;
  return days < 1 ? "Today" : days < 7 ? "This week" : days < 30 ? "This month" : "Older";
}

export interface CreatedMembers {
  readonly created_at?: string;
  readonly created_by?: Actor | null;
}
export const createdAt = (issue: CreatedMembers): string | undefined => issue.created_at;
export const createdBy = (issue: CreatedMembers): Actor | null => issue.created_by ?? null;
export function compareCreated(left: CreatedMembers, right: CreatedMembers): number {
  const a = createdAt(left);
  const b = createdAt(right);
  if (a === undefined || b === undefined) {
    return a === b ? 0 : a === undefined ? 1 : -1;
  }
  return compareTimestamps(a, b);
}

export const COLUMNS: readonly ColumnSpec[] = [
  { id: "select", size: 44, min: 44, pinned: true, sortable: false },
  {
    id: "priority",
    size: 140,
    min: 140,
    pinned: true,
    filter: one((item) => String(issuePriority(item.issue).level ?? ""), {
      order: ["0", "1", "2", "3", ""],
      show: priorityName,
    }),
  },
  {
    id: "queue",
    size: 96,
    min: 124,
    filter: one((item) => (item.queue === undefined ? "Not queued" : "Queued"), {
      order: ["Queued", "Not queued"],
      groups: false,
    }),
  },
  {
    id: "key",
    size: 104,
    min: 108,
    compactMin: 88,
    pinned: true,
    filter: { kind: "text", value: (item) => item.issue.key },
  },
  {
    id: "title",
    size: 380,
    min: 116,
    compactMin: 120,
    pinned: true,
    filter: { kind: "text", value: (item) => item.issue.title },
  },
  {
    id: "closed",
    size: 120,
    min: 108,
    filter: { kind: "range", at: (item) => item.issue.closed_at },
  },
  {
    id: "status",
    size: 148,
    min: 148,
    filter: {
      kind: "picks",
      values: (item) => [item.issue.status],
      group: (item) => item.issue.status,
      order: issueStatuses,
      show: statusText,
      param: "status",
      always: issueStatuses,
    },
  },
  { id: "epic", size: 220, min: 116, filter: one((item) => item.epic) },
  {
    id: "assignee",
    size: 180,
    min: 148,
    filter: one((item) => item.issue.assignee ?? "Unassigned"),
  },
  { id: "author", size: 200, min: 164, filter: one((item) => item.author) },
  {
    id: "labels",
    size: 200,
    min: 132,
    filter: {
      kind: "picks",
      values: (item) => item.issue.labels ?? [],
      match: "all",
      param: "label",
    },
  },
  {
    id: "claim",
    size: 220,
    min: 164,
    filter: {
      kind: "picks",
      values: (item) => (item.claimFree ? [item.claimedBy, UNCLAIMED_FACET] : [item.claimedBy]),
      group: (item) => item.claimedBy,
    },
  },
  {
    id: "asks",
    size: 96,
    min: 148,
    filter: one((item) => String(item.issue.open_asks), { groups: false }),
  },
  {
    id: "created",
    size: 120,
    min: 148,
    filter: one(
      (item) => {
        const at = createdAt(item.issue);
        return at === undefined ? "Older" : ageOf(at);
      },
      { order: AGES }
    ),
  },
  {
    id: "updated",
    size: 120,
    min: 148,
    filter: one((item) => ageOf(item.issue.updated_at), { order: AGES }),
  },
];
const columnSpec: ReadonlyMap<string, ColumnSpec> = new Map(
  COLUMNS.map((column) => [column.id, column])
);
export const columnFilterSpec = (id: string): ColumnFilterSpec | undefined =>
  columnSpec.get(id)?.filter;
export const columnIds: readonly string[] = COLUMNS.filter(
  (column) => column.sortable !== false || column.filter !== undefined
).map((column) => column.id);
const groupable: readonly string[] = COLUMNS.filter(
  (column) => column.filter?.kind === "picks" && column.filter.group !== undefined
).map((column) => column.id);
export const canGroupBy = (id: string) => groupable.includes(id);
export const COLUMN_MIN: Readonly<Partial<Record<string, number>>> = Object.fromEntries(
  COLUMNS.map((column) => [column.id, column.min])
);
export const COMPACT_COLUMN_MIN: Readonly<Partial<Record<string, number>>> = Object.fromEntries(
  COLUMNS.flatMap((column) =>
    column.compactMin === undefined ? [] : [[column.id, column.compactMin]]
  )
);
const phoneMin = (id: ColumnId): number => COMPACT_COLUMN_MIN[id] ?? COLUMN_MIN[id] ?? 0;

export const ISSUE_TABLE_COLUMNS: LayoutColumns = {
  ids: COLUMNS.map((column) => column.id),
  rowAttribute: ISSUE_ROW_ATTRIBUTE,
  hiddenByDefault: { closed: false, updated: false } satisfies Partial<Record<ColumnId, boolean>>,
  sizes: Object.fromEntries(COLUMNS.map((column) => [column.id, column.size])),
  minimums: COLUMN_MIN,
  fits: { key: { phoneOnly: true } },
  pins: {
    wide: { columns: COLUMNS.filter((column) => column.pinned).map(({ id }) => id), share: 0.6 },
    phone: {
      columns: ["select", "key", "title"] satisfies ColumnId[],
      share: 0.85,
      widths: { key: phoneMin("key") },
      flexibleMin: phoneMin("title"),
    },
    flexible: "title" satisfies ColumnId,
  },
};

export interface View extends TableAddressView {
  selection: IssueSelection | null;
}
export const defaultView: View = {
  sorting: [{ id: "queue", desc: false }],
  grouping: [],
  filters: [{ id: "status", value: [...openIssueStatuses] }],
  search: "",
  page: 0,
  pageSize: 50,
  selection: null,
};
export const SERVER_ORDER: SortingState = [];

export const ISSUE_QUERY_COLUMNS = ["status", "key", "title", "priority", "asks"] as const;

export interface IssueQueryStart {
  readonly filters: ColumnFiltersState;
}

export function issueQueryStart(query: IssueListQuery): IssueQueryStart {
  const filters: ColumnFiltersState = [];
  if (query.statuses.length > 0) filters.push({ id: "status", value: [...query.statuses] });
  if (query.priorities.length > 0) {
    filters.push({
      id: "priority",
      value: query.priorities.map((value) => (value === "none" ? "" : value.slice(1))),
    });
  }
  return { filters };
}
export const ISSUE_ROWS_WAIT = "once every issue is in";
const sortText = (sorting: SortingState) =>
  sorting.map(({ id, desc }) => `${desc ? "-" : ""}${id}`).join(",");
const hasLabel = (issue: Pick<IssueSummary, "labels">, label: string) =>
  (issue.labels ?? []).some((value) => value.toLowerCase() === label);
export const isQueued = (issue: Pick<IssueSummary, "status" | "labels">) =>
  issue.status === "todo" && hasLabel(issue, "legion");
export const isEpic = (issue: Pick<IssueSummary, "parent" | "labels" | "status">) =>
  issue.parent === null && hasLabel(issue, "epic") && issue.status !== "done";
export type EpicAncestor = Pick<IssueSummary, "key" | "parent" | "status" | "labels" | "title">;
export function buildItems(
  issues: readonly IssueSummary[],
  label: (actor: Actor) => string,
  ancestors: readonly EpicAncestor[] = [],
  isFree: (issue: IssueSummary) => boolean = (issue) => issue.claim === null
): Item[] {
  const byKey = new Map<string, EpicAncestor>(
    [...ancestors, ...issues].map((issue) => [issue.key, issue])
  );
  const queue = issues
    .filter((issue) => !isEpic(issue) && isQueued(issue))
    .sort((a, b) =>
      a.rank < b.rank
        ? -1
        : a.rank > b.rank
          ? 1
          : compareCreated(a, b) || a.key.localeCompare(b.key)
    );
  const positions = new Map(queue.map((issue, index) => [issue.key, index + 1]));
  return issues.map((issue) => {
    let root: EpicAncestor | undefined = issue;
    const seen = new Set<string>();
    while (root?.parent && !seen.has(root.key)) {
      seen.add(root.key);
      root = byKey.get(root.parent);
    }
    const epic = root && isEpic(root) ? root : undefined;
    const author = issue.created_by ? label(issue.created_by) : "Unknown";
    const claimedBy = issue.claim ? label(issue.claim.actor) : NOBODY_FACET;
    const epicName = epic
      ? `${epic.key} · ${epic.title}`
      : root === undefined || root.parent !== null
        ? "Unknown epic"
        : "No epic";
    return {
      issue,
      queue: positions.get(issue.key),
      epic: epicName,
      epicKey: epic?.key,
      author,
      claimedBy,
      claimFree: isFree(issue),
      search: [
        issue.key,
        issue.title,
        epicName,
        issue.assignee ?? "",
        author,
        claimedBy,
        ...(issue.labels ?? []),
      ].join(" "),
    };
  });
}

export function mergeMembers(issues: readonly IssueSummary[], source: string): string[] {
  const byKey = new Map(issues.map((issue) => [issue.key, issue]));
  return issues
    .filter((issue) => {
      if (issue.status === "done" || issue.key === source) return false;
      let parent = issue.parent;
      const seen = new Set<string>();
      while (parent !== null && parent !== source && !seen.has(parent)) {
        seen.add(parent);
        const intermediate = byKey.get(parent);
        if (intermediate?.status !== "done") return false;
        parent = intermediate.parent;
      }
      return parent === source;
    })
    .map((issue) => issue.key);
}
function withinOneEdit(a: string, b: string): boolean {
  if (Math.abs(a.length - b.length) > 1) return false;
  let i = 0,
    j = 0,
    edits = 0;
  while (i < a.length && j < b.length) {
    if (a[i] === b[j]) {
      i++;
      j++;
      continue;
    }
    if (++edits > 1) return false;
    if (a.length > b.length) i++;
    else if (b.length > a.length) j++;
    else {
      i++;
      j++;
    }
  }
  return edits + a.length - i + b.length - j <= 1;
}
export function matchesSearch(item: Item, query: string): boolean {
  if (query.trim() === "") return true;
  let words: string[] | undefined;
  const searchWords = () => {
    if (words === undefined) words = item.search.toLowerCase().split(/[^\p{L}\p{N}]+/u);
    return words;
  };
  return query
    .trim()
    .toLowerCase()
    .split(/\s+/)
    .every(
      (word) =>
        rankItem(item.search, word, { threshold: rankings.CONTAINS }).passed ||
        (word.length >= 5 && searchWords().some((candidate) => withinOneEdit(candidate, word)))
    );
}
export function facets(item: Item, id: string): string[] {
  const filter = columnFilterSpec(id);
  return filter?.kind === "picks" ? filter.values(item) : [];
}
export function matchesFilters(item: Item, filters: ColumnFiltersState, except?: string): boolean {
  return filters.every(({ id, value }) => {
    if (id === except) return true;
    const filter = columnFilterSpec(id);
    if (filter?.kind === "text")
      return filter.value(item).toLowerCase().includes(String(value).toLowerCase());
    if (filter?.kind === "range")
      return inWindow(filter.at(item), readWindow(String(value), Date.now()));
    if (!Array.isArray(value) || value.length === 0) return true;
    return filter?.kind === "picks" && filter.match === "all"
      ? value.every((picked: string) =>
          facets(item, id).some((entry) => entry.toLowerCase() === picked.toLowerCase())
        )
      : facets(item, id).some((entry) => value.includes(entry));
  });
}
const EMPTY_GROUPS: readonly string[] = ["No epic", "Unknown epic", NOBODY_FACET, "Unassigned"];
export function compareGroups(id: string, a: string, b: string): number {
  const filter = columnFilterSpec(id);
  if (filter?.kind !== "picks" || filter.group === undefined) return 0;
  const order = filter.order;
  if (order === undefined) {
    const empty = Number(EMPTY_GROUPS.includes(a)) - Number(EMPTY_GROUPS.includes(b));
    return empty !== 0 ? empty : a.localeCompare(b, undefined, { numeric: true });
  }
  const place = (value: string) => {
    const index = order.indexOf(value);
    return index === -1 ? order.length : index;
  };
  return place(a) - place(b);
}
export function groupValue(id: string, item: Item): string {
  const filter = columnFilterSpec(id);
  return filter?.kind === "picks" && filter.group !== undefined ? filter.group(item) : "";
}
export function facetCounts(
  items: readonly Item[],
  id: string,
  filters: ColumnFiltersState,
  search: string
): Map<string, number> {
  const counts = new Map<string, number>();
  for (const item of items)
    if (matchesFilters(item, filters, id) && matchesSearch(item, search)) {
      for (const value of new Set(facets(item, id)))
        counts.set(value, (counts.get(value) ?? 0) + 1);
    }
  return counts;
}
const paramFor = (id: string) => {
  const filter = columnFilterSpec(id);
  return filter?.kind === "picks" && filter.param !== undefined ? filter.param : `f.${id}`;
};
const columnForParam: ReadonlyMap<string, string> = new Map(
  COLUMNS.map((column) => [paramFor(column.id), column.id])
);
const DEFAULT_SELECTION_LABEL = "Selected issues";

export interface IssueSelection {
  readonly keys: ReadonlySet<string>;
  readonly label: string;
}
export function readSelection(params: URLSearchParams): IssueSelection | null {
  const only = params.get("only");
  if (only === null) return null;
  return {
    keys: new Set(only.split(",").filter(Boolean)),
    label: params.get("onlyLabel") ?? DEFAULT_SELECTION_LABEL,
  };
}
export function selectIssues(
  params: URLSearchParams,
  keys: readonly string[],
  label: string
): URLSearchParams {
  const next = copyAddress(params);
  next.set("only", keys.join(","));
  next.set("onlyLabel", label);
  next.delete("status");
  next.set("nofilter", "1");
  next.delete("page");
  return next;
}
export function clearPicked(params: URLSearchParams): URLSearchParams {
  const next = copyAddress(params);
  next.delete("only");
  next.delete("onlyLabel");
  next.delete("page");
  return next;
}

const viewKey = (name: string, stateKey: string | undefined) =>
  stateKey === undefined ? name : `${stateKey}.${name}`;
const viewName = (key: string, stateKey: string | undefined): string | undefined =>
  stateKey === undefined
    ? key
    : key.startsWith(`${stateKey}.`)
      ? key.slice(stateKey.length + 1)
      : undefined;

export function readUrl(
  params: URLSearchParams,
  stateKey?: string,
  defaultSorting: SortingState = defaultView.sorting,
  start?: IssueQueryStart
): View {
  const key = (name: string) => viewKey(name, stateKey);
  const columns: readonly string[] = start === undefined ? columnIds : ISSUE_QUERY_COLUMNS;
  const sorting = (params.get(key("sort")) ?? "")
    .split(",")
    .map((part) => ({ id: part.replace(/^-/, ""), desc: part.startsWith("-") }))
    .filter(({ id }) => columns.includes(id));
  const grouping = params.get(key("group")) ?? "";
  const filters: ColumnFiltersState = [...new Set(params.keys())].flatMap((param) => {
    const id = columnForParam.get(viewName(param, stateKey) ?? "") ?? "";
    const filter = columnFilterSpec(id);
    return columns.includes(id)
      ? [
          {
            id,
            value:
              filter?.kind === "text" || filter?.kind === "range"
                ? params.get(param)
                : params
                    .getAll(param)
                    .map((value) =>
                      filter?.kind === "picks" && filter.normalize ? filter.normalize(value) : value
                    ),
          },
        ]
      : [];
  });
  if (start === undefined && params.get(key("unclaimed")) === "1") {
    const claim = filters.find((filter) => filter.id === "claim");
    if (claim === undefined) filters.push({ id: "claim", value: [UNCLAIMED_FACET] });
    else
      claim.value = [
        ...new Set([...(Array.isArray(claim.value) ? claim.value : []), UNCLAIMED_FACET]),
      ];
  }
  if (start === undefined) {
    if (!params.has(key("status")) && !params.has(key("nofilter")))
      filters.unshift(...defaultView.filters);
  } else {
    const removed = params.getAll(key("nofilter"));
    for (const filter of start.filters) {
      if (
        !filters.some(({ id }) => id === filter.id) &&
        !removed.includes(filter.id === "status" ? "1" : filter.id)
      )
        filters.push(filter);
    }
  }
  const page = Number(params.get(key("page")));
  const size = Number(params.get(key("size")));
  return {
    sorting:
      params.has(key("sort")) && params.get(key("sort")) === ""
        ? []
        : sorting.length
          ? sorting
          : defaultSorting,
    grouping: start === undefined && canGroupBy(grouping) ? [grouping] : [],
    filters,
    search: start === undefined ? (params.get(key("q")) ?? "") : "",
    page: Number.isSafeInteger(page) && page > 0 ? page - 1 : 0,
    pageSize: PAGE_SIZES.includes(size) ? size : defaultView.pageSize,
    selection: start === undefined ? readSelection(params) : null,
  };
}
export function isDefaultStatus(value: unknown): boolean {
  const picked = Array.isArray(value) ? value.map(String) : [];
  const fallback = (defaultView.filters[0]?.value ?? []) as string[];
  return picked.length === fallback.length && fallback.every((status) => picked.includes(status));
}
export function narrowsNothing(view: View): boolean {
  return (
    view.search.trim() === "" &&
    view.selection === null &&
    view.filters.every(({ id, value }) => id === "status" && isDefaultStatus(value))
  );
}
export function viewAnsweredByRead(view: View, everyIssue: boolean, rowsIn: number): boolean {
  return (
    view.sorting.length === 0 &&
    view.grouping.length === 0 &&
    narrowsNothing(view) &&
    view.filters.length === (everyIssue ? 0 : 1) &&
    pageStartsIn(view, rowsIn)
  );
}
export function pageStartsIn(view: View, rowsIn: number): boolean {
  return view.page * view.pageSize < rowsIn;
}
export function writeUrl(
  params: URLSearchParams,
  state: View,
  stateKey?: string,
  defaultSorting: SortingState = defaultView.sorting,
  start?: IssueQueryStart
): URLSearchParams {
  const key = (name: string) => viewKey(name, stateKey);
  const next = copyAddress(params);
  for (const param of [...next.keys()]) {
    const name = viewName(param, stateKey);
    if (
      name !== undefined &&
      (name.startsWith("f.") ||
        columnForParam.has(name) ||
        ["sort", "group", "q", "page", "size", "nofilter", "unclaimed"].includes(name))
    )
      next.delete(param);
  }
  const sort = sortText(state.sorting);
  if (sort !== sortText(defaultSorting)) next.set(key("sort"), sort);
  if (start === undefined) {
    if (state.grouping[0]) next.set(key("group"), state.grouping[0]);
    if (!state.filters.some(({ id }) => id === "status")) next.set(key("nofilter"), "1");
  } else {
    for (const { id } of start.filters) {
      if (!state.filters.some((filter) => filter.id === id)) {
        next.append(key("nofilter"), id === "status" ? "1" : id);
      }
    }
  }
  for (const filter of state.filters) {
    if (start === undefined && filter.id === "status" && isDefaultStatus(filter.value)) continue;
    if (start !== undefined) {
      if (!(ISSUE_QUERY_COLUMNS as readonly string[]).includes(filter.id)) continue;
      const initial = start.filters.find(({ id }) => id === filter.id)?.value;
      const selected = filter.value;
      if (
        Array.isArray(initial) &&
        Array.isArray(selected) &&
        initial.length === selected.length &&
        initial.every((value) => selected.includes(value))
      )
        continue;
    }
    const values = Array.isArray(filter.value) ? filter.value : [filter.value];
    for (const value of values) {
      if (filter.id === "claim" && value === UNCLAIMED_FACET) next.set(key("unclaimed"), "1");
      else next.append(key(paramFor(filter.id)), String(value));
    }
  }
  if (start === undefined && state.search) next.set(key("q"), state.search);
  if (state.page) next.set(key("page"), String(state.page + 1));
  if (state.pageSize !== defaultView.pageSize) next.set(key("size"), String(state.pageSize));
  if (start !== undefined) return next;
  next.delete("only");
  next.delete("onlyLabel");
  if (state.selection !== null) {
    next.set("only", [...state.selection.keys].join(","));
    if (state.selection.label !== DEFAULT_SELECTION_LABEL)
      next.set("onlyLabel", state.selection.label);
  }
  return next;
}

export function queuedInOrder(items: readonly Item[], keys: readonly string[]): string[] {
  return items
    .filter((item): item is Item & { queue: number } => item.queue !== undefined)
    .sort((a, b) => a.queue - b.queue)
    .filter((item) => keys.includes(item.issue.key))
    .map((item) => item.issue.key);
}

export function startNextWrites(
  items: readonly Item[],
  keys: readonly string[]
): { key: string; input: UpdateIssueInput }[] {
  const queue = items
    .filter((item) => item.queue !== undefined)
    .sort((a, b) => (a.queue ?? 0) - (b.queue ?? 0))
    .map((item) => item.issue.key);
  const queued = new Set(queue);
  const selected = keys.filter((key) => queued.has(key));
  const selectedKeys = new Set(selected);
  let before = queue.find((key) => !selectedKeys.has(key));
  const operations: { key: string; input: UpdateIssueInput }[] = [];
  for (const key of selected.reverse()) {
    if (before && queue.indexOf(key) > queue.indexOf(before)) {
      operations.push({ key, input: { rank: { before } } });
      queue.splice(queue.indexOf(key), 1);
      queue.splice(queue.indexOf(before), 0, key);
    }
    before = key;
  }
  return operations;
}
