import { ISSUE_STATUSES } from "@legion/contracts/dispatch-tools-constants";

import { statusLabel } from "../project/board-model";

export const ISSUE_LIST_PAGE_SIZE = 100;

export type ListParameter = readonly [key: string, value: string];

/** The page draws its controls from this declaration. Each address word, server parameter and
 *  control label has one definition here; project, label and login options come from the rows
 *  and address rather than a second fixed vocabulary. Filters combine with AND. */
export const controlSet = {
  view: {
    key: "view",
    label: "View",
    default: "all",
    options: [
      { value: "mine", label: "Mine", parameters: [["assignee", "me"]] },
      { value: "triage", label: "Triage", parameters: [["status", "triage"]] },
      { value: "pinned", label: "Pinned", parameters: [["pinned", "true"]] },
      { value: "all", label: "All", parameters: [] },
    ],
  },
  filters: [
    { key: "project", serverKey: "project", label: "Project", multiple: true },
    {
      key: "status",
      serverKey: "status",
      label: "Status",
      multiple: true,
      options: ISSUE_STATUSES.map((value) => ({ value, label: statusLabel(value) })),
    },
    {
      key: "priority",
      serverKey: "priority",
      label: "Priority",
      multiple: true,
      options: [
        { value: "0", label: "P0" },
        { value: "1", label: "P1" },
        { value: "2", label: "P2" },
        { value: "3", label: "P3" },
        { value: "none", label: "No priority" },
      ],
    },
    { key: "label", serverKey: "label", label: "Has label", multiple: true },
    { key: "nolabel", serverKey: "without_label", label: "Does not have label", multiple: true },
    {
      key: "assignee",
      serverKey: "assignee",
      label: "Assignee",
      multiple: false,
      presets: [
        { value: "me", label: "Me" },
        { value: "none", label: "Unassigned" },
      ],
    },
  ],
  hierarchy: {
    roots: { key: "roots", label: "Roots only" },
    parent: { key: "parent", label: "Direct children" },
    ancestor: { key: "ancestor", label: "Whole subtree" },
    label: "Parent",
    scopeLabel: "Parent scope",
  },
  group: {
    key: "group",
    label: "Group by",
    default: "none",
    options: [
      { value: "none", label: "Nothing", parameters: [] },
      { value: "project", label: "Project", parameters: [["group", "project"]] },
      { value: "status", label: "Status", parameters: [["group", "status"]] },
      { value: "priority", label: "Priority", parameters: [["group", "priority"]] },
    ],
  },
  sort: {
    key: "sort",
    label: "Sort by",
    default: "rank",
    options: [
      { value: "rank", label: "Board order", parameters: [["sort", "rank"]] },
      { value: "priority", label: "Priority", parameters: [["sort", "priority"]] },
      { value: "-updated", label: "Last updated", parameters: [["sort", "-updated"]] },
      { value: "-created", label: "Created", parameters: [["sort", "-created"]] },
    ],
  },
} as const;

export type ListView = (typeof controlSet.view.options)[number]["value"];
export type ListGrouping = (typeof controlSet.group.options)[number]["value"];
export type ListSort = (typeof controlSet.sort.options)[number]["value"];
export type ListFilter = (typeof controlSet.filters)[number];

/** The complete view of the address, including defaults. Mine and Triage expose their fixed
 *  control values here too, but the address omits those redundant filters. */
export interface ListAddress {
  readonly view: ListView;
  readonly project: readonly string[];
  readonly status: readonly string[];
  readonly priority: readonly string[];
  readonly label: readonly string[];
  readonly nolabel: readonly string[];
  readonly assignee: string;
  readonly roots?: boolean;
  readonly parent?: string;
  readonly ancestor?: string;
  readonly group: ListGrouping;
  readonly sort: ListSort;
}

export const defaultListAddress: ListAddress = {
  view: controlSet.view.default,
  project: [],
  status: [],
  priority: [],
  label: [],
  nolabel: [],
  assignee: "",
  group: controlSet.group.default,
  sort: controlSet.sort.default,
};

/** Filters are sets: their spelling and the cache key do not depend on selection order. Known
 *  vocabularies drop unknown words; free-valued filters keep every nonempty value. */
export function listFilterValues(filter: ListFilter, values: readonly string[]): string[] {
  return [...new Set(values)]
    .filter(
      (value) =>
        value !== "" &&
        (!("options" in filter) || filter.options.some((option) => option.value === value))
    )
    .sort();
}

/** A view's fixed filters, shared by its controls, address grammar and page parameters. */
export function fixedListFilters(view: ListView): Partial<ListAddress> {
  const parameters = controlSet.view.options.find((option) => option.value === view)?.parameters;
  const fixed: { assignee?: string; status?: readonly string[] } = {};
  for (const [key, value] of parameters ?? []) {
    if (key === "assignee") fixed.assignee = value;
    if (key === "status") fixed.status = [value];
  }
  return fixed;
}

/** Exactly one hierarchy parameter, in address and request order. Older addresses and saved
 *  page captures carry none. A conflicting direct link has one deterministic interpretation. */
export function listHierarchy(
  address: Pick<ListAddress, "roots" | "parent" | "ancestor">
): ListParameter | undefined {
  if (address.roots === true) return [controlSet.hierarchy.roots.key, "true"];
  if (address.parent) return [controlSet.hierarchy.parent.key, address.parent];
  if (address.ancestor) return [controlSet.hierarchy.ancestor.key, address.ancestor];
  return undefined;
}

/** The identity of one list, in canonical server-parameter order. View presets occupy their
 *  filter's slot, not an extra OR value. The page bound is part of that identity; a page's place
 *  and the position it reads from are not. */
export function listParameters(address: ListAddress): ListParameter[] {
  const effective = { ...address, ...fixedListFilters(address.view) };
  const parameters: ListParameter[] = [];
  for (const filter of controlSet.filters) {
    const value = effective[filter.key];
    const values = typeof value === "string" ? (value === "" ? [] : [value]) : value;
    for (const one of listFilterValues(filter, values)) parameters.push([filter.serverKey, one]);
  }
  const view = controlSet.view.options.find((option) => option.value === address.view);
  for (const parameter of view?.parameters ?? []) {
    if (!controlSet.filters.some((filter) => filter.serverKey === parameter[0])) {
      parameters.push(parameter);
    }
  }
  const hierarchy = listHierarchy(address);
  if (hierarchy !== undefined) parameters.push(hierarchy);
  parameters.push(
    ...(controlSet.group.options.find((option) => option.value === address.group)?.parameters ??
      []),
    ...(controlSet.sort.options.find((option) => option.value === address.sort)?.parameters ?? []),
    ["limit", String(ISSUE_LIST_PAGE_SIZE)]
  );
  return parameters;
}

/** The values `parameters` holds under the server's parameter `name`, in their canonical order:
 *  what a repeatable parameter sends, and at most one value for any other. The pairs are read
 *  here, not through a `URLSearchParams`: they are a request's, and this feature reads and writes
 *  its address through `lib/page-address.ts` alone (`components/one-definition.test.ts`). */
export function listParameterValues(parameters: readonly ListParameter[], name: string): string[] {
  return parameters.flatMap(([key, value]) => (key === name ? [value] : []));
}

/** GET /api/v2/issues reads one bounded page; the same ordered pairs identify its query. The
 *  first page (place 0) reads from the start. Each later page reads one row more than a page
 *  holds, from `after`, the position of the next-to-last row held before it, so its first row
 *  overlaps the last row held before it (`list-pages.ts`); with fewer than two rows held before
 *  it, it reads from the start. No page sends an offset. */
export function listPageParameters(
  address: ListAddress,
  place: number,
  after?: string
): ListParameter[] {
  const limit = String(place === 0 ? ISSUE_LIST_PAGE_SIZE : ISSUE_LIST_PAGE_SIZE + 1);
  const parameters = listParameters(address).map(
    ([key, value]): ListParameter => (key === "limit" ? [key, limit] : [key, value])
  );
  return after === undefined ? parameters : [...parameters, ["after", after]];
}

/** One page of one list, by its place in the list's chain of pages: 0 for the first page, 1 for
 *  the page read after it, and so on. Never the answer's offset, which is 0 for every page. */
export function issuesListQueryKey(address: ListAddress, place: number) {
  return ["issues-list", listParameters(address), place] as const;
}

export function issuesListRankQueryKey(issues: readonly string[]) {
  return ["issues-list-rank", ...issues] as const;
}

/** R8's rank marks describe the delivery-rank answer, never a client-computed place. */
export const rankWords = {
  own: "Own rank",
  inherited: "Rank from",
  blockedBy: "blocked_by",
  chain: "rank links",
  lent: "Rank lent by",
  stack: "stack",
  trunk: "trunk",
  pass: "pass",
  lending: "stack loans",
  notRead: "Rank not read",
  missing: "The rank read did not include this issue.",
  failed: "Could not read ranks.",
  invalidAnswer: "Dispatch returned an unreadable rank answer.",
  retry: "Retry",
} as const;
