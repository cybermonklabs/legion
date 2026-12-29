import { type CSSProperties, memo, type ReactNode, useMemo } from "react";

import {
  pageGanttNow,
  pageGuideLineBg,
  pageInkBorder,
  pageMarkBg,
  pagePaperBg,
} from "../../../theme/classes";
import { pageInkText, pageQuietText } from "../../../theme/shell-classes";
import { authorText, pageChrome } from "../page-structure";
import { PLAN_WORDS } from "../page-words";
import type { GanttAxis } from "./gantt-time";
import type { GanttSpan } from "./plan-order";


export function iso(at: number): string {
  return new Date(at).toISOString();
}

function placeOn(axis: GanttAxis, at: number): number {
  return ((at - axis.from) / (axis.to - axis.from)) * 100;
}

export const SHAPE_MIN_WIDTH = "4px";

const SHORT = 2;

export function spanStyle(axis: GanttAxis, span: GanttSpan): CSSProperties {
  const left = placeOn(axis, span.from);
  const right = placeOn(axis, span.to);
  const width = `${right - left}%`;
  return right - left < SHORT && right > 100 - SHORT
    ? { minWidth: SHAPE_MIN_WIDTH, right: `${100 - right}%`, width }
    : { left: `${left}%`, minWidth: SHAPE_MIN_WIDTH, width };
}

function lineStyle(axis: GanttAxis, at: number): CSSProperties {
  const left = placeOn(axis, at);
  return left >= 100 ? { right: 0 } : { left: `${left}%` };
}

function endsAt(axis: GanttAxis, at: number): CSSProperties {
  return { right: `${100 - placeOn(axis, at)}%` };
}

export const AxisGrid = memo(function AxisGrid({ axis }: { axis: GanttAxis }): ReactNode {
  return (
    <span aria-hidden="true" className="absolute inset-0 block max-[761px]:hidden">
      {axis.ticks.map((tick) => (
        <i
          className={`absolute inset-y-0 w-px ${pageGuideLineBg}`}
          key={tick.at}
          style={lineStyle(axis, tick.at)}
        />
      ))}
    </span>
  );
});

export const AxisHead = memo(function AxisHead({
  axis,
  due,
  dueDate,
  now,
  timeZone,
}: {
  axis: GanttAxis;
  due: number | undefined;
  dueDate: string | undefined;
  now: number;
  timeZone: string;
}): ReactNode {
  const date = useMemo(
    () => new Intl.DateTimeFormat(undefined, { day: "numeric", month: "short", timeZone }),
    [timeZone]
  );
  const hour = useMemo(
    () =>
      new Intl.DateTimeFormat(undefined, {
        hour: "2-digit",
        hourCycle: "h23",
        minute: "2-digit",
        timeZone,
      }),
    [timeZone]
  );
  const words = `absolute z-10 pr-1 text-[11px] leading-4 whitespace-nowrap ${pagePaperBg}`;
  return (
    <span className="absolute inset-0 block">
      <AxisGrid axis={axis} />
      <span aria-hidden="true" className="absolute inset-0 block">
        {axis.ticks.map((tick) => (
          <span
            className={`${words} bottom-0.5 ${pageQuietText}`}
            data-at={iso(tick.at)}
            data-plan-tick=""
            key={tick.at}
            style={endsAt(axis, tick.at)}
            {...authorText}
          >
            {(tick.day ? date : hour).format(tick.at)}
          </span>
        ))}
      </span>
      {due === undefined ? null : (
        <>
          <i
            aria-hidden="true"
            className={`absolute inset-y-0 w-0 border-l border-dashed ${pageInkBorder}`}
            style={lineStyle(axis, due)}
          />
          <span
            className={`${words} top-0.5 font-semibold ${pageInkText}`}
            data-at={iso(due)}
            data-plan-due=""
            style={endsAt(axis, due)}
          >
            <span {...pageChrome}>{PLAN_WORDS.due}</span> <span {...authorText}>{dueDate}</span>
          </span>
        </>
      )}
      <i
        aria-hidden="true"
        className={`absolute inset-y-0 w-px ${pageGanttNow}`}
        style={lineStyle(axis, now)}
      />
      <span
        className={`${words} top-[19px] font-semibold ${pageInkText}`}
        data-at={iso(now)}
        data-plan-now=""
        style={endsAt(axis, now)}
        {...pageChrome}
      >
        {PLAN_WORDS.now}
      </span>
    </span>
  );
});

export function TimeMarks({
  axis,
  due,
  dueDate,
  now,
}: {
  axis: GanttAxis;
  due: number | undefined;
  dueDate: string | undefined;
  now: number;
}): ReactNode {
  const duePosition = due === undefined ? 0 : placeOn(axis, due);
  return (
    <>
      <i
        aria-hidden="true"
        className={`absolute inset-y-0 w-px ${pageGanttNow}`}
        data-at={iso(now)}
        data-plan-now=""
        style={lineStyle(axis, now)}
      />
      {due === undefined ? null : (
        <>
          <i
            aria-hidden="true"
            className={`absolute inset-y-0 w-0 border-l border-dashed ${pageInkBorder}`}
            data-at={iso(due)}
            data-plan-due=""
            style={lineStyle(axis, due)}
          />
          <span
            className={`relative hidden pt-7 pb-0.5 text-[11px] leading-4 ${pageInkText} max-[761px]:grid`}
            style={{ gridTemplateColumns: `${duePosition}% minmax(0, 1fr)` }}
          >
            <span
              className={`min-w-0 max-w-full font-semibold break-words ${pageMarkBg}`}
              data-at={iso(due)}
              data-plan-due-label=""
              style={{
                gridColumn: duePosition < 50 ? 2 : 1,
                justifySelf: duePosition < 50 ? "start" : "end",
              }}
            >
              <span {...pageChrome}>{PLAN_WORDS.due}</span> <span {...authorText}>{dueDate}</span>
            </span>
          </span>
        </>
      )}
    </>
  );
}
