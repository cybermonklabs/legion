import { DragHandle, IconButton } from "@legion/design/ui";
import type { ColumnDef } from "@tanstack/react-table";
import { createContext, type ReactNode, useContext, useEffect } from "react";
import { Link } from "react-router-dom";

import { StatusPill } from "../../components/list/status";
import { issueStatuses, statusText } from "../../lib/issue-status";
import { textMutedOnCanvas } from "../../theme/classes";
import {
  linkHoverText,
  linkText,
  textPrimaryOnCanvas,
  textSecondaryOnCanvas,
} from "../../theme/shell-classes";
import { columnDefs } from "../priorities/priority-table-model";
import { buildIssuePath } from "../refs/page-routes";
import { Piece } from "./PriorityIssueMilestones";
import {
  type DayWords,
  lineDay,
  nextAt,
  PRIORITY_ISSUE_WORDS,
  statePieces,
  stateRisk,
  summaryOf,
} from "./priority-issue-lines";
import {
  PRIORITY_ISSUE_COLUMNS,
  PRIORITY_ISSUE_COLUMNS_BY_ID,
  type PriorityIssueItem,
} from "./priority-issues-model";

export interface PriorityIssueRowActions {
  readonly canReorder: boolean;
  readonly canWrite: boolean;
  readonly compact: boolean;
  readonly days: DayWords;
  readonly onDragEnd: () => void;
  readonly onDragStart: (key: string) => void;
  readonly onMove: (item: PriorityIssueItem, by: -1 | 1) => void;
  readonly onOpen: (item: PriorityIssueItem) => void;
  readonly onSeen: (key: string) => void;
  readonly openKey: string | undefined;
}

export const PriorityIssueRowActionsContext = createContext<PriorityIssueRowActions | null>(null);

function useRowActions(): PriorityIssueRowActions {
  const actions = useContext(PriorityIssueRowActionsContext);
  if (actions === null) throw new Error("a cell of the priority issues table is drawn outside it");
  return actions;
}

export function OrderCell({ item }: { item: PriorityIssueItem }): ReactNode {
  const actions = useRowActions();
  const open = actions.openKey === item.issue.key;
  const name = `${item.order} ${item.issue.key} ${item.issue.title}`;
  return (
    <div className="flex items-center gap-1 any-pointer-coarse:flex-col any-pointer-coarse:items-start xl:any-pointer-coarse:gap-4">
      {actions.canWrite && actions.canReorder ? (
        <DragHandle
          label={`Move ${name}: drag it, or press the up and down arrows`}
          title={PRIORITY_ISSUE_WORDS.handle_title}
          onDragEnd={actions.onDragEnd}
          onDragStart={(event) => {
            event.dataTransfer.setData("text/plain", item.issue.key);
            event.dataTransfer.effectAllowed = "move";
            actions.onDragStart(item.issue.key);
          }}
          onKeyDown={(event) => {
            if (event.key !== "ArrowUp" && event.key !== "ArrowDown") return;
            event.preventDefault();
            actions.onMove(item, event.key === "ArrowUp" ? -1 : 1);
          }}
        >
          {item.order}
        </DragHandle>
      ) : (
        <span className={`font-semibold tabular-nums ${textSecondaryOnCanvas}`}>{item.order}</span>
      )}
      <span className="flex shrink-0">
        <IconButton
          aria-expanded={open}
          icon={open ? "triangle-down" : "triangle-right"}
          label={`${open ? "Fold" : "Show"} the milestones of ${name}`}
          onClick={() => actions.onOpen(item)}
        />
      </span>
    </div>
  );
}

function StateLine({ item }: { item: PriorityIssueItem }): ReactNode {
  return (
    <span className={`flex min-w-0 flex-wrap gap-x-2 gap-y-1 text-xs ${textSecondaryOnCanvas}`}>
      {statePieces(item.milestones).map((piece) => (
        <Piece key={piece.text} piece={piece} />
      ))}
    </span>
  );
}

function NextLine({ item }: { item: PriorityIssueItem }): ReactNode {
  const { days } = useRowActions();
  if (item.milestones.kind !== "read") return null;
  const summary = summaryOf(item.milestones.lines);
  const next = summary.next;
  if (next === undefined) {
    return summary.total === 0 ? null : (
      <span className={`text-xs ${textMutedOnCanvas}`}>{PRIORITY_ISSUE_WORDS.no_next}</span>
    );
  }
  return (
    <span className="block min-w-0 text-xs">
      <span className={`block break-words ${textPrimaryOnCanvas}`}>{next.name}</span>
      <span className={`block ${textSecondaryOnCanvas}`}>
        <Piece piece={lineDay(next, days)} />
      </span>
    </span>
  );
}

function TitleCell({ item }: { item: PriorityIssueItem }): ReactNode {
  const actions = useRowActions();
  const { onSeen } = actions;
  const { key, title } = item.issue;
  useEffect(() => onSeen(key), [key, onSeen]);
  const open = actions.openKey === key;
  return (
    <div className="min-w-0 space-y-1">
      <Link
        className={`flex w-full min-w-0 gap-2 ${linkText} ${linkHoverText}`}
        data-priority-issue-link
        to={buildIssuePath({ key, kind: "issue" })}
      >
        <span className="shrink-0 font-semibold">{key}</span>
        <span className={`min-w-0 flex-1 break-words ${textPrimaryOnCanvas}`}>{title}</span>
      </Link>
      {actions.compact ? (
        <div className="space-y-1">
          <StateLine item={item} />
          {open ? null : <NextLine item={item} />}
        </div>
      ) : null}
    </div>
  );
}

export const PRIORITY_ISSUE_COLUMN_DEFS: ColumnDef<PriorityIssueItem>[] =
  columnDefs<PriorityIssueItem>(
    PRIORITY_ISSUE_COLUMNS,
    {
      order: {
        accessorFn: (item) => item.place,
        cell: ({ row }) => <OrderCell item={row.original} />,
      },
      title: {
        accessorFn: (item) => item.issue.title,
        cell: ({ row }) => <TitleCell item={row.original} />,
      },
      state: {
        accessorFn: (item) => stateRisk(item.milestones),
        sortDescFirst: true,
        cell: ({ row }) => <StateLine item={row.original} />,
      },
      next: {
        accessorFn: (item) => nextAt(item.milestones),
        cell: ({ row }) => <NextLine item={row.original} />,
      },
      status: {
        accessorFn: (item) => (issueStatuses as readonly string[]).indexOf(item.issue.status),
        cell: ({ row }) => (
          <StatusPill status={row.original.issue.status}>
            {statusText(row.original.issue.status)}
          </StatusPill>
        ),
      },
      project: {
        accessorFn: (item) => item.project,
        cell: ({ row }) => (
          <span className={`block break-words ${textSecondaryOnCanvas}`}>
            {row.original.project}
          </span>
        ),
      },
    },
    PRIORITY_ISSUE_COLUMNS_BY_ID
  );
