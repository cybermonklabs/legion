import { Link } from "@legion/design/forms";
import { type ColumnDef, flexRender, getCoreRowModel, useReactTable } from "@tanstack/react-table";
import { defaultRangeExtractor, useWindowVirtualizer } from "@tanstack/react-virtual";
import { useCallback, useLayoutEffect, useMemo, useRef, useState } from "react";
import type { PullCounts, PullRow } from "../../../../server/surfaces/pulls/contract";
import { type UnitSource, unitSource } from "./coverage";
import { pullKey } from "./page";
import {
  Attention,
  edgeTone,
  hasGitHubRecord,
  PullDecision,
  PullState,
  UnitCount,
  UtcTime,
  unitLabel,
} from "./parts";

/** The columns every list shows, before the unit columns. */
export const fixedColumns = ["identity", "attention"] as const;
/** The unit columns, in order; a unit whose source has no record in the selection is left out. */
export const listedUnits = [
  "reviews",
  "decisions",
  "attempts",
  "jobs",
] as const satisfies readonly (keyof PullCounts)[];

const tracks = [
  "@min-[40rem]:grid-cols-[minmax(0,1fr)_13.5rem]",
  "@min-[40rem]:grid-cols-[minmax(0,1fr)_13.5rem_4rem]",
  "@min-[40rem]:grid-cols-[minmax(0,1fr)_13.5rem_repeat(2,4rem)]",
  "@min-[40rem]:grid-cols-[minmax(0,1fr)_13.5rem_repeat(3,4rem)]",
  "@min-[40rem]:grid-cols-[minmax(0,1fr)_13.5rem_repeat(4,4rem)]",
] as const;
const rowLayout =
  "flex flex-wrap items-baseline gap-x-3 px-3 py-2 @min-[40rem]:grid @min-[40rem]:items-start @min-[40rem]:gap-x-2";
const rowMark = {
  active: "bg-surface-hover shadow-[inset_3px_0_0_var(--color-accent)]",
  danger: "shadow-[inset_3px_0_0_var(--color-danger)]",
  attention: "shadow-[inset_3px_0_0_var(--color-attention)]",
  none: "",
} as const;
const cellLayout: Record<string, string> = {
  identity: "basis-full mb-1 @min-[40rem]:mb-0",
  attention:
    "basis-full mb-1 has-[[data-quiet]]:hidden has-[[data-count=unknown]]:hidden @min-[40rem]:mb-0 @min-[40rem]:has-[[data-quiet]]:block @min-[40rem]:has-[[data-count=unknown]]:block",
};
const unitCell =
  "text-xs font-semibold whitespace-nowrap has-[[data-count=unknown]]:hidden @min-[40rem]:text-end @min-[40rem]:text-sm @min-[40rem]:has-[[data-count=unknown]]:block";
const headerCell = "text-start text-xs font-semibold whitespace-nowrap text-text-muted";

/**
 * `keep` names a row that stays rendered outside the visible range: the open pull request, or the
 * one just closed, so focus can return to its link. `absent` names the unit sources with no
 * record in the whole selection; their columns would read "Unknown" on every row.
 */
export function PullTable({
  rows,
  total,
  active,
  keep,
  absent,
  href,
  inspect,
}: {
  rows: PullRow[];
  total: number;
  active: string | undefined;
  keep: string | undefined;
  absent: ReadonlySet<UnitSource>;
  href: (pull: PullRow) => string;
  inspect: (pull: PullRow) => void;
}) {
  const units = useMemo(
    () => listedUnits.filter((unit) => !absent.has(unitSource[unit])),
    [absent]
  );
  const grid = tracks[units.length] ?? tracks[0];
  const body = useRef<HTMLTableSectionElement>(null);
  const [layout, setLayout] = useState({ scrollMargin: 0, estimate: 76 });
  const columns = useMemo<ColumnDef<PullRow>[]>(
    () => [
      {
        id: "identity",
        header: "Pull request",
        cell: ({ row: { original: pull, id } }) => {
          const recorded = hasGitHubRecord(pull);
          return (
            <>
              <Link
                id={`pulls-row-${id}`}
                href={href(pull)}
                aria-current={active === id ? "true" : undefined}
                aria-controls={active === id ? "pulls-inspector" : undefined}
                className="block font-semibold"
                onClick={(event) => {
                  const modified = event.metaKey || event.altKey || event.ctrlKey || event.shiftKey;
                  if (event.button !== 0 || modified) return;
                  event.preventDefault();
                  inspect(pull);
                }}
              >
                {recorded && <span>{pull.title ?? "Title unknown"} </span>}
                <span
                  className={recorded ? "block text-xs font-medium text-text-muted" : undefined}
                >
                  {pull.repo} #{pull.number}
                </span>
              </Link>
              <p className="mt-1 flex flex-wrap items-center gap-x-3 text-xs text-text-muted">
                {(recorded || pull.state !== "unknown") && <PullState state={pull.state} />}
                {!recorded && <span data-record="none">No GitHub record in the store</span>}
                {recorded && (pull.decision || !absent.has("reviews")) && (
                  <PullDecision pull={pull} />
                )}
                <span>{pull.issues.join(", ")}</span>
                {pull.updatedAt && (
                  <span>
                    Updated <UtcTime value={pull.updatedAt} />
                  </span>
                )}
              </p>
            </>
          );
        },
      },
      {
        id: "attention",
        header: "Found in this window",
        cell: ({ row: { original: pull } }) =>
          hasGitHubRecord(pull) ? <Attention pull={pull} absent={absent} /> : null,
      },
      ...units.map(
        (unit): ColumnDef<PullRow> => ({
          id: unit,
          header: unitLabel[unit],
          cell: ({ row: { original: pull } }) =>
            hasGitHubRecord(pull) ? (
              <>
                <span className="font-normal text-text-muted @min-[40rem]:hidden">
                  {unitLabel[unit]}{" "}
                </span>
                <UnitCount unit={unit} value={pull.counts[unit]} />
              </>
            ) : null,
        })
      ),
    ],
    [active, absent, href, inspect, units]
  );
  const table = useReactTable({
    data: rows,
    columns,
    getCoreRowModel: getCoreRowModel(),
    getRowId: pullKey,
    manualSorting: true,
    manualFiltering: true,
  });
  const visible = table.getRowModel().rows;
  const keptIndex = useMemo(() => visible.findIndex((row) => row.id === keep), [visible, keep]);
  const virtualizer = useWindowVirtualizer({
    count: visible.length,
    getItemKey: useCallback((index: number) => visible[index]?.id ?? index, [visible]),
    estimateSize: () => layout.estimate,
    overscan: 6,
    scrollMargin: layout.scrollMargin,
    rangeExtractor: useCallback(
      (range: Parameters<typeof defaultRangeExtractor>[0]) => {
        const indices = defaultRangeExtractor(range);
        if (keptIndex >= 0 && !indices.includes(keptIndex)) {
          indices.push(keptIndex);
          indices.sort((a, b) => a - b);
        }
        return indices;
      },
      [keptIndex]
    ),
  });

  useLayoutEffect(() => {
    const element = body.current;
    if (!element) return;
    const measure = () =>
      setLayout({
        scrollMargin: element.getBoundingClientRect().top + window.scrollY,
        estimate: Number(getComputedStyle(element).getPropertyValue("--pulls-row-estimate")) || 76,
      });
    measure();
    const observer = new ResizeObserver(measure);
    observer.observe(document.body);
    const main = element.closest("main");
    if (main) observer.observe(main);
    return () => observer.disconnect();
  }, []);

  return (
    <table
      className="block w-full rounded-lg border border-border bg-surface [--pulls-row-estimate:150] @min-[40rem]:[--pulls-row-estimate:76]"
      aria-label="Pull requests"
      aria-rowcount={total + 1}
    >
      <thead className="block sr-only @min-[40rem]:not-sr-only @min-[40rem]:rounded-t-lg @min-[40rem]:border-b @min-[40rem]:border-border @min-[40rem]:bg-surface-hover">
        {table.getHeaderGroups().map((group) => (
          <tr key={group.id} aria-rowindex={1} className={`${rowLayout} ${grid}`}>
            {group.headers.map((header) => (
              <th
                key={header.id}
                scope="col"
                data-column={header.column.id}
                className={
                  cellLayout[header.column.id] === undefined
                    ? `${headerCell} @min-[40rem]:text-end`
                    : headerCell
                }
              >
                {flexRender(header.column.columnDef.header, header.getContext())}
              </th>
            ))}
          </tr>
        ))}
      </thead>
      <tbody className="relative block" ref={body} style={{ height: virtualizer.getTotalSize() }}>
        {virtualizer.getVirtualItems().map((item) => {
          const row = visible[item.index];
          if (!row) return null;
          const pull = row.original;
          const attention = edgeTone(pull);
          return (
            <tr
              key={row.id}
              data-index={item.index}
              data-pull={row.id}
              data-active={row.id === active || undefined}
              data-attention={attention}
              aria-rowindex={item.index + 2}
              ref={virtualizer.measureElement}
              className={`${rowLayout} ${grid} absolute inset-x-0 top-0 border-b border-border last:border-b-0 ${rowMark[row.id === active ? "active" : (attention ?? "none")]}`}
              style={{ transform: `translateY(${item.start - layout.scrollMargin}px)` }}
            >
              {row.getVisibleCells().map((cell) => (
                <td
                  key={cell.id}
                  data-column={cell.column.id}
                  className={`block min-w-0 empty:hidden @min-[40rem]:empty:block ${cellLayout[cell.column.id] ?? unitCell}`}
                >
                  {flexRender(cell.column.columnDef.cell, cell.getContext())}
                </td>
              ))}
            </tr>
          );
        })}
      </tbody>
    </table>
  );
}
