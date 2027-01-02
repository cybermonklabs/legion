import type { Column, Table } from "@tanstack/react-table";
import {
  type ReactNode,
  type RefObject,
  useContext,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { flushSync } from "react-dom";
import { ColumnsMenu } from "../../components/ColumnsMenu";
import type { RemoveField } from "../../components/field-menu";
import { columnFilterPicks } from "../../components/filter-chips";
import { ControlRow } from "../../components/list/ControlRow";
import { SelectionBar } from "../../components/SelectionBar";
import { StepButton } from "../../components/StepButton";
import { type IssueStatus, issueStatuses, statusLabel } from "../../lib/issue-status";
import { useAddressUpdate } from "../../lib/page-address";
import { issueStatusScale } from "../../theme/classes";
import {
  borderDefault,
  surfaceMutedBg,
  textPrimaryOnCanvas,
  textSecondaryOnCanvas,
} from "../../theme/shell-classes";
import { flagField, UnclaimedUnchecked } from "./IssueFlags";
import { useIssueFilters } from "./issue-filters";
import { AllInContext } from "./issues-table-columns";
import {
  defaultView,
  ISSUE_ROWS_WAIT,
  type Item,
  isDefaultStatus,
  runningIssueStatuses,
  UNCLAIMED_FACET,
} from "./issues-table-model";
import { type IssuesAddress, issuesGrammar } from "./issues-table-view";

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
}: {
  table: Table<Item>;
  items: readonly Item[];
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
  return (
    <div className={STRIP_BOX} data-testid={STRIP_TEST_ID}>
      <p
        className={STRIP_COUNTS}
        title={`${queuedCount} in Legion's queue, ${runningCount} running`}
      >
        <span className={STRIP_COUNTS_LINE}>
          <span className="mr-4">
            <b className={STRIP_COUNT}>{queuedCount}</b> in Legion's queue
          </span>
          <b className={STRIP_COUNT}>{runningCount}</b> running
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

type ToolbarPanel = "filter" | "view";

export function IssueTableToolbar({
  address,
  selection,
  table,
  unclaimedUnchecked,
}: {
  address: IssuesAddress;
  selection?: RemoveField;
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
  const columnRow = (
    column: Column<Item, unknown>,
    picks: readonly string[],
    remove = () => column.setFilterValue(undefined)
  ): RemoveField => {
    const header = String(column.columnDef.header);
    const show = column.columnDef.meta?.show ?? ((value: string) => value);
    const words = picks.map(show).join(", ");
    return {
      id: `column:${column.id}`,
      kind: "remove",
      label: header,
      name: `Remove ${header}: ${words} filter`,
      onRemove: remove,
      value: words,
    };
  };
  const columned = table.getAllLeafColumns().flatMap((column): RemoveField[] => {
    const picks = columnFilterPicks(column.getFilterValue());
    if (column.id === "status") {
      return picks.length === 0 || isDefaultStatus(picks)
        ? []
        : [columnRow(column, picks, () => column.setFilterValue(defaultView.filters[0]?.value))];
    }
    if (column.id === "claim") {
      const named = picks.filter((value) => value !== UNCLAIMED_FACET);
      return named.length === 0
        ? []
        : [
            columnRow(column, named, () =>
              column.setFilterValue(unclaimed ? [UNCLAIMED_FACET] : undefined)
            ),
          ];
    }
    if (column.id === "labels") {
      return picks.map((value) => ({
        id: `label:${value}`,
        kind: "remove",
        label: "Label",
        name: `Remove Label: ${value} filter`,
        onRemove: () => {
          const kept = picks.filter((one) => one !== value);
          column.setFilterValue(kept.length === 0 ? undefined : kept);
        },
        value,
      }));
    }
    return picks.length === 0 ? [] : [columnRow(column, picks)];
  });
  const ownFilters = address.view === "done" ? [] : defaultView.filters;
  const narrowed =
    filters.length !== ownFilters.length ||
    filters.some(({ id, value }) => id !== "status" || !isDefaultStatus(value)) ||
    search !== "" ||
    flags.needsYou ||
    flags.unread;
  const clearFilters = () =>
    update((current) => {
      const grammar = issuesGrammar(address);
      const next = grammar.write(current, {
        ...grammar.read(current),
        filters: ownFilters,
        search: "",
        page: 0,
      });
      for (const flag of ["needs-you", "unread"]) next.delete(flag);
      return next;
    });
  return (
    <>
      <ControlRow
        clear={narrowed ? clearFilters : undefined}
        columns={{ columns: table.getAllLeafColumns(), Menu: ColumnsMenu }}
        display={{
          label: "View",
          layout: "fields",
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
        filter={{
          count:
            Number(flags.needsYou) + Number(flags.unread) + Number(unclaimed) + columned.length,
          fields: () => [
            ...(selection === undefined ? [] : [selection]),
            ...columned,
            flagField("needs-you", "Needs you", flags.needsYou, flags.setNeedsYou),
            flagField("unread", "Unread", flags.unread, flags.setUnread),
            flagField("unclaimed", "Unclaimed", unclaimed, setUnclaimed),
          ],
          onOpenChange: (open) => setOpenPanel(open ? "filter" : undefined),
          open: openPanel === "filter",
        }}
        size="toolbar"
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
  busy,
  starting,
  unread,
  startNext,
}: {
  barRef: RefObject<HTMLElement | null>;
  marked: () => readonly Element[];
  returnFocus: () => HTMLElement | null;
  table: Table<Item>;
  busy: boolean;
  starting: string | null | undefined;
  unread: string | undefined;
  startNext: (keys: readonly string[], confirmFirst?: boolean) => void;
}): ReactNode {
  const selectedKeys = table.getSelectedRowModel().flatRows.map((row) => row.original.issue.key);
  const allIn = useContext(AllInContext);
  const leafCount = table.getFilteredRowModel().rows.length;
  const setSelection = table.setRowSelection;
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
      <StepButton
        onClick={() =>
          startNext(selectedKeys, selectedKeys.length > table.getRowModel().rows.length)
        }
        pending={busy || (!allIn && unread === undefined)}
        refused={unread}
      >
        {starting === null
          ? "Starting next…"
          : allIn
            ? "Start next"
            : `Start next ${ISSUE_ROWS_WAIT}`}
      </StepButton>
      <StepButton onClick={() => setSelection({})} pending={busy}>
        Clear selection
      </StepButton>
    </SelectionBar>
  );
}
