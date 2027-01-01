import { issueRing } from "@legion/design/forms";
import { type CSSProperties, type FocusEvent, Fragment, type ReactNode, useRef } from "react";
import { Link } from "react-router-dom";

import type {
  TimelineOutput,
  TimelinePullRequest,
  TimelineRole,
  TimelineRun,
  TimelineTask,
} from "../../../api/types";
import { safeExternalHref } from "../../../lib/external-href";
import { pageGanttNow, pageGanttPlanned } from "../../../theme/classes";
import { focusVisibleRing } from "../../../theme/shell-classes";
import { parseDispatchReference, referenceHref } from "../../refs/routes";
import { authorText, pageChrome } from "../page-structure";
import type { GanttAxis } from "../plan-filter/gantt-time";
import {
  type AgentsAtOnce,
  agentCount,
  hoursUsed,
  hoursWords,
  instant,
  type Lane,
  MINUTE,
  pastDue,
  pullRequestMarks,
  ROLES,
  runLanes,
  runOpen,
  runSpan,
  type Span,
  sentBack,
  type TaskState,
  taskState,
  type Undated,
  type Waits,
} from "./timeline-arithmetic";
import { TIMELINE_WORDS } from "./timeline-words";

export interface Frame {
  readonly axis: GanttAxis;
  readonly closed: boolean;
  readonly cut: number | undefined;
  readonly day: (at: number) => string;
  readonly due: number | undefined;
  readonly now: number;
  readonly when: (at: number) => string;
}

export const ROLE_LOOK: Readonly<Record<TimelineRole, string>> = {
  accept: "bg-page-passed",
  implement: "bg-page-question",
  merge: "bg-page-lens",
  plan: "bg-page-quiet",
  review: "bg-page-child",
  test: "bg-page-statement",
};

export const STOPPED_LOOK: Readonly<Record<TimelineRole, string>> = {
  accept: "border-[1.5px] border-page-passed",
  implement: "border-[1.5px] border-page-question",
  merge: "border-[1.5px] border-page-lens",
  plan: "border-[1.5px] border-page-quiet",
  review: "border-[1.5px] border-page-child",
  test: "border-[1.5px] border-page-statement",
};

export const SENT_BACK_LOOK = "border-b-[3px] border-page-failed";

export const PAST_DUE_LOOK = "bg-page-failed";

const RINGS: Readonly<Record<TaskState, readonly [string, string]>> = {
  done: ["done", "text-issue-ring-done"],
  not_started: ["backlog", "text-issue-ring-idle"],
  under_way: ["testing", "text-issue-ring-active"],
};

export const ROW = "grid min-w-0 min-[762px]:grid-cols-[300px_minmax(0,1fr)]";
const NAME = "relative min-w-0 py-[7px] pr-3 pl-6 text-[13px] leading-[17px] max-[761px]:pb-0";
const TRACK = "relative min-w-0 overflow-x-clip overflow-y-visible";
const FACTS = "block text-xs text-page-muted";
const QUIET_FACTS = "block text-xs text-page-quiet";

export function share(axis: GanttAxis, at: number): number {
  return ((at - axis.from) / (axis.to - axis.from)) * 100;
}

function spanStyle(axis: GanttAxis, { from, to }: Span): CSSProperties | undefined {
  if (to < axis.from || from > axis.to) return undefined;
  const left = Math.max(0, share(axis, from));
  return { left: `${left}%`, minWidth: "3px", width: `${Math.min(100, share(axis, to)) - left}%` };
}

function atStyle(axis: GanttAxis, at: number): CSSProperties | undefined {
  const place = share(axis, at);
  return place < 0 || place > 100 ? undefined : { left: `${place}%` };
}

export function Lines({ frame }: { frame: Frame }): ReactNode {
  const due = frame.due === undefined ? undefined : atStyle(frame.axis, frame.due);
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
      <i
        aria-hidden="true"
        className={`absolute inset-y-0 z-1 w-[1.5px] ${pageGanttNow}`}
        style={atStyle(frame.axis, frame.now)}
      />
    </>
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
  first: "top-[13px] max-[761px]:top-px",
  second: "top-[25px] max-[761px]:top-4",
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
  const link = `absolute block h-3 rounded-xs ${MARK_LINE[line]} ${focusVisibleRing}`;
  const reach = tabbable ? undefined : -1;
  if (output.kind === "document") {
    const at = instant(output.at);
    const place = at === undefined ? undefined : atStyle(axis, at);
    if (place === undefined) return null;
    const route = parseDispatchReference(output.ref);
    const href = route === undefined ? undefined : referenceHref(route);
    const style = { ...place, width: "12px", marginLeft: "-6px" };
    const square = <i className="m-auto mt-[2.5px] block size-[7px] bg-page-muted" />;
    return href === undefined ? (
      <Mark className={`h-3 ${MARK_LINE[line]}`} name={name} style={style}>
        {square}
      </Mark>
    ) : (
      <Link className={link} style={style} tabIndex={reach} to={href}>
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
        className={`absolute mt-[3px] block h-1.5 ${look} ${MARK_LINE[line]}`}
        style={style}
      />
    );
  };
  const dot = marks.merged === undefined ? undefined : atStyle(axis, marks.merged);
  return (
    <>
      {piece(marks.waits, "border border-page-decision")}
      {piece(undated ? { from: frame.now, to: frame.now } : marks.open, "bg-page-decision")}
      {dot === undefined ? null : (
        <i
          aria-hidden="true"
          className={`absolute z-1 mt-[2.5px] block size-[7px] -translate-x-1/2 rounded-full bg-page-decision ${MARK_LINE[line]}`}
          style={dot}
        />
      )}
      {whole === undefined || href === null ? null : (
        <a
          className={`${link} z-2 -mx-1 box-content px-1`}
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

function Hours({
  quiet,
  task,
  used,
}: {
  quiet: boolean;
  task: TimelineTask;
  used: number;
}): ReactNode {
  const estimate = task.estimate_minutes === null ? undefined : task.estimate_minutes * MINUTE;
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
  return (
    <>
      <span className={quiet ? QUIET_FACTS : FACTS} data-timeline-hours="" {...pageChrome}>
        {used === 0 ? null : (
          <b className={`font-semibold ${over ? "text-page-failed" : ""}`}>{hoursWords(used)}</b>
        )}
        {used === 0 || estimate === undefined
          ? null
          : TIMELINE_WORDS.of_expected(hoursWords(estimate))}
        {used > 0 && words.length > 0 ? " · " : null}
        {words.join(" · ")}
      </span>
      {used === 0 || estimate === undefined ? null : (
        <span
          aria-hidden="true"
          className="relative mt-1 mb-px block h-1 w-[150px] max-w-full overflow-hidden rounded-xs bg-page-mark"
        >
          <i
            className="absolute inset-y-0 left-0 bg-page-step"
            style={{ width: `${(100 * used) / Math.max(used, estimate)}%` }}
          />
          {over ? (
            <i
              className="absolute inset-y-0 right-0 bg-page-failed"
              style={{ left: `${(100 * estimate) / used}%` }}
            />
          ) : null}
        </span>
      )}
    </>
  );
}

function undatedWords(undated: Undated): string {
  switch (undated.kind) {
    case "itself":
      return TIMELINE_WORDS.no_date_itself;
    case "circle":
      return TIMELINE_WORDS.no_date_circle(undated.next);
    case "estimate":
      return TIMELINE_WORDS.no_date_estimate(undated.cause);
    case "outside":
      return TIMELINE_WORDS.no_date_outside(undated.cause);
    case "date":
      return TIMELINE_WORDS.no_date_date(undated.cause);
  }
}

function RunMark({
  lane,
  look,
  name,
  style,
}: {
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
        className={`block size-full rounded-[1px] ${look} ${focusVisibleRing}`}
        data-timeline-run=""
        onFocus={fit}
        role="img"
        tabIndex={-1}
        title={name}
      />
      <span
        aria-hidden="true"
        className={`pointer-events-none absolute bottom-full z-4 mb-0.5 hidden w-max rounded-xs bg-page-paper px-1 text-[11px] leading-3 text-page-ink group-focus-within:block max-[761px]:top-full max-[761px]:bottom-auto max-[761px]:mt-0.5 max-[761px]:mb-0 ${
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
  frame,
  onFocus,
  onPress,
  planned,
  stop,
  task,
  undated,
  waits,
}: {
  changed: boolean;
  frame: Frame;
  onFocus: (task: TimelineTask, row: boolean) => void;
  onPress: ((task: TimelineTask) => void) | undefined;
  planned: Span | undefined;
  stop: boolean;
  task: TimelineTask;
  undated: Undated | undefined;
  waits: Waits | undefined;
}): ReactNode {
  const { axis, now } = frame;
  const state = taskState(task);
  const [ring, tone] = RINGS[state];
  const used = hoursUsed(task, now);
  const done = instant(task.done_at);
  const agents = agentCount(task);
  const back = sentBack(task);
  const late = pastDue(planned, frame.due);
  const date =
    done !== undefined
      ? frame.day(done)
      : planned !== undefined
        ? TIMELINE_WORDS.by(frame.day(planned.to))
        : undated === undefined
          ? undefined
          : undatedWords(undated);
  const runs = task.runs.flatMap((run) => {
    const span = runSpan(run, now);
    return span === undefined ? [] : [{ run, span }];
  });
  const lanes = runLanes(runs.map(({ span }) => span));
  const idle =
    runs.length === 0
      ? undefined
      : {
          from: Math.min(...runs.map(({ span }) => span.from)),
          to: done === undefined ? now : Math.max(...runs.map(({ span }) => span.to)),
        };
  const quiet = frame.cut !== undefined && !changed;
  const runName = (run: TimelineRun, span: Span): string => {
    const open = runOpen(run);
    const ended = instant(run.ended_at);
    let end: string | null | undefined = ended === undefined ? undefined : frame.when(ended);
    if (open) end = frame.closed ? undefined : null;
    return TIMELINE_WORDS.run(
      TIMELINE_WORDS.roles[run.role],
      hoursWords(span.to - span.from),
      frame.when(span.from),
      end,
      open ? null : run.result
    );
  };
  return (
    <div
      className={`${ROW} rounded-xs ${focusVisibleRing}`}
      data-timeline-task={task.key}
      {...(quiet ? { "data-timeline-quiet": "" } : {})}
      onFocus={(event) => onFocus(task, event.target === event.currentTarget)}
      role="treeitem"
      tabIndex={stop ? 0 : -1}
    >
      {/* biome-ignore lint/a11y/useKeyWithClickEvents lint/a11y/noStaticElementInteractions: Enter on the row is the keymap's (`tree-edit` in timeline-keys.ts) */}
      <div
        className={onPress === undefined ? NAME : `${NAME} group/name cursor-pointer`}
        onClick={
          onPress === undefined
            ? undefined
            : (event) => {
                const link = (event.target as Element).closest("a[href]");
                if (link === null && window.getSelection()?.isCollapsed !== false) onPress(task);
              }
        }
      >
        <svg
          aria-hidden="true"
          className={`absolute top-2 left-0 size-[15px] ${tone}`}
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
          } ${onPress === undefined ? "" : "group-hover/name:text-link-hover group-hover/name:underline"}`}
          {...authorText}
        >
          {task.label}
        </span>
        {date === undefined && agents === 0 ? null : (
          <span className={quiet ? QUIET_FACTS : FACTS} {...pageChrome}>
            {date === undefined ? null : (
              <span className={late === undefined ? undefined : "text-page-failed"}>{date}</span>
            )}
            {date !== undefined && agents > 0 ? " · " : null}
            {agents === 0 ? null : TIMELINE_WORDS.agent_count(agents)}
          </span>
        )}
        {waits === undefined ? null : (
          <span className={quiet ? QUIET_FACTS : FACTS} data-timeline-waits="" {...pageChrome}>
            {TIMELINE_WORDS.waits_for(waits.title, waits.more)}
          </span>
        )}
        <Hours quiet={quiet} task={task} used={used} />
        {back === 0 ? null : (
          <span
            className={`text-xs ${state === "done" || frame.closed ? "text-page-muted" : "text-page-waiting-text"}`}
            data-timeline-sign=""
            {...pageChrome}
          >
            {TIMELINE_WORDS.sent_back(back)}
          </span>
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
            className="top-[17.5px] h-px bg-page-quiet max-[761px]:top-[8.5px]"
            name={TIMELINE_WORDS.no_step}
            style={spanStyle(axis, idle)}
          />
        )}
        {runs.map(({ run, span }, index) => {
          const failed = run.result === "failed" && (run.role === "test" || run.role === "review");
          return (
            <RunMark
              key={`${run.role} ${run.attempt} ${run.session_id} ${span.from}`}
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
            className={`top-[13px] h-2.5 border max-[761px]:top-1 ${pageGanttPlanned}`}
            name={TIMELINE_WORDS.still_expected(hoursWords(planned.to - planned.from))}
            style={spanStyle(axis, planned)}
          />
        )}
        {late === undefined || done !== undefined ? null : (
          <Mark
            className={`top-[13px] h-2.5 max-[761px]:top-1 ${PAST_DUE_LOOK}`}
            name={TIMELINE_WORDS.past_due(hoursWords(late.to - late.from))}
            style={spanStyle(axis, late)}
          />
        )}
        <OutputMarks frame={frame} line="second" outputs={task.outputs} tabbable={false} />
      </div>
    </div>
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
        className={`${TRACK} h-[52px] max-[761px]:h-10`}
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
                  bottom: `${(44 * bottom) / most}px`,
                  height: `${(44 * amount) / most}px`,
                  minWidth: undefined,
                  width: `calc(${style.width} + 0.5px)`,
                }}
              />,
            ];
          });
        })}
      </div>
    </div>
  );
}

export function OutputsRow({
  frame,
  outputs,
}: {
  frame: Frame;
  outputs: readonly TimelineOutput[];
}): ReactNode {
  return (
    <div className={ROW} data-timeline-outputs="">
      <div className={`${NAME} pl-0 font-semibold`} {...pageChrome}>
        {TIMELINE_WORDS.outputs}
        <OutputLinks frame={frame} outputs={outputs} tabbable />
      </div>
      <div className={`${TRACK} min-h-10 max-[761px]:min-h-[26px]`}>
        <Lines frame={frame} />
        <OutputMarks frame={frame} line="first" outputs={outputs} tabbable />
      </div>
    </div>
  );
}
