import type { Table } from "@tanstack/react-table";
import type { DisplayMenuSection } from "./DisplayMenu";

/**
 * The Group by section of an issue table's display menu: Nothing, then each column the table can
 * group by, under its header. A pick groups the rows by that column, or by nothing, and opens
 * every group. The choices follow `order`, a list of the table's columns by id, where a page gives
 * one, so they keep their order whatever order the columns are drawn in; else the columns' own.
 * The Issues tab and the priority pages draw it.
 */
export function groupBySection<Row>(
  table: Table<Row>,
  order?: readonly { readonly id: string }[]
): DisplayMenuSection {
  const groupable = table.getAllLeafColumns().filter((column) => column.getCanGroup());
  const placeOf = (id: string) => order?.findIndex((column) => column.id === id) ?? 0;
  const ordered =
    order === undefined ? groupable : [...groupable].sort((a, b) => placeOf(a.id) - placeOf(b.id));
  return {
    id: "group",
    label: "Group by",
    onChange: (next) => {
      table.setGrouping(next ? [next] : []);
      table.setExpanded(true);
    },
    options: [
      { label: "Nothing", value: "" },
      ...ordered.map((column) => ({ label: String(column.columnDef.header), value: column.id })),
    ],
    value: table.getState().grouping[0] ?? "",
  };
}
