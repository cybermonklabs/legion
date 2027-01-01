import {
  type FocusEvent,
  type ReactNode,
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";

import { type Following, followPresses } from "../../../hooks/useHeldThroughPress";
import {
  pageGanttActual,
  pageGanttLink,
  pageGanttLinkFocused,
  pageGanttLinkWarning,
  pageGanttOverrun,
  pageGanttPlanned,
  pagePaperBg,
} from "../../../theme/classes";
import {
  pageInkText,
  pageLineBorder,
  pageMutedText,
  pageQuietText,
} from "../../../theme/shell-classes";
import { useRowOnScreen } from "../../issue-page/NodeRow";
import { type OneLineBox, useOneLineBox } from "../../issue-page/one-line";
import { authorText, pageChrome } from "../../issue-page/page-structure";
import { CONTROL_LABELS, PLAN_WORDS } from "../../issue-page/page-words";
import { AxisGrid, AxisHead, iso, spanStyle, TimeMarks } from "./GanttTimeMarks";
import { CHART_ROW, type DrawnPlace, useGanttKeys } from "./gantt-keys";
import { axisOf, type GanttAxis, type GanttTick, type WallClock, wallClock } from "./gantt-time";
import type { GanttArrow, GanttBars, GanttCycle, GanttLayout, GanttRow } from "./plan-order";

/**
 * The Gantt chart draws rows of its own type (`GanttRow`) on one time axis, as `planChart`
 * (`plan-order.ts`) lays them out.
 * The Plan view draws the plan's tasks with it (`PlanGantt.tsx`). Its caller hands it
 * the words of each row (`children`, by the part of the row), and the handlers of a row's focus
 * and Enter (`onFocusRow`, `onEnterRow`). Its keys are `useGanttKeys` (`gantt-keys.ts`), and its
 * axis's words and time marks are drawn by `GanttTimeMarks.tsx`.
 *
 * The chart draws its head row, then its rows in the layout's order, with the arrows over them.
 * The head row's groups are, in this order: the heading over the rows' labels; the axis, with
 * the words of each tick along its foot, "Due" and the date along its top, and "Now" under them;
 * and the third column's heading, where the caller gives a third column. A row's groups are, in
 * this order: its words, which are its label, its line of facts and the line of its times; its
 * track; and the caller's third column, where it gives one. A cycle's row is one group, the
 * caller's line for the rows that depend on each other.
 *
 * The track draws, on the chart's one axis: the planned bar, the step's tint inside a solid rule;
 * the actual bar, solid in the step's colour; the overrun in the page's orange, from the planned
 * end to now; the axis's lines, the now line and the due mark. Every shape is at least a few
 * pixels wide (`spanStyle`). A row that draws no planned bar says why in its track, in muted
 * words, in the order of `GanttReason`, which gives the conditions of each: "Waits on" and the
 * label of the row it waits on; "Not run; the issue closed" and the close; "Ended" and its end,
 * then "start not recorded"; "No estimate"; or "No time recorded for this task". Each arrow joins
 * the end of the row depended on to the start of the dependent, measured from where the browser
 * laid out the shapes it joins, in the page's orange and dashed where the actual times break its
 * order. Each shape stands beside words, since the shapes are hidden from a screen reader and
 * forced colours change their colours: under its facts a row says when its actual bar started and
 * ended in the reader's time zone, that it is past its planned end where it draws an overrun,
 * and the label of each row whose arrow into it warns, which it started before the end of. The
 * head row names the axis's ticks in the reader's time zone - a tick at the start of a day by its
 * date, each other by its hour - and "Now" and "Due" with the date at their lines, each ending at
 * its line.
 *
 * Each shape carries what the checks read: `data-plan-bar`, `data-plan-actual` and
 * `data-plan-overrun`, each with `data-from` and `data-to`; `data-plan-now`, `data-plan-due` and
 * each tick's `data-plan-tick`, each with `data-at`; and each arrow `data-plan-link` (its two
 * rows' keys), `data-from`, `data-to` and `data-plan-link-warning` where it is in the warning
 * colour. Each row element carries `data-plan-bar-row` (its key, also on a row that draws no
 * shape), `data-plan-end` where its end is known, and `data-plan-reason` (with
 * `data-plan-waits-on`) where it draws no planned bar. Each time is an instant as
 * `Date.prototype.toISOString` writes it.
 *
 * The chart measures its head row's axis column and lays the axis's ticks for it (`axisFor`): at
 * most one for each 3 rem of it and never more than 12 (`axisTicksFor`), each with room for its
 * words. Until it has measured one, the ticks are `layout`'s own.
 *
 * It is a tree, named as the outline is, and its rows are its items: the outline's own keys work
 * it, under the ids the outline registers them with (`useTreeKeymap.ts`), so `?` names each once.
 * Each takes the outline's label but `tree-link` and `tree-edit`, whose labels say what they do
 * here. Tab from the page itself enters the chart at its one tab stop, the arrows and `j`/`k`
 * reach the bar rows in order and pass over a cycle's row, Home and End the first and the last
 * bar row, `f` steps through the focused row's links, Escape gives a row back from its link and
 * leaves the chart from the row, and Enter is the caller's (`onEnterRow`). A focus anywhere inside
 * a row - the row's own, or a link of it that a pointer went down on - is the focus on that row:
 * the row takes the mark, the heavier arrows, the caller's `onFocusRow` and the Tab stop, and the
 * keys, which find the row that holds the focus, move from there. The focus leaving the chart lets
 * go of its row (`useLetGo`).
 *
 * A cycle's row takes the focus too, as a bar row does, and stands for one of its rows: the one
 * the address names (`reveal`), else its first. The one Tab stop is the row the reader last stood
 * on, else the row the address names, else the first bar row, else the first cycle's. Each row
 * places itself on screen as an outline row does (`NodeRow.tsx`'s `useRowOnScreen`).
 *
 * At 761 px and above each group is a column of the chart (`CHART_COLUMNS`). At 760 px and below
 * the head row and the arrows are not drawn, and each row is one card on which its groups wrap:
 * from the top, the label on a line of its own, the track with its shapes and time marks, and then
 * one line that holds the facts and the third column, whose entries wrap inside it where they
 * must. Due words have their own band in the track so neither bar can cover them.
 */

/** The most ticks the axis allows on a column `width` px wide in a font of `rem` px: one for each
 *  3 rem of it, as the ticks' words grow with the font, and never more than 12 (R4). */
export function axisTicksFor(width: number, rem: number): number {
  return Math.min(12, Math.floor(width / (3 * rem)));
}

export function axisFor(
  axis: GanttAxis,
  { rem, width, widthOf }: OneLineBox,
  wordsOf: (tick: GanttTick) => string,
  clock: WallClock
): GanttAxis {
  const { from, to } = axis;
  return axisOf(
    from,
    to,
    axisTicksFor(width, rem),
    clock,
    (tick) => ((widthOf(wordsOf(tick), 0.75) + rem / 4) / width) * (to - from)
  );
}

export type GanttPart =
  | { readonly kind: "cycle"; readonly rows: readonly GanttRow[] }
  | { readonly kind: "facts" | "label" | "third"; readonly row: GanttRow };

/** What the chart is drawn from: its layout, the words of its rows, and its caller's handlers. */
export interface GanttChartProps {
  readonly children: (part: GanttPart) => ReactNode;
  /** Whether the chart draws the row of `key`: every row unless the caller says otherwise. A
   *  cycle is drawn where any of its rows is. A row not drawn is still a row of the layout, so
   *  a row that waits on it names it. */
  readonly draws?: (key: string) => boolean;
  /** The heading over the rows' labels. */
  readonly heading: string;
  /** Whether the page takes Escape from a row before the chart is left. */
  readonly holdsEscape: boolean;
  /** `planChart`'s answer. */
  readonly layout: GanttLayout;
  /** Enter on a row, by the key of the row it stands for. */
  readonly onEnterRow: (key: string) => void;
  /** A row taking the focus, by the key of the row it stands for; and the focus leaving the
   *  chart, with `undefined` and where it went. */
  readonly onFocusRow: (key: string | undefined, to?: EventTarget | null) => void;
  /** The row the address names: the row a cycle's row stands for where it is one of its own. */
  readonly reveal: string | undefined;
  /** The marks a row's element spreads, by the key of the row it stands for. */
  readonly rowMarks: (key: string) => Readonly<Record<string, string>>;
  readonly thirdHeading?: string;
  /** The reader's time zone, which the ticks and the due mark name their times in. */
  readonly timeZone: string;
}

/** The chart's columns, as the prototype's `.prow` divides them: the row's label, the time, and
 *  the third column where the caller gives one; at 1240 px and below the checkpoint's narrower
 *  outer columns. At 760 px and below the head row is not drawn and each row is a card that lays
 *  its parts out itself (`BarRow`, `.pitem`). "And below" is one pixel over the width: Tailwind
 *  writes an arbitrary `max-[N]:` as `(width < N)`, so `max-[1241px]:` and `max-[761px]:` take
 *  1240 px and 760 px themselves, as the header's `(max-width: 760px)` does (`NodeRow.tsx`'s
 *  `NODE_ROW_LAYOUT`). */
const CHART_COLUMNS =
  "grid min-w-0 grid-cols-[330px_minmax(0,1fr)_320px] max-[1241px]:grid-cols-[260px_minmax(0,1fr)_220px]";

/** The chart's columns where the caller gives no third. */
const CHART_COLUMNS_TWO =
  "grid min-w-0 grid-cols-[330px_minmax(0,1fr)] max-[1241px]:grid-cols-[260px_minmax(0,1fr)]";

const CAP = `text-xs font-semibold ${pageQuietText}`;

const FOCUSED =
  "bg-page-step-tint shadow-[inset_3px_0_0_var(--color-page-step)] max-[761px]:bg-page-paper max-[761px]:shadow-[0_0_0_2px_var(--color-page-paper),0_0_0_4px_var(--color-page-ink)]";

/** The shapes an arrow may meet, in the order one is looked for where several meet it. */
const SHAPES = ["data-plan-bar", "data-plan-overrun", "data-plan-actual"] as const;

/** One arrow as the browser laid out the shapes it joins. */
interface DrawnLink {
  readonly arrow: GanttArrow;
  readonly d: string;
}

/** The arrows over the rows, and the box they are drawn in. */
interface DrawnLinks {
  readonly height: number;
  readonly paths: readonly DrawnLink[];
  readonly width: number;
}

const NO_LINKS: DrawnLinks = { height: 0, paths: [], width: 0 };

/** No rows: what a row that started before the end of none says. */
const NO_ROWS: readonly GanttRow[] = [];

/** The dash of an arrow whose actual times break its order, so its colour is not all that tells
 *  it from the other arrows. */
const WARNING_DASH = "5 3";

/** The box of the first shape of `row` whose `side` is `at`, where one is drawn. */
function shapeAt(
  row: HTMLElement | undefined,
  side: "data-from" | "data-to",
  at: number
): DOMRect | undefined {
  if (row === undefined) return undefined;
  const when = iso(at);
  for (const shape of SHAPES) {
    const found = row.querySelector(`[${shape}][${side}="${when}"]`);
    if (found !== null) return found.getBoundingClientRect();
  }
  return undefined;
}

/** Whether two arrows are drawn alike. */
function sameArrow(one: GanttArrow, other: GanttArrow): boolean {
  return (
    one.from === other.from &&
    one.to === other.to &&
    one.fromAt === other.fromAt &&
    one.toAt === other.toAt &&
    one.warning === other.warning
  );
}

function useLetGo(onLeave: () => void): (tree: HTMLElement) => void {
  const left = useRef<HTMLElement | null>(null);
  const following = useRef<Following | undefined>(undefined);
  useEffect(() => {
    const release = () => {
      following.current?.stop();
      following.current = undefined;
      const tree = left.current;
      left.current = null;
      if (tree !== null && !tree.contains(document.activeElement)) onLeave();
    };
    const pressed = (event: PointerEvent) => {
      following.current ??= followPresses(release);
      following.current.press(event);
    };
    const escaped = (event: KeyboardEvent) => {
      if (event.key === "Escape") release();
    };
    const listening = new AbortController();
    const options = { capture: true, signal: listening.signal };
    document.addEventListener("pointerdown", pressed, options);
    window.addEventListener("keydown", escaped, options);
    return () => {
      listening.abort();
      following.current?.stop();
      following.current = undefined;
    };
  }, [onLeave]);
  return useCallback(
    (tree: HTMLElement) => {
      if (following.current === undefined) {
        left.current = null;
        onLeave();
      } else {
        left.current = tree;
      }
    },
    [onLeave]
  );
}

export function GanttChart({
  children: draw,
  draws,
  heading,
  holdsEscape,
  layout,
  onEnterRow,
  onFocusRow,
  reveal,
  rowMarks,
  thirdHeading,
  timeZone,
}: GanttChartProps): ReactNode {
  const chart = useRef<HTMLDivElement | null>(null);
  const axisColumn = useRef<HTMLDivElement | null>(null);
  const columns = thirdHeading === undefined ? CHART_COLUMNS_TWO : CHART_COLUMNS;
  // The places the chart draws, in the layout's order.
  const places = useMemo(
    () =>
      layout.rows.flatMap((line): DrawnPlace[] => {
        if (line.kind === "row") {
          return draws === undefined || draws(line.row.key)
            ? [{ key: line.row.key, line, stands: line.row.key }]
            : [];
        }
        const stands = (line.rows.find((row) => row.key === reveal) ?? line.rows[0])?.key;
        return stands === undefined ||
          (draws !== undefined && !line.rows.some((row) => draws(row.key)))
          ? []
          : [{ key: line.rows.map((row) => row.key).join(" "), line, stands }];
      }),
    [draws, layout.rows, reveal]
  );
  // Every row of the layout by its key, drawn or not, for the label of a row another waits on.
  const rowOf = useMemo(
    () =>
      new Map(
        layout.rows.flatMap((line) =>
          (line.kind === "row" ? [line.row] : line.rows).map((row) => [row.key, row] as const)
        )
      ),
    [layout.rows]
  );
  const [focused, setFocused] = useState<string | undefined>(undefined);
  const [stop, setStop] = useState<string | undefined>(undefined);
  const tabStop = places.some((place) => place.key === stop)
    ? stop
    : (
        places.find((place) => place.stands === reveal) ??
        places.find((place) => place.line.kind === "row") ??
        places[0]
      )?.key;
  const takeFocus = (place: DrawnPlace): void => {
    setFocused(place.key);
    setStop(place.key);
    onFocusRow(place.stands);
  };
  // The chart lets go of its focused row: its mark and its heavier arrows go as the outline's row
  // lets go of its look. A focus moving within the chart is no leave.
  const leave = useCallback(() => setFocused(undefined), []);
  const letGo = useLetGo(leave);
  const blur = (event: FocusEvent<HTMLDivElement>): void => {
    const to = event.relatedTarget;
    if (to instanceof Node && event.currentTarget.contains(to)) return;
    letGo(event.currentTarget);
    onFocusRow(undefined, to);
  };

  // The arrows, from where the browser laid the rows out, read again whenever the chart's box
  // changes. An arrow whose row is not drawn, or no shape of which meets its end, is not drawn.
  const [links, setLinks] = useState<DrawnLinks>(NO_LINKS);
  const arrows = layout.arrows;
  useLayoutEffect(() => {
    const element = chart.current;
    if (element === null) return;
    const measure = () => {
      const frame = element.getBoundingClientRect();
      const drawn = [...element.querySelectorAll<HTMLElement>(CHART_ROW)];
      const rowsByKey = new Map<string, HTMLElement>();
      places.forEach((place, index) => {
        const row = drawn[index];
        if (place.line.kind === "row" && row !== undefined) rowsByKey.set(place.key, row);
      });
      const paths = arrows.flatMap((arrow): DrawnLink[] => {
        const from = shapeAt(rowsByKey.get(arrow.from), "data-to", arrow.fromAt);
        const to = shapeAt(rowsByKey.get(arrow.to), "data-from", arrow.toAt);
        if (from === undefined || to === undefined) return [];
        const x1 = from.right - frame.left;
        const y1 = from.top - frame.top + from.height / 2;
        const x2 = to.left - frame.left;
        const y2 = to.top - frame.top + to.height / 2;
        const bend = Math.max(18, (x2 - x1) / 2);
        return [
          { arrow, d: `M${x1} ${y1} C${x1 + bend} ${y1} ${x2 - bend} ${y2} ${x2 - 1} ${y2}` },
        ];
      });
      // A pass that finds every arrow where it was keeps the arrows held, and draws nothing anew.
      setLinks((previous) =>
        previous.height === frame.height &&
        previous.width === frame.width &&
        previous.paths.length === paths.length &&
        paths.every((path, index) => {
          const held = previous.paths[index];
          return held !== undefined && held.d === path.d && sameArrow(held.arrow, path.arrow);
        })
          ? previous
          : { height: frame.height, paths, width: frame.width }
      );
    };
    measure();
    if (typeof ResizeObserver === "undefined") return;
    const resized = new ResizeObserver(measure);
    resized.observe(element);
    return () => resized.disconnect();
  }, [arrows, places]);

  useGanttKeys({ chart, holdsEscape, onEnterRow, places });

  const { due, now } = layout;
  const date = useMemo(
    () => new Intl.DateTimeFormat(undefined, { day: "numeric", month: "short", timeZone }),
    [timeZone]
  );
  const dueDate = due === undefined ? undefined : date.format(due - 1);
  const wordsOf = useMemo(() => {
    const hour = new Intl.DateTimeFormat(undefined, {
      hour: "2-digit",
      hourCycle: "h23",
      minute: "2-digit",
      timeZone,
    });
    return (tick: GanttTick) => (tick.day ? date : hour).format(tick.at);
  }, [date, timeZone]);
  const box = useOneLineBox(axisColumn);
  const axis = useMemo(
    () =>
      box === undefined ? layout.axis : axisFor(layout.axis, box, wordsOf, wallClock(timeZone)),
    [box, layout.axis, timeZone, wordsOf]
  );
  // The instants a row's times are written in: the date and the hour in the reader's zone.
  const when = useMemo(() => {
    const format = new Intl.DateTimeFormat(undefined, {
      day: "numeric",
      hour: "2-digit",
      hourCycle: "h23",
      minute: "2-digit",
      month: "short",
      timeZone,
    });
    return (at: number) => format.format(at);
  }, [timeZone]);
  // The rows each row started before the end of: the rows of its warning arrows.
  const startedEarly = useMemo(() => {
    const early = new Map<string, GanttRow[]>();
    for (const arrow of layout.arrows) {
      const before = rowOf.get(arrow.from);
      if (!arrow.warning || before === undefined) continue;
      early.set(arrow.to, [...(early.get(arrow.to) ?? []), before]);
    }
    return early;
  }, [layout.arrows, rowOf]);
  return (
    <div
      className={`relative min-w-0 rounded-lg border pb-2 max-[761px]:rounded-none max-[761px]:border-0 max-[761px]:pb-0 ${pageLineBorder} ${pagePaperBg}`}
      data-plan-chart=""
      ref={chart}
    >
      {/* The head row's columns are the rows' heading, the axis and the third column's heading:
          the axis is drawn in a cell of its own, as tall as the row, which holds it as a row's
          track holds its own, so the third heading stands over its column and every line of the
          axis inside the time's column. */}
      <div className={`${columns} min-h-14 items-center max-[761px]:hidden`} data-plan-head="">
        <span className={`px-3 ${CAP}`} {...pageChrome}>
          {heading}
        </span>
        <div className="relative min-w-0 self-stretch" ref={axisColumn}>
          <AxisHead axis={axis} due={due} dueDate={dueDate} now={now} wordsOf={wordsOf} />
        </div>
        {thirdHeading === undefined ? null : (
          <span className={`px-3 ${CAP}`} {...pageChrome}>
            {thirdHeading}
          </span>
        )}
      </div>
      <div aria-label={CONTROL_LABELS.tree} className="min-w-0" onBlur={blur} role="tree">
        {places.map((place) =>
          place.line.kind === "cycle" ? (
            <CycleRow
              cycle={place.line}
              cycleKey={place.key}
              focused={focused === place.key}
              key={place.key}
              marks={rowMarks(place.stands)}
              onFocus={() => takeFocus(place)}
              tabStop={tabStop === place.key}
            >
              {draw}
            </CycleRow>
          ) : (
            <BarRow
              axis={axis}
              bars={place.line}
              columns={columns}
              due={due}
              dueDate={dueDate}
              focused={focused === place.key}
              key={place.key}
              marks={rowMarks(place.stands)}
              now={now}
              onFocus={() => takeFocus(place)}
              startedEarly={startedEarly.get(place.key) ?? NO_ROWS}
              tabStop={tabStop === place.key}
              third={thirdHeading !== undefined}
              waitsOn={
                place.line.reason?.kind === "waits" ? rowOf.get(place.line.reason.key) : undefined
              }
              when={when}
            >
              {draw}
            </BarRow>
          )
        )}
      </div>
      {/* Decoration over the rows: each row's facts and times say what it waits on and which row
          it started before the end of. The arrows of the row the reader is on are drawn heavier
          in the step's colour, an arrow whose actual times break its order in the page's orange
          and dashed, and the rest in the quiet grey. */}
      <svg
        aria-hidden="true"
        className="pointer-events-none absolute top-0 left-0 overflow-visible max-[761px]:hidden"
        data-plan-links=""
        height={links.height}
        width={links.width}
      >
        {links.paths.map(({ arrow, d }) => {
          const mine = focused !== undefined && (arrow.from === focused || arrow.to === focused);
          return (
            <path
              className={
                arrow.warning ? pageGanttLinkWarning : mine ? pageGanttLinkFocused : pageGanttLink
              }
              d={d}
              data-from={iso(arrow.fromAt)}
              data-plan-link={`${arrow.from} ${arrow.to}`}
              {...(arrow.warning ? { "data-plan-link-warning": "" } : {})}
              data-to={iso(arrow.toAt)}
              fill="none"
              key={`${arrow.from} ${arrow.to}`}
              strokeDasharray={arrow.warning ? WARNING_DASH : undefined}
              strokeWidth={mine ? 2 : 1.4}
            />
          );
        })}
      </svg>
    </div>
  );
}

/**
 * One cycle's row of the chart: the caller's line for the rows that depend on each other, and a
 * row the focus stands on as it does on a bar row. It stands for one of its rows - the one the
 * address names where it is one of the cycle's, else its first - whose marks it spreads
 * (`marks`), so the page's `[data-node-row]` readers reach it as any row.
 * `data-plan-cycle-row` holds every row's key, one space between two (`cycleKey`). It places
 * itself on screen as an outline row does (`useRowOnScreen`), and its focus is marked as a bar
 * row's is, not by colour alone.
 */
function CycleRow({
  children: draw,
  cycle,
  cycleKey,
  focused,
  marks,
  onFocus,
  tabStop,
}: {
  children: GanttChartProps["children"];
  cycle: GanttCycle;
  cycleKey: string;
  focused: boolean;
  marks: Readonly<Record<string, string>>;
  onFocus: () => void;
  tabStop: boolean;
}): ReactNode {
  const ref = useRef<HTMLDivElement | null>(null);
  const press = useRowOnScreen(ref, focused);
  return (
    <div
      aria-level={1}
      className={`border-t px-3 pt-2 outline-none max-[761px]:border-0 max-[761px]:px-0 ${pageLineBorder} ${
        focused ? FOCUSED : ""
      }`}
      {...marks}
      data-plan-cycle-row={cycleKey}
      onFocus={onFocus}
      onPointerDown={press}
      ref={ref}
      role="treeitem"
      tabIndex={tabStop ? 0 : -1}
    >
      {draw({ kind: "cycle", rows: cycle.rows })}
    </div>
  );
}

/** What a row that draws no planned bar says in its track (R2): "Waits on" and the label of the
 *  row it waits on; its end and that its start is not recorded; that it never ran and when the
 *  issue closed; that no time is recorded for it; or "No estimate". */
function Reason({
  bars,
  children: draw,
  waitsOn,
  when,
}: {
  bars: GanttBars;
  children: GanttChartProps["children"];
  waitsOn: GanttRow | undefined;
  when: (at: number) => string;
}): ReactNode {
  const { reason } = bars;
  if (reason === undefined) return null;
  if (reason.kind === "no-estimate") return <span {...pageChrome}>{PLAN_WORDS.no_estimate}</span>;
  if (reason.kind === "no-time") return <span {...pageChrome}>{PLAN_WORDS.no_time}</span>;
  if (reason.kind === "no-start") {
    return (
      <>
        <span {...pageChrome}>{PLAN_WORDS.ended}</span>{" "}
        <span {...authorText}>{when(reason.end)}</span>
        <span {...pageChrome}>{PLAN_WORDS.start_not_recorded}</span>
      </>
    );
  }
  if (reason.kind === "not-run") {
    return (
      <>
        <span {...pageChrome}>{PLAN_WORDS.not_run}</span>{" "}
        <span {...authorText}>{when(reason.closed)}</span>
      </>
    );
  }
  return (
    <>
      <span {...pageChrome}>{PLAN_WORDS.waits_on}</span>{" "}
      {waitsOn === undefined ? reason.key : draw({ kind: "label", row: waitsOn })}
    </>
  );
}

/** What a row says of its shapes, which are hidden from a screen reader: when its actual bar
 *  started and ended, that it is past its planned end where it draws an overrun, and the label of
 *  each row it started before the end of; nothing where it has none of these. A row whose end is
 *  known and whose start is not says its end in its track (`Reason`). At 760 px and below its
 *  parts join the card's line after the facts. A space stands between two parts, so the row's
 *  name reads them apart; the line's flex box draws no space of its own there. */
function RowTimes({
  bars,
  children: draw,
  startedEarly,
  when,
}: {
  bars: GanttBars;
  children: GanttChartProps["children"];
  startedEarly: readonly GanttRow[];
  when: (at: number) => string;
}): ReactNode {
  const { actual, end, overrun, row } = bars;
  const ended = actual === undefined || row.end === undefined ? undefined : end;
  const parts = [
    ...(actual === undefined
      ? []
      : [
          <span key="started">
            <span {...pageChrome}>{PLAN_WORDS.started}</span>{" "}
            <span {...authorText}>{when(actual.from)}</span>
          </span>,
        ]),
    ...(ended === undefined
      ? []
      : [
          <span key="ended">
            <span {...pageChrome}>{PLAN_WORDS.ended}</span>{" "}
            <span {...authorText}>{when(ended)}</span>
          </span>,
        ]),
    ...(overrun === undefined
      ? []
      : [
          <span key="overrun" {...pageChrome}>
            {PLAN_WORDS.past_planned_end}
          </span>,
        ]),
    ...startedEarly.map((before) => (
      <span key={`early ${before.key}`}>
        <span {...pageChrome}>{PLAN_WORDS.started_before_end_of}</span>{" "}
        {draw({ kind: "label", row: before })}
      </span>
    )),
  ];
  if (parts.length === 0) return null;
  return (
    <p
      className={`mt-px flex min-w-0 flex-wrap gap-x-2 text-xs ${pageQuietText} max-[761px]:contents`}
      data-plan-times=""
    >
      {parts.flatMap((part, index) => (index === 0 ? [part] : [" ", part]))}
    </p>
  );
}

/**
 * One row of the chart (the prototype's `.prow`, and its `.pitem` card at 760 px and below): its
 * words - its label, its line of facts and the line of its times - its track, and the third
 * column. The row's name is what it draws, which begins with its label. The track draws the row's
 * shapes on the chart's one axis, its reason where it draws no planned bar, the axis's lines, the
 * now line and the due mark.
 *
 * At 761 px and above the row is the chart's columns. At 760 px and below it is one card that
 * draws, from the top, the label, the track, and one line, wrapping where it must, with the facts
 * and the third column. Each part is drawn once, in the order the row's name reads them: the card
 * is a wrapping flex box, the columns' own boxes give their parts to it (`display: contents`),
 * and the label and the track each take a line of their own ahead of the rest (`order`), so the
 * track is the one part drawn out of the document's order. It stands 8 px under the label and over
 * the line under it: 4 px of its own margin and the card's 4 px between two lines, which also
 * separates the facts' lines where they wrap.
 *
 * A focus inside the row, on one of its links as well as on the row, takes the focus for it
 * (`GanttChart`). The focused row places itself on screen, clear of the band that stays at the
 * top, and a press on it is left where the reader pressed, as on an outline row
 * (`NodeRow.tsx`'s `useRowOnScreen`).
 */
function BarRow({
  axis,
  bars,
  children: draw,
  columns,
  due,
  dueDate,
  focused,
  marks,
  now,
  onFocus,
  startedEarly,
  tabStop,
  third,
  waitsOn,
  when,
}: {
  axis: GanttAxis;
  bars: GanttBars;
  children: GanttChartProps["children"];
  columns: string;
  due: number | undefined;
  dueDate: string | undefined;
  focused: boolean;
  marks: Readonly<Record<string, string>>;
  now: number;
  onFocus: () => void;
  /** The rows it started before the end of: the rows of its arrows in the warning colour. */
  startedEarly: readonly GanttRow[];
  tabStop: boolean;
  third: boolean;
  /** The row it waits on, where it draws no planned bar for want of that row's end. */
  waitsOn: GanttRow | undefined;
  /** An instant in the words of the reader's zone. */
  when: (at: number) => string;
}): ReactNode {
  const { actual, end, overrun, planned, reason, row } = bars;
  const ref = useRef<HTMLDivElement | null>(null);
  const press = useRowOnScreen(ref, focused);
  return (
    <div
      aria-level={1}
      className={`${columns} min-h-[54px] items-center border-t outline-none max-[761px]:my-2 max-[761px]:flex max-[761px]:flex-wrap max-[761px]:gap-x-2 max-[761px]:gap-y-1 max-[761px]:rounded-lg max-[761px]:border max-[761px]:border-l-4 max-[761px]:border-l-page-step max-[761px]:px-3 max-[761px]:py-2 ${pageLineBorder} ${
        focused ? FOCUSED : ""
      }`}
      {...marks}
      data-plan-bar-row={row.key}
      {...(end === undefined ? {} : { "data-plan-end": iso(end) })}
      {...(reason === undefined ? {} : { "data-plan-reason": reason.kind })}
      {...(reason?.kind === "waits" ? { "data-plan-waits-on": reason.key } : {})}
      onFocus={onFocus}
      onPointerDown={press}
      ref={ref}
      role="treeitem"
      tabIndex={tabStop ? 0 : -1}
    >
      <div className="min-w-0 px-3 py-2 max-[761px]:contents">
        <p
          className={`text-sm leading-prose break-words ${pageInkText} max-[761px]:-order-2 max-[761px]:min-w-0 max-[761px]:basis-full`}
          data-node-words=""
        >
          {draw({ kind: "label", row })}
        </p>
        <p
          className={`mt-px flex min-w-0 flex-wrap gap-x-2 text-xs ${pageQuietText} max-[761px]:contents`}
          data-plan-facts=""
        >
          {draw({ kind: "facts", row })}
        </p>
        <RowTimes bars={bars} startedEarly={startedEarly} when={when}>
          {draw}
        </RowTimes>
      </div>
      <div
        className="relative h-[54px] min-w-0 max-[761px]:-order-1 max-[761px]:my-1 max-[761px]:h-auto max-[761px]:min-h-7 max-[761px]:basis-full max-[761px]:rounded-md max-[761px]:bg-page-mark"
        data-plan-track=""
      >
        <AxisGrid axis={axis} />
        {overrun === undefined ? null : (
          <span
            aria-hidden="true"
            className={`absolute top-[18px] block h-1 ${pageGanttOverrun} max-[761px]:top-1.5`}
            data-from={iso(overrun.from)}
            data-plan-overrun={row.key}
            data-to={iso(overrun.to)}
            style={spanStyle(axis, overrun)}
          />
        )}
        {planned === undefined ? null : (
          <span
            aria-hidden="true"
            className={`absolute top-3 block h-4 rounded-xs border-[1.5px] border-solid ${pageGanttPlanned} max-[761px]:top-0.5 max-[761px]:h-3`}
            data-from={iso(planned.from)}
            data-plan-bar={row.key}
            data-to={iso(planned.to)}
            style={spanStyle(axis, planned)}
          />
        )}
        {actual === undefined ? null : (
          <span
            aria-hidden="true"
            className={`absolute top-8 block h-2 rounded-xs ${pageGanttActual} max-[761px]:top-[18px]`}
            data-from={iso(actual.from)}
            data-plan-actual={row.key}
            data-to={iso(actual.to)}
            style={spanStyle(axis, actual)}
          />
        )}
        {reason === undefined ? null : (
          <span
            className={`absolute top-3 right-0 left-0 block truncate px-1 text-xs ${pageMutedText} max-[761px]:top-0`}
            data-plan-track-reason=""
          >
            <span
              className={`relative z-(--layer-rail-overlap) ${focused ? "bg-page-step-tint" : pagePaperBg} max-[761px]:bg-page-mark`}
            >
              <Reason bars={bars} waitsOn={waitsOn} when={when}>
                {draw}
              </Reason>
            </span>
          </span>
        )}
        <TimeMarks axis={axis} due={due} dueDate={dueDate} now={now} />
      </div>
      {third ? (
        <div
          className="flex min-w-0 flex-wrap items-start gap-1 px-3 py-2 max-[761px]:contents"
          data-plan-serves=""
        >
          {draw({ kind: "third", row })}
        </div>
      ) : null}
    </div>
  );
}
