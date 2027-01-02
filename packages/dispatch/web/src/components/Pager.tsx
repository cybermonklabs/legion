import type { Table } from "@tanstack/react-table";
import { type ReactNode, type RefObject, useState } from "react";
import { textSecondaryOnCanvas } from "../theme/shell-classes";
import { CONTROL } from "./control-names";
import type { RowNoun } from "./DataTable";
import { MultiSelect } from "./MultiSelect";
import { StepButton } from "./StepButton";

export interface PagerOptions {
  readonly pageSizes: readonly number[];
  readonly allRows?: number;
  readonly testId: string;
  readonly total?: false;
}

export interface PagerProps<TData> extends PagerOptions {
  readonly noun: RowNoun;
  readonly table: Table<TData>;
  readonly loading?: boolean;
  readonly reading?: string;
  readonly unread?: string;
  readonly pagerRef?: RefObject<HTMLDivElement | null>;
}

const sentence = (word: string) => `${word.charAt(0).toLocaleUpperCase()}${word.slice(1)}`;

export function Pager<TData>({
  allRows = Number.MAX_SAFE_INTEGER,
  loading = false,
  noun,
  pageSizes,
  pagerRef,
  reading,
  table,
  testId,
  total: totals,
  unread,
}: PagerProps<TData>): ReactNode {
  const [choosing, setChoosing] = useState(false);
  const { pageIndex, pageSize } = table.getState().pagination;
  const { grouping } = table.getState();
  const rowsOnPages = table.getRowCount();
  const leafCount = table.getFilteredRowModel().rows.length;
  const groupCount = table.getGroupedRowModel().rows.length;
  const total = table.options.data.length;
  const { group, line } = noun;
  return (
    <div
      ref={pagerRef}
      data-control={CONTROL.pager}
      data-testid={testId}
      className={`flex shrink-0 flex-wrap items-center gap-3 text-sm ${textSecondaryOnCanvas}`}
    >
      {reading !== undefined ? (
        <span role="status">{reading}</span>
      ) : loading || totals === false ? null : (
        <span>
          {leafCount} of {total} {total === 1 ? noun.one : noun.many}
          {grouping.length > 0
            ? ` in ${groupCount} ${groupCount === 1 ? group.one : group.many}`
            : ""}
        </span>
      )}
      <span className="ml-auto">
        {loading
          ? null
          : pageSize >= allRows
            ? `All ${rowsOnPages} ${rowsOnPages === 1 ? line.one : line.many}`
            : `${sentence(line.many)} ${rowsOnPages === 0 ? 0 : pageIndex * pageSize + 1}–${Math.min((pageIndex + 1) * pageSize, rowsOnPages)}${totals === false ? "" : ` of ${rowsOnPages}`}`}
      </span>
      <StepButton
        onClick={() => table.previousPage()}
        refused={table.getCanPreviousPage() ? undefined : "This is the first page."}
      >
        ‹ Previous
      </StepButton>
      <span>
        Page {pageIndex + 1}
        {loading ? null : ` of ${Math.max(table.getPageCount(), 1)}`}
      </span>
      <StepButton
        onClick={() => table.nextPage()}
        pending={loading && unread === undefined && !table.getCanNextPage()}
        refused={
          table.getCanNextPage()
            ? undefined
            : (unread ?? (loading ? undefined : "This is the last page."))
        }
      >
        Next ›
      </StepButton>
      <MultiSelect
        emptyMessage="No page size matches."
        label={`${sentence(line.many)} per page`}
        mode="single"
        onOpenChange={setChoosing}
        onPick={(picked) => {
          if (picked !== String(pageSize)) table.setPageSize(Number(picked));
        }}
        open={choosing}
        optionLabel={(value) =>
          Number(value) >= allRows ? `All ${line.many}` : `${value} per page`
        }
        options={pageSizes.map(String)}
        searchLabel="Search page sizes"
        value={String(pageSize)}
      />
    </div>
  );
}
