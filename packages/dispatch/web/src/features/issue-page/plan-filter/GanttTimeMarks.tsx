import { Button } from "@legion/design/ui";
import { type CSSProperties, memo, type ReactNode } from "react";

import {
  pageGanttNow,
  pageGuideLineBg,
  pageHairBg,
  pageInkBorder,
  pageMarkBg,
  pagePaperBg,
  pageTimelineChecked,
  pageTimelineCheckedSpan,
  pageTimelineCheckedText,
} from "../../../theme/classes";
import { pageInkText, pageQuietText } from "../../../theme/shell-classes";
import { authorText, pageChrome } from "../page-structure";
import { PLAN_WORDS } from "../page-words";
import type { HeadMark } from "./gantt-lanes";
import type { GanttSpan } from "./gantt-rows";
import type { GanttAxis, GanttTick } from "./gantt-time";

export interface FinishMark {
  readonly at: number;
  readonly late: boolean;
  readonly words: string;
}

/** The moment the reader last looked, and the words of its line ("You last read this 7 hours
 *  ago"): a line of round dots in a quiet colour of its own, with the time since it tinted up to
 *  the now line, so a look minutes ago still shows as a sliver beside "Now". */
export interface CheckedMark {
  readonly at: number;
  readonly words: string;
}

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

/** A shape from `span.from` to `span.to` on `axis`, cut at the axis's ends, never narrower than
 *  `SHAPE_MIN_WIDTH`, and none where the span lies wholly outside the axis. It is placed by its
 *  start, and grows to the right where it is shorter than that; a short shape that ends in the
 *  axis's last `SHORT` percent is placed by its end, and grows to the left, so it stays inside
 *  the column. */
export function spanStyle(axis: GanttAxis, span: GanttSpan): CSSProperties | undefined {
  if (span.to < axis.from || span.from > axis.to) return undefined;
  const left = Math.max(0, placeOn(axis, span.from));
  const right = Math.min(100, placeOn(axis, span.to));
  const width = `${right - left}%`;
  return right - left < SHORT && right > 100 - SHORT
    ? { minWidth: SHAPE_MIN_WIDTH, right: `${100 - right}%`, width }
    : { left: `${left}%`, minWidth: SHAPE_MIN_WIDTH, width };
}

function onAxis(axis: GanttAxis, at: number): boolean {
  return at >= axis.from && at <= axis.to;
}

function lineStyle(axis: GanttAxis, at: number): CSSProperties {
  return { left: `min(${placeOn(axis, at)}%, calc(100% - 1px))` };
}

/** Words that end at `at` on `axis`, so two of them stand apart wherever their lines do. */
function endsAt(axis: GanttAxis, at: number): CSSProperties {
  return { right: `${100 - placeOn(axis, at)}%` };
}

/** Words at `at` on `axis` that end at their line, or start at it where the line stands in the
 *  axis's first third, so words near the axis's start stay inside the time's column. */
function besideLine(axis: GanttAxis, at: number): CSSProperties {
  const place = placeOn(axis, Math.max(axis.from, at));
  return place < 100 / 3 ? { left: `${place}%` } : endsAt(axis, at);
}

/** Words at `at` on `axis` on the side of their line away from `other`'s, so the words of two
 *  lines near each other stand apart. */
function awayFrom(axis: GanttAxis, at: number, other: number): CSSProperties {
  return at < other ? endsAt(axis, at) : { left: `${placeOn(axis, at)}%` };
}

/** The reader's last look across a track: the time since it tinted up to the now line, never
 *  narrower than `SHAPE_MIN_WIDTH`, and its line of round dots where it stands on the axis. */
export function CheckedLine({
  axis,
  checked,
  now,
}: {
  axis: GanttAxis;
  checked: CheckedMark;
  now: number;
}): ReactNode {
  const since = spanStyle(axis, { from: Math.max(axis.from, checked.at), to: now });
  return (
    <>
      {since === undefined ? null : (
        <i
          aria-hidden="true"
          className={`pointer-events-none absolute inset-y-0 ${pageTimelineCheckedSpan}`}
          data-plan-checked-span=""
          style={since}
        />
      )}
      {onAxis(axis, checked.at) ? (
        <i
          aria-hidden="true"
          className={`pointer-events-none absolute inset-y-0 -ml-px w-[3px] ${pageTimelineChecked}`}
          data-at={iso(checked.at)}
          data-plan-checked=""
          style={lineStyle(axis, checked.at)}
        />
      ) : null}
    </>
  );
}

/** The words of the reader's last look, beside its line, or at the axis's start with an arrow
 *  where the look is earlier than the axis. */
function CheckedWords({
  axis,
  checked,
  className,
}: {
  axis: GanttAxis;
  checked: CheckedMark;
  className: string;
}): ReactNode {
  const before = checked.at < axis.from;
  return (
    <span
      className={`${className} font-semibold ${pageTimelineCheckedText}`}
      data-at={iso(checked.at)}
      data-plan-checked-words=""
      style={before ? { left: 0 } : besideLine(axis, checked.at)}
      {...pageChrome}
    >
      {before ? `‹ ${checked.words}` : checked.words}
    </span>
  );
}

/** The axis's faint lines, one at each tick, across a row's track and the head row: decoration,
 *  not drawn at 760 px and below, where a card's track is a strip. */
export const AxisGrid = memo(function AxisGrid({
  axis,
  strong = false,
}: {
  axis: GanttAxis;
  strong?: boolean;
}): ReactNode {
  return (
    <span aria-hidden="true" className="absolute inset-0 block max-[761px]:hidden">
      {axis.ticks.map((tick) => (
        <i
          className={`absolute inset-y-0 w-px ${strong ? pageHairBg : pageGuideLineBg}`}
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
 *  top; "Now" under them; and the expected finish under "Now", where the caller gives one. Each is
 *  a line of its own, and each word ends at its line, so no two words stand on one another: the
 *  caller lays the ticks as far apart as the words (`wordsOf`) need. A due mark or a finish past
 *  the axis's end stands at that end as a button that shows all the time (`onShowAll`). A date and
 *  an hour are values the browser writes in the reader's locale, not the page's own words, so they
 *  carry `authorText`, and "Due" and "Now" `pageChrome`. */
export const AxisHead = memo(function AxisHead({
  axis,
  checked,
  due,
  dueDate,
  finish,
  now,
  nowWords = PLAN_WORDS.now,
  onShowAll,
  wordsOf,
}: {
  axis: GanttAxis;
  /** The reader's last look, whose words stand on a line of their own under the finish. */
  checked?: CheckedMark | undefined;
  due: number | undefined;
  /** The date of the day the due mark ends, which `GanttChart` writes once for every row too. */
  dueDate: string | undefined;
  finish?: FinishMark | undefined;
  now: number;
  nowWords?: string | undefined;
  onShowAll?: (() => void) | undefined;
  wordsOf: (tick: GanttTick) => string;
}): ReactNode {
  const words = `absolute pr-1 text-xs whitespace-nowrap ${pagePaperBg}`;
  const placed = (
    line: string,
    at: number
  ): { readonly className: string; readonly style: CSSProperties } => ({
    className: line,
    style: endsAt(axis, at),
  });
  const edge = (at: number, mark: HeadMark, line: string, said: string): ReactNode => (
    <span
      className={`absolute ${line} ${at < axis.from ? "left-0" : "right-0"} text-xs ${pagePaperBg}`}
      {...{ [`data-plan-${mark}`]: "" }}
      data-at={iso(at)}
      data-plan-edge={at < axis.from ? "left" : "right"}
    >
      <Button onClick={onShowAll} variant="link">
        {at < axis.from ? `‹ ${said}` : `${said} ›`}
      </Button>
    </span>
  );
  const dueWords = `${PLAN_WORDS.due} ${dueDate ?? ""}`;
  const duePlace = due === undefined ? undefined : placed("top-0.5", due);
  const nowPlace = placed("top-[calc(1lh+0.1875rem)]", now);
  const finishPlace =
    finish === undefined ? undefined : placed("top-[calc(2lh+0.375rem)]", finish.at);
  return (
    <span className="absolute inset-0 block">
      <AxisGrid axis={axis} />
      {checked === undefined ? null : <CheckedLine axis={axis} checked={checked} now={now} />}
      <HeadLines axis={axis} due={due} finish={finish} now={now} />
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
            {wordsOf(tick)}
          </span>
        ))}
      </span>
      {due === undefined || duePlace === undefined ? null : onAxis(axis, due) ? (
        <span
          className={`${words} ${duePlace.className} font-semibold ${pageInkText}`}
          data-at={iso(due)}
          data-plan-due=""
          style={duePlace.style}
        >
          <span {...pageChrome}>{PLAN_WORDS.due}</span> <span {...authorText}>{dueDate}</span>
        </span>
      ) : onShowAll === undefined ? null : (
        edge(due, "due", "top-0", dueWords)
      )}
      <span
        className={`${words} ${nowPlace.className} font-semibold ${pageInkText}`}
        data-at={iso(now)}
        data-plan-now=""
        style={nowPlace.style}
        {...pageChrome}
      >
        {nowWords}
      </span>
      {finish === undefined || finishPlace === undefined ? null : onAxis(axis, finish.at) ? (
        <span
          className={`${words} ${finishPlace.className} font-semibold ${
            finish.late ? "text-page-failed" : "text-page-step"
          }`}
          data-at={iso(finish.at)}
          data-plan-finish=""
          style={finishPlace.style}
          {...pageChrome}
        >
          {finish.words}
        </span>
      ) : onShowAll === undefined ? null : (
        edge(finish.at, "finish", "top-[calc(2lh+0.25rem)]", finish.words)
      )}
      {checked === undefined ? null : (
        <CheckedWords
          axis={axis}
          checked={checked}
          className={`absolute px-1 text-xs whitespace-nowrap ${pagePaperBg} ${
            finish === undefined ? "top-[calc(2lh+0.375rem)]" : "top-[calc(3lh+0.5625rem)]"
          }`}
        />
      )}
    </span>
  );
});

/** The head row's due mark, finish line and now line, across its height. */
function HeadLines({
  axis,
  due,
  finish,
  now,
}: {
  axis: GanttAxis;
  due: number | undefined;
  finish: FinishMark | undefined;
  now: number;
}): ReactNode {
  return (
    <>
      {due === undefined || !onAxis(axis, due) ? null : (
        <i
          aria-hidden="true"
          className={`absolute inset-y-0 w-0 border-l border-dashed ${pageInkBorder}`}
          style={lineStyle(axis, due)}
        />
      )}
      {finish === undefined || !onAxis(axis, finish.at) ? null : (
        <i
          aria-hidden="true"
          className={`absolute inset-y-0 w-0 border-l ${finish.late ? "border-page-failed" : "border-page-step"}`}
          style={lineStyle(axis, finish.at)}
        />
      )}
      <i
        aria-hidden="true"
        className={`absolute inset-y-0 w-px ${pageGanttNow}`}
        style={lineStyle(axis, now)}
      />
    </>
  );
}

/** The head row's axis in a pane: one line of words, the ticks' days (`ticks`, the caller's, which
 *  leave room for the marks' words) and "Now" at the now line; "Due" and its day, in red, only
 *  once the issue is late (`dueLate`). The due mark, the finish and the reader's last look are
 *  lines and a tint without words: the check-in's head names the finish, and the last look is
 *  the tint's start. Each mark's words end at its line, or start at it in the axis's first third,
 *  as the page's head row places them. */
export const PaneAxisHead = memo(function PaneAxisHead({
  axis,
  checked,
  due,
  dueDate,
  dueLate,
  finish,
  now,
  nowWords = PLAN_WORDS.now,
  ticks,
  wordsOf,
}: {
  axis: GanttAxis;
  checked: CheckedMark | undefined;
  due: number | undefined;
  dueDate: string | undefined;
  dueLate: boolean;
  finish: FinishMark | undefined;
  now: number;
  nowWords?: string | undefined;
  ticks: readonly GanttTick[];
  wordsOf: (tick: GanttTick) => string;
}): ReactNode {
  const words = `absolute top-1 px-1 text-xs whitespace-nowrap ${pagePaperBg}`;
  return (
    <span className="absolute inset-0 block">
      <AxisGrid axis={axis} />
      {checked === undefined ? null : <CheckedLine axis={axis} checked={checked} now={now} />}
      <HeadLines axis={axis} due={due} finish={finish} now={now} />
      <span aria-hidden="true" className="absolute inset-0 block">
        {ticks.map((tick) => (
          <span
            className={`${words} ${pageQuietText}`}
            data-at={iso(tick.at)}
            data-plan-tick=""
            key={tick.at}
            style={endsAt(axis, tick.at)}
            {...authorText}
          >
            {wordsOf(tick)}
          </span>
        ))}
      </span>
      {due === undefined || !dueLate || !onAxis(axis, due) ? null : (
        <span
          className={`${words} font-semibold text-page-failed`}
          data-at={iso(due)}
          data-plan-due=""
          style={awayFrom(axis, due, now)}
        >
          <span {...pageChrome}>{PLAN_WORDS.due}</span> <span {...authorText}>{dueDate}</span>
        </span>
      )}
      <span
        className={`${words} font-semibold ${pageInkText}`}
        data-at={iso(now)}
        data-plan-now=""
        style={due === undefined || !dueLate ? besideLine(axis, now) : awayFrom(axis, now, due)}
        {...pageChrome}
      >
        {nowWords}
      </span>
    </span>
  );
});

/** A row's now line, due mark, finish line and the reader's last look across its track; at
 *  760 px and below, where no head row names the due mark and the last look, their words stand in
 *  a band of their own under the bars, so no bar covers them, unless the caller leaves the band
 *  out (`band`). */
export function TimeMarks({
  axis,
  band = true,
  checked,
  checkedBand = band,
  due,
  dueDate,
  finish,
  now,
}: {
  axis: GanttAxis;
  band?: boolean;
  checked?: CheckedMark | undefined;
  /** Whether the last look's words stand in this track's band at 760 px and below. */
  checkedBand?: boolean;
  due: number | undefined;
  dueDate: string | undefined;
  finish?: Pick<FinishMark, "at" | "late"> | undefined;
  now: number;
}): ReactNode {
  const duePosition = due === undefined ? 0 : placeOn(axis, due);
  const dueShown = due !== undefined && onAxis(axis, due);
  const checkedPosition =
    checked === undefined ? 0 : placeOn(axis, Math.max(axis.from, checked.at));
  return (
    <>
      {checked === undefined ? null : <CheckedLine axis={axis} checked={checked} now={now} />}
      {finish === undefined || !onAxis(axis, finish.at) ? null : (
        <i
          aria-hidden="true"
          className={`absolute inset-y-0 w-0 border-l ${finish.late ? "border-page-failed" : "border-page-step"}`}
          data-at={iso(finish.at)}
          data-plan-finish-line=""
          style={lineStyle(axis, finish.at)}
        />
      )}
      <i
        aria-hidden="true"
        className={`pointer-events-none absolute inset-y-0 w-px ${pageGanttNow}`}
        data-at={iso(now)}
        data-plan-now=""
        style={lineStyle(axis, now)}
      />
      {due === undefined || !dueShown ? null : (
        <>
          <i
            aria-hidden="true"
            className={`absolute inset-y-0 w-0 border-l border-dashed ${pageInkBorder}`}
            data-at={iso(due)}
            data-plan-due=""
            style={lineStyle(axis, due)}
          />
          {band ? (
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
          ) : null}
        </>
      )}
      {checked === undefined || !checkedBand ? null : (
        <span
          className={`relative hidden text-xs max-[761px]:grid ${dueShown && band ? "pt-1" : "pt-8"}`}
          style={{ gridTemplateColumns: `${checkedPosition}% minmax(0, 1fr)` }}
        >
          <span
            className={`min-w-0 max-w-full font-semibold break-words ${pageMarkBg} ${pageTimelineCheckedText}`}
            data-at={iso(checked.at)}
            data-plan-checked-label=""
            style={{
              gridColumn: checkedPosition < 50 ? 2 : 1,
              justifySelf: checkedPosition < 50 ? "start" : "end",
            }}
            {...pageChrome}
          >
            {checked.at < axis.from ? `‹ ${checked.words}` : checked.words}
          </span>
        </span>
      )}
    </>
  );
}
