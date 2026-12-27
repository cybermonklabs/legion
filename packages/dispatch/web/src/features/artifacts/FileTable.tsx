import { useQuery } from "@tanstack/react-query";
import type { ColumnDef, ColumnFiltersState, SortingState } from "@tanstack/react-table";
import { type ReactNode, useMemo, useState } from "react";

import type { Artifact, Version } from "../../api/types";
import { DataTable, DataTableCells, type DataTableNames, type RowNoun, useDataTable } from "../../components/DataTable";
import { useTableLayout } from "../../components/table-layout";
import { parseDelimited, tableColumns } from "./delimited";
import { FileLine } from "./FileLine";
import { FileText, utf8Text } from "./FileText";
import { TABLE_COLUMNS, TABLE_ROWS, TEXT_FILE_BYTES } from "./file-bounds";
import { loading, notUtf8, tableTooLarge, tooManyColumns, tooManyRows, unreadableDelimited } from "./file-words";
import { loggedTable } from "./logged-table";
import { compareTableNumbers, isTableNumber } from "./table-number";
import { readFailedLine, useFileBytes } from "./useFileBytes";

type Format = "csv" | "tsv" | "json";
type Parsed = { header: string[]; rows: string[][] };
type Row = readonly string[];

const NAMES: DataTableNames = {
  groupAttribute: "data-file-table-group",
  rowAttribute: "data-file-table-row",
  linkAttribute: "data-file-table-link",
  keymap: {
    scope: "project",
    next: { id: "file-table-next", keys: "j", label: "Next row" },
    previous: { id: "file-table-previous", keys: "k", label: "Previous row" },
    open: { id: "file-table-open", keys: "o", label: "Open row" },
    openOnEnter: { id: "file-table-open-enter", keys: "Enter", label: "Open focused row" },
  },
};
const NOUN: RowNoun = {
  one: "row", many: "rows",
  group: { one: "group", many: "groups" },
  line: { one: "row", many: "rows" },
};
const NO_COUNTS: ReadonlyMap<string, number> = new Map();

export function FileTable({ artifact, version, format }: { artifact: Artifact; version: Version; format: Format }): ReactNode {
  const tooLarge = version.size !== undefined && version.size > TEXT_FILE_BYTES;
  const bytes = useFileBytes(artifact, version, { enabled: !tooLarge });
  const blob = bytes.data?.blob;
  const oversized = tooLarge || (blob !== undefined && blob.size > TEXT_FILE_BYTES);
  const text = useQuery({
    enabled: blob !== undefined && !oversized,
    queryFn: () => blob === undefined ? null : utf8Text(blob),
    queryKey: ["artifact", artifact.id, "version", version.number, "utf-8"],
    staleTime: Number.POSITIVE_INFINITY,
  });
  const parsed = useMemo(() => {
    if (typeof text.data !== "string") return undefined;
    if (format === "json") {
      try { return { table: loggedTable(text.data, false) }; }
      catch { return { table: undefined }; }
    }
    const result = parseDelimited(text.data, format === "csv" ? "," : "\t");
    if (!result.ok) return { error: result };
    let width = result.header.length;
    for (const row of result.rows) width = Math.max(width, row.length);
    if (result.rows.length > TABLE_ROWS) return { rows: result.rows.length };
    if (width > TABLE_COLUMNS) return { columns: width };
    return { table: tableColumns(result.header, result.rows, false) };
  }, [format, text.data]);
  if (oversized) return <FileLine words={tableTooLarge(version.size ?? blob?.size ?? 0, TEXT_FILE_BYTES)} />;
  if (bytes.isError || text.isError) return <FileLine failed words={readFailedLine(bytes.error ?? text.error)} />;
  if (text.data === null) return <FileLine words={notUtf8} />;
  if (parsed === undefined) return <FileLine words={loading(artifact.name)} />;
  if ("error" in parsed && parsed.error !== undefined) return <FileText artifact={artifact} version={version} lead={unreadableDelimited(format.toUpperCase(), parsed.error)} />;
  if ("rows" in parsed && parsed.rows !== undefined) return <FileLine words={tooManyRows(parsed.rows)} />;
  if ("columns" in parsed && parsed.columns !== undefined) return <FileLine words={tooManyColumns(parsed.columns)} />;
  const table = "table" in parsed ? parsed.table : undefined;
  if (table === undefined) return <FileText artifact={artifact} version={version} />;
  if (table.rows.length > TABLE_ROWS) return <FileLine words={tooManyRows(table.rows.length)} />;
  if (table.header.length > TABLE_COLUMNS) return <FileLine words={tooManyColumns(table.header.length)} />;
  return <FileTableGrid key={`${artifact.id}:${version.number}`} artifact={artifact} table={table} />;
}

function FileTableGrid({ artifact, table }: { artifact: Artifact; table: Parsed }): ReactNode {
  const rows = table.rows;
  const ids = useMemo(() => table.header.map((_, index) => `column-${index}`), [table]);
  const columns = useMemo<ColumnDef<Row>[]>(() => {
    const numeric = table.header.map(() => true);
    for (const row of table.rows) for (let index = 0; index < row.length; index += 1) {
      const cell = row[index];
      if (numeric[index] && cell !== undefined && !isTableNumber(cell)) numeric[index] = false;
    }
    return table.header.map((name, index) => ({
      id: `column-${index}`, header: name,
      accessorFn: (row: Row) => row[index] ?? "",
      cell: ({ getValue }) => (
        <div className="max-h-32 overflow-auto whitespace-pre-wrap break-words">
          {getValue<string>()}
        </div>
      ),
      enableColumnFilter: false,
      sortDescFirst: false,
      meta: { numeric: numeric[index] === true },
      sortingFn: (a, b) => {
        const left = a.original[index] ?? "";
        const right = b.original[index] ?? "";
        return numeric[index] ? compareTableNumbers(left, right) : left.localeCompare(right);
      },
    }));
  }, [ids, table]);
  const layoutColumns = useMemo(() => ({ ids, rowAttribute: NAMES.rowAttribute }), [ids]);
  const layout = useTableLayout(`artifact-table:${artifact.id}`, layoutColumns);
  const [sorting, setSorting] = useState<SortingState>([]);
  const [grouping, setGrouping] = useState<string[]>([]);
  const [filters, setFilters] = useState<ColumnFiltersState>([]);
  const [search, setSearch] = useState("");
  const [pagination, setPagination] = useState({ pageIndex: 0, pageSize: TABLE_ROWS });
  const [openFilter, setOpenFilter] = useState<string>();
  const [drawn, setDrawn] = useState(false);
  const model = useDataTable({
    rows, columns, getRowId: (_row, index) => String(index), layout, names: NAMES,
    state: { sorting, grouping, columnFilters: filters, globalFilter: search, pagination },
    onSortingChange: setSorting, onGroupingChange: setGrouping, onColumnFiltersChange: setFilters,
    onGlobalFilterChange: setSearch, onPaginationChange: setPagination, viewKey: artifact.id,
  });
  return (
    <div data-file-view-drawn={drawn || rows.length === 0 ? "" : undefined}>
      <DataTable model={model} label={`${artifact.name} table`} scrollTestId="file-table" empty="This table has no rows." noun={NOUN}
        filterCounts={NO_COUNTS} openFilter={openFilter} onOpenFilterChange={setOpenFilter}
        renderGroup={() => null}
        renderRow={({ row, index, measure }) => (
          <tr data-index={index} data-file-table-row={row.id} ref={(element) => {
            measure(element);
            if (element !== null && !drawn) setDrawn(true);
          }}>
            <DataTableCells row={row} cellClass={(cell) => cell.column.columnDef.meta?.numeric ? "text-right" : ""} />
          </tr>
        )}
      />
    </div>
  );
}
