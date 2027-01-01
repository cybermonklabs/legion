import { Checkbox } from "@legion/design/ui";
import type { ColumnDef, FilterFn, RowData } from "@tanstack/react-table";
import { createContext, type ReactNode, useContext, useMemo } from "react";
import { Link } from "react-router-dom";
import type { UserState } from "../../api/types";
import { AttentionBadge } from "../../components/Badge";
import { Timestamp } from "../../components/list/age";
import { ClaimChip } from "../../components/list/holder";
import { LabelsGroup } from "../../components/list/labels";
import { PriorityControl } from "../../components/list/priority";
import { StatusPill } from "../../components/list/status";
import { rangeWords } from "../../components/RangeFilter";
import { TruncatedText } from "../../components/TruncatedText";
import type { LayoutColumns } from "../../components/table-layout";
import { issueNumber, issueProject } from "../../lib/issue-key";
import { compareTimestamps } from "../../lib/timestamps";
import { textMutedOnCanvas } from "../../theme/classes";
import {
  linkHoverText,
  linkText,
  textPrimaryOnCanvas,
  textSecondaryOnCanvas,
} from "../../theme/shell-classes";
import { issuePriority } from "../issue/issue-priority";
import { ProgressChips } from "../issue/ProgressChips";
import { UnreachableRouteMarker } from "../issue/RouteReach";
import { PriorityChip } from "../priorities/PriorityChip";
import { AgentName } from "../refs/AgentName";
import { buildIssuePath } from "../refs/page-routes";
import { referenceTriggerProps } from "../refs/reference-trigger";
import { type IssueStatus, issueStatuses, statusLabel } from "./board-model";
import { FACT_COLUMNS, type FactColumnId } from "./done-issues-columns";
import type { IssueListing } from "./issues-table-data";
import {
  COLUMN_MIN,
  COLUMNS,
  COMPACT_COLUMN_MIN,
  type ColumnId,
  createdAt,
  createdBy,
  ISSUE_TABLE_COLUMNS,
  type Item,
  matchesFilters,
} from "./issues-table-model";
import { issueIsUnread, UnreadDot } from "./UnreadDot";

declare module "@tanstack/react-table" {
  interface ColumnMeta<TData extends RowData, TValue> {
    show?: (value: string) => string;
    order?: readonly string[];
    always?: readonly string[];
    text?: boolean;
    range?: boolean;
    numeric?: boolean;
    wrap?: boolean;
    fillsByTouch?: boolean;
    value?: [TData, TValue];
  }
}

export const AllInContext = createContext(true);

function QueuePlace({ place }: { readonly place: number | undefined }): ReactNode {
  const allIn = useContext(AllInContext);
  return !allIn || place === undefined ? null : (
    <span className="font-semibold tabular-nums" title="Legion starts issues in this order">
      #{place}
    </span>
  );
}
const inFilter: FilterFn<Item> = (row, id, value: string | string[]) =>
  matchesFilters(row.original, [{ id, value }]);

const BOX_CELL =
  "flex any-pointer-coarse:h-11 any-pointer-coarse:items-center any-pointer-coarse:justify-center";

const renderings = (
  userState: UserState | undefined,
  onMark: (key: string) => void,
  wrapTitles: boolean,
  showTitleDetails: boolean
): Record<ColumnId, Partial<ColumnDef<Item>>> => ({
  select: {
    header: ({ table }) => (
      <span className={`${BOX_CELL} min-w-0 flex-1`}>
        <Checkbox
          checked={table.getIsAllPageRowsSelected()}
          label="Select every row on this page"
          labelHidden
          onCheckedChange={(checked) => table.toggleAllPageRowsSelected(checked)}
          pressSquare
        />
      </span>
    ),
    cell: ({ row }) => (
      <span className={BOX_CELL}>
        <Checkbox
          checked={row.getIsSelected()}
          label={`Select ${row.original.issue.key}`}
          labelHidden
          onCheckedChange={(checked) => {
            if (checked) onMark(row.id);
            row.toggleSelected(checked);
          }}
          pressSquare
        />
      </span>
    ),
    enableHiding: false,
  },
  priority: {
    header: "Priority",
    accessorFn: (item) => issuePriority(item.issue).level ?? undefined,
    sortUndefined: "last",
    sortDescFirst: false,
    cell: ({ row }) => (
      <PriorityControl
        disabled={row.original.issue.status === "done"}
        issueKey={row.original.issue.key}
        priority={issuePriority(row.original.issue)}
      />
    ),
  },
  queue: {
    header: "Queue",
    accessorFn: (item) => item.queue,
    sortUndefined: "last",
    sortDescFirst: false,
    cell: ({ getValue }) => <QueuePlace place={getValue<number | undefined>()} />,
  },
  key: {
    header: "Key",
    accessorFn: (item) => item.issue.key,
    sortingFn: (a, b) =>
      Number(issueNumber(a.original.issue.key)) - Number(issueNumber(b.original.issue.key)),
    cell: ({ row }) => {
      const key = row.original.issue.key;
      const number = issueNumber(key);
      return (
        <span className="flex flex-wrap items-center gap-1 font-semibold">
          <Link
            aria-label={key}
            className={`[overflow-wrap:anywhere] ${linkText} ${linkHoverText}`}
            to={buildIssuePath({ key, kind: "issue" })}
            {...referenceTriggerProps({ key, kind: "issue" })}
          >
            {issueProject(key)}
            {number === "" ? null : (
              <>
                -<wbr />
                {number}
              </>
            )}
          </Link>
          {issueIsUnread(row.original.issue, userState?.[key]?.last_read_seq ?? 0) ? (
            <UnreadDot />
          ) : null}
        </span>
      );
    },
  },
  title: {
    header: "Title",
    accessorFn: (item) => item.issue.title,
    cell: ({ row }) => (
      <div className="min-w-0 space-y-1">
        <Link
          aria-label={`${row.original.issue.key} ${row.original.issue.title}`}
          data-issue-link
          className={`flex w-full min-w-0 ${linkText} ${linkHoverText}`}
          to={buildIssuePath({ key: row.original.issue.key, kind: "issue" })}
          {...referenceTriggerProps({ key: row.original.issue.key, kind: "issue" })}
        >
          <span
            className={`${wrapTitles ? "line-clamp-8" : "line-clamp-2"} min-w-0 flex-1 break-words ${textPrimaryOnCanvas}`}
            title={wrapTitles ? row.original.issue.title : undefined}
          >
            {row.original.issue.title}
          </span>
        </Link>
        {showTitleDetails ? (
          <span className="flex flex-wrap items-center gap-1">
            {row.original.issue.open_asks > 0 ? (
              <AttentionBadge count={row.original.issue.open_asks} />
            ) : null}
            <ProgressChips progress={row.original.issue.progress} />
            <UnreachableRouteMarker issue={row.original.issue} />
            {row.original.issue.parent ? (
              <Link
                className={`text-xs ${linkText} ${linkHoverText}`}
                to={buildIssuePath({ key: row.original.issue.parent, kind: "issue" })}
                {...referenceTriggerProps({ key: row.original.issue.parent, kind: "issue" })}
              >
                {row.original.issue.parent}
              </Link>
            ) : null}
          </span>
        ) : null}
      </div>
    ),
  },
  status: {
    header: "Status",
    accessorFn: (item) => item.issue.status,
    sortingFn: (a, b) =>
      issueStatuses.indexOf(a.original.issue.status as IssueStatus) -
      issueStatuses.indexOf(b.original.issue.status as IssueStatus),
    cell: ({ getValue }) => {
      const status = getValue<IssueStatus>();
      const label = statusLabel(status);
      return (
        <span className="flex min-w-0 [&>span]:min-w-0 [&>span]:max-w-full">
          <StatusPill status={status}>
            <TruncatedText className="min-w-0" title={label}>
              {label}
            </TruncatedText>
          </StatusPill>
        </span>
      );
    },
  },
  closed: {
    header: "Closed",
    accessorFn: (item) => item.issue.closed_at ?? undefined,
    sortUndefined: "last",
    sortDescFirst: true,
    sortingFn: (a, b) =>
      compareTimestamps(a.original.issue.closed_at ?? "", b.original.issue.closed_at ?? ""),
    cell: ({ row }) => {
      const at = row.original.issue.closed_at;
      return at === null ? null : (
        <Timestamp at={at} className={`whitespace-nowrap text-xs ${textMutedOnCanvas}`} />
      );
    },
  },
  epic: {
    header: "Epic",
    accessorFn: (item) => item.epic,
    cell: ({ getValue }) => (
      <span className={`line-clamp-2 ${textSecondaryOnCanvas}`}>{getValue<string>()}</span>
    ),
  },
  assignee: {
    header: "Assignee",
    accessorFn: (item) => item.issue.assignee ?? "Unassigned",
    cell: ({ getValue }) => (
      <span className={`whitespace-nowrap ${textSecondaryOnCanvas}`}>{getValue<string>()}</span>
    ),
  },
  author: {
    header: "Created by",
    accessorFn: (item) => item.author,
    cell: ({ row }) => {
      const actor = createdBy(row.original.issue);
      return actor === null ? (
        <span className={textSecondaryOnCanvas}>Unknown</span>
      ) : (
        <AgentName actor={actor} />
      );
    },
  },
  labels: {
    header: "Labels",
    accessorFn: (item) => (item.issue.labels ?? []).join(", "),
    cell: ({ row }) => (
      <LabelsGroup className="flex min-w-0 flex-wrap gap-1" issue={row.original.issue} />
    ),
  },
  claim: {
    header: "Claimed by",
    accessorFn: (item) => item.claimedBy,
    cell: ({ row }) => (
      <ClaimChip
        claim={row.original.issue.claim}
        wraps={wrapTitles}
        liveness={row.original.issue.claim_liveness ?? undefined}
      />
    ),
  },
  asks: {
    header: "Open asks",
    accessorFn: (item) => item.issue.open_asks,
    sortDescFirst: true,
    cell: ({ getValue }) =>
      getValue<number>() === 0 ? null : <AttentionBadge count={getValue<number>()} />,
  },
  created: {
    header: "Created",
    accessorFn: (item) => createdAt(item.issue),
    sortUndefined: "last",
    sortingFn: (a, b) =>
      compareTimestamps(a.original.issue.created_at, b.original.issue.created_at),
    cell: ({ row }) => {
      const at = createdAt(row.original.issue);
      return at === undefined ? null : (
        <Timestamp at={at} className={`whitespace-nowrap text-xs ${textMutedOnCanvas}`} />
      );
    },
  },
  updated: {
    header: "Updated",
    accessorFn: (item) => item.issue.updated_at,
    sortingFn: (a, b) =>
      compareTimestamps(a.original.issue.updated_at, b.original.issue.updated_at),
    cell: ({ getValue }) => (
      <Timestamp
        at={getValue<string>()}
        className={`whitespace-nowrap text-xs ${textMutedOnCanvas}`}
      />
    ),
  },
});

export type ListingColumnId = "project" | "advances" | "moved" | FactColumnId;

export function listingColumns(listing: IssueListing, titled: boolean): ListingColumnId[] {
  const scoped = "advances" in listing;
  return [
    ...(scoped ? (["project"] as const) : []),
    ...(titled ? (["advances"] as const) : []),
    ...(scoped && listing.moved === true ? (["moved"] as const) : []),
  ];
}

type PriorityOf = (id: string) => { place: number | undefined; title: string | undefined };

const LISTING_COLUMNS: readonly {
  readonly id: ListingColumnId;
  readonly size: number;
  readonly min: number;
  readonly rendering: (priorityOf: PriorityOf) => Partial<ColumnDef<Item>>;
}[] = [
  {
    id: "project",
    size: 120,
    min: 96,
    rendering: () => ({
      header: "Project",
      accessorFn: (item) => issueProject(item.issue.key),
      cell: ({ getValue }) => (
        <span className={`whitespace-nowrap ${textSecondaryOnCanvas}`}>{getValue<string>()}</span>
      ),
    }),
  },
  {
    id: "advances",
    size: 200,
    min: 160,
    rendering: (priorityOf) => ({
      header: "Advances",
      accessorFn: (item) =>
        (item.issue.advances ?? []).map(({ id }) => priorityOf(id).title ?? id).join(", "),
      cell: ({ row }) => (
        <span className="flex flex-col gap-1">
          {(row.original.issue.advances ?? []).map(({ id, inherited }) => (
            <PriorityChip id={id} inherited={inherited} key={id} titled {...priorityOf(id)} />
          ))}
        </span>
      ),
    }),
  },
  {
    id: "moved",
    size: 220,
    min: 160,
    rendering: () => ({
      header: "Moved there",
      accessorFn: (item) => item.issue.moved_at ?? "",
      cell: ({ row }) => {
        const { moved_at: at, moved_by: by } = row.original.issue;
        return at === undefined ? null : (
          <span className="flex flex-wrap items-center gap-1">
            <Timestamp at={at} className={`whitespace-nowrap text-xs ${textMutedOnCanvas}`} />
            {by === undefined ? null : <AgentName actor={by} />}
          </span>
        );
      },
    }),
  },
  ...FACT_COLUMNS,
];

export type IssueTableColumnId = ColumnId | ListingColumnId;

export type IssueTableColumnWidth =
  | { readonly size: number; readonly min: number; readonly leaves?: number }
  | { readonly fit: true; readonly most?: number; readonly leaves?: number };

export type IssueTableWidths = Readonly<Partial<Record<IssueTableColumnId, IssueTableColumnWidth>>>;

export const ROW_ACTIONS_WIDTH = 104;

const ALWAYS_SHOWN: ColumnId = "select";

const layouts = new Map<string, LayoutColumns>();

export function issueTableLayout(
  columns: readonly ListingColumnId[],
  opens?: readonly IssueTableColumnId[],
  widths: IssueTableWidths = {},
  actions = ROW_ACTIONS_WIDTH,
  pins?: readonly IssueTableColumnId[]
): LayoutColumns {
  const name = `${columns.join(" ")}|${opens === undefined ? "*" : opens.join(" ")}|${JSON.stringify(widths)}|${actions}|${pins === undefined ? "*" : pins.join(" ")}`;
  const built = layouts.get(name);
  if (built !== undefined) return built;
  const listing = LISTING_COLUMNS.filter(({ id }) => columns.includes(id));
  const ids = [...ISSUE_TABLE_COLUMNS.ids, ...listing.map(({ id }) => id)];
  const shown = new Set<string>(opens);
  const named = Object.entries(widths).flatMap(([id, width]) =>
    width === undefined ? [] : [[id, width] as const]
  );
  const set = named.flatMap(([id, width]) => ("fit" in width ? [] : [[id, width] as const]));
  const fitted = named.flatMap(([id, width]) => ("fit" in width ? [[id, width] as const] : []));
  const yielding = named.flatMap(([id, { leaves }]) =>
    leaves === undefined ? [] : [[id, leaves] as const]
  );
  const wrapped = set.flatMap(([id, { leaves }]) => (leaves === undefined ? [] : [id]));
  const registryPins = ISSUE_TABLE_COLUMNS.pins;
  const layout: LayoutColumns = {
    ...ISSUE_TABLE_COLUMNS,
    ids,
    hiddenByDefault:
      opens === undefined
        ? {
            ...ISSUE_TABLE_COLUMNS.hiddenByDefault,
            ...Object.fromEntries(listing.map(({ id }) => [id, false])),
          }
        : Object.fromEntries(
            ids.filter((id) => id !== ALWAYS_SHOWN && !shown.has(id)).map((id) => [id, false])
          ),
    sizes: {
      ...ISSUE_TABLE_COLUMNS.sizes,
      ...Object.fromEntries(listing.map(({ id, size }) => [id, size])),
      ...Object.fromEntries(set.map(([id, { size }]) => [id, size])),
      ...Object.fromEntries(
        fitted.flatMap(([id, { most }]) => (most === undefined ? [] : [[id, most]]))
      ),
    },
    minimums: {
      ...ISSUE_TABLE_COLUMNS.minimums,
      ...Object.fromEntries(listing.map(({ id, min }) => [id, min])),
      ...Object.fromEntries(set.map(([id, { min }]) => [id, min])),
      ...Object.fromEntries(fitted.map(([id]) => [id, 0])),
    },
    fits: { ...ISSUE_TABLE_COLUMNS.fits, ...Object.fromEntries(fitted) },
    ...(yielding.length === 0 ? {} : { yields: Object.fromEntries(yielding) }),
    ...(wrapped.length === 0 ? {} : { wholeHeaders: wrapped }),
    ...(pins === undefined || registryPins === undefined
      ? {}
      : { pins: { ...registryPins, wide: { ...registryPins.wide, columns: pins } } }),
    ...(opens === undefined ? {} : { fills: "title", trailing: actions }),
  };
  layouts.set(name, layout);
  return layout;
}

export function useIssueTableColumns(
  userState: UserState | undefined,
  compact: boolean,
  onMark: (key: string) => void,
  layout: LayoutColumns,
  {
    cells,
    priorityTitles,
    wrapTitles = false,
    showTitleDetails = true,
  }: {
    readonly cells?: Readonly<Partial<Record<ColumnId, ColumnDef<Item>["cell"]>>>;
    readonly priorityTitles?: ReadonlyMap<string, string>;
    readonly wrapTitles?: boolean;
    readonly showTitleDetails?: boolean;
  }
): ColumnDef<Item>[] {
  return useMemo<ColumnDef<Item>[]>(() => {
    const rendering = renderings(userState, onMark, wrapTitles, showTitleDetails);
    const places = new Map([...(priorityTitles?.keys() ?? [])].map((id, at) => [id, at + 1]));
    const priorityOf: PriorityOf = (id) => ({
      place: places.get(id),
      title: priorityTitles?.get(id),
    });
    const registered = COLUMNS.filter(({ id }) => layout.ids.includes(id)).map(
      (column): ColumnDef<Item> => {
        const picks = column.filter?.kind === "picks" ? column.filter : undefined;
        const cell = cells?.[column.id];
        return {
          ...rendering[column.id],
          ...(cell === undefined ? {} : { cell }),
          id: column.id,
          size: column.size,
          minSize:
            (compact ? COMPACT_COLUMN_MIN[column.id] : undefined) ??
            layout.minimums?.[column.id] ??
            COLUMN_MIN[column.id],
          enableResizing: column.id !== "select",
          enableSorting: column.sortable !== false,
          enableColumnFilter: column.filter !== undefined,
          enableGrouping: picks?.group !== undefined,
          ...(picks?.group === undefined ? {} : { getGroupingValue: picks.group }),
          ...(column.filter === undefined
            ? {}
            : { filterFn: column.filter.kind === "text" ? "includesString" : inFilter }),
          meta: {
            ...(column.filter?.kind === "text" ? { text: true } : {}),
            ...(column.filter?.kind === "range" ? { range: true, show: rangeWords } : {}),
            ...(picks?.order === undefined ? {} : { order: picks.order }),
            ...(picks?.show === undefined ? {} : { show: picks.show }),
            ...(picks?.always === undefined ? {} : { always: picks.always }),
            ...(layout.wholeHeaders?.includes(column.id) === true ? { wrap: true } : {}),
            ...(column.id === "select" ? { fillsByTouch: true } : {}),
          },
        };
      }
    );
    const listing = LISTING_COLUMNS.filter(({ id }) => layout.ids.includes(id)).map(
      (column): ColumnDef<Item> => ({
        ...column.rendering(priorityOf),
        id: column.id,
        size: column.size,
        minSize: layout.minimums?.[column.id] ?? column.min,
        enableResizing: true,
        enableSorting: false,
        enableColumnFilter: false,
        enableGrouping: false,
      })
    );
    const after = registered.findIndex(({ id }) => id === "closed") + 1;
    return [...registered.slice(0, after), ...listing, ...registered.slice(after)];
  }, [userState, compact, onMark, layout, cells, priorityTitles, wrapTitles, showTitleDetails]);
}
