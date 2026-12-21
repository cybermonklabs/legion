import type { DisplayMenuProps, DisplayMenuSection } from "../../components/DisplayMenu";
import { INBOX_GROUP_BYS, INBOX_SORTS, type InboxGroupBy, type InboxSort } from "../refs/routes";
import { THREAD_ORDER_LABELS, THREAD_ORDERS, type ThreadOrder } from "../threads/thread-order";
import { DIMENSION_LABELS } from "./grouping";
import type { InboxRoute } from "./inbox-route";

const SORT_LABELS: Record<InboxSort, string> = { ...DIMENSION_LABELS, newest: "Newest first" };
const GROUP_LABELS: Record<InboxGroupBy, string> = {
  ...DIMENSION_LABELS,
  none: "None",
  "waiting-on": "Waiting on",
};

function section<T extends string>(
  id: string,
  label: string,
  group: string,
  values: readonly T[],
  labels: Record<T, string>,
  value: T,
  change: (value: T) => void
): DisplayMenuSection {
  return {
    group,
    id,
    label,
    onChange: (next) => {
      const picked = values.find((value) => value === next);
      if (picked !== undefined) change(picked);
    },
    options: values.map((value) => ({ label: labels[value], value })),
    value,
  };
}

export function inboxViewMenu({
  changeFilter,
  filter,
  groupBy,
  onOpenChange,
  open,
  setThreadOrder,
  sort,
  threadOrder,
}: {
  changeFilter: (route: InboxRoute) => void;
  filter: InboxRoute;
  groupBy: InboxGroupBy;
  onOpenChange: (open: boolean) => void;
  open: boolean;
  setThreadOrder: (order: ThreadOrder) => void;
  sort: InboxSort;
  threadOrder: ThreadOrder;
}): DisplayMenuProps {
  return {
    label: "View",
    layout: "fields",
    onOpenChange,
    open,
    sections: [
      section("sort", "Sort by", "List", INBOX_SORTS, SORT_LABELS, sort, (sort) =>
        changeFilter({ ...filter, sort })
      ),
      section("group", "Group by", "List", INBOX_GROUP_BYS, GROUP_LABELS, groupBy, (group) =>
        changeFilter({ ...filter, group })
      ),
      section(
        "order",
        "Thread order",
        "Threads",
        THREAD_ORDERS,
        THREAD_ORDER_LABELS,
        threadOrder,
        setThreadOrder
      ),
    ],
  };
}
