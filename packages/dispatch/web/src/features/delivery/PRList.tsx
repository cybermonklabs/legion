import type {
  ColumnDef,
  ColumnFiltersState,
  GroupingState,
  OnChangeFn,
  PaginationState,
  Row,
  SortingFn,
  SortingState,
} from "@tanstack/react-table";
import { type ReactNode, useLayoutEffect, useMemo, useRef, useState } from "react";

import type { DeliveryPR, DeliverySessionGroup } from "../../api/types";
import {
  DataTable,
  type DataTableNames,
  flexRender,
  type RowNoun,
  useDataTable,
} from "../../components/DataTable";
import { type LayoutColumns, useTableLayout } from "../../components/table-layout";
import { inlineWarningText, successText, surfaceMutedHoverBg } from "../../theme/classes";
import {
  borderDefault,
  dangerText,
  linkText,
  surfaceBg,
  surfaceMutedBg,
  textMutedOnSurface,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { useKeymapScope } from "../shell/keymap";
import { watchFocusLeaving } from "../shell/roving";
import {
  type ColorFacet,
  colorKeyFor,
  PLACEHOLDER_COLOR,
  type SeriesToken,
} from "./lib/colorScale";
import { FACET_PARAMS } from "./lib/facets";
import { formatMinutes } from "./lib/format";
import {
  buildPRListRows,
  compareIssueSort,
  type IssueSortKey,
  type PRListRow,
  ROW_HEIGHT_PX,
} from "./lib/prList";
import {
  COLUMNS,
  type ColumnId,
  columnFacetValue,
  FIXED_FACET_VALUES,
  isColumnFacet,
} from "./lib/prListColumns";

const PR_ROW_ATTRIBUTE = "data-pr-row";
const PR_OPEN_ATTRIBUTE = "data-pr-open";

const PR_LAYOUT_KEY = "dispatch.delivery-prs";
const PR_LAYOUT_COLUMNS: LayoutColumns = {
  ids: COLUMNS.map((column) => column.id),
  minimums: Object.fromEntries(COLUMNS.map((column) => [column.id, column.min])),
  rowAttribute: PR_ROW_ATTRIBUTE,
  sizes: Object.fromEntries(COLUMNS.map((column) => [column.id, column.size])),
};

const PR_TABLE_NAMES: DataTableNames = {
  groupAttribute: "data-pr-group",
  keymap: {
    moveFrom: "row",
    next: { id: "delivery-next", keys: "ArrowDown", label: "Next pull request" },
    open: { id: "delivery-open", keys: "o", label: "Open the pull request's details" },
    openOnEnter: {
      id: "delivery-open-enter",
      keys: "Enter",
      label: "Open the focused pull request",
    },
    previous: { id: "delivery-previous", keys: "ArrowUp", label: "Previous pull request" },
    scope: "delivery",
  },
  linkAttribute: PR_OPEN_ATTRIBUTE,
  rowAttribute: PR_ROW_ATTRIBUTE,
};

const PR_NOUN: RowNoun = {
  group: { one: "group", many: "groups" },
  line: { one: "row", many: "rows" },
  many: "PRs",
  one: "PR",
};

const NO_GROUPING: GroupingState = [];
const ONE_PAGE: PaginationState = { pageIndex: 0, pageSize: Number.MAX_SAFE_INTEGER };

const DEPLOYED_TONE: Record<DeliveryPR["deployed_status"], string> = {
  deployed: successText,
  waiting: inlineWarningText,
  not_tracked: textMutedOnSurface,
};

const dateTime = new Intl.DateTimeFormat(undefined, {
  month: "short",
  day: "numeric",
  hour: "numeric",
  minute: "2-digit",
});

const serverFiltered = () => true;

const byText: SortingFn<PRListRow> = (a, b, id) =>
  String(a.getValue(id)).localeCompare(String(b.getValue(id)), undefined, { numeric: true });

const byNumber: SortingFn<PRListRow> = (a, b, id) =>
  Number(a.getValue(id)) - Number(b.getValue(id));

const byIssue: SortingFn<PRListRow> = (a, b, id) =>
  compareIssueSort(a.getValue<IssueSortKey>(id), b.getValue<IssueSortKey>(id));

function Deployed({
  onSelectRun,
  row,
}: {
  onSelectRun: (runId: number) => void;
  row: PRListRow;
}): ReactNode {
  const runId = row.pr.deploy_run;
  const label = <span className={DEPLOYED_TONE[row.pr.deployed_status]}>{row.deployedLabel}</span>;
  return (
    <span className="truncate">
      {runId === null ? (
        label
      ) : (
        <button
          aria-label={`Open deploy run #${runId}`}
          className="underline"
          onClick={(event) => {
            event.stopPropagation();
            onSelectRun(runId);
          }}
          type="button"
        >
          {label}
        </button>
      )}
      {row.deployedMs === undefined ? null : (
        <span className={textSecondaryOnSurface}> {dateTime.format(row.deployedMs)}</span>
      )}
    </span>
  );
}

interface PRCellInputs {
  readonly colorBy: ColorFacet;
  readonly colorScale: ReadonlyMap<string, SeriesToken>;
  readonly issueTitles: Readonly<Record<string, string>>;
  readonly onSelectRun: (runId: number) => void;
  readonly sessionGroups: readonly DeliverySessionGroup[];
}

function usePRColumns(inputs: PRCellInputs): ColumnDef<PRListRow>[] {
  const live = useRef(inputs);
  live.current = inputs;
  return useMemo(() => {
    const renderings: Record<ColumnId, Partial<ColumnDef<PRListRow>>> = {
      color: {
        cell: ({ row }) => (
          <span
            aria-hidden="true"
            className="block size-2 rounded-full"
            style={{
              backgroundColor: `var(${live.current.colorScale.get(colorKeyFor(row.original.pr, live.current.colorBy)) ?? PLACEHOLDER_COLOR})`,
            }}
          />
        ),
      },
      merged: {
        accessorFn: (row) => row.mergedMs,
        sortingFn: byNumber,
        sortUndefined: "last",
        cell: ({ row }) =>
          row.original.mergedMs === undefined ? null : (
            <span title={new Date(row.original.mergedMs).toLocaleString()}>
              {dateTime.format(row.original.mergedMs)}
            </span>
          ),
      },
      pr: {
        accessorFn: (row) => row.prLabel,
        sortingFn: byText,
        cell: ({ row }) => (
          <a
            className={`truncate hover:underline ${linkText}`}
            href={row.original.pr.url}
            onClick={(event) => event.stopPropagation()}
            rel="noreferrer"
            target="_blank"
            title={row.original.pr.id}
          >
            {row.original.prLabel}
          </a>
        ),
      },
      title: {
        accessorFn: (row) => row.pr.title,
        sortingFn: byText,
        cell: ({ row }) => (
          <span className="truncate" data-pr-open="" title={row.original.pr.title}>
            {row.original.pr.title}
          </span>
        ),
      },
      issue: {
        accessorFn: (row) => row.issueSort,
        sortingFn: byIssue,
        sortUndefined: "last",
        cell: ({ row }) => (
          <span
            className={`truncate ${row.original.issueSort === undefined ? textMutedOnSurface : ""}`}
          >
            {row.original.issueLabel}
          </span>
        ),
      },
      parentAgent: {
        accessorFn: (row) => row.parentAgentSort,
        sortingFn: byText,
        sortUndefined: "last",
        cell: ({ row }) => (
          <span
            className={`truncate ${row.original.parentAgentSort === undefined ? textMutedOnSurface : ""}`}
            title={row.original.parentAgentLabel}
          >
            {row.original.parentAgentLabel}
          </span>
        ),
      },
      author: {
        accessorFn: (row) => row.pr.author,
        sortingFn: byText,
        cell: ({ row }) => <span className="truncate">{row.original.pr.author}</span>,
      },
      size: {
        accessorFn: (row) => row.size,
        sortingFn: byNumber,
        sortUndefined: "last",
        cell: ({ row }) =>
          row.original.pr.additions === null || row.original.pr.deletions === null ? null : (
            <span className="tabular-nums">
              <span className={successText}>+{row.original.pr.additions}</span>{" "}
              <span className={dangerText}>-{row.original.pr.deletions}</span>
            </span>
          ),
      },
      deployed: {
        accessorFn: (row) => row.deployedMs,
        sortingFn: byNumber,
        sortUndefined: "last",
        cell: ({ row }) => <Deployed onSelectRun={live.current.onSelectRun} row={row.original} />,
      },
      leadTime: {
        accessorFn: (row) => row.leadTimeMinutes,
        sortingFn: byNumber,
        sortUndefined: "last",
        cell: ({ row }) =>
          row.original.leadTimeMinutes === undefined ? null : (
            <span className="tabular-nums" title="Merge to production">
              {formatMinutes(row.original.leadTimeMinutes)}
            </span>
          ),
      },
      rework: {
        accessorFn: (row) => Number(row.pr.rework),
        sortingFn: byNumber,
        cell: ({ row }) =>
          row.original.pr.rework ? <span className={inlineWarningText}>rework</span> : null,
      },
    };
    return COLUMNS.map(({ id, label, min, size, sortable }) => {
      const facet = isColumnFacet(id) ? id : undefined;
      const fixed = facet === undefined ? undefined : FIXED_FACET_VALUES[facet];
      return {
        ...renderings[id],
        header: label,
        id,
        minSize: min,
        size,
        enableSorting: sortable !== false,
        sortDescFirst: false,
        enableColumnFilter: facet !== undefined,
        enableGrouping: false,
        ...(facet === undefined
          ? {}
          : {
              filterFn: serverFiltered,
              meta: {
                show: (value: string) => columnFacetValue(facet, value, live.current),
                ...(fixed === undefined ? {} : { always: fixed, order: fixed }),
              },
            }),
      };
    });
  }, []);
}

export function PRList({
  allRepos,
  colorBy,
  colorScale,
  columnFilters,
  counted,
  facetCounts,
  issueTitles,
  onColumnFiltersChange,
  onSelect,
  onSelectRun,
  onSortingChange,
  prs,
  selectedId,
  sessionGroups,
  sorting,
}: {
  prs: readonly DeliveryPR[];
  allRepos: readonly string[];
  colorBy: ColorFacet;
  colorScale: ReadonlyMap<string, SeriesToken>;
  columnFilters: ColumnFiltersState;
  counted: boolean;
  facetCounts: Readonly<Record<string, Readonly<Record<string, number>>>>;
  issueTitles: Readonly<Record<string, string>>;
  onColumnFiltersChange: OnChangeFn<ColumnFiltersState>;
  onSelect: (id: string) => void;
  onSelectRun: (runId: number) => void;
  onSortingChange: OnChangeFn<SortingState>;
  selectedId: string | undefined;
  sessionGroups: readonly DeliverySessionGroup[];
  sorting: SortingState;
}): ReactNode {
  useKeymapScope("delivery");
  const layout = useTableLayout(PR_LAYOUT_KEY, PR_LAYOUT_COLUMNS);
  const [openFilter, setOpenFilter] = useState<string>();
  const rows = useMemo(
    () => buildPRListRows(prs, allRepos, sessionGroups),
    [prs, allRepos, sessionGroups]
  );
  const columns = usePRColumns({
    colorBy,
    colorScale,
    issueTitles,
    onSelectRun,
    sessionGroups,
  });
  const { state, viewKey } = useMemo(
    () => ({
      state: {
        columnFilters,
        globalFilter: "",
        grouping: NO_GROUPING,
        pagination: ONE_PAGE,
        sorting,
      },
      viewKey: `${JSON.stringify(sorting)}|${JSON.stringify(columnFilters)}`,
    }),
    [columnFilters, sorting]
  );
  const model = useDataTable<PRListRow>({
    columns,
    getRowId: (row) => row.pr.id,
    layout,
    names: PR_TABLE_NAMES,
    onColumnFiltersChange,
    onGlobalFilterChange: () => {},
    onGroupingChange: () => {},
    onPaginationChange: () => {},
    onSortingChange,
    rowHeight: ROW_HEIGHT_PX,
    rows,
    state,
    viewKey,
  });
  const jumpTo = useRef<{ id: string; cancel: () => void } | null>(null);
  useLayoutEffect(() => () => jumpTo.current?.cancel(), []);
  const rowElement = (id: string) =>
    layout.scrollRef.current?.querySelector<HTMLElement>(
      `[${PR_ROW_ATTRIBUTE}="${CSS.escape(id)}"]`
    ) ?? null;
  useLayoutEffect(() => {
    const pending = jumpTo.current;
    if (pending === null) return;
    if (!model.displayRows.some(({ row }) => row.id === pending.id)) {
      pending.cancel();
      return;
    }
    const element = rowElement(pending.id);
    if (element === null) return;
    pending.cancel();
    element.focus({ preventScroll: true });
  });
  const jump = (end: "first" | "last") => {
    jumpTo.current?.cancel();
    const lines = model.displayRows;
    const line = end === "first" ? lines[0] : lines.at(-1);
    if (line === undefined) return;
    const origin = document.activeElement;
    const pending = {
      cancel: (): void => {
        stopWatching();
        if (jumpTo.current === pending) jumpTo.current = null;
      },
      id: line.row.id,
    };
    const stopWatching = watchFocusLeaving((into) => into === origin, pending.cancel);
    jumpTo.current = pending;
    model.virtualizer.scrollToIndex(end === "first" ? 0 : lines.length - 1, { align: "auto" });
    const element = rowElement(line.row.id);
    if (element !== null) {
      pending.cancel();
      element.focus();
    }
  };

  const openFacet = isColumnFacet(openFilter) ? openFilter : undefined;
  const counts = useMemo(() => {
    if (openFacet === undefined) return new Map<string, number>();
    const facet = FACET_PARAMS[openFacet];
    return new Map(Object.entries(facetCounts[facet] ?? {}));
  }, [facetCounts, openFacet]);

  return (
    <DataTable
      empty="No PRs in the current filter/window."
      fillColumn="title"
      filterCounted={counted}
      filterCounts={counts}
      label="Merged pull requests"
      model={model}
      noun={PR_NOUN}
      onOpenFilterChange={setOpenFilter}
      openFilter={openFilter}
      renderGroup={() => null}
      renderRow={({ index, measure, row }) => (
        <PRRow
          index={index}
          measure={measure}
          onJump={jump}
          onSelect={onSelect}
          row={row}
          selected={row.original.pr.id === selectedId}
        />
      )}
      scrollTestId="delivery-pr-list"
      size="compact"
      stackColumn="title"
    />
  );
}

const CELL_BOX = { height: ROW_HEIGHT_PX - 1 } as const;

function PRRow({
  index,
  measure,
  onJump,
  onSelect,
  row,
  selected,
}: {
  index: number;
  measure: (element: Element | null) => void;
  onJump: (end: "first" | "last") => void;
  onSelect: (id: string) => void;
  row: Row<PRListRow>;
  selected: boolean;
}): ReactNode {
  return (
    <tr
      aria-selected={selected}
      className={`cursor-pointer outline-none ${selected ? surfaceMutedBg : `${surfaceBg} ${surfaceMutedHoverBg}`}`}
      data-index={index}
      data-pr-row={row.original.pr.id}
      onClick={() => onSelect(row.original.pr.id)}
      onKeyDown={(event) => {
        if (event.key !== "Home" && event.key !== "End") return;
        event.preventDefault();
        onJump(event.key === "Home" ? "first" : "last");
      }}
      ref={measure}
      tabIndex={-1}
    >
      {row.getVisibleCells().map((cell) => (
        <td
          className={`overflow-hidden border-b px-1.5 py-0 text-xs whitespace-nowrap ${borderDefault} ${selected ? surfaceMutedBg : ""}`}
          key={cell.id}
          style={{ width: cell.column.getSize() }}
        >
          <span className="flex min-w-0 items-center" style={CELL_BOX}>
            {flexRender(cell.column.columnDef.cell, cell.getContext())}
          </span>
        </td>
      ))}
    </tr>
  );
}
