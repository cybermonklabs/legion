import type { SortingState } from "@tanstack/react-table";
import { useMemo } from "react";
import {
  type TableAddress,
  type TableAddressGrammar,
  useTableAddress,
} from "../../lib/page-address";
import { defaultView, readUrl, type View, writeUrl } from "./issues-table-model";

export function useTableView(
  stateKey?: string,
  defaultSorting: SortingState = defaultView.sorting
): TableAddress<View> {
  const grammar = useMemo<TableAddressGrammar<View>>(
    () => ({
      read: (params) => readUrl(params, stateKey, defaultSorting),
      write: (params, view) => writeUrl(params, view, stateKey, defaultSorting),
    }),
    [stateKey, defaultSorting]
  );
  return useTableAddress(grammar);
}
