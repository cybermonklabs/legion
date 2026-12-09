import { useQuery } from "@tanstack/react-query";
import type { FilterFn, RowSelectionState } from "@tanstack/react-table";
import {
  type ComponentProps,
  type ReactNode,
  useCallback,
  useEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { userStateQuery } from "../../api/queries";
import { useOpenedGroups } from "../../components/CappedGroup";
import {
  DataTable,
  type DataTableNames,
  type DataTableState,
  HAND_OFF_CONTAINER,
  HAND_OFF_CONTAINER_ATTRIBUTE,
  type RowNoun,
  type ServerGroup,
  useDataTable,
} from "../../components/DataTable";
import type { FilterChip } from "../../components/filter-chips";
import { ARM_ON_PRESS, armHandOff, useFocusPlace } from "../../components/focus-place";
import { LoadingSkeleton } from "../../components/LoadingSkeleton";
import type { PagerOptions } from "../../components/Pager";
import { useLastMarkedPlace } from "../../components/SelectionBar";
import { TABLE_FRAME_MARK } from "../../components/table-keys";
import { useTableLayout } from "../../components/table-layout";
import {
  addressPath,
  copyAddress,
  useAddressNavigate,
  usePageAddress,
} from "../../lib/page-address";
import { textMutedOnCanvas } from "../../theme/classes";
import {
  borderDefault,
  dangerText,
  focusVisibleRing,
  textSecondaryOnCanvas,
} from "../../theme/shell-classes";
import { useForceStartGranted } from "../issue/ForceStartControl";
import { controlSet, type ListGrouping } from "../issues-list/list-declaration";
import { ISSUES_KEYS } from "../issues-list/list-keys";
import {
  ListMoveRows,
  SortableListRow,
  sortableRowPlace,
  useListMoves,
} from "../issues-list/list-moves";
import { type ListIssue, listGroupValue } from "../issues-list/list-order";
import { useIssueListPages } from "../issues-list/list-pages";
import { useIssueListRanks } from "../issues-list/list-rank";
import { RankMarksContext } from "../issues-list/RankMark";
import { useAgentText } from "../refs/AgentName";
import { useAgentRegistry } from "../refs/agent-registry";
import { setSelectedIssues } from "../search/bar-scope";
import { LandedWithoutAnswer } from "../writes/LandedWithoutAnswer";
import { statusText } from "./board-model";
import { ConfirmDialog } from "./ConfirmDialog";
import { EpicNameDialog } from "./EpicNameDialog";
import { useIssueFilters } from "./issue-filters";
import { tableStorageKey } from "./issues-table-action-storage";
import { ISSUES_NOT_LOADED, useIssueTableActions } from "./issues-table-actions";
import {
  type IssueTableColumnId,
  type IssueTableWidths,
  issueTableLayout,
  listingColumns,
  ROW_ACTIONS_WIDTH,
  useIssueTableColumns,
} from "./issues-table-columns";
import {
  type AcrossListing,
  answeredWhole,
  type IssueListing,
  listingName,
  listsQueued,
  useIssueTableItems,
  type WholeListing,
} from "./issues-table-data";
import {
  ALL_ROWS,
  buildItems,
  clearPicked,
  compareGroups,
  facetCounts,
  groupValue,
  ISSUE_GROUP_ATTRIBUTE,
  ISSUE_LINK_ATTRIBUTE,
  ISSUE_ROW_ATTRIBUTE,
  type Item,
  isEpic,
  matchesFilters,
  matchesSearch,
  NOBODY_FACET,
  narrowsNothing,
  PAGE_SIZES,
  UNCLAIMED_FACET,
} from "./issues-table-model";
import { IssueTableSelection, IssueTableStatus, IssueTableToolbar } from "./issues-table-page";
import { GroupRow, IssueRow } from "./issues-table-rows";
import { useTableView } from "./issues-table-view";
import { OpenedLabelsContext } from "./LabelsGroup";
import { issueIsUnread } from "./UnreadDot";

const EMPTY_FACETS: ReadonlyMap<string, number> = new Map();
/** Status offers Done before the closed issues it would count are read. */
const DONE_UNLOADED: ReadonlyMap<string, readonly string[]> = new Map([["status", ["done"]]]);
/** The one layout key of every table scoped to a priority that names no layout of its own: the
 *  work advancing a priority is one table wherever it is drawn, so the columns a reader drags
 *  there are dragged once rather than once per priority. A priority's own page names its own
 *  layout (`priorities/PriorityPage.tsx`). */
const SCOPED_LAYOUT_KEY = "priority-work";

const fuzzy: FilterFn<Item> = (row, _id, query: string) => matchesSearch(row.original, query);

/** The checkbox a row draws for its selection (`issues-table-columns.tsx`'s select column), the
 *  one checkbox every row has. */
const ROW_CHECKBOX = 'input[type="checkbox"]';

/** The List's own words, which the table core reads and never invents: the attributes its rows
 *  and groups carry, the link opening a row follows, and the keys that walk it, under the ids
 *  and labels the palette and the shortcut help have always shown. */
const ISSUE_TABLE_NAMES: DataTableNames = {
  groupAttribute: ISSUE_GROUP_ATTRIBUTE,
  keymap: {
    next: { id: "list-next", keys: "j", label: "Next issue" },
    open: { id: "list-open", keys: "o", label: "Open issue" },
    openOnEnter: { id: "list-open-enter", keys: "Enter", label: "Open the focused issue" },
    previous: { id: "list-previous", keys: "k", label: "Previous issue" },
    scope: "project",
    select: { id: "list-select", keys: "x", label: "Select or deselect the focused issue" },
  },
  linkAttribute: ISSUE_LINK_ATTRIBUTE,
  rowAttribute: ISSUE_ROW_ATTRIBUTE,
};

/** What the List's rows are, which its header filters count in and its pager counts: issues, in
 *  groups, over rows. */
const ISSUE_TABLE_NOUN: RowNoun = {
  group: { one: "group", many: "groups" },
  line: { one: "row", many: "rows" },
  many: "issues",
  one: "issue",
};

/** The line under the List: its page sizes, the one that means every row, and its test id. */
const ISSUE_TABLE_PAGER: PagerOptions = {
  allRows: ALL_ROWS,
  pageSizes: PAGE_SIZES,
  testId: "issues-table-pager",
};

/** What the Issues list's controls draw their options from (`IssuesTable`'s `controls`): the rows
 *  the list holds, which offer their labels and assignees, and the projects the reader may see,
 *  which are the project filter's options (`features/issues-list/IssuesListControls.tsx`). */
export interface AcrossHeld {
  readonly rows: readonly ListIssue[];
  readonly visibleProjects: readonly string[] | null;
}

/** The columns the Issues list across projects shows, and no other column of the registry: each
 *  row's priority, key, title, project, status, labels, holder (Claimed by) and age (Created),
 *  each a field the list's refresh rule reads the row's page again for
 *  (`features/issues-list/list-refresh.ts`). The list draws no control that shows another column,
 *  and no checkbox, since no reader selects its rows. */
const ACROSS_OPENS = [
  "priority",
  "key",
  "title",
  "project",
  "status",
  "labels",
  "claim",
  "created",
] as const satisfies readonly IssueTableColumnId[];

/** The columns pinned at the left of a desktop's box: the registry's, but the checkbox the list
 *  has none of. */
const ACROSS_PINS = ["priority", "key", "title"] as const satisfies readonly IssueTableColumnId[];

/** The width the Issues list draws after its columns for the shared Force start control, where
 *  the signed-in answer grants it (`useForceStartGranted`), and only there: room for its button
 *  on one line while it reads "Requesting start…", with the result it shows wrapping under it. */
const ACROSS_FORCE_START_WIDTH = 160;

/** The Issues list's one stored layout, whatever its view: a column a reader widens is wider in
 *  every view. */
const ACROSS_LAYOUT_KEY = "issues-list";

/** The Issues list's own words: the List's row attributes, and its keys in the Issues scope
 *  (`features/issues-list/list-keys.ts`), with the two that open the row in hand. No reader
 *  selects its rows, so it registers no key that marks one. */
const ACROSS_TABLE_NAMES: DataTableNames = {
  groupAttribute: ISSUE_GROUP_ATTRIBUTE,
  keymap: {
    next: ISSUES_KEYS.next,
    open: { id: "open", keys: "o", label: "Open issue" },
    openOnEnter: { id: "open-enter", keys: "Enter", label: "Open the focused issue" },
    previous: ISSUES_KEYS.previous,
    scope: "issues",
  },
  linkAttribute: ISSUE_LINK_ATTRIBUTE,
  rowAttribute: ISSUE_ROW_ATTRIBUTE,
};

/** The client's part of the view of a table the server orders: none, since no client row model
 *  sorts, filters, groups or pages a row the server answered (`DataTable`'s `serverOrder`). */
const SERVER_VIEW: DataTableState = {
  columnFilters: [],
  globalFilter: "",
  grouping: [],
  pagination: { pageIndex: 0, pageSize: ALL_ROWS },
  sorting: [],
};

/** What a server-ordered table does with a change of the client's view, and with a row's own
 *  mark: nothing, since it keeps no client view and draws no checkbox. */
const KEEP_NOTHING = () => {};

/** The rows a table action has just changed, of a table that has no table action. */
const NOTHING_MOVED: ReadonlySet<string> = new Set();

/** Each priority's name as the list's controls name it (`list-declaration.ts`), by the value the
 *  server groups by: a digit, or `none`. */
const PRIORITY_NAMES: ReadonlyMap<string, string> = new Map(
  controlSet.filters.flatMap((filter) =>
    filter.key === "priority"
      ? filter.options.map(({ label, value }) => [value, label] as const)
      : []
  )
);

/** The heading the Issues list draws where the server's grouping begins a group: the group's
 *  name, as the list's controls name its value, and the value `data-list-group` carries, which is
 *  the value the server groups by (`listGroupValue`): a project's key, a status, or a priority's
 *  digit or `none`. */
function acrossGroup(issue: Item["issue"], group: Exclude<ListGrouping, "none">): ServerGroup {
  const value = listGroupValue(issue, group);
  if (group === "priority") {
    const digit = value === null ? "none" : String(value);
    return { label: PRIORITY_NAMES.get(digit) ?? digit, value: digit };
  }
  const word = String(value);
  return { label: group === "status" ? statusText(word) : word, value: word };
}

/**
 * A table of issues: a project's, or the work advancing one priority, which it reads whole and
 * narrows, sorts, groups and pages itself (`WholeIssuesTable`); or the Issues list across
 * projects, which reads a page at a time what the server filters, groups and orders
 * (`AcrossIssuesTable`). A listing of either kind draws the one table component and its rows.
 * `layout`, `priorityTitles` and `stateKey` are a whole listing's alone, and `controls` the
 * Issues list's alone.
 */
export function IssuesTable({
  controls,
  listing,
  ...props
}: Omit<ComponentProps<typeof WholeIssuesTable>, "listing"> & {
  /** What this table lists: one project's issues, the issues advancing one priority, which
   *  belong to no project, or the issues of every project the reader may see
   *  (`issues-table-data.ts`). */
  listing: IssueListing;
  /** The Issues list's controls, drawn above its rows in every state, told what their options
   *  come from: the rows the list holds and the projects the reader may see. */
  controls?: (held: AcrossHeld) => ReactNode;
}): ReactNode {
  return "across" in listing ? (
    <AcrossIssuesTable
      controls={controls}
      empty={props.empty}
      label={props.label}
      listing={listing}
    />
  ) : (
    <WholeIssuesTable {...props} listing={listing} />
  );
}

/**
 * A table of issues: a project's, or the work advancing one priority. Its groups, in this order,
 * each on a line of its own: Notices (a read that failed, the closed issues loading), Statuses
 * (`IssueTableStatus`: the counts and the status bar), Toolbar (`IssueTableToolbar`: search,
 * filters, the chips of every narrowing that is on - the chip of a table showing only some rows
 * among them - columns and view), Feedback (the line that says how a table action went; an
 * interrupted action's Finish and Dismiss; the warning that an epic's creation got no answer,
 * with Dismiss; and the warning that an epic of that title exists, with Create anyway and Cancel
 * new epic), Table (the rows, in their own box that scrolls sideways with its key columns pinned
 * at the left, the data-table exception of the Layout rule in `web/src/AGENTS.md`, then the
 * pager) and, while rows are ticked, Selection (`IssueTableSelection`, over the page rather than
 * in it). The action dialogs open over it. Each group lays out its own entries; which rows'
 * labels the reader opened is the table's (`OpenedLabelsContext`), since a row the window stops
 * drawing loses its own state.
 */
function WholeIssuesTable({
  empty,
  label,
  layout: ownLayout,
  listing,
  priorityTitles,
  stateKey,
}: {
  /** What the table says when it lists no row and the reader narrowed it by nothing - no filter
   *  but the statuses it opens with, no search, no issues picked (`narrowsNothing`), and neither
   *  Needs you nor Unread: that its listing holds no issue, in its caller's words. Unset, or once
   *  the reader narrowed it, it says no issues match these filters. */
  empty?: string;
  /** What this list is called, for a reader who cannot see where it sits; by its listing when
   *  unset: a project's issues, or the issues advancing one priority. */
  label?: string;
  /** The layout this table keeps, under its own key, where it is not its listing's: the whole
   *  set of columns it opens with shown (`opens`), registry and listing columns alike, every
   *  other one opening hidden for the reader to show, the widths it gives any column in place
   *  of its own, or the columns it makes as wide as what they hold (`widths`), and the columns it
   *  pins at the left of a desktop's box in place of the registry's (`pins`,
   *  `issueTableLayout`). Given one, Title fills a desktop box: it takes what the other shown
   *  columns and the row's actions leave (`fills`). `rowActions: false` draws no row's actions
   *  after the columns, no cell for a row's Start next, and keeps no width for them, as on a
   *  listing that holds no issue in Legion's queue (`listsQueued`): Title takes that width too,
   *  and the selection's bar keeps Start next. `wrapTitles: true` wraps each row's title onto as
   *  many as eight lines, ending in '…' with the whole title in its tooltip where it runs
   *  longer, where a project's table clamps it to two lines that end in '…': a table read by its
   *  titles, as each fault list of the priorities page and a priority's work table are.
   *  `statusLegend: true` draws each segment of the status bar as its count alone where the
   *  segments with their names are wider than the bar, and the names in a legend under it
   *  (`IssueTableStatus`), so no name is cut at the bar's edge: each of those tables stands in a
   *  box narrower than a project's, whose bar keeps its names and wraps them onto further lines
   *  on a phone. Each of those gives its own; unset, the table opens as a project's table does. */
  layout?: {
    readonly key: string;
    readonly opens: readonly IssueTableColumnId[];
    readonly widths?: IssueTableWidths;
    readonly rowActions?: boolean;
    readonly pins?: readonly IssueTableColumnId[];
    readonly wrapTitles?: boolean;
    readonly statusLegend?: boolean;
  };
  /** What this table lists: one project's issues, or the issues advancing one priority, which
   *  belong to no project (`issues-table-data.ts`). */
  listing: WholeListing;
  /** Each priority's title by its id, in the one order the priorities read answers them in.
   *  Given, the table has the Advances column, which names each priority a row advances by its
   *  place in that order and its title (`#3`, `PriorityChip`); unset, it has none
   *  (`listingColumns`). */
  priorityTitles?: ReadonlyMap<string, string>;
  /** The prefix this table's own view takes in the address: `<stateKey>.sort` and the rest.
   *  Unset keeps the bare `sort`, `q`, `group`, `page` and `size` the project page publishes. */
  stateKey?: string;
}): ReactNode {
  // What this list is, for a reader who cannot see where it sits: a project's issues, or the
  // issues advancing one priority, which are of every project.
  const name = label ?? ("project" in listing ? "Project issues" : "Priority issues");
  // Whether the listing's one open read is every row it holds, so the table reads no closed
  // issue beside it (`answeredWhole`).
  const whole = answeredWhole(listing);
  const { params, view, setFilters, setGrouping, setPagination, setSearch, setSorting } =
    useTableView(stateKey);
  const address = usePageAddress();
  const navigate = useAddressNavigate();
  const { sorting, grouping, filters, search } = view;
  const pagination = { pageIndex: view.page, pageSize: view.pageSize };
  // Whether the table draws a row's actions after its columns - the cell for its Start next -
  // and the width it draws them at: where the listing can hold a row a reader starts next
  // (`listsQueued`) and its layout does not leave them out (`rowActions`). A fault list of the
  // priorities page holds no such row and a priority's work table leaves them out, so neither
  // draws them.
  const rowActions = listsQueued(listing) && ownLayout?.rowActions !== false;
  const actions = rowActions ? ROW_ACTIONS_WIDTH : 0;
  // The columns this table has - the listing columns its listing gives a use (`listingColumns`)
  // beside the registry's - which it opens with and at which widths.
  const columnsLayout = issueTableLayout(
    listingColumns(listing, priorityTitles !== undefined),
    ownLayout?.opens,
    ownLayout?.widths,
    actions,
    ownLayout?.pins
  );
  // One stored layout per project, one per layout a caller names, and one for every other scoped
  // table: the work advancing any priority is one table, so a reader who drags a column on it
  // drags it for every priority, and not once per priority.
  const layout = useTableLayout(
    tableStorageKey(ownLayout?.key ?? ("project" in listing ? listing.project : SCOPED_LAYOUT_KEY)),
    columnsLayout
  );
  const { attachAbove, boxWidth, responsive } = layout;
  const flags = useIssueFilters();
  const userState = useQuery(userStateQuery());
  const [selection, setSelection] = useState<RowSelectionState>({});
  // The issue the reader marked last - by its own checkbox, or `x` on its row: where the focus
  // goes when the bar goes with it (`returnFocus`, below). A select-all marks no row of the
  // reader's own, so it records none.
  const lastMarked = useRef<string | null>(null);
  const recordMark = useCallback((key: string) => {
    lastMarked.current = key;
  }, []);
  // A mark belongs to the selection it was made in: once that selection has ended, the List
  // forgets it, so a selection begun with no row of the reader's own - a select-all from the
  // table's head - has no row marked. The hand-off of the selection that ended has read the mark
  // by then, in the commit that empties the selection, and keeps what it read for the landing it
  // owes: the going's own read is a layout effect (`useLastMarkedPlace`), and the bar's
  // `returnFocus` runs in the bar's passive effect, a child's, which runs before this one.
  const selected = Object.keys(selection).length !== 0;
  useEffect(() => {
    if (!selected) lastMarked.current = null;
  }, [selected]);
  const [openFilter, setOpenFilter] = useState<string>();
  const openedLabels = useOpenedGroups();

  const statusPicked = (filters.find((filter) => filter.id === "status")?.value ?? []) as string[];
  const wantsDone = !whole && (statusPicked.length === 0 || statusPicked.includes("done"));
  const claimPicked = (filters.find((filter) => filter.id === "claim")?.value ?? []) as string[];
  // Which claims have lapsed is the agent registry's answer, read only while the Claimed by
  // filter asks for it: because it is picked, or because its panel is open and counting.
  const wantsFree = claimPicked.includes(UNCLAIMED_FACET);
  const readsRegistry = wantsFree || openFilter === "claim";
  const registry = useAgentRegistry(readsRegistry);
  const {
    all,
    allItems,
    ancestry,
    doneLoaded,
    epics,
    everyIssue,
    issues,
    listingError,
    missingParents,
  } = useIssueTableItems(listing, { wantsDone, registry });
  const loading = issues.isPending || userState.isPending;
  const failed = !loading && ((issues.isError && issues.data === undefined) || userState.isError);
  const loaded = !loading && !failed;
  // The issues an address names with `only=`, which the table shows alone until its chip is
  // removed. The narrowing is the reader's, so it outranks nothing: every other filter still
  // applies to what is left.
  const picked = view.selection;
  const items = useMemo(() => {
    const shown = allItems.filter(
      ({ issue }) =>
        (picked === null || picked.keys.has(issue.key)) &&
        (!flags.needsYou || issue.open_asks > 0) &&
        (!flags.unread || issueIsUnread(issue, userState.data?.[issue.key]?.last_read_seq ?? 0))
    );
    if (grouping[0] !== "epic") return shown;
    // An epic is an ordinary row, except where it is already a group's heading. A heading is
    // made by the children the table lists — the same filters and search it applies to every
    // row — so an epic none of the listed rows belongs to keeps its own row rather than leaving
    // the view with nothing to show it, select it or act on it.
    const headings = new Set(
      shown
        .filter(
          (item) =>
            !isEpic(item.issue) && matchesFilters(item, filters) && matchesSearch(item, search)
        )
        .map(({ epicKey }) => epicKey)
    );
    return shown.filter(({ issue }) => !isEpic(issue) || !headings.has(issue.key));
  }, [allItems, filters, flags.needsYou, flags.unread, grouping, picked, search, userState.data]);
  // What the table is narrowed to, and the way back to every row: removing the chip clears
  // `only=` and leaves every other control where the reader set it. It is a chip of the control
  // row, beside the flags' and the columns', drawn by the same `filterChips` and named as they
  // are, `Remove Showing: <title> filter`, and its removal leaves a history entry, so Back gives
  // the narrowing back (`useAddressNavigate`'s `replace: false`). The toolbar is drawn in every
  // state, so the chip counts what it shows only once the rows the table waits on are in: not
  // beside the loading skeleton, not after a failed read, and not while the closed issues it
  // asked for are still out, where it would count rows the table has not read. Until then it
  // names its narrowing alone.
  const counted = loaded && listingError === undefined && (!wantsDone || doneLoaded);
  const pickedChip: FilterChip | undefined =
    picked === null
      ? undefined
      : {
          key: "only",
          label: `Showing: ${picked.label}`,
          text: counted
            ? `Showing: ${picked.label} · ${items.length} of ${picked.keys.size} ${picked.keys.size === 1 ? "issue" : "issues"}`
            : undefined,
          remove: () =>
            navigate(
              addressPath(address.pathname, clearPicked(copyAddress(address.search)), address.hash),
              { replace: false }
            ),
        };

  const columns = useIssueTableColumns(
    userState.data,
    responsive.compact,
    recordMark,
    columnsLayout,
    { priorityTitles, wrapTitles: ownLayout?.wrapTitles }
  );

  const model = useDataTable<Item>({
    rows: items,
    columns,
    getRowId: (item) => item.issue.key,
    layout,
    names: ISSUE_TABLE_NAMES,
    state: { sorting, grouping, columnFilters: filters, globalFilter: search, pagination },
    onSortingChange: setSorting,
    onGroupingChange: setGrouping,
    onColumnFiltersChange: setFilters,
    onGlobalFilterChange: setSearch,
    onPaginationChange: setPagination,
    viewKey: params.toString(),
    selection: { state: selection, onChange: setSelection, onMark: recordMark },
    search: { column: "title", filterFn: fuzzy },
    groupOrder: { compare: compareGroups, heading: groupValue },
  });
  const { table } = model;
  // The issues this page of the table lists, in its order: its rows, not its group headings.
  const leaves = () => model.displayRows.flatMap(({ row }) => (row.getIsGrouped() ? [] : [row.id]));
  // The List's own stop: its named table, which is drawn with no row as well.
  const tableStop = () => model.layout.scrollRef.current?.querySelector("table") ?? null;
  // The bar's own element while it is drawn (`SelectionBar`'s `barRef`): the one bar that covers
  // the table for a landing of the bar's hand-off (`MarkedList`'s `bar`, below), and where the
  // press that answers a dialog the bar opened arms that hand-off (`armAtBar`, below).
  const barRef = useRef<HTMLElement>(null);
  // The bar's hand-off (`useLastMarkedPlace`): the checkbox of the issue marked last while the
  // table lists it, drawing its row first where the window has not (`drawRow`, below), out of
  // sight or not. After a press that took that issue out of the view - off the list, or out of
  // what the filters show, as Take out of epic does under the Epic
  // filter: a row with any part of its mark in sight at its place, else the nearest before it,
  // else the nearest after it. With no issue marked, as after a select-all from the table's head:
  // the first row the reader can see below the sticky head. Each mark is shown whole at its
  // nearest edge. `head` is a header cell: the cells stick, and the `thead` does not
  // (`DataTable`). Else the table's own stop, with no scroll. A row the window has not drawn is
  // out of their sight, so it is never where the focus lands in the place of an issue that went.
  // What the table's own actions say is leaving, read through a ref because they are read after
  // this hook (`useIssueTableActions`, below) and assigned there: each issue an action's writes
  // are for, from the reader's press until the action and the read after it are over, or until
  // its write is refused or stopped. The hand-off waits for each such row to leave the list by
  // name, as the Inbox's does, so a landing never stands on a row the press is taking away however
  // long the write and its read take, and a focus the reader left in such a row is landed once the
  // row has gone.
  const leavingNow = useRef<((key: string) => boolean) | undefined>(undefined);
  const landAtPlace = useLastMarkedPlace({
    bar: () => barRef.current,
    control: (key) =>
      model.layout.scrollRef.current
        ?.querySelector(`[${ISSUE_ROW_ATTRIBUTE}="${CSS.escape(key)}"]`)
        ?.querySelector<HTMLElement>(ROW_CHECKBOX) ?? null,
    drawRow: (key, onLand) => model.focusRow(key, ROW_CHECKBOX, "nearest", onLand),
    // The box's height made current right before each landing, once the foot's pass has taken
    // away the end room main held while the bar stood at the foot: the table sizes the box to the
    // page at a `ResizeObserver`'s read, a frame after whatever changed the page, and the bar's
    // going is such a change. At 390x664 the box stood at 434 px when the bar went, from a read
    // long before, and at 414 a frame later, which left a landing shown whole in the old box below
    // the new one's edge (builds Jobs `infra-3135-infra-3135-r30q-frames` and `-r30r-frames`).
    // Fitted at the bar's going instead, at 1440x900 the box took 400 px while main still held
    // 100 px of end room for the bar, and 430 once the foot's pass had taken it away, a frame
    // after the landing.
    fit: model.layout.fitHeight,
    head: () => model.layout.scrollRef.current?.querySelector("thead th") ?? null,
    lastMarked: () => lastMarked.current,
    leaving: (key) => leavingNow.current?.(key) === true,
    list: tableStop,
    order: leaves,
    shown: selected,
  });
  // The bar gone with the focus (`SelectionBar`): the hand-off above (`landAtPlace`) puts the
  // focus itself, including where the table lists the issue marked last and its window has not
  // drawn that row (`drawRow` above, through `focusRow`), each landing against the box `fit`
  // gives its height first. A table action clears the selection only once the list read after it
  // has settled (`useIssueTableActions`), so the view read here is the one the action left.
  const returnFocus = () => {
    landAtPlace.land();
    return null;
  };
  // A control of the table's head - a column filter, or the list it opened in a portal of its
  // own - goes with the table when a press in it sends the List back to its skeleton. Each notice
  // under the toolbar is a container of its own for this hand-off (`HAND_OFF_CONTAINER`): the
  // interrupted action's, with Finish and Dismiss; the unanswered epic's, with Dismiss; and the
  // possible duplicate's, with Create anyway and Cancel new epic. A control a commit takes out of
  // a notice that stays hands the focus to the control now at its place in that notice, else the
  // one before it there: the other notices' controls are not counted. Each of these takes the
  // focus only while the reader can see it; where none is in sight, the main content's own stop
  // takes it with no scroll (`useFocusPlace`). Where the head or the notice holds no other
  // control - it went with its control, as a notice goes with the button that answers it - this
  // hand-off walks back over the main content from where that control stood (`walkBackInRegion`):
  // to the control now at its place where neither of the two stands in a row (`atPlaceOf`) - after
  // a notice that went, the first control of the notice after it - else to the nearest control
  // before it that the reader can see and that takes no typed text, so never into the search box.
  // Only the head and the notices are counted: the selection bar, the rows and the dialogs each
  // hand the focus on themselves. The handler sits on the List's section, which stays in every
  // branch, beside the capture handlers that arm it at a press inside the section (`armOnPress`):
  // React bubbles a column filter's portalled list's events to it too.
  const sectionRef = useRef<HTMLElement>(null);
  const noticesRef = useRef<HTMLDivElement>(null);
  const noteFocus = useFocusPlace(
    (element) => {
      const section = sectionRef.current;
      if (section === null) return null;
      // A portal's element is counted only where a control of the head was before it.
      if (!section.contains(element)) return section.querySelector("thead");
      const notices = noticesRef.current;
      return notices?.contains(element)
        ? element.closest(`[${HAND_OFF_CONTAINER_ATTRIBUTE}]`)
        : element.closest("thead");
    },
    () => null
  );

  // The keys the table lists under the filters and the search it is showing, in row order. A key
  // it no longer lists drops out of the selection - another filter, another project - so a row
  // that is listed again comes back unselected; this is the rule `hooks/useMarkedKeys.ts` holds
  // the Inbox's marks to, written against the table's own `rowSelection` rather than a second
  // selection beside it. Joined into a string, so the pruning runs when the keys change rather
  // than on every render that rebuilds the rows, and `undefined` while the listing is still out,
  // which prunes nothing.
  const listedKeys =
    issues.data === undefined
      ? undefined
      : table
          .getFilteredRowModel()
          .rows.map((row) => row.id)
          .join(" ");
  useEffect(() => {
    if (listedKeys === undefined) return;
    const listed = new Set(listedKeys === "" ? [] : listedKeys.split(" "));
    setSelection((current) =>
      Object.keys(current).every((key) => listed.has(key))
        ? current
        : Object.fromEntries(Object.entries(current).filter(([key]) => listed.has(key)))
    );
  }, [listedKeys]);

  // What the bar says it will act on when it opens over this table: the issues the reader has
  // selected, in the order the table lists them. It belongs to the table while it is mounted,
  // so leaving the page - the Board, another project, anywhere - clears it again.
  const selectedSignature = table
    .getFilteredRowModel()
    .rows.filter((row) => row.getIsSelected())
    .map((row) => row.id)
    .join(" ");
  useEffect(() => {
    setSelectedIssues(selectedSignature === "" ? [] : selectedSignature.split(" "));
    return () => setSelectedIssues([]);
  }, [selectedSignature]);

  const {
    busy,
    notice,
    moved,
    leaving,
    duplicateEpic,
    setDuplicateEpic,
    unansweredEpic,
    dismissUnansweredEpic,
    moveTo,
    startNext,
    newEpic,
    renameEpic,
    mergeEpic,
    naming,
    cancelNaming,
    confirming,
    cancelConfirming,
    confirmed,
    interrupted,
    interruptedDescription,
    finish,
    dismiss,
  } = useIssueTableActions({
    listing,
    issues: all,
    items: allItems,
    clearSelection: () => setSelection({}),
  });
  // Written while rendering, as the hand-off's own `latest` is (`useLastMarkedPlace`): a ref of
  // the latest answer, which no render reads. The names' state changes only in the actions' own
  // handlers. A layout effect here would run after the hand-off's, which is declared above, so
  // the commit that lets an action's rows go would be read with the previous render's answer.
  leavingNow.current = leaving;
  // The bar's hand-off reads the press that armed it (`armHandOff`), and a press in a dialog is a
  // press outside the bar. So the press that answers a dialog a press on the bar's own actions
  // opened - the confirm of the List's question where the bar asked it (`origin` "bar"), and the
  // submit of the name dialog the bar's New epic from these opened - arms the hand-off at the bar's
  // root as well, as a pick in a list portalled out of the bar is armed there, before the action
  // runs and holds that press (`perform`): the bar's going once the action's read settles is the
  // reader's doing, and its hand-off puts the focus at the place of the row marked last rather
  // than leave it on the page's body. A Cancel, an Escape, the confirm of a question no bar action
  // opened and the rename dialog's submit arm nothing at the bar.
  const armAtBar = (control: Element) => {
    const bar = barRef.current;
    if (bar !== null) armHandOff(control, bar);
  };
  // The element an epic group's Epic actions are drawn in, from the press on that group's Merge…
  // (`askMerge`). A press in a dialog is a press outside the group's heading line too, so the
  // confirm of a question the merge asked (`origin` "merge") arms the hand-off at those actions
  // as well, as the bar's questions arm it at the bar: the line's going, once the merge has moved
  // the epic's last issue out, is the reader's doing, and the table's hand-off hands the focus to
  // the heading line now at that line's place (`issues-table-rows.tsx`'s `EpicActions`).
  const mergeActions = useRef<Element | null>(null);
  const askMerge = (from: string, into: string, actions: Element | null) => {
    mergeActions.current = actions;
    mergeEpic?.(from, into);
  };
  const confirmQuestion = (control: HTMLButtonElement) => {
    if (confirming?.origin === "bar") armAtBar(control);
    else if (confirming?.origin === "merge" && mergeActions.current !== null) {
      armHandOff(control, mergeActions.current);
    }
    confirmed();
  };
  const nameNewEpic = (keys: readonly string[], name: string, control: HTMLElement) => {
    armAtBar(control);
    void newEpic?.(keys, { origin: "bar", title: name });
  };

  // How many parents the walk could not read: every one of them when the walk itself failed,
  // else the ones it named. The rest of the rows keep the epic they were read with.
  const unreadableAncestors =
    missingParents.length === 0
      ? 0
      : ancestry.isError
        ? missingParents.length
        : (ancestry.data?.unreadable.length ?? 0);
  const pageCount = table.getPageCount();
  useEffect(() => {
    if (
      (!wantsDone || everyIssue.data !== undefined) &&
      issues.data &&
      pagination.pageIndex >= Math.max(pageCount, 1)
    )
      table.setPageIndex(Math.max(pageCount - 1, 0));
  }, [wantsDone, everyIssue.data, issues.data, pagination.pageIndex, pageCount, table]);
  const openFacets = useMemo(
    () => (openFilter ? facetCounts(items, openFilter, filters, search) : EMPTY_FACETS),
    [items, openFilter, filters, search]
  );
  // A header filter's count is drawn once every read it counts has answered, and a read it does
  // not count never hides it. Every count counts the rows the table waits on (`counted`), as the
  // chip does: never the open issues alone while the closed ones it asked for are out. While a
  // Nobody-or-lapsed narrowing is active (`wantsFree`) and the agent registry's first read is
  // still pending (`registryPending`), the listed rows can still change when the registry answers,
  // so no column draws a count. Once the registry answers or settles on its error (where the page
  // shows `unclaimed-unchecked` and counts every claim as held), each count that the registry does
  // not decide draws: every other column, and Claimed by's Nobody. Every other Claimed by value -
  // Nobody or lapsed, and each holder - still waits until the registry's latest read has succeeded
  // (`known`), since only it decides which claims have lapsed (`claimIsTakeable`).
  const registryPending = wantsFree && !registry.known && !registry.isError;
  const filterCounted = (column: string, value: string) =>
    counted && !registryPending && (column !== "claim" || value === NOBODY_FACET || registry.known);
  const visibleColumns = table.getVisibleLeafColumns().length + (rowActions ? 1 : 0);
  // A column filter's panel hangs off its header and goes with the table: it is closed then, as
  // a panel whose anchor has left the page closes (`AnchoredPanel`), so the table coming back
  // does not open it again and take the focus from wherever it went meanwhile.
  useEffect(() => {
    if (!loaded) setOpenFilter(undefined);
  }, [loaded]);

  // The toolbar is drawn in every branch, at the one place in the tree, as the Board draws its
  // `controls`: a filter press that sends the List off to read issues it has not loaded - Clear
  // filters back to the open issues, which a List opened on the closed ones has never read -
  // puts the skeleton in place of the table alone, and the control pressed, with the keyboard
  // focus on it, stays where it was. Everything else here needs the listing and waits for it.
  // The section is the table's frame: its toolbar, box and pager, which another table's
  // page-wide keys leave to it (`TABLE_FRAME_ATTRIBUTE`). From `sm` up its bottom padding is the
  // room the List's own selection bar takes at the foot of the screen: the bar's whole height and
  // the 1rem under it while it is drawn (`SELECTION_BAR_TOP_PROPERTY`, the property the bar
  // publishes its band under by default, which its foot inset writes), and never less than 6rem,
  // which it keeps with no bar or a one-line one, so the box under the bar ends above it and its
  // last rows scroll clear of it however many lines the bar wraps onto. The Inbox's bar writes a
  // property of its own, so the drawer's bar over the List gives the List no room. Below `sm` the
  // bar stands under the header, and the section keeps no room at its end. The box takes the
  // window less that padding (`components/table-layout.ts`).
  return (
    <section
      aria-label={name}
      className="space-y-3 sm:pb-[max(6rem,var(--selection-bar-top,0px))]"
      {...TABLE_FRAME_MARK}
      {...ARM_ON_PRESS}
      onFocus={noteFocus}
      ref={sectionRef}
    >
      <div className="space-y-3" ref={attachAbove}>
        {loaded ? (
          <>
            {listingError ? (
              <p className={dangerText} role="alert">
                Could not load {wantsDone ? "closed " : ""}issues.{" "}
                <button
                  type="button"
                  aria-label={wantsDone ? "Retry loading closed issues" : "Retry loading issues"}
                  onClick={() => void listingError.refetch()}
                >
                  Retry
                </button>
              </p>
            ) : null}
            {unreadableAncestors > 0 ? (
              <p className={dangerText} role="alert">
                Could not load {unreadableAncestors}{" "}
                {unreadableAncestors === 1 ? "ancestor" : "ancestors"}; affected rows show Unknown
                epic.{" "}
                <button type="button" onClick={() => void ancestry.refetch()}>
                  Retry loading ancestors
                </button>
              </p>
            ) : null}
            {wantsDone && everyIssue.isPending ? (
              <p aria-live="polite" className={textMutedOnCanvas}>
                Loading closed issues…
              </p>
            ) : null}
            {/* Issues by status: a click shows only that status, a second click every status. */}
            <IssueTableStatus
              epics={epics}
              items={allItems}
              legend={ownLayout?.statusLegend}
              table={table}
            />
          </>
        ) : null}

        <IssueTableToolbar
          selection={pickedChip}
          stateKey={stateKey}
          table={table}
          unclaimedUnchecked={
            wantsFree && registry.isError
              ? registry.refilling
                ? "refilling"
                : "unreachable"
              : undefined
          }
        />

        {loaded ? (
          <div className="space-y-3" ref={noticesRef}>
            <p
              aria-live="polite"
              role={notice ? (notice.kind === "error" ? "alert" : "status") : undefined}
              className={`min-h-5 text-sm ${notice?.kind === "error" ? dangerText : textSecondaryOnCanvas}`}
            >
              {/* The table's own notice of what a table action did. */}
              {notice?.text}
            </p>
            {interrupted ? (
              <section
                aria-label="Interrupted table action"
                className={textSecondaryOnCanvas}
                {...HAND_OFF_CONTAINER}
              >
                <p>{interruptedDescription}</p>
                <button
                  type="button"
                  onClick={finish}
                  className={`min-h-11 rounded-lg border px-3 text-sm ${borderDefault} ${focusVisibleRing}`}
                >
                  Finish
                </button>{" "}
                <button
                  type="button"
                  onClick={dismiss}
                  className={`min-h-11 rounded-lg border px-3 text-sm ${borderDefault} ${focusVisibleRing}`}
                >
                  Dismiss
                </button>
              </section>
            ) : null}
            {unansweredEpic ? (
              <div {...HAND_OFF_CONTAINER}>
                <LandedWithoutAnswer what={`The epic “${unansweredEpic}”`}>
                  The selected issues have not been moved. Find the epic in the project before
                  moving them.{" "}
                  <button type="button" onClick={dismissUnansweredEpic}>
                    Dismiss
                  </button>
                </LandedWithoutAnswer>
              </div>
            ) : null}
            {duplicateEpic && newEpic ? (
              <div role="alert" className={textSecondaryOnCanvas} {...HAND_OFF_CONTAINER}>
                <p>{duplicateEpic.message}</p>
                <button
                  type="button"
                  disabled={busy}
                  onClick={() =>
                    void newEpic(duplicateEpic.keys, {
                      force: true,
                      intoWork: duplicateEpic.intoWork,
                      title: duplicateEpic.title,
                    })
                  }
                >
                  Create anyway
                </button>
                <button type="button" onClick={() => setDuplicateEpic(undefined)}>
                  Cancel new epic
                </button>
              </div>
            ) : null}
          </div>
        ) : null}
      </div>

      {loading ? <LoadingSkeleton label="Loading issues" /> : null}
      {failed ? (
        <p className={dangerText} role="alert">
          {ISSUES_NOT_LOADED}{" "}
          <button
            type="button"
            onClick={() => {
              void issues.refetch();
              void userState.refetch();
              if (missingParents.length) void ancestry.refetch();
            }}
          >
            Retry loading issues
          </button>
        </p>
      ) : null}
      {loaded ? (
        <>
          <OpenedLabelsContext.Provider value={openedLabels}>
            <DataTable
              empty={
                empty !== undefined && narrowsNothing(view) && !flags.needsYou && !flags.unread
                  ? empty
                  : "No issues match these filters."
              }
              filterCounted={filterCounted}
              filterCounts={openFacets}
              filterUnloaded={doneLoaded || whole ? undefined : DONE_UNLOADED}
              label={`${name} table`}
              leaving={leaving}
              model={model}
              noun={ISSUE_TABLE_NOUN}
              onOpenFilterChange={setOpenFilter}
              openFilter={openFilter}
              pager={ISSUE_TABLE_PAGER}
              renderGroup={({ entry, index, measure }) => (
                <GroupRow
                  busy={busy}
                  columns={visibleColumns}
                  viewportWidth={boxWidth}
                  continued={entry.continued}
                  epics={epics}
                  grouping={grouping[0] ?? ""}
                  index={index}
                  measure={measure}
                  onMerge={mergeEpic === undefined ? undefined : askMerge}
                  shown={entry.shown}
                  onRename={renameEpic}
                  onStartAll={(key) =>
                    startNext(
                      allItems.filter((item) => item.epicKey === key).map((item) => item.issue.key)
                    )
                  }
                  row={entry.row}
                />
              )}
              renderRow={({ row, index, measure }) => (
                <IssueRow
                  busy={busy}
                  index={index}
                  measure={measure}
                  moved={moved}
                  onStartNext={rowActions ? (key) => startNext([key]) : undefined}
                  row={row}
                />
              )}
              scrollTestId="issues-table-scroll"
              size="compact"
              stackColumn="title"
              trailingWidth={actions}
            />
          </OpenedLabelsContext.Provider>

          <IssueTableSelection
            barRef={barRef}
            // The selected issues' rows the table draws now, by TanStack's own row selection: a
            // row its window has not drawn is in no page, so nothing in it can be pressed.
            marked={() =>
              table.getSelectedRowModel().flatRows.flatMap((row) => {
                const drawn = model.layout.scrollRef.current?.querySelector(
                  `[${ISSUE_ROW_ATTRIBUTE}="${CSS.escape(row.id)}"]`
                );
                return drawn === null || drawn === undefined ? [] : [drawn];
              })
            }
            returnFocus={returnFocus}
            table={table}
            epics={epics}
            busy={busy}
            unansweredEpic={unansweredEpic}
            startNext={startNext}
            moveTo={moveTo}
            newEpic={newEpic}
          />
          {confirming === undefined ? null : (
            <ConfirmDialog
              body={confirming.body}
              changes={confirming.changes}
              confirmLabel={confirming.confirmLabel}
              key={confirming.title}
              onCancel={cancelConfirming}
              onConfirm={confirmQuestion}
              title={confirming.title}
            />
          )}
          {naming === undefined ? null : naming.kind === "new" ? (
            newEpic === undefined ? null : (
              <EpicNameDialog
                key="new-epic"
                onCancel={cancelNaming}
                onSubmit={(name, control) => nameNewEpic(naming.keys, name, control)}
                submitLabel="Create epic"
                title="Name the new epic"
              />
            )
          ) : (
            <EpicNameDialog
              initial={naming.title}
              key={`rename-${naming.key}`}
              onCancel={cancelNaming}
              onSubmit={(name) => renameEpic(naming.key, name)}
              submitLabel="Rename epic"
              title="Rename the epic"
            />
          )}
        </>
      ) : null}
    </section>
  );
}

/**
 * The Issues list across projects (`{ across }`): the issues of every project the reader may see,
 * a page at a time, in the order, the groups and the narrowing the server gives them
 * (`useIssueListPages`). Its groups, in this order, each on a line of its own: Controls (the
 * caller's `controls`: the view, the filters, the grouping and the order, drawn in every state),
 * Notices (failed reads and moves, with a read's retry) and Table (the rows, in their own box that scrolls
 * sideways with its key columns pinned at the left, the data-table exception of the Layout rule
 * in `web/src/AGENTS.md`, and the name of a group over its first row). While its first page is
 * out, its loading state stands in the table's place. It reads the next page when the rows the
 * box shows come within 20 of the last row it holds and a page follows (`DataTable`'s
 * `onNearEnd`), and on no timer. It draws no status bar, no count and no pager: the server's
 * `total` says only whether a page follows. No reader selects its rows. For a reader the
 * signed-in answer grants Force start, each row draws the shared control after its columns
 * (`ForceStartControl`), a press on which is its own and never lifts the row; no other reader's
 * table keeps room for it. In board order, drag and Shift+J/K rank them through the board's
 * shared move core, without leaving their group; the live region announces each placement and a
 * refused move rolls back with its reason.
 */
function AcrossIssuesTable({
  controls,
  empty,
  label,
  listing,
}: {
  controls: ((held: AcrossHeld) => ReactNode) | undefined;
  empty: string | undefined;
  label: string | undefined;
  listing: AcrossListing;
}): ReactNode {
  const name = label ?? "Issues";
  const pages = useIssueListPages(listing.across);
  const ranks = useIssueListRanks(pages.pages);
  const openedRanks = useOpenedGroups();
  const text = useAgentText();
  const rows = useMemo(() => buildItems(pages.items, text.label), [pages.items, text]);
  const openedLabels = useOpenedGroups();
  const forceStart = useForceStartGranted();
  const actions = forceStart ? ACROSS_FORCE_START_WIDTH : 0;
  const columnsLayout = issueTableLayout(
    listingColumns(listing, false),
    ACROSS_OPENS,
    undefined,
    actions,
    ACROSS_PINS,
    false
  );
  const layout = useTableLayout(tableStorageKey(ACROSS_LAYOUT_KEY), columnsLayout);
  const columns = useIssueTableColumns(
    undefined,
    layout.responsive.compact,
    KEEP_NOTHING,
    columnsLayout,
    { across: true }
  );
  const grouping = listing.across.group;
  const model = useDataTable<Item>({
    columns,
    getRowId: (item) => item.issue.key,
    layout,
    names: ACROSS_TABLE_NAMES,
    onColumnFiltersChange: KEEP_NOTHING,
    onGlobalFilterChange: KEEP_NOTHING,
    onGroupingChange: KEEP_NOTHING,
    onPaginationChange: KEEP_NOTHING,
    onSortingChange: KEEP_NOTHING,
    rows,
    serverOrder: {
      group: grouping === "none" ? undefined : (item) => acrossGroup(item.issue, grouping),
    },
    state: SERVER_VIEW,
    viewKey: listingName(listing),
  });
  const moves = useListMoves(listing.across, pages.items, layout.scrollRef, (key) => {
    const index = model.displayRows.findIndex((entry) => entry.row.id === key);
    if (index !== -1) model.virtualizer.scrollToIndex(index, { align: "auto" });
  });
  // A page after the first that failed leaves the rows before it on the screen, under the
  // notice of its failure, whose retry reads the failed page alone (`useIssueListPages`).
  const held = pages.items.length > 0;
  return (
    <section aria-label={name} className="space-y-3" {...TABLE_FRAME_MARK}>
      <div className="space-y-3" ref={layout.attachAbove}>
        {controls?.({ rows: pages.items, visibleProjects: pages.visibleProjects })}
        {pages.state === "error" ? (
          <p className={dangerText} role="alert">
            {held ? "Could not load more issues." : ISSUES_NOT_LOADED}{" "}
            <button onClick={() => void pages.refetch()} type="button">
              Retry loading issues
            </button>
          </p>
        ) : null}
        {moves.error === undefined ? null : (
          <p className={dangerText} role="alert">
            {moves.error}
          </p>
        )}
        <p aria-label="Issue move" aria-live="polite" className="sr-only" role="status">
          {moves.announcement}
        </p>
      </div>
      {pages.state === "loading" ? <LoadingSkeleton label="Loading issues" /> : null}
      {held || pages.state === "empty" ? (
        <OpenedLabelsContext.Provider value={openedLabels}>
          <RankMarksContext.Provider value={{ marks: ranks, opened: openedRanks }}>
            <ListMoveRows moves={moves}>
              <DataTable
                empty={empty ?? "No issues match these filters."}
                filterCounts={EMPTY_FACETS}
                hasMore={pages.hasMore}
                label={`${name} table`}
                model={model}
                noun={ISSUE_TABLE_NOUN}
                onNearEnd={pages.loadNext}
                onOpenFilterChange={KEEP_NOTHING}
                openFilter={undefined}
                // A drag only translates the rows it carries and moves aside, so the reader's
                // place is kept where the list lays its rows out, not where a drag paints them.
                placeRect={sortableRowPlace}
                // The server groups the rows, and the table draws each group's name itself
                // (`serverOrder`), so no line of it is a group of the client's.
                renderGroup={() => null}
                renderRow={({ row, index, measure }) => {
                  const props = {
                    across: true,
                    busy: false,
                    forceStart,
                    index,
                    measure,
                    moved: NOTHING_MOVED,
                    onStartNext: undefined,
                    row,
                  };
                  return moves.enabled ? (
                    <SortableListRow issueKey={row.id} measure={measure}>
                      {(drag) => <IssueRow {...props} drag={drag} />}
                    </SortableListRow>
                  ) : (
                    <IssueRow {...props} />
                  );
                }}
                scrollTestId="issues-table-scroll"
                size="compact"
                stackColumn="title"
                trailingWidth={actions}
              />
            </ListMoveRows>
          </RankMarksContext.Provider>
        </OpenedLabelsContext.Provider>
      ) : null}
    </section>
  );
}
