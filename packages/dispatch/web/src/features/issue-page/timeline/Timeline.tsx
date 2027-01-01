import { DisclosureButton, TextButton } from "@legion/design/ui";
import { useQuery } from "@tanstack/react-query";
import {
  type FocusEvent,
  type ReactNode,
  type RefObject,
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { flushSync } from "react-dom";
import { useNavigate } from "react-router-dom";

import { issueTimelineQuery } from "../../../api/queries";
import type {
  IssueTimeline,
  TimelineChildIssue,
  TimelineOutput,
  TimelineTask,
} from "../../../api/types";
import { focusLost } from "../../../components/focus-place";
import { LoadingLine } from "../../../components/LoadingLine";
import { useReadAgainFocus } from "../../../components/read-again-focus";
import { SegmentedControl } from "../../../components/SegmentedControl";
import { pageGanttLink, pageGanttPlanned, pageTimelineArrow } from "../../../theme/classes";
import { statusText } from "../../project/board-model";
import { ENTRY_CONTROLS } from "../../shell/roving";
import { useMediaQuery } from "../../shell/useDialog";
import { pageChrome } from "../page-marks";
import { FailedReadLine } from "../slots/failed-read-line";
import { FAILED_READ_RETRY } from "../tree-focus";
import { useDispatchMinute } from "./minute-clock";
import {
  AgentsRow,
  ChildIssueRow,
  CLOSED_LOOK,
  CloseMarks,
  childIssueHref,
  DOCUMENT_LOOK,
  FoldRow,
  type Frame,
  LATE_LOOK,
  Lines,
  NowLine,
  OutputsRow,
  PR_OPEN_LOOK,
  PR_WAITS_LOOK,
  PRESS_SLOP,
  QUIET_LINE_LOOK,
  ROLE_LOOK,
  ROW,
  SENT_BACK_LOOK,
  STOPPED_LOOK,
  share,
  TaskRow,
} from "./TimelineRows";
import { TaskNameReads, useTaskNames } from "./task-names";
import {
  agentsAtOnce,
  changedAfter,
  DAY,
  type Fold,
  finishOf,
  firstZoom,
  foldRuns,
  forecasts,
  freedBy,
  instant,
  isChild,
  lateChain,
  mostAtOnce,
  needArrows,
  type OutputColumn,
  openNeeds,
  outputColumns,
  outputTimes,
  pullRequestMarks,
  ROLES,
  ranAtOnce,
  SINCE_SPANS,
  type Since,
  type Span,
  sendsBack,
  taskCounts,
  taskTimes,
  timelineTasks,
  timeWindow,
  undatedTasks,
  waitingOn,
  waitsFor,
  type Zoom,
} from "./timeline-arithmetic";
import {
  CHILD_STATUSES,
  childGroups,
  childTimes,
  closeDays,
  longInStatus,
  STATUS_LIMIT,
  STATUS_ROLES,
} from "./timeline-children";
import { TIMELINE_ROW, useKeysPressed, useTimelineKeys } from "./timeline-keys";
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

interface ChartPlace {
  readonly detailed: string | undefined;
  readonly finishOpen: boolean;
  readonly focused: string | undefined;
  readonly foldOf: (key: string) => string | undefined;
  readonly height: number;
  readonly issueKey: string;
  readonly keyOpen: boolean;
  readonly land: string | undefined;
  readonly opened: ReadonlySet<string>;
  readonly shut: ReadonlySet<string>;
  readonly since: Since;
  readonly zoom: Zoom;
}

function rowPlaces(row: HTMLElement): readonly HTMLElement[] {
  return [row, ...row.querySelectorAll<HTMLElement>(ENTRY_CONTROLS)];
}

export function Timeline({ issueKey, ...shown }: TimelineProps): ReactNode {
  const read = useQuery(issueTimelineQuery(issueKey));
  const readingAgain = read.data === undefined && read.isFetched && !read.isError;
  const section = useRef<HTMLElement | null>(null);
  const place = useRef<ChartPlace | undefined>(undefined);
  const placing = useRef(false);
  const heldFocus = useRef(false);
  const heldRun = useRef<string | null>(null);
  const keysPressed = useKeysPressed();
  const sectionBox = useCallback((element: HTMLElement | null) => {
    section.current = element;
    if (element === null) return;
    heldFocus.current = false;
    return () => {
      heldFocus.current = element.contains(document.activeElement);
      section.current = null;
    };
  }, []);
  const failedBox = useCallback((element: HTMLDivElement | null) => {
    if (element === null || !heldFocus.current) return;
    heldFocus.current = false;
    if (focusLost()) {
      element.querySelector<HTMLElement>(FAILED_READ_RETRY)?.focus({ preventScroll: true });
    }
  }, []);
  const focus = useReadAgainFocus({
    attribute: "data-timeline-task",
    holder: section,
    land: (element) => {
      const held = heldRun.current;
      const run =
        held === null
          ? null
          : element
              .closest(TIMELINE_ROW)
              ?.querySelector<HTMLElement>(`[data-timeline-run="${CSS.escape(held)}"]`);
      placing.current = true;
      (run ?? element).focus({ preventScroll: true });
      placing.current = false;
    },
    places: rowPlaces,
    readingAgain,
    rows: section,
    standIn: (key) => {
      const fold = place.current?.foldOf(key);
      return fold === undefined
        ? null
        : (section.current?.querySelector<HTMLElement>(
            `[data-timeline-task="${CSS.escape(fold)}"]`
          ) ?? null);
    },
  });
  const focusIn = (event: FocusEvent<HTMLElement>) => {
    focus.onFocus(event);
    if (event.target !== event.currentTarget) {
      heldRun.current = event.target.getAttribute("data-timeline-run");
    }
  };
  if (read.data !== undefined || readingAgain) {
    const held = place.current?.issueKey === issueKey ? place.current.height : undefined;
    return (
      <section
        aria-label={TIMELINE_WORDS.chart}
        className={`min-w-0 text-page-ink outline-none ${keysPressed ? "" : NO_FRAME_BEFORE_KEYS}`}
        data-timeline=""
        data-timeline-keys={keysPressed ? "" : undefined}
        onBlur={focus.onBlur}
        onFocus={focusIn}
        ref={sectionBox}
        style={read.data === undefined && held !== undefined ? { minHeight: held } : undefined}
        tabIndex={-1}
      >
        {read.data === undefined ? (
          <>
            <div aria-busy="true" aria-label={TIMELINE_WORDS.tasks} role="tree" tabIndex={-1} />
            <LoadingLine className="text-sm" {...pageChrome}>
              {TIMELINE_WORDS.loading}
            </LoadingLine>
          </>
        ) : (
          <TimelineChart
            place={place}
            placing={placing}
            read={read.data}
            section={section}
            {...shown}
          />
        )}
      </section>
    );
  }
  return read.isError ? (
    <div className="contents" ref={failedBox}>
      <FailedReadLine
        failure={read.errorUpdateCount}
        message={TIMELINE_WORDS.unreadable}
        onRetry={() => void read.refetch()}
        retrying={read.isFetching}
      />
    </div>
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
  { label: TIMELINE_WORDS.since.off, short: TIMELINE_WORDS.show_all_short, value: "off" },
  { label: TIMELINE_WORDS.since.day, value: "day" },
  { label: TIMELINE_WORDS.since.three_days, value: "three_days" },
  { label: TIMELINE_WORDS.since.week, value: "week" },
] as const satisfies readonly { label: string; short?: string; value: Since }[];
const NARROW_CONTROLS_QUERY = "(width < 40rem)";
const NO_FRAME_BEFORE_KEYS = "[&_:focus-visible]:outline-none";
const TICK_CLEARANCE = 4;
const TICK_MARKS =
  "[data-timeline-now], [data-timeline-due], [data-timeline-finish-label], [data-timeline-edge]";
const TICK_ROOM = 64;
const MOST_TICKS = 8;
const LABEL_ROOM = 40;
const DUE_ROOM = 84;
const EDGE_ROOM = 112;
const FINISH_ROOM = 92;
const LINE_CLEARANCE = 8;

interface Edges {
  readonly left: readonly string[];
  readonly right: readonly string[];
}

function touches(box: DOMRect, mark: DOMRect): boolean {
  return (
    box.left < mark.right + TICK_CLEARANCE &&
    box.right > mark.left - TICK_CLEARANCE &&
    box.top < mark.bottom &&
    box.bottom > mark.top
  );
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

function finishSpotOf(
  mark: number,
  room: number,
  now: number,
  due: { readonly flag: number; readonly left: boolean; readonly raised: boolean } | undefined,
  leftEdge: boolean,
  rightEdge: boolean
): { readonly left: number; readonly raised: boolean } | undefined {
  const left = Math.min(Math.max(mark - FINISH_ROOM / 2, 0), Math.max(room - FINISH_ROOM, 0));
  const meets = (from: number, to: number) => left < to && left + FINISH_ROOM > from;
  const dueMeets =
    due !== undefined &&
    (due.left ? meets(due.flag - DUE_ROOM, due.flag) : meets(due.flag, due.flag + DUE_ROOM));
  const low =
    meets(now - LABEL_ROOM / 2, now + LABEL_ROOM / 2) ||
    (leftEdge && meets(0, EDGE_ROOM)) ||
    (rightEdge && meets(room - EDGE_ROOM, room)) ||
    (due !== undefined && !due.raised && dueMeets);
  if (!low) return { left, raised: false };
  if (due?.raised && dueMeets) return undefined;
  return { left, raised: true };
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
    <span
      className={`absolute bottom-1 rounded-xs bg-page-paper px-1 text-xs font-semibold whitespace-nowrap text-page-waiting-text ${
        side === "left" ? "left-0" : "right-0"
      }`}
    >
      <TextButton
        aria-label={`${said}. ${TIMELINE_WORDS.edge_open}`}
        data-timeline-edge={side}
        onClick={onPress}
        title={TIMELINE_WORDS.edge_open}
        tone="inherit"
      >
        {side === "left" ? `‹ ${said}` : `${said} ›`}
      </TextButton>
    </span>
  );
}

function keyOf(
  tasks: readonly TimelineTask[],
  outputs: readonly TimelineOutput[],
  columns: readonly OutputColumn[] | undefined,
  planned: boolean,
  late: boolean,
  now: number,
  children: { readonly closes: boolean; readonly statuses: ReadonlySet<string> }
): readonly { readonly look: string; readonly words: string }[] {
  const runs = tasks.flatMap((task) => task.runs);
  const every = [
    ...tasks.flatMap((task) => task.outputs),
    ...(columns === undefined ? outputs : []),
  ];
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
    ...CHILD_STATUSES.map((status) => ({
      look: ROLE_LOOK[STATUS_ROLES[status] ?? "implement"],
      shown: children.statuses.has(status),
      words: statusText(status),
    })),
    {
      look: `w-1.5! h-2.5! ${CLOSED_LOOK}`,
      shown: children.closes,
      words: TIMELINE_WORDS.closed_key,
    },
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
      shown:
        pulls.some((marks) => marks.merged !== undefined) ||
        columns?.some((column) => column.merged > 0) === true,
      words: TIMELINE_WORDS.merged_key,
    },
    {
      look: `w-[7px]! ${DOCUMENT_LOOK}`,
      shown:
        every.some((output) => output.kind === "document") ||
        columns?.some((column) => column.merged === 0 && column.documents > 0) === true,
      words: TIMELINE_WORDS.document_key,
    },
  ].filter((entry) => entry.shown);
}

interface ChildItem {
  readonly child: TimelineChildIssue;
  readonly key: string;
}

interface ChildFold {
  readonly children: readonly TimelineChildIssue[];
  readonly group: "finished" | "not_started";
  readonly key: string;
}

type Row = ChildFold | ChildItem | Fold | TimelineTask;

const WAITING_FOLD = "+#not_started";
const FINISHED_FOLD = "+#finished";

function without(held: ReadonlySet<string>, key: string): ReadonlySet<string> {
  const next = new Set(held);
  next.delete(key);
  return next;
}

function childItem(child: TimelineChildIssue): ChildItem {
  return { child, key: `#${child.key}` };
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
  place,
  placing,
  read,
  section,
}: Omit<TimelineProps, "issueKey"> & {
  readonly place: RefObject<ChartPlace | undefined>;
  readonly placing: RefObject<boolean>;
  readonly read: IssueTimeline;
  readonly section: RefObject<HTMLElement | null>;
}): ReactNode {
  const [kept] = useState(() =>
    place.current?.issueKey === read.issue_key ? place.current : undefined
  );
  const ratio = read.estimate_ratio ?? null;
  const closed = instant(read.closed_at);
  const dispatchMinute = useDispatchMinute(closed === undefined);
  const now = closed ?? dispatchMinute ?? instant(read.as_of) ?? 0;
  const [zoom, setZoom] = useState<Zoom>(
    () => kept?.zoom ?? firstZoom(read.tasks, read.outputs, now)
  );
  const [since, setSince] = useState<Since>(kept?.since ?? "off");
  const narrow = useMediaQuery(NARROW_CONTROLS_QUERY);
  const [keyOpen, setKeyOpen] = useState(kept?.keyOpen ?? false);
  const keyId = `timeline-key-${read.issue_key}`;
  const [room, setRoom] = useState(MOST_TICKS * TICK_ROOM);
  const [touching, setTouching] = useState<ReadonlySet<number>>(() => new Set());
  const [finishOpen, setFinishOpen] = useState(kept?.finishOpen ?? false);
  const finishId = `timeline-finish-${read.issue_key}`;
  const timeZone = useMemo(() => new Intl.DateTimeFormat().resolvedOptions().timeZone, []);
  const clock = useMemo(() => wallClock(timeZone), [timeZone]);
  const day = useMemo(() => {
    const format = new Intl.DateTimeFormat("en-GB", { day: "numeric", month: "short", timeZone });
    return (at: number) => format.format(at);
  }, [timeZone]);
  const dayParts = useMemo(() => {
    const format = new Intl.DateTimeFormat("en-GB", {
      day: "numeric",
      month: "short",
      timeZone,
      year: "numeric",
    });
    return (at: number) => {
      const parts = format.formatToParts(at);
      const part = (type: Intl.DateTimeFormatPartTypes) =>
        parts.find((one) => one.type === type)?.value ?? "";
      return { day: part("day"), month: part("month"), year: part("year") };
    };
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
  const all = useMemo(() => timelineTasks(read), [read]);
  const planned = useMemo(
    () => (closed === undefined ? forecasts(all, now, ratio) : new Map<string, Span>()),
    [all, closed, now, ratio]
  );
  const needsOf = useMemo(() => openNeeds(all), [all]);
  const waitedOn = useMemo(() => waitingOn(all), [all]);
  const undated = useMemo(
    () => (closed === undefined ? undatedTasks(all) : undefined),
    [all, closed]
  );
  const waits = useMemo(() => waitsFor(all, planned, now), [all, now, planned]);
  const { names, noteName } = useTaskNames();
  const navigate = useNavigate();
  const openChild = (key: string) => {
    const href = childIssueHref(key);
    if (href !== undefined) navigate(href);
  };
  const tasks = useMemo(() => {
    const shown =
      only === undefined ? all : all.filter((task) => task.in_plan && only.has(task.key));
    if (order === undefined) return shown;
    const place = new Map(order.map((key, index) => [key, index]));
    const rank = (task: TimelineTask) =>
      task.in_plan ? (place.get(task.key) ?? order.length) : order.length + 1;
    return [...shown].sort((one, other) => rank(one) - rank(other));
  }, [all, only, order]);
  const outputs = only === undefined ? read.outputs : [];
  const own = useMemo(() => tasks.filter((task) => !isChild(task)), [tasks]);
  const children = useMemo(
    () => (only === undefined ? read.child_issues : []),
    [only, read.child_issues]
  );
  const groups = useMemo(() => childGroups(children, now), [children, now]);
  const closes = useMemo(() => closeDays(groups.finished, clock), [clock, groups.finished]);
  const childTasks = useMemo(() => {
    const byIssue = new Map<string, TimelineTask[]>();
    for (const task of all) {
      if (task.issue_key === undefined) continue;
      byIssue.set(task.issue_key, [...(byIssue.get(task.issue_key) ?? []), task]);
    }
    return byIssue;
  }, [all]);
  const due = read.due_date === null ? undefined : dayEnd(read.due_date, clock);
  const finish = useMemo(
    () => (closed === undefined ? finishOf(all, planned, due, now, ratio) : undefined),
    [all, closed, due, now, planned, ratio]
  );
  const late = useMemo(
    () => (finish?.lateness === "late" ? lateChain(all, planned, due, now) : new Set<string>()),
    [all, due, finish, now, planned]
  );
  const span = timeWindow(
    [...own.flatMap(taskTimes), ...outputs.flatMap(outputTimes), ...childTimes(groups, now)],
    [
      ...own.flatMap((task) => planned.get(task.key)?.to ?? []),
      ...(due === undefined || closed !== undefined ? [] : [due]),
    ],
    now,
    zoom
  );
  const axis = axisOf(
    span.from,
    span.to,
    Math.min(MOST_TICKS, Math.floor(room / TICK_ROOM)),
    clock
  );
  const reach = SINCE_SPANS[since];
  const most = mostAtOnce(all, now);
  const ran = ranAtOnce(all, now);
  const freed = useMemo(() => freedBy(all, planned, now), [all, now, planned]);
  const historyFailed = ratio === null && read.signs_incomplete === true;
  const frame: Frame = {
    axis,
    closed: closed !== undefined,
    cut: reach === undefined ? undefined : now - reach,
    day,
    due,
    finish: finish === undefined ? undefined : { at: finish.at, late: finish.lateness === "late" },
    freed,
    historyFailed,
    late,
    most,
    names,
    now,
    ratio,
    room,
    when: (at) => `${day(at)} ${hours.format(at)}`,
  };
  const between =
    finish === undefined || day(finish.early) === day(finish.last)
      ? undefined
      : TIMELINE_WORDS.finish_between(dayParts(finish.early), dayParts(finish.last));
  const dueDay = due === undefined ? "" : day(due - 1);
  const finishDetail = [
    ...(ratio === null
      ? [historyFailed ? TIMELINE_WORDS.finish_history_failed : TIMELINE_WORDS.finish_no_history]
      : [
          TIMELINE_WORDS.expected_history(
            ratio.project,
            ratio.median,
            TIMELINE_WORDS.finish_range(ratio.tasks, ratio.q25, ratio.q75)
          ),
          ...(between === undefined ? [] : [TIMELINE_WORDS.finish_range_dates]),
        ]),
    ran === 0 ? TIMELINE_WORDS.finish_one_at_once : TIMELINE_WORDS.finish_at_once(most),
  ].join(" ");
  const counts = taskCounts(all, now);
  const owned = counts.done + counts.underWay + counts.notStarted;
  const omittedChildren = read.omitted_child_issues;
  const longChildren = groups.moving.filter((child) => longInStatus(child, now)).length;
  const ownCounts = TIMELINE_WORDS.counts(counts.done, counts.underWay, counts.notStarted);
  const countsLine = [
    ...(owned === 0
      ? []
      : [children.length === 0 ? ownCounts : `${TIMELINE_WORDS.tasks}: ${ownCounts}`]),
    ...(read.omitted_tasks > 0 ? [TIMELINE_WORDS.omitted(read.omitted_tasks)] : []),
    ...(children.length === 0
      ? []
      : [
          TIMELINE_WORDS.children_counts(
            groups.finished.length,
            groups.moving.length,
            groups.waiting.length
          ),
        ]),
    ...(longChildren === 0
      ? []
      : [TIMELINE_WORDS.children_long(longChildren, groups.moving.length, STATUS_LIMIT / DAY)]),
    ...(omittedChildren > 0 ? [TIMELINE_WORDS.children_omitted(omittedChildren)] : []),
    ...(children.some((child) => child.spans === null) ? [TIMELINE_WORDS.child_times_failed] : []),
  ].join(" ");
  const columnsEnd = Math.min(axis.to, now);
  const columns =
    outputs.length === 0 || columnsEnd <= axis.from
      ? undefined
      : outputColumns(
          outputs,
          axis.from,
          columnsEnd,
          (room * (columnsEnd - axis.from)) / (axis.to - axis.from)
        );
  const agents = agentsAtOnce(tasks, axis.from, Math.min(now, axis.to), now);
  const [pointed, setPointed] = useState<string | undefined>(undefined);
  const [within, setWithin] = useState<string | undefined>(undefined);
  const arrows = needArrows(own, planned, pointed ?? within);
  const box = useRef<HTMLDivElement | null>(null);
  const head = useRef<HTMLDivElement | null>(null);
  const list = useRef<HTMLDivElement | null>(null);
  const [focused, setFocused] = useState<string | undefined>(kept?.focused);
  const [detailed, setDetailed] = useState<string | undefined>(kept?.detailed);
  const keyed = useRef(false);
  const pressed = useRef<
    { readonly key: string | null; readonly x: number; readonly y: number } | undefined
  >(undefined);
  const [opened, setOpened] = useState<ReadonlySet<string>>(() => kept?.opened ?? new Set());
  const [shut, setShut] = useState<ReadonlySet<string>>(() => kept?.shut ?? new Set());
  const relanding = useRef(kept?.land);
  useLayoutEffect(() => {
    place.current = {
      detailed,
      finishOpen,
      focused,
      foldOf: (key) =>
        rows.find(
          (row) =>
            ("tasks" in row && row.tasks.some((task) => task.key === key)) ||
            ("children" in row && row.children.some((child) => childItem(child).key === key))
        )?.key,
      height: section.current?.getBoundingClientRect().height ?? 0,
      issueKey: read.issue_key,
      keyOpen,
      land,
      opened,
      shut,
      since,
      zoom,
    };
  });
  const [reveal, setReveal] = useState<string | undefined>(undefined);
  const folds = useMemo(() => foldRuns(own, now), [now, own]);
  const landFold =
    land === undefined
      ? undefined
      : folds.find((row) => "tasks" in row && row.tasks.some((task) => task.key === land))?.key;
  useLayoutEffect(() => {
    if (landFold === undefined) return;
    setOpened((held) => (held.has(landFold) ? held : new Set(held).add(landFold)));
    setShut((held) => (held.has(landFold) ? without(held, landFold) : held));
  }, [landFold]);
  const unfolded = (key: string) => !shut.has(key) && (opened.has(key) || key === landFold);
  const rows = useMemo((): readonly Row[] => {
    const childFolds: readonly ChildFold[] = [
      ...(groups.waiting.length === 0
        ? []
        : [{ children: groups.waiting, group: "not_started" as const, key: WAITING_FOLD }]),
      ...(groups.finished.length === 0
        ? []
        : [{ children: groups.finished, group: "finished" as const, key: FINISHED_FOLD }]),
    ];
    const shown = (key: string) => !shut.has(key) && (opened.has(key) || key === landFold);
    return [
      ...folds.flatMap((row): readonly Row[] =>
        "tasks" in row && shown(row.key) ? [row, ...row.tasks] : [row]
      ),
      ...groups.moving.map(childItem),
      ...childFolds.flatMap((fold): readonly Row[] =>
        shown(fold.key) ? [fold, ...fold.children.map(childItem)] : [fold]
      ),
    ];
  }, [folds, groups, landFold, opened, shut]);
  const stop = [land, focused].find((key) => rows.some((row) => row.key === key)) ?? rows[0]?.key;
  useEffect(() => {
    const inList = (target: EventTarget | null): target is Element =>
      target instanceof Element && list.current?.contains(target) === true;
    const keyDown = (event: KeyboardEvent) => {
      if (event.key !== "Tab" && !inList(event.target)) return;
      keyed.current = true;
      setTimeout(() => {
        keyed.current = false;
      });
    };
    const pointerDown = (event: PointerEvent) => {
      const row = inList(event.target) ? event.target.closest<HTMLElement>(TIMELINE_ROW) : null;
      pressed.current =
        event.button === 0
          ? {
              key: row?.dataset.timelineTask ?? null,
              x: event.clientX,
              y: event.clientY,
            }
          : undefined;
    };
    const pointerUp = (event: PointerEvent) => {
      const press = pressed.current;
      if (press === undefined) return;
      pressed.current = undefined;
      if (
        Math.abs(event.clientX - press.x) > PRESS_SLOP ||
        Math.abs(event.clientY - press.y) > PRESS_SLOP
      ) {
        return;
      }
      setDetailed(press.key ?? undefined);
    };
    const pointerCancel = () => {
      pressed.current = undefined;
    };
    window.addEventListener("keydown", keyDown, true);
    window.addEventListener("pointerdown", pointerDown, true);
    window.addEventListener("pointerup", pointerUp, true);
    window.addEventListener("pointercancel", pointerCancel, true);
    return () => {
      window.removeEventListener("keydown", keyDown, true);
      window.removeEventListener("pointerdown", pointerDown, true);
      window.removeEventListener("pointerup", pointerUp, true);
      window.removeEventListener("pointercancel", pointerCancel, true);
    };
  }, []);
  const focusIn = (event: FocusEvent<HTMLDivElement>) => {
    if (pressed.current !== undefined || placing.current) return;
    const row =
      event.target instanceof Element ? event.target.closest<HTMLElement>(TIMELINE_ROW) : null;
    const key = keyed.current ? row?.dataset.timelineTask : undefined;
    if (key === undefined) setDetailed(undefined);
    else flushSync(() => setDetailed(key));
  };
  const focusOut = (event: FocusEvent<HTMLDivElement>) => {
    if (pressed.current !== undefined) return;
    if (event.relatedTarget instanceof Node && list.current?.contains(event.relatedTarget)) return;
    setDetailed(undefined);
  };
  const toggle = (key: string) => {
    const fold = rows.find((row) => row.key === key);
    if (fold === undefined || !("tasks" in fold || "children" in fold)) return;
    if (unfolded(key)) {
      setOpened((held) => without(held, key));
      setShut((held) => new Set(held).add(key));
      return;
    }
    setShut((held) => without(held, key));
    setOpened((held) => new Set(held).add(key));
    const first = "tasks" in fold ? fold.tasks[0] : fold.children[0];
    setReveal(first === undefined ? undefined : "tasks" in fold ? first.key : `#${first.key}`);
  };
  useTimelineKeys({
    holdsEscape,
    list,
    pageKeys,
    onEnter: (key) => {
      const row = rows.find((one) => one.key === key);
      if (row === undefined) return;
      if ("child" in row) openChild(row.child.key);
      else if ("tasks" in row || "children" in row) toggle(key);
      else onEnterRow?.(row);
    },
  });
  useLayoutEffect(() => {
    if (reveal === undefined) return;
    setReveal(undefined);
    setFocused(reveal);
    placing.current = true;
    box.current
      ?.querySelector<HTMLElement>(`[data-timeline-task="${CSS.escape(reveal)}"]`)
      ?.focus({ preventScroll: true });
    placing.current = false;
  }, [placing, reveal]);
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
    const element = head.current;
    if (element === null) return;
    const marks = [...element.querySelectorAll<HTMLElement>(TICK_MARKS)].map((mark) =>
      mark.getBoundingClientRect()
    );
    const next = new Set(
      [...element.querySelectorAll<HTMLElement>("[data-timeline-tick]")].flatMap((tick) => {
        const box = tick.getBoundingClientRect();
        return marks.some((mark) => touches(box, mark)) ? [Number(tick.dataset.timelineTick)] : [];
      })
    );
    setTouching((held) =>
      held.size === next.size && [...next].every((at) => held.has(at)) ? held : next
    );
  });
  useLayoutEffect(() => {
    const frameBox = box.current?.getBoundingClientRect();
    if (frameBox === undefined) return;
    const trackOf = (key: string) =>
      box.current
        ?.querySelector(`[data-timeline-task="${CSS.escape(key)}"] [data-timeline-track]`)
        ?.getBoundingClientRect();
    const place = (at: number) => Math.min(100, Math.max(0, share(axis, at))) / 100;
    const marks = [due, finish?.at, now].filter(
      (at): at is number => at !== undefined && share(axis, at) >= 0 && share(axis, at) <= 100
    );
    const clear = (toX: number, track: DOMRect) => {
      const lines = marks.map(
        (at) => track.left - frameBox.left + (track.width * share(axis, at)) / 100
      );
      const nearOf = (x: number) => lines.find((line) => Math.abs(x - line) < LINE_CLEARANCE);
      let held = toX;
      let near = nearOf(held);
      while (near !== undefined) {
        held = Math.ceil(near + LINE_CLEARANCE);
        near = nearOf(held);
      }
      return held;
    };
    const drawn = arrows.flatMap(({ at, from, start, to }) => {
      const one = trackOf(from);
      const other = trackOf(to);
      if (one === undefined || other === undefined || other.top === one.top) return [];
      const x = Math.round(one.left - frameBox.left + one.width * place(at));
      const y = Math.round(one.top - frameBox.top + 18);
      const toX = clear(
        Math.round(other.left - frameBox.left + other.width * place(start) + 4),
        other
      );
      const down = other.top > one.top;
      const end = Math.round(other.top - frameBox.top + (down ? 12 : 24));
      const head = down ? end - 4 : end + 4;
      return [`M${x} ${y}H${toX}V${end}M${toX - 3} ${head}L${toX} ${end}L${toX + 3} ${head}`];
    });
    const next = drawn.join("");
    setPaths((held) => (held === next ? held : next));
  });
  useLayoutEffect(() => {
    const again = relanding.current === land;
    relanding.current = undefined;
    if (land === undefined || again) return;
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
  const finishPlace = finish === undefined ? undefined : share(axis, finish.at);
  const finishSpot =
    finishPlace === undefined || finishPlace < 0 || finishPlace > 100
      ? undefined
      : finishSpotOf(
          x(finishPlace),
          room,
          x(nowPlace),
          dueShown && dueSpot !== undefined ? { flag: x(duePlace), ...dueSpot } : undefined,
          edges.left.length > 0,
          edges.right.length > 0
        );
  const raised = dueSpot?.raised === true || finishSpot?.raised === true;
  const covered = (place: number): boolean => {
    const at = x(place);
    if (Math.abs(at - x(nowPlace)) < LABEL_ROOM) return true;
    if (
      finishSpot !== undefined &&
      !finishSpot.raised &&
      at > finishSpot.left - LABEL_ROOM / 2 &&
      at < finishSpot.left + FINISH_ROOM + LABEL_ROOM / 2
    )
      return true;
    if (edges.left.length > 0 && at < EDGE_ROOM) return true;
    if (edges.right.length > 0 && at > room - EDGE_ROOM) return true;
    if (!dueShown || dueSpot === undefined || dueSpot.raised) return false;
    const flag = x(duePlace);
    return dueSpot.left
      ? at > flag - DUE_ROOM - LABEL_ROOM / 2 && at < flag + LABEL_ROOM / 2
      : at > flag - LABEL_ROOM / 2 && at < flag + DUE_ROOM + LABEL_ROOM / 2;
  };
  const shownTicks = axis.ticks.filter((tick) => !covered(share(axis, tick.at)));
  const label = "absolute bottom-2 -translate-x-1/2 text-xs whitespace-nowrap";
  const nowAt = Math.min(100, Math.max(0, nowPlace));
  const nowLabel =
    x(nowAt) + LABEL_ROOM / 2 > room
      ? label.replace("-translate-x-1/2", "-translate-x-full")
      : label;
  const key = keyOf(
    own,
    outputs,
    columns,
    own.some((task) => planned.has(task.key)),
    own.some((task) => late.has(task.key)),
    now,
    {
      closes: closes.length > 0,
      statuses: new Set(
        groups.moving.flatMap((child) => (child.spans ?? []).map((span) => span.status))
      ),
    }
  );
  const firstClose = closes[0];
  const lastClose = closes[closes.length - 1];
  const finishedWords = TIMELINE_WORDS.children_finished(
    groups.finished.length,
    firstClose === undefined ? undefined : day(firstClose.from),
    lastClose === undefined ? undefined : day(lastClose.from)
  );
  if (own.length === 0 && outputs.length === 0 && children.length === 0) return null;
  return (
    <>
      <div className="mb-3 flex min-w-0 flex-wrap items-center gap-x-4 gap-y-2 text-sm text-page-quiet">
        <span className="flex flex-wrap items-center gap-2" {...pageChrome}>
          {TIMELINE_WORDS.time_shown}
          <SegmentedControl
            label={TIMELINE_WORDS.time_shown}
            onChange={setZoom}
            parts={ZOOM_PARTS}
            size="compact"
            value={zoom}
          />
        </span>
        <span className="flex flex-wrap items-center gap-2" {...pageChrome}>
          {narrow ? TIMELINE_WORDS.changed_short : TIMELINE_WORDS.changed}
          <SegmentedControl
            label={TIMELINE_WORDS.changed}
            narrow={narrow}
            onChange={setSince}
            parts={SINCE_PARTS}
            size="compact"
            value={since}
          />
        </span>
      </div>
      <div className="mb-2 empty:hidden">
        {countsLine === "" ? null : (
          <p className="m-0 text-sm" data-timeline-counts="" {...pageChrome}>
            {countsLine}
          </p>
        )}
        {finish === undefined ? null : (
          <>
            <p className="m-0 text-sm" data-timeline-finish="" {...pageChrome}>
              <DisclosureButton
                aria-controls={finishId}
                data-timeline-finish-button=""
                dense
                onClick={() => setFinishOpen((held) => !held)}
                open={finishOpen}
              >
                {TIMELINE_WORDS.finish(day(finish.at))}
                {between === undefined ? null : ` ${between}`}.
                {finish.lateness === "may_be_late"
                  ? ` ${TIMELINE_WORDS.finish_may_be_late(dueDay)}`
                  : null}
                {finish.lateness === "late" ? (
                  <>
                    {" "}
                    <span className="whitespace-nowrap text-page-failed">
                      {TIMELINE_WORDS.finish_late(dueDay)}
                    </span>
                  </>
                ) : null}
              </DisclosureButton>
              {finish.unestimated + finish.undated === 0
                ? null
                : ` ${TIMELINE_WORDS.finish_uncounted(finish.unestimated, finish.undated)}`}
            </p>
            <p
              className="m-0 max-w-prose text-xs text-page-muted"
              data-timeline-finish-detail=""
              hidden={!finishOpen}
              id={finishId}
              {...pageChrome}
            >
              {finishDetail}
            </p>
          </>
        )}
      </div>
      <div className="mb-1 text-xs font-semibold text-page-quiet min-[762px]:hidden">
        <DisclosureButton
          aria-controls={keyId}
          data-timeline-key-button=""
          dense
          onClick={() => setKeyOpen((held) => !held)}
          open={keyOpen}
        >
          {TIMELINE_WORDS.key}
        </DisclosureButton>
      </div>
      <ul
        aria-label={TIMELINE_WORDS.key}
        className={`m-0 mb-1 flex list-none flex-wrap gap-x-4 gap-y-1 p-0 text-xs text-page-quiet ${
          keyOpen ? "" : "max-[761px]:hidden"
        }`}
        data-timeline-key=""
        id={keyId}
      >
        {key.map(({ look, words }) => (
          <li className="flex items-center gap-2" key={words} {...pageChrome}>
            <i aria-hidden="true" className={`inline-block h-[7px] w-3.5 ${look}`} />
            {words}
          </li>
        ))}
      </ul>
      <div className="relative isolate min-w-0" ref={box}>
        <div className={ROW}>
          <span className="max-[761px]:hidden" />
          <div
            className={`relative min-w-0 ${raised ? "h-10" : "h-6"}`}
            data-timeline-head=""
            ref={head}
          >
            {shownTicks.map((tick) => (
              <span
                aria-hidden="true"
                className={`${label} text-page-quiet ${touching.has(tick.at) ? "invisible" : ""}`}
                data-timeline-tick={tick.at}
                key={tick.at}
                style={{ left: `${share(axis, tick.at)}%` }}
              >
                {(tick.day ? day : hours.format)(tick.at)}
              </span>
            ))}
            <span
              aria-hidden="true"
              className={`${nowLabel} bg-page-paper px-1 font-semibold`}
              data-timeline-now=""
              style={{ left: `${nowAt}%` }}
            >
              {frame.closed ? TIMELINE_WORDS.closed : TIMELINE_WORDS.now}
            </span>
            <div className="absolute inset-x-0 bottom-0 h-1.5">
              <Lines frame={frame} />
              <NowLine frame={frame} />
            </div>
            {edges.left.length === 0 ? null : (
              <EdgeButton onPress={() => setZoom("all")} side="left" words={edges.left} />
            )}
            {edges.right.length === 0 ? null : (
              <EdgeButton onPress={() => setZoom("all")} side="right" words={edges.right} />
            )}
            {finish === undefined || finishSpot === undefined ? null : (
              <span
                className={`absolute bg-page-paper px-1 text-xs font-semibold whitespace-nowrap ${
                  finishSpot.raised ? "bottom-6" : "bottom-2"
                } ${frame.finish?.late ? "text-page-failed" : "text-page-step"}`}
                data-timeline-finish-label=""
                style={{ left: `${(100 * finishSpot.left) / room}%` }}
                {...pageChrome}
              >
                {TIMELINE_WORDS.finish_edge(day(finish.at))}
              </span>
            )}
            {due === undefined || !dueShown || dueSpot === undefined ? null : (
              <>
                <span
                  className={`absolute text-xs font-semibold whitespace-nowrap text-page-waiting-text ${
                    dueSpot.raised ? "bottom-6" : "bottom-2"
                  } ${dueSpot.left ? "-translate-x-full pr-3" : "pl-3"}`}
                  data-timeline-due=""
                  style={{ left: `${duePlace}%` }}
                  {...pageChrome}
                >
                  {TIMELINE_WORDS.due(day(due - 1))}
                </span>
                <svg
                  aria-hidden="true"
                  className="absolute bottom-0 -ml-px h-[11px] w-[9px] text-page-waiting"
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
        <div
          aria-label={TIMELINE_WORDS.tasks}
          onBlur={focusOut}
          onFocus={focusIn}
          ref={list}
          role="tree"
        >
          {rows.map((task) =>
            "children" in task ? (
              <FoldRow
                count={task.children.length}
                frame={frame}
                group={task.group}
                key={task.key}
                onFocus={setFocused}
                onToggle={toggle}
                open={unfolded(task.key)}
                rowKey={task.key}
                stop={task.key === stop}
                words={
                  task.group === "not_started"
                    ? TIMELINE_WORDS.children_not_started(task.children.length)
                    : finishedWords
                }
              >
                {task.group === "finished" && closes.length > 0 ? (
                  <CloseMarks days={closes} frame={frame} />
                ) : undefined}
              </FoldRow>
            ) : "child" in task ? (
              <ChildIssueRow
                child={task.child}
                frame={frame}
                key={task.key}
                needsOf={needsOf}
                onFocus={setFocused}
                detailed={task.key === detailed}
                rowKey={task.key}
                stop={task.key === stop}
                tasks={childTasks.get(task.child.key) ?? []}
              />
            ) : "tasks" in task ? (
              <FoldRow
                count={task.tasks.length}
                frame={frame}
                key={task.key}
                onFocus={setFocused}
                onToggle={toggle}
                open={unfolded(task.key)}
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
                detailed={task.key === detailed}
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
        {outputs.length === 0 ? null : (
          <OutputsRow columns={columns} frame={frame} outputs={outputs} />
        )}
        <svg
          aria-hidden="true"
          className="pointer-events-none absolute inset-0 size-full overflow-visible max-[761px]:hidden"
        >
          <path className={`${pageGanttLink} ${pageTimelineArrow}`} d={paths} fill="none" />
        </svg>
      </div>
      <TaskNameReads issue={read.issue_key} noteName={noteName} tasks={all} />
    </>
  );
}
