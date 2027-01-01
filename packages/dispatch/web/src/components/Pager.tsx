import type { Table } from "@tanstack/react-table";
import { type ReactNode, type RefObject, useState } from "react";
import { textSecondaryOnCanvas } from "../theme/shell-classes";
import { CONTROL, type ControlSize } from "./control-names";
import type { RowNoun } from "./DataTable";
import { MultiSelect } from "./MultiSelect";
import { StepButton } from "./StepButton";

export interface PagerOptions {
  readonly pageSizes: readonly number[];
  readonly allRows?: number;
  readonly testId: string;
  readonly total?: false;
  readonly turning?: "next" | "other" | "previous" | undefined;
}

export interface PagerProps<TData> extends PagerOptions {
  readonly noun: RowNoun;
  readonly table: Table<TData>;
  readonly loading?: boolean;
  readonly unread?: string;
  readonly pagerRef?: RefObject<HTMLDivElement | null>;
  readonly size?: ControlSize;
}

const sentence = (word: string) => `${word.charAt(0).toLocaleUpperCase()}${word.slice(1)}`;

export function Pager<TData>({
  allRows = Number.MAX_SAFE_INTEGER,
  loading = false,
  noun,
  pageSizes,
  pagerRef,
  size = "comfortable",
  table,
  testId,
  total: totals,
  turning,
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
      {loading || totals === false ? null : (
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
        pending={turning !== undefined}
        refused={table.getCanPreviousPage() ? undefined : "This is the first page."}
      >
        {turning === "previous" ? "Loading previous page…" : "‹ Previous"}
      </StepButton>
      <span>
        {turning === "other" ? "Loading page…" : `Page ${pageIndex + 1}`}
        {loading || turning === "other" ? null : ` of ${Math.max(table.getPageCount(), 1)}`}
      </span>
      <StepButton
        onClick={() => table.nextPage()}
        pending={
          turning !== undefined || (loading && unread === undefined && !table.getCanNextPage())
        }
        refused={
          table.getCanNextPage()
            ? undefined
            : (unread ?? (loading ? undefined : "This is the last page."))
        }
      >
        {turning === "next" ? "Loading next page…" : "Next ›"}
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
        size={size}
        value={String(pageSize)}
      />
    </div>
  );
}
