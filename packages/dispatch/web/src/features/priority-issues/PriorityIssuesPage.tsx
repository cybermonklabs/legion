import type {
  IssueListItemV2,
  IssueTimeline,
  MilestoneRead,
} from "@legion/contracts/dispatch-api-v2";
import { useQueries, useQuery } from "@tanstack/react-query";
import { type ReactNode, useCallback, useEffect, useMemo, useState } from "react";

import { isNotOfferedYet, issuePatchRequest } from "../../api/client";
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
import type { PagerOptions } from "../../components/Pager";
import { QueryError } from "../../components/QueryError";
import { useTableLayout } from "../../components/table-layout";
import { useKeymapScope } from "../../hooks/keymap";
import { useIsHuman } from "../../hooks/useIsHuman";
import { useTableAddress } from "../../lib/page-address";
import { textSecondaryOnCanvas } from "../../theme/shell-classes";
import {
  type MilestoneForecast,
  useMilestoneForecasts,
  useMinute,
  useReader,
  wallClock,
} from "../issue-page/timeline/milestone-entry";
import { rankMove } from "../priorities/priorities-model";
import { TableToolbar } from "../priorities/priority-table-controls";
import { compareHeadings, facetCounts, headingOf } from "../priorities/priority-table-model";
import { priorityTableGrammar } from "../priorities/priority-table-view";
import { ALL_ROWS, PAGE_SIZES } from "../project/issues-table-model";
import { useDocumentTitle } from "../shell/useDocumentTitle";
import { useKeyedWrite } from "../writes/useKeyedWrite";
import { MilestoneRows } from "./PriorityIssueMilestones";
import { PriorityIssueRow } from "./PriorityIssueRow";
import {
  dayWords,
  type IssueMilestones,
  milestoneLines,
  namesTasks,
  PRIORITY_ISSUE_WORDS,
  READING,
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
import { priorityIssuesKey, priorityIssuesQuery } from "./priority-issues-read";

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
const PAGER: PagerOptions = {
  allRows: ALL_ROWS,
  pageSizes: PAGE_SIZES,
  testId: "priority-issues-table-pager",
};
const LAYOUT_KEY = "dispatch.project-table.priority-issues";
const VIEW_ADDRESS = priorityTableGrammar("q", PRIORITY_ISSUE_COLUMNS, PRIORITY_ISSUE_SORTING);

interface RankMove {
  readonly key: string;
  readonly input: { readonly rank: { readonly after?: string; readonly before?: string } };
}

/** What the reads of one issue's milestones, and where they name tasks its timeline, say. */
function milestonesOf(
  milestones: { data?: MilestoneRead[]; error: unknown; isError: boolean } | undefined,
  timeline: { data?: IssueTimeline; isError: boolean; isPending: boolean } | undefined,
  now: number,
  clock: ReturnType<typeof wallClock>,
  reader: string | undefined,
  forecasts: ReadonlyMap<string, MilestoneForecast> | undefined
): IssueMilestones {
  if (milestones === undefined) return READING;
  if (milestones.isError) {
    return isNotOfferedYet(milestones.error) ? { kind: "unknown" } : { kind: "failed" };
  }
  const read = milestones.data;
  if (read === undefined) return READING;
  if (timeline?.isPending === true) return READING;
  return {
    kind: "read",
    lines: milestoneLines(read, timeline?.data, now, clock, reader, forecasts),
  };
}

type Forecasts = ReadonlyMap<string, MilestoneForecast>;

/** Reads the forecast of one issue's milestones and gives it to the page, which counts by it. */
function ForecastReader({
  issue,
  milestones,
  now,
  onForecast,
}: {
  issue: string;
  milestones: readonly MilestoneRead[];
  now: number;
  onForecast: (issue: string, forecasts: Forecasts) => void;
}): ReactNode {
  const forecasts = useMilestoneForecasts(issue, milestones, now);
  useEffect(() => onForecast(issue, forecasts), [forecasts, issue, onForecast]);
  return null;
}

function PriorityIssuesTable({ issues }: { issues: readonly IssueListItemV2[] }): ReactNode {
  const { params, view, setFilters, setGrouping, setPagination, setSearch, setSorting } =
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
  const [seen, setSeen] = useState<readonly string[]>([]);
  const [placed, setPlaced] = useState<{
    readonly from: readonly IssueListItemV2[];
    readonly order: readonly string[];
  }>();
  const onSeen = useCallback(
    (key: string) => setSeen((was) => (was.includes(key) ? was : [...was, key])),
    []
  );
  const [forecasts, setForecasts] = useState<ReadonlyMap<string, Forecasts>>(new Map());
  const onForecast = useCallback(
    (key: string, next: Forecasts) =>
      setForecasts((was) =>
        sameForecasts(was.get(key), next) ? was : new Map(was).set(key, next)
      ),
    []
  );
  const milestoneReads = useQueries({ queries: seen.map((key) => issueMilestonesQuery(key)) });
  const timelineKeys = seen.filter((_key, at) => {
    const read = milestoneReads[at]?.data;
    return read !== undefined && namesTasks(read);
  });
  const timelineReads = useQueries({
    queries: timelineKeys.map((key) => issueTimelineQuery(key)),
  });
  const milestones = useMemo(() => {
    const timelines = new Map(timelineKeys.map((key, at) => [key, timelineReads[at]]));
    return new Map(
      seen.map((key, at) => [
        key,
        milestonesOf(
          milestoneReads[at],
          timelines.get(key),
          now,
          clock,
          reader,
          forecasts.get(key)
        ),
      ])
    );
  }, [clock, forecasts, milestoneReads, now, reader, seen, timelineKeys, timelineReads]);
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
  });
  const { mutate } = patch;
  const move = useCallback(
    (key: string, onto: string) => {
      const rank = rankMove(order, key, onto);
      if (rank === undefined) return;
      setPlaced({ from: issues, order: movedOrder(order, key, onto) });
      mutate({ input: { rank }, key });
    },
    [issues, mutate, order]
  );
  const onMove = useCallback(
    (item: PriorityIssueItem, by: -1 | 1) => {
      const onto = order[order.indexOf(item.issue.key) + by];
      if (onto !== undefined) move(item.issue.key, onto);
    },
    [move, order]
  );
  const onOpen = useCallback(
    (item: PriorityIssueItem) =>
      setOpenKey((was) => (was === item.issue.key ? undefined : item.issue.key)),
    []
  );
  const onDragEnd = useCallback(() => setDragging(undefined), []);
  const actions = useMemo(
    () => ({
      canReorder,
      canWrite,
      compact,
      days,
      onDragEnd,
      onDragStart: setDragging,
      onMove,
      onOpen,
      onSeen,
      openKey,
    }),
    [canReorder, canWrite, compact, days, onDragEnd, onMove, onOpen, onSeen, openKey]
  );
  const model = useDataTable<PriorityIssueItem>({
    rows: items,
    columns: PRIORITY_ISSUE_COLUMN_DEFS,
    getRowId: (item) => item.issue.key,
    // An opened issue draws its milestones as more `<tr>`s of its own row, which the window cannot
    // measure. The priority list holds tens of issues, so drawing all of them is cheap.
    everyRow: true,
    layout,
    names: NAMES,
    state: {
      sorting: view.sorting,
      grouping: view.grouping,
      columnFilters: view.filters,
      globalFilter: view.search,
      pagination: { pageIndex: view.page, pageSize: view.pageSize },
    },
    onSortingChange: setSorting,
    onGroupingChange: setGrouping,
    onColumnFiltersChange: setFilters,
    onGlobalFilterChange: setSearch,
    onPaginationChange: setPagination,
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
      <div className="space-y-3" ref={attachAbove}>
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
          pager={PAGER}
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
                    if (key !== undefined) move(key, onto);
                  }}
                  row={row}
                />
              );
              return openKey === row.original.issue.key ? (
                <>
                  {issueRow}
                  <MilestoneRows compact={compact} days={days} item={row.original} row={row} />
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
      {seen.map((key, at) => {
        const read = milestoneReads[at]?.data;
        return read === undefined ? null : (
          <ForecastReader
            issue={key}
            key={key}
            milestones={read}
            now={now}
            onForecast={onForecast}
          />
        );
      })}
    </section>
  );
}

/** An experiment: the issues labelled priority, in rank order, with their milestones under them. */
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
      ) : list.data.length === 0 ? (
        <EmptyState label="Priority issues empty state" message={PRIORITY_ISSUE_WORDS.empty} />
      ) : (
        <PriorityIssuesTable issues={list.data} />
      )}
    </div>
  );
}
