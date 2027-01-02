import { isRequirementNodeAddress } from "@legion/contracts/dispatch-block-ref";
import { type UseQueryResult, useQuery } from "@tanstack/react-query";
import {
  type ReactNode,
  type RefObject,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { Link, useLocation, useNavigate } from "react-router-dom";

import { roleDocument } from "../../api/issue-cache";
import { issueStepsQuery } from "../../api/queries";
import type { IssueDetails, IssueSteps, ReferenceTarget } from "../../api/types";
import { LoadingLine } from "../../components/LoadingLine";
import { QueryError } from "../../components/QueryError";
import { estimateWords } from "../../lib/estimate";
import { planOrder } from "../../lib/plan-order";
import { pageHairBorder, textMutedOnCanvas } from "../../theme/classes";
import { pageMutedText, pressClearance } from "../../theme/shell-classes";
import { PageButton } from "../issue-page/PageButton";
import { authorText, pageChrome } from "../issue-page/page-structure";
import {
  ANSWER_LINES,
  EMPTY_STATE_LINES,
  PLAN_WORDS,
  PRESET_NAMES,
  STATE_LINES,
} from "../issue-page/page-words";
import { landOnRow } from "../issue-page/plan-filter/chart-landing";
import { GanttChart, type GanttChartProps } from "../issue-page/plan-filter/GanttChart";
import { useMinute } from "../issue-page/plan-filter/gantt-clock";
import {
  DEFAULT_TASK,
  type PlanTaskReads,
  planTaskRows,
} from "../issue-page/plan-filter/gantt-rows";
import { type GanttEntry, type GanttRow, planChart } from "../issue-page/plan-filter/plan-order";
import { useFollowingReaderActs } from "../issue-page/reader-acts";
import { blockNodeId } from "../issue-page/statement-rules";
import { buildIssuePath } from "../refs/page-routes";
import { parseNodeReference, referenceHref } from "../refs/routes";
import { StepReadNotice, TaskSection } from "../steps/StepsTab";
import { useStepsCatchUp } from "../steps/steps-catch-up";
import { type StepTaskRows, stepVariant } from "../steps/steps-model";
import { useBlockWords } from "./block-words";
import { newestRun, planRuns } from "./plan-runs";
import { usePlanSteps } from "./plan-steps";
import { type PlanTask, planTaskKey, taskNeeds } from "./plan-tasks";

type Targets = ReadonlyMap<string, ReferenceTarget>;
type ChartNode = PlanTaskReads["tasks"][number];
type PlanView = "chart" | "steps";

const TASK_BLOCK = /^dispatch:\/\/([^/]+)\/artifact\/([^/#@]+)(?:@[^#]*)?#b-(.+)$/;

const SERVE_LOOK = `min-w-0 rounded-md border px-2 py-px text-xs font-semibold text-page-statement [overflow-wrap:anywhere] ${pageHairBorder}`;

function taskHref(task: Pick<PlanTask, "reference">): string | undefined {
  const parts = TASK_BLOCK.exec(task.reference);
  if (parts === null) return undefined;
  const [, key = "", slug = "", id = ""] = parts;
  return `${buildIssuePath({ key, kind: "artifact", slug })}#b-${id}`;
}

function useTaskWords(task: PlanTask, targets: Targets): string {
  const target = targets.get(task.reference);
  const words = useBlockWords(task.reference, target);
  return task.words ?? (target === undefined ? "" : (words ?? ""));
}

function TaskWords({
  inChart,
  task,
  targets,
}: {
  inChart: boolean;
  task: PlanTask;
  targets: Targets;
}): ReactNode {
  const words = useTaskWords(task, targets);
  const href = taskHref(task);
  if (inChart) return <span {...authorText}>{words}</span>;
  return href === undefined ? (
    <span className="min-w-0 break-words" data-node-words="" {...authorText}>
      {words}
    </span>
  ) : (
    <Link
      className="dispatch-inline-link min-w-0 break-words"
      data-node-words=""
      to={href}
      {...authorText}
    >
      {words}
    </Link>
  );
}

function TaskLink({
  inChart,
  task,
  targets,
}: {
  inChart: boolean;
  task: PlanTask;
  targets: Targets;
}): ReactNode {
  const words = useTaskWords(task, targets);
  const href = taskHref(task);
  return href === undefined ? (
    <span className="min-w-0 break-words" {...authorText}>
      {words}
    </span>
  ) : (
    <Link
      className={`dispatch-inline-link min-w-0 break-words underline decoration-page-hair underline-offset-[3px] ${pageMutedText}`}
      {...(inChart ? { tabIndex: -1 } : {})}
      to={href}
      {...authorText}
    >
      {words}
    </Link>
  );
}

function CycleLine({
  inChart,
  tasks,
  targets,
}: {
  inChart: boolean;
  tasks: readonly PlanTask[];
  targets: Targets;
}): ReactNode {
  return (
    <p
      className={`mb-3 flex min-w-0 flex-wrap items-baseline gap-x-2 text-sm ${pageMutedText}`}
      data-plan-cycle=""
    >
      <span {...pageChrome}>{PLAN_WORDS.cycle}</span>
      {tasks.map((task) => (
        <TaskLink inChart={inChart} key={planTaskKey(task)} task={task} targets={targets} />
      ))}
    </p>
  );
}

function EstimateWords({ minutes }: { minutes: number | undefined }): ReactNode {
  return minutes === undefined ? (
    <span {...pageChrome}>{PLAN_WORDS.no_estimate}</span>
  ) : (
    <span {...authorText}>{estimateWords(minutes)}</span>
  );
}

function Need({
  rowKey,
  task,
  targets,
}: {
  rowKey: string;
  task: PlanTask;
  targets: Targets;
}): ReactNode {
  return (
    <span data-plan-need={rowKey} {...authorText}>
      {useTaskWords(task, targets)}
    </span>
  );
}

function TaskFacts({
  keyOf,
  minutes,
  needs,
  targets,
}: {
  keyOf: (task: PlanTask) => string;
  minutes: number | undefined;
  needs: readonly PlanTask[];
  targets: Targets;
}): ReactNode {
  return (
    <>
      <EstimateWords minutes={minutes} />
      {needs.length === 0 ? null : (
        <>
          <span {...pageChrome}>· {PLAN_WORDS.needs}</span>
          {needs.map((needed) => (
            <Need key={keyOf(needed)} rowKey={keyOf(needed)} task={needed} targets={targets} />
          ))}
        </>
      )}
    </>
  );
}

function Serve({
  inChart,
  reference,
  target,
}: {
  inChart: boolean;
  reference: string;
  target: ReferenceTarget | undefined;
}): ReactNode {
  const words = useBlockWords(reference, target);
  if (target === undefined || words === undefined || words === "") return null;
  const route = parseNodeReference(reference);
  const href = route === undefined ? undefined : referenceHref(route);
  return href === undefined ? (
    <span className={SERVE_LOOK} data-plan-serve="" {...authorText}>
      {words}
    </span>
  ) : (
    <span className={`relative ${SERVE_LOOK}`} data-plan-serve="">
      <Link
        className="dispatch-inline-link after:absolute after:-inset-px after:content-['']"
        {...(inChart ? { tabIndex: -1 } : {})}
        to={href}
        {...authorText}
      >
        {words}
      </Link>
    </span>
  );
}

function TaskServes({
  inChart,
  task,
  targets,
}: {
  inChart: boolean;
  task: PlanTask;
  targets: Targets;
}): ReactNode {
  const seen = new Map<string, number>();
  return task.serves
    .filter((reference) => !isRequirementNodeAddress(reference))
    .map((reference) => {
      const before = seen.get(reference) ?? 0;
      seen.set(reference, before + 1);
      return (
        <Serve
          inChart={inChart}
          key={before === 0 ? reference : `${before} ${reference}`}
          reference={reference}
          target={targets.get(reference)}
        />
      );
    });
}

function RunDetails({
  arrival,
  children,
}: {
  arrival: string | undefined;
  children: ReactNode;
}): ReactNode {
  const [openedBy, setOpenedBy] = useState<"address" | "reader" | null>(
    arrival === undefined ? null : "address"
  );
  useEffect(() => {
    if (arrival !== undefined) setOpenedBy((source) => source ?? "address");
  }, [arrival]);
  const open = openedBy !== null;
  return (
    <details
      className="min-w-0 space-y-2"
      data-plan-runs=""
      onToggle={({ currentTarget }) => {
        if (currentTarget.open) {
          setOpenedBy((source) => source ?? (arrival === undefined ? "reader" : "address"));
        } else {
          setOpenedBy(null);
        }
      }}
      open={open}
    >
      <summary className="w-fit cursor-pointer break-words text-sm font-medium">
        Steps and runs
      </summary>
      {open ? children : null}
    </details>
  );
}

function AddressedRuns({
  acts,
  arrival,
  children,
}: {
  acts: RefObject<AbortController | undefined>;
  arrival: string | undefined;
  children: ReactNode;
}): ReactNode {
  const section = useRef<HTMLDivElement>(null);
  const held = useRef<AbortController | undefined>(undefined);
  useEffect(() => {
    const row = section.current;
    if (arrival === undefined || row === null) return;
    const following = acts.current?.signal;
    if (following?.aborted === true) return;
    const frame = requestAnimationFrame(() => landOnRow(row, held, following));
    return () => {
      cancelAnimationFrame(frame);
      held.current?.abort();
    };
  }, [acts, arrival]);
  return (
    <div className="min-w-0 space-y-4" ref={section} tabIndex={-1}>
      {children}
    </div>
  );
}

function TaskRuns({
  acts,
  arrival,
  issueKey,
  others,
  rows,
  runs,
}: {
  acts: RefObject<AbortController | undefined>;
  arrival: string | undefined;
  issueKey: string;
  others: StepTaskRows | undefined;
  rows: StepTaskRows;
  runs: UseQueryResult<IssueSteps>;
}): ReactNode {
  return (
    <RunDetails arrival={arrival}>
      {runs.data === undefined ? (
        <StepReadNotice issueKey={issueKey} query={runs} />
      ) : (
        <AddressedRuns acts={acts} arrival={arrival}>
          <TaskSection task={rows} />
          {others === undefined ? null : <TaskSection standalone task={others} />}
        </AddressedRuns>
      )}
    </RunDetails>
  );
}

function PlanGantt({
  due,
  entries,
  ...chart
}: Omit<GanttChartProps, "layout"> & {
  readonly due: string | undefined;
  readonly entries: readonly GanttEntry[];
}): ReactNode {
  const now = useMinute();
  const { timeZone } = chart;
  const layout = useMemo(
    () => planChart(entries, { due, now, ticks: 12, timeZone }),
    [due, entries, now, timeZone]
  );
  return <GanttChart {...chart} layout={layout} />;
}

function useRunsRead(issueKey: string, active: boolean): UseQueryResult<IssueSteps> {
  const runs = useQuery({ ...issueStepsQuery(issueKey), enabled: false, retry: false });
  useStepsCatchUp(issueKey, active, "once-if-unread");
  return runs;
}

function fromStepsState(state: unknown): boolean {
  return (
    typeof state === "object" && state !== null && "fromSteps" in state && state.fromSteps === true
  );
}

function emptyRuns(task: string): StepTaskRows {
  return { needs: null, planned: [], rows: [], task };
}

export default function PlanPanel({
  active,
  issue,
}: {
  readonly active: boolean;
  readonly issue: IssueDetails;
}): ReactNode {
  const plan = roleDocument(issue, "plan");
  const steps = usePlanSteps(issue.key, plan, active);
  const runs = useRunsRead(issue.key, active);
  const navigate = useNavigate();
  const acts = useFollowingReaderActs();
  const { hash, key: arrival, pathname, search, state } = useLocation();
  const addressed = new URLSearchParams(search).get("task") || undefined;
  const fromSteps = pathname.endsWith("/steps") || fromStepsState(state);
  const slug = plan?.slug;
  const { all, blocks, kept, own, targets } = steps;

  const keyOf = useMemo(
    () =>
      (task: PlanTask): string =>
        task.child === undefined && slug !== undefined
          ? blockNodeId(slug, task.id)
          : planTaskKey(task),
    [slug]
  );
  const needsOf = useMemo(() => taskNeeds(all), [all]);
  const ownByRow = useMemo(() => new Map(own.map((task) => [keyOf(task), task])), [keyOf, own]);
  const nodes = useMemo(
    () =>
      own.map(
        (task): ChartNode => ({
          alsoUnder: [],
          children: [],
          chips: (needsOf.get(planTaskKey(task)) ?? []).map((needed) => ({
            answered: false,
            gone: false,
            localNeedId: keyOf(needed),
            ref: needed.reference,
          })),
          facts: [],
          gaps: [],
          held: 0,
          id: keyOf(task),
          question: false,
          replaced: false,
          text: task.words ?? targets.get(task.reference)?.name ?? "",
          transcluded: false,
          type: "plan_task",
          waiting: false,
        })
      ),
    [keyOf, needsOf, own, targets]
  );
  const chartEntries = useMemo(
    () =>
      planOrder(
        planTaskRows({ blocks: blocks.data, issue, steps: runs.data, tasks: nodes })
      ) as readonly GanttEntry[],
    [blocks.data, issue, nodes, runs.data]
  );
  const timeZone = useMemo(() => new Intl.DateTimeFormat().resolvedOptions().timeZone, []);

  const ownIds = useMemo(() => new Set(own.map((task) => task.id)), [own]);
  const { cardRuns, otherTasks } = useMemo(
    () => planRuns(runs.data, plan, ownIds),
    [ownIds, plan, runs.data]
  );
  const legionRows = otherTasks.filter((rows) => !ownIds.has(rows.task));
  const otherPlanRuns = new Map(
    otherTasks.flatMap((rows) => (ownIds.has(rows.task) ? [[rows.task, rows] as const] : []))
  );

  const revealedTask = own.find((task) => hash === `#b-${task.id}`);
  const revealed = revealedTask === undefined ? undefined : keyOf(revealedTask);
  const [view, setView] = useState<PlanView>(
    addressed !== undefined || fromSteps ? "steps" : "chart"
  );
  const [seen, setSeen] = useState(arrival);
  if (seen !== arrival) {
    setSeen(arrival);
    if (addressed !== undefined || fromSteps) setView("steps");
    else if (hash.startsWith("#b-")) setView("chart");
  }
  const [taken, setTaken] = useState<string | undefined>(undefined);
  const drawnBefore = useRef(false);
  useLayoutEffect(() => {
    if (!drawnBefore.current) {
      drawnBefore.current = true;
      return;
    }
    setTaken(undefined);
  }, []);
  const landing = revealed !== undefined && revealed !== taken;
  const landingHold = useRef<AbortController | undefined>(undefined);
  useEffect(() => () => landingHold.current?.abort(), []);
  const show = (next: PlanView): void => {
    setTaken(revealed);
    setView(next);
  };

  const newest =
    fromSteps && addressed === undefined && runs.data !== undefined
      ? newestRun(runs.data)?.task
      : undefined;
  const target = addressed ?? newest;
  const arrivalOf = (task: string): string | undefined =>
    task === target && (addressed !== undefined || fromSteps) ? arrival : undefined;

  const keptTask = (task: PlanTask): boolean => kept === undefined || kept.has(planTaskKey(task));
  const draws = (key: string): boolean => {
    const task = ownByRow.get(key);
    return task === undefined ? kept === undefined : keptTask(task);
  };
  const chartDraws = chartEntries.some((entry) =>
    entry.kind === "row" ? draws(entry.row.key) : entry.rows.some((row) => draws(row.key))
  );
  const orderedTasks = steps.entries.flatMap((entry) =>
    entry.kind === "row" ? [entry.row] : entry.rows
  );
  const listed = orderedTasks.filter(keptTask);
  const cycles = steps.entries.flatMap((entry) => {
    if (entry.kind === "row") return [];
    const shown = entry.rows.filter(keptTask);
    return shown.length === 0 ? [] : [shown];
  });
  const shownLegion = kept === undefined ? legionRows : [];

  const blocksHeld = plan === undefined || blocks.data !== undefined;
  const waiting = !blocksHeld || steps.pending;
  const hasRows = all.length > 0 || chartEntries.length > 0;
  const runsAnswered = runs.data !== undefined || runs.isError;
  const empty = !waiting && !hasRows && runsAnswered;
  const runsAgain = runs.isFetching && runs.data !== undefined;
  const drawsViews = !waiting && hasRows;

  const enterRow = (key: string): void => {
    const task = ownByRow.get(key);
    const href = task === undefined ? undefined : taskHref(task);
    if (href !== undefined) navigate(href);
  };
  const rowMarks = (key: string): Readonly<Record<string, string>> => ({
    "data-node-id": key,
    "data-node-row": "",
    ...(ownByRow.has(key) ? { "data-node-type": "plan_task" } : {}),
  });
  const chartPart: GanttChartProps["children"] = (part) => {
    if (part.kind === "cycle") {
      return (
        <CycleLine
          inChart
          tasks={part.rows.flatMap((row) => ownByRow.get(row.key) ?? [])}
          targets={targets}
        />
      );
    }
    const task = ownByRow.get(part.row.key);
    switch (part.kind) {
      case "facts":
        return task === undefined ? (
          <EstimateWords minutes={part.row.estimate} />
        ) : (
          <TaskFacts
            keyOf={keyOf}
            minutes={part.row.estimate}
            needs={needsOf.get(planTaskKey(task)) ?? []}
            targets={targets}
          />
        );
      case "label":
        return task === undefined ? (
          <LegionLabel row={part.row} />
        ) : (
          <TaskWords inChart task={task} targets={targets} />
        );
      case "third":
        return task === undefined ? null : <TaskServes inChart task={task} targets={targets} />;
      default:
        return part satisfies never;
    }
  };

  const noMatch = (
    <p className={`py-1 text-sm ${textMutedOnCanvas}`} {...pageChrome}>
      {EMPTY_STATE_LINES.no_match}
    </p>
  );
  const chartView = chartDraws ? (
    <>
      <PlanGantt
        draws={draws}
        due={issue.due_date ?? undefined}
        entries={chartEntries}
        heading={PLAN_WORDS.steps}
        holdsEscape={false}
        land={landing ? revealed : undefined}
        onEnterRow={enterRow}
        onFocusRow={() => {}}
        onLand={(row, key) => {
          setTaken(key);
          landOnRow(row, landingHold, acts.current?.signal);
        }}
        reveal={revealed}
        rowMarks={rowMarks}
        thirdHeading={PLAN_WORDS.serves}
        timeZone={timeZone}
      >
        {chartPart}
      </PlanGantt>
      {runsAgain ? (
        <LoadingLine className="mt-2 text-sm" {...pageChrome}>
          {ANSWER_LINES.steps_loading}
        </LoadingLine>
      ) : null}
    </>
  ) : (
    noMatch
  );
  const variant = runs.data === undefined ? null : stepVariant(runs.data);
  const stepsView =
    listed.length === 0 && shownLegion.length === 0 ? (
      noMatch
    ) : (
      <>
        {variant === null ? null : (
          <p className={`mb-3 text-sm ${textMutedOnCanvas}`} data-step-variant="">
            {variant}
          </p>
        )}
        {cycles.map((tasks) => (
          <CycleLine
            inChart={false}
            key={tasks.map(planTaskKey).join(" ")}
            tasks={tasks}
            targets={targets}
          />
        ))}
        <ol className="flex min-w-0 flex-col gap-4" data-plan-steps="">
          {listed.map((task) => (
            <StepRow
              acts={acts}
              arrival={task.child === undefined ? arrivalOf(task.id) : undefined}
              issueKey={issue.key}
              key={planTaskKey(task)}
              keyOf={keyOf}
              needs={needsOf.get(planTaskKey(task)) ?? []}
              others={otherPlanRuns.get(task.id)}
              rows={cardRuns.get(task.id)}
              runs={runs}
              task={task}
              targets={targets}
            />
          ))}
          {shownLegion.map((rows) => (
            <li className="min-w-0 space-y-1" data-plan-run-task={rows.task} key={rows.task}>
              <p className="min-w-0 break-words text-sm">
                <LegionLabel row={{ key: rows.task, label: rows.task }} />
              </p>
              <TaskRuns
                acts={acts}
                arrival={arrivalOf(rows.task)}
                issueKey={issue.key}
                others={undefined}
                rows={rows}
                runs={runs}
              />
            </li>
          ))}
        </ol>
      </>
    );

  return (
    <div
      aria-busy={waiting || runsAgain || undefined}
      className="mt-3 flex w-full min-w-0 flex-col"
      data-plan-body=""
    >
      {plan !== undefined && blocks.failed ? (
        <div className="mb-2.5" data-plan-unreadable="plan">
          <QueryError
            failure={blocks.errorUpdateCount}
            message={STATE_LINES.plan_unreadable}
            onRetry={blocks.retry}
            retrying={blocks.fetching}
          />
        </div>
      ) : null}
      {empty ? (
        <p className={`py-1 text-sm ${textMutedOnCanvas}`} {...pageChrome}>
          {EMPTY_STATE_LINES.plan}
        </p>
      ) : null}
      {drawsViews ? (
        <>
          {/* biome-ignore lint/a11y/useSemanticElements: two toggles of one control; a fieldset would draw a frame the picture has none of. */}
          <div
            aria-label={PRESET_NAMES.plan}
            className={`mb-3 flex min-w-0 flex-wrap gap-2 ${pressClearance}`}
            data-plan-switch=""
            role="group"
          >
            <PageButton
              aria-pressed={view === "chart"}
              data-plan-view="chart"
              onClick={() => show("chart")}
              variant={view === "chart" ? "primary" : "secondary"}
            >
              {PLAN_WORDS.chart}
            </PageButton>
            <PageButton
              aria-pressed={view === "steps"}
              data-plan-view="steps"
              onClick={() => show("steps")}
              variant={view === "steps" ? "primary" : "secondary"}
            >
              {PLAN_WORDS.tasks}
            </PageButton>
          </div>
          {view === "chart" ? chartView : stepsView}
        </>
      ) : null}
    </div>
  );
}

function LegionLabel({ row }: { row: Pick<GanttRow, "key" | "label"> }): ReactNode {
  return row.key === DEFAULT_TASK ? (
    <span {...pageChrome}>{PLAN_WORDS.legion_run}</span>
  ) : (
    <span {...authorText}>{row.label}</span>
  );
}

function StepRow({
  acts,
  arrival,
  issueKey,
  keyOf,
  needs,
  others,
  rows,
  runs,
  task,
  targets,
}: {
  acts: RefObject<AbortController | undefined>;
  arrival: string | undefined;
  issueKey: string;
  keyOf: (task: PlanTask) => string;
  needs: readonly PlanTask[];
  others: StepTaskRows | undefined;
  rows: StepTaskRows | undefined;
  runs: UseQueryResult<IssueSteps>;
  task: PlanTask;
  targets: Targets;
}): ReactNode {
  return (
    <li className="min-w-0 space-y-1" data-plan-task={planTaskKey(task)}>
      <p className="flex min-w-0 flex-wrap items-baseline gap-x-2 text-sm">
        {task.child === undefined ? null : (
          <Link
            className={`dispatch-inline-link text-xs font-medium ${pageMutedText}`}
            data-testid="plan-task-child"
            to={buildIssuePath({ key: task.child, kind: "plan" })}
          >
            {task.child}
          </Link>
        )}
        <TaskWords inChart={false} task={task} targets={targets} />
      </p>
      <p
        className={`flex min-w-0 flex-wrap items-baseline gap-x-2 text-sm ${pageMutedText}`}
        data-plan-facts=""
      >
        <TaskFacts keyOf={keyOf} minutes={task.size} needs={needs} targets={targets} />
      </p>
      {task.serves.length === 0 ? null : (
        <p className="flex min-w-0 flex-wrap gap-2">
          <TaskServes inChart={false} task={task} targets={targets} />
        </p>
      )}
      {task.child === undefined ? (
        <TaskRuns
          acts={acts}
          arrival={arrival}
          issueKey={issueKey}
          others={others}
          rows={rows === undefined ? emptyRuns(task.id) : { ...rows, runsInHistory: false }}
          runs={runs}
        />
      ) : null}
    </li>
  );
}
