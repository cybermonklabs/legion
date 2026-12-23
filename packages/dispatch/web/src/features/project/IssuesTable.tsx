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
  HAND_OFF_CONTAINER,
  HAND_OFF_CONTAINER_ATTRIBUTE,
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
import { PRIORITY_TRIGGER_SELECTOR } from "../issue/PriorityControl";
import { setSelectedIssues } from "../search/bar-scope";
import { LandedWithoutAnswer } from "../writes/LandedWithoutAnswer";
import { ConfirmDialog } from "./ConfirmDialog";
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
import { GroupRow, IssueRow } from "./issues-table-rows";
import { useTableView } from "./issues-table-view";
import { OpenedLabelsContext } from "./LabelsGroup";
import { issueIsUnread } from "./UnreadDot";
import { usePriorityPick } from "./usePriorityPick";

const EMPTY_FACETS: ReadonlyMap<string, number> = new Map();
const DONE_UNLOADED: ReadonlyMap<string, readonly string[]> = new Map([["status", ["done"]]]);
const NO_ITEMS: Item[] = [];
const SCOPED_LAYOUT_KEY = "priority-work";

const fuzzy: FilterFn<Item> = (row, _id, query: string) => matchesSearch(row.original, query);

const ROW_CHECKBOX = 'input[type="checkbox"]';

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

const ISSUE_TABLE_NOUN: RowNoun = {
  group: { one: "group", many: "groups" },
  line: { one: "row", many: "rows" },
  many: "issues",
  one: "issue",
};

const ISSUE_TABLE_PAGER: PagerOptions = {
  allRows: ALL_ROWS,
  pageSizes: PAGE_SIZES,
  testId: "issues-table-pager",
};

export function IssuesTable({
  empty,
  label,
  layout: ownLayout,
  listing,
  priorityTitles,
  stateKey,
}: {
  empty?: string;
  label?: string;
  layout?: {
    readonly key: string;
    readonly opens: readonly IssueTableColumnId[];
    readonly widths?: IssueTableWidths;
    readonly rowActions?: boolean;
    readonly pins?: readonly IssueTableColumnId[];
    readonly wrapTitles?: boolean;
  };
  listing: IssueListing;
  priorityTitles?: ReadonlyMap<string, string>;
  stateKey?: string;
}): ReactNode {
  const name = label ?? ("project" in listing ? "Project issues" : "Priority issues");
  const whole = answeredWhole(listing);
  const paged = readsInPages(listing);
  const defaultSorting = paged ? SERVER_ORDER : undefined;
  const { params, view, setFilters, setGrouping, setPagination, setSearch, setSorting } =
    useTableView(stateKey, defaultSorting);
  const address = usePageAddress();
  const navigate = useAddressNavigate();
  const { sorting, grouping, filters, search } = view;
  const pagination = { pageIndex: view.page, pageSize: view.pageSize };
  const rowActions = listsQueued(listing) && ownLayout?.rowActions !== false;
  const actions = rowActions ? ROW_ACTIONS_WIDTH : 0;
  const columnsLayout = issueTableLayout(
    listingColumns(listing, priorityTitles !== undefined),
    ownLayout?.opens,
    ownLayout?.widths,
    actions,
    ownLayout?.pins
  );
  const layout = useTableLayout(
    tableStorageKey(ownLayout?.key ?? ("project" in listing ? listing.project : SCOPED_LAYOUT_KEY)),
    columnsLayout
  );
  const { attachAbove, boxWidth, responsive } = layout;
  const flags = useIssueFilters();
  const userState = useQuery(userStateQuery());
  const [selection, setSelection] = useState<RowSelectionState>({});
  const lastMarked = useRef<string | null>(null);
  const recordMark = useCallback((key: string) => {
    lastMarked.current = key;
  }, []);
  const selected = Object.keys(selection).length !== 0;
  useEffect(() => {
    if (!selected) lastMarked.current = null;
  }, [selected]);
  const [openFilter, setOpenFilter] = useState<string>();
  const openedLabels = useOpenedGroups();

  const statusPicked = (filters.find((filter) => filter.id === "status")?.value ?? []) as string[];
  const wantsDone = !whole && (statusPicked.length === 0 || statusPicked.includes("done"));
  const claimPicked = (filters.find((filter) => filter.id === "claim")?.value ?? []) as string[];
  const wantsFree = claimPicked.includes(UNCLAIMED_FACET);
  const readsRegistry = wantsFree || openFilter === "claim";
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
  } = useIssueTableItems(listing, { readsRegistry, wantsDone });
  const loading = issues.isPending || userState.isPending;
  const failed = !loading && ((issues.isError && issues.data === undefined) || userState.isError);
  const loaded = !loading && !failed;
  const loadingRest = paged && loaded && !issues.allIn;
  const rowsIn = issues.data?.length ?? 0;
  const waitingForRows =
    loadingRest &&
    (flags.needsYou || flags.unread || !viewAnsweredByRead(view, doneLoaded, rowsIn));
  const closedMissing = wantsDone && listingError?.data === undefined;
  const picked = view.selection;
  const items = useMemo(() => {
    const shown = allItems.filter(
      ({ issue }) =>
        (picked === null || picked.keys.has(issue.key)) &&
        (!flags.needsYou || issue.open_asks > 0) &&
        (!flags.unread || issueIsUnread(issue, userState.data?.[issue.key]?.last_read_seq ?? 0))
    );
    if (grouping[0] !== "epic") return shown;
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
    { priorityTitles, wrapTitles: ownLayout?.wrapTitles }
  );

  const model = useDataTable<Item>({
    rows: waitingForRows ? NO_ITEMS : items,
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
  const leaves = () => model.displayRows.flatMap(({ row }) => (row.getIsGrouped() ? [] : [row.id]));
  const tableStop = () => model.layout.scrollRef.current?.querySelector("table") ?? null;
  const barRef = useRef<HTMLElement>(null);
  const leavingNow = useRef<((key: string) => boolean) | undefined>(undefined);
  const landAtPlace = useLastMarkedPlace({
    bar: () => barRef.current,
    control: (key) =>
      model.layout.scrollRef.current
        ?.querySelector(`[${ISSUE_ROW_ATTRIBUTE}="${CSS.escape(key)}"]`)
        ?.querySelector<HTMLElement>(ROW_CHECKBOX) ?? null,
    drawRow: (key, onLand) => model.focusRow(key, ROW_CHECKBOX, "nearest", onLand),
    fit: model.layout.fitHeight,
    head: () => model.layout.scrollRef.current?.querySelector("thead th") ?? null,
    lastMarked: () => lastMarked.current,
    leaving: (key) => leavingNow.current?.(key) === true,
    list: tableStop,
    order: leaves,
    shown: selected,
  });
  const returnFocus = () => {
    landAtPlace.land();
    return null;
  };
  const sectionRef = useRef<HTMLElement>(null);
  const noticesRef = useRef<HTMLDivElement>(null);
  const noteFocus = useFocusPlace(
    (element) => {
      const section = sectionRef.current;
      if (section === null) return null;
      if (!section.contains(element)) return section.querySelector("thead");
      const notices = noticesRef.current;
      return notices?.contains(element)
        ? element.closest(`[${HAND_OFF_CONTAINER_ATTRIBUTE}]`)
        : element.closest("thead");
    },
    () => null
  );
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
  leavingNow.current = leaving;
  const armAtBar = (control: Element) => {
    const bar = barRef.current;
    if (bar !== null) armHandOff(control, bar);
  };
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
      issues.allIn &&
      pagination.pageIndex >= Math.max(pageCount, 1)
    )
      table.setPageIndex(Math.max(pageCount - 1, 0));
  }, [wantsDone, everyIssue.data, issues.allIn, pagination.pageIndex, pageCount, table]);
  const openFacets = useMemo(
    () => (openFilter ? facetCounts(items, openFilter, filters, search) : EMPTY_FACETS),
    [items, openFilter, filters, search]
  );
  const registryPending = wantsFree && !registry.known && !registry.isError;
  const filterCounted = (column: string, value: string) =>
    counted && !registryPending && (column !== "claim" || value === NOBODY_FACET || registry.known);
  const visibleColumns = table.getVisibleLeafColumns().length + (rowActions ? 1 : 0);
  useEffect(() => {
    if (!loaded) setOpenFilter(undefined);
  }, [loaded]);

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
      <div className="space-y-3" ref={attachAbove}>
        {loaded ? (
          <>
            {listingError ? (
              <p className={dangerText} role="alert">
                Could not load {closedMissing ? "closed " : ""}issues.{" "}
                <button
                  type="button"
                  aria-label={
                    closedMissing ? "Retry loading closed issues" : "Retry loading issues"
                  }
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
            {}
            {loadingRest ? (
              <IssueTableStatusWaiting
                failed={issues.isError}
                rowsIn={issues.data?.length ?? 0}
                total={issues.total ?? 0}
              />
            ) : (
              <IssueTableStatus epics={epics} items={allItems} table={table} />
            )}
          </>
        ) : null}

        <IssueTableToolbar
          defaultSorting={defaultSorting}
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
              {}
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
                    void newEpic(duplicateEpic.keys, { force: true, title: duplicateEpic.title })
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
        <AllInContext.Provider value={issues.allIn}>
          <OpenedLabelsContext.Provider value={openedLabels}>
            <DataTable
              empty={
                waitingForRows
                  ? pageStartsIn(view, rowsIn)
                    ? `Filters and sorts apply ${ISSUE_ROWS_WAIT}.`
                    : `Page ${view.page + 1} shows ${ISSUE_ROWS_WAIT}.`
                  : empty !== undefined && narrowsNothing(view) && !flags.needsYou && !flags.unread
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
              waits={loadingRest ? ISSUE_ROWS_WAIT : undefined}
            />
          </OpenedLabelsContext.Provider>

          <IssueTableSelection
            barRef={barRef}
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
        </AllInContext.Provider>
      ) : null}
    </section>
  );
}
