import type { IssueListItemV2, MilestoneRead } from "@legion/contracts/dispatch-api-v2";
import { useQueries, useQuery } from "@tanstack/react-query";
import { type ReactNode, useCallback, useEffect, useMemo, useState } from "react";

import { issuePatchRequest } from "../../api/client";
import { issueMilestonesQuery, issueTimelineQuery } from "../../api/queries";
import {
  DataTable,
  type DataTableNames,
  type RowNoun,
  useDataTable,
} from "../../components/DataTable";
import { EmptyState } from "../../components/EmptyState";
import { LoadingSkeleton } from "../../components/LoadingSkeleton";
import { ListGroupRow } from "../../components/list/ListFrame";
import { PageTitle } from "../../components/PageHeader";
import { QueryError } from "../../components/QueryError";
import { useTableLayout } from "../../components/table-layout";
import { useKeymapScope } from "../../hooks/keymap";
import { useIsHuman } from "../../hooks/useIsHuman";
import { useTableAddress } from "../../lib/page-address";
import { textSecondaryOnCanvas } from "../../theme/shell-classes";
import { useMinute } from "../issue-page/plan-filter/gantt-clock";
import { wallClock } from "../issue-page/plan-filter/gantt-time";
import { useReader } from "../issue-page/timeline/milestone-asks";
import {
  type ForecastQueryResults,
  type MilestoneForecast,
  useMilestoneForecasts,
} from "../issue-page/timeline/milestone-forecast";
import { instant } from "../issue-page/timeline/timeline-arithmetic";
import { rankMove } from "../priorities/priorities-model";
import { TableToolbar } from "../priorities/priority-table-controls";
import { compareHeadings, facetCounts, headingOf } from "../priorities/priority-table-model";
import { priorityTableGrammar } from "../priorities/priority-table-view";
import { useDocumentTitle } from "../shell/useDocumentTitle";
import { useKeyedWrite } from "../writes/useKeyedWrite";
import { MilestoneRows } from "./PriorityIssueMilestones";
import { PriorityIssueRow } from "./PriorityIssueRow";
import {
  dayWords,
  issueMilestonesOf,
  namesTasks,
  PRIORITY_ISSUE_WORDS,
  sameForecasts,
} from "./priority-issue-lines";
import {
  PRIORITY_ISSUE_COLUMN_DEFS,
  PriorityIssueRowActionsContext,
} from "./priority-issues-columns";
import {
  buildPriorityIssueItems,
  matchesPriorityIssueSearch,
  movedOrder,
  PRIORITY_ISSUE_COLUMNS,
  PRIORITY_ISSUE_COLUMNS_BY_ID,
  PRIORITY_ISSUE_GROUP_ATTRIBUTE,
  PRIORITY_ISSUE_LAYOUT,
  PRIORITY_ISSUE_LINK_ATTRIBUTE,
  PRIORITY_ISSUE_PHONE_HIDDEN,
  PRIORITY_ISSUE_ROW_ATTRIBUTE,
  PRIORITY_ISSUE_SORTING,
  type PriorityIssueItem,
} from "./priority-issues-model";
import {
  inTurn,
  type PriorityIssuesRead,
  priorityIssuesKey,
  priorityIssuesQuery,
} from "./priority-issues-read";

const EMPTY_FACETS: ReadonlyMap<string, number> = new Map();
const NOUN: RowNoun = {
  group: { one: "group", many: "groups" },
  line: { one: "row", many: "rows" },
  many: "priority issues",
  one: "priority issue",
};
const NAMES: DataTableNames = {
  groupAttribute: PRIORITY_ISSUE_GROUP_ATTRIBUTE,
  keymap: {
    next: { id: "priority-issues-next", keys: "j", label: "Next priority issue" },
    open: { id: "priority-issues-open", keys: "o", label: "Open priority issue" },
    openOnEnter: {
      id: "priority-issues-open-enter",
      keys: "Enter",
      label: "Open the focused priority issue",
    },
    previous: { id: "priority-issues-previous", keys: "k", label: "Previous priority issue" },
    scope: "project",
  },
  linkAttribute: PRIORITY_ISSUE_LINK_ATTRIBUTE,
  rowAttribute: PRIORITY_ISSUE_ROW_ATTRIBUTE,
};
const LAYOUT_KEY = "dispatch.project-table.priority-issues";
const VIEW_ADDRESS = priorityTableGrammar("q", PRIORITY_ISSUE_COLUMNS, PRIORITY_ISSUE_SORTING);

interface RankMove {
  readonly key: string;
  readonly input: { readonly rank: { readonly after?: string; readonly before?: string } };
  readonly byKeys: boolean;
}

function focusHandle(key: string): void {
  requestAnimationFrame(() => {
    const row = document.querySelector(`[${PRIORITY_ISSUE_ROW_ATTRIBUTE}="${CSS.escape(key)}"]`);
    row?.querySelector<HTMLElement>("button[draggable]")?.focus();
  });
}

function keepAll(): void {}

type Forecasts = ReadonlyMap<string, MilestoneForecast>;

function ForecastReader({
  issue,
  milestones,
  now,
  onForecast,
  reads,
}: {
  issue: string;
  milestones: readonly MilestoneRead[];
  now: number;
  onForecast: (issue: string, forecasts: Forecasts) => void;
  reads: ForecastQueryResults;
}): ReactNode {
  const forecasts = useMilestoneForecasts(issue, milestones, now, undefined, reads);
  useEffect(() => onForecast(issue, forecasts), [forecasts, issue, onForecast]);
  return null;
}

function PriorityIssuesTable({ issues, total }: PriorityIssuesRead): ReactNode {
  const { params, view, setFilters, setGrouping, setSearch, setSorting } =
    useTableAddress(VIEW_ADDRESS);
  const stored = useTableLayout(LAYOUT_KEY, PRIORITY_ISSUE_LAYOUT);
  const { compact } = stored.responsive;
  const visibility = useMemo(
    () => (compact ? { ...stored.visibility, ...PRIORITY_ISSUE_PHONE_HIDDEN } : stored.visibility),
    [compact, stored.visibility]
  );
  const layout = { ...stored, visibility };
  const { attachAbove, boxWidth } = layout;
  const canWrite = useIsHuman();
  const reader = useReader();
  const now = useMinute();
  const timeZone = useMemo(() => new Intl.DateTimeFormat().resolvedOptions().timeZone, []);
  const clock = useMemo(() => wallClock(timeZone), [timeZone]);
  const days = useMemo(() => dayWords(timeZone, now), [now, timeZone]);
  const [openKey, setOpenKey] = useState<string>();
  const [dragging, setDragging] = useState<string>();
  const [openFilter, setOpenFilter] = useState<string>();
  const [placed, setPlaced] = useState<{
    readonly from: readonly IssueListItemV2[];
    readonly order: readonly string[];
  }>();
  const [forecasts, setForecasts] = useState<ReadonlyMap<string, Forecasts>>(new Map());
  const onForecast = useCallback(
    (key: string, next: Forecasts) =>
      setForecasts((was) =>
        sameForecasts(was.get(key), next) ? was : new Map(was).set(key, next)
      ),
    []
  );
  const keys = useMemo(() => issues.map((issue) => issue.key), [issues]);
  const milestoneReads = useQueries({
    queries: keys.map((key) => {
      const options = issueMilestonesQuery(key);
      return { ...options, queryFn: inTurn(options.queryFn) };
    }),
  });
  const timelineKeys = keys.filter((_key, at) => {
    const read = milestoneReads[at]?.data;
    return read !== undefined && namesTasks(read);
  });
  const timelineReads = useQueries({
    queries: timelineKeys.map((key) => {
      const options = issueTimelineQuery(key);
      return { ...options, queryFn: inTurn(options.queryFn) };
    }),
  });
  const reads = useMemo(() => {
    const milestones = new Map(keys.map((key, at) => [key, milestoneReads[at]]));
    const timelines = new Map<string, (typeof timelineReads)[number] | undefined>(
      timelineKeys.map((key, at) => [key, timelineReads[at]])
    );
    for (const [key, read] of milestones) {
      if (read?.isPending !== false) timelines.set(key, undefined);
    }
    return { milestones, timelines };
  }, [keys, milestoneReads, timelineKeys, timelineReads]);
  const milestones = useMemo(() => {
    return new Map(
      issues.map(({ closed_at, key }) => [
        key,
        issueMilestonesOf(
          reads.milestones.get(key),
          reads.timelines.get(key),
          { clock, closedAt: closed_at, day: days.at, now, reader },
          forecasts.get(key)
        ),
      ])
    );
  }, [clock, days, forecasts, issues, now, reader, reads]);
  const ordered = useMemo(() => {
    if (placed === undefined || placed.from !== issues) return issues;
    const byKey = new Map(issues.map((issue) => [issue.key, issue]));
    return placed.order.flatMap((key) => byKey.get(key) ?? []);
  }, [issues, placed]);
  const items = useMemo(() => buildPriorityIssueItems(ordered, milestones), [milestones, ordered]);
  const order = useMemo(() => items.map((item) => item.issue.key), [items]);
  const notOffered = [...milestones.values()].some((read) => read.kind === "unknown");
  const canReorder =
    view.grouping.length === 0 &&
    view.sorting.length === 1 &&
    view.sorting[0]?.id === "order" &&
    view.sorting[0]?.desc === false;
  const patch = useKeyedWrite<unknown, RankMove>({
    inline: true,
    label: ({ key }) => `Move ${key} in the order of the priority issues`,
    request: ({ input, key }) => issuePatchRequest(key, input),
    rereads: () => priorityIssuesKey,
    target: ({ key }) => `issue:${key}`,
    onError: (_error, { byKeys, key }) => {
      setPlaced(undefined);
      if (byKeys) focusHandle(key);
    },
  });
  const { mutate } = patch;
  const move = useCallback(
    (key: string, onto: string, byKeys: boolean) => {
      const rank = rankMove(order, key, onto);
      if (rank === undefined) return;
      setPlaced({ from: issues, order: movedOrder(order, key, onto) });
      mutate({ byKeys, input: { rank }, key });
      if (byKeys) focusHandle(key);
    },
    [issues, mutate, order]
  );
  const onOpen = useCallback(
    (item: PriorityIssueItem) =>
      setOpenKey((was) => (was === item.issue.key ? undefined : item.issue.key)),
    []
  );
  const onDragEnd = useCallback(() => setDragging(undefined), []);
  const model = useDataTable<PriorityIssueItem>({
    rows: items,
    columns: PRIORITY_ISSUE_COLUMN_DEFS,
    getRowId: (item) => item.issue.key,
    everyRow: true,
    layout,
    names: NAMES,
    state: {
      sorting: view.sorting,
      grouping: view.grouping,
      columnFilters: view.filters,
      globalFilter: view.search,
      pagination: { pageIndex: 0, pageSize: Math.max(items.length, 1) },
    },
    onSortingChange: setSorting,
    onGroupingChange: setGrouping,
    onColumnFiltersChange: setFilters,
    onGlobalFilterChange: setSearch,
    onPaginationChange: keepAll,
    viewKey: params.toString(),
    search: {
      column: "title",
      filterFn: (row, _id, search: string) => matchesPriorityIssueSearch(row.original, search),
    },
    groupOrder: {
      compare: (id, a, b) => compareHeadings(PRIORITY_ISSUE_COLUMNS_BY_ID, id, a, b),
      heading: (id, item) => headingOf(PRIORITY_ISSUE_COLUMNS_BY_ID, id, item),
    },
  });
  const { table } = model;
  const shownKey = table
    .getRowModel()
    .rows.filter((row) => !row.getIsGrouped())
    .map((row) => row.original.issue.key)
    .join("\n");
  const onMove = useCallback(
    (item: PriorityIssueItem, by: -1 | 1) => {
      const shown = shownKey.split("\n");
      const onto = shown[shown.indexOf(item.issue.key) + by];
      if (onto !== undefined) move(item.issue.key, onto, true);
    },
    [move, shownKey]
  );
  const actions = useMemo(
    () => ({
      canReorder,
      canWrite,
      compact,
      onDragEnd,
      onDragStart: setDragging,
      onMove,
      onOpen,
      openKey,
    }),
    [canReorder, canWrite, compact, onDragEnd, onMove, onOpen, openKey]
  );
  const facets = useMemo(
    () =>
      openFilter === undefined
        ? EMPTY_FACETS
        : facetCounts(
            items,
            PRIORITY_ISSUE_COLUMNS_BY_ID,
            openFilter,
            view.filters,
            view.search,
            matchesPriorityIssueSearch
          ),
    [items, openFilter, view.filters, view.search]
  );
  const visibleColumns = table.getVisibleLeafColumns().length;
  return (
    <section aria-label="Priority issues" className="space-y-3">
      {issues.map(({ closed_at, key }) => {
        const read = reads.milestones.get(key);
        if (read?.isError !== false || !read.data?.length) return null;
        return (
          <ForecastReader
            issue={key}
            key={key}
            milestones={read.data}
            now={instant(closed_at ?? null) ?? now}
            onForecast={onForecast}
            reads={reads}
          />
        );
      })}
      <div className="space-y-3" ref={attachAbove}>
        {total > issues.length ? (
          <p className={`text-sm ${textSecondaryOnCanvas}`} role="note">
            {PRIORITY_ISSUE_WORDS.first_of(issues.length, total)}
          </p>
        ) : null}
        {notOffered ? (
          <p className={`text-sm ${textSecondaryOnCanvas}`} role="note">
            {PRIORITY_ISSUE_WORDS.not_offered}
          </p>
        ) : null}
        <TableToolbar compact={compact} searchLabel="Search priority issues" table={table} />
      </div>
      <PriorityIssueRowActionsContext.Provider value={actions}>
        <DataTable
          empty="No priority issue matches these filters."
          filterCounts={facets}
          fitRows
          label="Priority issues list"
          model={model}
          noun={NOUN}
          onOpenFilterChange={setOpenFilter}
          openFilter={openFilter}
          scrollTestId="priority-issues-table-scroll"
          size="compact"
          sortOnlyOnPhone="order"
        >
          {({ group, index, measure, row }) => {
            if (row !== undefined) {
              const issueRow = (
                <PriorityIssueRow
                  dragging={dragging}
                  index={index}
                  label={`${row.original.order} ${row.original.issue.key} ${row.original.issue.title}`}
                  measure={measure}
                  onDrop={(onto) => {
                    const key = dragging;
                    setDragging(undefined);
                    if (key !== undefined) move(key, onto, false);
                  }}
                  row={row}
                />
              );
              return openKey === row.original.issue.key ? (
                <>
                  {issueRow}
                  <MilestoneRows compact={compact} item={row.original} row={row} />
                </>
              ) : (
                issueRow
              );
            }
            const { continued, row: grouped, shown } = group;
            const heading = String(grouped.groupingValue ?? "");
            const leaves = grouped.getLeafRows().filter((leaf) => !leaf.getIsGrouped()).length;
            const counted = `${leaves} ${leaves === 1 ? NOUN.one : NOUN.many}`;
            const count = (shown ?? leaves) === leaves ? counted : `${shown} of ${counted}`;
            return (
              <ListGroupRow
                columns={visibleColumns}
                continued={continued === true}
                count={count}
                expanded={grouped.getIsExpanded()}
                form="table"
                index={index}
                label={`${grouped.getIsExpanded() ? "Collapse" : "Expand"} ${heading}, ${count}${continued ? ", continued" : ""}`}
                measure={measure}
                onToggle={grouped.getToggleExpandedHandler()}
                title={heading}
                width={Math.max(180, boxWidth - 20)}
              />
            );
          }}
        </DataTable>
      </PriorityIssueRowActionsContext.Provider>
    </section>
  );
}

export function PriorityIssuesPage(): ReactNode {
  useDocumentTitle(PRIORITY_ISSUE_WORDS.title);
  useKeymapScope("project");
  const list = useQuery(priorityIssuesQuery());
  return (
    <div className="space-y-3">
      <header>
        <PageTitle>{PRIORITY_ISSUE_WORDS.title}</PageTitle>
      </header>
      {list.isPending ? (
        <LoadingSkeleton label="Loading the priority issues" />
      ) : list.isError ? (
        <QueryError
          error={list.error}
          message="Could not load the priority issues."
          onRetry={() => list.refetch()}
          retrying={list.isFetching}
        />
      ) : list.data.issues.length === 0 ? (
        <EmptyState label="Priority issues empty state" message={PRIORITY_ISSUE_WORDS.empty} />
      ) : (
        <PriorityIssuesTable issues={list.data.issues} total={list.data.total} />
      )}
    </div>
  );
}
