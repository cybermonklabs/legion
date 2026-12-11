import type { SortingState } from "@tanstack/react-table";
import { useMemo } from "react";
import {
  type TableAddress,
  type TableAddressGrammar,
  useTableAddress,
} from "../../lib/page-address";
import { defaultView, readUrl, type View, writeUrl } from "./issues-table-model";

/**
 * The issue table's view — what it sorts, groups, filters, searches and pages by, and the issues
 * a link names (`only=`) — held in the page address, so a shared link opens the same table.
 * Everything about how that is read and written, `replace` included, is `lib/page-address.ts`'s;
 * this names the grammar. The project's spelling of its issue table is its own: `?status=`,
 * `?unclaimed=` and `?nofilter=` are the project's words, and the open statuses are a default a
 * shared link leaves out, so this table brings its own grammar rather than taking the ordinary
 * one (`tableAddressGrammar`).
 *
 * `stateKey` is the prefix the table's own controls are written under (`<stateKey>.sort`), so a
 * page drawing two tables gives each one its own; a table with none keeps the bare `sort`, `q`,
 * `group`, `page` and `size` this page has always published. `defaultSorting` is the sort the
 * table opens with, which a link leaves out: Queue, or the server's own order for a table read in
 * pages (`SERVER_ORDER`). The grammar is memoized on both, since `useTableAddress` memoizes the
 * view it reads on the grammar's identity.
 */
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
