import { Button } from "@legion/design/ui";
import { type CSSProperties, memo, type ReactNode } from "react";

import {
  pageGanttNow,
  pageGuideLineBg,
  pageHairBg,
  pageInkBorder,
  pageMarkBg,
  pagePaperBg,
} from "../../../theme/classes";
import { pageInkText, pageQuietText } from "../../../theme/shell-classes";
import { authorText, pageChrome } from "../page-structure";
import { PLAN_WORDS } from "../page-words";
import type { GanttSpan } from "./gantt-rows";
import type { GanttAxis, GanttTick } from "./gantt-time";

export interface FinishMark {
  readonly at: number;
  readonly late: boolean;
  readonly words: string;
}

export function iso(at: number): string {
  return new Date(at).toISOString();
}

function placeOn(axis: GanttAxis, at: number): number {
  return ((at - axis.from) / (axis.to - axis.from)) * 100;
}

export const SHAPE_MIN_WIDTH = "4px";

const SHORT = 2;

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

function endsAt(axis: GanttAxis, at: number): CSSProperties {
  return { right: `${100 - placeOn(axis, at)}%` };
}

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

export const AxisHead = memo(function AxisHead({
  axis,
  due,
  dueDate,
  finish,
  now,
  nowWords = PLAN_WORDS.now,
  onShowAll,
  wordsOf,
}: {
  axis: GanttAxis;
  due: number | undefined;
  dueDate: string | undefined;
  finish?: FinishMark | undefined;
  now: number;
  nowWords?: string | undefined;
  onShowAll?: (() => void) | undefined;
  wordsOf: (tick: GanttTick) => string;
}): ReactNode {
  const words = `absolute pr-1 text-xs whitespace-nowrap ${pagePaperBg}`;
  const edge = (at: number, line: string, said: string, mark: string): ReactNode => (
    <span
      className={`absolute ${line} ${at < axis.from ? "left-0" : "right-0"} text-xs ${pagePaperBg}`}
      {...{ [mark]: "" }}
      data-at={iso(at)}
      data-plan-edge={at < axis.from ? "left" : "right"}
    >
      <Button onClick={onShowAll} variant="link">
        {at < axis.from ? `‹ ${said}` : `${said} ›`}
      </Button>
    </span>
  );
  const dueWords = `${PLAN_WORDS.due} ${dueDate ?? ""}`;
  return (
    <span className="absolute inset-0 block">
      <AxisGrid axis={axis} />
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
      {due === undefined ? null : onAxis(axis, due) ? (
        <span
          className={`${words} top-0.5 font-semibold ${pageInkText}`}
          data-at={iso(due)}
          data-plan-due=""
          style={endsAt(axis, due)}
        >
          <span {...pageChrome}>{PLAN_WORDS.due}</span> <span {...authorText}>{dueDate}</span>
        </span>
      ) : onShowAll === undefined ? null : (
        edge(due, "top-0", dueWords, "data-plan-due")
      )}
      <span
        className={`${words} top-[calc(1lh+0.1875rem)] font-semibold ${pageInkText}`}
        data-at={iso(now)}
        data-plan-now=""
        style={endsAt(axis, now)}
        {...pageChrome}
      >
        {nowWords}
      </span>
      {finish === undefined ? null : onAxis(axis, finish.at) ? (
        <span
          className={`${words} top-[calc(2lh+0.375rem)] font-semibold ${
            finish.late ? "text-page-failed" : "text-page-step"
          }`}
          data-at={iso(finish.at)}
          data-plan-finish=""
          style={endsAt(axis, finish.at)}
          {...pageChrome}
        >
          {finish.words}
        </span>
      ) : onShowAll === undefined ? null : (
        edge(finish.at, "top-[calc(2lh+0.25rem)]", finish.words, "data-plan-finish")
      )}
    </span>
  );
});

export function TimeMarks({
  axis,
  band = true,
  due,
  dueDate,
  finish,
  now,
}: {
  axis: GanttAxis;
  band?: boolean;
  due: number | undefined;
  dueDate: string | undefined;
  finish?: Pick<FinishMark, "at" | "late"> | undefined;
  now: number;
}): ReactNode {
  const duePosition = due === undefined ? 0 : placeOn(axis, due);
  const dueShown = due !== undefined && onAxis(axis, due);
  return (
    <>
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
    </>
  );
}
