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
import { useLocation, useNavigate } from "react-router-dom";

import { artifactBlocksQuery, heldIssueQuery, issueTimelineQuery } from "../../api/queries";
import type {
  Artifact,
  IssueDetails,
  IssueTimeline,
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
import type { RoleDocumentTabProps } from "../issue-page/role-document-tab";
import { plainHeadlineText } from "../refs/markdown-engine";
import { buildIssuePath } from "../refs/page-routes";
import { postDeletion } from "../refs/post-marks";
import { BlockReferences } from "../refs/ReferencedBy";
import { ReferenceLink } from "../refs/ReferenceLink";
import { EVENT_FRESH, useReferenceHeadline, useReferenceLabel } from "../refs/reference-target";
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
import { ownDocumentRefs } from "./own-documents";
import { newestRun, planRuns } from "./plan-runs";
import { type PlanTask, planTaskNamesQuery, planTasks } from "./plan-tasks";

const Timeline = lazy(() =>
  import("../issue-page/timeline/Timeline").then((module) => ({ default: module.Timeline }))
);

function showsWork(read: IssueTimeline, own: ReadonlySet<string>): boolean {
  return (
    read.tasks.length > 0 ||
    read.outputs.some((output) => output.kind !== "document" || !own.has(output.ref))
  );
}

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
  children: ReactNode;
  recordedNeeds: boolean;
  task: PlanTask;
  targets: ReadonlyMap<string, ReferenceTarget>;
}): ReactNode {
  return (
    <li
      className={`space-y-2 rounded-lg p-3 ${card}`}
      data-plan-task={task.id}
      data-testid="plan-task"
    >
      <BlockLink reference={task.reference} target={targets.get(task.reference)} />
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
  artifact,
  box,
  issueKey,
  onOpenStep,
}: {
  artifact: Artifact | undefined;
  box: PlanChartState["box"];
  issueKey: string;
  onOpenStep: ((stepId: string) => void) | undefined;
}): ReactNode {
  const blocks = useQuery({
    ...artifactBlocksQuery(artifact?.id ?? ""),
    enabled: artifact !== undefined,
  });
  const data = blocks.isError ? undefined : blocks.data;
  const order = useMemo(() => planTasks(artifact, data).map((task) => task.id), [artifact, data]);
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
}): ReactNode {
  const [runsRequested, setRunsRequested] = useState(legacy || addressed !== undefined);
  const query = useStepRecords(
    issueKey,
    active && (runsRequested || legacy || addressed !== undefined)
  );
  const receiveRuns = () => setRunsRequested(true);
  const blocks = useQuery({
    ...artifactBlocksQuery(artifact?.id ?? ""),
    enabled: artifact !== undefined,
  });
  const data = blocks.isError ? undefined : blocks.data;
  const tasks = useMemo(() => planTasks(artifact, data), [artifact, data]);
  const names = useMemo(() => planTaskNamesQuery(tasks), [tasks]);
  const named = useQuery({ ...names, ...EVENT_FRESH }).data;
  const targets = useMemo(
    () => new Map(named?.targets.map((target) => [target.ref, target])),
    [named]
  );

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
  const loadingCards = artifact !== undefined && blocks.isPending;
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
      : addressed && (documentPending || chart.pending)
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
  } else if (artifact !== undefined && blocks.isError) {
    cards = (
      <p className={dangerText} data-testid="plan-error">
        Could not load the plan's tasks.
      </p>
    );
  } else if (artifact !== undefined && tasks.length === 0) {
    cards = (
      <div data-testid="plan-no-tasks">
        <EmptyState
          elementTiming={markEmpty ? "issue-panel-empty" : undefined}
          key={markEmpty ? "marked" : "unmarked"}
          label="Plan tasks empty state"
          message="This plan marks no tasks."
        />
      </div>
    );
  } else if (tasks.length > 0) {
    cards = (
      <ul aria-label="Plan tasks" className="space-y-3" data-testid="plan-tasks">
        {tasks.map((task) => {
          const runs = cardRuns.get(task.id);
          const cardAddressed = active && target === task.id && otherTarget === undefined;
          return (
            <Task
              key={task.id}
              recordedNeeds={runs !== undefined && taskNeedsLine(runs) !== null}
              task={task}
              targets={targets}
            >
              <RunDisclosure
                addressPosition={cardAddressed ? addressPosition : undefined}
                addressReplaced={otherTarget === task.id}
                label="Steps and runs"
                onOpen={receiveRuns}
                placement={placement(cardAddressed)}
              >
                {disclosureNotice}
                {query.data === undefined ? null : (
                  <TaskSection
                    task={runs ?? { needs: null, planned: [], rows: [], task: task.id }}
                  />
                )}
              </RunDisclosure>
            </Task>
          );
        })}
      </ul>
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
  artifact,
  chart,
  held,
  issueKey,
  onOpenStep,
  placed,
}: {
  artifact: Artifact | undefined;
  chart: PlanChartState;
  held: boolean;
  issueKey: string;
  onOpenStep: ((stepId: string) => void) | undefined;
  placed: (box: HTMLDivElement | null) => void;
}): ReactNode {
  const drawn = chart.shown || held;
  return (
    <div className="mb-4" hidden={!drawn} ref={placed}>
      {drawn ? (
        <ChartPlace held={held}>
          <PlanChart
            artifact={artifact}
            box={chart.box}
            issueKey={issueKey}
            onOpenStep={onOpenStep}
          />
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
  if (artifact === undefined) {
    return (
      <div data-testid="plan-empty">
        <ChartAbove
          artifact={artifact}
          chart={chart}
          issueKey={issueKey}
          onOpenStep={onOpenStep}
          held={held}
          placed={setChartAbove}
        />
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
        />
      </div>
    );
  }

  return (
    <section className="space-y-4" data-testid="plan-tab">
      <ChartAbove
        artifact={artifact}
        chart={chart}
        issueKey={issueKey}
        onOpenStep={onOpenStep}
        held={held}
        placed={setChartAbove}
      />
      <div className="flex flex-wrap items-center gap-2" data-testid="plan-approval">
        <ApprovalChip artifact={artifact} />
      </div>
      {children}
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
      />
    </section>
  );
}
