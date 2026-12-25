import { type ColumnDef, flexRender, getCoreRowModel, useReactTable } from "@tanstack/react-table";
import { defaultRangeExtractor, useWindowVirtualizer } from "@tanstack/react-virtual";
import { type CSSProperties, useCallback, useLayoutEffect, useMemo, useRef, useState } from "react";
import type { PullCounts, PullRow } from "../../../../server/surfaces/pulls/contract";
import { type UnitSource, unitSource } from "./coverage";
import { pullKey } from "./page";
import { Attention, countText, PullDecision, PullState, UtcTime, unitLabel } from "./parts";

const listedUnits = [
  "reviews",
  "decisions",
  "attempts",
  "jobs",
] as const satisfies readonly (keyof PullCounts)[];

/**
 * `keep` names a row that stays rendered outside the visible range: the open pull request, or the
 * one just closed, so focus can return to its button. `absent` names the unit sources with no
 * record in the whole selection; their columns would read "Unknown" on every row.
 */
export function PullTable({
  rows,
  total,
  active,
  keep,
  absent,
  inspect,
}: {
  rows: PullRow[];
  total: number;
  active: string | undefined;
  keep: string | undefined;
  absent: ReadonlySet<UnitSource>;
  inspect: (pull: PullRow) => void;
}) {
  const units = useMemo(
    () => listedUnits.filter((unit) => !absent.has(unitSource[unit])),
    [absent]
  );
  const body = useRef<HTMLTableSectionElement>(null);
  const [layout, setLayout] = useState({ scrollMargin: 0, estimate: 76 });
  const columns = useMemo<ColumnDef<PullRow>[]>(
    () => [
      {
        id: "identity",
        header: "Pull request",
        cell: ({ row: { original: pull, id } }) => (
          <>
            <button
              className="pulls-row-title"
              id={`pulls-row-${id}`}
              type="button"
              aria-expanded={active === id}
              aria-controls={active === id ? "pulls-inspector" : undefined}
              onClick={() => inspect(pull)}
            >
              <span className="sr-only">Inspect </span>
              <span className="pulls-row-name">{pull.title ?? "Title unknown"}</span>{" "}
              <span className="pulls-row-number">
                {pull.repo} #{pull.number}
              </span>
            </button>
            <p className="pulls-row-meta">
              <PullState state={pull.state} />
              {(pull.decision || !absent.has("reviews")) && <PullDecision pull={pull} />}
              <span>{pull.issues.join(", ")}</span>
              {pull.updatedAt && (
                <span>
                  Updated <UtcTime value={pull.updatedAt} />
                </span>
              )}
            </p>
          </>
        ),
      },
      {
        id: "attention",
        header: "Needs attention",
        cell: ({ row: { original: pull } }) => <Attention pull={pull} absent={absent} />,
      },
      ...units.map(
        (unit): ColumnDef<PullRow> => ({
          id: unit,
          header: unitLabel[unit],
          cell: ({ row: { original: pull } }) => (
            <>
              <span className="pulls-unit-label">{unitLabel[unit]} </span>
              <span
                data-unit={unit}
                data-count={pull.counts[unit] === null ? "unknown" : undefined}
              >
                {countText(pull.counts[unit])}
              </span>
            </>
          ),
        })
      ),
    ],
    [active, absent, inspect, units]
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
    // The row height estimate lives in pulls.css beside the container query that changes it.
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
      className="pulls-table"
      aria-label="Pull requests"
      aria-rowcount={total + 1}
      style={
        units.length
          ? ({ "--pulls-unit-tracks": `repeat(${units.length}, 4rem)` } as CSSProperties)
          : undefined
      }
    >
      <thead className="pulls-table-header">
        {table.getHeaderGroups().map((group) => (
          <tr key={group.id} aria-rowindex={1}>
            {group.headers.map((header) => (
              <th key={header.id} scope="col" data-column={header.column.id}>
                {flexRender(header.column.columnDef.header, header.getContext())}
              </th>
            ))}
          </tr>
        ))}
      </thead>
      <tbody className="pulls-table-body" ref={body} style={{ height: virtualizer.getTotalSize() }}>
        {virtualizer.getVirtualItems().map((item) => {
          const row = visible[item.index];
          if (!row) return null;
          const pull = row.original;
          return (
            <tr
              key={row.id}
              data-index={item.index}
              data-pull={row.id}
              data-active={row.id === active || undefined}
              data-attention={
                pull.failedJobs
                  ? "danger"
                  : pull.changesRequested || pull.counts.requests
                    ? "attention"
                    : undefined
              }
              aria-rowindex={item.index + 2}
              ref={virtualizer.measureElement}
              style={{ transform: `translateY(${item.start - layout.scrollMargin}px)` }}
            >
              {row.getVisibleCells().map((cell) => (
                <td key={cell.id} data-column={cell.column.id}>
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
