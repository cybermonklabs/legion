import type { SortingState } from "@tanstack/react-table";
import {
  copyAddress,
  type TableAddressGrammar,
  type TableAddressView,
} from "../../lib/page-address";
import { PAGE_SIZES } from "../project/issues-table-model";
import { hasFilter, type TableColumn } from "./priority-table-model";

const DEFAULT_PAGE_SIZE = 50;

/** The ids a column had before, each with the id it has now, which an older link names: its sort
 *  is read under the column's id now, and its filter goes from the address at the next write. */
export type FormerColumnIds = ReadonlyMap<string, string>;

/**
 * How one table of these pages spells its view in the address, under its own prefix, so a
 * shared link opens every table of the page as the reader left it: `p.sort`, `p.group`, `p.q`,
 * `p.page` and `p.size` for the priorities table, and `p.f.<column>` for a column's own filter,
 * the `f.` before it so no column can take a control's name. Every table of these pages carries
 * a prefix, since the page draws several at once. The page reads and writes the address through
 * `lib/page-address.ts`'s `useTableAddress`, which this grammar is handed to.
 *
 * The view read is the table's own: a sort naming no column of the table falls back to
 * `defaultSorting`, and an empty one (`p.sort=`) is no sort at all; only a column that groups is
 * grouped by; a filter of a column the table does not have is left where it is, since it is
 * another table's or an older link's. A control at its default writes nothing, so a shared link
 * carries what the reader changed and nothing else, and every other table's parameters and
 * every other parameter are left alone. The search is read as the address holds it: the search
 * box cuts what the reader types (`useTableAddress`'s `setSearch`), and a write rewrites `q`
 * from what was read, so a cut on the way in would shorten a longer `?p.q=` a link carried as
 * soon as the reader sorted or paged. A sort under an id of `formerIds` is read as the column's
 * id now, and a filter under one goes from the address at the next write.
 */
export function priorityTableGrammar<Row>(
  prefix: string,
  columns: readonly TableColumn<Row>[],
  defaultSorting: SortingState,
  formerIds: FormerColumnIds
): TableAddressGrammar {
  const key = (name: string) => `${prefix}.${name}`;
  const ids = columns.map((column) => column.id);
  const fallback = defaultSorting.map(({ id, desc }) => `${desc ? "-" : ""}${id}`).join(",");
  return {
    read: (params): TableAddressView => {
      const sort = params.get(key("sort"));
      const sorting = (sort ?? "")
        .split(",")
        .map((part) => {
          const id = part.replace(/^-/, "");
          return { id: formerIds.get(id) ?? id, desc: part.startsWith("-") };
        })
        .filter(({ id }) => ids.includes(id));
      const filters = columns.flatMap((column) => {
        const values = params.getAll(key(`f.${column.id}`));
        // A filter of a column that has no filter (`hasFilter`), an older link's, filters nothing.
        if (values.length === 0 || !hasFilter(column)) return [];
        return [{ id: column.id, value: column.text === undefined ? values : (values[0] ?? "") }];
      });
      const group = params.get(key("group")) ?? "";
      const page = Number(params.get(key("page")));
      const size = Number(params.get(key("size")));
      return {
        sorting: sort === "" ? [] : sorting.length > 0 ? sorting : defaultSorting,
        grouping: columns.some((column) => column.id === group && column.group !== undefined)
          ? [group]
          : [],
        filters,
        search: params.get(key("q")) ?? "",
        page: Number.isSafeInteger(page) && page > 0 ? page - 1 : 0,
        pageSize: PAGE_SIZES.includes(size) ? size : DEFAULT_PAGE_SIZE,
      };
    },
    write: (params, view) => {
      const next = copyAddress(params);
      for (const name of ["sort", "group", "q", "page", "size"]) next.delete(key(name));
      for (const column of columns) next.delete(key(`f.${column.id}`));
      for (const from of formerIds.keys()) next.delete(key(`f.${from}`));
      const sort = view.sorting.map(({ id, desc }) => `${desc ? "-" : ""}${id}`).join(",");
      if (sort !== fallback) next.set(key("sort"), sort);
      if (view.grouping[0] !== undefined) next.set(key("group"), view.grouping[0]);
      for (const filter of view.filters) {
        const values = Array.isArray(filter.value)
          ? filter.value.map(String)
          : [String(filter.value)];
        for (const value of values) if (value !== "") next.append(key(`f.${filter.id}`), value);
      }
      if (view.search !== "") next.set(key("q"), view.search);
      if (view.page > 0) next.set(key("page"), String(view.page + 1));
      if (view.pageSize !== DEFAULT_PAGE_SIZE) next.set(key("size"), String(view.pageSize));
      return next;
    },
  };
}
