import type { Table } from "@tanstack/react-table";
import { type ReactNode, type RefObject, useState } from "react";
import { textSecondaryOnCanvas } from "../theme/shell-classes";
import { CONTROL, type ControlSize, type PageControlSize } from "./control-names";
import type { RowNoun } from "./DataTable";
import { MultiSelect } from "./MultiSelect";
import { StepButton } from "./StepButton";

/** What a pager takes from the page it belongs to beyond what its rows are called, which a
 *  table hands on unread. */
export interface PagerOptions {
  /** The page sizes the reader may choose, in the order they are offered. */
  readonly pageSizes: readonly number[];
  /** The page size that means every row, which reads as `All rows` rather than a count per
   *  page. Any size at least this big is that choice. */
  readonly allRows?: number;
  readonly testId: string;
}

/** A table's pager: the pages of a TanStack table, as every table draws them. */
interface TablePagerProps<TData> extends PagerOptions {
  readonly counted?: undefined;
  /** What the table's rows are called, and the words its groups and its lines are counted in:
   *  `3 of 40 issues in 4 groups`, `Rows 1–25 of 40`. The table's own `noun`. */
  readonly noun: RowNoun;
  readonly table: Table<TData>;
  /** Measured by `useTableLayout`, which gives the box the room left under this line. */
  readonly pagerRef?: RefObject<HTMLDivElement | null>;
  readonly size?: ControlSize;
}

/** Pages the server counts, outside a TanStack table (`Pager`'s `counted`): where the page shown
 *  stands among them, and its two steps. */
export interface CountedPages {
  /** Whether the host is reading a page a step asked for: each step says so (`aria-busy`). */
  readonly busy?: boolean;
  /** Whether a step back, and a step on, can be taken now; a step that cannot is held. */
  readonly canNext: boolean;
  readonly canPrevious: boolean;
  /** The line's count, in the host's words, which name its rows: "Threads 21–40 of 880". */
  readonly count: string;
  readonly onNext: () => void;
  readonly onPrevious: () => void;
  /** The page shown, from 1, and how many pages there are. */
  readonly page: number;
  readonly pages: number;
}

/** A pager of pages the server counts (dispatch://INFRA-6935, content PG-2 and PG-8). */
interface CountedPagerProps {
  readonly counted: CountedPages;
  readonly table?: undefined;
  /** How much room the steps take, the new issue page's control height (`page`) among them. */
  readonly size?: PageControlSize;
  readonly testId: string;
}

export type PagerProps<TData> = TablePagerProps<TData> | CountedPagerProps;

/** A caller's noun where a line starts with it: `rows` gives `Rows 1–25 of 40` and `Rows per
 *  page`, so the caller names its rows once rather than once per capitalisation. */
const sentence = (word: string) => `${word.charAt(0).toLocaleUpperCase()}${word.slice(1)}`;

/** The steps between pages and where the page shown stands among them, one run from either pager:
 *  ‹ Previous, "Page 2 of 44" and Next ›. A step that cannot be taken now is held, and each says
 *  so while the host reads the page a step asked for (`busy`). */
function PageSteps({
  busy,
  canNext,
  canPrevious,
  onNext,
  onPrevious,
  page,
  pages,
  size,
}: Omit<CountedPages, "count"> & { readonly size: PageControlSize }): ReactNode {
  return (
    <>
      <StepButton ariaDisabled={!canPrevious} busy={busy} onClick={onPrevious} size={size}>
        ‹ Previous
      </StepButton>
      <span>
        Page {page} of {Math.max(pages, 1)}
      </span>
      <StepButton ariaDisabled={!canNext} busy={busy} onClick={onNext} size={size}>
        Next ›
      </StepButton>
    </>
  );
}

/**
 * The one line under a table: how much of the listing it is showing, which page of it, the
 * steps between pages and how many rows a page holds. Every word it counts in is its caller's,
 * so the same pager serves a list of issues and a list of anything else.
 *
 * How many rows a page holds is picked from the shared single pick (`MultiSelect`), whose text
 * box narrows the page sizes. The list holds each size as a string, and a pick hands the table
 * the number back. A pick of the size a page holds sets nothing, as a `<select>` set to the value
 * it holds fires nothing.
 *
 * Pages the server counts, outside a table (`counted`, which Threads hands it), draw one run from
 * the line's start: the host's count ("Threads 21–40 of 880"), ‹ Previous, "Page 2 of 44" and
 * Next ›, with no "N of M" and no page-size pick. Under 400 px of the line's own width the count
 * stands on a line of its own, above the rest. Every page that hands a table draws the line as it
 * always has.
 */
export function Pager<TData>(props: PagerProps<TData>): ReactNode {
  const [choosing, setChoosing] = useState(false);
  if (props.counted !== undefined) {
    const { counted, size = "comfortable", testId } = props;
    return (
      <div
        data-control={CONTROL.pager}
        data-testid={testId}
        className={`@container flex shrink-0 flex-wrap items-center gap-3 text-sm ${textSecondaryOnCanvas}`}
      >
        <span className="@max-[25rem]:w-full">{counted.count}</span>
        <PageSteps {...counted} size={size} />
      </div>
    );
  }
  const {
    allRows = Number.MAX_SAFE_INTEGER,
    noun,
    pageSizes,
    pagerRef,
    size = "comfortable",
    table,
    testId,
  } = props;
  const { pageIndex, pageSize } = table.getState().pagination;
  const { grouping } = table.getState();
  const rowsOnPages = table.getPrePaginationRowModel().rows.length;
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
      <span>
        {leafCount} of {total} {total === 1 ? noun.one : noun.many}
        {grouping.length > 0
          ? ` in ${groupCount} ${groupCount === 1 ? group.one : group.many}`
          : ""}
      </span>
      <span className="ml-auto">
        {pageSize >= allRows
          ? `All ${rowsOnPages} ${rowsOnPages === 1 ? line.one : line.many}`
          : `${sentence(line.many)} ${rowsOnPages === 0 ? 0 : pageIndex * pageSize + 1}–${Math.min((pageIndex + 1) * pageSize, rowsOnPages)} of ${rowsOnPages}`}
      </span>
      <PageSteps
        canNext={table.getCanNextPage()}
        canPrevious={table.getCanPreviousPage()}
        onNext={() => table.nextPage()}
        onPrevious={() => table.previousPage()}
        page={pageIndex + 1}
        pages={table.getPageCount()}
        size={size}
      />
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
