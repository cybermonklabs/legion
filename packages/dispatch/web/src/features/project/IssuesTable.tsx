import { Button } from "@legion/design/ui";
import { useQuery } from "@tanstack/react-query";
import type { FilterFn, RowSelectionState } from "@tanstack/react-table";
import {
  type FocusEvent,
  type ReactNode,
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { userStateQuery } from "../../api/queries";
import { useOpenedGroups } from "../../components/CappedGroup";
import {
  DataTable,
  type DataTableNames,
  type RowNoun,
  useDataTable,
} from "../../components/DataTable";
import type { FilterChip } from "../../components/filter-chips";
import {
  ARM_ON_PRESS,
  armHandOff,
  focusedOutOfSight,
  useFocusPlace,
} from "../../components/focus-place";
import { useReadPress } from "../../components/held-press";
import { LoadingSkeleton } from "../../components/LoadingSkeleton";
import { IssueRow } from "../../components/list/IssueRow";
import { HAND_OFF_CONTAINER, HAND_OFF_CONTAINER_ATTRIBUTE } from "../../components/list/ListFrame";
import { OpenedLabelsContext } from "../../components/list/labels";
import { PRIORITY_TRIGGER_SELECTOR } from "../../components/list/priority";
import type { PagerOptions } from "../../components/Pager";
import { useLastMarkedPlace } from "../../components/SelectionBar";
import { TABLE_FRAME_MARK } from "../../components/table-keys";
import { useTableLayout } from "../../components/table-layout";
import { stopUnlessPressed, useHandOn } from "../../hooks/useFocusHandOff";
import {
  addressPath,
  copyAddress,
  useAddressNavigate,
  usePageAddress,
} from "../../lib/page-address";
import { textMutedOnCanvas } from "../../theme/classes";
import {
  dangerText,
  pressClearance,
  pressClearanceAbove,
  pressClearanceStack,
  textSecondaryOnCanvas,
} from "../../theme/shell-classes";
import { setSelectedIssues } from "../search/bar-scope";
import { LandedWithoutAnswer } from "../writes/LandedWithoutAnswer";
import { ConfirmDialog } from "./ConfirmDialog";
import { PlanFactsContext } from "./done-issues-columns";
import { useDoneIssues, usePlanFacts } from "./done-issues-data";
import { DONE_CELLS, DONE_LAYOUT, DONE_PAGE_SIZES } from "./done-issues-table";
import { EpicNameDialog } from "./EpicNameDialog";
import { useIssueFilters } from "./issue-filters";
import { tableStorageKey } from "./issues-table-action-storage";
import { ISSUES_NOT_LOADED, useIssueTableActions } from "./issues-table-actions";
import {
  AllInContext,
  type IssueTableColumnId,
  type IssueTableWidths,
  issueTableLayout,
  listingColumns,
  ROW_ACTIONS_WIDTH,
  useIssueTableColumns,
} from "./issues-table-columns";
import {
  answeredWhole,
  type IssueListing,
  type ListingRead,
  listsQueued,
  readsInPages,
  useIssueTableItems,
} from "./issues-table-data";
import {
  ALL_ROWS,
  clearPicked,
  compareGroups,
  facetCounts,
  groupValue,
  ISSUE_GROUP_ATTRIBUTE,
  ISSUE_LINK_ATTRIBUTE,
  ISSUE_ROW_ATTRIBUTE,
  ISSUE_ROWS_WAIT,
  type Item,
  isEpic,
  matchesFilters,
  matchesSearch,
  NOBODY_FACET,
  narrowsNothing,
  PAGE_SIZES,
  pageStartsIn,
  SERVER_ORDER,
  UNCLAIMED_FACET,
  viewAnsweredByRead,
} from "./issues-table-model";
import {
  IssueTableSelection,
  IssueTableStatus,
  IssueTableStatusWaiting,
  IssueTableToolbar,
} from "./issues-table-page";
import { GroupRow } from "./issues-table-rows";
import { type IssuesView, useTableView } from "./issues-table-view";
import { issueIsUnread } from "./UnreadDot";
import { usePriorityPick } from "./usePriorityPick";

const EMPTY_FACETS: ReadonlyMap<string, number> = new Map();
/** Status offers Done before the closed issues it would count are read. */
const DONE_UNLOADED: ReadonlyMap<string, readonly string[]> = new Map([["status", ["done"]]]);
/** The rows a table read in pages draws while the view asks for more than its read answers: none,
 *  since a sort or a filter over the first page alone would answer over part of the listing. */
const NO_ITEMS: Item[] = [];
/** The one layout key of every table scoped to a priority that names no layout of its own: the
 *  work advancing a priority is one table wherever it is drawn, so the columns a reader drags
 *  there are dragged once rather than once per priority. A priority's own page names its own
 *  layout (`priorities/PriorityPage.tsx`). */
const SCOPED_LAYOUT_KEY = "priority-work";

const fuzzy: FilterFn<Item> = (row, _id, query: string) => matchesSearch(row.original, query);

/** The checkbox a row draws for its selection (`issues-table-columns.tsx`'s select column), the
 *  one checkbox every row has. */
const ROW_CHECKBOX = '[role="checkbox"]';

const ERROR_LINE = `flex flex-wrap items-center gap-x-2 ${dangerText} xl:any-pointer-coarse:min-h-11`;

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

const TABLES = {
  done: {
    cells: DONE_CELLS,
    names: {
      ...ISSUE_TABLE_NAMES,
      keymap: { ...ISSUE_TABLE_NAMES.keymap, select: undefined },
    },
    pager: { pageSizes: DONE_PAGE_SIZES, testId: ISSUE_TABLE_PAGER.testId },
    stackColumn: undefined,
  },
  open: {
    cells: undefined,
    names: ISSUE_TABLE_NAMES,
    pager: ISSUE_TABLE_PAGER,
    stackColumn: "title",
  },
} as const;

function FocusBeforeRemoval({
  onRemoval,
}: {
  onRemoval: (focused: HTMLElement) => void;
}): ReactNode {
  useLayoutEffect(
    () => () => {
      if (document.activeElement instanceof HTMLElement) onRemoval(document.activeElement);
    },
    [onRemoval]
  );
  return null;
}

/**
 * A table of issues: a project's, or the work advancing one priority. Its groups, in this order,
 * each on a line of its own: Notices (a read that failed, the closed issues loading), Statuses
 * (`IssueTableStatus`: the counts and the status bar, one height whatever they count, which
 * `IssueTableStatusWaiting` keeps while the rest of the issues loads), Toolbar
 * (`IssueTableToolbar`: search, filters, the chips of every narrowing that is on - the chip of a
 * table showing only some rows among them - columns and view), Feedback (the line that says how a
 * table action went; an interrupted action's Finish and Dismiss; the warning that an epic's
 * creation got no answer, with Dismiss; and the warning that an epic of that title exists, with
 * Create anyway and Cancel new epic), Table (the rows, in their own box that scrolls sideways with
 * its key columns pinned at the left, the data-table exception of the Layout rule in
 * `packages/dispatch/ARCHITECTURE.md`, then the pager) and, while rows are ticked, Selection
 * (`IssueTableSelection`, over the page rather than in it). The action dialogs open over it. Each
 * group lays out its own entries; which rows' labels the reader opened is the table's
 * (`OpenedLabelsContext`), since a row the window stops drawing loses its own state.
 */
export function IssuesTable({
  empty,
  issuesView = "open",
  label,
  layout: ownLayout,
  listing,
  onCount,
  onNotReadable,
  openRead,
  priorityTitles,
  stateKey,
}: {
  /** What the table says when it lists no row and the reader narrowed it by nothing - no filter
   *  but the statuses it opens with, no search, no issues picked (`narrowsNothing`), and neither
   *  Needs you nor Unread: that its listing holds no issue, in its caller's words. Unset, or once
   *  the reader narrowed it, it says no issues match these filters. */
  empty?: string;
  issuesView?: IssuesView;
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
   *  titles, as each fault list of the priorities page and a priority's work table are. Each of
   *  those gives its own; unset, the table opens as a project's table does. */
  layout?: {
    readonly key: string;
    readonly opens: readonly IssueTableColumnId[];
    readonly widths?: IssueTableWidths;
    readonly rowActions?: boolean;
    readonly pins?: readonly IssueTableColumnId[];
    readonly wrapTitles?: boolean;
  };
  /** What this table lists: one project's issues, or the issues advancing one priority, which
   *  belong to no project (`issues-table-data.ts`). */
  listing: IssueListing;
  onCount?: (count: number | undefined) => void;
  onNotReadable?: () => void;
  openRead?: ListingRead;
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
  // Whether the table draws its listing's first page while the whole read is out
  // (`readsInPages`): the work under one priority, or in flight under none, which opens in the
  // server's own order, the one its first page is drawn in.
  const paged = readsInPages(listing);
  // The sort the table opens with, which its link leaves out (`useTableView`).
  const defaultSorting = paged ? SERVER_ORDER : undefined;
  const { params, view, setFilters, setGrouping, setPagination, setSearch, setSorting } =
    useTableView({ sorting: defaultSorting, stateKey, view: issuesView });
  const inDone = issuesView === "done";
  const drawn = TABLES[issuesView];
  const address = usePageAddress();
  const navigate = useAddressNavigate();
  const { sorting, grouping, filters, search } = view;
  const pagination = { pageIndex: view.page, pageSize: view.pageSize };
  // Whether the table draws a row's actions after its columns - the cell for its Start next -
  // and the width it draws them at: where the listing can hold a row a reader starts next
  // (`listsQueued`) and its layout does not leave them out (`rowActions`). A fault list of the
  // priorities page holds no such row and a priority's work table leaves them out, so neither
  // draws them.
  const rowActions = !inDone && listsQueued(listing) && ownLayout?.rowActions !== false;
  const actions = rowActions ? ROW_ACTIONS_WIDTH : 0;
  // The columns this table has - the listing columns its listing gives a use (`listingColumns`)
  // beside the registry's - which it opens with and at which widths.
  const columnsLayout = inDone
    ? DONE_LAYOUT
    : issueTableLayout(
        listingColumns(listing, priorityTitles !== undefined),
        ownLayout?.opens,
        ownLayout?.widths,
        actions,
        ownLayout?.pins
      );
  const project = "project" in listing ? listing.project : undefined;
  // One stored layout per view of a project, one per layout a caller names, and one for every
  // other scoped table: the work advancing any priority is one table, so a reader who drags a
  // column on it drags it for every priority, and not once per priority.
  const layout = useTableLayout(
    tableStorageKey(inDone ? `${project}:done` : (ownLayout?.key ?? project ?? SCOPED_LAYOUT_KEY)),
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
  const wantsDone =
    !inDone && !whole && (statusPicked.length === 0 || statusPicked.includes("done"));
  const claimPicked = (filters.find((filter) => filter.id === "claim")?.value ?? []) as string[];
  // Which claims have lapsed is the agent registry's answer, read only while the Claimed by
  // filter asks for it: because it is picked, or because its panel is open and counting. It names
  // the claim holder of every listed issue (`useIssueTableItems`).
  const wantsFree = claimPicked.includes(UNCLAIMED_FACET);
  const readsRegistry = wantsFree || openFilter === "claim";
  const done = useDoneIssues(project ?? "", {
    enabled: inDone,
    epicShown: layout.visibility.epic !== false,
    flagged: flags.needsYou || flags.unread,
    onNotReadable,
    openFilter,
    view,
  });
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
    registry,
  } = useIssueTableItems(listing, { done: done.read, openRead, readsRegistry, wantsDone });
  const loading = issues.isPending || userState.isPending;
  const failed = !loading && ((issues.isError && issues.data === undefined) || userState.isError);
  const loaded = !loading && !failed;
  // A listing read in pages draws its first page as soon as it is in, in the server's order,
  // while its whole read is out (`useListingRead`). What waits for that read is `AllInContext`'s
  // rule, which `loadingRest` and `waitingForRows` carry here: a view its read does not answer yet
  // (`viewAnsweredByRead`) draws no row. Nothing counts the rows after the whole read failed
  // either: it would count part of the listing as the whole.
  const loadingRest = paged && loaded && !issues.allIn;
  const unread = loadingRest && issues.isError ? ISSUES_NOT_LOADED : undefined;
  const rowsIn = issues.data?.length ?? 0;
  const waitingForRows =
    loadingRest &&
    (flags.needsYou || flags.unread || !viewAnsweredByRead(view, doneLoaded, rowsIn));
  // What the listing's alert says it could not load (`listingError`): closed issues where the
  // read of every issue failed before it answered, while the open read's rows are drawn, and
  // issues where the whole read of a listing read in pages failed, whose missing rows are open
  // issues as well.
  const closedMissing = wantsDone && listingError?.data === undefined;
  const listingPress = useReadPress(false, () => listingError?.refetch());
  const epicsPress = useReadPress(false, () => ancestry.refetch());
  const firstPress = useReadPress(false, () =>
    Promise.all([
      issues.refetch(),
      userState.refetch(),
      missingParents.length > 0 ? ancestry.refetch() : undefined,
    ])
  );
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
  // asked for, or the whole read of a listing read in pages, are still out, where it would
  // count rows the table has not read. Until then it names its narrowing alone.
  const counted =
    loaded && listingError === undefined && (!wantsDone || doneLoaded) && issues.allIn;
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
    { cells: drawn.cells, priorityTitles, wrapTitles: ownLayout?.wrapTitles }
  );

  const model = useDataTable<Item>({
    rows: waitingForRows ? NO_ITEMS : items,
    columns,
    getRowId: (item) => item.issue.key,
    layout,
    names: drawn.names,
    state: { sorting, grouping, columnFilters: filters, globalFilter: search, pagination },
    onSortingChange: setSorting,
    onGroupingChange: setGrouping,
    onColumnFiltersChange: setFilters,
    onGlobalFilterChange: setSearch,
    onPaginationChange: setPagination,
    viewKey: params.toString(),
    selection: inDone
      ? undefined
      : { state: selection, onChange: setSelection, onMark: recordMark },
    serverPage: done.serverPage,
    search: { column: "title", filterFn: fuzzy },
    groupOrder: { compare: compareGroups, heading: groupValue },
  });
  const { table } = model;
  // The issues this page of the table lists, in its order: its rows, not its group headings.
  const leaves = () => model.displayRows.flatMap(({ row }) => (row.getIsGrouped() ? [] : [row.id]));
  const planFacts = usePlanFacts(project ?? "", done, inDone ? leaves() : [], onNotReadable);
  const factsPress = useReadPress(false, () => planFacts.refetch());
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
  const handFocusOn = useHandOn<HTMLElement>((left) =>
    left.isConnected ? undefined : stopUnlessPressed(left, sectionRef.current)
  );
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
  // A pick in a row's Priority that sorts the row out of the window the table draws takes the
  // row's trigger off the page with it, and the table's own hand-off then walks the focus back
  // from the row's old place (`DataTable`). The focus follows the row instead, as it does a row
  // that moves inside the window: the table draws the row where it sorts now and its own trigger
  // takes the focus (`focusRow`). It follows by the rule the Board shares (`usePriorityPick`), and
  // never a trigger the reader had scrolled out of their sight or moved the focus off. The trigger
  // is kept once it has left the page until this commit reads it, past the focus the table's
  // hand-off gave another control before.
  const focusedPriority = useRef<{ element: Element; key: string } | null>(null);
  const followsPriorityPick = usePriorityPick();
  const notePriorityFocus = (event: FocusEvent) => {
    if (focusedPriority.current?.element.isConnected === false) return;
    const { target } = event;
    const key = target.matches(PRIORITY_TRIGGER_SELECTOR)
      ? target.closest(`[${ISSUE_ROW_ATTRIBUTE}]`)?.getAttribute(ISSUE_ROW_ATTRIBUTE)
      : undefined;
    focusedPriority.current = key == null ? null : { element: target, key };
  };
  const notePriorityLeft = (event: FocusEvent) => {
    if (event.relatedTarget !== null && event.target === focusedPriority.current?.element) {
      focusedPriority.current = null;
    }
  };
  useLayoutEffect(() => {
    const lost = focusedPriority.current;
    if (lost === null || lost.element.isConnected) return;
    focusedPriority.current = null;
    if (focusedOutOfSight() || !followsPriorityPick(lost)) return;
    model.focusRow(lost.key, PRIORITY_TRIGGER_SELECTOR);
  });

  // The keys the table lists under the filters and the search it is showing, in row order. A key
  // it no longer lists drops out of the selection - another filter, another project - so a row
  // that is listed again comes back unselected; this is the rule `hooks/useMarkedKeys.ts` holds
  // the Inbox's marks to, written against the table's own `rowSelection` rather than a second
  // selection beside it. Joined into a string, so the pruning runs when the keys change rather
  // than on every render that rebuilds the rows, and `undefined` while the listing is still out,
  // or while a listing read in pages withholds its rows until its whole read is in, which prunes
  // nothing.
  const listedKeys =
    issues.data === undefined || waitingForRows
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
    void newEpic?.(keys, { title: name });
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
  // Held until the whole read of a listing read in pages is in: a link to the table's tenth page
  // of rows names rows the first page may not reach.
  const pagesIn =
    done.serverPage !== undefined ||
    ((!wantsDone || everyIssue.data !== undefined) && issues.allIn);
  useEffect(() => {
    if (pagesIn && pagination.pageIndex >= Math.max(pageCount, 1))
      table.setPageIndex(Math.max(pageCount - 1, 0));
  }, [pagesIn, pagination.pageIndex, pageCount, table]);
  const count =
    done.serverPage?.rowCount ?? (counted ? table.getFilteredRowModel().rows.length : undefined);
  useEffect(() => onCount?.(count), [count, onCount]);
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
  // not decide draws: every other column, and Claimed by's Nobody.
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
      onBlurCapture={notePriorityLeft}
      onFocus={noteFocus}
      onFocusCapture={notePriorityFocus}
      ref={sectionRef}
    >
      <div className={`space-y-3 ${pressClearanceStack}`} ref={attachAbove}>
        {loaded ? (
          <>
            {listingError ? (
              <p className={ERROR_LINE} role="alert">
                Could not load {closedMissing ? "closed " : ""}issues.{" "}
                <Button
                  aria-label={
                    closedMissing ? "Retry loading closed issues" : "Retry loading issues"
                  }
                  onClick={listingPress.onClick}
                  variant="link"
                >
                  Retry
                </Button>
              </p>
            ) : null}
            {planFacts.failed ? (
              <p className={ERROR_LINE} role="alert">
                Could not load plans and ratings.{" "}
                <Button onClick={factsPress.onClick} variant="link">
                  Retry loading plans and ratings
                </Button>
              </p>
            ) : null}
            {unreadableAncestors > 0 ? (
              <p className={ERROR_LINE} role="alert">
                Could not load {unreadableAncestors}{" "}
                {unreadableAncestors === 1 ? "ancestor" : "ancestors"}; affected rows show Unknown
                epic.{" "}
                <Button onClick={epicsPress.onClick} variant="link">
                  Retry loading ancestors
                </Button>
              </p>
            ) : null}
            {wantsDone && everyIssue.isPending ? (
              <p aria-live="polite" className={textMutedOnCanvas}>
                Loading closed issues…
              </p>
            ) : null}
            {/* Issues by status: a click shows only that status, a second click every status.
                While the rest of the issues loads, and after a whole read that failed, the strip
                stands at its height and counts nothing: the rows in are not every issue. */}
            {loadingRest ? (
              <IssueTableStatusWaiting
                failed={issues.isError}
                rowsIn={issues.data?.length ?? 0}
                total={issues.total ?? 0}
              />
            ) : inDone ? null : (
              <IssueTableStatus epics={epics} items={allItems} table={table} />
            )}
          </>
        ) : null}

        <IssueTableToolbar
          address={{ sorting: defaultSorting, stateKey, view: issuesView }}
          selection={pickedChip}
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
          <div className={`space-y-3 ${pressClearanceStack}`} ref={noticesRef}>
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
                <div className={`flex gap-2 ${pressClearanceAbove}`}>
                  <Button onClick={finish}>Finish</Button>
                  <Button onClick={dismiss}>Dismiss</Button>
                </div>
              </section>
            ) : null}
            {unansweredEpic ? (
              <div {...HAND_OFF_CONTAINER}>
                <LandedWithoutAnswer what={`The epic “${unansweredEpic}”`}>
                  The selected issues have not been moved. Find the epic in the project before
                  moving them.{" "}
                  <Button onClick={dismissUnansweredEpic} variant="link">
                    Dismiss
                  </Button>
                </LandedWithoutAnswer>
              </div>
            ) : null}
            {duplicateEpic && newEpic ? (
              <div role="alert" className={textSecondaryOnCanvas} {...HAND_OFF_CONTAINER}>
                <p>{duplicateEpic.message}</p>
                <div
                  className={`flex flex-wrap items-center gap-x-3 xl:any-pointer-coarse:min-h-11 ${pressClearance}`}
                >
                  <Button
                    onClick={() =>
                      void newEpic(duplicateEpic.keys, { force: true, title: duplicateEpic.title })
                    }
                    pending={busy}
                    variant="link"
                  >
                    Create anyway
                  </Button>
                  <Button onClick={() => setDuplicateEpic(undefined)} variant="link">
                    Cancel new epic
                  </Button>
                </div>
              </div>
            ) : null}
          </div>
        ) : null}
      </div>

      {loading ? <LoadingSkeleton label="Loading issues" /> : null}
      {failed ? (
        <p className={ERROR_LINE} role="alert">
          {ISSUES_NOT_LOADED}{" "}
          <Button onClick={firstPress.onClick} variant="link">
            Retry loading issues
          </Button>
        </p>
      ) : null}
      {loaded ? (
        <AllInContext.Provider value={issues.allIn}>
          <FocusBeforeRemoval onRemoval={handFocusOn} />
          <OpenedLabelsContext.Provider value={openedLabels}>
            <PlanFactsContext.Provider value={planFacts.facts}>
              <DataTable
                empty={
                  waitingForRows
                    ? pageStartsIn(view, rowsIn)
                      ? `Filters and sorts apply ${ISSUE_ROWS_WAIT}.`
                      : `Page ${view.page + 1} shows ${ISSUE_ROWS_WAIT}.`
                    : empty !== undefined &&
                        narrowsNothing(view) &&
                        !flags.needsYou &&
                        !flags.unread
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
                pager={onCount === undefined ? drawn.pager : { ...drawn.pager, total: false }}
                scrollTestId="issues-table-scroll"
                size="compact"
                stackColumn={drawn.stackColumn}
                trailingWidth={actions}
                unread={unread}
                waits={loadingRest ? ISSUE_ROWS_WAIT : undefined}
              >
                {({ group, index, measure, row }) =>
                  row === undefined ? (
                    <GroupRow
                      busy={busy}
                      columns={visibleColumns}
                      viewportWidth={boxWidth}
                      continued={group.continued}
                      epics={epics}
                      grouping={grouping[0] ?? ""}
                      index={index}
                      measure={measure}
                      onMerge={mergeEpic === undefined ? undefined : askMerge}
                      shown={group.shown}
                      onRename={inDone ? undefined : renameEpic}
                      onStartAll={(key) =>
                        startNext(
                          allItems
                            .filter((item) => item.epicKey === key)
                            .map((item) => item.issue.key)
                        )
                      }
                      row={group.row}
                    />
                  ) : (
                    <IssueRow
                      allIn={issues.allIn}
                      busy={busy}
                      index={index}
                      measure={measure}
                      moved={moved}
                      onStartNext={rowActions ? (key) => startNext([key]) : undefined}
                      row={row}
                    />
                  )
                }
              </DataTable>
            </PlanFactsContext.Provider>
          </OpenedLabelsContext.Provider>

          {inDone ? null : (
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
              unread={unread}
              startNext={startNext}
              moveTo={moveTo}
              newEpic={newEpic}
            />
          )}
          {confirming === undefined ? null : (
            <ConfirmDialog
              changes={confirming.changes}
              confirmLabel={confirming.confirmLabel}
              key={confirming.title}
              onCancel={cancelConfirming}
              onConfirm={confirmQuestion}
              title={confirming.title}
            >
              {confirming.body}
            </ConfirmDialog>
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
        </AllInContext.Provider>
      ) : null}
    </section>
  );
}
