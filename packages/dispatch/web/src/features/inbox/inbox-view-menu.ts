import type { DisplayMenuProps, DisplayMenuSection } from "../../components/DisplayMenu";
import { INBOX_GROUP_BYS, INBOX_SORTS, type InboxGroupBy, type InboxSort } from "../refs/routes";
import { THREAD_ORDER_LABELS, THREAD_ORDERS, type ThreadOrder } from "../threads/thread-order";
import { DIMENSION_LABELS } from "./grouping";
import type { InboxRoute } from "./inbox-route";
import type { InboxNarrowing } from "./remembered-view";

/** How the list may be ordered, as the display menu names each choice. */
const SORT_LABELS: Record<InboxSort, string> = { ...DIMENSION_LABELS, newest: "Newest first" };

/** How the list may be banded, as the display menu names each choice. */
const GROUP_LABELS: Record<InboxGroupBy, string> = {
  ...DIMENSION_LABELS,
  none: "None",
  "waiting-on": "Waiting on",
};

/** The choices of one display-menu section, in the order the menu lists them. */
function menuOptions<T extends string>(
  values: readonly T[],
  labels: Record<T, string>
): DisplayMenuSection["options"] {
  return values.map((value) => ({ label: labels[value], value }));
}

/** The value a display-menu section hands back, as one of the words that section lists, or
 *  undefined for anything else. A menu holds sections of unrelated unions at once, so its own
 *  value type is a plain `string`; this is where the page reads its own word back out of one. */
function pick<T extends string>(values: readonly T[], next: string): T | undefined {
  return values.find((value) => value === next);
}

// How the list is ordered, how it is banded, which of the reader's two lists is showing, and
// which way a thread's own replies read. The first three are the list's, so they ride in the
// address and a link carries them; the thread order is the reader's own and is kept for their
// browser (`threads/thread-order.ts`). Choosing the Dismissed view takes `section=needs-you`
// off, since an ask is never dismissed and that list would hold nothing under it.
export function inboxViewMenu({
  changeView,
  filter,
  groupBy,
  setThreadOrder,
  setViewOpen,
  sort,
  threadOrder,
  viewOpen,
}: {
  readonly changeView: (next: InboxRoute, saved: InboxNarrowing) => void;
  readonly filter: InboxRoute;
  readonly groupBy: InboxGroupBy;
  readonly setThreadOrder: (next: ThreadOrder) => void;
  readonly setViewOpen: (open: boolean) => void;
  readonly sort: InboxSort;
  readonly threadOrder: ThreadOrder;
  readonly viewOpen: boolean;
}): DisplayMenuProps {
  return {
    label: "View",
    layout: "fields",
    onOpenChange: setViewOpen,
    open: viewOpen,
    sections: [
      {
        group: "List",
        id: "sort",
        label: "Sort by",
        onChange: (next) => {
          const picked = pick(INBOX_SORTS, next);
          if (picked !== undefined) {
            changeView(
              { ...filter, sort: picked === "newest" ? undefined : picked },
              { sort: picked }
            );
          }
        },
        options: menuOptions(INBOX_SORTS, SORT_LABELS),
        short: "Sort",
        value: sort,
      },
      {
        group: "List",
        id: "group",
        label: "Group by",
        onChange: (next) => {
          const picked = pick(INBOX_GROUP_BYS, next);
          if (picked !== undefined) {
            changeView(
              { ...filter, group: picked === "priority" ? undefined : picked },
              { group: picked }
            );
          }
        },
        options: menuOptions(INBOX_GROUP_BYS, GROUP_LABELS),
        short: "Group",
        value: groupBy,
      },
      {
        group: "Threads",
        id: "order",
        label: "Thread order",
        onChange: (next) => {
          const picked = pick(THREAD_ORDERS, next);
          if (picked !== undefined) setThreadOrder(picked);
        },
        options: menuOptions(THREAD_ORDERS, THREAD_ORDER_LABELS),
        value: threadOrder,
      },
    ],
  };
}
