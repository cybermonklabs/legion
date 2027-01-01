import { issueRing } from "@legion/design/forms";
import {
  type CSSProperties,
  type FocusEvent,
  Fragment,
  type KeyboardEvent,
  type MouseEvent,
  type PointerEvent,
  type ReactNode,
  useEffect,
  useRef,
  useState,
} from "react";
import { Link } from "react-router-dom";

import type {
  TimelineChildIssue,
  TimelineEstimateRatio,
  TimelineOutput,
  TimelinePullRequest,
  TimelineRole,
  TimelineRun,
  TimelineTask,
} from "../../../api/types";
import { StatusGlyph } from "../../../components/list/status";
import { statusTone } from "../../../components/list/status-glyph";
import { safeExternalHref } from "../../../lib/external-href";
import {
  pageGanttNow,
  pageGanttPlanned,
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
import { statusText } from "../../project/board-model";
import { parseDispatchReference, referenceHref } from "../../refs/routes";
import { authorText, pageChrome } from "../page-marks";
import type { TaskName } from "./task-names";
import {
  type AgentsAtOnce,
  agentCount,
  DAY,
  expectedMinutes,
  hoursUsed,
  hoursWords,
  idleSince,
  instant,
  type Lane,
  MINUTE,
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
  taskState,
  type Undated,
  type Waits,
} from "./timeline-arithmetic";
import {
  CLOSE_CAP,
  type CloseDay,
  childGroup,
  inStatusSince,
  longInStatus,
  STATUS_ROLES,
  statusSpans,
} from "./timeline-children";
import type { TimeAxis } from "./timeline-time";
import { TIMELINE_WORDS } from "./timeline-words";

export interface Frame {
  readonly axis: TimeAxis;
  readonly closed: boolean;
  readonly cut: number | undefined;
  readonly day: (at: number) => string;
  readonly due: number | undefined;
  readonly finish: { readonly at: number; readonly late: boolean } | undefined;
  readonly freed: ReadonlyMap<string, string>;
  readonly historyFailed: boolean;
  readonly late: ReadonlySet<string>;
  readonly most: number;
  readonly names: ReadonlyMap<string, TaskName>;
  readonly now: number;
  readonly ratio: TimelineEstimateRatio | null;
  readonly room: number;
  readonly when: (at: number) => string;
}

export const ROLE_LOOK: Readonly<Record<TimelineRole, string>> = {
  accept: `bg-page-passed ${pageTimelineRun}`,
  implement: `bg-page-question ${pageTimelineRun}`,
  merge: `bg-page-lens ${pageTimelineRun}`,
  plan: `bg-page-quiet ${pageTimelineRun}`,
  review: `bg-page-child ${pageTimelineRun}`,
  test: `bg-page-statement ${pageTimelineRun}`,
};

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

const RINGS: Readonly<Record<TaskState, readonly [string, string]>> = {
  done: ["done", "text-issue-ring-done"],
  not_started: ["backlog", "text-issue-ring-idle"],
  under_way: ["testing", "text-issue-ring-active"],
};

export const ROW = "grid min-w-0 min-[762px]:grid-cols-[300px_minmax(0,1fr)]";
const NAME = "relative min-w-0 py-2 pr-3 pl-6 text-sm max-[761px]:pb-0";
const TRACK = "relative min-w-0 overflow-x-clip overflow-y-visible";
const FACTS = "block text-xs text-page-muted";
const QUIET_FACTS = "block text-xs text-page-quiet";
const LINE = "flex min-w-0 text-xs text-page-muted";
const QUIET_LINE = "flex min-w-0 text-xs text-page-quiet";
export const PRESS_SLOP = 4;

function pressesName(target: EventTarget | null): boolean {
  return (
    target instanceof Element &&
    target.closest("[data-timeline-name]") !== null &&
    target.closest("a, button") === null
  );
}

function useNamePress(open: (() => void) | undefined): {
  onClick?: (event: MouseEvent<HTMLElement>) => void;
  onPointerDown?: (event: PointerEvent<HTMLElement>) => void;
} {
  const latest = useRef(open);
  latest.current = open;
  const release = useRef<(() => void) | undefined>(undefined);
  useEffect(() => () => release.current?.(), []);
  if (open === undefined) return {};
  return {
    onClick: (event) => {
      if (event.detail !== 0 || !pressesName(event.target)) return;
      latest.current?.();
    },
    onPointerDown: (event) => {
      release.current?.();
      if (event.button !== 0 || !pressesName(event.target)) return;
      const { clientX: x, clientY: y, pointerId } = event;
      const stop = () => {
        window.removeEventListener("pointerup", lift);
        window.removeEventListener("pointercancel", stop);
        release.current = undefined;
      };
      const lift = (lifted: globalThis.PointerEvent) => {
        if (lifted.pointerId !== pointerId) return;
        stop();
        if (
          Math.abs(lifted.clientX - x) > PRESS_SLOP ||
          Math.abs(lifted.clientY - y) > PRESS_SLOP
        ) {
          return;
        }
        latest.current?.();
      };
      window.addEventListener("pointerup", lift);
      window.addEventListener("pointercancel", stop);
      release.current = stop;
    },
  };
}

export function share(axis: TimeAxis, at: number): number {
  return ((at - axis.from) / (axis.to - axis.from)) * 100;
}

function spanStyle(axis: TimeAxis, { from, to }: Span): CSSProperties | undefined {
  if (to < axis.from || from > axis.to) return undefined;
  const left = Math.max(0, share(axis, from));
  return { left: `${left}%`, minWidth: "3px", width: `${Math.min(100, share(axis, to)) - left}%` };
}

function atStyle(axis: TimeAxis, at: number): CSSProperties | undefined {
  const place = share(axis, at);
  return place < 0 || place > 100 ? undefined : { left: `${place}%` };
}

export function Lines({ frame }: { frame: Frame }): ReactNode {
  const due = frame.due === undefined ? undefined : atStyle(frame.axis, frame.due);
  const finish = frame.finish === undefined ? undefined : atStyle(frame.axis, frame.finish.at);
  return (
    <>
      {frame.axis.ticks.map((tick) => (
        <i
          aria-hidden="true"
          className="absolute inset-y-0 w-px bg-page-hair"
          key={tick.at}
          style={atStyle(frame.axis, tick.at)}
        />
      ))}
      {due === undefined ? null : (
        <i
          aria-hidden="true"
          className="absolute inset-y-0 border-l border-dashed border-page-waiting"
          style={due}
        />
      )}
      {finish === undefined ? null : (
        <i
          aria-hidden="true"
          className={`absolute inset-y-0 border-l ${
            frame.finish?.late ? "border-page-failed" : "border-page-step"
          }`}
          data-timeline-finish-line=""
          style={finish}
        />
      )}
    </>
  );
}

export function NowLine({ frame }: { frame: Frame }): ReactNode {
  return (
    <i
      aria-hidden="true"
      className={`pointer-events-none absolute inset-y-0 w-[1.5px] ${pageGanttNow}`}
      style={atStyle(frame.axis, frame.now)}
    />
  );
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
  second: "top-[31px] max-[761px]:top-[22px]",
} as const;

function outputName(output: TimelineOutput, frame: Frame): string {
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
  tabbable,
}: {
  frame: Frame;
  line: keyof typeof MARK_LINE;
  output: TimelineOutput;
  tabbable: boolean;
}): ReactNode {
  const { axis } = frame;
  const name = outputName(output, frame);
  const link = `absolute block h-3 -translate-y-1/2 rounded-xs ${MARK_LINE[line]} ${focusVisibleRing}`;
  const reach = tabbable ? undefined : -1;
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
      <Link className={`${link} -translate-x-1/2`} style={style} tabIndex={reach} to={href}>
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
          tabIndex={reach}
          target="_blank"
        >
          <span className="sr-only">{name}</span>
        </a>
      )}
    </>
  );
}

export function OutputMarks({
  frame,
  line,
  outputs,
  tabbable,
}: {
  frame: Frame;
  line: keyof typeof MARK_LINE;
  outputs: readonly TimelineOutput[];
  tabbable: boolean;
}): ReactNode {
  return outputs.map((output) => (
    <OutputMark
      frame={frame}
      key={output.kind === "document" ? `d ${output.ref} ${output.at}` : `p ${output.url}`}
      line={line}
      output={output}
      tabbable={tabbable}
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
  tabbable,
}: {
  frame: Frame;
  outputs: readonly TimelineOutput[];
  tabbable: boolean;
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
                tabIndex={tabbable ? undefined : -1}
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
  return `${written} ${
    frame.ratio !== null
      ? TIMELINE_WORDS.expected_history(frame.ratio.project, frame.ratio.median)
      : frame.historyFailed
        ? TIMELINE_WORDS.expected_history_failed
        : TIMELINE_WORDS.expected_no_history
  }`;
}

function usedWords(used: number): string {
  const words = hoursWords(used);
  return words === "0m" ? TIMELINE_WORDS.under_an_hour : words;
}

function HoursWords({ frame, task, used }: { frame: Frame; task: TimelineTask; used: number }) {
  const expected = expectedMinutes(task, frame.ratio);
  const estimate = expected === undefined ? undefined : expected * MINUTE;
  const over = estimate !== undefined && used > estimate;
  const words = [
    ...(used > 0 || estimate === undefined ? [] : [TIMELINE_WORDS.expected(hoursWords(estimate))]),
    ...(!task.in_plan
      ? [TIMELINE_WORDS.not_in_plan]
      : estimate === undefined
        ? [TIMELINE_WORDS.no_estimate]
        : []),
  ];
  if (used === 0 && words.length === 0) return null;
  const finished = taskState(task, frame.now) === "done";
  return (
    <span data-timeline-hours="" title={expectedDetail(task, frame)}>
      {used > 0 && finished ? TIMELINE_WORDS.took : null}
      {used === 0 ? null : (
        <b className={`font-semibold ${over ? "text-page-failed" : ""}`}>{usedWords(used)}</b>
      )}
      {used === 0 || estimate === undefined
        ? null
        : (finished ? TIMELINE_WORDS.took_expected : TIMELINE_WORDS.of_expected)(
            hoursWords(estimate)
          )}
      {used > 0 && words.length > 0 ? " · " : null}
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

export function FoldRow({
  children,
  count,
  frame,
  group,
  onFocus,
  onToggle,
  open,
  rowKey,
  stop,
  words,
}: {
  children?: ReactNode;
  count: number;
  frame: Frame;
  group?: string | undefined;
  onFocus: (key: string) => void;
  onToggle: (key: string) => void;
  open: boolean;
  rowKey: string;
  stop: boolean;
  words?: string | undefined;
}): ReactNode {
  return (
    <div
      aria-expanded={open}
      className={`${ROW} cursor-pointer rounded-xs ${focusVisibleRing}`}
      data-timeline-children={group}
      data-timeline-fold=""
      data-timeline-task={rowKey}
      onClick={() => onToggle(rowKey)}
      onFocus={(event) => {
        if (event.target === event.currentTarget) onFocus(rowKey);
      }}
      onKeyDown={(event) => {
        if (event.key !== " ") return;
        event.preventDefault();
        onToggle(rowKey);
      }}
      role="treeitem"
      tabIndex={stop ? 0 : -1}
    >
      <div className={`${NAME} text-page-muted`} {...pageChrome}>
        <span
          aria-hidden="true"
          className={`absolute top-2 left-1 ${open ? "before:content-['▾']" : "before:content-['▸']"}`}
          data-timeline-fold-mark=""
        />
        {words ?? TIMELINE_WORDS.folded(count)}
      </div>
      {children === undefined ? (
        <div className={`${TRACK} min-h-8 max-[761px]:hidden`}>
          <Lines frame={frame} />
          <NowLine frame={frame} />
        </div>
      ) : (
        <div className={`${TRACK} min-h-10 max-[761px]:min-h-[26px]`}>
          <Lines frame={frame} />
          {children}
          <NowLine frame={frame} />
        </div>
      )}
    </div>
  );
}

const HOLDS_UP = 3;

function RunMark({
  id,
  lane,
  look,
  name,
  style,
}: {
  id: string;
  lane: Lane;
  look: string;
  name: string;
  style: CSSProperties | undefined;
}): ReactNode {
  const label = useRef<HTMLSpanElement | null>(null);
  if (style === undefined) return null;
  const rightward = Number.parseFloat(String(style.left)) > 50;
  const fit = (event: FocusEvent<HTMLElement>) => {
    const own = label.current;
    const track = event.currentTarget.closest("[data-timeline-track]");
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
      className="group absolute block"
      style={{
        ...style,
        height: `${10 / lane.lanes}px`,
        top: `calc(var(--run-top) + ${(10 * lane.lane) / lane.lanes}px)`,
      }}
    >
      <span
        aria-label={name}
        className={`block size-full rounded-xs ${look} ${focusVisibleRing}`}
        data-timeline-run={id}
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

export function TaskRow({
  changed,
  detailed,
  frame,
  needs,
  onFocus,
  onPoint,
  onPress,
  onWithin,
  planned,
  stop,
  task,
  undated,
  waitedOn,
  waits,
}: {
  changed: boolean;
  detailed: boolean;
  frame: Frame;
  needs: readonly string[];
  onFocus: (task: TimelineTask, row: boolean) => void;
  onPoint: (key: string | undefined) => void;
  onPress: ((task: TimelineTask) => void) | undefined;
  onWithin: (key: string | undefined) => void;
  planned: Span | undefined;
  stop: boolean;
  task: TimelineTask;
  undated: Undated | undefined;
  waitedOn: number;
  waits: Waits | undefined;
}): ReactNode {
  const { axis, now } = frame;
  const state = taskState(task, now);
  const [ring, tone] = RINGS[state];
  const used = hoursUsed(task, now);
  const done = instant(task.done_at);
  const agents = agentCount(task, now);
  const back = sentBack(task);
  const late = done === undefined && planned !== undefined && frame.late.has(task.key);
  const date =
    done !== undefined
      ? frame.day(done)
      : planned !== undefined
        ? TIMELINE_WORDS.by(frame.day(planned.to))
        : undefined;
  const noDate =
    date === undefined && undated !== undefined ? undatedWords(undated, frame.names) : undefined;
  const name = frame.names.get(task.key);
  const waitsName = waits === undefined ? undefined : frame.names.get(waits.need)?.name;
  const needRows = needs.flatMap((key) => {
    const need = frame.names.get(key)?.name;
    return need === undefined ? [] : [{ key, name: TIMELINE_WORDS.need(need) }];
  });
  const needNames = needRows.map((need) => need.name);
  const freeing = frame.freed.get(task.key);
  const freedName = freeing === undefined ? undefined : frame.names.get(freeing)?.name;
  const quietSince = frame.closed ? undefined : idleSince(task, now);
  const hoursDetail = expectedDetail(task, frame);
  const holdsUp = state !== "done" && waitedOn >= HOLDS_UP;
  const wrong = back > 0 || quietSince !== undefined;
  const waitsLine = !wrong && (noDate !== undefined || waitsName !== undefined);
  const warn = state === "done" || frame.closed ? "text-page-muted" : "text-page-waiting-text";
  const detail = [
    ...(freedName === undefined ? [] : [TIMELINE_WORDS.starts_when(freedName, frame.most)]),
    ...(wrong && noDate !== undefined ? [noDate] : []),
    ...(holdsUp && (wrong || waitsLine) ? [TIMELINE_WORDS.waits_on_this(waitedOn)] : []),
    ...(hoursDetail === undefined ? [] : [hoursDetail]),
    ...(agents === 0 ? [] : [TIMELINE_WORDS.agent_count(agents)]),
  ];
  const runs = task.runs.flatMap((run) => {
    const span = runSpan(run, now);
    return span === undefined ? [] : [{ run, span }];
  });
  const lanes = runLanes(runs.map(({ span }) => span));
  const worked = runs.filter(({ run }) => run.role !== "plan");
  const idle =
    worked.length === 0
      ? undefined
      : {
          from: Math.min(...worked.map(({ span }) => span.from)),
          to: state !== "done" ? now : Math.max(...worked.map(({ span }) => span.to)),
        };
  const quiet = frame.cut !== undefined && !changed;
  const press = useNamePress(onPress === undefined ? undefined : () => onPress(task));
  const runName = (run: TimelineRun, span: Span): string => {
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
  };
  return (
    <div
      className={`group/row ${ROW} rounded-xs ${focusVisibleRing}`}
      data-timeline-task={task.key}
      {...(quiet ? { "data-timeline-quiet": "" } : {})}
      onBlur={(event) => {
        if (!event.currentTarget.contains(event.relatedTarget)) onWithin(undefined);
      }}
      onFocus={(event) => {
        onWithin(task.key);
        onFocus(task, event.target === event.currentTarget);
      }}
      {...press}
      onKeyDown={(event) => {
        if (onPress === undefined || event.key !== " " || event.target !== event.currentTarget) {
          return;
        }
        event.preventDefault();
        onPress(task);
      }}
      onPointerEnter={() => onPoint(task.key)}
      onPointerLeave={() => onPoint(undefined)}
      role="treeitem"
      tabIndex={stop ? 0 : -1}
    >
      <div
        className={`${NAME} ${onPress === undefined ? "" : "cursor-pointer"}`}
        data-timeline-name=""
      >
        <svg
          aria-hidden="true"
          className={`absolute top-2.5 left-0 size-[15px] ${tone}`}
          viewBox="0 0 16 16"
        >
          {issueRing(ring)}
        </svg>
        <span className="sr-only" {...pageChrome}>
          {`${TIMELINE_WORDS.states[state]}: `}
        </span>
        <span
          className={`line-clamp-2 font-semibold ${
            quiet ? "text-page-quiet" : frame.cut !== undefined && changed ? "text-page-step" : ""
          } ${onPress === undefined ? "" : "underline-offset-2 hover:underline"}`}
          title={
            name === undefined
              ? undefined
              : [
                  name.line,
                  ...(needNames.length === 0 ? [] : [TIMELINE_WORDS.waits_for_all]),
                  ...needNames,
                ].join("\n")
          }
          {...authorText}
        >
          {name?.name}
        </span>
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
          <HoursWords frame={frame} task={task} used={used} />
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
        {needNames.length === 0 && detail.length === 0 ? null : (
          <div
            className={`${detailed ? "" : "sr-only "}${FACTS}`}
            data-timeline-detail=""
            {...pageChrome}
          >
            {needNames.length === 0 ? null : (
              <>
                <span className="block">{TIMELINE_WORDS.waits_for_all}</span>
                <ul className="m-0 mb-2 list-none p-0">
                  {needRows.map((need) => (
                    <li key={need.key}>{need.name}</li>
                  ))}
                </ul>
              </>
            )}
            {detail.map((line) => (
              <span className="block" key={line}>
                {line}
              </span>
            ))}
          </div>
        )}
        <OutputLinks frame={frame} outputs={task.outputs} tabbable={false} />
      </div>
      <div
        className={`${TRACK} min-h-10 [--run-top:13px] max-[761px]:min-h-[26px] max-[761px]:[--run-top:4px]`}
        data-timeline-track=""
      >
        <Lines frame={frame} />
        {idle === undefined ? null : (
          <Mark
            className={`top-[17.5px] h-px max-[761px]:top-[8.5px] ${QUIET_LINE_LOOK}`}
            name={TIMELINE_WORDS.no_step}
            style={spanStyle(axis, idle)}
          />
        )}
        {runs.map(({ run, span }, index) => {
          const failed = run.result === "failed" && sendsBack(run);
          const id = `${run.role} ${run.attempt} ${run.session_id} ${span.from}`;
          return (
            <RunMark
              id={id}
              key={id}
              lane={lanes[index] ?? { lane: 0, lanes: 1 }}
              look={
                run.result === "stopped"
                  ? STOPPED_LOOK[run.role]
                  : `${ROLE_LOOK[run.role]} ${failed ? SENT_BACK_LOOK : ""}`
              }
              name={runName(run, span)}
              style={spanStyle(axis, span)}
            />
          );
        })}
        {planned === undefined || done !== undefined || planned.to <= planned.from ? null : (
          <Mark
            className={`top-[13px] h-2.5 max-[761px]:top-1 ${
              late ? LATE_LOOK : `border ${pageGanttPlanned}`
            }`}
            name={(late ? TIMELINE_WORDS.makes_late : TIMELINE_WORDS.still_expected)(
              hoursWords(planned.to - planned.from)
            )}
            style={spanStyle(axis, planned)}
          />
        )}
        <OutputMarks frame={frame} line="second" outputs={task.outputs} tabbable={false} />
        <NowLine frame={frame} />
      </div>
    </div>
  );
}

export function childIssueHref(key: string): string | undefined {
  const route = parseDispatchReference(`dispatch://${key}`);
  return route === undefined ? undefined : referenceHref(route);
}

export const CLOSED_LOOK = pageTimelineClosed;

export function ChildIssueRow({
  child,
  detailed,
  frame,
  needsOf,
  onFocus,
  rowKey,
  stop,
  tasks,
}: {
  child: TimelineChildIssue;
  detailed: boolean;
  frame: Frame;
  needsOf: ReadonlyMap<string, readonly string[]>;
  onFocus: (key: string) => void;
  rowKey: string;
  stop: boolean;
  tasks: readonly TimelineTask[];
}): ReactNode {
  const group = childGroup(child);
  const status = statusText(child.status);
  const since = group === "moving" ? inStatusSince(child, frame.now) : undefined;
  const closed = instant(child.closed_at);
  const standing =
    group === "finished"
      ? TIMELINE_WORDS.child_closed(status, closed === undefined ? undefined : frame.day(closed))
      : since === undefined
        ? status
        : TIMELINE_WORDS.in_status_for(status, Math.max(0, (frame.now - since) / MINUTE));
  const long = longInStatus(child, frame.now);
  const href = childIssueHref(child.key);
  const spans = group === "moving" ? statusSpans(child, frame.now) : [];
  const lines = tasks.map((task) => {
    const needs = (needsOf.get(task.key) ?? []).flatMap((key) => frame.names.get(key)?.name ?? []);
    const first = needs[0];
    const name = frame.names.get(task.key)?.name;
    return {
      facts: [
        ...(name === undefined ? [] : [TIMELINE_WORDS.need(name)]),
        ...(task.estimate_minutes === null
          ? []
          : [TIMELINE_WORDS.size(hoursWords(task.estimate_minutes * MINUTE))]),
        ...(first === undefined ? [] : [TIMELINE_WORDS.waits_for(first, needs.length - 1)]),
      ].join(" · "),
      key: task.key,
    };
  });
  return (
    <div
      className={`group/row ${ROW} rounded-xs ${focusVisibleRing}`}
      data-timeline-child={child.key}
      data-timeline-task={rowKey}
      onFocus={(event) => {
        if (event.target === event.currentTarget) onFocus(rowKey);
      }}
      role="treeitem"
      tabIndex={stop ? 0 : -1}
    >
      <div className={`${NAME} cursor-pointer`} data-timeline-name="">
        <span
          aria-hidden="true"
          className={`absolute top-2.5 left-0 inline-flex size-[15px] ${statusTone(child.status)}`}
        >
          <StatusGlyph decorative status={child.status} testId={false} />
        </span>
        {href === undefined ? (
          <span className="line-clamp-2 font-semibold" {...authorText}>
            {child.title}
          </span>
        ) : (
          <Link
            className={`line-clamp-2 rounded-xs font-semibold underline-offset-2 hover:underline ${focusVisibleRing}`}
            data-timeline-issue=""
            tabIndex={-1}
            to={href}
            {...authorText}
          >
            {child.title}
          </Link>
        )}
        {long ? (
          <span className="block truncate text-xs" {...pageChrome}>
            <span
              className={frame.closed ? "text-page-muted" : "text-page-waiting-text"}
              data-timeline-long=""
            >
              {standing}
            </span>
          </span>
        ) : null}
        <span className={`${FACTS} truncate`} data-timeline-facts="" {...pageChrome}>
          {[
            ...(long ? [] : [standing]),
            child.key,
            ...(child.tasks < 2 ? [] : [TIMELINE_WORDS.child_tasks(child.tasks)]),
          ].join(" · ")}
        </span>
        {lines.length === 0 ? null : (
          <div
            className={`${detailed ? "" : "sr-only "}${FACTS}`}
            data-timeline-detail=""
            {...pageChrome}
          >
            <span className="block">{TIMELINE_WORDS.child_tasks_all}</span>
            <ul className="m-0 list-none p-0">
              {lines.map((line) => (
                <li key={line.key} {...authorText}>
                  {line.facts}
                </li>
              ))}
            </ul>
          </div>
        )}
      </div>
      {group === "moving" ? (
        <div className={`${TRACK} min-h-10 max-[761px]:min-h-[26px]`} data-timeline-track="">
          <Lines frame={frame} />
          {spans.map((span) => {
            const role = STATUS_ROLES[span.status];
            const style = spanStyle(frame.axis, span);
            if (role === undefined || style === undefined) return null;
            const name = TIMELINE_WORDS.status_span(
              statusText(span.status),
              frame.when(span.from),
              span.open ? null : frame.when(span.to)
            );
            return (
              <span
                aria-label={name}
                className={`absolute top-[13px] block h-2.5 rounded-xs max-[761px]:top-1 ${ROLE_LOOK[role]}`}
                data-timeline-span={span.status}
                key={`${span.status} ${span.from}`}
                role="img"
                style={style}
                title={name}
              />
            );
          })}
          <NowLine frame={frame} />
        </div>
      ) : (
        <div className={`${TRACK} min-h-8 max-[761px]:hidden`}>
          <Lines frame={frame} />
          <NowLine frame={frame} />
        </div>
      )}
    </div>
  );
}

export function CloseMarks({
  days,
  frame,
}: {
  days: readonly CloseDay[];
  frame: Frame;
}): ReactNode {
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

export function AgentsRow({ agents, frame }: { agents: AgentsAtOnce; frame: Frame }): ReactNode {
  const most = Math.max(agents.most, 1);
  return (
    <div className={ROW} data-timeline-agents="">
      <div className={`${NAME} pl-0`} {...pageChrome}>
        <span className="block font-semibold">{TIMELINE_WORDS.agents}</span>
        <span className={FACTS}>
          {frame.closed
            ? TIMELINE_WORDS.agents_most(agents.most)
            : TIMELINE_WORDS.agents_now(agents.open, agents.most)}
        </span>
      </div>
      <div
        aria-label={TIMELINE_WORDS.agents_strip(
          agents.most,
          frame.closed ? undefined : agents.open,
          hoursWords(agents.hours)
        )}
        className={`${TRACK} h-[52px] [--strip:44px] max-[761px]:h-10 max-[761px]:[--strip:34px]`}
        role="img"
      >
        <Lines frame={frame} />
        {agents.slices.flatMap((slice) => {
          const style = spanStyle(frame.axis, slice);
          if (style === undefined) return [];
          let below = 0;
          return ROLES.flatMap((role) => {
            const amount = slice.roles.get(role);
            if (amount === undefined) return [];
            const bottom = below;
            below += amount;
            return [
              <i
                className={`absolute block ${ROLE_LOOK[role]}`}
                key={`${slice.from} ${role}`}
                style={{
                  ...style,
                  bottom: `calc(var(--strip) * ${bottom / most})`,
                  height: `calc(var(--strip) * ${amount / most})`,
                  minWidth: undefined,
                  width: `calc(${style.width} + 0.5px)`,
                }}
              />,
            ];
          });
        })}
        <NowLine frame={frame} />
      </div>
    </div>
  );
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

export function OutputsRow({
  columns,
  frame,
  outputs,
}: {
  columns: readonly OutputColumn[] | undefined;
  frame: Frame;
  outputs: readonly TimelineOutput[];
}): ReactNode {
  return (
    <div className={ROW} data-timeline-outputs="">
      <div className={`${NAME} pl-0 font-semibold`} {...pageChrome}>
        {TIMELINE_WORDS.outputs}
        {columns === undefined ? (
          <OutputLinks frame={frame} outputs={outputs} tabbable />
        ) : (
          <span className={`${FACTS} font-normal`} data-timeline-count="">
            {TIMELINE_WORDS.outputs_count(
              outputs.filter((output) => output.kind === "pull_request").length,
              outputs.filter((output) => output.kind === "document").length
            )}
          </span>
        )}
      </div>
      <div className={`${TRACK} min-h-10 max-[761px]:min-h-[26px]`}>
        <Lines frame={frame} />
        {columns === undefined ? (
          <OutputMarks frame={frame} line="first" outputs={outputs} tabbable />
        ) : (
          <OutputColumns columns={columns} frame={frame} />
        )}
        <NowLine frame={frame} />
      </div>
    </div>
  );
}
