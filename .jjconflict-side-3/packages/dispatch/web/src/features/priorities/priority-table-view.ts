import type { SortingState } from "@tanstack/react-table";
import {
  type TableAddressColumn,
  type TableAddressGrammar,
  tableAddressGrammar,
} from "../../lib/page-address";
import { PAGE_SIZES } from "../project/issues-table-model";
import { hasFilter, type TableColumn } from "./priority-table-model";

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
