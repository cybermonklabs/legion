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
import { Chip } from "../../components/Chip";
import {
  columnFilterChip,
  columnFilterPicks,
  type FilterChip,
} from "../../components/filter-chips";
import { ControlRow } from "../../components/list/ControlRow";
import { MultiSelect } from "../../components/MultiSelect";
import { SelectionBar } from "../../components/SelectionBar";
import { StepButton } from "../../components/StepButton";
import { useAddressUpdate } from "../../lib/page-address";
import { issueStatusScale } from "../../theme/classes";
import {
  borderDefault,
  surfaceBg,
  surfaceMutedBg,
  textPrimaryOnCanvas,
  textSecondaryOnCanvas,
} from "../../theme/shell-classes";
import { type IssueStatus, issueStatuses, statusLabel } from "./board-model";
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
const SEGMENT_TYPE = "text-xs font-medium whitespace-nowrap";

/** What sets a status segment's width with its name, which the bar's hidden copy of its segments
 *  draws them with too (`IssueTableStatus`), so the copy is as wide as the segments it stands
 *  for. */
const SEGMENT = `px-3 ${SEGMENT_TYPE}`;

/** The padding and type of a segment that draws its count alone, with the names in the legend
 *  under the bar (`IssueTableStatus`): on a phone the padding its count needs, and from `md` up a
 *  named segment's. */
const COUNT_SEGMENT = `px-2 ${SEGMENT_TYPE} md:px-3`;

/** How narrow a segment that draws its count alone may be: 24 px, WCAG 2.5.8's least target
 *  width, in place of the 44 px floor `styles.css` gives buttons below 1280 px where a pointer
 *  of the device is coarse, so the nine statuses need 216 px of the bar for each to keep a
 *  segment. Its height keeps that floor where it applies. Set as an inline style, since the floor
 *  stands in no cascade layer and outranks every utility class; from `md` up each count with its
 *  padding is wider anyway. */
const COUNT_SEGMENT_MIN = 24;

/** The status strip's box. It draws three lines, each of a height of its own that nothing the
 *  strip counts changes, so the strip a table draws once every issue is in (`IssueTableStatus`)
 *  and the one it draws while the rest of them loads (`IssueTableStatusWaiting`) are one height,
 *  and the rows under the strip stay where they first stood when the counts land. */
const STRIP_BOX = `rounded-xl border p-3 ${borderDefault}`;

/** The Counts line: 28 px, a count's own line, and one line that never wraps; text wider than
 *  it ends in an ellipsis, with the whole text in its title. */
const STRIP_COUNTS = `mb-2 h-7 truncate text-sm leading-7 ${textSecondaryOnCanvas}`;

/** A count on the Counts line, whose line box is no taller than its own glyphs, so the line keeps
 *  the 28 px it sets for itself whatever the count. */
const STRIP_COUNT = `text-lg leading-none tabular-nums ${textPrimaryOnCanvas}`;

/** The status bar's line: one row of segments that never wraps, 44 px where a segment is - below
 *  `md`, and below 1280 px where a pointer of the device is coarse (the floor of `styles.css`) -
 *  and 28 px from `md` up elsewhere. */
const STRIP_BAR = `h-11 rounded-md md:h-7 touch-floor:h-11 ${surfaceMutedBg}`;

/** The legend's lines, under the bar, kept whether or not the bar draws the names itself: below
 *  `md`, as many lines of 16 px as every status's name takes, wrapped whole, at the box's width,
 *  so a phone, where no name has a tooltip, draws each name whole however narrow it is; from `md`
 *  up one line of 16 px that never wraps. No height is set on it: its height is that of the copy
 *  of every status's name (`StripLegendReserve`), which stands in the one cell of its grid under
 *  what the legend draws. */
const STRIP_LEGEND = `mt-2 grid grid-cols-1 text-xs leading-4 ${textSecondaryOnCanvas}`;

/** How the legend lays out its names, and its copy of every status's name too, in the legend's
 *  one cell: wrapped whole below `md`, and from `md` up on one line, each name ending in an
 *  ellipsis where the box is narrower than them all. The lines it draws are packed at the cell's
 *  top (`content-start`), 16 px apart, where the copy's lines make the cell taller than they are:
 *  a stretched wrap would share the spare height out between them. */
const STRIP_LEGEND_NAMES =
  "col-start-1 row-start-1 flex min-w-0 flex-wrap content-start gap-x-3 md:flex-nowrap";

/** One status's name in the legend, beside a swatch of its status's colour. The legend's copy of
 *  every status's name (`StripLegendReserve`) draws the same, with the name as generated text,
 *  which keeps a second of each name out of the page's text and out of every label. */
function StripLegendName({ copy, status }: { copy?: boolean; status: IssueStatus }): ReactNode {
  const name = statusLabel(status);
  return (
    <li className="flex items-center gap-1 md:min-w-0">
      <span
        className={`size-3 shrink-0 rounded-sm border ${borderDefault} ${issueStatusScale[status]}`}
      />
      {copy === true ? (
        <span
          className="whitespace-nowrap before:content-[attr(data-legend-name)] md:truncate"
          data-legend-name={name}
        />
      ) : (
        <span className="whitespace-nowrap md:truncate">{name}</span>
      )}
    </li>
  );
}

/** The legend's copy of every status's name, laid out as the legend lays out its own and never
 *  drawn, which sets the legend's height. The names the legend draws are some of these, in the
 *  same order and at the same widths, so they never take more lines than the copy does: the strip
 *  is one height whether the bar draws the names or the legend does, whichever statuses it counts
 *  (nine at most), and while the rest of the issues loads, so nothing under it moves when the
 *  legend fills. */
function StripLegendReserve(): ReactNode {
  return (
    <ul aria-hidden className={`invisible ${STRIP_LEGEND_NAMES}`}>
      {issueStatuses.map((status) => (
        <StripLegendName copy key={status} status={status} />
      ))}
    </ul>
  );
}

/** The test id both forms of the strip carry, so a test reads the one box in each. */
export const STRIP_TEST_ID = "issues-table-status";

/**
 * The table's counts and its status bar. Its groups, in this order, each on a line of its own and
 * each of a height that nothing the strip counts changes (`STRIP_BOX`): Counts (in Legion's
 * queue, running, epics), on one line that ends in an ellipsis where it is wider than the box;
 * Statuses (the status bar); and Legend.
 * The bar has one button per status that has issues - at most the nine statuses, never more -
 * each as wide as its share of the issues, on one row that never wraps. Each segment draws its
 * status's name and its count where the segments with their names fit the bar, and else its count
 * alone, at least 24 px wide (`COUNT_SEGMENT_MIN`), with the names in the legend under the bar; a
 * count or a name still wider than its segment ends in an ellipsis inside it. Every segment keeps
 * its status's name and its count as its tooltip, and as its accessible name where it draws its
 * count alone, so every status stays in sight and named and nothing scrolls sideways. The legend
 * wraps its names whole below `md`, on as many lines as every status's name takes at the box's
 * width, and keeps one line from `md` up, whose names end in an ellipsis where the box is
 * narrower than them all; its lines stand under the bar whether or not it draws them, so the
 * strip is one height whichever the bar draws and whatever it counts.
 */
export function IssueTableStatus({
  table,
  items,
  epics,
}: {
  table: Table<Item>;
  items: readonly Item[];
  epics: readonly IssueSummary[];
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
    if (bar === null || names === null) return;
    const measure = () =>
      setNamesOverflow(names.getBoundingClientRect().width > bar.getBoundingClientRect().width);
    measure();
    if (typeof ResizeObserver === "undefined") return;
    const sizes = new ResizeObserver(() => flushSync(measure));
    sizes.observe(bar);
    sizes.observe(names);
    return () => sizes.disconnect();
  }, []);
  const epicWord = epics.length === 1 ? "epic" : "epics";
  return (
    <div className={STRIP_BOX} data-testid={STRIP_TEST_ID}>
      <p
        className={STRIP_COUNTS}
        title={`${queuedCount} in Legion's queue, ${runningCount} running, ${epics.length} ${epicWord}`}
      >
        <span className="mr-5">
          <b className={STRIP_COUNT}>{queuedCount}</b> in Legion's queue
        </span>
        <span className="mr-5">
          <b className={STRIP_COUNT}>{runningCount}</b> running
        </span>
        <span>
          <b className={STRIP_COUNT}>{epics.length}</b> {epicWord}
        </span>
      </p>
      {/* The copy the bar is measured against: the segments with their names, each at its
          natural width, in a strip that takes no height, is not drawn and clips them, so the
          page grows no wider. It stands before the bar, so nothing a reader reads under the bar
          holds it. */}
      <div aria-hidden className="invisible h-0 overflow-hidden">
        <div className="flex w-max" ref={namesRef}>
          {shown.map((status) => (
            <span className={SEGMENT} key={status}>
              {statusLabel(status)} {statusCounts.get(status)}
            </span>
          ))}
        </div>
      </div>
      <fieldset
        aria-label="Issues by status"
        className={`flex min-w-0 border-0 p-0 ${STRIP_BAR}`}
        ref={barRef}
      >
        {shown.map((status) => {
          const count = statusCounts.get(status) ?? 0;
          const on = statusPicks.length === 0 || statusPicks.includes(status);
          return (
            <button
              // A count alone is named by its status, as its segment is with the name drawn.
              aria-label={namesOverflow ? `${statusLabel(status)} ${count}` : undefined}
              className={`truncate text-left ${namesOverflow ? COUNT_SEGMENT : SEGMENT} ${issueStatusScale[status]} ${on ? "" : "opacity-30"}`}
              key={status}
              onClick={() =>
                statusColumn?.setFilterValue(
                  statusPicks.length === 1 && statusPicks[0] === status ? undefined : [status]
                )
              }
              title={`${statusLabel(status)}: ${count}`}
              // Each status takes width in proportion to its count, so the bar spans the box
              // and reads as shares. Where the names do not fit, each segment draws its count
              // alone and may be as narrow as 24 px (`COUNT_SEGMENT_MIN`), so every status keeps
              // a segment on the bar's one row.
              style={{ flexGrow: count, minWidth: namesOverflow ? COUNT_SEGMENT_MIN : undefined }}
              type="button"
            >
              {namesOverflow ? (
                count
              ) : (
                <>
                  {statusLabel(status)} {count}
                </>
              )}
            </button>
          );
        })}
      </fieldset>
      {/* The names the segments no longer draw, in the bar's order, each beside a swatch of its
          status's colour, over the copy of every status's name that keeps their lines. Each
          segment keeps its name as its accessible name and its tooltip, so the legend is for the
          eye alone. */}
      <div className={STRIP_LEGEND}>
        <StripLegendReserve />
        <ul aria-hidden className={STRIP_LEGEND_NAMES}>
          {namesOverflow
            ? shown.map((status) => <StripLegendName key={status} status={status} />)
            : null}
        </ul>
      </div>
    </div>
  );
}

/**
 * The status strip while the rest of a table's issues loads (`IssuesTable`'s `loadingRest`): the
 * box and the three lines `IssueTableStatus` draws once every issue is in, at its heights, so the
 * rows under it stay where they first stood when the counts land. Nothing in it counts the rows
 * that are in, since they are not every issue: the Counts line says how many of them are in, the
 * bar's line is the bar's empty track, and the legend's lines say what waits for the rest. After
 * a whole read that failed, the alert above it says so, with Retry, and the Counts line says how
 * many issues are in.
 */
export function IssueTableStatusWaiting({
  failed,
  rowsIn,
  total,
}: {
  /** Whether the whole read failed, once the client's own retries of it are spent. */
  failed: boolean;
  /** How many of the listing's issues are in: the first page's. */
  rowsIn: number;
  /** How many issues the listing holds, as the first page counts them. */
  total: number;
}): ReactNode {
  const counts = failed
    ? `${rowsIn} of ${total} issues in.`
    : `Loading the rest of the issues… ${rowsIn} of ${total} in.`;
  const waits = "Filters and sorts wait for every issue.";
  return (
    <div className={STRIP_BOX} data-testid={STRIP_TEST_ID}>
      <p aria-live={failed ? undefined : "polite"} className={STRIP_COUNTS} title={counts}>
        {counts}
      </p>
      <div aria-hidden className={STRIP_BAR} />
      <div className={STRIP_LEGEND}>
        <StripLegendReserve />
        <p className="col-start-1 row-start-1 min-w-0 truncate" title={waits}>
          {waits}
        </p>
      </div>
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
          triggerClassName={`min-w-0 max-w-60 rounded-lg border text-left refused:opacity-40 ${borderDefault} ${surfaceBg}`}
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
