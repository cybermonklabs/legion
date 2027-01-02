import type {
  TimelineChildIssue,
  TimelineEstimateRatio,
  TimelineOutput,
  TimelineRun,
  TimelineTask,
} from "@legion/contracts/dispatch-api-v2";
import { issueRing } from "@legion/design/forms";
import { DisclosureButton } from "@legion/design/ui";
import {
  type CSSProperties,
  type FocusEvent,
  Fragment,
  type KeyboardEvent,
  type ReactNode,
  useRef,
  useState,
} from "react";
import { Link } from "react-router-dom";
import { safeExternalHref } from "../../../lib/external-href";
import { statusText } from "../../../lib/issue-status";
import {
  pageTimelineClosed,
  pageTimelineDocument,
  pageTimelineLate,
  pageTimelineMeter,
  pageTimelinePullOpen,
  pageTimelinePullWaits,
  pageTimelineQuietLine,
  pageTimelineRun,
  pageTimelineSentBack,
  pageTimelineUsed,
} from "../../../theme/classes";
import { focusVisibleRing } from "../../../theme/shell-classes";
import { parseDispatchReference, referenceHref } from "../../refs/routes";
import { authorText, pageChrome } from "../page-marks";
import type { GanttPart } from "../plan-filter/GanttChart";
import { iso, spanStyle } from "../plan-filter/GanttTimeMarks";
import type { GanttAxis } from "../plan-filter/gantt-time";
import { MINUTE } from "../plan-filter/gantt-time";
import { RINGS } from "./milestone-sign";
import type { TaskName } from "./task-names";
import {
  type AgentsAtOnce,
  agentCount,
  DAY,
  endNotKnown,
  expectedMinutes,
  hoursUnknown,
  hoursUsed,
  hoursWords,
  idleSince,
  instant,
  type Lane,
  type OutputColumn,
  pullRequestMarks,
  ROLES,
  runLanes,
  runOpen,
  runSpan,
  type Span,
  sendsBack,
  sentBack,
  type TaskState,
  type TimelinePullRequest,
  type TimelineRole,
  taskState,
  type Undated,
  uncovered,
  type Waits,
} from "./timeline-arithmetic";
import {
  type ChildGroup,
  CLOSE_CAP,
  type CloseDay,
  childGroup,
  inStatusSince,
  startedAt,
} from "./timeline-children";
import { OUTSIDE_WORDS } from "./timeline-outside";
import { TIMELINE_WORDS } from "./timeline-words";

export interface Frame {
  readonly axis: GanttAxis;
  readonly closed: boolean;
  /** Whether the chart stands in a pane (`Timeline`'s `compact`): a row's label keeps to one line
   *  and its facts are one short word at the line's end. */
  readonly compact?: boolean;
  readonly cut: number | undefined;
  readonly day: (at: number) => string;
  readonly finish: { readonly at: number; readonly late: boolean } | undefined;
  readonly freed: ReadonlyMap<string, string>;
  readonly historyFailed: boolean;
  readonly issueKey: string;
  readonly late: ReadonlySet<string>;
  readonly most: number;
  readonly names: ReadonlyMap<string, TaskName>;
  readonly now: number;
  readonly ratio: TimelineEstimateRatio | null;
  readonly room: number;
  readonly sameDay: (one: number, other: number) => boolean;
  readonly when: (at: number) => string;
}

export type RowParts = Readonly<Record<GanttPart["kind"], ReactNode>>;

export const ROLE_LOOK: Readonly<Record<TimelineRole, string>> = {
  accept: `bg-page-passed ${pageTimelineRun}`,
  implement: `bg-page-question ${pageTimelineRun}`,
  merge: `bg-page-lens ${pageTimelineRun}`,
  plan: `bg-page-quiet ${pageTimelineRun}`,
  review: `bg-page-child ${pageTimelineRun}`,
  test: `bg-page-statement ${pageTimelineRun}`,
};

export const OUTSIDE_LOOK = `bg-page-muted ${pageTimelineRun}`;

export const STOPPED_LOOK: Readonly<Record<TimelineRole, string>> = {
  accept: "border-[1.5px] border-page-passed",
  implement: "border-[1.5px] border-page-question",
  merge: "border-[1.5px] border-page-lens",
  plan: "border-[1.5px] border-page-quiet",
  review: "border-[1.5px] border-page-child",
  test: "border-[1.5px] border-page-statement",
};

export const SENT_BACK_LOOK = pageTimelineSentBack;

export const LATE_LOOK = pageTimelineLate;

export const QUIET_LINE_LOOK = pageTimelineQuietLine;

export const PR_OPEN_LOOK = pageTimelinePullOpen;

export const MERGED_LOOK = pageTimelinePullOpen;

export const PR_WAITS_LOOK = pageTimelinePullWaits;

export const DOCUMENT_LOOK = pageTimelineDocument;

export const CLOSED_LOOK = pageTimelineClosed;

const CHILD_STATES: Readonly<Record<ChildGroup, TaskState>> = {
  finished: "done",
  moving: "under_way",
  waiting: "not_started",
};

export const FACTS = "block text-xs text-page-muted";
const QUIET_FACTS = "block text-xs text-page-quiet";
const LINE = "flex min-w-0 text-xs text-page-muted";
const QUIET_LINE = "flex min-w-0 text-xs text-page-quiet";
const HOLDS_UP = 3;
const SHOWN = 3;

export function share(axis: GanttAxis, at: number): number {
  return ((at - axis.from) / (axis.to - axis.from)) * 100;
}

function atStyle(axis: GanttAxis, at: number): CSSProperties | undefined {
  const place = share(axis, at);
  return place < 0 || place > 100 ? undefined : { left: `${place}%` };
}

function Mark({
  children,
  className,
  name,
  style,
}: {
  children?: ReactNode;
  className: string;
  name: string;
  style: CSSProperties | undefined;
}): ReactNode {
  return style === undefined ? null : (
    <span aria-label={name} className={`absolute block ${className}`} role="img" style={style}>
      {children}
    </span>
  );
}

const MARK_LINE = {
  first: "top-[19px] max-[761px]:top-[7px]",
  second: "top-[38px] max-[761px]:top-[22px]",
} as const;

export function outputName(output: TimelineOutput, frame: Frame): string {
  if (output.kind === "document") {
    const at = instant(output.at);
    return TIMELINE_WORDS.document(output.name, at === undefined ? undefined : frame.day(at));
  }
  return `#${output.number} ${output.title}, ${pullRequestState(output, frame)}`;
}

function pullRequestState(output: TimelinePullRequest, frame: Frame): string {
  const words = TIMELINE_WORDS.pull_request;
  const merged = instant(output.merged_at);
  if (merged !== undefined) return words.merged(frame.day(merged));
  if (output.state === "merged") return words.merged(undefined);
  if (output.state !== "open") return words.closed;
  if (output.draft) return words.draft;
  if (output.awaits_first_review) return words.waits;
  return output.first_review_at === null ? words.open : words.reviewed;
}

function OutputMark({
  frame,
  line,
  output,
}: {
  frame: Frame;
  line: keyof typeof MARK_LINE;
  output: TimelineOutput;
}): ReactNode {
  const { axis } = frame;
  const name = outputName(output, frame);
  const link = `absolute block h-3 -translate-y-1/2 rounded-xs ${MARK_LINE[line]} ${focusVisibleRing}`;
  if (output.kind === "document") {
    const at = instant(output.at);
    const place = at === undefined ? undefined : atStyle(axis, at);
    if (place === undefined) return null;
    const route = parseDispatchReference(output.ref);
    const href = route === undefined ? undefined : referenceHref(route);
    const style = { ...place, width: "12px" };
    const square = <i className={`absolute inset-0 m-auto block size-[7px] ${DOCUMENT_LOOK}`} />;
    return href === undefined ? (
      <Mark className={`h-3 -translate-1/2 ${MARK_LINE[line]}`} name={name} style={style}>
        {square}
      </Mark>
    ) : (
      <Link className={`${link} -translate-x-1/2`} style={style} tabIndex={-1} to={href}>
        {square}
        <span className="sr-only">{name}</span>
      </Link>
    );
  }
  const marks = pullRequestMarks(output, frame.now);
  const dated = [marks.waits?.from, marks.waits?.to, marks.open?.from, marks.open?.to]
    .concat(marks.merged)
    .flatMap((at) => at ?? []);
  const undated = dated.length === 0 && output.state === "open";
  const ends = undated ? [frame.now] : dated;
  if (ends.length === 0) return null;
  const whole = spanStyle(axis, { from: Math.min(...ends), to: Math.max(...ends) });
  const href = safeExternalHref(output.url);
  const piece = (span: Span | undefined, look: string) => {
    const style = span === undefined ? undefined : spanStyle(axis, span);
    return style === undefined ? null : (
      <i
        aria-hidden="true"
        className={`absolute block h-1.5 -translate-y-1/2 ${look} ${MARK_LINE[line]}`}
        style={style}
      />
    );
  };
  const dot = marks.merged === undefined ? undefined : atStyle(axis, marks.merged);
  return (
    <>
      {piece(marks.waits, PR_WAITS_LOOK)}
      {piece(undated ? { from: frame.now, to: frame.now } : marks.open, PR_OPEN_LOOK)}
      {dot === undefined ? null : (
        <i
          aria-hidden="true"
          className={`absolute block size-[7px] -translate-1/2 rounded-full ${PR_OPEN_LOOK} ${MARK_LINE[line]}`}
          style={dot}
        />
      )}
      {whole === undefined || href === null ? null : (
        <a
          className={`${link} -mx-1 box-content px-1`}
          href={href}
          rel="noreferrer"
          style={whole}
          tabIndex={-1}
          target="_blank"
        >
          <span className="sr-only">{name}</span>
        </a>
      )}
    </>
  );
}

function OutputMarks({
  frame,
  line,
  outputs,
}: {
  frame: Frame;
  line: keyof typeof MARK_LINE;
  outputs: readonly TimelineOutput[];
}): ReactNode {
  return outputs.map((output) => (
    <OutputMark
      frame={frame}
      key={output.kind === "document" ? `d ${output.ref} ${output.at}` : `p ${output.url}`}
      line={line}
      output={output}
    />
  ));
}

function undrawn(output: TimelineOutput, now: number): output is TimelinePullRequest {
  if (output.kind === "document" || output.state === "open") return false;
  const marks = pullRequestMarks(output, now);
  return marks.merged === undefined && marks.open === undefined && marks.waits === undefined;
}

function OutputLinks({
  frame,
  outputs,
}: {
  frame: Frame;
  outputs: readonly TimelineOutput[];
}): ReactNode {
  const bare = outputs.filter((output) => undrawn(output, frame.now));
  if (bare.length === 0) return null;
  return (
    <span className={`${FACTS} font-normal`} data-timeline-links="">
      {bare.map((output, index) => {
        const href = safeExternalHref(output.url);
        const name = (
          <>
            <span {...authorText}>{`#${output.number} ${output.title}`}</span>
            <span {...pageChrome}>{`, ${pullRequestState(output, frame)}`}</span>
          </>
        );
        return (
          <Fragment key={output.url}>
            {index === 0 ? null : " · "}
            {href === null ? (
              name
            ) : (
              <a
                className={`underline ${focusVisibleRing}`}
                href={href}
                rel="noreferrer"
                tabIndex={-1}
                target="_blank"
              >
                {name}
              </a>
            )}
          </Fragment>
        );
      })}
    </span>
  );
}

function expectedDetail(task: TimelineTask, frame: Frame): string | undefined {
  if (task.estimate_minutes === null) return undefined;
  const written = TIMELINE_WORDS.expected_estimate(hoursWords(task.estimate_minutes * MINUTE));
  if (frame.ratio !== null) {
    return `${written} ${TIMELINE_WORDS.expected_history(frame.ratio.project, frame.ratio.median)}`;
  }
  return frame.historyFailed ? `${written} ${TIMELINE_WORDS.expected_history_failed}` : written;
}

function usedWords(used: number, atLeast: boolean): string {
  if (atLeast) return TIMELINE_WORDS.at_least(hoursWords(used, true));
  const words = hoursWords(used);
  return words === "0m" ? TIMELINE_WORDS.under_an_hour : words;
}

function HoursWords({
  atLeast,
  child,
  frame,
  task,
  used,
}: {
  atLeast: boolean;
  child: boolean;
  frame: Frame;
  task: TimelineTask;
  used: number;
}) {
  const expected = expectedMinutes(task, frame.ratio);
  const estimate = expected === undefined ? undefined : expected * MINUTE;
  const over = estimate !== undefined && used > estimate;
  const words = [
    ...(used > 0 || estimate === undefined ? [] : [TIMELINE_WORDS.expected(hoursWords(estimate))]),
    ...(!task.in_plan
      ? [TIMELINE_WORDS.not_in_plan]
      : estimate === undefined && !child
        ? [TIMELINE_WORDS.no_estimate]
        : []),
  ];
  if (used === 0 && !atLeast && words.length === 0) return null;
  const finished = taskState(task, frame.now) === "done";
  return (
    <span data-timeline-hours="" title={expectedDetail(task, frame)}>
      {used > 0 && finished ? TIMELINE_WORDS.took : null}
      {used === 0 && !atLeast ? null : (
        <b className={`font-semibold ${over ? "text-page-failed" : ""}`}>
          {used === 0 ? TIMELINE_WORDS.hours_not_known : usedWords(used, atLeast)}
        </b>
      )}
      {used === 0 || estimate === undefined
        ? null
        : (finished ? TIMELINE_WORDS.took_expected : TIMELINE_WORDS.of_expected)(
            hoursWords(estimate)
          )}
      {(used > 0 || atLeast) && words.length > 0 ? " · " : null}
      {words.join(" · ")}
    </span>
  );
}

function Meter({ frame, task, used }: { frame: Frame; task: TimelineTask; used: number }) {
  const expected = expectedMinutes(task, frame.ratio);
  if (used === 0 || expected === undefined || taskState(task, frame.now) === "done") return null;
  const estimate = expected * MINUTE;
  return (
    <span
      aria-hidden="true"
      className={`relative mt-1 mb-px block h-1 w-[150px] max-w-full overflow-hidden rounded-xs ${pageTimelineMeter}`}
    >
      <i
        className={`absolute inset-y-0 left-0 ${pageTimelineUsed}`}
        style={{ width: `${(100 * used) / Math.max(used, estimate)}%` }}
      />
      {used > estimate ? (
        <i
          className={`absolute inset-y-0 right-0 ${LATE_LOOK}`}
          style={{ left: `${(100 * estimate) / used}%` }}
        />
      ) : null}
    </span>
  );
}

function undatedWords(undated: Undated, names: ReadonlyMap<string, TaskName>): string | undefined {
  if (undated.kind === "itself") return TIMELINE_WORDS.no_date_itself;
  const name = names.get(undated.kind === "circle" ? undated.next : undated.cause)?.name;
  if (name === undefined) return undefined;
  switch (undated.kind) {
    case "circle":
      return TIMELINE_WORDS.no_date_circle(name);
    case "estimate":
      return TIMELINE_WORDS.no_date_estimate(name);
    case "outside":
      return TIMELINE_WORDS.no_date_outside(name);
    case "date":
      return TIMELINE_WORDS.no_date_date(name);
    case "child":
      return TIMELINE_WORDS.no_date_child(name, undated.cause.slice(0, undated.cause.indexOf("/")));
  }
}

export function RunMark({
  lane,
  look,
  marks,
  name,
  style,
}: {
  lane: Lane;
  look: string;
  marks: Readonly<Record<string, string>>;
  name: string;
  style: CSSProperties | undefined;
}): ReactNode {
  const label = useRef<HTMLSpanElement | null>(null);
  if (style === undefined) return null;
  const rightward = Number.parseFloat(String(style.left)) > 50;
  const fit = (event: FocusEvent<HTMLElement>) => {
    const own = label.current;
    const track = event.currentTarget.closest("[data-plan-track]");
    if (own === null || track === null) return;
    const box = track.getBoundingClientRect();
    own.style.transform = "";
    own.style.maxWidth = `${box.width}px`;
    const place = own.getBoundingClientRect();
    const shift = Math.max(box.left - place.left, Math.min(0, box.right - place.right));
    own.style.transform = shift === 0 ? "" : `translateX(${shift}px)`;
  };
  return (
    <span
      className="group absolute top-[14px] block max-[761px]:top-1"
      style={{
        ...style,
        height: `${10 / lane.lanes}px`,
        marginTop: `${(10 * lane.lane) / lane.lanes}px`,
      }}
    >
      <span
        aria-label={name}
        className={`block size-full rounded-xs ${look} ${focusVisibleRing}`}
        data-plan-stop=""
        {...marks}
        onFocus={fit}
        role="img"
        tabIndex={-1}
        title={name}
      />
      <span
        aria-hidden="true"
        className={`pointer-events-none absolute bottom-full z-(--layer-popup) mb-1 hidden w-max rounded-xs bg-page-paper px-1 text-xs text-page-ink group-focus-within:block max-[761px]:top-full max-[761px]:bottom-auto max-[761px]:mt-1 max-[761px]:mb-0 ${
          rightward ? "right-0" : "left-0"
        }`}
        data-timeline-run-name=""
        ref={label}
      >
        {name}
      </span>
    </span>
  );
}

type ClaimStep = NonNullable<TimelineTask["claim"]>["steps"][number];

export const CLAIM_STEP_LOOK = `bg-page-muted ${pageTimelineRun}`;

export const CLAIM_DROPPED_LOOK = "border-[1.5px] border-page-muted";

function claimStepSpan(step: ClaimStep, now: number): Span | undefined {
  const start = instant(step.started_at);
  const end = instant(step.ended_at);
  if (start === undefined) return end === undefined ? undefined : { from: end, to: end };
  if (end !== undefined) return { from: start, to: Math.max(start, end) };
  return step.state === "running"
    ? { from: start, to: Math.max(start, now) }
    : { from: start, to: start };
}

function claimStepWords(step: ClaimStep, span: Span, frame: Frame): string {
  const dropped = step.state === "dropped";
  const start = instant(step.started_at);
  if (start === undefined)
    return TIMELINE_WORDS.claim_step_point(step.name, frame.when(span.to), dropped);
  const end = instant(step.ended_at);
  if (end === undefined && step.state !== "running") {
    return TIMELINE_WORDS.claim_step_unended(step.name, frame.when(start), dropped);
  }
  return TIMELINE_WORDS.claim_step(
    step.name,
    hoursWords(span.to - span.from),
    frame.when(start),
    end === undefined ? null : frame.when(end),
    dropped
  );
}

function runWords(run: TimelineRun, span: Span, frame: Frame): string {
  if (run.result !== null && endNotKnown(run)) {
    return TIMELINE_WORDS.run_unended(
      TIMELINE_WORDS.roles[run.role],
      frame.when(span.from),
      run.result,
      sendsBack(run)
    );
  }
  const open = runOpen(run);
  const ahead = open && span.from > frame.now;
  const ended = instant(run.ended_at);
  let end: string | null | undefined = ended === undefined ? undefined : frame.when(ended);
  if (open) end = frame.closed || ahead ? undefined : null;
  return TIMELINE_WORDS.run(
    TIMELINE_WORDS.roles[run.role],
    hoursWords(span.to - span.from),
    frame.when(span.from),
    end,
    open ? null : run.result,
    sendsBack(run),
    ahead
  );
}

export function Folded<T>({
  children: line,
  items,
  more,
}: {
  children: (item: T) => ReactNode;
  items: readonly T[];
  more: (count: number) => string;
}): ReactNode {
  const [open, setOpen] = useState(false);
  const hidden = Math.max(0, items.length - SHOWN);
  return (
    <>
      {hidden === 0 ? null : (
        <li>
          <DisclosureButton dense onClick={() => setOpen((held) => !held)} open={open}>
            {more(hidden)}
          </DisclosureButton>
        </li>
      )}
      {items.slice(open ? 0 : hidden).map(line)}
    </>
  );
}

function RowDetails({
  frame,
  lines,
  needs,
  open,
  runs,
  tasks,
  text,
}: {
  frame: Frame;
  lines: readonly string[];
  needs: readonly { readonly key: string; readonly name: string }[];
  open: boolean;
  runs: readonly { readonly run: TimelineRun; readonly span: Span }[];
  tasks: readonly { readonly key: string; readonly facts: string }[];
  text: { readonly href: string; readonly words: string } | undefined;
}): ReactNode {
  const list = "m-0 list-none p-0";
  const runLine = ({ run, span }: { run: TimelineRun; span: Span }) => (
    <li className="truncate" key={`${run.session_id} ${span.from}`}>
      <span {...pageChrome}>{TIMELINE_WORDS.run_of(runWords(run, span, frame), run.attempt)}</span>
      <span {...authorText}>{`, ${run.agent}`}</span>
    </li>
  );
  if (!open) {
    return (
      <div className="sr-only" data-timeline-detail="" {...pageChrome}>
        {needs.length === 0 ? null : (
          <>
            <span className="block">{TIMELINE_WORDS.waits_for_all}</span>
            <ul className={list}>
              {needs.map((need) => (
                <li key={need.key}>{need.name}</li>
              ))}
            </ul>
          </>
        )}
        {tasks.length === 0 ? null : (
          <>
            <span className="block">{TIMELINE_WORDS.child_tasks_all}</span>
            <ul className={list}>
              {tasks.map((task) => (
                <li key={task.key}>{task.facts}</li>
              ))}
            </ul>
          </>
        )}
        {lines.map((line) => (
          <span className="block" key={line}>
            {line}
          </span>
        ))}
      </div>
    );
  }
  return (
    <div className={`mt-1 ${FACTS}`} data-timeline-detail="" data-timeline-open="">
      {needs.length === 0 ? null : (
        <>
          <span className="block" {...pageChrome}>
            {TIMELINE_WORDS.waits_for_all}
          </span>
          <ul className={`${list} mb-1`} data-timeline-needs="">
            <Folded items={needs} more={TIMELINE_WORDS.more_needs}>
              {(need) => (
                <li className="truncate" key={need.key} {...authorText}>
                  {need.name}
                </li>
              )}
            </Folded>
          </ul>
        </>
      )}
      {tasks.length === 0 ? null : (
        <>
          <span className="block" {...pageChrome}>
            {TIMELINE_WORDS.child_tasks_all}
          </span>
          <ul className={`${list} mb-1`}>
            <Folded items={tasks} more={TIMELINE_WORDS.more_tasks}>
              {(task) => (
                <li className="truncate" key={task.key} {...authorText}>
                  {task.facts}
                </li>
              )}
            </Folded>
          </ul>
        </>
      )}
      {lines.map((line) => (
        <span className="block" key={line} {...pageChrome}>
          {line}
        </span>
      ))}
      {runs.length === 0 ? null : (
        <>
          <span className="mt-1 block" {...pageChrome}>
            {TIMELINE_WORDS.runs_all}
          </span>
          <ul className={list} data-timeline-runs="">
            <Folded items={runs} more={TIMELINE_WORDS.more_runs}>
              {runLine}
            </Folded>
          </ul>
        </>
      )}
      {text === undefined ? null : (
        <Link
          className={`mt-1 inline-block underline ${focusVisibleRing}`}
          data-timeline-text=""
          tabIndex={-1}
          to={text.href}
          {...pageChrome}
        >
          {text.words}
        </Link>
      )}
    </div>
  );
}

export interface TaskRowInput {
  readonly changed: boolean;
  readonly child?: TimelineChildIssue | undefined;
  readonly childTasks?: readonly TimelineTask[] | undefined;
  readonly detailed: boolean;
  readonly frame: Frame;
  readonly needs: readonly string[];
  readonly needsOf?: ReadonlyMap<string, readonly string[]> | undefined;
  readonly planned: Span | undefined;
  readonly task: TimelineTask;
  readonly text?: string | undefined;
  readonly undated: Undated | undefined;
  readonly waitedOn: number;
  readonly waits: Waits | undefined;
}

function childStanding(child: TimelineChildIssue, frame: Frame): string {
  const status = statusText(child.status);
  if (childGroup(child) === "finished") {
    const closed = instant(child.closed_at);
    return TIMELINE_WORDS.child_closed(
      status,
      closed === undefined ? undefined : frame.day(closed)
    );
  }
  const since = childGroup(child) === "moving" ? inStatusSince(child, frame.now) : undefined;
  return since === undefined
    ? status
    : TIMELINE_WORDS.in_status_for(status, Math.max(0, (frame.now - since) / MINUTE));
}

export function childIssueHref(key: string): string | undefined {
  const route = parseDispatchReference(`dispatch://${key}`);
  return route === undefined ? undefined : referenceHref(route);
}

export function taskParts({
  changed,
  child,
  childTasks = [],
  detailed,
  frame,
  needs,
  needsOf,
  planned,
  task,
  text,
  undated,
  waitedOn,
  waits,
}: TaskRowInput): RowParts {
  const { axis, now } = frame;
  const state = child === undefined ? taskState(task, now) : CHILD_STATES[childGroup(child)];
  const [ring, tone] = RINGS[state];
  const used = hoursUsed(task, now);
  const done = instant(task.done_at);
  const agents = agentCount(task, now);
  const runsLeftOut = (child?.omitted_runs ?? 0) > 0;
  const unended = task.runs.some(endNotKnown);
  const back = sentBack(task);
  const late = done === undefined && planned !== undefined && frame.late.has(task.key);
  const date =
    child !== undefined
      ? undefined
      : done !== undefined
        ? frame.day(done)
        : planned !== undefined
          ? TIMELINE_WORDS.by(frame.day(planned.to))
          : undefined;
  const noDate =
    date === undefined && undated !== undefined ? undatedWords(undated, frame.names) : undefined;
  const name = child === undefined ? frame.names.get(task.key) : undefined;
  const waitsName = waits === undefined ? undefined : frame.names.get(waits.need)?.name;
  const needRows = needs.flatMap((key) => {
    const need = frame.names.get(key)?.name;
    return need === undefined ? [] : [{ key, name: TIMELINE_WORDS.need(need) }];
  });
  const freeing = frame.freed.get(task.key);
  const freedName = freeing === undefined ? undefined : frame.names.get(freeing)?.name;
  const quietSince = frame.closed || child !== undefined ? undefined : idleSince(task, now);
  const hoursDetail = expectedDetail(task, frame);
  const holdsUp = state !== "done" && waitedOn >= HOLDS_UP;
  const wrong = back > 0 || quietSince !== undefined;
  const waitsLine = !wrong && (noDate !== undefined || waitsName !== undefined);
  const warn = state === "done" || frame.closed ? "text-page-muted" : "text-page-waiting-text";
  const lines = [
    ...(freedName === undefined ? [] : [TIMELINE_WORDS.starts_when(freedName, frame.most)]),
    ...(wrong && noDate !== undefined ? [noDate] : []),
    ...(holdsUp && (wrong || waitsLine) ? [TIMELINE_WORDS.waits_on_this(waitedOn)] : []),
    ...(hoursDetail === undefined ? [] : [hoursDetail]),
    ...(agents === 0 ? [] : [TIMELINE_WORDS.agent_count(agents, runsLeftOut)]),
  ];
  const runs = task.runs.flatMap((run) => {
    const start = instant(run.started_at);
    const span =
      start !== undefined && endNotKnown(run) ? { from: start, to: start } : runSpan(run, now);
    return span === undefined ? [] : [{ run, span }];
  });
  const lanes = runLanes(runs.map(({ span }) => span));
  const steps = (task.claim?.steps ?? []).flatMap((step) => {
    const span = claimStepSpan(step, now);
    return span === undefined ? [] : [{ span, step }];
  });
  const stepLanes = runLanes(steps.map(({ span }) => span));
  const worked = runs.filter(({ run }) => run.role !== "plan");
  const started = child === undefined || state !== "under_way" ? undefined : startedAt(child, now);
  const firstWork =
    worked.length === 0 ? undefined : Math.min(...worked.map(({ span }) => span.from));
  const idle =
    child?.runs === null || runsLeftOut || unended
      ? undefined
      : started !== undefined
        ? { from: Math.min(started, firstWork ?? started), to: now }
        : firstWork === undefined
          ? undefined
          : {
              from: firstWork,
              to: state !== "done" ? now : Math.max(...worked.map(({ span }) => span.to)),
            };
  const gaps =
    idle === undefined
      ? []
      : uncovered(
          idle,
          runs.map(({ span }) => span)
        );
  const quiet = frame.cut !== undefined && !changed;
  const childLines = childTasks.map((one) => {
    const waitsFor = (needsOf?.get(one.key) ?? []).flatMap(
      (key) => frame.names.get(key)?.name ?? []
    );
    const first = waitsFor[0];
    const oneName = frame.names.get(one.key)?.name;
    return {
      facts: [
        ...(oneName === undefined ? [] : [TIMELINE_WORDS.need(oneName)]),
        ...(one.estimate_minutes === null
          ? []
          : [TIMELINE_WORDS.size(hoursWords(one.estimate_minutes * MINUTE))]),
        ...(first === undefined ? [] : [TIMELINE_WORDS.waits_for(first, waitsFor.length - 1)]),
      ].join(" · "),
      key: one.key,
    };
  });
  const href = child === undefined ? undefined : childIssueHref(child.key);
  const title = child === undefined ? name?.name : child.title;
  // In a pane a row's name is in the axis's small type, at its normal weight.
  const titleLook = `${frame.compact === true ? "" : "font-semibold"} ${
    quiet ? "text-page-quiet" : frame.cut !== undefined && changed ? "text-page-step" : ""
  }`;
  const label = (
    <>
      <svg
        aria-hidden="true"
        className={`mr-2 inline-block size-[15px] align-[-3px] ${tone}`}
        viewBox="0 0 16 16"
      >
        {issueRing(ring)}
      </svg>
      <span className="sr-only" {...pageChrome}>
        {`${TIMELINE_WORDS.states[state]}: `}
      </span>
      {href === undefined ? (
        <span
          className={titleLook}
          data-timeline-name=""
          title={
            name === undefined
              ? undefined
              : [
                  name.line,
                  ...(needRows.length === 0 ? [] : [TIMELINE_WORDS.waits_for_all]),
                  ...needRows.map((need) => need.name),
                ].join("\n")
          }
          {...authorText}
        >
          {title}
        </span>
      ) : (
        <Link
          className={`${titleLook} rounded-xs underline-offset-2 hover:underline ${focusVisibleRing}`}
          data-timeline-issue=""
          data-timeline-name=""
          tabIndex={-1}
          to={href}
          {...authorText}
        >
          {title}
        </Link>
      )}
    </>
  );
  const facts = (
    <>
      {child === undefined ? null : (
        <span className={`${FACTS} truncate`} data-timeline-status="" {...pageChrome}>
          {[
            childStanding(child, frame),
            child.key,
            ...(child.tasks < 2 ? [] : [TIMELINE_WORDS.child_tasks(child.tasks)]),
          ].join(" · ")}
        </span>
      )}
      <span
        className={`${quiet ? QUIET_FACTS : FACTS} truncate`}
        data-timeline-facts=""
        {...pageChrome}
      >
        {date === undefined ? null : (
          <>
            <span className={late ? "text-page-failed" : undefined}>{date}</span>
            {" · "}
          </>
        )}
        <HoursWords
          atLeast={runsLeftOut || hoursUnknown(task)}
          child={child !== undefined}
          frame={frame}
          task={task}
          used={used}
        />
      </span>
      <Meter frame={frame} task={task} used={used} />
      {wrong ? (
        <span className="block truncate text-xs text-page-muted" {...pageChrome}>
          {back === 0 ? null : (
            <span className={warn} data-timeline-sign="">
              {TIMELINE_WORDS.sent_back(back)}
            </span>
          )}
          {back > 0 && quietSince !== undefined ? " · " : null}
          {quietSince === undefined ? null : (
            <span className={warn} data-timeline-idle="">
              {TIMELINE_WORDS.nothing_for(Math.floor((now - quietSince) / DAY))}
            </span>
          )}
        </span>
      ) : noDate !== undefined ? (
        <span
          className={`${quiet ? QUIET_FACTS : FACTS} truncate`}
          data-timeline-undated=""
          {...pageChrome}
        >
          {noDate}
        </span>
      ) : waits !== undefined && waitsName !== undefined ? (
        <span className={quiet ? QUIET_LINE : LINE} data-timeline-waits="" {...pageChrome}>
          <span className="truncate">{TIMELINE_WORDS.waits_for(waitsName, 0)}</span>
          {waits.more === 0 ? null : (
            <span className="shrink-0 whitespace-pre">
              {TIMELINE_WORDS.waits_for_more(waits.more)}
            </span>
          )}
        </span>
      ) : holdsUp ? (
        <span className={quiet ? QUIET_FACTS : FACTS} data-timeline-waited="" {...pageChrome}>
          {TIMELINE_WORDS.waits_on_this(waitedOn)}
        </span>
      ) : null}
      <OutputLinks frame={frame} outputs={task.outputs} />
    </>
  );
  const details =
    needRows.length === 0 &&
    lines.length === 0 &&
    runs.length === 0 &&
    childLines.length === 0 ? null : (
      <RowDetails
        frame={frame}
        lines={lines}
        needs={needRows}
        open={detailed}
        runs={runs}
        tasks={childLines}
        text={text === undefined ? undefined : { href: text, words: TIMELINE_WORDS.open_in_plan }}
      />
    );
  const track = (
    <span className="absolute inset-0 block" data-timeline-track="">
      {gaps.map((gap) => (
        <Mark
          className={`top-[18.5px] h-px max-[761px]:top-[8.5px] ${QUIET_LINE_LOOK}`}
          key={gap.from}
          name={TIMELINE_WORDS.no_step}
          style={spanStyle(axis, gap)}
        />
      ))}
      {runs.map(({ run, span }, index) => {
        const failed = run.result === "failed" && sendsBack(run);
        const id = `${run.role} ${run.attempt} ${run.session_id} ${span.from}`;
        return (
          <RunMark
            key={id}
            lane={lanes[index] ?? { lane: 0, lanes: 1 }}
            look={
              run.result === "stopped"
                ? STOPPED_LOOK[run.role]
                : `${ROLE_LOOK[run.role]} ${failed ? SENT_BACK_LOOK : ""}`
            }
            marks={{ "data-timeline-run": id }}
            name={runWords(run, span, frame)}
            style={spanStyle(axis, span)}
          />
        );
      })}
      {steps.map(({ span, step }, index) => (
        <RunMark
          key={step.step}
          lane={stepLanes[index] ?? { lane: 0, lanes: 1 }}
          look={step.state === "dropped" ? CLAIM_DROPPED_LOOK : CLAIM_STEP_LOOK}
          marks={{ "data-timeline-claim-step": String(step.step) }}
          name={claimStepWords(step, span, frame)}
          style={spanStyle(axis, span)}
        />
      ))}
      {planned === undefined || done !== undefined || planned.to > planned.from ? null : (
        <i
          aria-hidden="true"
          className="absolute top-[14px] block h-2.5 max-[761px]:top-1"
          data-from={iso(planned.from)}
          data-plan-overrun=""
          data-to={iso(planned.to)}
          style={{ ...spanStyle(axis, planned), minWidth: 0 }}
        />
      )}
      {planned === undefined || done !== undefined || planned.to <= planned.from ? null : (
        <span className="sr-only" {...pageChrome}>
          {(late ? TIMELINE_WORDS.makes_late : TIMELINE_WORDS.still_expected)(
            hoursWords(planned.to - planned.from)
          )}
        </span>
      )}
      <OutputMarks frame={frame} line="second" outputs={task.outputs} />
    </span>
  );
  return { details, facts, label, track };
}

export function foldParts({
  closes,
  count,
  frame,
  onToggle,
  open,
  words,
}: {
  closes?: readonly CloseDay[] | undefined;
  count: number;
  frame: Frame;
  onToggle: () => void;
  open: boolean;
  words?: string | undefined;
}): RowParts {
  return {
    details: null,
    facts: null,
    label: (
      <span className="text-page-muted" data-timeline-fold-mark="" {...pageChrome}>
        <DisclosureButton dense onClick={onToggle} open={open} tabIndex={-1}>
          {words ?? TIMELINE_WORDS.folded(count)}
        </DisclosureButton>
      </span>
    ),
    track:
      closes === undefined || closes.length === 0 ? null : (
        <CloseMarks days={closes} frame={frame} />
      ),
  };
}

function CloseMarks({ days, frame }: { days: readonly CloseDay[]; frame: Frame }): ReactNode {
  const most = Math.min(CLOSE_CAP, Math.max(1, ...days.map((closeDay) => closeDay.count)));
  return (
    <span aria-hidden="true" className="absolute inset-x-0 top-1 bottom-1 block">
      {days.map((closeDay) => {
        const from = Math.max(closeDay.from, frame.axis.from);
        const to = Math.min(closeDay.to, frame.axis.to);
        const style = from > to ? undefined : atStyle(frame.axis, (from + to) / 2);
        if (style === undefined) return null;
        const name = TIMELINE_WORDS.closed_day(frame.day(closeDay.from), closeDay.count);
        return (
          <span
            className={`absolute bottom-0 block w-1.5 -translate-x-1/2 ${CLOSED_LOOK}`}
            data-timeline-closed={closeDay.count}
            key={closeDay.from}
            style={{
              ...style,
              height: `${(100 * Math.min(closeDay.count, CLOSE_CAP)) / most}%`,
              minHeight: "2px",
            }}
            title={name}
          />
        );
      })}
    </span>
  );
}

export type AgentsKnown = "all" | "at_least" | "none";

export function agentsStrip(
  agents: AgentsAtOnce,
  frame: Frame,
  known: AgentsKnown,
  outside = false
): Pick<RowParts, "label" | "track"> {
  const most = Math.max(agents.most, 1);
  const atLeast = known === "at_least";
  const name = outside ? OUTSIDE_WORDS.agents : TIMELINE_WORDS.agents;
  // An outside agent's writes do not say whether it works now, so the strip then counts no one now.
  const unknownNow = frame.closed || (outside && agents.open === 0);
  return {
    label: (
      <span data-timeline-agents="" {...pageChrome}>
        <span className="block font-semibold">{name}</span>
        <span className={FACTS}>
          {known === "none"
            ? TIMELINE_WORDS.agents_not_known
            : unknownNow
              ? TIMELINE_WORDS.agents_most(agents.most, atLeast)
              : TIMELINE_WORDS.agents_now(agents.open, agents.most, atLeast)}
        </span>
      </span>
    ),
    track: (
      <span
        aria-label={
          known === "none"
            ? TIMELINE_WORDS.agents_strip_not_known
            : outside
              ? OUTSIDE_WORDS.strip(
                  agents.most,
                  unknownNow ? undefined : agents.open,
                  agents.hours > 0 ? hoursWords(agents.hours, atLeast) : undefined,
                  atLeast
                )
              : TIMELINE_WORDS.agents_strip(
                  agents.most,
                  unknownNow ? undefined : agents.open,
                  hoursWords(agents.hours, atLeast),
                  atLeast
                )
        }
        className="absolute inset-0 block [--strip:46px] max-[761px]:[--strip:34px]"
        role="img"
      >
        {(known === "none" ? [] : agents.slices).flatMap((slice) => {
          const style = spanStyle(frame.axis, slice);
          if (style === undefined) return [];
          let below = 0;
          return [...ROLES, "outside" as const].flatMap((role) => {
            const amount = slice.roles.get(role);
            if (amount === undefined) return [];
            const bottom = below;
            below += amount;
            return [
              <i
                className={`absolute block ${role === "outside" ? OUTSIDE_LOOK : ROLE_LOOK[role]}`}
                key={`${slice.from} ${role}`}
                style={{
                  ...style,
                  bottom: `calc(var(--strip) * ${bottom / most})`,
                  height: `calc(var(--strip) * ${amount / most})`,
                  minWidth: undefined,
                  width: `calc(${String(style.width)} + 0.5px)`,
                }}
              />,
            ];
          });
        })}
      </span>
    ),
  };
}

function OutputColumns({
  columns,
  frame,
}: {
  columns: readonly OutputColumn[];
  frame: Frame;
}): ReactNode {
  const [stop, setStop] = useState(0);
  const most = Math.max(1, ...columns.map((column) => column.merged));
  const move = (event: KeyboardEvent<HTMLFieldSetElement>) => {
    const steps: Record<string, (index: number) => number> = {
      ArrowLeft: (index) => index - 1,
      ArrowRight: (index) => index + 1,
      End: () => columns.length - 1,
      Home: () => 0,
    };
    const step = steps[event.key];
    if (step === undefined) return;
    event.preventDefault();
    event.stopPropagation();
    const marks = [...event.currentTarget.querySelectorAll<HTMLElement>("[data-timeline-column]")];
    const next = Math.max(
      0,
      Math.min(columns.length - 1, step(marks.indexOf(event.target as HTMLElement)))
    );
    setStop(next);
    marks[next]?.focus();
  };
  return (
    <fieldset
      aria-label={TIMELINE_WORDS.columns}
      className="absolute inset-0 m-0 min-w-0 border-0 p-0"
      data-timeline-columns=""
      onKeyDown={move}
    >
      {columns.map((column, index) => {
        const style = spanStyle(frame.axis, column);
        if (style === undefined) return null;
        const name = TIMELINE_WORDS.column(
          frame.when(column.from),
          frame.when(column.to),
          column.merged,
          column.opened,
          column.documents
        );
        return (
          <span
            className="group absolute top-1 bottom-1 block"
            key={column.from}
            style={{ ...style, minWidth: undefined }}
          >
            <span
              aria-label={name}
              className={`absolute inset-x-px bottom-0 block ${
                column.merged === 0 ? DOCUMENT_LOOK : MERGED_LOOK
              } ${focusVisibleRing}`}
              data-plan-stop=""
              data-timeline-column=""
              onFocus={() => setStop(index)}
              role="img"
              style={{
                height: column.merged === 0 ? "2px" : `${(100 * column.merged) / most}%`,
                minHeight: "2px",
              }}
              tabIndex={index === Math.min(stop, columns.length - 1) ? 0 : -1}
              title={name}
            />
            <span
              aria-hidden="true"
              className={`pointer-events-none absolute bottom-full z-(--layer-popup) mb-1 hidden w-max rounded-xs bg-page-paper px-1 text-xs text-page-ink group-focus-within:block group-hover:block ${
                Number.parseFloat(String(style.left)) > 50 ? "right-0" : "left-0"
              }`}
            >
              {name}
            </span>
          </span>
        );
      })}
    </fieldset>
  );
}

export function outputsParts({
  columns,
  frame,
  outputs,
}: {
  columns: readonly OutputColumn[] | undefined;
  frame: Frame;
  outputs: readonly TimelineOutput[];
}): RowParts {
  return {
    details: null,
    facts:
      columns === undefined ? (
        <OutputLinks frame={frame} outputs={outputs} />
      ) : (
        <span className={FACTS} data-timeline-count="" {...pageChrome}>
          {TIMELINE_WORDS.outputs_count(
            outputs.filter((output) => output.kind === "pull_request").length,
            outputs.filter((output) => output.kind === "document").length
          )}
        </span>
      ),
    label: (
      <span className="font-semibold" data-timeline-outputs="" {...pageChrome}>
        {TIMELINE_WORDS.outputs}
      </span>
    ),
    track: (
      <span className="absolute inset-0 block">
        {columns === undefined ? (
          <OutputMarks frame={frame} line="first" outputs={outputs} />
        ) : (
          <OutputColumns columns={columns} frame={frame} />
        )}
      </span>
    ),
  };
}
