import type { IssueSummary } from "@legion/contracts";
import { SortButton } from "@legion/design/ui";
import { useQuery } from "@tanstack/react-query";
import type { ColumnDef } from "@tanstack/react-table";
import { type ReactNode, useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import { documentIssueQuery } from "../../api/issue-query";
import { hasAnswer, usePageRead } from "../../api/page-error";
import { userStateQuery } from "../../api/queries";
import { ColumnFilter } from "../../components/ColumnFilter";
import {
  DataTable,
  type DataTableNames,
  flexRender,
  type RowNoun,
  useDataTable,
} from "../../components/DataTable";
import { IssueRow } from "../../components/list/IssueRow";
import { StatusGlyph } from "../../components/list/status";
import { useErrorControl } from "../../components/PageError";
import { Pill } from "../../components/Pill";
import { QueryError } from "../../components/QueryError";
import { RefreshFailed } from "../../components/RefreshFailed";
import { TABLE_FRAME_MARK } from "../../components/table-keys";
import { type LayoutColumns, useTableLayout } from "../../components/table-layout";
import { stopUnlessPressed, useFocusHandOff } from "../../hooks/useFocusHandOff";
import { issueStatuses, statusText } from "../../lib/issue-status";
import { issuePriority } from "../issue/issue-priority";
import type { IssueListQuery } from "../refs/routes";
import { useIssueTableColumns } from "./issues-table-columns";
import {
  ALL_ROWS,
  buildItems,
  facetCounts,
  ISSUE_GROUP_ATTRIBUTE,
  ISSUE_LINK_ATTRIBUTE,
  ISSUE_QUERY_COLUMNS,
  ISSUE_ROW_ATTRIBUTE,
  type Item,
  issueQueryStart,
  PAGE_SIZES,
  priorityName,
  SERVER_ORDER,
} from "./issues-table-model";
import { useTableView } from "./issues-table-view";

const layoutSpec: LayoutColumns = {
  ids: ISSUE_QUERY_COLUMNS,
  hiddenByDefault: {},
  rowAttribute: ISSUE_ROW_ATTRIBUTE,
  sizes: { status: 100, key: 136, title: 360, priority: 109, asks: 104 },
  minimums: { status: 88, key: 96, title: 160, priority: 96, asks: 92 },
  fits: { key: {} },
  pins: {
    wide: { columns: ["status", "key", "title"], share: 0.72 },
    phone: { columns: ["status", "title"], share: 0.85, widths: {}, flexibleMin: 160 },
    flexible: "title",
  },
};

const names: DataTableNames = {
  groupAttribute: ISSUE_GROUP_ATTRIBUTE,
  linkAttribute: ISSUE_LINK_ATTRIBUTE,
  rowAttribute: ISSUE_ROW_ATTRIBUTE,
  keymap: {
    scope: "document",
    moveFrom: "row",
    next: { id: "document-issue-next", keys: "j", label: "Next issue" },
    previous: { id: "document-issue-previous", keys: "k", label: "Previous issue" },
    open: { id: "document-issue-open", keys: "o", label: "Open issue" },
    openOnEnter: { id: "document-issue-enter", keys: "Enter", label: "Open the focused issue" },
  },
};

const noun: RowNoun = {
  group: { one: "group", many: "groups" },
  line: { one: "row", many: "rows" },
  one: "issue",
  many: "issues",
};
const priorityValues = ["0", "1", "2", "3", ""];
const issueKeyOrder = new Intl.Collator(undefined, { numeric: true });
const noRows: readonly IssueSummary[] = [];
const noMoved: ReadonlySet<string> = new Set();
const noCounts: ReadonlyMap<string, number> = new Map();
const noAction = (): void => undefined;

export function IssueQueryTable({
  query,
  readAfter = 0,
  stateKey,
}: {
  readonly query: IssueListQuery;
  readonly readAfter?: number;
  readonly stateKey: string;
}): ReactNode {
  const start = useMemo(() => issueQueryStart(query), [query]);
  const { view, setFilters, setPagination, setSorting } = useTableView({
    sorting: SERVER_ORDER,
    start,
    stateKey,
  });
  const { filters } = view;
  const [openFilter, setOpenFilter] = useState<string>();
  const statusFilter = filters.find(({ id }) => id === "status")?.value;
  const priorityFilter = filters.find(({ id }) => id === "priority")?.value;
  const statuses: string[] = Array.isArray(statusFilter) ? statusFilter : [];
  const priorities = Array.isArray(priorityFilter)
    ? priorityFilter.filter((value: string) => priorityValues.includes(value))
    : [];
  const sectionRef = useRef<HTMLElement>(null);
  const retryGoes = useFocusHandOff((left) => stopUnlessPressed(left, sectionRef.current));
  const [readyAt, setReadyAt] = useState(0);
  const settled = readAfter === 0 || readyAt === readAfter;
  useLayoutEffect(() => {
    if (settled) return;
    const wait = readAfter - Date.now();
    if (wait <= 0) {
      setReadyAt(readAfter);
      return;
    }
    const timer = setTimeout(() => setReadyAt(readAfter), wait);
    return () => clearTimeout(timer);
  }, [readAfter, settled]);
  const options = documentIssueQuery({
    ...query,
    statuses,
    priorities: priorities.map((value) => (value === "" ? "none" : `P${value}`)),
  });
  const issues = useQuery({ ...options, enabled: settled });
  const read = usePageRead(options.queryKey, issues);
  const isPending = !settled || read.kind === "loading";
  const isSuccess = settled && hasAnswer(read);
  const replaced = settled && read.replaced;
  const errorControl = useErrorControl(replaced ? [read] : []);
  const loadedHeight = useRef(0);
  useLayoutEffect(() => {
    const section = sectionRef.current;
    if (section === null) return;
    // A returning tab can restore its scroll offset while the rows reload.
    section.style.minHeight =
      isPending && loadedHeight.current > 0 ? `${loadedHeight.current}px` : "";
    if (!isSuccess) return;
    const rememberHeight = () => {
      const height = section.getBoundingClientRect().height;
      if (height > 0) loadedHeight.current = height;
    };
    rememberHeight();
    const sizes =
      typeof ResizeObserver === "undefined" ? undefined : new ResizeObserver(rememberHeight);
    sizes?.observe(section);
    return () => sizes?.disconnect();
  }, [isPending, isSuccess]);
  const userState = useQuery(userStateQuery()).data;
  const answer = isSuccess ? (issues.data ?? noRows) : noRows;
  const items = useMemo(() => buildItems(answer, (actor) => actor.id), [answer]);
  const layout = useTableLayout("issue-query", layoutSpec);
  const { compact } = layout.responsive;
  const registered = useIssueTableColumns(userState, compact, noAction, layoutSpec, {
    showTitleDetails: false,
  });
  const columns = useMemo(() => {
    const all = new Map(registered.map((column) => [column.id, column]));
    const keyCell = all.get("key")?.cell;
    return ISSUE_QUERY_COLUMNS.flatMap((id): ColumnDef<Item>[] => {
      const column = all.get(id);
      if (column === undefined) return [];
      const listed = { ...column, enableGrouping: false, minSize: layoutSpec.minimums?.[id] };
      if (id === "status")
        return [
          {
            ...listed,
            cell: ({ row }) => (
              <span title={statusText(row.original.issue.status)}>
                <StatusGlyph status={row.original.issue.status} />
              </span>
            ),
          },
        ];
      if (id === "key")
        return [
          {
            ...listed,
            sortingFn: (a, b) => issueKeyOrder.compare(a.original.issue.key, b.original.issue.key),
          },
        ];
      if (id === "priority")
        return [
          {
            ...listed,
            cell: ({ row }) => priorityName(String(issuePriority(row.original.issue).level ?? "")),
            meta: { ...listed.meta, always: priorityValues },
          },
        ];
      if (id === "title" && compact)
        return [
          {
            ...listed,
            cell: (context) => (
              <div className="min-w-0 space-y-1">
                <div className="*:wrap-anywhere *:whitespace-normal">
                  {flexRender(keyCell, context)}
                </div>
                {flexRender(column.cell, context)}
              </div>
            ),
          },
        ];
      return [listed];
    });
  }, [compact, registered]);
  const model = useDataTable({
    columns,
    getRowId: (item) => item.issue.key,
    layout: compact ? { ...layout, visibility: { ...layout.visibility, key: false } } : layout,
    names,
    onColumnFiltersChange: setFilters,
    onGlobalFilterChange: noAction,
    onGroupingChange: noAction,
    onPaginationChange: setPagination,
    onSortingChange: setSorting,
    rows: items,
    state: {
      columnFilters: filters,
      globalFilter: "",
      grouping: [],
      pagination: { pageIndex: view.page, pageSize: view.pageSize },
      sorting: view.sorting,
    },
    viewKey: JSON.stringify(view),
  });
  const { table } = model;
  const keyColumn = compact ? table.getColumn("key") : undefined;
  const keyOrder = keyColumn?.getIsSorted();
  const lastPage = Math.max(0, table.getPageCount() - 1);
  useEffect(() => {
    if (isSuccess && view.page > lastPage) table.setPageIndex(lastPage);
  }, [isSuccess, lastPage, table, view.page]);
  const counts = useMemo(
    () => (openFilter === undefined ? noCounts : facetCounts(items, openFilter, filters, "")),
    [filters, items, openFilter]
  );
  const unloaded = new Map<string, readonly string[]>([
    [
      "status",
      statuses.length === 0 ? [] : issueStatuses.filter((value) => !statuses.includes(value)),
    ],
    [
      "priority",
      priorities.length === 0 ? [] : priorityValues.filter((value) => !priorities.includes(value)),
    ],
  ]);
  const chips = [
    ["Project", query.projects],
    ["Label", query.labels.map((value) => (/[,"\\]/.test(value) ? JSON.stringify(value) : value))],
  ] as const;
  const description = chips
    .flatMap(([field, values]) => (values.length ? [`${field} ${values.join(", ")}`] : []))
    .join("; ");
  const label = description === "" ? "Issues" : `Issues: ${description}`;
  return (
    <section
      aria-label={label}
      className="my-3 min-w-0 space-y-2"
      ref={sectionRef}
      {...TABLE_FRAME_MARK}
    >
      {description === "" ? null : (
        <div className="flex flex-wrap gap-2" ref={layout.attachAbove}>
          {chips.map(([field, values]) =>
            values.length === 0 ? null : (
              <Pill key={field}>
                {field}: {values.join(", ")}
              </Pill>
            )
          )}
        </div>
      )}
      {replaced ? (
        <QueryError
          error={read.error}
          errorControl={errorControl}
          message="Could not load issues."
          onRetry={() => void read.refetch()}
          reads={[read]}
          retryRef={retryGoes}
          retryWhat="issues"
        />
      ) : null}
      <RefreshFailed drawn={settled} reads={[read]} retryWhat="issues" what="the issues" />
      <DataTable
        empty={isPending ? "Loading issues…" : replaced ? "" : "No issues match these filters."}
        filterCounted={isSuccess}
        filterCounts={counts}
        filterUnloaded={unloaded}
        fitRows
        label={`${label} table`}
        model={model}
        noun={noun}
        onOpenFilterChange={setOpenFilter}
        openFilter={openFilter}
        pager={
          isSuccess
            ? { allRows: ALL_ROWS, pageSizes: PAGE_SIZES, testId: `${stateKey}-pager` }
            : undefined
        }
        renderFilter={
          compact
            ? ({ column, onOpenChange, open }) => (
                <span className="inline-flex items-center gap-1">
                  {column.id !== "title" || keyColumn === undefined ? null : (
                    <>
                      <SortButton
                        align="start"
                        onClick={keyColumn.getToggleSortingHandler()}
                        sorted={
                          keyOrder === "asc"
                            ? "ascending"
                            : keyOrder === "desc"
                              ? "descending"
                              : undefined
                        }
                        title="Sort by Key"
                      >
                        Key
                      </SortButton>
                      <ColumnFilter
                        column={keyColumn}
                        counts={noCounts}
                        noun={noun}
                        onOpenChange={(shown) => setOpenFilter(shown ? "key" : undefined)}
                        open={openFilter === "key"}
                        size="compact"
                        unloaded={[]}
                      />
                    </>
                  )}
                  <ColumnFilter
                    column={column}
                    counted={isSuccess}
                    counts={counts}
                    noun={noun}
                    onOpenChange={onOpenChange}
                    open={open}
                    size="compact"
                    unloaded={unloaded.get(column.id) ?? []}
                  />
                </span>
              )
            : undefined
        }
        scrollTestId={`${stateKey}-scroll`}
        size="compact"
      >
        {({ row, index, measure }) =>
          row === undefined ? null : (
            <IssueRow
              allIn={isSuccess}
              busy={false}
              index={index}
              measure={measure}
              moved={noMoved}
              onStartNext={undefined}
              row={row}
            />
          )
        }
      </DataTable>
    </section>
  );
}
