import { Button, Tooltip } from "@legion/design";
import { Chip } from "@legion/design/components/Chip";
import { ControlRow } from "@legion/design/components/ControlRow";
import {
  columnFilterChip,
  columnFilterPicks,
  type FilterChip,
} from "@legion/design/components/filter-chips";
import { MultiSelect } from "@legion/design/components/MultiSelect";
import { SelectionBar } from "@legion/design/components/SelectionBar";
import { StepButton } from "@legion/design/components/StepButton";
import {
  borderDefault,
  surfaceBg,
  surfaceMutedBg,
  textPrimaryOnCanvas,
  textSecondaryOnCanvas,
} from "@legion/design/theme/shell-classes";
import type { SortingState, Table } from "@tanstack/react-table";
import {
  type ReactNode,
  type RefObject,
  useContext,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { flushSync } from "react-dom";
import type { IssueSummary } from "../../api/types";
import { useAddressUpdate } from "../../lib/page-address";
import { issueStatusScale } from "../../theme/classes";
import { issueStatuses, statusLabel } from "./board-model";
import { IssueFlagChips, UnclaimedUnchecked } from "./IssueFlags";
import { useIssueFilters } from "./issue-filters";
import { AllInContext } from "./issues-table-columns";
import {
  defaultView,
  ISSUE_ROWS_WAIT,
  type Item,
  isDefaultStatus,
  readUrl,
  runningIssueStatuses,
  UNCLAIMED_FACET,
  writeUrl,
} from "./issues-table-model";

/** The type of a status segment, with its name or with its count alone. */
const SEGMENT_TYPE = "type-meta font-normal whitespace-nowrap";

/** What sets a status segment's width with its name, which the bar's hidden copy of its segments
 *  draws them with too (`IssueTableStatus`), so the copy is as wide as the segments it stands
 *  for. */
const SEGMENT = `px-3 ${SEGMENT_TYPE}`;

/** The padding and type of a segment that draws its count alone (`IssueTableStatus`'s
 *  `legend`): on a phone the padding its count needs, and from `md` up a named segment's. */
const COUNT_SEGMENT = `px-2 ${SEGMENT_TYPE} md:px-3`;

/** How narrow a segment that draws its count alone may be: 24 px, WCAG 2.5.8's least target
 *  width, in place of the 44 px floor `styles.css` gives buttons below 1280 px where a pointer
 *  of the device is coarse. The eight segments of a priority's work fit its 316 px bar at
 *  390 px and none scrolls past its edge. Its height keeps that floor where it applies.
 *  Set as an inline style, since the floor stands in no cascade layer and outranks every
 *  utility class; from `md` up each count with its padding is wider anyway. */
const COUNT_SEGMENT_MIN = 24;

/**
 * The table's counts and its status bar. Its groups, in this order, each on a line of its own:
 * Counts (in Legion's queue, running, epics), which wrap one count at a time, and Statuses (the
 * status bar). The bar has one button per status that has issues - at most the nine statuses,
 * never more - each as wide as its share of the issues. A box too narrow for them all wraps the
 * rest onto the next line, where they share that line the same way, so every status stays in
 * sight and nothing scrolls sideways.
 */
export function IssueTableStatus({
  table,
  items,
  epics,
  legend = false,
}: {
  table: Table<Item>;
  items: readonly Item[];
  epics: readonly IssueSummary[];
  /** Whether the bar draws each segment's count alone where the segments with their names are
   *  wider than it, and the names in a legend under it (`IssuesTable`'s `statusLegend`). Unset,
   *  each segment draws its name and its count, and the bar wraps them onto further lines where
   *  they are wider than it, as a project's does on a phone. */
  legend?: boolean;
}): ReactNode {
  const statusColumn = table.getColumn("status");
  const statusPicks = (statusColumn?.getFilterValue() as string[] | undefined) ?? [];
  const statusCounts = new Map<string, number>();
  let queuedCount = 0;
  let runningCount = 0;
  for (const item of items) {
    statusCounts.set(item.issue.status, (statusCounts.get(item.issue.status) ?? 0) + 1);
    if (item.queue !== undefined) queuedCount += 1;
    if ((runningIssueStatuses as readonly string[]).includes(item.issue.status)) runningCount += 1;
  }
  const shown = issueStatuses.filter((status) => (statusCounts.get(status) ?? 0) > 0);
  const barRef = useRef<HTMLFieldSetElement>(null);
  const namesRef = useRef<HTMLDivElement>(null);
  const [namesOverflow, setNamesOverflow] = useState(false);
  // Whether the segments with their names are wider than the bar, read off a copy of them that
  // is never drawn rather than off the bar itself: the copy is the same whichever way the bar
  // draws its segments, so what the switch does to the bar cannot switch it back. Read before
  // the first paint, and again in the frame the bar's width or the copy's (a count that
  // changed) does, before that frame is painted.
  useLayoutEffect(() => {
    const bar = barRef.current;
    const names = namesRef.current;
    if (!legend || bar === null || names === null) return;
    const measure = () =>
      setNamesOverflow(names.getBoundingClientRect().width > bar.getBoundingClientRect().width);
    measure();
    if (typeof ResizeObserver === "undefined") return;
    const sizes = new ResizeObserver(() => flushSync(measure));
    sizes.observe(bar);
    sizes.observe(names);
    return () => sizes.disconnect();
  }, [legend]);
  const countsOnly = legend && namesOverflow;
  return (
    <div className={`rounded-card border p-3 ${borderDefault}`}>
      <div
        className={`mb-2 flex flex-wrap items-baseline gap-x-6 gap-y-1 type-body ${textSecondaryOnCanvas}`}
      >
        <span>
          <b className={`type-title tabular-nums ${textPrimaryOnCanvas}`}>{queuedCount}</b> in
          Legion's queue
        </span>
        <span>
          <b className={`type-title tabular-nums ${textPrimaryOnCanvas}`}>{runningCount}</b> running
        </span>
        <span>
          <b className={`type-title tabular-nums ${textPrimaryOnCanvas}`}>{epics.length}</b>{" "}
          {epics.length === 1 ? "epic" : "epics"}
        </span>
      </div>
      {legend ? (
        // The copy the bar is measured against: the segments with their names, each at its
        // natural width, in a strip that takes no height, is not drawn and clips them, so the
        // page grows no wider. It stands before the bar, so nothing a reader reads under the bar
        // holds it.
        <div aria-hidden className="invisible h-0 overflow-hidden">
          <div className="flex w-max" ref={namesRef}>
            {shown.map((status) => (
              <span className={SEGMENT} key={status}>
                {statusLabel(status)} {statusCounts.get(status)}
              </span>
            ))}
          </div>
        </div>
      ) : null}
      <fieldset
        aria-label="Issues by status"
        className={`flex min-h-11 min-w-0 flex-wrap rounded-control border-0 p-0 md:min-h-7 ${surfaceMutedBg}`}
        ref={barRef}
      >
        {shown.map((status) => {
          const count = statusCounts.get(status) ?? 0;
          const on = statusPicks.length === 0 || statusPicks.includes(status);
          return (
            <Tooltip content={`${statusLabel(status)}: ${count}`} key={status}>
              <Button
                // A count alone is named by its status, as its segment is with the name drawn.
                aria-label={countsOnly ? `${statusLabel(status)} ${count}` : undefined}
                className={`min-h-11 shrink-0 rounded-none border-0 py-2 text-left md:min-h-7 md:py-1 ${countsOnly ? COUNT_SEGMENT : SEGMENT} ${issueStatusScale[status]} ${on ? "" : "opacity-30"}`}
                onClick={() =>
                  statusColumn?.setFilterValue(
                    statusPicks.length === 1 && statusPicks[0] === status ? undefined : [status]
                  )
                }
                // Each status takes width in proportion to its count, so the bar spans the box
                // and reads as shares; a phone keeps 44 px targets and wraps a line instead,
                // unless the table draws the counts alone with their names in a legend (`legend`),
                // each segment as narrow as its count and 24 px (`COUNT_SEGMENT_MIN`).
                style={{ flexGrow: count, minWidth: countsOnly ? COUNT_SEGMENT_MIN : undefined }}
                variant="ghost"
              >
                {countsOnly ? (
                  count
                ) : (
                  <>
                    {statusLabel(status)} {count}
                  </>
                )}
              </Button>
            </Tooltip>
          );
        })}
      </fieldset>
      {countsOnly ? (
        // The names the segments no longer draw, in the bar's order, each beside a swatch of its
        // status's colour, wrapping onto as many lines as the box needs. Each segment keeps its
        // name as its accessible name and its tooltip, so the legend is for the eye alone.
        <ul
          aria-hidden
          className={`mt-2 flex flex-wrap gap-x-4 gap-y-1 type-meta ${textSecondaryOnCanvas}`}
        >
          {shown.map((status) => (
            <li className="flex items-center gap-2" key={status}>
              <span
                className={`size-3 shrink-0 rounded-control border ${borderDefault} ${issueStatusScale[status]}`}
              />
              {statusLabel(status)}
            </li>
          ))}
        </ul>
      ) : null}
    </div>
  );
}

/** Which of the row's own panels stands open, so the List keeps one at a time rather than a
 *  row of them: the filter panel behind the trigger, or the display menu at the right end. */
type ToolbarPanel = "flags" | "view";

/**
 * The control bar the List's controls sit in (`ControlRow`), handed each control as its props:
 * the search box, **Filters** over the three flags, with
 * **Clear filters** beside it, the chips of every narrowing that is on - the issues a link names
 * (`only=`), the flags, and every column's filter - the columns menu, and the display menu
 * carrying the grouping. The trigger's panel lists those chips at its top, the column filters
 * among them. A column's filter is set on that column's header, where `ColumnFilter` draws it,
 * and its chip is drawn here as well, so a column the reader hid keeps its narrowing in sight.
 *
 * Use the short placeholder `Search issues` so it stays legible on a phone or beside
 * a priority's margin.
 */
export function IssueTableToolbar({
  defaultSorting,
  selection,
  stateKey,
  table,
  unclaimedUnchecked,
}: {
  /** The sort the table opens with (`useTableView`), which **Clear filters** reads an address
   *  that names none as; unset is Queue, every table's but one read in pages. */
  defaultSorting?: SortingState;
  /** The chip of the issues a link names, which the row draws first among its chips. */
  selection?: FilterChip;
  /** The prefix this table's view is written under (`useTableView`), which **Clear filters**
   *  rewrites; unset is the bare one the project page publishes. */
  stateKey?: string;
  table: Table<Item>;
  /** Why the Claimed by filter cannot tell which claims have lapsed, while it is asked to. */
  unclaimedUnchecked: "refilling" | "unreachable" | undefined;
}): ReactNode {
  const flags = useIssueFilters();
  const update = useAddressUpdate();
  const [openPanel, setOpenPanel] = useState<ToolbarPanel | undefined>(undefined);
  const { globalFilter: search, columnFilters: filters, grouping } = table.getState();
  const setSearch = table.setGlobalFilter;
  const setGrouping = table.setGrouping;
  const setExpanded = table.setExpanded;
  // Unclaimed is the Claimed by column's "Nobody or lapsed", which this table writes as
  // `?unclaimed=1` under its own prefix (`issues-table-model.ts`) - the parameter the Board's
  // control row writes too - so the flag is read from and written to that column, and a table drawn
  // under a prefix narrows itself rather than the page's bare address.
  const claim = table.getColumn("claim");
  const claimPicks = (claim?.getFilterValue() as string[] | undefined) ?? [];
  const unclaimed = claimPicks.includes(UNCLAIMED_FACET);
  const setUnclaimed = (on: boolean) => {
    const rest = claimPicks.filter((value) => value !== UNCLAIMED_FACET);
    const next = on ? [...rest, UNCLAIMED_FACET] : rest;
    claim?.setFilterValue(next.length === 0 ? undefined : next);
  };
  // The three flags the row's own trigger holds: Needs you and Unread, which are no column of
  // this table, and Unclaimed, the Claimed by column's "Nobody or lapsed" (above).
  const flagged = [
    { label: "Needs you", on: flags.needsYou, remove: () => flags.setNeedsYou(false) },
    { label: "Unread", on: flags.unread, remove: () => flags.setUnread(false) },
    { label: "Unclaimed", on: unclaimed, remove: () => setUnclaimed(false) },
  ].filter(({ on }) => on);
  // Every column filter that is on, a chip of the row whether its column is shown or hidden:
  // a column the reader hid with the columns menu keeps its filter, and its chip is then the one
  // place it shows. Three columns are the List's own. Status opens on the open statuses, which a
  // link leaves out and Clear filters goes back to, so that pick is no chip, and taking a Status
  // chip off goes back to it rather than asking for every closed issue in the project. Claimed
  // by's "Nobody or lapsed" is the Unclaimed flag's chip already, so the column's chip names its
  // other picks, and taking it off leaves that one on. Labels is the project's own `?label=`,
  // which the Board reads too (`useIssueFilters`), so one of its values is one chip under the
  // name both views give it, `Label: <value>`, rather than a second chip in other words for the
  // narrowing the Board already names.
  const columned = table.getAllLeafColumns().flatMap((column) => {
    const picks = columnFilterPicks(column.getFilterValue());
    if (column.id === "status") {
      return picks.length === 0 || isDefaultStatus(picks)
        ? []
        : [
            columnFilterChip(column, picks, () =>
              column.setFilterValue(defaultView.filters[0]?.value)
            ),
          ];
    }
    if (column.id === "claim") {
      const named = picks.filter((value) => value !== UNCLAIMED_FACET);
      return named.length === 0
        ? []
        : [
            columnFilterChip(column, named, () =>
              column.setFilterValue(unclaimed ? [UNCLAIMED_FACET] : undefined)
            ),
          ];
    }
    if (column.id === "labels") {
      return picks.map((value) => ({
        key: `label:${value}`,
        label: `Label: ${value}`,
        remove: () => {
          const kept = picks.filter((one) => one !== value);
          column.setFilterValue(kept.length === 0 ? undefined : kept);
        },
      }));
    }
    return picks.length === 0 ? [] : [columnFilterChip(column, picks)];
  });
  // Exactly the scope it has always had: the table's own filters and search, and the two flags
  // the write below takes out of the address. It is offered while one of those differs from the
  // view the table opens with, so the open statuses alone, which it goes back to, offer nothing.
  const ownFilters =
    filters.length === 1 && filters[0]?.id === "status" && isDefaultStatus(filters[0].value);
  const narrowed = !ownFilters || search !== "" || flags.needsYou || flags.unread;
  const chips: FilterChip[] = [
    ...(selection === undefined ? [] : [selection]),
    ...flagged,
    ...columned,
  ];
  const clearFilters = () =>
    update((current) => {
      const next = writeUrl(
        current,
        {
          ...readUrl(current, stateKey, defaultSorting),
          // Back to the view the table opens with, not to no filter at all: an empty status pick
          // asks the server for every closed issue in the project.
          filters: defaultView.filters,
          search: "",
          page: 0,
        },
        stateKey,
        defaultSorting
      );
      for (const flag of ["needs-you", "unread"]) next.delete(flag);
      return next;
    });
  return (
    <>
      <ControlRow
        chips={chips}
        clear={narrowed ? clearFilters : undefined}
        columns={{ columns: table.getAllLeafColumns() }}
        display={{
          label: "View",
          onOpenChange: (open) => setOpenPanel(open ? "view" : undefined),
          open: openPanel === "view",
          sections: [
            {
              id: "group",
              label: "Group by",
              onChange: (next) => {
                setGrouping(next ? [next] : []);
                setExpanded(true);
              },
              options: [
                { label: "Nothing", value: "" },
                ...table
                  .getAllLeafColumns()
                  .filter((column) => column.getCanGroup())
                  .map((column) => ({
                    label: String(column.columnDef.header),
                    value: column.id,
                  })),
              ],
              value: grouping[0] ?? "",
            },
          ],
        }}
        search={{
          label: "Search issues",
          onChange: (value) => setSearch(value),
          placeholder: "Search issues",
          value: search,
        }}
        size="toolbar"
        trigger={{
          children: () => (
            <>
              <IssueFlagChips size="compact" />
              <Chip onClick={() => setUnclaimed(!unclaimed)} selected={unclaimed} size="compact">
                Unclaimed
              </Chip>
            </>
          ),
          count: flagged.length + columned.length,
          label: "Filters",
          onOpenChange: (open) => setOpenPanel(open ? "flags" : undefined),
          open: openPanel === "flags",
          stacked: true,
        }}
      />
      <UnclaimedUnchecked reason={unclaimedUnchecked} />
    </>
  );
}

/**
 * The bar over the List's marked rows. While a table action is out (`busy`, which holds until
 * the list read again after its writes has drawn what they changed) every action is held rather
 * than disabled - each `StepButton`, and the Move to epic list through its `ariaDisabled` - so
 * the press that makes a control inert keeps the focus on it, and a confirm or a name dialog
 * hands the focus back to an opener that can take it. A held Move to epic opens no list and
 * stages no pick; a pick stages the epic, and Move, held until one is staged, writes it. The bar
 * and its steps take the List's compact size, as its control row does.
 *
 * Its groups, in this order: Count ("N selected" and "Select all N matching"), Start next, Move
 * (the epic list and its Move), Epic (Take out of epic, New epic from these) and Clear. "Select
 * all N matching" and Start next wait for every issue of the listing (`AllInContext`). A screen
 * too narrow for one line moves the last groups that do not fit to the next line whole, so every
 * action stays in sight and nothing scrolls sideways. Below `sm` the bar stands under the header;
 * from `sm` up it stands at the foot of the screen, where the List keeps room for its whole
 * height (`SelectionBar`'s `BAR_LINE`).
 */
export function IssueTableSelection({
  barRef,
  marked,
  returnFocus,
  table,
  epics,
  busy,
  unansweredEpic,
  startNext,
  moveTo,
  newEpic,
}: {
  /** The bar's own element while it is drawn (`SelectionBar`'s `barRef`), where the List arms the
   *  bar's hand-off for the press that answers a dialog the bar opened (`IssuesTable`). */
  barRef: RefObject<HTMLElement | null>;
  /** The rows of the selected issues the table draws now (`SelectionBar`'s `marked`), which the
   *  List reads from TanStack's own row selection. */
  marked: () => readonly Element[];
  /** Where the focus goes when the bar goes with it (`SelectionBar`), which the List names. */
  returnFocus: () => HTMLElement | null;
  table: Table<Item>;
  epics: readonly IssueSummary[];
  busy: boolean;
  unansweredEpic: string | undefined;
  startNext: (keys: readonly string[], confirmFirst?: boolean) => void;
  moveTo: (keys: readonly string[], epic: string | null) => void;
  /** How an epic is made of the selected issues; absent on a table that stands on no project,
   *  since an epic is created in one and a cross-project selection names none. */
  newEpic?: (keys: readonly string[]) => void;
}): ReactNode {
  const selectedKeys = table.getSelectedRowModel().flatRows.map((row) => row.original.issue.key);
  const allIn = useContext(AllInContext);
  const leafCount = table.getFilteredRowModel().rows.length;
  const setSelection = table.setRowSelection;
  /** The epic the reader has picked to move the selection into; no write has been sent yet. */
  const [epic, setEpic] = useState("");
  const [picking, setPicking] = useState(false);
  const epicTitles = new Map(epics.map((option) => [option.key, option.title]));
  return (
    // Over the list, not in it: selecting a row moves no row.
    <SelectionBar
      barRef={barRef}
      count={selectedKeys.length}
      countAction={
        allIn && selectedKeys.length < leafCount ? (
          <StepButton
            ariaDisabled={busy}
            onClick={() => table.toggleAllRowsSelected(true)}
            size="compact"
          >
            Select all {leafCount} matching
          </StepButton>
        ) : undefined
      }
      label="Selected issues"
      marked={marked}
      returnFocus={returnFocus}
      size="compact"
    >
      {/* A selection the reader cannot see all of — "Select all N matching" — is asked
          about first: Start next writes once per issue. */}
      <StepButton
        ariaDisabled={busy || !allIn}
        onClick={() =>
          startNext(selectedKeys, selectedKeys.length > table.getRowModel().rows.length)
        }
        size="compact"
      >
        Start next{allIn ? null : ` ${ISSUE_ROWS_WAIT}`}
      </StepButton>
      {/* Two steps, since a Move reparents every selected issue: the list stages an epic and
          Move commits it, so no press or key in the list writes anything. While a press is out
          the list is held as a `StepButton` is, and for the same reason: it opens on nothing,
          and a pick stages nothing. The list's trigger shortens to the bar's width, ending an
          epic's title in an ellipsis with the whole title as its title. */}
      <span className="flex min-w-0 max-w-full items-center gap-2">
        <MultiSelect
          ariaDisabled={busy}
          emptyMessage={epics.length === 0 ? "No epics yet." : "No epic matches that."}
          label="Move to epic"
          mode="single"
          onOpenChange={(next) => setPicking(next && !busy)}
          onPick={(picked) => {
            if (!busy) setEpic(picked);
          }}
          open={picking}
          optionLabel={(key) => epicTitles.get(key)}
          options={epics.map((option) => option.key)}
          searchLabel="Search epics"
          size="compact"
          triggerClassName={`min-w-0 max-w-60 rounded-control border text-left refused:opacity-40 ${borderDefault} ${surfaceBg}`}
          value={epic === "" ? undefined : epic}
        />
        <StepButton
          ariaDisabled={busy || epic === ""}
          onClick={() => {
            const into = epic;
            setEpic("");
            void moveTo(selectedKeys, into);
          }}
          size="compact"
        >
          Move
        </StepButton>
      </span>
      <span className="flex flex-wrap items-center gap-2">
        <StepButton
          ariaDisabled={busy}
          onClick={() => void moveTo(selectedKeys, null)}
          size="compact"
        >
          Take out of epic
        </StepButton>
        {newEpic === undefined ? null : (
          <StepButton
            ariaDisabled={busy || unansweredEpic !== undefined}
            onClick={() => void newEpic(selectedKeys)}
            size="compact"
          >
            New epic from these
          </StepButton>
        )}
      </span>
      <StepButton ariaDisabled={busy} onClick={() => setSelection({})} size="compact">
        Clear selection
      </StepButton>
    </SelectionBar>
  );
}
