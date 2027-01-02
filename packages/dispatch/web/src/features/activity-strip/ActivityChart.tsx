import { type ReactNode, useId, useLayoutEffect, useMemo, useState } from "react";
import { Link } from "react-router-dom";

import { TruncatedText } from "../../components/TruncatedText";
import { useMediaQuery } from "../../hooks/useDialog";
import { type ChartAxis, chartAxis, chartTicks } from "./chart-axis";
import type {
  AgentRow,
  ChartLabel,
  ChartRow,
  ChartState,
  ChartWindow,
  MarkKind,
  MarkRow,
  SubagentRow,
  WorkBucket,
} from "./chart-model";
import { TONE_TEXT, WORK_LINK } from "./design-tone";
import { figureWords, pluralWords, utcDayClock } from "./design-words";

const WIDTH = 1000;
const MINUTE = 60_000;
const MARKS_TOP = 7;

const COLOR = {
  amber: "var(--color-attention)",
  bad: "var(--color-danger)",
  done: "var(--color-success)",
  ink: "var(--color-ink-primary)",
  inkSecondary: "var(--color-ink-secondary)",
  inkMuted: "var(--color-ink-muted)",
  line: "var(--color-line)",
  lineStrong: "var(--color-line-strong)",
  surfaceMuted: "var(--color-surface-muted)",
  wait: "var(--color-sky-200)",
  work: "var(--color-progress)",
} as const;

const MARK_COLOR: Readonly<Record<MarkKind, string>> = {
  closed: COLOR.done,
  event: COLOR.inkMuted,
  failres: COLOR.bad,
  merged: COLOR.done,
  person: COLOR.inkMuted,
  question: COLOR.bad,
  wrote: COLOR.inkMuted,
};

const HATCH =
  "repeating-linear-gradient(135deg, var(--color-line-strong) 0 1px, var(--color-surface-muted) 1px 4px)";

const GRID =
  "grid grid-cols-[150px_270px_minmax(0,1fr)_56px] items-center gap-x-3 px-3 max-[719px]:grid-cols-[minmax(0,1fr)_44px] max-[719px]:gap-x-2";

const STATE_WEIGHT: Readonly<Partial<Record<ChartState["tone"], string>>> = {
  still: "font-semibold",
  work: "font-semibold",
};

type LegendKind =
  | "comp"
  | "count"
  | "fail"
  | "fold"
  | "open"
  | "pass"
  | "stop"
  | "stopBad"
  | "unknown"
  | "wait"
  | "work"
  | MarkKind;

const LEGEND: readonly (readonly [LegendKind, string])[] = [
  ["work", "at work, taller = more of the hour"],
  ["count", "subagents, taller = more of them"],
  ["wait", "waiting"],
  ["unknown", "not known if work or waiting"],
  ["open", "open, not working"],
  ["comp", "compaction"],
  ["stop", "stopped"],
  ["stopBad", "stopped, failed"],
  ["fail", "stage failed"],
  ["pass", "stage passed"],
  ["person", "person"],
  ["question", "question"],
  ["closed", "closed"],
  ["merged", "merged"],
  ["wrote", "agent wrote"],
  ["event", "event"],
  ["failres", "failed result"],
  ["fold", "quiet time, folded"],
];

interface Lane {
  readonly height: number;
  readonly kinds: readonly LegendKind[];
  readonly shapes: readonly ReactNode[];
}

function seen(axis: ChartAxis, from: number, to = from): boolean {
  return to >= axis.first && from <= axis.now;
}

function minuteWords(ms: number): string {
  return ms < MINUTE ? "<1 min" : `${Math.round(ms / MINUTE)} min`;
}

function freshKeys(): (key: string) => boolean {
  const used = new Set<string>();
  return (key) => {
    if (used.has(key)) return false;
    used.add(key);
    return true;
  };
}

function bucketWords(bucket: WorkBucket): string {
  const parts = [
    bucket.workMs > 0 ? `${minuteWords(bucket.workMs)} work` : null,
    bucket.waitMs > 0 ? `${minuteWords(bucket.waitMs)} waiting` : null,
    bucket.unknownMs > 0 ? `${minuteWords(bucket.unknownMs)} not known` : null,
  ].filter((part) => part !== null);
  return `${utcDayClock(bucket.start)}: ${parts.join(", ")}`;
}

function laneHeight(row: ChartRow, narrow: boolean): number {
  if (row.kind !== "marks" && row.size === "big") return 34;
  if (narrow) return 28;
  return row.kind === "subagents" ? 16 : 22;
}

function agentLane(row: AgentRow, axis: ChartAxis, height: number, hatch: string): Lane {
  const xOf = (at: number) => axis.x(at) * WIDTH;
  const base = height - 1;
  const room = base - MARKS_TOP;
  const kinds: LegendKind[] = [];
  const shapes: ReactNode[] = [];
  const fresh = freshKeys();
  const open = row.open;
  if (open !== null && seen(axis, open.from, open.to ?? axis.now)) {
    kinds.push("open");
    const newer = xOf(open.to ?? axis.now);
    const older = xOf(open.from);
    shapes.push(
      <rect
        data-chart-open=""
        fill={COLOR.lineStrong}
        height={2}
        key="open"
        width={Math.max(1, Math.abs(older - newer))}
        x={Math.min(newer, older)}
        y={base - 2}
      >
        <title>{`open ${utcDayClock(open.from)} to ${open.to === null ? "now" : utcDayClock(open.to)}`}</title>
      </rect>
    );
  }
  for (const bucket of row.work) {
    if (bucket.ms <= 0 || !seen(axis, bucket.start, bucket.start + bucket.ms)) continue;
    const work = Math.min(1, Math.max(0, bucket.workMs / bucket.ms));
    const wait = Math.min(1 - work, Math.max(0, bucket.waitMs / bucket.ms));
    const unknown = Math.min(1 - work - wait, Math.max(0, bucket.unknownMs / bucket.ms));
    if ((work <= 0 && wait <= 0 && unknown <= 0) || !fresh(`work-${bucket.start}`)) continue;
    const newer = xOf(bucket.start + bucket.ms);
    const width = Math.max(1.2, xOf(bucket.start) - newer);
    const workPx = work > 0 ? Math.max(2, work * room) : 0;
    const waitPx = wait <= 0 ? 0 : work > 0 ? wait * room : Math.max(2, wait * room);
    const unknownPx =
      unknown <= 0 ? 0 : work > 0 || wait > 0 ? unknown * room : Math.max(2, unknown * room);
    if (work > 0) kinds.push("work");
    if (wait > 0) kinds.push("wait");
    if (unknown > 0) kinds.push("unknown");
    shapes.push(
      <g key={`work-${bucket.start}`}>
        <title>{bucketWords(bucket)}</title>
        {work > 0 ? (
          <rect
            data-chart-bar="work"
            fill={COLOR.work}
            height={workPx}
            width={width}
            x={newer}
            y={base - workPx}
          />
        ) : null}
        {wait > 0 ? (
          <rect
            data-chart-bar="wait"
            fill={COLOR.wait}
            height={waitPx}
            width={width}
            x={newer}
            y={base - workPx - waitPx}
          />
        ) : null}
        {unknown > 0 ? (
          <rect
            data-chart-bar="unknown"
            fill={`url(#${hatch})`}
            height={unknownPx}
            width={width}
            x={newer}
            y={base - workPx - waitPx - unknownPx}
          />
        ) : null}
      </g>
    );
  }
  for (const at of row.compactions) {
    if (!seen(axis, at) || !fresh(`comp-${at}`)) continue;
    kinds.push("comp");
    const x = xOf(at);
    shapes.push(
      <line
        data-chart-compaction=""
        key={`comp-${at}`}
        stroke={COLOR.ink}
        strokeWidth={1.5}
        vectorEffect="non-scaling-stroke"
        x1={x}
        x2={x}
        y1={0}
        y2={MARKS_TOP - 1}
      >
        <title>{`compaction ${utcDayClock(at)}`}</title>
      </line>
    );
  }
  for (const stage of row.stages) {
    const key = `stage-${stage.at}-${stage.passed}-${stage.title}`;
    if (!seen(axis, stage.at) || !fresh(key)) continue;
    kinds.push(stage.passed ? "pass" : "fail");
    const x = xOf(stage.at);
    shapes.push(
      <line
        data-chart-stage={stage.passed ? "passed" : "failed"}
        key={key}
        stroke={stage.passed ? COLOR.done : COLOR.bad}
        strokeLinecap="round"
        strokeWidth={6}
        vectorEffect="non-scaling-stroke"
        x1={x}
        x2={x}
        y1={MARKS_TOP + 3}
        y2={MARKS_TOP + 3}
      >
        <title>{stage.title}</title>
      </line>
    );
  }
  const stop = row.stop;
  if (stop !== null && seen(axis, stop.at)) {
    kinds.push(stop.failed ? "stopBad" : "stop");
    const x = xOf(stop.at);
    shapes.push(
      <line
        data-chart-stop={stop.failed ? "failed" : "stopped"}
        key="stop"
        stroke={stop.failed ? COLOR.bad : COLOR.inkSecondary}
        strokeWidth={3}
        vectorEffect="non-scaling-stroke"
        x1={x}
        x2={x}
        y1={2}
        y2={height - 1}
      >
        <title>{`${stop.failed ? "failed, stopped" : "stopped"} ${utcDayClock(stop.at)}`}</title>
      </line>
    );
  }
  return { height, kinds, shapes };
}

function subagentLane(
  row: SubagentRow,
  axis: ChartAxis,
  height: number,
  scaleHeight: number
): Lane {
  const base = height - 1;
  const room = scaleHeight - 1 - MARKS_TOP;
  const cap = Math.max(1, row.cap);
  const kinds: LegendKind[] = [];
  const shapes: ReactNode[] = [];
  const fresh = freshKeys();
  for (const bucket of row.counts) {
    if (bucket.count <= 0 || bucket.ms <= 0) continue;
    if (!seen(axis, bucket.start, bucket.start + bucket.ms) || !fresh(`${bucket.start}`)) continue;
    kinds.push("count");
    const newer = axis.x(bucket.start + bucket.ms) * WIDTH;
    const px = Math.max(1.5, Math.min(1, bucket.count / cap) * room);
    shapes.push(
      <rect
        data-chart-bar="count"
        fill={COLOR.work}
        height={px}
        key={bucket.start}
        width={Math.max(1.2, axis.x(bucket.start) * WIDTH - newer)}
        x={newer}
        y={base - px}
      >
        <title>{`${utcDayClock(bucket.start)}: ${pluralWords(bucket.count, "subagent")}`}</title>
      </rect>
    );
  }
  return { height, kinds, shapes };
}

function markLane(row: MarkRow, axis: ChartAxis, height: number): Lane {
  const kinds: LegendKind[] = [];
  const shapes: ReactNode[] = [];
  const fresh = freshKeys();
  for (const mark of row.marks) {
    const key = `${mark.kind}-${mark.at}-${mark.title}`;
    if (!seen(axis, mark.at) || !fresh(key)) continue;
    kinds.push(mark.kind);
    const x = axis.x(mark.at) * WIDTH;
    shapes.push(
      <line
        data-chart-mark={mark.kind}
        key={key}
        stroke={MARK_COLOR[mark.kind]}
        strokeWidth={1.5}
        vectorEffect="non-scaling-stroke"
        x1={x}
        x2={x}
        y1={mark.kind === "merged" ? 2 : 9}
        y2={height - 2}
      >
        <title>{mark.title}</title>
      </line>
    );
  }
  return { height, kinds, shapes };
}

function laneOf(row: ChartRow, axis: ChartAxis, narrow: boolean, hatch: string): Lane {
  const height = laneHeight(row, narrow);
  switch (row.kind) {
    case "agent":
      return agentLane(row, axis, height, hatch);
    case "subagents":
      return subagentLane(row, axis, height, laneHeight({ ...row, size: "kid" }, narrow));
    case "marks":
      return markLane(row, axis, height);
  }
}

function LaneSvg({ axis, lane }: { readonly axis: ChartAxis; readonly lane: Lane }): ReactNode {
  const { height } = lane;
  const edge = axis.share * WIDTH;
  return (
    <svg
      aria-hidden="true"
      className="block w-full"
      height={height}
      preserveAspectRatio="none"
      viewBox={`0 0 ${WIDTH} ${height}`}
    >
      {axis.fold ? (
        <g data-chart-fold={axis.amber ? "amber" : "grey"}>
          <rect
            fill={axis.amber ? COLOR.amber : COLOR.line}
            fillOpacity={axis.amber ? 0.25 : 0.7}
            height={height}
            width={edge}
            x={0}
            y={0}
          />
          <line
            stroke={axis.amber ? COLOR.amber : COLOR.lineStrong}
            strokeDasharray="2 2"
            strokeWidth={1}
            vectorEffect="non-scaling-stroke"
            x1={edge}
            x2={edge}
            y1={0}
            y2={height}
          />
        </g>
      ) : null}
      <line
        stroke={COLOR.line}
        strokeWidth={1}
        vectorEffect="non-scaling-stroke"
        x1={0}
        x2={WIDTH}
        y1={height - 0.5}
        y2={height - 0.5}
      />
      {lane.shapes}
      <line
        data-chart-now=""
        stroke={COLOR.ink}
        strokeWidth={1.5}
        vectorEffect="non-scaling-stroke"
        x1={0.5}
        x2={0.5}
        y1={0}
        y2={height}
      />
    </svg>
  );
}

function labelTitle(label: ChartLabel): string {
  if (label.title === undefined) return label.text;
  return label.title.includes(label.text) ? label.title : `${label.text} · ${label.title}`;
}

function RowLabel({
  kid,
  label,
}: {
  readonly kid: boolean;
  readonly label: ChartLabel;
}): ReactNode {
  const title = labelTitle(label);
  const compactions = label.compactions ?? 0;
  return (
    <div
      className={`flex min-w-0 items-baseline gap-2 overflow-hidden whitespace-nowrap max-[719px]:col-start-1 max-[719px]:row-start-1 ${kid ? "pl-3 text-xs text-ink-muted" : ""}`}
    >
      {label.to === undefined ? (
        <TruncatedText className={label.strong === true ? "font-semibold" : ""} title={title}>
          {label.text}
        </TruncatedText>
      ) : (
        <Link className={`flex min-w-0 ${WORK_LINK}`} to={label.to}>
          <TruncatedText title={title}>{label.text}</TruncatedText>
        </Link>
      )}
      {label.count === undefined ? null : (
        <span className="shrink-0 text-xs text-ink-muted">{label.count}</span>
      )}
      {compactions > 0 ? (
        <span
          className="shrink-0 text-xs text-ink-secondary tabular-nums"
          title={pluralWords(compactions, "compaction")}
        >
          <span className="text-ink-primary">▼</span>
          {figureWords(compactions)}
        </span>
      ) : null}
    </div>
  );
}

function RowState({ state }: { readonly state: ChartState }): ReactNode {
  const { lead, text } = state;
  const words = [lead, text].filter((part) => part !== undefined && part !== "").join(" · ");
  return (
    <TruncatedText
      className={`min-w-0 text-xs max-[719px]:col-span-2 max-[719px]:row-start-2 ${TONE_TEXT[state.tone]} ${STATE_WEIGHT[state.tone] ?? ""}`}
      title={state.title ?? words}
    >
      {lead === undefined || lead === "" ? (
        text
      ) : (
        <>
          <span className="font-semibold">{lead}</span>
          {text === "" ? null : ` · ${text}`}
        </>
      )}
    </TruncatedText>
  );
}

function AxisLine({
  axis,
  hours,
  narrow,
}: {
  readonly axis: ChartAxis;
  readonly hours: boolean;
  readonly narrow: boolean;
}): ReactNode {
  const [strip, setStrip] = useState<HTMLDivElement | null>(null);
  const [stripPx, setStripPx] = useState<number | null>(null);
  useLayoutEffect(() => {
    if (strip === null) return;
    const measure = () => setStripPx(strip.clientWidth > 0 ? strip.clientWidth : null);
    measure();
    const observer = new ResizeObserver(measure);
    observer.observe(strip);
    return () => observer.disconnect();
  }, [strip]);
  const { fold, now, ticks } = chartTicks(axis, narrow, stripPx);
  return (
    <div className={`${GRID} h-7 border-b border-line text-xs text-ink-muted`}>
      <span className="max-[719px]:hidden" />
      <span className="max-[719px]:hidden" />
      <div
        aria-hidden="true"
        className="relative h-full min-w-0"
        data-chart-ticks=""
        ref={setStrip}
      >
        <span className="absolute top-1/2 left-0 flex -translate-y-1/2 gap-2 font-semibold whitespace-nowrap">
          <span className="text-ink-primary">{now}</span>
          {fold === null ? null : (
            <span
              className={axis.amber ? TONE_TEXT.still : TONE_TEXT.muted}
              data-chart-fold-label=""
            >
              {fold}
            </span>
          )}
        </span>
        {ticks.map((tick) => (
          <span
            className="absolute top-1/2 -translate-x-1/2 -translate-y-1/2 whitespace-nowrap tabular-nums"
            data-chart-tick=""
            key={tick.at}
            style={{ left: `${tick.x * 100}%` }}
          >
            {tick.label}
          </span>
        ))}
      </div>
      <span className="text-right">{hours ? "work h" : null}</span>
    </div>
  );
}

function Swatch({
  amber,
  kind,
}: {
  readonly amber: boolean;
  readonly kind: LegendKind;
}): ReactNode {
  switch (kind) {
    case "comp":
      return <span className="whitespace-pre text-ink-primary">▼ </span>;
    case "work":
    case "count":
      return <i className="mr-1 inline-block h-2 w-2.5" style={{ background: COLOR.work }} />;
    case "wait":
      return <i className="mr-1 inline-block h-2 w-2.5" style={{ background: COLOR.wait }} />;
    case "unknown":
      return <i className="mr-1 inline-block h-2 w-2.5" style={{ background: HATCH }} />;
    case "open":
      return (
        <i className="mr-1 inline-block h-0.5 w-2.5" style={{ background: COLOR.lineStrong }} />
      );
    case "stop":
    case "stopBad":
      return (
        <i
          className="mr-1 inline-block h-2 w-[3px]"
          style={{ background: kind === "stop" ? COLOR.inkSecondary : COLOR.bad }}
        />
      );
    case "fail":
    case "pass":
      return (
        <i
          className="mr-1 inline-block size-2 rounded-full"
          style={{ background: kind === "pass" ? COLOR.done : COLOR.bad }}
        />
      );
    case "fold":
      return (
        <i
          className={`mr-1 inline-block h-2 w-2.5 ${amber ? "opacity-25" : ""}`}
          style={{ background: amber ? COLOR.amber : COLOR.line }}
        />
      );
    default:
      return <i className="mr-1 inline-block h-2 w-0.5" style={{ background: MARK_COLOR[kind] }} />;
  }
}

function Legend({
  amber,
  kinds,
}: {
  readonly amber: boolean;
  readonly kinds: ReadonlySet<LegendKind>;
}): ReactNode {
  const shown = LEGEND.filter(([kind]) => kinds.has(kind));
  if (shown.length === 0) return null;
  return (
    <ul
      className="m-0 flex list-none flex-wrap gap-x-4 gap-y-1 border-t border-line px-3 py-2 text-xs text-ink-muted"
      data-chart-legend=""
    >
      {shown.map(([kind, words]) => (
        <li
          className="flex items-center whitespace-nowrap"
          data-chart-legend-kind={kind}
          key={kind}
        >
          <Swatch amber={amber} kind={kind} />
          {words}
        </li>
      ))}
    </ul>
  );
}

export function ActivityChart({
  children,
  label,
  rows,
  window,
}: {
  readonly children?: ReactNode;
  readonly label: string;
  readonly rows: readonly ChartRow[];
  readonly window: ChartWindow;
}): ReactNode {
  const narrow = useMediaQuery("(max-width: 719px)");
  const hatch = `activity-hatch-${useId().replaceAll(":", "")}`;
  const axis = useMemo(() => chartAxis(window, narrow), [window, narrow]);
  const drawn = useMemo(
    () => rows.map((row) => ({ lane: laneOf(row, axis, narrow, hatch), row })),
    [rows, axis, narrow, hatch]
  );
  const kinds = useMemo(() => {
    const shown = new Set<LegendKind>(drawn.flatMap(({ lane }) => lane.kinds));
    if (axis.fold && drawn.length > 0) shown.add("fold");
    return shown;
  }, [axis.fold, drawn]);
  return (
    <figure aria-label={label} className="m-0 min-w-0 rounded-lg border border-line bg-surface">
      <svg aria-hidden="true" className="absolute" height={0} width={0}>
        <defs>
          <pattern
            height={4}
            id={hatch}
            patternTransform="rotate(45)"
            patternUnits="userSpaceOnUse"
            width={4}
          >
            <rect fill={COLOR.surfaceMuted} height={4} width={4} />
            <line stroke={COLOR.lineStrong} strokeWidth={1.5} x1={0} x2={0} y1={0} y2={4} />
          </pattern>
        </defs>
      </svg>
      <AxisLine
        axis={axis}
        hours={rows.some((row) => row.kind !== "marks" && row.hours !== null)}
        narrow={narrow}
      />
      {drawn.map(({ lane, row }) => {
        const kid = row.kind === "subagents" && row.size === "kid";
        return (
          <div
            className={`${GRID} hover:bg-surface-muted max-[719px]:py-1 ${kid ? "min-h-6" : "min-h-8 border-t border-surface-muted"}`}
            data-chart-row={row.id}
            key={row.id}
          >
            <RowLabel kid={kid} label={row.label} />
            <RowState state={row.state} />
            <div className="min-w-0 max-[719px]:col-span-2 max-[719px]:row-start-3">
              <LaneSvg axis={axis} lane={lane} />
            </div>
            <div className="text-right text-xs text-ink-secondary tabular-nums max-[719px]:col-start-2 max-[719px]:row-start-1">
              {row.kind === "marks" ? null : row.hours}
            </div>
          </div>
        );
      })}
      {children === undefined || children === null ? null : (
        <div className="border-t border-line px-3 py-2 text-xs text-ink-muted" data-chart-note="">
          {children}
        </div>
      )}
      <Legend amber={axis.amber} kinds={kinds} />
    </figure>
  );
}
