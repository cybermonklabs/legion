import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useLayoutEffect, useMemo, useRef, useState } from "react";

import { issueTimelineQuery } from "../../../api/queries";
import type { IssueTimeline, TimelineOutput, TimelineTask } from "../../../api/types";
import { SegmentedControl } from "../../../components/SegmentedControl";
import { pageGanttLink, pageGanttPlanned, pageTimelineArrow } from "../../../theme/classes";
import { focusVisibleRing } from "../../../theme/shell-classes";
import { pageChrome } from "../page-structure";
import { FailedReadLine } from "../slots/failed-read-line";
import { useDispatchMinute } from "./minute-clock";
import {
  AgentsRow,
  DOCUMENT_LOOK,
  FoldRow,
  type Frame,
  LATE_LOOK,
  Lines,
  OutputsRow,
  PR_OPEN_LOOK,
  PR_WAITS_LOOK,
  QUIET_LINE_LOOK,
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
  type Fold,
  finishOf,
  firstZoom,
  foldRuns,
  forecasts,
  instant,
  lateChain,
  mostAtOnce,
  needArrows,
  openNeeds,
  outputTimes,
  pullRequestMarks,
  ROLES,
  SINCE_SPANS,
  type Since,
  type Span,
  sendsBack,
  taskTimes,
  timeWindow,
  undatedTasks,
  waitingOn,
  waitsFor,
  type Zoom,
} from "./timeline-arithmetic";
import { useTimelineKeys } from "./timeline-keys";
import { axisOf, dayEnd, wallClock } from "./timeline-time";
import { TIMELINE_WORDS } from "./timeline-words";

export interface TimelineProps {
  readonly holdsEscape?: boolean;
  readonly issueKey: string;
  readonly land?: string | undefined;
  readonly onEnterRow?: (task: TimelineTask) => void;
  readonly onFocusRow?: (task: TimelineTask) => void;
  readonly onLand?: (row: HTMLElement, key: string) => void;
  readonly onPressRow?: (task: TimelineTask) => void;
  readonly only?: ReadonlySet<string> | undefined;
  readonly order?: readonly string[] | undefined;
  readonly pageKeys?: boolean;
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
  ) : (
    <div aria-busy="true" aria-label={TIMELINE_WORDS.tasks} role="tree" tabIndex={-1} />
  );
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
const EDGE_ROOM = 112;

interface Edges {
  readonly left: readonly string[];
  readonly right: readonly string[];
}

function edgesOf(
  due: { readonly at: number; readonly place: number } | undefined,
  finish: { readonly at: number; readonly place: number } | undefined,
  day: (at: number) => string
): Edges {
  return {
    left: due !== undefined && due.place < 0 ? [TIMELINE_WORDS.due(day(due.at))] : [],
    right: [
      ...(due !== undefined && due.place > 100 ? [TIMELINE_WORDS.due(day(due.at))] : []),
      ...(finish !== undefined && finish.place > 100
        ? [TIMELINE_WORDS.finish_edge(day(finish.at))]
        : []),
    ],
  };
}

function dueSpotOf(
  flag: number,
  now: number,
  room: number,
  leftEdge: boolean,
  rightEdge: boolean
): { readonly left: boolean; readonly raised: boolean } {
  const half = LABEL_ROOM / 2;
  const fitsRight = flag + DUE_ROOM <= room - (rightEdge ? EDGE_ROOM : 0);
  const fitsLeft = flag - DUE_ROOM >= (leftEdge ? EDGE_ROOM : 0);
  const clearRight = now + half <= flag || now - half >= flag + DUE_ROOM;
  const clearLeft = now - half >= flag || now + half <= flag - DUE_ROOM;
  const sides = flag > room / 2 ? (["left", "right"] as const) : (["right", "left"] as const);
  const side = sides.find((one) =>
    one === "right" ? fitsRight && clearRight : fitsLeft && clearLeft
  );
  return side === undefined
    ? { left: !fitsRight && flag - DUE_ROOM >= 0, raised: true }
    : { left: side === "left", raised: false };
}

function EdgeButton({
  onPress,
  side,
  words,
}: {
  onPress: () => void;
  side: "left" | "right";
  words: readonly string[];
}): ReactNode {
  const said = words.join(" · ");
  return (
    <button
      aria-label={`${said}. ${TIMELINE_WORDS.edge_open}`}
      className={`absolute bottom-1 z-2 cursor-pointer rounded-xs bg-page-paper px-1 text-[11px] leading-4 font-semibold whitespace-nowrap text-page-waiting-text ${focusVisibleRing} ${
        side === "left" ? "left-0" : "right-0"
      }`}
      data-timeline-edge={side}
      onClick={onPress}
      title={TIMELINE_WORDS.edge_open}
      type="button"
    >
      {side === "left" ? <span aria-hidden="true">‹ </span> : null}
      {said}
      {side === "right" ? <span aria-hidden="true"> ›</span> : null}
    </button>
  );
}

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
  const sentBack = runs.some((run) => run.result === "failed" && sendsBack(run));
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
    { look: `h-px! ${QUIET_LINE_LOOK}`, shown: runs.length > 0, words: TIMELINE_WORDS.no_step },
    {
      look: `border ${pageGanttPlanned}`,
      shown: planned,
      words: TIMELINE_WORDS.still_expected_key,
    },
    { look: LATE_LOOK, shown: late, words: TIMELINE_WORDS.makes_late_key },
    {
      look: PR_WAITS_LOOK,
      shown: pulls.some((marks) => marks.waits !== undefined),
      words: TIMELINE_WORDS.pr_waits_key,
    },
    {
      look: PR_OPEN_LOOK,
      shown: pulls.some((marks) => marks.open !== undefined),
      words: TIMELINE_WORDS.pr_open_key,
    },
    {
      look: `w-[7px]! rounded-full ${PR_OPEN_LOOK}`,
      shown: pulls.some((marks) => marks.merged !== undefined),
      words: TIMELINE_WORDS.merged_key,
    },
    {
      look: `w-[7px]! ${DOCUMENT_LOOK}`,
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
  onPressRow,
  only,
  order,
  pageKeys = true,
  read,
}: Omit<TimelineProps, "issueKey"> & { readonly read: IssueTimeline }): ReactNode {
  const ratio = read.estimate_ratio ?? null;
  const closed = instant(read.closed_at);
  const dispatchMinute = useDispatchMinute(closed === undefined);
  const now = closed ?? dispatchMinute ?? instant(read.as_of) ?? 0;
  const [zoom, setZoom] = useState<Zoom>(() => firstZoom(read.tasks, read.outputs, now));
  const [since, setSince] = useState<Since>("off");
  const [keyOpen, setKeyOpen] = useState(false);
  const keyId = `timeline-key-${read.issue_key}`;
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
    () => (closed === undefined ? forecasts(read.tasks, now, ratio) : new Map<string, Span>()),
    [closed, now, ratio, read.tasks]
  );
  const needsOf = useMemo(() => openNeeds(read.tasks), [read.tasks]);
  const waitedOn = useMemo(() => waitingOn(read.tasks), [read.tasks]);
  const undated = useMemo(
    () => (closed === undefined ? undatedTasks(read.tasks) : undefined),
    [closed, read.tasks]
  );
  const waits = useMemo(() => waitsFor(read.tasks, planned), [planned, read.tasks]);
  const { names, reads: nameReads } = useTaskNames(read.tasks, read.issue_key);
  const tasks = useMemo(() => {
    const shown =
      only === undefined
        ? read.tasks
        : read.tasks.filter((task) => task.in_plan && only.has(task.key));
    if (order === undefined) return shown;
    const place = new Map(order.map((key, index) => [key, index]));
    const rank = (task: TimelineTask) => place.get(task.key) ?? order.length;
    return [...shown].sort((one, other) => rank(one) - rank(other));
  }, [only, order, read.tasks]);
  const outputs = only === undefined ? read.outputs : [];
  const due = read.due_date === null ? undefined : dayEnd(read.due_date, clock);
  const late = useMemo(
    () => (closed === undefined ? lateChain(read.tasks, planned, due, now) : new Set<string>()),
    [closed, due, now, planned, read.tasks]
  );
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
    late,
    names,
    now,
    ratio,
    room,
    when: (at) => `${day(at)} ${hours.format(at)}`,
  };
  const finishDetail = `${
    ratio === null ? TIMELINE_WORDS.finish_no_history : TIMELINE_WORDS.finish_history(ratio.project)
  }; ${TIMELINE_WORDS.finish_at_once(mostAtOnce(read.tasks, now))}`;
  const finish = closed === undefined ? finishOf(read.tasks, planned, due) : undefined;
  const agents = agentsAtOnce(tasks, axis.from, Math.min(now, axis.to), now);
  const [pointed, setPointed] = useState<string | undefined>(undefined);
  const [within, setWithin] = useState<string | undefined>(undefined);
  const arrows = needArrows(tasks, planned, pointed ?? within);
  const box = useRef<HTMLDivElement | null>(null);
  const head = useRef<HTMLDivElement | null>(null);
  const list = useRef<HTMLDivElement | null>(null);
  const [focused, setFocused] = useState<string | undefined>(undefined);
  const [opened, setOpened] = useState<ReadonlySet<string>>(() => new Set());
  const [reveal, setReveal] = useState<string | undefined>(undefined);
  const folds = useMemo(() => foldRuns(tasks), [tasks]);
  const landFold =
    land === undefined
      ? undefined
      : folds.find((row) => "tasks" in row && row.tasks.some((task) => task.key === land))?.key;
  useLayoutEffect(() => {
    if (landFold === undefined) return;
    setOpened((held) => (held.has(landFold) ? held : new Set(held).add(landFold)));
  }, [landFold]);
  const rows = useMemo(
    () =>
      folds.flatMap((row): readonly (TimelineTask | Fold)[] =>
        "tasks" in row && (opened.has(row.key) || row.key === landFold) ? row.tasks : [row]
      ),
    [folds, landFold, opened]
  );
  const stop = [land, focused].find((key) => rows.some((row) => row.key === key)) ?? rows[0]?.key;
  const open = (key: string) => {
    const fold = rows.find((row) => row.key === key);
    if (fold === undefined || !("tasks" in fold)) return;
    setOpened((held) => new Set([...held, key]));
    setReveal(fold.tasks[0]?.key);
  };
  useTimelineKeys({
    holdsEscape,
    list,
    pageKeys,
    onEnter: (key) => {
      const task = tasks.find((one) => one.key === key);
      if (task !== undefined) onEnterRow?.(task);
      else open(key);
    },
  });
  useLayoutEffect(() => {
    if (reveal === undefined) return;
    setReveal(undefined);
    setFocused(reveal);
    box.current
      ?.querySelector<HTMLElement>(`[data-timeline-task="${CSS.escape(reveal)}"]`)
      ?.focus({ preventScroll: true });
  }, [reveal]);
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
  const edges = edgesOf(
    duePlace === undefined || due === undefined ? undefined : { at: due - 1, place: duePlace },
    finish === undefined ? undefined : { at: finish.at, place: share(axis, finish.at) },
    day
  );
  const x = (place: number) => (place * room) / 100;
  const dueSpot = dueShown
    ? dueSpotOf(x(duePlace), x(nowPlace), room, edges.left.length > 0, edges.right.length > 0)
    : undefined;
  const covered = (place: number): boolean => {
    const at = x(place);
    if (Math.abs(at - x(nowPlace)) < LABEL_ROOM) return true;
    if (edges.left.length > 0 && at < EDGE_ROOM) return true;
    if (edges.right.length > 0 && at > room - EDGE_ROOM) return true;
    if (!dueShown || dueSpot === undefined || dueSpot.raised) return false;
    const flag = x(duePlace);
    return dueSpot.left
      ? at > flag - DUE_ROOM - LABEL_ROOM / 2 && at < flag + LABEL_ROOM / 2
      : at > flag - LABEL_ROOM / 2 && at < flag + DUE_ROOM + LABEL_ROOM / 2;
  };
  const shownTicks = axis.ticks.filter((tick) => !covered(share(axis, tick.at)));
  const label = "absolute bottom-2 -translate-x-1/2 text-[11px] leading-4 whitespace-nowrap";
  const key = keyOf(
    tasks,
    outputs,
    tasks.some((task) => planned.has(task.key)),
    tasks.some((task) => late.has(task.key)),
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
        <p className="mb-2 text-sm" data-timeline-finish="" title={finishDetail} {...pageChrome}>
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
          <span className="sr-only">{` ${finishDetail}`}</span>
        </p>
      )}
      <button
        aria-controls={keyId}
        aria-expanded={keyOpen}
        className={`mb-1 min-h-11 cursor-pointer rounded-xs text-xs font-semibold text-page-quiet min-[762px]:hidden ${focusVisibleRing}`}
        data-timeline-key-button=""
        onClick={() => setKeyOpen((held) => !held)}
        type="button"
      >
        {TIMELINE_WORDS.key} <span aria-hidden="true">{keyOpen ? "▴" : "▾"}</span>
      </button>
      <ul
        aria-label={TIMELINE_WORDS.key}
        className={`m-0 mb-1 flex list-none flex-wrap gap-x-3.5 gap-y-1 p-0 text-xs text-page-quiet ${
          keyOpen ? "" : "max-[761px]:hidden"
        }`}
        data-timeline-key=""
        id={keyId}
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
          <div
            className={`relative min-w-0 ${dueSpot?.raised ? "h-10" : "h-6"}`}
            data-timeline-head=""
            ref={head}
          >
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
            <span
              aria-hidden="true"
              className={`${label} z-2 bg-page-paper px-1 font-semibold`}
              data-timeline-now=""
              style={{ left: `${Math.min(100, Math.max(0, nowPlace))}%` }}
            >
              {frame.closed ? TIMELINE_WORDS.closed : TIMELINE_WORDS.now}
            </span>
            <div className="absolute inset-x-0 bottom-0 h-1.5">
              <Lines frame={frame} />
            </div>
            {edges.left.length === 0 ? null : (
              <EdgeButton onPress={() => setZoom("all")} side="left" words={edges.left} />
            )}
            {edges.right.length === 0 ? null : (
              <EdgeButton onPress={() => setZoom("all")} side="right" words={edges.right} />
            )}
            {due === undefined || !dueShown || dueSpot === undefined ? null : (
              <>
                <span
                  className={`absolute z-2 text-[11px] leading-4 font-semibold whitespace-nowrap text-page-waiting-text ${
                    dueSpot.raised ? "bottom-6" : "bottom-2"
                  } ${dueSpot.left ? "-translate-x-full pr-2.5" : "pl-2.5"}`}
                  data-timeline-due=""
                  style={{ left: `${duePlace}%` }}
                  {...pageChrome}
                >
                  {TIMELINE_WORDS.due(day(due - 1))}
                </span>
                <svg
                  aria-hidden="true"
                  className="absolute bottom-0 z-2 -ml-px h-[11px] w-[9px] text-page-waiting"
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
          {rows.map((task) =>
            "tasks" in task ? (
              <FoldRow
                count={task.tasks.length}
                frame={frame}
                key={task.key}
                onFocus={setFocused}
                onOpen={open}
                rowKey={task.key}
                stop={task.key === stop}
              />
            ) : (
              <TaskRow
                changed={frame.cut !== undefined && changedAfter(taskTimes(task), frame.cut)}
                frame={frame}
                key={task.key}
                needs={needsOf.get(task.key) ?? []}
                onPoint={setPointed}
                onPress={onPressRow}
                onWithin={setWithin}
                onFocus={(task, row) => {
                  if (row) setFocused(task.key);
                  onFocusRow?.(task);
                }}
                planned={planned.get(task.key)}
                stop={task.key === stop}
                task={task}
                undated={undated?.get(task.key)}
                waitedOn={waitedOn.get(task.key) ?? 0}
                waits={waits.get(task.key)}
              />
            )
          )}
        </div>
        {outputs.length === 0 ? null : <OutputsRow frame={frame} outputs={outputs} />}
        <svg
          aria-hidden="true"
          className="pointer-events-none absolute inset-0 z-3 size-full overflow-visible max-[761px]:hidden"
        >
          <path className={`${pageGanttLink} ${pageTimelineArrow}`} d={paths} fill="none" />
        </svg>
      </div>
      {nameReads}
    </section>
  );
}
