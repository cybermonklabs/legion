import type { SortingState } from "@tanstack/react-table";
import {
  type TableAddressColumn,
  type TableAddressGrammar,
  tableAddressGrammar,
} from "../../lib/page-address";
import { PAGE_SIZES } from "../project/issues-table-model";
import { hasFilter, type TableColumn } from "./priority-table-model";

/**
 * How one table of these pages spells its view in the address, under its own prefix, so a
 * shared link opens every table of the page as the reader left it: `p.sort`, `p.group`, `p.q`,
 * `p.page` and `p.size` for the priorities table, and `p.f.<column>` for a column's own filter,
 * the `f.` before it so no column can take a control's name. Every table of these pages carries
 * a prefix, since the page draws several at once. The page reads and writes the address through
 * `lib/page-address.ts`'s `useTableAddress`, which this grammar is handed to.
 *
 * The view is the table's own, since the shared grammar is given the table's columns: a sort
 * naming no column of the table falls back to `defaultSorting`, and an empty one (`p.sort=`) is
 * no sort at all; only a column that groups is grouped by; a column's filter is one typed value
 * where the column declares `text`, the picked values where it declares `values`, and nothing
 * where it declares neither (`hasFilter`); a filter of a column the table does not have is left
 * where it is, since it is another table's or an older link's. The table opens with 50 rows a
 * page, and so does a link whose size is none of the issues table's (`PAGE_SIZES`).
 */
export function priorityTableGrammar<Row>(
  prefix: string,
  columns: readonly TableColumn<Row>[],
  defaultSorting: SortingState
): TableAddressGrammar {
  return tableAddressGrammar({
    prefix,
    pageSize: 50,
    pageSizes: PAGE_SIZES,
    defaultSorting,
    columns: columns.map(
      (column): TableAddressColumn => ({
        id: column.id,
        groups: column.group !== undefined,
        filter: column.text !== undefined ? "text" : hasFilter(column) ? "values" : "none",
      })
    ),
  });
}
