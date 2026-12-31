import { Chip } from "@legion/design/ui";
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
import { ColumnsMenu } from "../../components/ColumnsMenu";
import { CONTROL } from "../../components/control-names";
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

const SEGMENT_TYPE = "text-xs font-medium whitespace-nowrap";

const SEGMENT = `px-3 ${SEGMENT_TYPE}`;

const COUNT_SEGMENT = `px-2 ${SEGMENT_TYPE} md:px-3`;

const COUNT_SEGMENT_MIN = 24;

const STRIP_BOX = `rounded-lg border p-3 ${borderDefault}`;

const STRIP_COUNTS = `mb-2 flex h-7 items-center ${textSecondaryOnCanvas}`;

const STRIP_COUNTS_LINE = "min-w-0 truncate text-sm";

const STRIP_COUNT = `text-xl font-semibold tabular-nums ${textPrimaryOnCanvas}`;

const STRIP_BAR = `h-11 rounded-md md:h-7 touch-floor:h-11 ${surfaceMutedBg}`;

const STRIP_LEGEND = `mt-2 grid grid-cols-1 text-xs ${textSecondaryOnCanvas}`;

const STRIP_LEGEND_NAMES =
  "col-start-1 row-start-1 flex min-w-0 flex-wrap content-start gap-x-3 md:flex-nowrap";

function StripLegendName({ copy, status }: { copy?: boolean; status: IssueStatus }): ReactNode {
  const name = statusLabel(status);
  return (
    <li className="flex items-center gap-1 md:min-w-0">
      <span
        className={`size-3 shrink-0 rounded-xs border ${borderDefault} ${issueStatusScale[status]}`}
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

function StripLegendReserve(): ReactNode {
  return (
    <ul aria-hidden className={`invisible ${STRIP_LEGEND_NAMES}`}>
      {issueStatuses.map((status) => (
        <StripLegendName copy key={status} status={status} />
      ))}
    </ul>
  );
}

export const STRIP_TEST_ID = "issues-table-status";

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
        <span className={STRIP_COUNTS_LINE}>
          <span className="mr-4">
            <b className={STRIP_COUNT}>{queuedCount}</b> in Legion's queue
          </span>
          <span className="mr-4">
            <b className={STRIP_COUNT}>{runningCount}</b> running
          </span>
          <b className={STRIP_COUNT}>{epics.length}</b> {epicWord}
        </span>
      </p>
      {}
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
            // biome-ignore lint/plugin/native-control: a segment of a chart, as wide as its share of the issues
            <button
              aria-label={namesOverflow ? `${statusLabel(status)} ${count}` : undefined}
              className={`truncate text-left ${namesOverflow ? COUNT_SEGMENT : SEGMENT} ${issueStatusScale[status]} ${on ? "" : "opacity-30"}`}
              key={status}
              onClick={() =>
                statusColumn?.setFilterValue(
                  statusPicks.length === 1 && statusPicks[0] === status ? undefined : [status]
                )
              }
              title={`${statusLabel(status)}: ${count}`}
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
      {}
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

export function IssueTableStatusWaiting({
  failed,
  rowsIn,
  total,
}: {
  failed: boolean;
  rowsIn: number;
  total: number;
}): ReactNode {
  const counts = failed
    ? `${rowsIn} of ${total} issues in.`
    : `Loading the rest of the issues… ${rowsIn} of ${total} in.`;
  const waits = "Filters and sorts wait for every issue.";
  return (
    <div className={STRIP_BOX} data-testid={STRIP_TEST_ID}>
      <p aria-live={failed ? undefined : "polite"} className={STRIP_COUNTS} title={counts}>
        <span className={STRIP_COUNTS_LINE}>{counts}</span>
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

type ToolbarPanel = "flags" | "view";

export function IssueTableToolbar({
  defaultSorting,
  selection,
  stateKey,
  table,
  unclaimedUnchecked,
}: {
  defaultSorting?: SortingState;
  selection?: FilterChip;
  stateKey?: string;
  table: Table<Item>;
  unclaimedUnchecked: "refilling" | "unreachable" | undefined;
}): ReactNode {
  const flags = useIssueFilters();
  const update = useAddressUpdate();
  const [openPanel, setOpenPanel] = useState<ToolbarPanel | undefined>(undefined);
  const { globalFilter: search, columnFilters: filters, grouping } = table.getState();
  const setSearch = table.setGlobalFilter;
  const setGrouping = table.setGrouping;
  const setExpanded = table.setExpanded;
  const claim = table.getColumn("claim");
  const claimPicks = (claim?.getFilterValue() as string[] | undefined) ?? [];
  const unclaimed = claimPicks.includes(UNCLAIMED_FACET);
  const setUnclaimed = (on: boolean) => {
    const rest = claimPicks.filter((value) => value !== UNCLAIMED_FACET);
    const next = on ? [...rest, UNCLAIMED_FACET] : rest;
    claim?.setFilterValue(next.length === 0 ? undefined : next);
  };
  const flagged = [
    { label: "Needs you", on: flags.needsYou, remove: () => flags.setNeedsYou(false) },
    { label: "Unread", on: flags.unread, remove: () => flags.setUnread(false) },
    { label: "Unclaimed", on: unclaimed, remove: () => setUnclaimed(false) },
  ].filter(({ on }) => on);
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
        columns={{ columns: table.getAllLeafColumns(), Menu: ColumnsMenu }}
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
              <Chip
                data-control={CONTROL.chip}
                label="Unclaimed"
                onClick={() => setUnclaimed(!unclaimed)}
                selected={unclaimed}
                size="compact"
              />
            </>
          ),
          count: flagged.length + columned.length,
          onOpenChange: (open) => setOpenPanel(open ? "flags" : undefined),
          open: openPanel === "flags",
          stacked: true,
        }}
      />
      <UnclaimedUnchecked reason={unclaimedUnchecked} />
    </>
  );
}

export function IssueTableSelection({
  barRef,
  marked,
  returnFocus,
  table,
  epics,
  busy,
  unansweredEpic,
  unread,
  startNext,
  moveTo,
  newEpic,
}: {
  barRef: RefObject<HTMLElement | null>;
  marked: () => readonly Element[];
  returnFocus: () => HTMLElement | null;
  table: Table<Item>;
  epics: readonly IssueSummary[];
  busy: boolean;
  unansweredEpic: string | undefined;
  unread: string | undefined;
  startNext: (keys: readonly string[], confirmFirst?: boolean) => void;
  moveTo: (keys: readonly string[], epic: string | null) => void;
  newEpic?: (keys: readonly string[]) => void;
}): ReactNode {
  const selectedKeys = table.getSelectedRowModel().flatRows.map((row) => row.original.issue.key);
  const allIn = useContext(AllInContext);
  const leafCount = table.getFilteredRowModel().rows.length;
  const setSelection = table.setRowSelection;
  const [epic, setEpic] = useState("");
  const [picking, setPicking] = useState(false);
  const epicTitles = new Map(epics.map((option) => [option.key, option.title]));
  return (
    <SelectionBar
      barRef={barRef}
      count={selectedKeys.length}
      countAction={
        allIn && selectedKeys.length < leafCount
          ? {
              label: `Select all ${leafCount} matching`,
              pending: busy,
              run: () => table.toggleAllRowsSelected(true),
            }
          : undefined
      }
      label="Selected issues"
      marked={marked}
      returnFocus={returnFocus}
      size="compact"
    >
      {}
      <StepButton
        onClick={() =>
          startNext(selectedKeys, selectedKeys.length > table.getRowModel().rows.length)
        }
        pending={busy || (!allIn && unread === undefined)}
        refused={unread}
      >
        {allIn ? "Start next" : `Start next ${ISSUE_ROWS_WAIT}`}
      </StepButton>
      {}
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
          onClick={() => {
            const into = epic;
            setEpic("");
            void moveTo(selectedKeys, into);
          }}
          pending={busy}
          refused={!busy && epic === "" ? "Choose an epic first." : undefined}
        >
          Move
        </StepButton>
      </span>
      <span className="flex flex-wrap items-center gap-2">
        <StepButton onClick={() => void moveTo(selectedKeys, null)} pending={busy}>
          Take out of epic
        </StepButton>
        {newEpic === undefined ? null : (
          <StepButton
            onClick={() => void newEpic(selectedKeys)}
            pending={busy}
            refused={
              unansweredEpic === undefined
                ? undefined
                : `Dismiss the note about the epic “${unansweredEpic}” first.`
            }
          >
            New epic from these
          </StepButton>
        )}
      </span>
      <StepButton onClick={() => setSelection({})} pending={busy}>
        Clear selection
      </StepButton>
    </SelectionBar>
  );
}
