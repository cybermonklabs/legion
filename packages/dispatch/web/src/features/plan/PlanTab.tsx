import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  lazy,
  type ReactNode,
  Suspense,
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { Link, useLocation, useNavigate } from "react-router-dom";

import { heldIssueQuery, issueTimelineQuery } from "../../api/queries";
import type {
  Artifact,
  IssueDetails,
  ReferenceTarget,
  StepRecord,
  TimelineTask,
} from "../../api/types";
import { EmptyState } from "../../components/EmptyState";
import { LoadingSkeleton } from "../../components/LoadingSkeleton";
import { textMutedOnCanvas } from "../../theme/classes";
import { card, dangerText, textMutedOnSurface } from "../../theme/shell-classes";
import { ReplacingUploadNote } from "../artifacts/ArtifactUpload";
import { ApprovalChip } from "../doc/ApprovalChip";
import { theReaderIsScrolling, watchTheReadersScroll } from "../doc/readers-scroll";
import { keptConversationSwitch } from "../issue/conversation-switch";
import { EMPTY_STATE_LINES, PLAN_WORDS } from "../issue-page/page-words";
import type { RoleDocumentTabProps } from "../issue-page/role-document-tab";
import { plainHeadlineText } from "../refs/markdown-engine";
import { buildIssuePath } from "../refs/page-routes";
import { postDeletion } from "../refs/post-marks";
import { BlockReferences } from "../refs/ReferencedBy";
import { ReferenceLink } from "../refs/ReferenceLink";
import { useReferenceHeadline, useReferenceLabel } from "../refs/reference-target";
import { parseNodeReference } from "../refs/routes";
import {
  StepHistory,
  StepReadNotice,
  TaskSection,
  taskNeedsLine,
  useStepRecords,
} from "../steps/StepsTab";
import { stepVariant } from "../steps/steps-model";
import { useChartPlaceHeld, useTextStaysUnder } from "./chart-above-text";
import { ownDocumentRefs, showsWork } from "./own-documents";
import type { PlanEntry } from "./plan-order";
import { newestRun, planRuns } from "./plan-runs";
import { type PlanSteps, usePlanSteps } from "./plan-steps";
import { type PlanTask, planTaskKey } from "./plan-tasks";
import { estimateWords } from "./task-size";

const Timeline = lazy(() =>
  import("../issue-page/timeline/Timeline").then((module) => ({ default: module.Timeline }))
);

function BlockLink({
  reference,
  target,
}: {
  reference: string;
  target: ReferenceTarget | undefined;
}): ReactNode {
  const route = parseNodeReference(reference);
  const pinned = route !== undefined && "block" in route && route.block?.pin !== undefined;
  const present = target?.gone ? undefined : target;
  const headline = useReferenceHeadline(
    route,
    pinned ? target?.pin?.text_tree : present?.text_tree,
    pinned ? target?.pin?.text : present?.name
  );
  const { text } = useReferenceLabel(
    route,
    {
      cited: undefined,
      deleted: postDeletion(target),
      edited: target?.edited_at ?? null,
      missing: target?.gone ?? false,
      refused: false,
      title: plainHeadlineText(headline),
    },
    true
  );
  return <ReferenceLink label={text} reference={reference} />;
}

function Pointers({
  label,
  references,
  targets,
  testId,
}: {
  label: string;
  references: readonly string[];
  targets: ReadonlyMap<string, ReferenceTarget>;
  testId: string;
}): ReactNode {
  return (
    <div className="flex flex-wrap items-baseline gap-x-2 gap-y-1" data-testid={testId}>
      <span className={`text-xs font-medium ${textMutedOnSurface}`}>{label}</span>
      {references.length === 0 ? (
        <span className={`text-sm ${textMutedOnSurface}`}>none</span>
      ) : (
        references.map((reference) => (
          <BlockLink key={reference} reference={reference} target={targets.get(reference)} />
        ))
      )}
    </div>
  );
}

type RunAddress = { arrival: string; readerMoved: boolean };

function RunDisclosure({
  addressPosition,
  addressReplaced = false,
  addressedTask,
  children,
  label,
  placement,
  onOpen,
}: {
  addressPosition?: RunAddress | undefined;
  addressReplaced?: boolean;
  addressedTask?: string | undefined;
  children: ReactNode;
  label: string;
  placement: "loading" | "before-text" | "ready";
  onOpen: () => void;
}): ReactNode {
  const disclosure = useRef<HTMLDetailsElement>(null);
  const placed = useRef<{
    addressPosition: RunAddress | undefined;
    readerMoved: boolean;
  } | null>(null);
  const [openedBy, setOpenedBy] = useState<"address" | "reader" | null>(null);
  const expanded = openedBy !== null && !(openedBy === "address" && addressReplaced);
  useEffect(() => {
    if (addressReplaced) setOpenedBy((source) => (source === "address" ? null : source));
  }, [addressReplaced]);
  useEffect(() => {
    if (addressPosition === undefined) return;
    setOpenedBy((source) => source ?? "address");
  }, [addressPosition]);
  useLayoutEffect(() => {
    const previous = placed.current;
    const container = disclosure.current;
    if (!expanded || container === null) {
      placed.current = null;
      return;
    }
    if (openedBy === "address" && addressPosition === undefined) return;
    const landing =
      addressedTask === undefined
        ? container
        : [...container.querySelectorAll<HTMLElement>("[data-step-task]")].find(
            (section) => section.dataset.stepTask === addressedTask
          );
    if (landing === undefined) return;
    const position = {
      addressPosition,
      readerMoved:
        addressPosition === undefined &&
        (previous?.addressPosition !== undefined || previous?.readerMoved === true),
    };
    placed.current = position;
    if (position.readerMoved || addressPosition?.readerMoved) return;
    if (addressPosition !== undefined && theReaderIsScrolling()) {
      addressPosition.readerMoved = true;
      return;
    }
    if (placement !== "loading" || (addressPosition !== undefined && addressedTask === undefined)) {
      landing.scrollIntoView?.({ block: "start" });
    }
    if (placement === "ready" || addressPosition !== undefined) return;
    const readerMoved = (scrolled: boolean) => {
      position.readerMoved ||= scrolled;
    };
    const stop = watchTheReadersScroll(readerMoved);
    return () => {
      readerMoved(theReaderIsScrolling());
      stop();
    };
  }, [addressPosition, addressedTask, expanded, openedBy, placement]);
  return (
    <details
      // biome-ignore lint/plugin/literal-style: INFRA-8370: room for the lines above the steps, such as the task's name, when the page lands here
      className="min-w-0 scroll-mt-20 space-y-2"
      open={expanded}
      onToggle={({ currentTarget }) => {
        if (currentTarget.open) {
          setOpenedBy((source) => source ?? (addressPosition === undefined ? "reader" : "address"));
          onOpen();
        } else {
          setOpenedBy(null);
        }
      }}
      ref={disclosure}
    >
      <summary className="w-fit cursor-pointer text-sm font-medium">{label}</summary>
      {expanded ? children : null}
    </details>
  );
}

function Task({
  children,
  recordedNeeds,
  task,
  targets,
}: {
  children?: ReactNode;
  recordedNeeds: boolean;
  task: PlanTask;
  targets: ReadonlyMap<string, ReferenceTarget>;
}): ReactNode {
  return (
    <li
      className={`space-y-2 rounded-lg p-3 ${card}`}
      data-plan-task={planTaskKey(task)}
      data-testid="plan-task"
    >
      <div className="flex flex-wrap items-baseline gap-x-2">
        {task.child === undefined ? null : (
          <Link
            className={`dispatch-inline-link text-xs font-medium ${textMutedOnSurface}`}
            data-testid="plan-task-child"
            to={buildIssuePath({ key: task.child, kind: "plan" })}
          >
            {task.child}
          </Link>
        )}
        <BlockLink reference={task.reference} target={targets.get(task.reference)} />
        <span className={`text-xs ${textMutedOnSurface}`} data-testid="plan-task-size">
          {task.size === undefined ? PLAN_WORDS.no_estimate : estimateWords(task.size)}
        </span>
      </div>
      <Pointers
        label="Serves"
        references={task.serves}
        targets={targets}
        testId="plan-task-serves"
      />
      {task.needs.length > 0 || !recordedNeeds ? (
        <Pointers
          label="Needs"
          references={task.needs}
          targets={targets}
          testId="plan-task-needs"
        />
      ) : null}
      <BlockReferences reference={task.reference} />
      {children}
    </li>
  );
}

function OrderedSteps({
  children,
  entries,
  kept,
  recordedNeeds,
  targets,
}: {
  children: (task: PlanTask) => ReactNode;
  entries: readonly PlanEntry<PlanTask>[];
  kept: ReadonlySet<string> | undefined;
  recordedNeeds: (task: PlanTask) => boolean;
  targets: ReadonlyMap<string, ReferenceTarget>;
}): ReactNode {
  const card = (task: PlanTask): ReactNode => {
    const key = planTaskKey(task);
    if (kept !== undefined && !kept.has(key)) return null;
    if (task.child !== undefined) {
      return <Task key={key} recordedNeeds={false} task={task} targets={targets} />;
    }
    return (
      <Task key={key} recordedNeeds={recordedNeeds(task)} task={task} targets={targets}>
        {children(task)}
      </Task>
    );
  };
  return (
    <ul aria-label="Plan tasks" className="space-y-3" data-testid="plan-tasks">
      {entries.map((entry) => {
        if (entry.kind === "row") return card(entry.row);
        const shown = entry.rows.filter(
          (task) => kept === undefined || kept.has(planTaskKey(task))
        );
        if (shown.length === 0) return null;
        const key = entry.rows.map((task) => planTaskKey(task)).join(" ");
        return [
          <li
            className={`flex flex-wrap items-baseline gap-x-2 text-sm ${textMutedOnCanvas}`}
            data-plan-cycle={key}
            key={`cycle ${key}`}
          >
            <span>{PLAN_WORDS.cycle}</span>
            {shown.map((task) => (
              <BlockLink
                key={planTaskKey(task)}
                reference={task.reference}
                target={targets.get(task.reference)}
              />
            ))}
          </li>,
          ...shown.map(card),
        ];
      })}
    </ul>
  );
}

interface PlanChartState {
  readonly box: (element: HTMLDivElement | null) => void;
  readonly pending: boolean;
  readonly shown: boolean;
}

function usePlanChart(issueKey: string, artifact: Artifact | undefined): PlanChartState {
  const client = useQueryClient();
  const timeline = useQuery(issueTimelineQuery(issueKey));
  const issue = client.getQueryData<IssueDetails>(heldIssueQuery(client, issueKey).queryKey);
  const own = useMemo(() => ownDocumentRefs(issue, artifact), [artifact, issue]);
  // A failed read with no data is pending again while it is read anew. Were the chart to go then,
  // its own read would mount again, read again and fail again, without end.
  const failed = timeline.data === undefined && (timeline.isError || timeline.errorUpdateCount > 0);
  const shown = timeline.data === undefined ? failed : showsWork(timeline.data, own);
  const [drawn, setDrawn] = useState(false);
  const box = useCallback((element: HTMLDivElement | null) => {
    if (element !== null) setDrawn(true);
  }, []);
  const pending = shown ? !drawn : timeline.data === undefined && !failed;
  return { box, pending, shown };
}

function ChartPlace({ children, held }: { children: ReactNode; held: boolean }): ReactNode {
  const place = useRef<HTMLDivElement>(null);
  const [reach, setReach] = useState<number>();
  // 60vh alone leaves the text in the first screen when the place starts low in it.
  useLayoutEffect(() => {
    const box = place.current;
    if (held && box !== null) {
      setReach(Math.max(0, window.innerHeight - box.getBoundingClientRect().top));
    }
  }, [held]);
  return (
    <div
      className={held ? "min-h-[60vh]" : undefined}
      data-testid={held ? "plan-timeline-place" : undefined}
      ref={place}
      style={held && reach !== undefined ? { minHeight: `max(60vh, ${reach}px)` } : undefined}
    >
      {held ? <LoadingSkeleton label="Timeline loading" /> : null}
      {children}
    </div>
  );
}

function PlanChart({
  box,
  issueKey,
  onOpenStep,
  steps,
}: {
  box: PlanChartState["box"];
  issueKey: string;
  onOpenStep: ((stepId: string) => void) | undefined;
  steps: PlanSteps;
}): ReactNode {
  const { kept, order } = steps;
  const navigate = useNavigate();
  const { search } = useLocation();
  const openRow = (row: TimelineTask): void => {
    if (onOpenStep !== undefined && order.includes(row.key)) {
      onOpenStep(row.key);
      return;
    }
    const address = new URLSearchParams(keptConversationSwitch(search));
    address.set("task", row.key);
    navigate(`${buildIssuePath({ key: issueKey, kind: "plan" })}?${address}`);
  };
  return (
    <Suspense fallback={null}>
      <div data-testid="plan-timeline" ref={box}>
        <Timeline
          issueKey={issueKey}
          onEnterRow={openRow}
          onPressRow={openRow}
          only={kept}
          order={order}
          pageKeys={false}
        />
      </div>
    </Suspense>
  );
}

function Tasks({
  active,
  addressed,
  addressPosition,
  artifact,
  chart,
  issueKey,
  documentPending = false,
  legacy,
  markEmpty,
  steps,
}: {
  active: boolean;
  addressed: string | undefined;
  addressPosition: RunAddress | undefined;
  artifact: Artifact | undefined;
  chart: PlanChartState;
  issueKey: string;
  documentPending?: boolean;
  legacy: boolean;
  markEmpty: boolean;
  steps: PlanSteps;
}): ReactNode {
  const [runsRequested, setRunsRequested] = useState(legacy || addressed !== undefined);
  const query = useStepRecords(
    issueKey,
    active && (runsRequested || legacy || addressed !== undefined)
  );
  const receiveRuns = () => setRunsRequested(true);
  const { all, entries, kept, own: tasks, targets } = steps;

  const [legacyTarget, setLegacyTarget] = useState<{
    arrival: string;
    run: StepRecord | undefined;
  }>();
  const legacyArrival = legacy && addressed === undefined ? addressPosition?.arrival : undefined;
  if (
    legacyArrival !== undefined &&
    legacyTarget?.arrival !== legacyArrival &&
    query.data !== undefined
  ) {
    setLegacyTarget({ arrival: legacyArrival, run: newestRun(query.data) });
  }
  const bare = legacyTarget?.arrival === legacyArrival ? legacyTarget : undefined;
  const addressedRun = bare?.run;
  const target =
    addressed ?? (bare === undefined ? undefined : (addressedRun?.task ?? tasks[0]?.id));
  const { cardRuns, otherTasks } = useMemo(
    () => planRuns(query.data, artifact, new Set(tasks.map((task) => task.id))),
    [artifact, query.data, tasks]
  );
  const targetRows = target === undefined ? undefined : cardRuns.get(target)?.rows;
  const targetInHistory =
    addressed !== undefined
      ? (targetRows?.length ?? 0) === 0
      : addressedRun !== undefined && !targetRows?.some((row) => row.id === addressedRun.id);
  const loadingCards = steps.loading;
  const otherTarget =
    active &&
    !loadingCards &&
    target !== undefined &&
    targetInHistory &&
    otherTasks.some((task) => task.task === target)
      ? target
      : undefined;
  const unmatchedTargetFailed =
    target !== undefined && query.isError && !tasks.some((task) => task.id === target);
  const otherAddressed =
    otherTarget !== undefined ||
    (active &&
      !loadingCards &&
      (unmatchedTargetFailed ||
        (legacy && (artifact === undefined || (query.data !== undefined && tasks.length === 0)))));
  const notice = <StepReadNotice issueKey={issueKey} query={query} />;
  const awaitingTarget =
    legacy && artifact !== undefined && target === undefined && query.data === undefined;
  const disclosureNotice = awaitingTarget ? null : notice;
  const loadingRuns = query.data === undefined && !query.isError;

  // The editor and the chart above the cards can gain their height after the runs arrive.
  const placement = (addressed: boolean) =>
    loadingRuns
      ? "loading"
      : addressed && (documentPending || chart.pending || steps.pending)
        ? "before-text"
        : "ready";
  const variant = query.data === undefined ? null : stepVariant(query.data);
  const other = (
    <RunDisclosure
      addressPosition={otherAddressed ? addressPosition : undefined}
      addressReplaced={active && targetRows !== undefined && !otherAddressed}
      addressedTask={otherTarget}
      label="Other task runs"
      onOpen={receiveRuns}
      placement={placement(otherAddressed)}
    >
      {disclosureNotice}
      {query.data === undefined ? null : (
        <StepHistory hasPlan={artifact !== undefined} tasks={otherTasks} />
      )}
    </RunDisclosure>
  );
  let cards: ReactNode = null;
  if (loadingCards) {
    cards = (
      <p className={textMutedOnCanvas} data-testid="plan-loading">
        Loading tasks…
      </p>
    );
  } else if (steps.failed) {
    cards = (
      <p className={dangerText} data-testid="plan-error">
        Could not load the plan's tasks.
      </p>
    );
  } else if (all.length === 0) {
    cards =
      artifact === undefined || steps.pending ? null : (
        <div data-testid="plan-no-tasks">
          <EmptyState
            elementTiming={markEmpty ? "issue-panel-empty" : undefined}
            key={markEmpty ? "marked" : "unmarked"}
            label="Plan tasks empty state"
            message="This plan marks no tasks."
          />
        </div>
      );
  } else if (kept !== undefined && kept.size === 0) {
    cards = (
      <p className={`text-sm ${textMutedOnCanvas}`} data-testid="plan-no-match">
        {EMPTY_STATE_LINES.no_match}
      </p>
    );
  } else {
    cards = (
      <OrderedSteps
        entries={entries}
        kept={kept}
        recordedNeeds={(task) => {
          const runs = cardRuns.get(task.id);
          return runs !== undefined && taskNeedsLine(runs) !== null;
        }}
        targets={targets}
      >
        {(task) => {
          const runs = cardRuns.get(task.id);
          const cardAddressed = active && target === task.id && otherTarget === undefined;
          return (
            <RunDisclosure
              addressPosition={cardAddressed ? addressPosition : undefined}
              addressReplaced={otherTarget === task.id}
              label="Steps and runs"
              onOpen={receiveRuns}
              placement={placement(cardAddressed)}
            >
              {disclosureNotice}
              {query.data === undefined ? null : (
                <TaskSection task={runs ?? { needs: null, planned: [], rows: [], task: task.id }} />
              )}
            </RunDisclosure>
          );
        }}
      </OrderedSteps>
    );
  }

  return (
    <>
      {variant === null ? null : <p className={`text-sm ${textMutedOnCanvas}`}>{variant}</p>}
      {awaitingTarget ? notice : null}
      {cards}
      {other}
    </>
  );
}

function ChartAbove({
  chart,
  held,
  issueKey,
  onOpenStep,
  placed,
  steps,
}: {
  chart: PlanChartState;
  held: boolean;
  issueKey: string;
  onOpenStep: ((stepId: string) => void) | undefined;
  placed: (box: HTMLDivElement | null) => void;
  steps: PlanSteps;
}): ReactNode {
  const drawn = chart.shown || held;
  return (
    <div className="mb-4" hidden={!drawn} ref={placed}>
      {drawn ? (
        <ChartPlace held={held}>
          <PlanChart box={chart.box} issueKey={issueKey} onOpenStep={onOpenStep} steps={steps} />
        </ChartPlace>
      ) : null}
    </div>
  );
}

export function PlanTab({
  active = true,
  artifact,
  children,
  documentHasWords,
  issueKey,
  onOpenStep,
}: RoleDocumentTabProps): ReactNode {
  const { hash, key, pathname, search } = useLocation();
  const legacy = pathname.endsWith("/steps");
  const addressed = new URLSearchParams(search).get("task") || undefined;
  const saved = active && (legacy || addressed !== undefined);
  const addressPosition = useMemo<RunAddress | undefined>(
    () => (saved ? { arrival: key, readerMoved: false } : undefined),
    [key, saved]
  );
  const [chartAbove, setChartAbove] = useState<HTMLDivElement | null>(null);
  const held = useChartPlaceHeld(issueKey, artifact);
  useTextStaysUnder(
    chartAbove,
    active && hash.startsWith("#b-") ? `${key}${hash}` : undefined,
    artifact === undefined || documentHasWords !== undefined
  );
  useLayoutEffect(() => {
    if (addressPosition === undefined) return;
    return watchTheReadersScroll(() => {
      addressPosition.readerMoved = true;
    });
  }, [addressPosition]);
  const chart = usePlanChart(issueKey, artifact);
  const steps = usePlanSteps(issueKey, artifact, active);
  const above = (
    <ChartAbove
      chart={chart}
      issueKey={issueKey}
      onOpenStep={onOpenStep}
      held={held}
      placed={setChartAbove}
      steps={steps}
    />
  );
  if (artifact === undefined) {
    return (
      <div data-testid="plan-empty">
        {above}
        <EmptyState
          elementTiming="issue-panel-empty"
          label="Plan empty state"
          message={`${issueKey} has no plan document. Make one with:`}
        >
          <code>{`dispatch artifact --issue ${issueKey} --name plan.md`}</code>
          <ReplacingUploadNote />
        </EmptyState>
        <Tasks
          active={active}
          addressed={addressed}
          addressPosition={addressPosition}
          artifact={artifact}
          chart={chart}
          issueKey={issueKey}
          legacy={legacy}
          markEmpty={false}
          steps={steps}
        />
      </div>
    );
  }

  return (
    <section className="space-y-4" data-testid="plan-tab">
      {above}
      <div className="space-y-4">
        <Tasks
          active={active}
          addressed={addressed}
          addressPosition={addressPosition}
          artifact={artifact}
          chart={chart}
          documentPending={documentHasWords === undefined}
          issueKey={issueKey}
          legacy={legacy}
          markEmpty={documentHasWords === false}
          steps={steps}
        />
        <div className="flex flex-wrap items-center gap-2" data-testid="plan-approval">
          <ApprovalChip artifact={artifact} />
        </div>
        {children}
      </div>
    </section>
  );
}
