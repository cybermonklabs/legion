import type { Row } from "@tanstack/react-table";
import { type ComponentPropsWithoutRef, type ReactNode, useContext, useRef, useState } from "react";
import { Link } from "react-router-dom";
import type { IssueSummary } from "../../api/types";
import { DataTableCells, DataTableGroupRow } from "../../components/DataTable";
import { heldPress } from "../../components/held-press";
import { MultiSelect } from "../../components/MultiSelect";
import { PanelTrigger } from "../../components/PanelTrigger";
import { useNestedPanels } from "../../components/useNestedPanels";
import {
  issueStatusScale,
  selectedCardBg,
  surfaceMutedHoverBg,
  textMutedOnCanvas,
} from "../../theme/classes";
import {
  borderDefault,
  focusVisibleRing,
  linkHoverText,
  linkText,
  surfaceBg,
  surfaceMutedBg,
  textMutedOnSurfaceMuted,
  textPrimaryOnCanvas,
} from "../../theme/shell-classes";
import { buildIssuePath } from "../refs/page-routes";
import { issueStatuses, statusLabel } from "./board-model";
import { AllInContext } from "./issues-table-columns";
import { columnFilterSpec, type Item } from "./issues-table-model";

export function IssueRow({
  busy,
  index,
  measure,
  moved,
  onStartNext,
  row,
  rowProps,
}: {
  busy: boolean;
  index: number;
  measure: (element: Element | null) => void;
  moved: ReadonlySet<string>;
  onStartNext: ((key: string) => void) | undefined;
  row: Row<Item>;
  rowProps?: Pick<
    ComponentPropsWithoutRef<"tr">,
    "onDragStart" | "onMouseDown" | "onTouchStart" | "style"
  >;
}): ReactNode {
  const { issue, queue } = row.original;
  const allIn = useContext(AllInContext);
  const changed = moved.has(issue.key);
  return (
    <tr
      aria-label={`${issue.key} ${issue.title}`}
      className={`group align-top outline-none focus-visible:ring-2 ${focusVisibleRing} ${changed ? selectedCardBg : ""}`}
      data-index={index}
      data-issue-group={row.getParentRow()?.id ?? "ungrouped"}
      data-issue-row={issue.key}
      data-moved={changed || undefined}
      ref={measure}
      tabIndex={-1}
      {...rowProps}
    >
      <DataTableCells
        cellClass={(cell) => (row.depth > 0 && cell.column.id === "select" ? "pl-6" : "")}
        highlight={changed ? selectedCardBg : undefined}
        row={row}
        trailing={
          onStartNext === undefined ? undefined : allIn && queue !== undefined && queue > 1 ? (
            <button
              className={`rounded-md border px-2 py-0.5 text-xs whitespace-nowrap opacity-0 group-hover:opacity-100 focus:opacity-100 ${borderDefault} ${surfaceBg}`}
              {...heldPress(busy, () => onStartNext(issue.key))}
              type="button"
            >
              Start next
            </button>
          ) : null
        }
      />
    </tr>
  );
}

export function GroupRow({
  busy,
  row,
  grouping,
  columns,
  epics,
  onRename,
  onMerge,
  onStartAll,
  continued,
  index,
  measure,
  shown,
  viewportWidth,
}: {
  busy: boolean;
  continued?: boolean;
  shown?: number;
  index: number;
  measure: (element: Element | null) => void;
  row: Row<Item>;
  grouping: string;
  columns: number;
  viewportWidth: number;
  epics: readonly IssueSummary[];
  onRename: (key: string) => void;
  onMerge?: (from: string, into: string, actions: Element | null) => void;
  onStartAll: (epic: string) => void;
}): ReactNode {
  const leaves = row.getLeafRows().filter((leaf) => !leaf.getIsGrouped());
  const value = String(row.groupingValue ?? "");
  const groupedBy = columnFilterSpec(grouping);
  const heading = groupedBy?.kind === "picks" && groupedBy.show ? groupedBy.show(value) : value;
  const here = shown ?? leaves.length;
  const count =
    here === leaves.length
      ? `${leaves.length} ${leaves.length === 1 ? "issue" : "issues"}`
      : `${here} of ${leaves.length} issues`;
  const epicKey = grouping === "epic" ? leaves[0]?.original.epicKey : undefined;
  const leafCounts = new Map<string, number>();
  let next = Number.POSITIVE_INFINITY;
  for (const leaf of leaves) {
    const { issue, queue } = leaf.original;
    leafCounts.set(issue.status, (leafCounts.get(issue.status) ?? 0) + 1);
    if (queue !== undefined && queue < next) next = queue;
  }
  const byStatus = issueStatuses
    .map((status) => [status, leafCounts.get(status) ?? 0] as const)
    .filter(([, count]) => count > 0);
  return (
    <DataTableGroupRow
      columns={columns}
      expanded={row.getIsExpanded()}
      heading={
        <>
          {epicKey === undefined ? heading : null}
          {continued ? (
            <span className={`font-normal ${textMutedOnSurfaceMuted}`}>(continued)</span>
          ) : null}
          <span className={`font-normal ${textMutedOnSurfaceMuted}`}>
            {count}
            {Number.isFinite(next) ? ` · next in queue #${next}` : ""}
          </span>
        </>
      }
      index={index}
      label={`${row.getIsExpanded() ? "Collapse" : "Expand"} ${heading}, ${count}${continued ? ", continued" : ""}`}
      measure={measure}
      onToggle={row.getToggleExpandedHandler()}
      slot={
        <>
          {epicKey === undefined ? null : (
            <Link
              className={`font-semibold ${linkText} ${linkHoverText}`}
              to={buildIssuePath({ key: epicKey, kind: "issue" })}
            >
              {heading}
            </Link>
          )}
          <span className="flex items-center gap-2">
            <span
              aria-hidden
              className={`flex h-2 w-32 overflow-hidden rounded-full ${surfaceMutedBg}`}
            >
              {byStatus.map(([status, count]) => (
                <span className={issueStatusScale[status]} key={status} style={{ flex: count }} />
              ))}
            </span>
            <span className={`text-xs ${textMutedOnSurfaceMuted}`}>
              {byStatus
                .map(([status, count]) => `${count} ${statusLabel(status).toLowerCase()}`)
                .join(" · ")}
            </span>
          </span>
          {epicKey === undefined ? null : (
            <EpicActions
              busy={busy}
              epicKey={epicKey}
              epics={epics}
              onMerge={
                onMerge === undefined
                  ? undefined
                  : (into, actions) => onMerge(epicKey, into, actions)
              }
              onRename={() => onRename(epicKey)}
              onStartAll={() => onStartAll(epicKey)}
            />
          )}
        </>
      }
      width={Math.max(180, viewportWidth - 20)}
    />
  );
}

function EpicActions({
  busy,
  epicKey,
  epics,
  onRename,
  onMerge,
  onStartAll,
}: {
  busy: boolean;
  epicKey: string;
  epics: readonly IssueSummary[];
  onRename: () => void;
  onMerge?: (into: string, actions: Element | null) => void;
  onStartAll: () => void;
}): ReactNode {
  const [target, setTarget] = useState("");
  const [open, setOpen] = useState(false);
  const innerPanel = useNestedPanels<"merge">(open);
  const actionsRef = useRef<HTMLSpanElement>(null);
  return (
    <span className="ml-auto" ref={actionsRef}>
      <PanelTrigger
        align="right"
        ariaDisabled={busy}
        label="Epic actions ▾"
        onOpenChange={setOpen}
        open={open}
        size="compact"
      >
        {(close) => {
          const others = epics.filter((epic) => epic.key !== epicKey);
          const titles = new Map(others.map((epic) => [epic.key, epic.title]));
          return (
            <>
              <button
                className={`rounded px-2 py-1 text-left ${surfaceMutedHoverBg}`}
                onClick={() => {
                  close();
                  onRename();
                }}
                type="button"
              >
                Rename
              </button>
              <button
                className={`rounded px-2 py-1 text-left ${surfaceMutedHoverBg}`}
                onClick={() => {
                  close();
                  onStartAll();
                }}
                type="button"
              >
                Start all its queued issues next
              </button>
              {onMerge === undefined ? null : (
                <>
                  {}
                  <div className={`px-2 py-1 text-xs ${textMutedOnCanvas}`}>
                    <span aria-hidden="true">Merge into another epic</span>
                    <MultiSelect
                      {...innerPanel("merge")}
                      emptyMessage={
                        others.length === 0
                          ? "No other epic to merge into."
                          : "No epic matches that."
                      }
                      label="Merge into another epic"
                      mode="single"
                      onPick={setTarget}
                      optionLabel={(key) => titles.get(key)}
                      options={others.map((epic) => epic.key)}
                      searchLabel="Search epics"
                      triggerClassName={`mt-1 block w-full rounded-md border px-1 py-1 text-left text-sm ${borderDefault} ${surfaceBg} ${textPrimaryOnCanvas}`}
                      value={target === "" ? undefined : target}
                    >
                      {target === "" ? "Choose an epic…" : undefined}
                    </MultiSelect>
                  </div>
                  <button
                    className={`mx-2 my-1 rounded border px-2 py-1 text-sm disabled:opacity-40 ${borderDefault} ${surfaceMutedHoverBg}`}
                    disabled={target === ""}
                    onClick={() => {
                      close();
                      onMerge(target, actionsRef.current);
                    }}
                    type="button"
                  >
                    Merge…
                  </button>
                  <span className={`px-2 py-1 text-xs ${textMutedOnCanvas}`}>
                    To split it, tick some of its issues and choose “New epic from these”.
                  </span>
                </>
              )}
            </>
          );
        }}
      </PanelTrigger>
    </span>
  );
}
