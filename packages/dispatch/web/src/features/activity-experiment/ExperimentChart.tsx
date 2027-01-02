import { type ReactNode, useId } from "react";

import { experimentChart, textMutedOnCanvas } from "../../theme/classes";
import {
  borderDefault,
  textPrimaryOnCanvas,
  textSecondaryOnCanvas,
} from "../../theme/shell-classes";
import type { ChartLayout, HourColumn, StepLine } from "./experiment-chart";
import { GROUP_BANDS, GROUPS, type Group, type Split } from "./experiment-figures";

const WIDTH = 1000;

export type StripRow =
  | {
      readonly kind: "steps";
      readonly label: string;
      readonly line: StepLine | null;
      readonly total: ReactNode;
    }
  | {
      readonly fill: string;
      readonly kind: "bars";
      readonly label: string;
      readonly title: (column: HourColumn, value: number | null) => string;
      readonly total: ReactNode;
      readonly unknown: string | null;
      readonly values: readonly (number | null)[];
    }
  | {
      readonly columns: readonly Split<Group>[];
      readonly kind: "stack";
      readonly label: string;
      readonly scale: number;
      readonly title: (column: HourColumn) => string;
      readonly total: ReactNode;
    };

export const HATCH_ID = "experiment-hatch";

export function HatchPattern({ id = HATCH_ID }: { readonly id?: string }): ReactNode {
  return (
    <defs>
      <pattern
        height="6"
        id={id}
        patternTransform="rotate(45)"
        patternUnits="userSpaceOnUse"
        width="6"
      >
        <rect className={experimentChart.unsplit.fill} height="6" width="6" />
        <line className={experimentChart.hatch} strokeWidth="2" x1="0" x2="0" y1="0" y2="6" />
      </pattern>
    </defs>
  );
}

function bandFill(group: Group, hatch: string): string | undefined {
  return group === "unsplit" ? `url(#${hatch})` : undefined;
}

function bandClass(group: Group): string {
  return group === "unsplit" ? "" : experimentChart[GROUP_BANDS[group]].fill;
}

interface StripProps {
  readonly change: number | null;
  readonly layout: ChartLayout;
  readonly onPick: ((at: string) => void) | null;
  readonly row: StripRow;
}

function Columns({
  children,
  layout,
  onPick,
}: {
  readonly children: (column: HourColumn, x: number, width: number) => ReactNode;
  readonly layout: ChartLayout;
  readonly onPick: ((at: string) => void) | null;
}): ReactNode {
  return layout.columns.map((column) => {
    const x = layout.xOf(Date.parse(column.at) + 3_600_000) * WIDTH;
    const width = layout.columnWidth * WIDTH;
    if (onPick === null) return <g key={column.at}>{children(column, x, width)}</g>;
    return (
      // biome-ignore lint/a11y/useSemanticElements: an SVG column cannot be a button element; the change-hour picker under the chart is the keyboard path
      <g
        className="cursor-pointer"
        key={column.at}
        onClick={() => onPick(column.at)}
        onKeyDown={(event) => {
          if (event.key === "Enter" || event.key === " ") onPick(column.at);
        }}
        role="button"
        tabIndex={-1}
      >
        {children(column, x, width)}
      </g>
    );
  });
}

function Strip({ change, layout, onPick, row }: StripProps): ReactNode {
  const hatch = useId();
  const height = row.kind === "stack" ? 40 : 28;
  const foldWidth = (layout.fold?.width ?? 0) * WIDTH;
  return (
    <svg
      aria-hidden="true"
      className="block h-full w-full overflow-visible"
      preserveAspectRatio="none"
      viewBox={`0 0 ${WIDTH} ${height}`}
    >
      <HatchPattern id={hatch} />
      {foldWidth > 0 ? (
        <rect className={experimentChart.quiet} height={height} width={foldWidth} x={0} y={0} />
      ) : null}
      {change === null ? null : (
        <rect
          className={experimentChart.before}
          height={height}
          width={Math.max(0, WIDTH - change * WIDTH)}
          x={change * WIDTH}
          y={0}
        />
      )}
      <line
        className={experimentChart.grid}
        vectorEffect="non-scaling-stroke"
        x1={0}
        x2={WIDTH}
        y1={height - 0.5}
        y2={height - 0.5}
      />
      {row.kind === "bars" ? (
        row.unknown === null ? (
          <Columns layout={layout} onPick={onPick}>
            {(column, x, width) => {
              const value = row.values[column.index] ?? null;
              const max = Math.max(1e-9, ...row.values.map((one) => one ?? 0));
              const tall = value === null ? 0 : (value / max) * (height - 4);
              return (
                <>
                  <rect fill="transparent" height={height} width={width} x={x} y={0}>
                    <title>{row.title(column, value)}</title>
                  </rect>
                  {tall > 0 ? (
                    <rect
                      className={row.fill}
                      height={tall}
                      width={Math.max(width - 1, 0.5)}
                      x={x}
                      y={height - tall}
                    />
                  ) : null}
                  {value === null ? (
                    <rect
                      fill={`url(#${hatch})`}
                      height={3}
                      width={Math.max(width - 1, 0.5)}
                      x={x}
                      y={height - 3}
                    />
                  ) : null}
                </>
              );
            }}
          </Columns>
        ) : (
          <line
            className={experimentChart.hatch}
            strokeDasharray="4 4"
            vectorEffect="non-scaling-stroke"
            x1={foldWidth}
            x2={WIDTH}
            y1={height / 2}
            y2={height / 2}
          />
        )
      ) : null}
      {row.kind === "stack" ? (
        <Columns layout={layout} onPick={onPick}>
          {(column, x, width) => {
            const bands = row.columns[column.index];
            let top = height;
            return (
              <>
                <rect fill="transparent" height={height} width={width} x={x} y={0}>
                  <title>{row.title(column)}</title>
                </rect>
                {bands === undefined
                  ? null
                  : GROUPS.map((group) => {
                      const tall = row.scale > 0 ? (bands[group] / row.scale) * (height - 2) : 0;
                      if (tall <= 0) return null;
                      top -= tall;
                      return (
                        <rect
                          className={bandClass(group)}
                          fill={bandFill(group, hatch)}
                          height={tall}
                          key={group}
                          width={Math.max(width - 1, 0.5)}
                          x={x}
                          y={top}
                        />
                      );
                    })}
              </>
            );
          }}
        </Columns>
      ) : null}
      {row.kind === "steps" && row.line !== null ? (
        <g>
          {row.line.segments.map((segment) => {
            const y = height - 3 - segment.value * (height - 6);
            return (
              <line
                className={experimentChart.proofs}
                key={`${segment.from}-${segment.to}`}
                strokeWidth={2}
                vectorEffect="non-scaling-stroke"
                x1={segment.from * WIDTH}
                x2={segment.to * WIDTH}
                y1={y}
                y2={y}
              />
            );
          })}
          {row.line.segments.slice(0, -1).map((segment, index) => {
            const next = row.line?.segments[index + 1];
            if (next === undefined) return null;
            return (
              <line
                className={experimentChart.proofs}
                key={`rise-${segment.to}`}
                strokeWidth={2}
                vectorEffect="non-scaling-stroke"
                x1={segment.to * WIDTH}
                x2={segment.to * WIDTH}
                y1={height - 3 - segment.value * (height - 6)}
                y2={height - 3 - next.value * (height - 6)}
              />
            );
          })}
        </g>
      ) : null}
      {change === null ? null : (
        <line
          className={experimentChart.change}
          strokeDasharray="3 3"
          vectorEffect="non-scaling-stroke"
          x1={change * WIDTH}
          x2={change * WIDTH}
          y1={0}
          y2={height}
        />
      )}
      <line
        className={experimentChart.axis}
        vectorEffect="non-scaling-stroke"
        x1={0.5}
        x2={0.5}
        y1={0}
        y2={height}
      />
    </svg>
  );
}

export function ChartAxis({
  change,
  layout,
}: {
  readonly change: { readonly x: number; readonly left: string; readonly right: string } | null;
  readonly layout: ChartLayout;
}): ReactNode {
  return (
    <div className="relative h-5 text-xs">
      <span className={`absolute left-0 font-semibold ${textPrimaryOnCanvas}`}>now</span>
      {layout.fold === null ? null : (
        <span
          className={`absolute ${textMutedOnCanvas}`}
          style={{ left: `calc(${(layout.fold.width * 100) / 2}% + 0.5rem)` }}
        >
          {layout.fold.words}
        </span>
      )}
      {layout.ticks.map((tick) => (
        <span
          aria-hidden="true"
          className={`absolute -translate-x-1/2 whitespace-nowrap ${textMutedOnCanvas} max-[600px]:[&:nth-child(even)]:hidden`}
          key={`${tick.label}-${tick.x}`}
          style={{ left: `${tick.x * 100}%` }}
        >
          {tick.label}
        </span>
      ))}
      {change === null ? null : (
        <span
          className={`absolute -translate-x-1/2 whitespace-nowrap font-semibold ${textPrimaryOnCanvas}`}
          style={{ left: `${change.x * 100}%`, top: "1.1rem" }}
        >
          ← {change.left} | {change.right} →
        </span>
      )}
    </div>
  );
}

export function ExperimentChart({
  axisLabel,
  change,
  layout,
  onPick,
  rows,
  title,
}: {
  readonly axisLabel: string;
  readonly change: { readonly x: number; readonly left: string; readonly right: string } | null;
  readonly layout: ChartLayout;
  readonly onPick: ((at: string) => void) | null;
  readonly rows: readonly StripRow[];
  readonly title: string;
}): ReactNode {
  return (
    <figure aria-label={title} className="m-0">
      <div className="grid grid-cols-[7rem_minmax(0,1fr)_7rem] items-end gap-x-3 max-[600px]:grid-cols-[minmax(0,1fr)_auto]">
        <span className="max-[600px]:hidden" />
        <div className={change === null ? "" : "pb-5"}>
          <ChartAxis change={change} layout={layout} />
        </div>
        <span className={`text-right text-xs ${textSecondaryOnCanvas} max-[600px]:hidden`}>
          {axisLabel}
        </span>
      </div>
      <ul className="m-0 list-none p-0">
        {rows.map((row) => (
          <li
            className={`grid grid-cols-[7rem_minmax(0,1fr)_7rem] items-center gap-x-3 border-t ${borderDefault} max-[600px]:grid-cols-[minmax(0,1fr)_auto] max-[600px]:gap-y-1 max-[600px]:py-1`}
            key={row.label}
          >
            <span className={`truncate text-sm ${textPrimaryOnCanvas}`}>{row.label}</span>
            <div
              className={`${row.kind === "stack" ? "h-10" : "h-7"} max-[600px]:order-last max-[600px]:col-span-2`}
            >
              <Strip change={change?.x ?? null} layout={layout} onPick={onPick} row={row} />
            </div>
            <span className={`text-right text-xs leading-tight ${textSecondaryOnCanvas}`}>
              {row.total}
            </span>
          </li>
        ))}
      </ul>
    </figure>
  );
}
