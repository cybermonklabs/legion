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
  readonly turning?: "next" | "other" | "previous" | undefined;
}

export interface PagerProps<TData> extends PagerOptions {
  readonly noun: RowNoun;
  readonly table: Table<TData>;
  readonly loading?: boolean;
  readonly unread?: string;
  readonly pagerRef?: RefObject<HTMLDivElement | null>;
}

const sentence = (word: string) => `${word.charAt(0).toLocaleUpperCase()}${word.slice(1)}`;

export function Pager<TData>({
  noun,
  table,
  loading,
  total: totals,
  unread,
  ...options
}: PagerProps<TData>): ReactNode {
  const { pageIndex, pageSize } = table.getState().pagination;
  const grouped = table.getState().grouping.length > 0;
  const leafCount = table.getFilteredRowModel().rows.length;
  const groupCount = table.getGroupedRowModel().rows.length;
  const total = table.options.data.length;
  const { group } = noun;
  return (
    <PageControls
      {...options}
      canNext={table.getCanNextPage()}
      canPrevious={table.getCanPreviousPage()}
      line={noun.line}
      loading={loading}
      next={() => table.nextPage()}
      pageCount={table.getPageCount()}
      pageIndex={pageIndex}
      pageSize={pageSize}
      previous={() => table.previousPage()}
      rowsOnPages={table.getRowCount()}
      setPageSize={(size) => table.setPageSize(size)}
      summary={
        totals === false
          ? undefined
          : `${leafCount} of ${total} ${total === 1 ? noun.one : noun.many}${
              grouped ? ` in ${groupCount} ${groupCount === 1 ? group.one : group.many}` : ""
            }`
      }
      total={totals}
      unread={unread}
    />
  );
}

interface PageControlsProps extends PagerOptions {
  readonly canNext: boolean;
  readonly canPrevious: boolean;
  readonly line: RowNoun["line"];
  readonly loading?: boolean;
  readonly next: () => void;
  readonly pageCount: number;
  readonly pageIndex: number;
  readonly pageSize: number;
  readonly pagerRef?: RefObject<HTMLDivElement | null>;
  readonly previous: () => void;
  readonly rowsOnPages: number;
  readonly setPageSize: (size: number) => void;
  readonly summary?: string;
  readonly unread?: string;
}

export function PageControls({
  allRows = Number.MAX_SAFE_INTEGER,
  canNext,
  canPrevious,
  line,
  loading = false,
  next,
  pageCount,
  pageIndex,
  pageSize,
  pageSizes,
  pagerRef,
  previous,
  rowsOnPages,
  setPageSize,
  summary,
  testId,
  total: totals,
  turning,
  unread,
}: PageControlsProps): ReactNode {
  const [choosing, setChoosing] = useState(false);
  return (
    <div
      ref={pagerRef}
      data-control={CONTROL.pager}
      data-testid={testId}
      className={`flex shrink-0 flex-wrap items-center gap-3 text-sm ${textSecondaryOnCanvas}`}
    >
      {loading || summary === undefined ? null : <span>{summary}</span>}
      <span className="ml-auto">
        {loading
          ? null
          : pageSize >= allRows
            ? `All ${rowsOnPages} ${rowsOnPages === 1 ? line.one : line.many}`
            : `${sentence(line.many)} ${rowsOnPages === 0 ? 0 : pageIndex * pageSize + 1}–${Math.min((pageIndex + 1) * pageSize, rowsOnPages)}${totals === false ? "" : ` of ${rowsOnPages}`}`}
      </span>
      <StepButton
        onClick={previous}
        pending={turning !== undefined}
        refused={canPrevious ? undefined : "This is the first page."}
      >
        {turning === "previous" ? "Loading previous page…" : "‹ Previous"}
      </StepButton>
      <span>
        {turning === "other" ? "Loading page…" : `Page ${pageIndex + 1}`}
        {loading || turning === "other" ? null : ` of ${Math.max(pageCount, 1)}`}
      </span>
      <StepButton
        onClick={next}
        pending={turning !== undefined || (loading && unread === undefined && !canNext)}
        refused={canNext ? undefined : (unread ?? (loading ? undefined : "This is the last page."))}
      >
        {turning === "next" ? "Loading next page…" : "Next ›"}
      </StepButton>
      <MultiSelect
        emptyMessage="No page size matches."
        label={`${sentence(line.many)} per page`}
        mode="single"
        onOpenChange={setChoosing}
        onPick={(picked) => {
          if (picked !== String(pageSize)) setPageSize(Number(picked));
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
