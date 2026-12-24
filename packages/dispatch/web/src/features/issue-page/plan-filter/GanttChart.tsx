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
import { useReleaseFocus } from "../IssueTree";
import { useRowOnScreen } from "../NodeRow";
import { authorText, pageChrome } from "../page-structure";
import { CONTROL_LABELS, PLAN_WORDS } from "../page-words";
import { AxisGrid, AxisHead, iso, spanStyle, TimeMarks } from "./GanttTimeMarks";
import { CHART_ROW, type DrawnPlace, useGanttKeys } from "./gantt-keys";
import type { GanttAxis } from "./gantt-time";
import type { GanttArrow, GanttBars, GanttCycle, GanttLayout, GanttRow } from "./plan-order";

export function axisTicksFor(width: number): number {
  return Math.min(12, Math.floor(width / 48));
}

export interface GanttChartProps {
  readonly draws?: (key: string) => boolean;
  readonly heading: string;
  readonly holdsEscape: boolean;
  readonly land: string | undefined;
  readonly layout: GanttLayout;
  readonly onAxisTicks: (ticks: number | undefined) => void;
  readonly onEnterRow: (key: string) => void;
  readonly onFocusRow: (key: string) => void;
  readonly onLand: (row: HTMLElement, key: string) => void;
  readonly renderCycle: (rows: readonly GanttRow[]) => ReactNode;
  readonly renderFacts: (row: GanttRow) => ReactNode;
  readonly renderLabel: (row: GanttRow) => ReactNode;
  readonly reveal: string | undefined;
  readonly rowMarks: (key: string) => Readonly<Record<string, string>>;
  readonly third?: {
    readonly heading: string;
    readonly render: (row: GanttRow) => ReactNode;
  };
  readonly timeZone: string;
}

const CHART_COLUMNS =
  "grid min-w-0 grid-cols-[330px_minmax(0,1fr)_320px] max-[1241px]:grid-cols-[260px_minmax(0,1fr)_220px]";

const CHART_COLUMNS_TWO =
  "grid min-w-0 grid-cols-[330px_minmax(0,1fr)] max-[1241px]:grid-cols-[260px_minmax(0,1fr)]";

const CAP = `text-xs leading-4 font-semibold tracking-[0.08em] uppercase ${pageQuietText}`;

const FOCUSED =
  "bg-page-step-tint shadow-[inset_3px_0_0_var(--color-page-step)] max-[761px]:bg-page-paper max-[761px]:shadow-[0_0_0_2px_var(--color-page-paper),0_0_0_4px_var(--color-page-ink)]";

const SHAPES = ["data-plan-bar", "data-plan-overrun", "data-plan-actual"] as const;

interface DrawnLink {
  readonly arrow: GanttArrow;
  readonly d: string;
}

interface DrawnLinks {
  readonly height: number;
  readonly paths: readonly DrawnLink[];
  readonly width: number;
}

const NO_LINKS: DrawnLinks = { height: 0, paths: [], width: 0 };

const NO_ROWS: readonly GanttRow[] = [];

const WARNING_DASH = "5 3";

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
  const leave = useCallback(() => setFocused(undefined), []);
  const blur = useReleaseFocus({ editing: false, onLeave: leave });
  useEffect(() => {
    if (land === undefined) return;
    const index = places.findIndex((place) => place.stands === land);
    if (index === -1) return;
    const row = chart.current?.querySelectorAll<HTMLElement>(CHART_ROW).item(index) ?? null;
    if (row === null) return;
    onLand(row, land);
  }, [land, onLand, places]);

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
      className={`relative min-w-0 rounded-[10px] border pb-2 max-[761px]:rounded-none max-[761px]:border-0 max-[761px]:pb-0 ${pageLineBorder} ${pagePaperBg}`}
      data-plan-chart=""
      ref={chart}
    >
      {}
      <div className={`${columns} min-h-14 items-center max-[761px]:hidden`} data-plan-head="">
        <span className={`px-3.5 ${CAP}`} {...pageChrome}>
          {heading}
        </span>
        <div className="relative min-w-0 self-stretch" ref={axisColumn}>
          <AxisHead axis={axis} due={due} dueDate={dueDate} now={now} timeZone={timeZone} />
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
              renderFacts={renderFacts}
              renderLabel={renderLabel}
              startedEarly={startedEarly.get(place.key) ?? NO_ROWS}
              tabStop={tabStop === place.key}
              third={third}
              waitsOn={
                place.line.reason?.kind === "waits" ? rowOf.get(place.line.reason.key) : undefined
              }
              when={when}
            />
          )
        )}
      </div>
      {}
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

function CycleRow({
  cycle,
  cycleKey,
  focused,
  marks,
  onFocus,
  renderCycle,
  tabStop,
}: {
  cycle: GanttCycle;
  cycleKey: string;
  focused: boolean;
  marks: Readonly<Record<string, string>>;
  onFocus: () => void;
  renderCycle: GanttChartProps["renderCycle"];
  tabStop: boolean;
}): ReactNode {
  const ref = useRef<HTMLDivElement | null>(null);
  const press = useRowOnScreen(ref, focused);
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

function Reason({
  bars,
  renderLabel,
  waitsOn,
  when,
}: {
  bars: GanttBars;
  renderLabel: GanttChartProps["renderLabel"];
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
      {waitsOn === undefined ? reason.key : renderLabel(waitsOn)}
    </>
  );
}

function RowTimes({
  bars,
  renderLabel,
  startedEarly,
  when,
}: {
  bars: GanttBars;
  renderLabel: GanttChartProps["renderLabel"];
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
        <span {...pageChrome}>{PLAN_WORDS.started_before_end_of}</span> {renderLabel(before)}
      </span>
    )),
  ];
  if (parts.length === 0) return null;
  return (
    <p
      className={`mt-px flex min-w-0 flex-wrap gap-x-1.5 text-xs leading-[18px] ${pageQuietText} max-[761px]:contents`}
      data-plan-times=""
    >
      {parts.flatMap((part, index) => (index === 0 ? [part] : [" ", part]))}
    </p>
  );
}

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
  renderFacts,
  renderLabel,
  startedEarly,
  tabStop,
  third,
  waitsOn,
  when,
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
  renderFacts: GanttChartProps["renderFacts"];
  renderLabel: GanttChartProps["renderLabel"];
  startedEarly: readonly GanttRow[];
  tabStop: boolean;
  third: GanttChartProps["third"];
  waitsOn: GanttRow | undefined;
  when: (at: number) => string;
}): ReactNode {
  const { actual, end, overrun, planned, reason, row } = bars;
  const ref = useRef<HTMLDivElement | null>(null);
  const press = useRowOnScreen(ref, focused);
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
        <RowTimes bars={bars} renderLabel={renderLabel} startedEarly={startedEarly} when={when} />
      </div>
      <div
        className="relative h-[54px] min-w-0 max-[761px]:-order-1 max-[761px]:my-[3px] max-[761px]:h-auto max-[761px]:min-h-7 max-[761px]:basis-full max-[761px]:rounded-[5px] max-[761px]:bg-page-mark"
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
              <Reason bars={bars} renderLabel={renderLabel} waitsOn={waitsOn} when={when} />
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
