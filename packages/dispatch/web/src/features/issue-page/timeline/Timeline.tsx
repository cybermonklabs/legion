import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useLayoutEffect, useMemo, useRef, useState } from "react";

import { issueTimelineQuery } from "../../../api/queries";
import type { IssueTimeline, TimelineOutput, TimelineTask } from "../../../api/types";
import { SegmentedControl } from "../../../components/SegmentedControl";
import { pageGanttLink, pageGanttPlanned } from "../../../theme/classes";
import { pageChrome } from "../page-structure";
import { axisOf, dayEnd, wallClock } from "../plan-filter/gantt-time";
import { FailedReadLine } from "../slots/failed-read-line";
import { useDispatchMinute } from "./minute-clock";
import {
  AgentsRow,
  type Frame,
  Lines,
  OutputsRow,
  PAST_DUE_LOOK,
  ROLE_LOOK,
  ROW,
  SENT_BACK_LOOK,
  STOPPED_LOOK,
  share,
  TaskRow,
} from "./TimelineRows";
import { useTaskNames } from "./task-names";
import {
  agentsAtOnce,
  changedAfter,
  finishOf,
  firstZoom,
  forecasts,
  instant,
  needArrows,
  outputTimes,
  pastDue,
  pullRequestMarks,
  ROLES,
  SINCE_SPANS,
  type Since,
  type Span,
  taskTimes,
  timeWindow,
  undatedTasks,
  waitsFor,
  type Zoom,
} from "./timeline-arithmetic";
import { useTimelineKeys } from "./timeline-keys";
import { TIMELINE_WORDS } from "./timeline-words";

export interface TimelineProps {
  readonly holdsEscape?: boolean;
  readonly issueKey: string;
  readonly land?: string | undefined;
  readonly onEnterRow?: (task: TimelineTask) => void;
  readonly onFocusRow?: (task: TimelineTask) => void;
  readonly onLand?: (row: HTMLElement, key: string) => void;
  readonly only?: ReadonlySet<string> | undefined;
}

export function Timeline({ issueKey, ...shown }: TimelineProps): ReactNode {
  const read = useQuery(issueTimelineQuery(issueKey));
  if (read.data !== undefined) return <TimelineChart read={read.data} {...shown} />;
  return read.isError ? (
    <FailedReadLine
      failure={read.errorUpdateCount}
      message={TIMELINE_WORDS.unreadable}
      onRetry={() => void read.refetch()}
      retrying={read.isFetching}
    />
  ) : null;
}

const ZOOM_PARTS = [
  { label: TIMELINE_WORDS.zooms.all, value: "all" },
  { label: TIMELINE_WORDS.zooms.two_weeks, value: "two_weeks" },
  { label: TIMELINE_WORDS.zooms.four_days, value: "four_days" },
] as const satisfies readonly { label: string; value: Zoom }[];
const SINCE_PARTS = [
  { label: TIMELINE_WORDS.since.off, value: "off" },
  { label: TIMELINE_WORDS.since.day, value: "day" },
  { label: TIMELINE_WORDS.since.three_days, value: "three_days" },
  { label: TIMELINE_WORDS.since.week, value: "week" },
] as const satisfies readonly { label: string; value: Since }[];
const TICK_ROOM = 48;
const LABEL_ROOM = 40;
const DUE_ROOM = 84;

function keyOf(
  tasks: IssueTimeline["tasks"],
  outputs: readonly TimelineOutput[],
  planned: boolean,
  late: boolean,
  now: number
): readonly { readonly look: string; readonly words: string }[] {
  const runs = tasks.flatMap((task) => task.runs);
  const every = [...tasks.flatMap((task) => task.outputs), ...outputs];
  const pulls = every.flatMap((output) =>
    output.kind === "pull_request" ? [pullRequestMarks(output, now)] : []
  );
  const sentBack = runs.some(
    (run) => run.result === "failed" && (run.role === "test" || run.role === "review")
  );
  return [
    ...ROLES.map((role) => ({
      look: ROLE_LOOK[role],
      shown: runs.some((run) => run.role === role),
      words: TIMELINE_WORDS.roles[role],
    })),
    {
      look: `${ROLE_LOOK.review} ${SENT_BACK_LOOK}`,
      shown: sentBack,
      words: TIMELINE_WORDS.sent_back_key,
    },
    {
      look: STOPPED_LOOK.implement,
      shown: runs.some((run) => run.result === "stopped"),
      words: TIMELINE_WORDS.stopped_key,
    },
    { look: "h-px! bg-page-quiet", shown: runs.length > 0, words: TIMELINE_WORDS.no_step },
    {
      look: `border ${pageGanttPlanned}`,
      shown: planned,
      words: TIMELINE_WORDS.still_expected_key,
    },
    { look: PAST_DUE_LOOK, shown: late, words: TIMELINE_WORDS.past_due_key },
    {
      look: "border border-page-decision",
      shown: pulls.some((marks) => marks.waits !== undefined),
      words: TIMELINE_WORDS.pr_waits_key,
    },
    {
      look: "bg-page-decision",
      shown: pulls.some((marks) => marks.open !== undefined),
      words: TIMELINE_WORDS.pr_open_key,
    },
    {
      look: "w-[7px]! rounded-full bg-page-decision",
      shown: pulls.some((marks) => marks.merged !== undefined),
      words: TIMELINE_WORDS.merged_key,
    },
    {
      look: "w-[7px]! bg-page-muted",
      shown: every.some((output) => output.kind === "document"),
      words: TIMELINE_WORDS.document_key,
    },
  ].filter((entry) => entry.shown);
}

function TimelineChart({
  holdsEscape = false,
  land,
  onEnterRow,
  onFocusRow,
  onLand,
  only,
  read,
}: Omit<TimelineProps, "issueKey"> & { readonly read: IssueTimeline }): ReactNode {
  const closed = instant(read.closed_at);
  const dispatchMinute = useDispatchMinute(closed === undefined);
  const now = closed ?? dispatchMinute ?? instant(read.as_of) ?? 0;
  const [zoom, setZoom] = useState<Zoom>(() => firstZoom(read.tasks, read.outputs, now));
  const [since, setSince] = useState<Since>("off");
  const [room, setRoom] = useState(12 * TICK_ROOM);
  const timeZone = useMemo(() => new Intl.DateTimeFormat().resolvedOptions().timeZone, []);
  const clock = useMemo(() => wallClock(timeZone), [timeZone]);
  const day = useMemo(() => {
    const format = new Intl.DateTimeFormat("en-GB", { day: "numeric", month: "short", timeZone });
    return (at: number) => format.format(at);
  }, [timeZone]);
  const hours = useMemo(
    () =>
      new Intl.DateTimeFormat("en-GB", {
        hour: "2-digit",
        hourCycle: "h23",
        minute: "2-digit",
        timeZone,
      }),
    [timeZone]
  );
  const planned = useMemo(
    () => (closed === undefined ? forecasts(read.tasks, now) : new Map<string, Span>()),
    [closed, now, read.tasks]
  );
  const undated = useMemo(
    () => (closed === undefined ? undatedTasks(read.tasks) : undefined),
    [closed, read.tasks]
  );
  const waits = useMemo(() => waitsFor(read.tasks, planned), [planned, read.tasks]);
  const { names, reads: nameReads } = useTaskNames(read.tasks, read.issue_key);
  const tasks = useMemo(
    () =>
      only === undefined
        ? read.tasks
        : read.tasks.filter((task) => task.in_plan && only.has(task.key)),
    [only, read.tasks]
  );
  const outputs = only === undefined ? read.outputs : [];
  const due = read.due_date === null ? undefined : dayEnd(read.due_date, clock);
  const span = timeWindow(
    [...tasks.flatMap(taskTimes), ...outputs.flatMap(outputTimes)],
    [
      ...tasks.flatMap((task) => planned.get(task.key)?.to ?? []),
      ...(due === undefined || closed !== undefined ? [] : [due]),
    ],
    now,
    zoom
  );
  const axis = axisOf(span.from, span.to, Math.min(12, Math.floor(room / TICK_ROOM)), clock);
  const reach = SINCE_SPANS[since];
  const frame: Frame = {
    axis,
    closed: closed !== undefined,
    cut: reach === undefined ? undefined : now - reach,
    day,
    due,
    names,
    now,
    when: (at) => `${day(at)} ${hours.format(at)}`,
  };
  const finish = closed === undefined ? finishOf(read.tasks, planned, due) : undefined;
  const agents = agentsAtOnce(tasks, axis.from, Math.min(now, axis.to), now);
  const arrows = needArrows(tasks, planned);
  const box = useRef<HTMLDivElement | null>(null);
  const head = useRef<HTMLDivElement | null>(null);
  const list = useRef<HTMLDivElement | null>(null);
  const [focused, setFocused] = useState<string | undefined>(undefined);
  const stop =
    [land, focused].find((key) => tasks.some((task) => task.key === key)) ?? tasks[0]?.key;
  useTimelineKeys({
    holdsEscape,
    list,
    onEnter: (key) => {
      const task = tasks.find((one) => one.key === key);
      if (task !== undefined) onEnterRow?.(task);
    },
  });
  const [paths, setPaths] = useState("");
  useLayoutEffect(() => {
    const element = head.current;
    if (element === null) return;
    const measure = () => setRoom(element.getBoundingClientRect().width);
    measure();
    if (typeof ResizeObserver === "undefined") return;
    const seen = new ResizeObserver(measure);
    seen.observe(element);
    return () => seen.disconnect();
  }, []);
  useLayoutEffect(() => {
    const frameBox = box.current?.getBoundingClientRect();
    if (frameBox === undefined) return;
    const trackOf = (key: string) =>
      box.current
        ?.querySelector(`[data-timeline-task="${CSS.escape(key)}"] [data-timeline-track]`)
        ?.getBoundingClientRect();
    const place = (at: number) => Math.min(100, Math.max(0, share(axis, at))) / 100;
    const drawn = arrows.flatMap(({ at, from, start, to }) => {
      const one = trackOf(from);
      const other = trackOf(to);
      if (one === undefined || other === undefined || other.top === one.top) return [];
      const x = Math.round(one.left - frameBox.left + one.width * place(at));
      const y = Math.round(one.top - frameBox.top + 18);
      const toX = Math.round(other.left - frameBox.left + other.width * place(start) + 4);
      const down = other.top > one.top;
      const end = Math.round(other.top - frameBox.top + (down ? 12 : 24));
      const head = down ? end - 4 : end + 4;
      return [`M${x} ${y}H${toX}V${end}M${toX - 3} ${head}L${toX} ${end}L${toX + 3} ${head}`];
    });
    const next = drawn.join("");
    setPaths((held) => (held === next ? held : next));
  });
  useLayoutEffect(() => {
    if (land === undefined) return;
    const row = box.current?.querySelector<HTMLElement>(
      `[data-timeline-task="${CSS.escape(land)}"]`
    );
    if (row === null || row === undefined) return;
    setFocused(land);
    onLand?.(row, land);
  }, [land, onLand]);
  const nowPlace = share(axis, now);
  const duePlace = due === undefined ? undefined : share(axis, due);
  const dueShown = duePlace !== undefined && duePlace >= 0 && duePlace <= 100;
  const apart = (one: number, other: number, gap: number) =>
    Math.abs(one - other) * (room / 100) >= gap;
  const dueLeft = dueShown && duePlace > 50;
  const clearOfDue = (place: number) =>
    !dueShown || apart(place, duePlace, dueLeft === place < duePlace ? DUE_ROOM : LABEL_ROOM / 2);
  const shownTicks = axis.ticks.filter((tick) => {
    const place = share(axis, tick.at);
    return apart(place, nowPlace, LABEL_ROOM) && clearOfDue(place);
  });
  const label = "absolute bottom-2 -translate-x-1/2 text-[11px] leading-4 whitespace-nowrap";
  const key = keyOf(
    tasks,
    outputs,
    tasks.some((task) => planned.has(task.key)),
    tasks.some((task) => pastDue(planned.get(task.key), due) !== undefined),
    now
  );
  if (tasks.length === 0 && outputs.length === 0) return null;
  return (
    <section aria-label={TIMELINE_WORDS.chart} className="min-w-0 text-page-ink" data-timeline="">
      <div className="mb-3 flex min-w-0 flex-wrap items-center gap-x-4 gap-y-2 text-sm text-page-quiet">
        <SegmentedControl
          label={TIMELINE_WORDS.zoom}
          onChange={setZoom}
          parts={ZOOM_PARTS}
          size="compact"
          value={zoom}
        />
        <span className="flex flex-wrap items-center gap-2" {...pageChrome}>
          {TIMELINE_WORDS.changed}
          <SegmentedControl
            label={TIMELINE_WORDS.changed}
            onChange={setSince}
            parts={SINCE_PARTS}
            size="compact"
            value={since}
          />
        </span>
      </div>
      {finish === undefined ? null : (
        <p className="mb-2 text-sm" data-timeline-finish="" {...pageChrome}>
          {TIMELINE_WORDS.finish(day(finish.at))}
          {finish.late === undefined ? null : ", "}
          {finish.late === undefined ? null : finish.late === 0 ? (
            TIMELINE_WORDS.finish_in_time
          ) : (
            <span className="text-page-failed">{TIMELINE_WORDS.finish_late(finish.late)}</span>
          )}
          .
          {finish.unestimated === 0
            ? null
            : ` ${TIMELINE_WORDS.finish_unestimated(finish.unestimated)}`}
        </p>
      )}
      <ul
        aria-label={TIMELINE_WORDS.key}
        className="m-0 mb-1 flex list-none flex-wrap gap-x-3.5 gap-y-1 p-0 text-xs text-page-quiet"
        data-timeline-key=""
      >
        {key.map(({ look, words }) => (
          <li className="flex items-center gap-1.5" key={words} {...pageChrome}>
            <i aria-hidden="true" className={`inline-block h-[7px] w-3.5 ${look}`} />
            {words}
          </li>
        ))}
      </ul>
      <div className="relative min-w-0" ref={box}>
        <div className={ROW}>
          <span className="max-[761px]:hidden" />
          <div className="relative h-6 min-w-0" ref={head}>
            {shownTicks.map((tick) => (
              <span
                aria-hidden="true"
                className={`${label} text-page-quiet`}
                key={tick.at}
                style={{ left: `${share(axis, tick.at)}%` }}
              >
                {(tick.day ? day : hours.format)(tick.at)}
              </span>
            ))}
            {clearOfDue(nowPlace) ? (
              <span
                aria-hidden="true"
                className={`${label} z-2 bg-page-paper px-1 font-semibold`}
                data-timeline-now=""
                style={{ left: `${Math.min(100, Math.max(0, nowPlace))}%` }}
              >
                {frame.closed ? TIMELINE_WORDS.closed : TIMELINE_WORDS.now}
              </span>
            ) : null}
            <div className="absolute inset-x-0 top-[18px] bottom-0">
              <Lines frame={frame} />
            </div>
            {due === undefined || !dueShown ? null : (
              <>
                <span
                  className={`absolute bottom-2 z-2 text-[11px] leading-4 font-semibold whitespace-nowrap text-page-waiting-text ${
                    dueLeft ? "-translate-x-full pr-2.5" : "pl-2.5"
                  }`}
                  data-timeline-due=""
                  style={{ left: `${duePlace}%` }}
                  {...pageChrome}
                >
                  {TIMELINE_WORDS.due(day(due - 1))}
                </span>
                <svg
                  aria-hidden="true"
                  className="absolute top-[13px] z-2 -ml-px h-[11px] w-[9px] text-page-waiting"
                  style={{ left: `${duePlace}%` }}
                  viewBox="0 0 9 11"
                >
                  <path d="M1 10.5V.8h6.6L6 3.3l1.6 2.5H1" fill="currentColor" />
                </svg>
              </>
            )}
          </div>
        </div>
        {agents.slices.length === 0 || tasks.every((task) => task.runs.length === 0) ? null : (
          <AgentsRow agents={agents} frame={frame} />
        )}
        <div aria-label={TIMELINE_WORDS.tasks} ref={list} role="tree">
          {tasks.map((task) => (
            <TaskRow
              changed={frame.cut !== undefined && changedAfter(taskTimes(task), frame.cut)}
              frame={frame}
              key={task.key}
              onFocus={(task, row) => {
                if (row) setFocused(task.key);
                onFocusRow?.(task);
              }}
              planned={planned.get(task.key)}
              stop={task.key === stop}
              task={task}
              undated={undated?.get(task.key)}
              waits={waits.get(task.key)}
            />
          ))}
        </div>
        {outputs.length === 0 ? null : <OutputsRow frame={frame} outputs={outputs} />}
        <svg
          aria-hidden="true"
          className="pointer-events-none absolute inset-0 z-3 size-full overflow-visible max-[761px]:hidden"
        >
          <path className={pageGanttLink} d={paths} fill="none" />
        </svg>
      </div>
      {nameReads}
    </section>
  );
}
