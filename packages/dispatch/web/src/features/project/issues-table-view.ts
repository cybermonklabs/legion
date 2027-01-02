import type { SortingState } from "@tanstack/react-table";
import { useMemo } from "react";
import { ALL_ROWS } from "../../components/page-sizes";
import {
  type TableAddress,
  type TableAddressGrammar,
  useTableAddress,
} from "../../lib/page-address";
import {
  columnIds,
  defaultView,
  type IssueQueryStart,
  readUrl,
  type View,
  writeUrl,
} from "./issues-table-model";

export type IssuesView = "done" | "open";

export const issuesViewOf = (params: URLSearchParams): IssuesView =>
  params.get("view") === "done" ? "done" : "open";

export const DONE_SORT: SortingState = [{ id: "closed", desc: true }];

const OPEN_ONLY_COLUMNS: readonly string[] = ["queue", "status"];
export const doneColumnIds = columnIds.filter((id) => !OPEN_ONLY_COLUMNS.includes(id));

export interface IssuesAddress {
  readonly sorting?: SortingState;
  readonly start?: IssueQueryStart;
  readonly stateKey?: string;
  readonly view?: IssuesView;
}

const doneGrammar: TableAddressGrammar<View> = {
  read: (params) => {
    const named = readUrl(params, undefined, DONE_SORT);
    const has = ({ id }: { id: string }) => doneColumnIds.includes(id);
    const sorting = named.sorting.filter(has);
    return {
      ...named,
      filters: named.filters.filter(has),
      grouping: named.grouping.filter((id) => doneColumnIds.includes(id)),
      pageSize: named.pageSize === ALL_ROWS ? defaultView.pageSize : named.pageSize,
      sorting: sorting.length === 0 ? DONE_SORT : sorting,
    };
  },
  write: (params, view) => {
    const sorting = view.sorting.length === 0 ? DONE_SORT : view.sorting;
    const next = writeUrl(params, { ...view, sorting }, undefined, DONE_SORT);
    next.delete("nofilter");
    return next;
  },
};

export function issuesGrammar({
  sorting = defaultView.sorting,
  start,
  stateKey,
  view = "open",
}: IssuesAddress): TableAddressGrammar<View> {
  if (view === "done") return doneGrammar;
  return {
    read: (params) => readUrl(params, stateKey, sorting, start),
    write: (params, next) => writeUrl(params, next, stateKey, sorting, start),
  };
}

export function useTableView({
  sorting,
  start,
  stateKey,
  view,
}: IssuesAddress): TableAddress<View> {
  const grammar = useMemo(
    () => issuesGrammar({ sorting, start, stateKey, view }),
    [sorting, start, stateKey, view]
  );
  return useTableAddress(grammar);
}
