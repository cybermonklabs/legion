import type {
  IssueTimeline,
  MilestoneRead,
  TimelineChildIssue,
  TimelineOutput,
  TimelineTask,
} from "@legion/contracts/dispatch-api-v2";
import { ageText } from "@legion/contracts/elapsed-text";
import { DisclosureButton } from "@legion/design/ui";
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
import { issueMilestonesQuery, issueTimelineQuery } from "../../../api/queries";
import { focusLost } from "../../../components/focus-place";
import { LoadingLine } from "../../../components/LoadingLine";
import { SegmentedControl } from "../../../components/SegmentedControl";
import { useMediaQuery } from "../../../hooks/useDialog";
import { ENTRY_CONTROLS } from "../../../lib/roving";
import { pageGanttPlanned } from "../../../theme/classes";
import { useReadAgainFocus } from "../../doc/read-again-focus";
import { pageChrome } from "../page-marks";
import { GanttChart, type GanttPart, PANE_NOW_AT } from "../plan-filter/GanttChart";
import { useMinute } from "../plan-filter/gantt-clock";
import {
  childTask,
  childTaskKey,
  type GanttBars,
  type GanttLayout,
} from "../plan-filter/gantt-rows";
import { axisOf, dayEnd, type WallClock, wallClock } from "../plan-filter/gantt-time";
import { planOrder } from "../plan-filter/plan-order";
import { FailedReadLine } from "../slots/failed-read-line";
import { FAILED_READ_RETRY } from "../tree-focus";
import { useMilestonesShown } from "./milestone-due-write";
import { useMilestoneForecasts } from "./milestone-forecast";
import { ownerFinish } from "./milestone-owner-dates";
import { CHECKED_WORDS } from "./since-last-check";
import { OUTSIDE_KEY, OutsideWords, outsideParts } from "./TimelineOutside";
import {
  type AgentsKnown,
  agentsStrip,
  CLOSED_LOOK,
  DOCUMENT_LOOK,
  type Frame,
  foldParts,
  LATE_LOOK,
  outputsParts,
  PR_OPEN_LOOK,
  PR_WAITS_LOOK,
  QUIET_LINE_LOOK,
  ROLE_LOOK,
  type RowParts,
  SENT_BACK_LOOK,
  STOPPED_LOOK,
  taskParts,
} from "./TimelineRows";
import { TaskNameReads, useTaskNames } from "./task-names";
import {
  agentsAtOnce,
  changedAfter,
  countedRuns,
  DAY,
  endNotKnown,
  type Fold,
  firstZoom,
  foldRuns,
  forecasts,
  freedBy,
  instant,
  isChild,
  issueFinish,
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
  slotHolders,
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
  childGroups,
  childTimes,
  closeDays,
  longInStatus,
  STATUS_LIMIT,
} from "./timeline-children";
import {
  firstOpenMilestone,
  type MilestoneHeading,
  type MilestoneItem,
  memberRowKey,
  milestoneArrows,
  milestoneItems,
  milestoneRanks,
  OUTSIDE_MILESTONES,
  outsideMilestones,
} from "./timeline-milestone-rows";
import { headingParts, milestoneKeyEntries, milestoneParts } from "./timeline-milestones";
import {
  type OutsideAgent,
  outsideAgents,
  outsideFirst,
  outsideLeftOut,
  outsideLines,
  outsidePresence,
  outsideTimes,
} from "./timeline-outside";
import { TIMELINE_WORDS } from "./timeline-words";

export interface TimelineProps {
  /** The reader's last look, in ms: the chart draws it as a dotted line, greys the rows that did
   *  not change since, and says in one sentence what finished since (`since-last-check.ts`). */
  readonly checkedAt?: number | undefined;
  /** The chart in a pane of about 600 px or on a phone (the Inbox's check-in): no controls of its
   *  time, at most `COMPACT_ROWS` rows and then a link to the whole chart on the Plan tab. */
  readonly compact?: boolean | undefined;
  readonly holdsEscape?: boolean;
  readonly issueKey: string;
  readonly land?: string | undefined;
  readonly nodeOf?: (
    task: TimelineTask
  ) => { readonly id: string; readonly type: string } | undefined;
  readonly onFocusRow?: (task: TimelineTask) => void;
  readonly onLand?: (row: HTMLElement, key: string) => void;
  readonly only?: ReadonlySet<string> | undefined;
  readonly order?: readonly string[] | undefined;
  readonly taskText?: (task: TimelineTask) => string | undefined;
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

const TIMELINE_ROW = "[data-timeline-task]";

function rowPlaces(row: HTMLElement): readonly HTMLElement[] {
  return [row, ...row.querySelectorAll<HTMLElement>(ENTRY_CONTROLS)];
}

export function Timeline({ issueKey, ...shown }: TimelineProps): ReactNode {
  const read = useQuery(issueTimelineQuery(issueKey));
  const milestones = useQuery(issueMilestonesQuery(issueKey));
  const shownMilestones = useMilestonesShown(issueKey, milestones.data);
  const milestonesFailed = milestones.isError && milestones.data === undefined;
  const readingAgain = read.data === undefined && read.isFetched && !read.isError;
  const section = useRef<HTMLElement | null>(null);
  const place = useRef<ChartPlace | undefined>(undefined);
  const placing = useRef(false);
  const heldFocus = useRef(false);
  const heldRun = useRef<string | null>(null);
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
        className="min-w-0 text-page-ink outline-none"
        data-timeline=""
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
          <>
            {milestonesFailed ? (
              <FailedReadLine
                failure={milestones.errorUpdateCount}
                message={TIMELINE_WORDS.milestones_unreadable}
                onRetry={() => void milestones.refetch()}
                retrying={milestones.isFetching}
              />
            ) : null}
            <TimelineChart
              place={place}
              placing={placing}
              milestones={shownMilestones}
              milestonesHere={milestones.data !== undefined}
              read={read.data}
              section={section}
              {...shown}
            />
          </>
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

/** The red Late line of an open issue past its due day, where the Plan view draws no timeline. */
export function TimelineLate({ read }: { readonly read: IssueTimeline }): ReactNode {
  const open = instant(read.closed_at) === undefined;
  const now = useMinute(open);
  const timeZone = useMemo(() => new Intl.DateTimeFormat().resolvedOptions().timeZone, []);
  const clock = useMemo(() => wallClock(timeZone), [timeZone]);
  const due = read.due_date === null ? undefined : dayEnd(read.due_date, clock);
  if (!open || due === undefined || now < due) return null;
  return (
    <p className="m-0 py-1 text-sm" data-timeline-finish="" {...pageChrome}>
      <LateWords day={dayWords(timeZone, clock, clock.read(now).year)(due - 1)} />
    </p>
  );
}

function LateWords({ day }: { readonly day: string }): ReactNode {
  return (
    <span className="inline-block max-w-full text-page-failed">
      {TIMELINE_WORDS.finish_late(day)}
    </span>
  );
}

function dayWords(timeZone: string, clock: WallClock, year: number): (at: number) => string {
  const format = new Intl.DateTimeFormat(undefined, { day: "numeric", month: "short", timeZone });
  const withYear = new Intl.DateTimeFormat(undefined, {
    day: "numeric",
    month: "short",
    timeZone,
    year: "numeric",
  });
  return (at) => (clock.read(at).year === year ? format : withYear).format(at);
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
const SWITCH =
  "flex max-w-full flex-wrap items-center gap-2 [&>fieldset]:max-w-full [&>fieldset]:flex-wrap";
function keyOf(
  tasks: readonly TimelineTask[],
  outputs: readonly TimelineOutput[],
  columns: readonly OutputColumn[] | undefined,
  planned: boolean,
  late: boolean,
  now: number,
  closes: boolean,
  idle: boolean,
  extra: readonly { readonly look: string; readonly shown: boolean; readonly words: string }[] = []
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
    {
      look: `w-1.5! h-2.5! ${CLOSED_LOOK}`,
      shown: closes,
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
    {
      look: `h-px! ${QUIET_LINE_LOOK}`,
      shown: runs.length > 0 || idle,
      words: TIMELINE_WORDS.no_step,
    },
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
    ...extra,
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

interface OutputsItem {
  readonly bare: true;
  readonly key: string;
}

interface MemberRow {
  readonly key: string;
  readonly member: TimelineTask;
}

type Row =
  | ChildFold
  | ChildItem
  | Fold
  | MemberRow
  | MilestoneHeading
  | MilestoneItem
  | OutputsItem
  | OutsideAgent
  | TimelineTask;

function taskIn(row: Row | undefined): TimelineTask | undefined {
  if (row === undefined) return undefined;
  if ("member" in row) return row.member;
  return "child" in row || "children" in row || "tasks" in row || "bare" in row || "outside" in row
    ? undefined
    : row;
}

const OUTPUTS_ROW = "+outputs";

const WAITING_FOLD = "+#not_started";
const FINISHED_FOLD = "+#finished";

function without(held: ReadonlySet<string>, key: string): ReadonlySet<string> {
  const next = new Set(held);
  next.delete(key);
  return next;
}

function childItem(child: TimelineChildIssue): ChildItem {
  return { child, key: childTaskKey(child.key) };
}

const NARROW_CONTROLS_QUERY = "(width < 40rem)";
const NARROWEST_CONTROLS_QUERY = "(width < 24rem)";
const MOST_TICKS = 12;

/** The least time a pane's chart shows at once: four days, so a near finish is not drawn wider
 *  than it is. The most is set by the chart's width, at `PANE_DAY_LEAST` pixels a day; the rest
 *  of the time scrolls in from the side. */
const PANE_VIEW_LEAST = 4 * DAY;

/** The time a pane's chart would show at once, in ms: now `PANE_NOW_AT` of the way in, and the
 *  latest of `ahead` (the finish and the due day) inside it, with a little room after. The chart
 *  shows less where that would make a day narrower than `PANE_DAY_LEAST`. */
function paneView(now: number, ahead: readonly number[]): number {
  const last = Math.max(now, ...ahead);
  const needed = ((last - now) / (1 - PANE_NOW_AT)) * 1.05;
  return Math.max(PANE_VIEW_LEAST, needed);
}

/** A pane's axis: the whole time (`whole`), and at least the time shown at once around now. */
function paneSpan(whole: Span, now: number, view: number): Span {
  return {
    from: Math.min(whole.from, now - PANE_NOW_AT * view),
    to: Math.max(whole.to, now + (1 - PANE_NOW_AT) * view),
  };
}

function TimelineChart({
  checkedAt,
  compact = false,
  holdsEscape = false,
  land,
  milestones,
  milestonesHere,
  nodeOf,
  onFocusRow,
  onLand,
  only,
  order,
  place,
  placing,
  read,
  section,
  taskText,
}: Omit<TimelineProps, "issueKey"> & {
  readonly milestones: readonly MilestoneRead[] | undefined;
  readonly milestonesHere: boolean;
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
  const minute = useMinute(closed === undefined);
  const now = closed ?? minute;
  const [zoom, setZoom] = useState<Zoom>(
    () => kept?.zoom ?? firstZoom(read.tasks, read.outputs, now)
  );
  const [since, setSince] = useState<Since>(kept?.since ?? "off");
  const narrow = useMediaQuery(NARROW_CONTROLS_QUERY);
  const narrowest = useMediaQuery(NARROWEST_CONTROLS_QUERY);
  const [keyOpen, setKeyOpen] = useState(kept?.keyOpen ?? false);
  const keyId = `timeline-key-${read.issue_key}`;
  const [room, setRoom] = useState(600);
  const [finishOpen, setFinishOpen] = useState(kept?.finishOpen ?? false);
  const finishId = `timeline-finish-${read.issue_key}`;
  const timeZone = useMemo(() => new Intl.DateTimeFormat().resolvedOptions().timeZone, []);
  const clock = useMemo(() => wallClock(timeZone), [timeZone]);
  const thisYear = clock.read(minute).year;
  const day = useMemo(() => dayWords(timeZone, clock, thisYear), [clock, thisYear, timeZone]);
  const sameDay = useCallback(
    (one: number, other: number) => {
      const first = clock.read(one);
      const second = clock.read(other);
      return first.year === second.year && first.month === second.month && first.day === second.day;
    },
    [clock]
  );
  const days = useMemo(() => {
    const format = new Intl.DateTimeFormat(undefined, { day: "numeric", month: "short", timeZone });
    return (from: number, to: number) => format.formatRange(from, to);
  }, [timeZone]);
  const hours = useMemo(
    () =>
      new Intl.DateTimeFormat(undefined, {
        hour: "2-digit",
        hourCycle: "h23",
        minute: "2-digit",
        timeZone,
      }),
    [timeZone]
  );
  const all = useMemo(() => timelineTasks(read), [read]);
  const counted = useMemo(() => countedRuns(read, all), [all, read]);
  const planned = useMemo(
    () => (closed === undefined ? forecasts(counted.tasks, now, ratio) : new Map<string, Span>()),
    [closed, counted, now, ratio]
  );
  const needsOf = useMemo(() => openNeeds(all), [all]);
  const waitedOn = useMemo(() => waitingOn(all), [all]);
  const undated = useMemo(
    () => (closed === undefined ? undatedTasks(all) : undefined),
    [all, closed]
  );
  const waits = useMemo(() => waitsFor(all, planned, now), [all, now, planned]);
  const { names, noteName } = useTaskNames();
  const tasks = useMemo(() => {
    const shown =
      only === undefined ? all : all.filter((task) => task.in_plan && only.has(task.key));
    const keys =
      order ??
      planOrder(
        shown.map((task) => ({
          dependsOn: task.needs,
          estimate: task.estimate_minutes ?? undefined,
          key: task.key,
          label: task.label,
        }))
      ).flatMap((entry) =>
        entry.kind === "row" ? [entry.row.key] : entry.rows.map(({ key }) => key)
      );
    const place = new Map(keys.map((key, index) => [key, index]));
    const rank = (task: TimelineTask) =>
      task.in_plan ? (place.get(task.key) ?? keys.length) : keys.length + 1;
    return [...shown].sort((one, other) => rank(one) - rank(other));
  }, [all, only, order]);
  const outputs = only === undefined ? read.outputs : [];
  const own = useMemo(() => tasks.filter((task) => !isChild(task)), [tasks]);
  const chartMilestones = useMemo(
    () => (only === undefined ? (milestones ?? []) : []),
    [milestones, only]
  );
  // A pane shows no milestone forecast, so it starts no reads for one.
  const milestoneForecasts = useMilestoneForecasts(
    read.issue_key,
    compact ? [] : chartMilestones,
    now
  );
  const milestoneRows = useMemo(
    () =>
      milestoneItems(
        chartMilestones,
        counted.tasks,
        own,
        planned,
        now,
        clock,
        ratio,
        counted.leftOut,
        milestoneForecasts
      ),
    [chartMilestones, clock, counted, milestoneForecasts, now, own, planned, ratio]
  );
  const unmilestoned = useMemo(() => outsideMilestones(own, milestoneRows), [milestoneRows, own]);
  // In a pane (`compact`) every milestone starts shut, so all of them stand in one glance; a press
  // opens one.
  const firstOpen = useMemo(
    () => (compact ? undefined : firstOpenMilestone(milestoneRows)),
    [compact, milestoneRows]
  );
  const children = useMemo(
    () => (only === undefined ? read.child_issues : []),
    [only, read.child_issues]
  );
  const outside = useMemo(
    () => (only === undefined ? outsideAgents(read.outside_writes) : []),
    [only, read.outside_writes]
  );
  const presence = useMemo(() => (only === undefined ? outsidePresence(read) : []), [only, read]);
  const outsideWords = only === undefined ? outsideLines(read) : [];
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
  const childRows = useMemo(
    () => new Map(groups.moving.map((child) => [childTaskKey(child.key), childTask(child, all)])),
    [all, groups.moving]
  );
  const due = read.due_date === null ? undefined : dayEnd(read.due_date, clock);
  const taskEnding = useMemo(
    () => (closed === undefined ? issueFinish(read, counted, planned, due, now, ratio) : undefined),
    [closed, counted, due, now, planned, ratio, read]
  );
  const ending = useMemo(
    () =>
      closed !== undefined || (only === undefined && !milestonesHere)
        ? undefined
        : milestoneRows.length === 0
          ? taskEnding
          : issueFinish(
              read,
              counted,
              planned,
              due,
              now,
              ratio,
              milestoneRows.map((item) => ({
                done: item.sign.kind === "done",
                expectedAt: item.estimate?.at,
              }))
            ),
    [
      closed,
      counted,
      due,
      milestoneRows,
      milestonesHere,
      now,
      only,
      planned,
      ratio,
      read,
      taskEnding,
    ]
  );
  const finish = ending === undefined || "reason" in ending ? undefined : ending;
  const noFinish = ending !== undefined && "reason" in ending ? ending : undefined;
  // In a pane, an issue with milestones finishes by its owners' dates, with no forecast from tasks.
  const byOwners = compact && milestoneRows.length > 0;
  const datedFinish = byOwners ? ownerFinish(ending) : undefined;
  const tasksLate =
    taskEnding !== undefined && !("reason" in taskEnding) && taskEnding.lateness === "late";
  const late = useMemo(
    () => (tasksLate ? lateChain(all, planned, due, now) : new Set<string>()),
    [all, due, now, planned, tasksLate]
  );
  const milestoneTimes = milestoneRows.flatMap((item) =>
    [item.standing.due, item.estimate?.at, item.estimate?.firstAt].flatMap((at) => at ?? [])
  );
  const times = [
    ...own.flatMap(taskTimes),
    ...outputs.flatMap(outputTimes),
    ...childTimes(groups, now),
    ...milestoneTimes,
    ...outsideFirst(presence),
    ...(checkedAt === undefined ? [] : [checkedAt]),
  ];
  const ends = [
    ...own.flatMap((task) => planned.get(task.key)?.to ?? []),
    ...(due === undefined || closed !== undefined ? [] : [due]),
    ...milestoneTimes,
  ];
  const finishAt = byOwners
    ? datedFinish?.kind === "at"
      ? datedFinish.at
      : undefined
    : finish?.at;
  // In a pane the axis reaches from the first time to the last, and the pane shows `view` of it
  // at once, now a quarter of the way in: the rest scrolls in from the side.
  const view = compact
    ? paneView(now, [
        ...(finishAt === undefined ? [] : [finishAt]),
        ...(due === undefined || closed !== undefined ? [] : [due]),
      ])
    : undefined;
  const span =
    view === undefined
      ? timeWindow(times, ends, now, zoom)
      : paneSpan(timeWindow(times, ends, now, "all"), now, view);
  const axis = useMemo(
    () => axisOf(span.from, span.to, MOST_TICKS, clock),
    [clock, span.from, span.to]
  );
  const reach = SINCE_SPANS[since];
  const most = mostAtOnce(counted.tasks, now);
  const ran = ranAtOnce(counted.tasks, now);
  const holders = closed === undefined ? slotHolders(counted.tasks, now).length : 0;
  const overdue = closed === undefined && due !== undefined && now >= due;
  const freed = useMemo(() => freedBy(all, planned, now), [all, now, planned]);
  const historyUnread = ratio === null && read.signs_incomplete === true;
  const historyFailed =
    historyUnread && read.folded_agent_spans !== null && read.outside_writes !== null;
  const frame: Frame = {
    axis,
    closed: closed !== undefined,
    compact,
    cut: checkedAt ?? (reach === undefined ? undefined : now - reach),
    day,
    finish: finish === undefined ? undefined : { at: finish.at, late: finish.lateness === "late" },
    freed,
    historyFailed,
    issueKey: read.issue_key,
    late,
    most,
    names,
    now,
    ratio,
    room,
    sameDay,
    when: (at) => `${day(at)} ${hours.format(at)}`,
  };
  const between =
    finish === undefined || sameDay(finish.early, finish.last)
      ? undefined
      : TIMELINE_WORDS.finish_between(days(finish.early, finish.last));
  const dueDay = due === undefined ? "" : day(due - 1);
  const verdict =
    overdue || finish?.lateness === "late" ? (
      <LateWords day={dueDay} />
    ) : finish?.lateness === "may_be_late" ? (
      TIMELINE_WORDS.finish_may_be_late(dueDay)
    ) : undefined;
  const finishDetail = finish?.milestones
    ? TIMELINE_WORDS.finish_from_milestones
    : [
        ...(ratio === null
          ? [
              historyFailed
                ? TIMELINE_WORDS.finish_history_failed
                : historyUnread
                  ? TIMELINE_WORDS.finish_estimates_only
                  : TIMELINE_WORDS.finish_no_history,
            ]
          : [
              TIMELINE_WORDS.finish_history(
                ratio.project,
                ratio.median,
                TIMELINE_WORDS.finish_range(ratio.tasks, ratio.q25, ratio.q75)
              ),
              ...(between === undefined ? [] : [TIMELINE_WORDS.finish_range_dates]),
            ]),
        ran === 0 && !finish?.sooner
          ? TIMELINE_WORDS.finish_one_at_once
          : TIMELINE_WORDS.finish_at_once(most, finish?.sooner),
        ...(holders === 0 ? [] : [TIMELINE_WORDS.finish_held_slots(holders)]),
        ...(finish?.sooner ? [TIMELINE_WORDS.finish_sooner] : []),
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
    ...(children.length > 0 && read.folded_agent_spans === null
      ? [TIMELINE_WORDS.child_runs_failed]
      : []),
    ...outsideWords,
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
  const stripTasks = only === undefined ? counted.tasks : own;
  const agents = useMemo(
    () => agentsAtOnce(stripTasks, axis.from, Math.min(now, axis.to), now, presence),
    [axis.from, axis.to, now, presence, stripTasks]
  );
  const box = useRef<HTMLDivElement | null>(null);
  const [focused, setFocused] = useState<string | undefined>(kept?.focused);
  const [detailed, setDetailed] = useState<string | undefined>(kept?.detailed);
  const keyed = useRef(false);
  const [opened, setOpened] = useState<ReadonlySet<string>>(() => kept?.opened ?? new Set());
  const [shut, setShut] = useState<ReadonlySet<string>>(() => kept?.shut ?? new Set());
  useLayoutEffect(() => {
    place.current = {
      detailed,
      finishOpen,
      focused,
      foldOf: (key) =>
        rows.find(
          (row) =>
            ("milestone" in row &&
              row.tasks.some((task) => memberRowKey(row.key, task.key) === key)) ||
            (!("milestone" in row) &&
              "tasks" in row &&
              row.tasks.some((task) => task.key === key)) ||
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
  const folds = useMemo(() => foldRuns(unmilestoned, now), [now, unmilestoned]);
  // In a pane the tasks in no milestone stand under one fold, shut at first, as each milestone's do.
  const outsideFold = useMemo(
    (): Fold | undefined =>
      compact && milestoneRows.length > 0 && unmilestoned.length > 0
        ? { key: OUTSIDE_MILESTONES, tasks: unmilestoned }
        : undefined,
    [compact, milestoneRows.length, unmilestoned]
  );
  const landFold =
    land === undefined
      ? undefined
      : [...milestoneRows, ...(outsideFold === undefined ? [] : [outsideFold]), ...folds].find(
          (row) => "tasks" in row && row.tasks.some((task) => task.key === land)
        )?.key;
  useLayoutEffect(() => {
    if (landFold === undefined) return;
    setOpened((held) => (held.has(landFold) ? held : new Set(held).add(landFold)));
    setShut((held) => (held.has(landFold) ? without(held, landFold) : held));
  }, [landFold]);
  const unfolded = (key: string) =>
    !shut.has(key) && (opened.has(key) || key === landFold || key === firstOpen);
  const rows = useMemo((): readonly Row[] => {
    const childFolds: readonly ChildFold[] = [
      ...(groups.waiting.length === 0
        ? []
        : [{ children: groups.waiting, group: "not_started" as const, key: WAITING_FOLD }]),
      ...(groups.finished.length === 0
        ? []
        : [{ children: groups.finished, group: "finished" as const, key: FINISHED_FOLD }]),
    ];
    const shown = (key: string) =>
      !shut.has(key) && (opened.has(key) || key === landFold || key === firstOpen);
    return [
      ...milestoneRows.flatMap((item): readonly Row[] =>
        shown(item.key)
          ? [
              item,
              ...item.tasks.map((task) => ({
                key: memberRowKey(item.key, task.key),
                member: task,
              })),
            ]
          : [item]
      ),
      ...(outsideFold !== undefined
        ? shown(outsideFold.key)
          ? [
              outsideFold,
              ...outsideFold.tasks.map((task) => ({
                key: memberRowKey(outsideFold.key, task.key),
                member: task,
              })),
            ]
          : [outsideFold]
        : [
            ...(milestoneRows.length > 0 && unmilestoned.length > 0
              ? [{ bare: true as const, heading: true as const, key: OUTSIDE_MILESTONES }]
              : []),
            ...folds.flatMap((row): readonly Row[] =>
              "tasks" in row && shown(row.key) ? [row, ...row.tasks] : [row]
            ),
          ]),
      ...groups.moving.map(childItem),
      ...childFolds.flatMap((fold): readonly Row[] =>
        shown(fold.key) ? [fold, ...fold.children.map(childItem)] : [fold]
      ),
      ...outside,
      // In a pane the sentence since the last look names the merged pull requests.
      ...(outputs.length === 0 || compact ? [] : [{ bare: true as const, key: OUTPUTS_ROW }]),
    ];
  }, [
    compact,
    firstOpen,
    folds,
    groups,
    landFold,
    milestoneRows,
    opened,
    outputs.length,
    outside,
    outsideFold,
    shut,
    unmilestoned,
  ]);
  const rowOf = useMemo(() => new Map(rows.map((row) => [row.key, row])), [rows]);
  const rowKeyOf = useMemo(() => {
    const keys = new Map<string, string>();
    for (const row of rows) {
      const task = taskIn(row);
      if (task !== undefined && !keys.has(task.key)) keys.set(task.key, row.key);
    }
    return keys;
  }, [rows]);
  const landKey = land === undefined ? undefined : (rowKeyOf.get(land) ?? land);
  useEffect(() => {
    const keyDown = (event: KeyboardEvent) => {
      const inChart = event.target instanceof Node && box.current?.contains(event.target) === true;
      if (event.key !== "Tab" && !inChart) return;
      keyed.current = true;
      setTimeout(() => {
        keyed.current = false;
      });
    };
    window.addEventListener("keydown", keyDown, true);
    return () => window.removeEventListener("keydown", keyDown, true);
  }, []);
  const toggle = (key: string) => {
    const fold = rowOf.get(key);
    if (fold === undefined || !("tasks" in fold || "children" in fold)) return;
    if (unfolded(key)) {
      setOpened((held) => without(held, key));
      setShut((held) => new Set(held).add(key));
      return;
    }
    setShut((held) => without(held, key));
    setOpened((held) => new Set(held).add(key));
    const first = "tasks" in fold ? fold.tasks[0] : fold.children[0];
    setReveal(
      first === undefined
        ? undefined
        : "milestone" in fold
          ? memberRowKey(fold.key, first.key)
          : "tasks" in fold
            ? first.key
            : childTaskKey(first.key)
    );
  };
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
  useLayoutEffect(() => {
    const track = box.current?.querySelector<HTMLElement>("[data-plan-track]");
    if (track === null || track === undefined) return;
    const measure = () => setRoom(track.getBoundingClientRect().width || 600);
    measure();
    if (typeof ResizeObserver === "undefined") return;
    const seen = new ResizeObserver(measure);
    seen.observe(track);
    return () => seen.disconnect();
  }, []);
  const taskOf = (key: string): TimelineTask | undefined => taskIn(rowOf.get(key));
  const focusRow = (key: string) => {
    setFocused(key);
    if (keyed.current && !placing.current) flushSync(() => setDetailed(key));
    const task = taskOf(key);
    if (task !== undefined) onFocusRow?.(task);
  };
  const enter = (key: string) => {
    const row = rowOf.get(key);
    if (row === undefined) return;
    if ("tasks" in row || "children" in row) {
      toggle(key);
      return;
    }
    setDetailed((held) => (held === key ? undefined : key));
  };
  const leave = useCallback(() => {
    keyed.current = false;
    setDetailed(undefined);
  }, []);
  const landed = useRef(kept?.land);
  useLayoutEffect(() => {
    if (land === undefined) landed.current = undefined;
  }, [land]);
  const landRow = useCallback(
    (row: HTMLElement, key: string) => {
      if (landed.current === key) return;
      landed.current = key;
      setFocused(key);
      setDetailed(key);
      onLand?.(row, key);
    },
    [onLand]
  );
  const layoutRows = useMemo(() => {
    const ranks = milestoneRanks(
      rows.map((row) => row.key),
      milestoneRows
    );
    return rows.map((row): GanttBars => {
      const task = "child" in row ? undefined : taskIn(row);
      const bar = task === undefined ? undefined : planned.get(task.key);
      const shows =
        task !== undefined &&
        bar !== undefined &&
        instant(task.done_at) === undefined &&
        bar.to > bar.from;
      return {
        kind: "row",
        row: { dependsOn: [], key: row.key, label: "" },
        ...("heading" in row ? { heading: true } : {}),
        ...(ranks.get(row.key) ??
          ("member" in row && outsideFold !== undefined ? { member: "inside" as const } : {})),
        ...(shows ? { late: late.has(task.key), planned: bar } : {}),
      };
    });
  }, [late, milestoneRows, outsideFold, planned, rows]);
  const arrows = useMemo(
    () => [
      ...needArrows(own, planned).map((arrow) => ({
        from: rowKeyOf.get(arrow.from) ?? arrow.from,
        fromAt: arrow.at,
        rest: arrow.last,
        to: rowKeyOf.get(arrow.to) ?? arrow.to,
        toAt: arrow.start,
      })),
      ...milestoneArrows(milestoneRows),
    ],
    [milestoneRows, own, planned, rowKeyOf]
  );
  const checkedWords =
    checkedAt === undefined ? undefined : CHECKED_WORDS.line(ageText(now - checkedAt, "long"));
  const layout: GanttLayout = useMemo(
    () => ({
      arrows,
      axis,
      ...(checkedAt === undefined || checkedWords === undefined || closed !== undefined
        ? {}
        : { checked: { at: checkedAt, words: checkedWords } }),
      ...(due === undefined || closed !== undefined ? {} : { due }),
      ...(byOwners
        ? datedFinish?.kind === "at"
          ? {
              finish: {
                at: datedFinish.at,
                late: datedFinish.late,
                words: TIMELINE_WORDS.finish_edge(day(datedFinish.at)),
              },
            }
          : {}
        : finish === undefined
          ? {}
          : {
              finish: {
                at: finish.at,
                late: finish.lateness === "late",
                words: TIMELINE_WORDS.finish_edge(day(finish.at), finish.sooner),
              },
            }),
      now,
      rows: layoutRows,
    }),
    [
      arrows,
      axis,
      byOwners,
      checkedAt,
      checkedWords,
      closed,
      datedFinish,
      day,
      due,
      finish,
      layoutRows,
      now,
    ]
  );
  const nodeMarks = (key: string, row: Row | undefined): Readonly<Record<string, string>> => {
    if (nodeOf === undefined) return {};
    const task = taskIn(row);
    const node = task === undefined ? undefined : nodeOf(task);
    return node === undefined
      ? { "data-node-id": key, "data-node-row": "" }
      : { "data-node-id": node.id, "data-node-row": "", "data-node-type": node.type };
  };
  const marks = (key: string): Readonly<Record<string, string>> => {
    const row = rowOf.get(key);
    const base = { "data-timeline-task": key, ...nodeMarks(key, row) };
    if (row === undefined) return base;
    if ("children" in row) {
      return {
        ...base,
        "aria-expanded": String(unfolded(key)),
        "data-timeline-children": row.group,
        "data-timeline-fold": "",
      };
    }
    if ("milestone" in row) {
      return {
        ...base,
        "aria-expanded": String(unfolded(key)),
        "data-timeline-fold": "",
        "data-timeline-milestone": row.milestone.id,
      };
    }
    if ("tasks" in row) {
      return { ...base, "aria-expanded": String(unfolded(key)), "data-timeline-fold": "" };
    }
    if ("heading" in row) return { ...base, "data-timeline-heading": "" };
    if ("bare" in row) return { ...base, "data-timeline-outputs": "" };
    const opens = { ...base, "aria-expanded": String(detailed === key) };
    if ("child" in row) return { ...opens, "data-timeline-child": row.child.key };
    const outside: Record<string, string> = "outside" in row ? { "data-timeline-outside": "" } : {};
    const times =
      "outside" in row ? outsideTimes([row]) : taskTimes("member" in row ? row.member : row);
    return frame.cut !== undefined && !changedAfter(times, frame.cut)
      ? { ...opens, ...outside, "data-timeline-quiet": "" }
      : { ...opens, ...outside };
  };
  const cache = new Map<string, RowParts | undefined>();
  const partsOf = (key: string): RowParts | undefined => {
    if (cache.has(key)) return cache.get(key);
    const row = rowOf.get(key);
    const built = ((): RowParts | undefined => {
      if (row === undefined) return undefined;
      if ("children" in row) {
        return foldParts({
          closes: row.group === "finished" ? closes : undefined,
          count: row.children.length,
          frame,
          onToggle: () => toggle(key),
          open: unfolded(key),
          words:
            row.group === "not_started"
              ? TIMELINE_WORDS.children_not_started(row.children.length)
              : TIMELINE_WORDS.children_finished(
                  row.children.length,
                  closes[0] === undefined
                    ? undefined
                    : days(closes[0].from, (closes.at(-1) ?? closes[0]).from)
                ),
        });
      }
      if ("milestone" in row) {
        return milestoneParts({
          focused: focused === key,
          frame,
          item: row,
          onToggle: () => toggle(key),
          open: unfolded(key),
        });
      }
      if ("tasks" in row) {
        return foldParts({
          count: row.tasks.length,
          frame,
          onToggle: () => toggle(key),
          open: unfolded(key),
          words: row === outsideFold ? TIMELINE_WORDS.milestone_outside : undefined,
        });
      }
      if ("heading" in row) return headingParts();
      if ("bare" in row) {
        return outputsParts({ columns, frame, outputs });
      }
      if ("outside" in row) {
        return outsideParts({ agent: row, detailed: detailed === key, frame, outputs });
      }
      if ("child" in row) {
        const task = childRows.get(key) ?? childTask(row.child, all);
        return taskParts({
          changed: frame.cut !== undefined && changedAfter(taskTimes(task), frame.cut),
          child: row.child,
          childTasks: childTasks.get(row.child.key) ?? [],
          detailed: detailed === key,
          frame,
          needs: [],
          needsOf,
          planned: undefined,
          task,
          undated: undefined,
          waitedOn: 0,
          waits: undefined,
        });
      }
      const task = "member" in row ? row.member : row;
      return taskParts({
        changed: frame.cut !== undefined && changedAfter(taskTimes(task), frame.cut),
        detailed: detailed === key,
        frame,
        needs: needsOf.get(task.key) ?? [],
        planned: planned.get(task.key),
        task,
        text: taskText?.(task),
        undated: undated?.get(task.key),
        waitedOn: waitedOn.get(task.key) ?? 0,
        waits: waits.get(task.key),
      });
    })();
    cache.set(key, built);
    return built;
  };
  const key = keyOf(
    [...stripTasks, ...childRows.values()],
    outputs,
    columns,
    own.some((task) => planned.has(task.key)),
    own.some((task) => late.has(task.key)),
    now,
    closes.length > 0,
    groups.moving.length > 0,
    milestoneKeyEntries(milestoneRows, frame)
  );
  const agentsKnown: AgentsKnown =
    children.length > 0 && read.folded_agent_spans === null
      ? "none"
      : read.omitted_child_issues > 0 ||
          read.omitted_tasks > 0 ||
          counted.leftOut ||
          (only === undefined && outsideLeftOut(read)) ||
          stripTasks.some((task) => task.runs.some(endNotKnown))
        ? "at_least"
        : "all";
  const agentsParts =
    agentsKnown !== "none" &&
    (agents.slices.length === 0 ||
      (stripTasks.every((task) => task.runs.length === 0) && presence.length === 0))
      ? undefined
      : agentsStrip(agents, frame, agentsKnown, presence.length > 0);
  const strips = compact || agentsParts === undefined ? [] : ["agents"];
  const draw = (part: GanttPart): ReactNode => {
    if ("strip" in part) return agentsParts?.[part.kind] ?? null;
    const drawn = partsOf(part.row.key)?.[part.kind] ?? null;
    const row = rowOf.get(part.row.key);
    // In a pane only a milestone places words on its track, after its bar's end; a task's facts
    // stay in its name for a screen reader, and its open details say them.
    const hidden =
      compact &&
      part.kind === "facts" &&
      drawn !== null &&
      !(row !== undefined && "milestone" in row);
    return hidden ? <span className="sr-only">{drawn}</span> : drawn;
  };
  const unfinished =
    noFinish === undefined && verdict === undefined ? null : (
      <p className="m-0 text-sm" data-timeline-finish="" {...pageChrome}>
        {noFinish === undefined
          ? null
          : noFinish.reason === "held"
            ? TIMELINE_WORDS.finish_held(noFinish.holders, most)
            : TIMELINE_WORDS.no_finish(
                noFinish.reason === "milestone"
                  ? TIMELINE_WORDS.milestones_unestimated(noFinish.count)
                  : TIMELINE_WORDS.not_shown(noFinish.tasks, noFinish.children)
              )}
        {noFinish === undefined || verdict === undefined ? null : " "}
        {verdict}
      </p>
    );
  // A pane draws no chart without rows: its outputs are named by the sentence since the last look.
  if (
    own.length === 0 &&
    (compact || outputs.length === 0) &&
    children.length === 0 &&
    milestoneRows.length === 0 &&
    outside.length === 0
  ) {
    if (compact) return null;
    return (
      <>
        {unfinished}
        <OutsideWords words={outsideWords} />
      </>
    );
  }
  return (
    <>
      <div
        className="mb-3 flex min-w-0 flex-wrap items-center gap-x-4 gap-y-2 text-sm text-page-quiet"
        hidden={compact}
      >
        <span className={SWITCH} {...pageChrome}>
          {TIMELINE_WORDS.time_shown}
          <SegmentedControl
            label={TIMELINE_WORDS.time_shown}
            narrow={narrow}
            onChange={setZoom}
            parts={ZOOM_PARTS}
            size="page"
            value={zoom}
          />
        </span>
        <span className={SWITCH} {...pageChrome}>
          {narrowest
            ? TIMELINE_WORDS.changed_shortest
            : narrow
              ? TIMELINE_WORDS.changed_short
              : TIMELINE_WORDS.changed}
          <SegmentedControl
            label={TIMELINE_WORDS.changed}
            narrow={narrow}
            onChange={setSince}
            parts={SINCE_PARTS}
            size="page"
            value={since}
          />
        </span>
      </div>
      {compact ? null : (
        <div className="mb-2 empty:hidden">
          {countsLine === "" ? null : (
            <p className="m-0 text-sm" data-timeline-counts="" {...pageChrome}>
              {countsLine}
            </p>
          )}
          {finish === undefined ? (
            unfinished
          ) : (
            <>
              <p className="m-0 text-sm" data-timeline-finish="" {...pageChrome}>
                <DisclosureButton
                  aria-controls={finishId}
                  data-timeline-finish-button=""
                  dense
                  onClick={() => setFinishOpen((held) => !held)}
                  open={finishOpen}
                >
                  {TIMELINE_WORDS.finish(day(finish.at), finish.sooner)}
                  {between === undefined ? null : ` ${between}`}.
                  {verdict === undefined ? null : " "}
                  {verdict}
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
      )}
      {compact ? null : (
        <>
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
            {(presence.length === 0 ? key : [...key, OUTSIDE_KEY]).map(({ look, words }) => (
              <li className="flex items-center gap-2" key={words} {...pageChrome}>
                <i aria-hidden="true" className={`inline-block h-[7px] w-3.5 ${look}`} />
                {words}
              </li>
            ))}
          </ul>
        </>
      )}
      <div className="relative isolate min-w-0" ref={box}>
        <GanttChart
          compact={compact}
          heading={TIMELINE_WORDS.tasks}
          holdsEscape={holdsEscape}
          land={landKey}
          layout={layout}
          nowWords={frame.closed ? TIMELINE_WORDS.closed : TIMELINE_WORDS.now}
          onEnterRow={enter}
          onFocusRow={focusRow}
          onLand={landRow}
          onLeave={leave}
          onShowAll={compact ? undefined : () => setZoom("all")}
          open={detailed}
          reveal={focused ?? landKey}
          rowMarks={marks}
          strips={strips}
          timeZone={timeZone}
          view={view}
        >
          {draw}
        </GanttChart>
      </div>
      <TaskNameReads issue={read.issue_key} noteName={noteName} tasks={all} />
    </>
  );
}
