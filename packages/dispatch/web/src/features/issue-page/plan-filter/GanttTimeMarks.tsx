import { type CSSProperties, memo, type ReactNode, useMemo } from "react";

import { remPixels } from "../../../lib/rem-pixels";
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

/** The narrowest a shape is drawn, so a shape of no length is still seen: an actual bar whose
 *  end `planChart` holds at its start (a server clock ahead of the browser's, or a close before
 *  the task's first record). */
export const SHAPE_MIN_WIDTH = "4px";

/** The share of the axis, in percent, that can be narrower than `SHAPE_MIN_WIDTH`: the narrowest
 *  track, at 761 px and on a 320 px phone, is about 280 px wide, of which 2% is 5.6 px. */
const SHORT = 2;

/** A shape from `span.from` to `span.to` on `axis`, never narrower than `SHAPE_MIN_WIDTH`. It is
 *  placed by its start, and grows to the right where it is shorter than that; a short shape that
 *  ends in the axis's last `SHORT` percent is placed by its end, and grows to the left, so it
 *  stays inside the column. */
export function spanStyle(axis: GanttAxis, span: GanttSpan): CSSProperties {
  const left = placeOn(axis, span.from);
  const right = placeOn(axis, span.to);
  const width = `${right - left}%`;
  return right - left < SHORT && right > 100 - SHORT
    ? { minWidth: SHAPE_MIN_WIDTH, right: `${100 - right}%`, width }
    : { left: `${left}%`, minWidth: SHAPE_MIN_WIDTH, width };
}

function lineStyle(axis: GanttAxis, at: number): CSSProperties {
  return { left: `min(${placeOn(axis, at)}%, calc(100% - 1px))` };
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

export function tickRoom(column: Element, dates: readonly string[]): number {
  const rem = remPixels() || 16;
  const context = document.createElement("canvas").getContext("2d");
  if (context === null) return 3 * rem;
  context.font = `${0.75 * rem}px ${getComputedStyle(column).fontFamily}`;
  return Math.max(3 * rem, ...dates.map((date) => context.measureText(date).width + rem / 4));
}

/** The head row's axis (the prototype's `.grid-l`): its lines; the words of each tick, a tick at
 *  the start of a day by its date (`Nov 25`) and each other by its hour (`12:00`) in the reader's
 *  zone, along its foot; the due mark's words, "Due" and the date of the day it ends, along its
 *  top; and "Now" under them. Each of the three is a line of its own, and each word ends at its
 *  line, so no two words stand on one another: the ticks stand `tickRoom` apart. A date and an
 *  hour are values the browser writes in the reader's locale, not the page's own words, so they
 *  carry `authorText`, and "Due" and "Now" `pageChrome`. */
export const AxisHead = memo(function AxisHead({
  axis,
  date,
  due,
  dueDate,
  now,
  timeZone,
}: {
  axis: GanttAxis;
  date: Intl.DateTimeFormat;
  due: number | undefined;
  /** The date of the day the due mark ends, which `GanttChart` writes once for every row too. */
  dueDate: string | undefined;
  now: number;
  timeZone: string;
}): ReactNode {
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
  const words = `absolute pr-1 text-xs whitespace-nowrap ${pagePaperBg}`;
  return (
    <span className="absolute inset-0 block">
      <AxisGrid axis={axis} />
      {due === undefined ? null : (
        <i
          aria-hidden="true"
          className={`absolute inset-y-0 w-0 border-l border-dashed ${pageInkBorder}`}
          style={lineStyle(axis, due)}
        />
      )}
      <i
        aria-hidden="true"
        className={`absolute inset-y-0 w-px ${pageGanttNow}`}
        style={lineStyle(axis, now)}
      />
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
        <span
          className={`${words} top-0.5 font-semibold ${pageInkText}`}
          data-at={iso(due)}
          data-plan-due=""
          style={endsAt(axis, due)}
        >
          <span {...pageChrome}>{PLAN_WORDS.due}</span> <span {...authorText}>{dueDate}</span>
        </span>
      )}
      <span
        className={`${words} top-[calc(1lh+0.1875rem)] font-semibold ${pageInkText}`}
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
            className={`relative hidden pt-8 text-xs ${pageInkText} max-[761px]:grid`}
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
