import { type CSSProperties, memo, type ReactNode, useMemo } from "react";

import {
  pageGuideLineBg,
  pageInkBg,
  pageInkBorder,
  pageMarkBg,
  pagePaperBg,
} from "../../../theme/classes";
import { pageInkText, pageQuietText } from "../../../theme/shell-classes";
import { authorText, pageChrome } from "../page-structure";
import { PLAN_WORDS } from "../page-words";
import type { GanttAxis } from "./gantt-time";
import type { GanttSpan } from "./plan-order";

/**
 * The Gantt chart's time marks (`GanttChart.tsx`), each placed on the chart's one axis: the
 * axis's lines (`AxisGrid`), the head row's axis with its words (`AxisHead`), and a row's now
 * line and due mark (`TimeMarks`).
 */

/** An instant as the chart's marks write it. */
export function iso(at: number): string {
  return new Date(at).toISOString();
}

/** Where `at` stands on `axis`, as a percentage of the column that holds it. */
function placeOn(axis: GanttAxis, at: number): number {
  return ((at - axis.from) / (axis.to - axis.from)) * 100;
}

/** A shape from `span.from` to `span.to` on `axis`. */
export function spanStyle(axis: GanttAxis, span: GanttSpan): CSSProperties {
  const left = placeOn(axis, span.from);
  return { left: `${left}%`, width: `${placeOn(axis, span.to) - left}%` };
}

/** A line one pixel wide at `at` on `axis`: one at the axis's end is drawn against the column's
 *  right edge, so every line stands inside the column; at `left: 100%` it would be one pixel past
 *  it. */
function lineStyle(axis: GanttAxis, at: number): CSSProperties {
  const left = placeOn(axis, at);
  return left >= 100 ? { right: 0 } : { left: `${left}%` };
}

/** Words that end at `at` on `axis`, so two of them stand apart wherever their lines do. */
function endsAt(axis: GanttAxis, at: number): CSSProperties {
  return { right: `${100 - placeOn(axis, at)}%` };
}

/** The axis's faint lines, one at each tick, across a row's track and the head row: decoration,
 *  not drawn at 760 px and below, where a card's track is a strip. */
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

/** The head row's axis (the prototype's `.grid-l`): its lines; the words of each tick, a tick at
 *  the start of a day by its date (`Nov 25`) and each other by its hour (`12:00`) in the reader's
 *  zone, along its foot; the due mark's words, "Due" and the date of the day it ends, along its
 *  top; and "Now" under them. Each of the three is a line of its own, and each word ends at its
 *  line, so no two words stand on one another: the caller allows one tick for each 48 px. A date
 *  and an hour are values the browser writes in the reader's locale, not the page's own words, so
 *  they carry `authorText`, and "Due" and "Now" `pageChrome`. */
export const AxisHead = memo(function AxisHead({
  axis,
  due,
  dueDate,
  now,
  timeZone,
}: {
  axis: GanttAxis;
  due: number | undefined;
  /** The date of the day the due mark ends, which `GanttChart` writes once for every row too. */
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
        className={`absolute inset-y-0 w-px ${pageInkBg}`}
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

/** A row's now line and due mark across its track; at 760 px and below, where no head row names
 *  the due mark, its words stand in a band of their own under the bars, so no bar covers them. */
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
        className={`absolute inset-y-0 w-px ${pageInkBg}`}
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
