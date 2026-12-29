import { type ReactNode, useState } from "react";

import type { DisplayMenuProps } from "../../components/DisplayMenu";
import type { FilterChip } from "../../components/filter-chips";
import { ControlRow } from "../../components/list/ControlRow";
import { MultiSelect } from "../../components/MultiSelect";
import { useNestedPanels } from "../../components/useNestedPanels";
import { capSearchQuery } from "../../lib/page-address";
import { DIMENSION_LABELS, dimensionValueLabel, filterCounts } from "../inbox/grouping";
import type { InboxListRow } from "../inbox/list-row";
import { INBOX_FILTER_VOCABULARY } from "../refs/routes";
import { THREAD_ORDER_LABELS, THREAD_ORDERS, useThreadOrder } from "../threads/thread-order";
import {
  inThreadsFilters,
  THREADS_FILTER_FIELDS,
  THREADS_SECTION_LABELS,
  THREADS_SECTIONS,
  THREADS_SORTS,
  type ThreadsFilterField,
  type ThreadsSort,
  type ThreadsView,
} from "./threads-view";

const SORT_LABELS: Record<ThreadsSort, string> = {
  newest: "Newest first",
  type: DIMENSION_LABELS.type,
  urgency: DIMENSION_LABELS.urgency,
};

function pick<T extends string>(values: readonly T[], next: string): T | undefined {
  return values.find((value) => value === next);
}

export function ThreadsControls({
  onView,
  rows,
  view,
  viewer,
  waiting,
}: {
  onView: (next: ThreadsView) => void;
  rows: readonly InboxListRow[];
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
      label: `${DIMENSION_LABELS[field]}: ${dimensionValueLabel(field, value)}`,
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
  return (
    <ControlRow
      chips={chips}
      clear={chips.length === 0 ? undefined : () => onView({ ...view, filters: {} })}
      display={display}
      narrowClearInMore
      narrowDisplayInMore
      search={{
        label: "Search threads",
        onChange: (typed) => onView({ ...view, q: capSearchQuery(typed) }),
        placeholder: "Search",
        value: view.q,
      }}
      switch={{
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
      }}
      trigger={{
        actionName: "Threads filter",
        children: () =>
          THREADS_FILTER_FIELDS.map((field) => {
            const chosen = view.filters[field] ?? [];
            const counts = filterCounts(
              rows,
              field,
              (row) => inThreadsFilters(row, view.filters, viewer, field),
              viewer
            );
            const listed = INBOX_FILTER_VOCABULARY[field] ?? [];
            return (
              <MultiSelect
                {...filterPanel(field)}
                emptyMessage={`No matching ${DIMENSION_LABELS[field].toLowerCase()}.`}
                key={field}
                label={DIMENSION_LABELS[field]}
                onChange={(next) =>
                  chooseField(
                    field,
                    listed.filter((value) => next.includes(value))
                  )
                }
                optionDetail={(value) => `${counts.get(value) ?? 0}`}
                optionDetailLabel={(value) => `${counts.get(value) ?? 0} rows`}
                optionLabel={(value) => dimensionValueLabel(field, value)}
                options={listed}
                searchLabel={`Search ${DIMENSION_LABELS[field].toLowerCase()}`}
                selected={chosen}
                triggerAriaLabel={`Filter by ${DIMENSION_LABELS[field].toLowerCase()}`}
              />
            );
          }),
        count: chips.length,
        onOpenChange: setFilterOpen,
        open: filterOpen,
        stacked: true,
      }}
    />
  );
}
