import { type ReactNode, useState } from "react";

import { textGlyph } from "../../components/bar-look";
import type { DisplayMenuProps } from "../../components/DisplayMenu";
import type { FilterChip } from "../../components/filter-chips";
import { ControlRow } from "../../components/list/ControlRow";
import { MultiSelect } from "../../components/MultiSelect";
import { SegmentedControl, type SegmentedControlProps } from "../../components/SegmentedControl";
import { useNestedPanels } from "../../components/useNestedPanels";
import { capSearchQuery } from "../../lib/page-address";
import { DIMENSION_LABELS, filterCounts } from "../inbox/grouping";
import type { InboxListRow } from "../inbox/list-row";
import { THREAD_ORDER_LABELS, THREAD_ORDERS, useThreadOrder } from "../threads/thread-order";
import type { ThreadsRow } from "./handoff-rows";
import {
  type ClosedOf,
  inThreadsFilters,
  THREADS_FILTER_FIELDS,
  THREADS_FILTER_LABELS,
  THREADS_SECTION_LABELS,
  THREADS_SECTIONS,
  THREADS_SORTS,
  type ThreadsFilterField,
  type ThreadsSort,
  type ThreadsView,
  threadsFilterValues,
  threadsValueLabel,
} from "./threads-view";

const SORT_LABELS: Record<ThreadsSort, string> = {
  newest: "Newest first",
  type: DIMENSION_LABELS.type,
  urgency: DIMENSION_LABELS.urgency,
};

function pick<T extends string>(values: readonly T[], next: string): T | undefined {
  return values.find((value) => value === next);
}

function fieldCounts(
  rows: readonly ThreadsRow[],
  field: ThreadsFilterField,
  view: ThreadsView,
  viewer: string,
  closedOf: ClosedOf
): ReadonlyMap<string, number> {
  const kept = (row: ThreadsRow) => inThreadsFilters(row, view.filters, viewer, closedOf, field);
  if (field !== "state") {
    const posts = rows.filter((row): row is InboxListRow => row.kind !== "handoff");
    return filterCounts(posts, field, kept, viewer);
  }
  const counts = new Map<string, number>();
  for (const row of rows) {
    if (!kept(row)) continue;
    const state = closedOf(row) ? "closed" : "open";
    counts.set(state, (counts.get(state) ?? 0) + 1);
  }
  return counts;
}

const NEW_THREAD_GLYPH = textGlyph("✎");

export function ThreadsControls({
  closedOf,
  onNewThread,
  onView,
  rows,
  tight,
  view,
  viewer,
  waiting,
}: {
  closedOf: ClosedOf;
  onNewThread: (opener?: HTMLElement) => void;
  onView: (next: ThreadsView) => void;
  rows: readonly ThreadsRow[];
  tight: boolean;
  view: ThreadsView;
  viewer: string;
  waiting: number | undefined;
}): ReactNode {
  const [filterOpen, setFilterOpen] = useState(false);
  const [viewOpen, setViewOpen] = useState(false);
  const filterPanel = useNestedPanels<ThreadsFilterField>(filterOpen);
  const [threadOrder, setThreadOrder] = useThreadOrder();
  const chooseField = (field: ThreadsFilterField, chosen: readonly string[]) => {
    const filters = { ...view.filters };
    if (chosen.length === 0) delete filters[field];
    else filters[field] = chosen;
    onView({ ...view, filters });
  };
  const chips: FilterChip[] = THREADS_FILTER_FIELDS.flatMap((field) =>
    (view.filters[field] ?? []).map((value) => ({
      key: `${field}:${value}`,
      label: `${THREADS_FILTER_LABELS[field]}: ${threadsValueLabel(field, value)}`,
      remove: () =>
        chooseField(
          field,
          (view.filters[field] ?? []).filter((current) => current !== value)
        ),
    }))
  );
  const display: DisplayMenuProps = {
    label: "View",
    onOpenChange: setViewOpen,
    open: viewOpen,
    sections: [
      {
        id: "sort",
        label: "Sort by",
        onChange: (next) => {
          const sort = pick(THREADS_SORTS, next);
          if (sort !== undefined) onView({ ...view, sort });
        },
        options: THREADS_SORTS.map((value) => ({ label: SORT_LABELS[value], value })),
        value: view.sort,
      },
      {
        id: "order",
        label: "Thread order",
        onChange: (next) => {
          const order = pick(THREAD_ORDERS, next);
          if (order !== undefined) setThreadOrder(order);
        },
        options: THREAD_ORDERS.map((value) => ({ label: THREAD_ORDER_LABELS[value], value })),
        value: threadOrder,
      },
    ],
  };
  const [all, mine, waitingOn, agents] = THREADS_SECTIONS;
  const sections: SegmentedControlProps = {
    label: "Threads section",
    onChange: (next) => {
      const section = pick(THREADS_SECTIONS, next);
      if (section !== undefined) onView({ ...view, section });
    },
    parts: [
      { label: THREADS_SECTION_LABELS[all], value: all },
      { label: THREADS_SECTION_LABELS[mine], value: mine },
      {
        count: waiting === undefined || waiting === 0 ? undefined : waiting,
        label: THREADS_SECTION_LABELS[waitingOn],
        value: waitingOn,
      },
      { label: THREADS_SECTION_LABELS[agents], value: agents },
    ],
    value: view.section,
  };
  const fields = THREADS_FILTER_FIELDS.map((field) => {
    const chosen = view.filters[field] ?? [];
    const counts = fieldCounts(rows, field, view, viewer, closedOf);
    const listed = threadsFilterValues(field);
    const label = THREADS_FILTER_LABELS[field];
    return (
      <MultiSelect
        {...filterPanel(field)}
        emptyMessage={`No matching ${label.toLowerCase()}.`}
        key={field}
        label={label}
        onChange={(next) =>
          chooseField(
            field,
            listed.filter((value) => next.includes(value))
          )
        }
        optionDetail={(value) => `${counts.get(value) ?? 0}`}
        optionDetailLabel={(value) => `${counts.get(value) ?? 0} rows`}
        optionLabel={(value) => threadsValueLabel(field, value)}
        options={listed}
        searchLabel={`Search ${label.toLowerCase()}`}
        selected={chosen}
        triggerAriaLabel={`Filter by ${label.toLowerCase()}`}
      />
    );
  });
  return (
    <ControlRow
      chips={chips}
      clear={chips.length === 0 ? undefined : () => onView({ ...view, filters: {} })}
      display={display}
      main={{ icon: NEW_THREAD_GLYPH, label: "New thread", onPress: onNewThread }}
      narrowClearInMore
      narrowDisplayInMore
      search={{
        label: "Search threads",
        onChange: (typed) => onView({ ...view, q: capSearchQuery(typed) }),
        placeholder: "Search",
        value: view.q,
      }}
      switch={tight ? undefined : sections}
      trigger={{
        actionName: "Threads filter",
        children: () => (
          <>
            {tight ? <SegmentedControl {...sections} /> : null}
            {fields}
          </>
        ),
        count: chips.length + (tight && view.section !== "all" ? 1 : 0),
        onOpenChange: setFilterOpen,
        open: filterOpen,
        stacked: true,
      }}
    />
  );
}
