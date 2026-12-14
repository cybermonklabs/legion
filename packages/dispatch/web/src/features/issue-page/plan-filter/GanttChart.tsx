import {
  type CSSProperties,
  memo,
  type ReactNode,
  type RefObject,
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";

import {
  pageGanttActual,
  pageGanttLink,
  pageGanttLinkFocused,
  pageGanttLinkWarning,
  pageGanttPlanned,
  pageGuideLineBg,
  pageInkBg,
  pageInkBorder,
  pageMarkBg,
  pagePaperBg,
  pageWaitingBg,
} from "../../../theme/classes";
import {
  pageInkText,
  pageLineBorder,
  pageMutedText,
  pageQuietText,
} from "../../../theme/shell-classes";
import { useKeymap } from "../../shell/keymap";
import { authorText, pageChrome } from "../page-structure";
import { CONTROL_LABELS, PLAN_WORDS } from "../page-words";
import { moveToRow, treeEnterKey } from "../useTreeKeymap";
import type {
  GanttArrow,
  GanttAxis,
  GanttBars,
  GanttCycle,
  GanttLayout,
  GanttLine,
  GanttRow,
  GanttSpan,
} from "./plan-order";

/**
 * The Gantt chart draws rows of its own type (`GanttRow`) on one time axis, as `planChart`
 * (`plan-order.ts`) lays them out.
 * The Plan view draws the plan's tasks with it (`PlanFilterBody.tsx`). Its caller hands it
 * the words of each row (`renderLabel`, `renderFacts`, `renderCycle` and `third`), the handlers
 * of a row's focus and Enter (`onFocusRow`, `onEnterRow`), the landing on the row the address
 * names (`land`, `onLand`), and two hooks: `placeRow`, which each row calls to place itself on
 * screen, and `releaseFocus`, which the chart calls with its own leave to let go of the focused
 * row as the focus leaves the chart.
 *
 * The chart draws its head row, then its rows in the layout's order, with the arrows over them.
 * The head row's groups are, in this order: the heading over the rows' labels; the axis, with
 * the words of each tick along its foot, "Due" and the date along its top, and "Now" under them;
 * and the third column's heading, where the caller gives a third column. A row's groups are, in
 * this order: its words, which are its label and then its line of facts; its track; and the
 * caller's third column, where it gives one. A cycle's row is one group, the caller's line for
 * the rows that depend on each other.
 *
 * The track draws, on the chart's one axis: the planned bar, the step's tint inside a solid rule;
 * the actual bar, solid in the step's colour; the overrun in the page's orange, from the planned
 * end to now; the axis's lines, the now line and the due mark. A row that draws no planned bar
 * says why in its track, in muted words: "Waits on" and the label of the row it waits on, or "No
 * estimate". Each arrow joins the end of the row depended on to the start of the dependent,
 * measured from where the browser laid out the shapes it joins, in the page's orange where the
 * actual times break its order. The head row names the axis's ticks in the reader's time zone - a
 * tick at the start of a day by its date, each other by its hour - and "Now" and "Due" with the
 * date at their lines, each ending at its line.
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
 * The chart measures its head row's axis column, and tells its caller how many ticks that column
 * allows (`onAxisTicks`, `axisTicksFor`): one for each 48 px of it and never more than 12, and
 * none to tell where no column is drawn, at 760 px and below.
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
 * go of its row by the caller's rule (`releaseFocus`).
 *
 * A cycle's row takes the focus too, as a bar row does, and stands for one of its rows: the one
 * the address names (`reveal`), else its first. The one Tab stop is the row the reader last stood
 * on, else the row the address names, else the first bar row, else the first cycle's. Each row
 * places itself on screen by the caller's hook (`placeRow`), so the keys move the focus without
 * the browser's own scroll.
 *
 * At 761 px and above each group is a column of the chart (`CHART_COLUMNS`). At 760 px and below
 * the head row and the arrows are not drawn, and each row is one card on which its groups wrap:
 * from the top, the label on a line of its own, the track with its shapes and time marks, and then
 * one line that holds the facts and the third column, whose entries wrap inside it where they
 * must. Due words have their own band in the track so neither bar can cover them.
 */

/** The most ticks the axis allows on a column `width` px wide: one for each 48 px of it, and
 *  never more than 12 (R4). */
export function axisTicksFor(width: number): number {
  return Math.min(12, Math.floor(width / 48));
}

/** The caller's hook that places a focused row on screen: each row calls it once, with its
 *  element and whether it holds the focus, and hands what it answers to the row's
 *  `onPointerDown`. */
export type PlaceRow = (row: RefObject<HTMLElement | null>, focused: boolean) => () => void;

/** The caller's hook that lets go of the chart's row as the focus leaves the chart: the chart
 *  calls it once with its own `onLeave`, and its answer is the tree's blur handler. */
export type ReleaseFocus = (
  onLeave: () => void
) => (event: { currentTarget: HTMLElement; relatedTarget: EventTarget | null }) => void;

/** What the chart is drawn from: its layout, the words of its rows, and its caller's handlers. */
export interface GanttChartProps {
  /** Whether the chart draws the row of `key`: every row unless the caller says otherwise. A
   *  cycle is drawn where any of its rows is. A row not drawn is still a row of the layout, so
   *  a row that waits on it names it. */
  readonly draws?: (key: string) => boolean;
  /** The heading over the rows' labels. */
  readonly heading: string;
  /** Whether the page takes Escape from a row before the chart is left. */
  readonly holdsEscape: boolean;
  /** The row the address names while it is the chart's to put the focus on. */
  readonly land: string | undefined;
  /** `planChart`'s answer. */
  readonly layout: GanttLayout;
  /** Tells the caller how many ticks the head row's axis column allows (`axisTicksFor`), and
   *  `undefined` where no axis column is drawn. */
  readonly onAxisTicks: (ticks: number | undefined) => void;
  /** Enter on a row, by the key of the row it stands for. */
  readonly onEnterRow: (key: string) => void;
  /** A row taking the focus, by the key of the row it stands for. */
  readonly onFocusRow: (key: string) => void;
  /** Lands on `row`, the element of the row the address names (`land`), by that row's key. */
  readonly onLand: (row: HTMLElement, key: string) => void;
  readonly placeRow: PlaceRow;
  readonly releaseFocus: ReleaseFocus;
  /** A cycle's line, which its row draws in place of a label, facts and a track. */
  readonly renderCycle: (rows: readonly GanttRow[]) => ReactNode;
  /** A row's line of facts. */
  readonly renderFacts: (row: GanttRow) => ReactNode;
  /** A row's label, also drawn after "Waits on" in the track of a row that waits on it. */
  readonly renderLabel: (row: GanttRow) => ReactNode;
  /** The row the address names: the row a cycle's row stands for where it is one of its own. */
  readonly reveal: string | undefined;
  /** The marks a row's element spreads, by the key of the row it stands for. */
  readonly rowMarks: (key: string) => Readonly<Record<string, string>>;
  /** A third column, with its heading. */
  readonly third?: {
    readonly heading: string;
    readonly render: (row: GanttRow) => ReactNode;
  };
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

/** A column heading, in the prototype's `.cap`. */
const CAP = `text-xs leading-4 font-semibold tracking-[0.08em] uppercase ${pageQuietText}`;

/** The row the reader is on, a bar row's or a cycle's, as the prototype's `.prow.focused` draws
 *  it, and at 760 px and below its card as `.pitem.focused` does: a ring of ink outside a gap of
 *  paper, on the card's own paper, so the mark is not the tint alone. */
const FOCUSED =
  "bg-page-step-tint shadow-[inset_3px_0_0_var(--color-page-step)] max-[761px]:bg-page-paper max-[761px]:shadow-[0_0_0_2px_var(--color-page-paper),0_0_0_4px_var(--color-page-ink)]";

/** Every row of the chart, a bar row and a cycle's, in the order it is drawn. */
const CHART_ROW = "[data-plan-bar-row], [data-plan-cycle-row]";

/** The shapes an arrow may meet, in the order one is looked for where several meet it. */
const SHAPES = ["data-plan-bar", "data-plan-overrun", "data-plan-actual"] as const;

/** One place the chart draws: its line, the key its focus and its tab stop are held under, and
 *  the key of the row it stands for, which is the row's own, or for a cycle the row its row gives
 *  to the caller's handlers. */
interface DrawnPlace {
  readonly key: string;
  readonly line: GanttLine;
  readonly stands: string;
}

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

/** An instant as the chart's marks write it. */
function iso(at: number): string {
  return new Date(at).toISOString();
}

/** Where `at` stands on `axis`, as a percentage of the column that holds it. */
function placeOn(axis: GanttAxis, at: number): number {
  return ((at - axis.from) / (axis.to - axis.from)) * 100;
}

/** A shape from `span.from` to `span.to` on `axis`. */
function spanStyle(axis: GanttAxis, span: GanttSpan): CSSProperties {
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

export function GanttChart({
  draws,
  heading,
  holdsEscape,
  land,
  layout,
  onAxisTicks,
  onEnterRow,
  onFocusRow,
  onLand,
  placeRow,
  releaseFocus,
  renderCycle,
  renderFacts,
  renderLabel,
  reveal,
  rowMarks,
  third,
  timeZone,
}: GanttChartProps): ReactNode {
  const chart = useRef<HTMLDivElement | null>(null);
  const axisColumn = useRef<HTMLDivElement | null>(null);
  const columns = third === undefined ? CHART_COLUMNS_TWO : CHART_COLUMNS;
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
  // Where the chart's one tab stop rests, which outlives the focus leaving it.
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
  // The chart lets go of its focused row by its caller's rule: its mark and its heavier arrows go
  // as the outline's row lets go of its look. A focus moving within the chart is no leave.
  const leave = useCallback(() => setFocused(undefined), []);
  const blur = releaseFocus(leave);
  // The row the address names takes the focus by the caller's landing, once it is drawn.
  useEffect(() => {
    if (land === undefined) return;
    const index = places.findIndex((place) => place.stands === land);
    if (index === -1) return;
    const row = chart.current?.querySelectorAll<HTMLElement>(CHART_ROW).item(index) ?? null;
    if (row === null) return;
    onLand(row, land);
  }, [land, onLand, places]);

  // The ticks the head row's axis column allows, and the arrows, from where the browser laid the
  // rows out, each read again whenever the chart's box changes. An arrow whose row is not drawn,
  // or no shape of which meets its end, is not drawn.
  const [links, setLinks] = useState<DrawnLinks>(NO_LINKS);
  const tellTicks = useRef(onAxisTicks);
  tellTicks.current = onAxisTicks;
  const told = useRef<number | undefined>(undefined);
  const arrows = layout.arrows;
  useLayoutEffect(() => {
    const element = chart.current;
    if (element === null) return;
    const measure = () => {
      const width = axisColumn.current?.getBoundingClientRect().width ?? 0;
      const allowed = width > 0 ? axisTicksFor(width) : undefined;
      if (allowed !== told.current) {
        told.current = allowed;
        tellTicks.current(allowed);
      }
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

  /** The chart's rows as the browser holds them, bar rows and cycles, in the order of `places`. */
  const items = (): HTMLElement[] => [
    ...(chart.current?.querySelectorAll<HTMLElement>(CHART_ROW) ?? []),
  ];
  /** Which of `held` the reader is on, a link inside it included, or -1 when on none. */
  const at = (held: readonly HTMLElement[]): number => {
    const active = document.activeElement;
    return active === null ? -1 : held.findIndex((row) => row === active || row.contains(active));
  };
  /** Whether the reader is reading: on the page itself, or on a row of the chart. */
  const reading = (): boolean =>
    document.activeElement === null ||
    document.activeElement === document.body ||
    at(items()) !== -1;
  /** The first bar row of `held` past `from`, going `by` rows at a time, or `from` itself where
   *  there is none, so a move key at the chart's end stays on the row it is on, as the outline's
   *  move keys stop at its ends: the keys that move the reader pass over a cycle's row. */
  const barFrom = (held: readonly HTMLElement[], from: number, by: 1 | -1): number => {
    for (let index = from + by; index >= 0 && index < held.length; index += by) {
      if (held[index]?.hasAttribute("data-plan-bar-row") === true) return index;
    }
    return from;
  };
  /** The outline's move to the `index`th of `held` (`useTreeKeymap.ts`'s `moveToRow`). */
  const moveTo = (held: readonly HTMLElement[], index: number): void => {
    const target = held[index];
    if (target !== undefined) moveToRow(target, { preventScroll: true });
  };
  useKeymap("issue", [
    // The chart is one tab stop: Tab from the page itself enters it at that stop, the row the
    // reader last stood on, by the outline's own key (`useTreeKeymap.ts`'s `treeEnterKey`), so
    // after Escape the same Tab goes back to the row under either drawing.
    treeEnterKey({ moveTo: (index) => moveTo(items(), index), rows: items }),
    {
      effect: "moves the reader",
      id: "tree-next",
      keys: ["j", "ArrowDown"],
      label: "Move to the next row",
      palette: false,
      run: () => {
        const held = items();
        moveTo(held, barFrom(held, at(held), 1));
      },
      when: () => reading() && items().length > 0,
    },
    {
      // Up from the page itself goes to the first bar row, as down does.
      effect: "moves the reader",
      id: "tree-previous",
      keys: ["k", "ArrowUp"],
      label: "Move to the previous row",
      palette: false,
      run: () => {
        const held = items();
        const on = at(held);
        moveTo(held, on === -1 ? barFrom(held, -1, 1) : barFrom(held, on, -1));
      },
      when: () => reading() && items().length > 0,
    },
    {
      effect: "moves the reader",
      id: "tree-first",
      keys: "Home",
      label: "Move to the first row",
      palette: false,
      run: () => {
        const held = items();
        moveTo(held, barFrom(held, -1, 1));
      },
      when: () => at(items()) !== -1,
    },
    {
      effect: "moves the reader",
      id: "tree-last",
      keys: "End",
      label: "Move to the last row",
      palette: false,
      run: () => {
        const held = items();
        moveTo(held, barFrom(held, held.length, -1));
      },
      when: () => at(items()) !== -1,
    },
    {
      // The links of a row - a statement a step serves, a task a cycle lists - are in no tab
      // order of their own and the chart is one tab stop, so a key reaches them; Enter on the
      // link it left the focus on is the browser's own. The link is focused as the outline's f
      // focuses one, letting the browser bring it on screen, so a row the reader scrolled away
      // does not keep its link off screen.
      effect: "moves the reader",
      id: "tree-link",
      keys: "f",
      label: "Move to the next link on the focused row",
      palette: false,
      run: () => {
        const held = items();
        const links = [...(held[at(held)]?.querySelectorAll<HTMLElement>("a[href]") ?? [])];
        const on = links.indexOf(document.activeElement as HTMLElement);
        links[(on + 1) % links.length]?.focus();
      },
      when: () => {
        const held = items();
        return (held[at(held)]?.querySelector("a[href]") ?? null) !== null;
      },
    },
    {
      // Enter on a row is the caller's, by the row it stands for: the Plan view goes to a task in
      // the conversation, where it is edited, and nowhere from any other row. On a link inside
      // the row Enter is the link's own.
      effect: "moves the reader",
      id: "tree-edit",
      keys: "Enter",
      label: "Go to the focused step in the conversation",
      palette: false,
      run: () => {
        const place = places[items().indexOf(document.activeElement as HTMLElement)];
        if (place !== undefined) onEnterRow(place.stands);
      },
      when: () => items().includes(document.activeElement as HTMLElement),
    },
    {
      // From a link the reader reached inside a row, Escape gives the row back, since the row
      // is where the keys that move through the chart are; from the row itself it leaves the
      // chart, once the page has taken Escape for itself, which comes first in the key table's
      // order. The outline's own Escape, under its id (`useTreeKeymap.ts`'s `tree-leave`).
      effect: "moves the reader",
      id: "tree-leave",
      keys: "Escape",
      label: "Leave the control, then the tree",
      palette: false,
      run: () => {
        const held = items();
        const active = document.activeElement as HTMLElement | null;
        if (active !== null && held.includes(active)) {
          active.blur();
          return;
        }
        moveTo(held, at(held));
      },
      when: () => {
        const held = items();
        const onRow = held.includes(document.activeElement as HTMLElement);
        return at(held) !== -1 && !(holdsEscape && onRow);
      },
    },
  ]);

  const { axis, due, now } = layout;
  const dueDate = useMemo(
    () =>
      due === undefined
        ? undefined
        : new Intl.DateTimeFormat(undefined, {
            day: "numeric",
            month: "short",
            timeZone,
          }).format(due - 1),
    [due, timeZone]
  );
  return (
    <div
      className={`relative min-w-0 rounded-[10px] border pb-2 max-[761px]:rounded-none max-[761px]:border-0 max-[761px]:pb-0 ${pageLineBorder} ${pagePaperBg}`}
      data-plan-chart=""
      ref={chart}
    >
      {/* The head row's columns are the rows' heading, the axis and the third column's heading:
          the axis is drawn in a cell of its own, as tall as the row, which holds it as a row's
          track holds its own, so the third heading stands over its column and every line of the
          axis inside the time's column. */}
      <div className={`${columns} min-h-14 items-center max-[761px]:hidden`} data-plan-head="">
        <span className={`px-3.5 ${CAP}`} {...pageChrome}>
          {heading}
        </span>
        <div className="relative min-w-0 self-stretch" ref={axisColumn}>
          <AxisHead axis={axis} due={due} now={now} timeZone={timeZone} />
        </div>
        {third === undefined ? null : (
          <span className={`px-3.5 ${CAP}`} {...pageChrome}>
            {third.heading}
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
              placeRow={placeRow}
              renderCycle={renderCycle}
              tabStop={tabStop === place.key}
            />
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
              placeRow={placeRow}
              renderFacts={renderFacts}
              renderLabel={renderLabel}
              tabStop={tabStop === place.key}
              third={third}
              waitsOn={
                place.line.reason?.kind === "waits" ? rowOf.get(place.line.reason.key) : undefined
              }
            />
          )
        )}
      </div>
      {/* Decoration over the rows: each row's facts and reason say what it waits on. The arrows of
          the row the reader is on are drawn heavier in the step's colour, an arrow whose actual
          times break its order in the page's orange, and the rest in the quiet grey. */}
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
              strokeWidth={mine ? 2 : 1.4}
            />
          );
        })}
      </svg>
    </div>
  );
}

/** The axis's faint lines, one at each tick, across a row's track and the head row: decoration,
 *  not drawn at 760 px and below, where a card's track is a strip. */
const AxisGrid = memo(function AxisGrid({ axis }: { axis: GanttAxis }): ReactNode {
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
const AxisHead = memo(function AxisHead({
  axis,
  due,
  now,
  timeZone,
}: {
  axis: GanttAxis;
  due: number | undefined;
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
            <span {...pageChrome}>{PLAN_WORDS.due}</span>{" "}
            <span {...authorText}>{date.format(due - 1)}</span>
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

/**
 * One cycle's row of the chart: the caller's line for the rows that depend on each other, and a
 * row the focus stands on as it does on a bar row. It stands for one of its rows - the one the
 * address names where it is one of the cycle's, else its first - whose marks it spreads
 * (`marks`), so the page's `[data-node-row]` readers reach it as any row.
 * `data-plan-cycle-row` holds every row's key, one space between two (`cycleKey`). It places
 * itself on screen as every row does (`placeRow`), and its focus is marked as a bar row's is,
 * not by colour alone.
 */
function CycleRow({
  cycle,
  cycleKey,
  focused,
  marks,
  onFocus,
  placeRow,
  renderCycle,
  tabStop,
}: {
  cycle: GanttCycle;
  cycleKey: string;
  focused: boolean;
  marks: Readonly<Record<string, string>>;
  onFocus: () => void;
  placeRow: PlaceRow;
  renderCycle: GanttChartProps["renderCycle"];
  tabStop: boolean;
}): ReactNode {
  const ref = useRef<HTMLDivElement | null>(null);
  const press = placeRow(ref, focused);
  return (
    <div
      aria-level={1}
      className={`border-t px-3.5 pt-2 outline-none max-[761px]:border-0 max-[761px]:px-0 ${pageLineBorder} ${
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
      {renderCycle(cycle.rows)}
    </div>
  );
}

/** A row's now line and due mark across its track; at 760 px and below, where no head row names
 *  the due mark, its words stand in a band of their own under the bars, so no bar covers them. */
function TimeMarks({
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

/** What a row that draws no planned bar says in its track (R2): "Waits on" and the label of the
 *  row it waits on, or "No estimate". */
function Reason({
  bars,
  renderLabel,
  waitsOn,
}: {
  bars: GanttBars;
  renderLabel: GanttChartProps["renderLabel"];
  waitsOn: GanttRow | undefined;
}): ReactNode {
  const { reason } = bars;
  if (reason === undefined) return null;
  if (reason.kind === "no-estimate") return <span {...pageChrome}>{PLAN_WORDS.no_estimate}</span>;
  return (
    <>
      <span {...pageChrome}>{PLAN_WORDS.waits_on}</span>{" "}
      {waitsOn === undefined ? reason.key : renderLabel(waitsOn)}
    </>
  );
}

/**
 * One row of the chart (the prototype's `.prow`, and its `.pitem` card at 760 px and below): its
 * words - its label and its line of facts - its track, and the third column. The row's name is
 * what it draws, which begins with its label. The track draws the row's shapes on the chart's one
 * axis, its reason where it draws no planned bar, the axis's lines, the now line and the due mark.
 *
 * At 761 px and above the row is the chart's columns. At 760 px and below it is one card that
 * draws, from the top, the label, the track, and one line, wrapping where it must, with the facts
 * and the third column. Each part is drawn once, in the order the row's name reads them: the card
 * is a wrapping flex box, the columns' own boxes give their parts to it (`display: contents`),
 * and the label and the track each take a line of their own ahead of the rest (`order`), so the
 * track is the one part drawn out of the document's order. It stands 8 px under the label and over
 * the line under it: 3 px of its own margin and the card's 5 px between two lines, which also
 * separates the facts' lines where they wrap.
 *
 * A focus inside the row, on one of its links as well as on the row, takes the focus for it
 * (`GanttChart`). The focused row places itself on screen, clear of the band that stays at the
 * top, by the caller's hook, and a press on it is left where the reader pressed (`placeRow`).
 */
function BarRow({
  axis,
  bars,
  columns,
  due,
  dueDate,
  focused,
  marks,
  now,
  onFocus,
  placeRow,
  renderFacts,
  renderLabel,
  tabStop,
  third,
  waitsOn,
}: {
  axis: GanttAxis;
  bars: GanttBars;
  columns: string;
  due: number | undefined;
  dueDate: string | undefined;
  focused: boolean;
  marks: Readonly<Record<string, string>>;
  now: number;
  onFocus: () => void;
  placeRow: PlaceRow;
  renderFacts: GanttChartProps["renderFacts"];
  renderLabel: GanttChartProps["renderLabel"];
  tabStop: boolean;
  third: GanttChartProps["third"];
  /** The row it waits on, where it draws no planned bar for want of that row's end. */
  waitsOn: GanttRow | undefined;
}): ReactNode {
  const { actual, end, overrun, planned, reason, row } = bars;
  const ref = useRef<HTMLDivElement | null>(null);
  const press = placeRow(ref, focused);
  return (
    <div
      aria-level={1}
      className={`${columns} min-h-[54px] items-center border-t outline-none max-[761px]:my-2 max-[761px]:flex max-[761px]:flex-wrap max-[761px]:gap-x-1.5 max-[761px]:gap-y-[5px] max-[761px]:rounded-lg max-[761px]:border max-[761px]:border-l-4 max-[761px]:border-l-page-step max-[761px]:px-3 max-[761px]:py-2.5 ${pageLineBorder} ${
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
      <div className="min-w-0 px-3.5 py-2 max-[761px]:contents">
        <p
          className={`text-[15px] leading-[22px] break-words ${pageInkText} max-[761px]:-order-2 max-[761px]:min-w-0 max-[761px]:basis-full`}
          data-node-words=""
        >
          {renderLabel(row)}
        </p>
        <p
          className={`mt-px flex min-w-0 flex-wrap gap-x-1.5 text-xs leading-[18px] ${pageQuietText} max-[761px]:contents`}
          data-plan-facts=""
        >
          {renderFacts(row)}
        </p>
      </div>
      <div
        className="relative h-[54px] min-w-0 max-[761px]:-order-1 max-[761px]:my-[3px] max-[761px]:h-auto max-[761px]:min-h-7 max-[761px]:basis-full max-[761px]:rounded-[5px] max-[761px]:bg-page-mark"
        data-plan-track=""
      >
        <AxisGrid axis={axis} />
        {overrun === undefined ? null : (
          <span
            aria-hidden="true"
            className={`absolute top-[18px] block h-1 ${pageWaitingBg} max-[761px]:top-1.5`}
            data-from={iso(overrun.from)}
            data-plan-overrun={row.key}
            data-to={iso(overrun.to)}
            style={spanStyle(axis, overrun)}
          />
        )}
        {planned === undefined ? null : (
          <span
            aria-hidden="true"
            className={`absolute top-3 block h-4 rounded-[4px] border-[1.5px] border-solid ${pageGanttPlanned} max-[761px]:top-0.5 max-[761px]:h-3`}
            data-from={iso(planned.from)}
            data-plan-bar={row.key}
            data-to={iso(planned.to)}
            style={spanStyle(axis, planned)}
          />
        )}
        {actual === undefined ? null : (
          <span
            aria-hidden="true"
            className={`absolute top-8 block h-2 rounded-[3px] ${pageGanttActual} max-[761px]:top-[18px]`}
            data-from={iso(actual.from)}
            data-plan-actual={row.key}
            data-to={iso(actual.to)}
            style={spanStyle(axis, actual)}
          />
        )}
        {reason === undefined ? null : (
          <span
            className={`absolute top-3 right-0 left-0 block truncate px-1.5 text-xs leading-4 ${pageMutedText} max-[761px]:top-0`}
            data-plan-track-reason=""
          >
            <span
              className={`relative z-10 ${focused ? "bg-page-step-tint" : pagePaperBg} max-[761px]:bg-page-mark`}
            >
              <Reason bars={bars} renderLabel={renderLabel} waitsOn={waitsOn} />
            </span>
          </span>
        )}
        <TimeMarks axis={axis} due={due} dueDate={dueDate} now={now} />
      </div>
      {third === undefined ? null : (
        <div
          className="flex min-w-0 flex-wrap items-start gap-[5px] px-3.5 py-2 max-[761px]:contents"
          data-plan-serves=""
        >
          {third.render(row)}
        </div>
      )}
    </div>
  );
}
