import {
  type ReactNode,
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";

import {
  pageFocusedRow,
  pageGanttLink,
  pageGanttLinkFocused,
  pageGanttPlanned,
  pageHairBorder,
  pagePaperBg,
  pageTimelineLate,
} from "../../../theme/classes";
import { pageInkText, pageLineBorder, pageQuietText } from "../../../theme/shell-classes";
import { useReleaseFocus } from "../IssueTree";
import { useRowOnScreen } from "../NodeRow";
import { type OneLineBox, useOneLineBox } from "../one-line";
import { pageChrome } from "../page-structure";
import { CONTROL_LABELS } from "../page-words";
import { AxisGrid, AxisHead, iso, spanStyle, TimeMarks } from "./GanttTimeMarks";
import { CHART_ROW, type DrawnPlace, useGanttKeys } from "./gantt-keys";
import type { GanttArrow, GanttBars, GanttLayout } from "./gantt-rows";
import { axisOf, type GanttAxis, type GanttTick, type WallClock, wallClock } from "./gantt-time";
import type { GanttRow } from "./plan-order";

/**
 * The Gantt chart draws rows of its own type (`GanttRow`) on one time axis, as its caller lays
 * them out (`GanttLayout`). The Plan view draws the issue's timeline with it (`timeline/
 * Timeline.tsx`). Its caller hands it the parts of each row (`children`, by the part of the row),
 * the handlers of a row's focus and of its press (`onFocusRow`, `onEnterRow`), and the landing on
 * the row the address names (`land`, `onLand`). Its keys are `useGanttKeys` (`gantt-keys.ts`),
 * and its axis's words and time marks are drawn by `GanttTimeMarks.tsx`.
 *
 * The chart draws its head row, the caller's strips where it gives any, then its rows in the
 * layout's order, with the arrows over them. The head row's groups are, in this order: the
 * heading over the rows' labels; and the axis, with the words of each tick along its foot, "Due"
 * and the date along its top, "Now" under them, and the expected finish under "Now". A row's
 * groups are, in this order: its words, which are its label, its facts and its details where the
 * caller opens them; and its track.
 *
 * The track draws, on the chart's one axis: the axis's lines; the time still expected of the
 * row, the step's tint inside a solid rule, or solid in the failed colour where it makes the
 * issue late; the caller's own shapes (`track`); the finish line, the now line and the due mark.
 * Every shape is at least a few pixels wide and cut at the axis's ends (`spanStyle`). Each arrow
 * runs from the end of the row depended on across to just inside the start of the dependent,
 * then straight up or down to it, measured from where the browser laid out the shapes it joins;
 * its upright keeps clear of the now, due and finish lines. At rest the chart draws the arrows
 * the layout marks `rest`, and every arrow into the row the reader points at or stands on; that
 * row's arrows are heavier. A row's label takes two lines at most until its details are open
 * (`open`). The head row names the axis's ticks in the reader's time zone - a tick at the start of
 * a day by its date, each other by its hour - and "Now", "Due" and the finish with the date at
 * their lines, each ending at its line; a due mark or finish past the axis's end stands at that
 * end as a button that shows all the time (`onShowAll`).
 *
 * Each shape the arrows meet carries `data-plan-bar`, `data-plan-actual` or `data-plan-overrun`,
 * each with `data-from` and `data-to`; the chart's own planned shape is `data-plan-bar`, with
 * `data-plan-late` where it is late. The head row's marks carry `data-plan-now`, `data-plan-due`,
 * `data-plan-finish` and each tick's `data-plan-tick`, each with `data-at`; and each arrow
 * `data-plan-link` (its two rows' keys), `data-from` and `data-to`. Each row element carries
 * `data-plan-bar-row`, its key. Each time is an instant as `Date.prototype.toISOString` writes
 * it.
 *
 * The chart measures its head row's axis column and lays the axis's ticks for it (`axisFor`): at
 * most one for each 3 rem of it and never more than 12 (`axisTicksFor`), each with room for its
 * words. Until it has measured one, the ticks are `layout`'s own.
 *
 * It is a tree, named as the outline is, and its rows are its items: the outline's own keys work
 * it, under the ids the outline registers them with (`useTreeKeymap.ts`), so `?` names each once.
 * Tab from the page itself enters the chart at its one tab stop, the arrows and `j`/`k` reach the
 * rows in order, Home and End the first and the last row, `f` steps through the focused row's
 * links and runs, Escape gives a row back from its link and leaves the chart from the row, and
 * Enter, Space and a press on a row are the caller's (`onEnterRow`). A focus anywhere inside a
 * row - the row's own, or a link of it that a pointer went down on - is the focus on that row:
 * the row takes the page's focused look (`pageFocusedRow`), the heavier arrows, the caller's
 * `onFocusRow` and the Tab stop, and the keys, which find the row that holds the focus, move from
 * there. The focus leaving the chart lets go of its row as the outline's rows do (`IssueTree.tsx`'s
 * `useReleaseFocus`), and tells the caller (`onLeave`).
 *
 * The one Tab stop is the row the reader last stood on, else the row the address names, else the
 * first row. Each row places itself on screen as an outline row does (`NodeRow.tsx`'s
 * `useRowOnScreen`), so the keys move the focus without the browser's own scroll.
 *
 * At 761 px and above each group is a column of the chart (`CHART_COLUMNS`). At 760 px and below
 * the head row and the arrows are not drawn, and each row is one card on which its groups wrap:
 * from the top, the label on a line of its own, the track with its shapes and time marks, then
 * its facts and its details. Due words have their own band in the track so no shape can cover
 * them.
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
  | {
      readonly kind: "details" | "facts" | "label" | "track";
      readonly row: GanttRow;
    }
  | {
      readonly kind: "label" | "track";
      readonly strip: string;
    };

/** What the chart is drawn from: its layout, the parts of its rows, and its caller's handlers. */
export interface GanttChartProps {
  readonly children: (part: GanttPart) => ReactNode;
  /** The heading over the rows' labels. */
  readonly heading: string;
  /** Whether the page takes Escape from a row before the chart is left. */
  readonly holdsEscape: boolean;
  /** The row the address names while it is the chart's to put the focus on. */
  readonly land: string | undefined;
  /** The row whose details are open: its label is drawn whole, every other row's in two lines. */
  readonly open?: string | undefined;
  readonly layout: GanttLayout;
  /** Enter, Space or a press on a row, by the row's key. */
  readonly onEnterRow: (key: string) => void;
  /** A row taking the focus, by its key. */
  readonly onFocusRow: (key: string) => void;
  /** Lands on `row`, the element of the row the address names (`land`), by that row's key. */
  readonly onLand: (row: HTMLElement, key: string) => void;
  /** The focus leaving the chart. */
  readonly onLeave?: (() => void) | undefined;
  /** A press on a head mark that stands past the axis's end. */
  readonly onShowAll?: (() => void) | undefined;
  /** The head row's word at the now line: "Now" unless the caller says otherwise. */
  readonly nowWords?: string | undefined;
  /** The row the address names. */
  readonly reveal: string | undefined;
  /** The marks a row's element spreads, by its key. */
  readonly rowMarks: (key: string) => Readonly<Record<string, string>>;
  /** Rows over the others, which no key reaches: each one's words and its track's own shapes. */
  readonly strips?: readonly string[] | undefined;
  /** The reader's time zone, which the ticks and the due mark name their times in. */
  readonly timeZone: string;
}

/** The chart's columns, as the prototype's `.prow` divides them: the row's words and the time;
 *  at 1240 px and below the checkpoint's narrower words column. At 760 px and below the head row
 *  is not drawn and each row is a card that lays its parts out itself (`BarRow`, `.pitem`). "And
 *  below" is one pixel over the width: Tailwind writes an arbitrary `max-[N]:` as `(width < N)`,
 *  so `max-[1241px]:` and `max-[761px]:` take 1240 px and 760 px themselves, as the header's
 *  `(max-width: 760px)` does (`NodeRow.tsx`'s `NODE_ROW_LAYOUT`). */
const CHART_COLUMNS =
  "grid min-w-0 grid-cols-[330px_minmax(0,1fr)] max-[1241px]:grid-cols-[260px_minmax(0,1fr)]";

const CAP = `text-xs font-semibold ${pageQuietText}`;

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

/** How far into its bar an arrow comes down, its head's height, and how far its upright keeps
 *  from the now, due and finish lines, in px. */
const ARROW_INSET = 4;
const ARROW_HEAD = 4;
const LINE_CLEARANCE = 5;
/** How far a press may move, in px, and still be a press on its row, not a drag. */
const PRESS_SLOP = 4;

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
    one.rest === other.rest
  );
}

/** Whether a press on `target` is a press on its row: not on a link or a button of it, and not
 *  the end of a selection of its words that the press made, one other than `before`, the words
 *  selected as it went down. */
function pressesRow(target: EventTarget | null, before: string | undefined): boolean {
  const selection = window.getSelection();
  return (
    target instanceof Element &&
    target.closest("a, button, input, [data-plan-control]") === null &&
    (selection?.type !== "Range" || selection.toString() === before)
  );
}

export function GanttChart({
  children: draw,
  heading,
  holdsEscape,
  land,
  layout,
  nowWords,
  onEnterRow,
  onFocusRow,
  onLand,
  onLeave,
  onShowAll,
  open,
  reveal,
  rowMarks,
  strips = [],
  timeZone,
}: GanttChartProps): ReactNode {
  const chart = useRef<HTMLDivElement | null>(null);
  const axisColumn = useRef<HTMLDivElement | null>(null);
  // The places the chart draws, in the layout's order.
  const places = useMemo(
    () =>
      layout.rows.map((line): DrawnPlace => ({ key: line.row.key, line, stands: line.row.key })),
    [layout.rows]
  );
  const [focused, setFocused] = useState<string | undefined>(undefined);
  const [pointed, setPointed] = useState<string | undefined>(undefined);
  const [stop, setStop] = useState<string | undefined>(undefined);
  const tabStop = places.some((place) => place.key === stop)
    ? stop
    : (places.find((place) => place.stands === reveal) ?? places[0])?.key;
  const takeFocus = (place: DrawnPlace): void => {
    setFocused(place.key);
    setStop(place.key);
    onFocusRow(place.stands);
  };
  // The chart lets go of its focused row by its caller's rule: its mark and its heavier arrows go
  // as the outline's row lets go of its look. A focus moving within the chart is no leave.
  const leave = useCallback(() => {
    setFocused(undefined);
    onLeave?.();
  }, [onLeave]);
  const blur = useReleaseFocus({ editing: false, onLeave: leave });
  // The row the address names takes the focus by the caller's landing, once it is drawn.
  useEffect(() => {
    if (land === undefined) return;
    const index = places.findIndex((place) => place.stands === land);
    if (index === -1) return;
    const row = chart.current?.querySelectorAll<HTMLElement>(CHART_ROW).item(index) ?? null;
    if (row === null) return;
    onLand(row, land);
  }, [land, onLand, places]);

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
        if (row !== undefined) rowsByKey.set(place.key, row);
      });
      const lines = [
        ...(drawn[0]?.querySelectorAll(
          "[data-plan-track] [data-plan-now], [data-plan-track] [data-plan-due], [data-plan-track] [data-plan-finish-line]"
        ) ?? []),
      ].map((line) => line.getBoundingClientRect().left - frame.left);
      const clear = (x: number): number => {
        let held = x;
        let near = lines.find((line) => Math.abs(held - line) < LINE_CLEARANCE);
        while (near !== undefined) {
          held = Math.ceil(near + LINE_CLEARANCE);
          near = lines.find((line) => Math.abs(held - line) < LINE_CLEARANCE);
        }
        return held;
      };
      const paths = arrows.flatMap((arrow): DrawnLink[] => {
        const from = shapeAt(rowsByKey.get(arrow.from), "data-to", arrow.fromAt);
        const to = shapeAt(rowsByKey.get(arrow.to), "data-from", arrow.toAt);
        if (from === undefined || to === undefined) return [];
        const x1 = Math.round(from.right - frame.left);
        const y1 = Math.round(from.top - frame.top + from.height / 2);
        const x = clear(Math.max(x1 + ARROW_INSET, Math.round(to.left - frame.left + ARROW_INSET)));
        const down = to.top > from.top;
        const end = Math.round(down ? to.top - frame.top - 1 : to.bottom - frame.top + 1);
        const head = down ? end - ARROW_HEAD : end + ARROW_HEAD;
        return [
          {
            arrow,
            d: `M${x1} ${y1}H${x}V${end}M${x - 3} ${head}L${x} ${end}L${x + 3} ${head}`,
          },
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

  const { due, finish, now } = layout;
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
  const active = pointed ?? focused;
  return (
    <div
      className={`relative min-w-0 rounded-lg border pb-2 max-[761px]:rounded-none max-[761px]:border-0 max-[761px]:pb-0 ${pageLineBorder} ${pagePaperBg}`}
      data-plan-chart=""
      ref={chart}
    >
      {/* The head row's columns are the rows' heading and the axis: the axis is drawn in a cell
          of its own, as tall as the row, which holds it as a row's track holds its own, so every
          line of the axis stands inside the time's column. */}
      <div
        className={`${CHART_COLUMNS} ${finish === undefined ? "min-h-14" : "min-h-[4.75rem]"} items-center max-[761px]:hidden`}
        data-plan-head=""
      >
        <span className={`px-3 ${CAP}`} {...pageChrome}>
          {heading}
        </span>
        <div className="relative min-w-0 self-stretch" ref={axisColumn}>
          <AxisHead
            axis={axis}
            due={due}
            dueDate={dueDate}
            finish={finish}
            now={now}
            nowWords={nowWords}
            onShowAll={onShowAll}
            wordsOf={wordsOf}
          />
        </div>
      </div>
      {strips.map((strip, index) => (
        <div
          className={`${CHART_COLUMNS} items-stretch border-t max-[761px]:flex max-[761px]:flex-col max-[761px]:items-stretch max-[761px]:border-0 ${pageLineBorder}`}
          data-plan-strip={strip}
          key={strip}
        >
          <div className="min-w-0 px-3 py-2 text-sm max-[761px]:px-0">
            {draw({ kind: "label", strip })}
          </div>
          <div className="relative min-h-[54px] min-w-0 max-[761px]:min-h-10">
            <AxisGrid axis={axis} />
            {draw({ kind: "track", strip })}
            <TimeMarks
              axis={axis}
              band={index === 0}
              due={due}
              dueDate={dueDate}
              finish={finish}
              now={now}
            />
          </div>
        </div>
      ))}
      <div aria-label={CONTROL_LABELS.tree} className="min-w-0" onBlur={blur} role="tree">
        {places.map((place, index) => (
          <BarRow
            axis={axis}
            band={strips.length === 0 && index === 0}
            bars={place.line}
            due={due}
            dueDate={dueDate}
            finish={finish}
            focused={focused === place.key}
            key={place.key}
            marks={rowMarks(place.stands)}
            now={now}
            onFocus={() => takeFocus(place)}
            onPoint={setPointed}
            onPress={() => onEnterRow(place.stands)}
            open={open === place.stands}
            tabStop={tabStop === place.key}
          >
            {draw}
          </BarRow>
        ))}
      </div>
      {/* Decoration over the rows: each row's words say what it waits on. The arrows of the row
          the reader is on are drawn heavier in the step's colour, and the rest in the quiet
          grey. */}
      <svg
        aria-hidden="true"
        className="pointer-events-none absolute top-0 left-0 overflow-visible max-[761px]:hidden"
        data-plan-links=""
        height={links.height}
        width={links.width}
      >
        {links.paths.map(({ arrow, d }) => {
          if (!arrow.rest && arrow.to !== active) return null;
          const mine = focused !== undefined && (arrow.from === focused || arrow.to === focused);
          return (
            <path
              className={mine ? pageGanttLinkFocused : pageGanttLink}
              d={d}
              data-from={iso(arrow.fromAt)}
              data-plan-link={`${arrow.from} ${arrow.to}`}
              data-to={iso(arrow.toAt)}
              fill="none"
              key={`${arrow.from} ${arrow.to}`}
              strokeWidth={mine ? 2 : 1.4}
            />
          );
        })}
      </svg>
    </div>
  );
}

const HEADING_ROW =
  "min-h-9 items-end border-t outline-none max-[761px]:mt-4 max-[761px]:block max-[761px]:border-t-0";
const CARD_ROW =
  "min-h-[54px] cursor-pointer items-stretch border-t outline-none max-[761px]:flex max-[761px]:flex-wrap max-[761px]:gap-x-2 max-[761px]:gap-y-1 max-[761px]:border-x max-[761px]:px-3 max-[761px]:py-2";
const CARD_PLACE = {
  alone: "max-[761px]:my-2 max-[761px]:rounded-lg max-[761px]:border-b",
  head: "max-[761px]:mt-2 max-[761px]:rounded-t-lg",
  inside: "",
  last: "max-[761px]:mb-2 max-[761px]:rounded-b-lg max-[761px]:border-b",
} as const;

/**
 * One row of the chart (the prototype's `.prow`, and its `.pitem` card at 760 px and below): its
 * words - its label, its facts, and its details where the caller opens them - and its track. The
 * row's name is its label and its facts; its details and its track stay inside it for a reader to
 * reach. The track draws the axis's lines, the
 * time still expected of the row, the caller's own shapes, the finish line, the now line and the
 * due mark.
 *
 * At 761 px and above the row is the chart's columns. At 760 px and below it is one card that
 * draws, from the top, the label, the track, the facts and the details. Each part is drawn once,
 * in the order the row's name reads them: the card is a wrapping flex box, the words column's box
 * gives its parts to it (`display: contents`), and the label and the track each take a line of
 * their own ahead of the rest (`order`), so the track is the one part drawn out of the document's
 * order.
 *
 * A focus inside the row, on one of its links as well as on the row, takes the focus for it
 * (`GanttChart`). A press on the row that is not on one of its links or buttons and lifts within
 * `PRESS_SLOP` of where it went down, or Space on the row, is the caller's (`onPress`); a press
 * that moves further is a drag. The focused row places itself on screen, clear of the band
 * that stays at the top, and a press on it is left where the reader pressed, as on an outline row
 * (`NodeRow.tsx`'s `useRowOnScreen`).
 */
function BarRow({
  axis,
  band,
  bars,
  children: draw,
  due,
  dueDate,
  finish,
  focused,
  marks,
  now,
  onFocus,
  onPoint,
  onPress,
  open,
  tabStop,
}: {
  axis: GanttAxis;
  band: boolean;
  bars: GanttBars;
  children: GanttChartProps["children"];
  due: number | undefined;
  dueDate: string | undefined;
  finish: GanttLayout["finish"];
  focused: boolean;
  marks: Readonly<Record<string, string>>;
  now: number;
  onFocus: () => void;
  onPoint: (key: string | undefined) => void;
  onPress: () => void;
  open: boolean;
  tabStop: boolean;
}): ReactNode {
  const { heading = false, late = false, member, planned, row, summary } = bars;
  const step = member === undefined ? "" : "max-[761px]:pl-6";
  const ref = useRef<HTMLDivElement | null>(null);
  const press = useRowOnScreen(ref, focused);
  const down = useRef<
    { readonly selected: string; readonly x: number; readonly y: number } | undefined
  >(undefined);
  const plannedStyle = planned === undefined ? undefined : spanStyle(axis, planned);
  const details = draw({ kind: "details", row });
  const nameId = `plan-row-${encodeURIComponent(row.key)}`;
  return (
    <div
      aria-labelledby={`${nameId}-words ${nameId}-facts`}
      aria-level={member === undefined ? 1 : 2}
      className={`${CHART_COLUMNS} ${
        heading
          ? HEADING_ROW
          : `${CARD_ROW} ${CARD_PLACE[summary === "open" ? "head" : (member ?? "alone")]}`
      } ${summary === undefined || focused ? "" : "bg-page-mark"} ${
        summary === undefined ? pageLineBorder : pageHairBorder
      } ${focused ? pageFocusedRow : ""}`}
      {...marks}
      data-plan-member={member}
      data-plan-summary={summary}
      data-plan-bar-row={row.key}
      onClick={(event) => {
        const from = down.current;
        down.current = undefined;
        if (
          from !== undefined &&
          (Math.abs(event.clientX - from.x) > PRESS_SLOP ||
            Math.abs(event.clientY - from.y) > PRESS_SLOP)
        )
          return;
        if (pressesRow(event.target, from?.selected)) onPress();
      }}
      onFocus={onFocus}
      onKeyDown={(event) => {
        if (event.key !== " " || event.target !== event.currentTarget) return;
        event.preventDefault();
        onPress();
      }}
      onPointerDown={(event) => {
        down.current =
          event.button === 0
            ? {
                selected: window.getSelection()?.toString() ?? "",
                x: event.clientX,
                y: event.clientY,
              }
            : undefined;
        press();
      }}
      onPointerEnter={() => onPoint(row.key)}
      onPointerLeave={() => onPoint(undefined)}
      ref={ref}
      role="treeitem"
      tabIndex={tabStop ? 0 : -1}
    >
      <div
        className={`min-w-0 py-2 pr-3 ${member === undefined ? "pl-3" : "pl-8"} max-[761px]:contents`}
      >
        <p
          className={`text-sm leading-prose break-words ${pageInkText} ${open ? "" : "line-clamp-2"} max-[761px]:-order-2 max-[761px]:min-w-0 max-[761px]:basis-full ${step}`}
          data-node-words=""
          id={`${nameId}-words`}
        >
          {draw({ kind: "label", row })}
        </p>
        <div
          className={`mt-px min-w-0 text-xs ${pageQuietText} max-[761px]:basis-full ${step}`}
          data-plan-facts=""
          id={`${nameId}-facts`}
        >
          {draw({ kind: "facts", row })}
        </div>
        {details === null || details === undefined ? null : (
          <div
            className={`mt-1 min-w-0 text-xs max-[761px]:basis-full ${step}`}
            data-plan-details=""
          >
            {details}
          </div>
        )}
      </div>
      {heading ? null : (
        <div
          className={`relative min-h-[54px] min-w-0 overflow-x-clip max-[761px]:-order-1 max-[761px]:my-1 max-[761px]:h-auto max-[761px]:min-h-7 max-[761px]:basis-full max-[761px]:rounded-md ${
            summary === undefined ? "max-[761px]:bg-page-mark" : "max-[761px]:bg-page-paper"
          }`}
          data-plan-track=""
        >
          <AxisGrid axis={axis} strong={summary !== undefined} />
          {planned === undefined || plannedStyle === undefined ? null : (
            <span
              aria-hidden="true"
              className={`absolute top-[14px] block h-2.5 rounded-xs ${
                late ? pageTimelineLate : `border-[1.5px] border-solid ${pageGanttPlanned}`
              } max-[761px]:top-1`}
              data-from={iso(planned.from)}
              data-plan-bar={row.key}
              {...(late ? { "data-plan-late": "" } : {})}
              data-to={iso(planned.to)}
              style={plannedStyle}
            />
          )}
          {draw({ kind: "track", row })}
          <TimeMarks
            axis={axis}
            band={band}
            due={due}
            dueDate={dueDate}
            finish={finish}
            now={now}
          />
        </div>
      )}
    </div>
  );
}
