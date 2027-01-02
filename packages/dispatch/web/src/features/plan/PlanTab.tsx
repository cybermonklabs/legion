import type { Artifact, ReferenceTarget, StepRecord } from "@legion/contracts";
import { DisclosureButton } from "@legion/design/ui";
import { useQuery } from "@tanstack/react-query";
import {
  type ReactNode,
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { useLocation } from "react-router-dom";
import { artifactBlocksQuery, referenceTargetsQuery } from "../../api/queries";
import { EmptyState } from "../../components/EmptyState";
import { theReaderIsScrolling, watchTheReadersScroll } from "../../lib/readers-scroll";
import { textMutedOnCanvas } from "../../theme/classes";
import { card, dangerText, textMutedOnSurface } from "../../theme/shell-classes";
import { ReplacingUploadNote } from "../artifacts/ArtifactUpload";
import { ApprovalChip } from "../doc/ApprovalChip";
import type { RoleDocumentTabProps } from "../issue-page/role-document-tab";
import { plainHeadlineText } from "../refs/markdown-engine";
import { postDeletion } from "../refs/post-marks";
import { BlockReferences } from "../refs/ReferencedBy";
import { ReferenceLink } from "../refs/ReferenceLink";
import { EVENT_FRESH } from "../refs/reference-queries";
import { useReferenceHeadline, useReferenceLabel } from "../refs/reference-target";
import { parseNodeReference } from "../refs/routes";
import { theReaderCameBack } from "../shell/PlaceAfterBack";
import {
  StepHistory,
  StepReadNotice,
  TaskSection,
  taskNeedsLine,
  useStepRecords,
} from "../steps/StepsTab";
import { stepVariant } from "../steps/steps-model";
import { BoundTaskRuns } from "./PlanChildRuns";
import { newestRun, planRuns } from "./plan-runs";
import { cardChild, type PlanTask, planTaskNamesQuery, planTasks } from "./plan-tasks";
import { useRunsFold } from "./runs-fold";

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
  const disclosure = useRef<HTMLDivElement>(null);
  const placed = useRef<{
    addressPosition: RunAddress | undefined;
    readerMoved: boolean;
  } | null>(null);
  const { expanded, openedBy, press } = useRunsFold(addressPosition, addressReplaced);
  useEffect(() => {
    if (expanded) onOpen();
  }, [expanded, onOpen]);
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
    if (addressPosition !== undefined && (theReaderIsScrolling() || theReaderCameBack())) {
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
    <div
      // biome-ignore lint/plugin/literal-style: INFRA-8370: room for the lines above the steps, such as the task's name, when the page lands here
      className="min-w-0 scroll-mt-20 space-y-2"
      data-testid="plan-runs"
      ref={disclosure}
    >
      <div className="flex text-sm font-medium">
        <DisclosureButton onClick={press} open={expanded} size="page">
          {label}
        </DisclosureButton>
      </div>
      {expanded ? children : null}
    </div>
  );
}

function ChildLink({
  child,
  target,
}: {
  child: NonNullable<PlanTask["child"]>;
  target: ReferenceTarget | undefined;
}): ReactNode {
  if (target === undefined || target.gone) return null;
  return (
    <div
      className="flex flex-wrap items-baseline gap-x-2 gap-y-1"
      data-testid="plan-task-child-link"
    >
      <span className={`text-xs font-medium ${textMutedOnSurface}`}>Runs in</span>
      <ReferenceLink label={child.key} reference={child.reference} />
    </div>
  );
}

function Task({
  child,
  children,
  recordedNeeds,
  task,
  targets,
}: {
  child: PlanTask["child"];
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
      {child === undefined ? null : (
        <ChildLink child={child} target={targets.get(child.reference)} />
      )}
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

function Tasks({
  active,
  addressed,
  addressPosition,
  artifact,
  issueKey,
  documentPending = false,
  legacy,
  markEmpty,
}: {
  active: boolean;
  addressed: string | undefined;
  addressPosition: RunAddress | undefined;
  artifact: Artifact | undefined;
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
  const receiveRuns = useCallback(() => setRunsRequested(true), []);
  const blocks = useQuery({
    ...artifactBlocksQuery(artifact?.id ?? ""),
    enabled: artifact !== undefined,
  });
  const data = blocks.isError ? undefined : blocks.data;
  const tasks = useMemo(() => planTasks(artifact, data), [artifact, data]);
  const names = useMemo(() => planTaskNamesQuery(tasks), [tasks]);
  const named = useQuery({ ...names, ...EVENT_FRESH }).data;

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
  const { bindings, cardRuns, otherTasks } = useMemo(
    () => planRuns(query.data, artifact, new Set(tasks.map((task) => task.id))),
    [artifact, query.data, tasks]
  );
  const cardChildren = useMemo(
    () => new Map(tasks.map((task) => [task.id, cardChild(task, bindings)])),
    [bindings, tasks]
  );
  const registeredNames = useMemo(
    () =>
      referenceTargetsQuery(
        tasks.flatMap((task) => {
          const child = cardChildren.get(task.id);
          return child === undefined || child.reference === task.child?.reference
            ? []
            : [child.reference];
        })
      ),
    [cardChildren, tasks]
  );
  const registeredNamed = useQuery({ ...registeredNames, ...EVENT_FRESH }).data;
  const targets = useMemo(
    () =>
      new Map(
        [...(named?.targets ?? []), ...(registeredNamed?.targets ?? [])].map((target) => [
          target.ref,
          target,
        ])
      ),
    [named, registeredNamed]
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
  // The editor above the cards can gain its height after the runs arrive.
  const placement = (addressed: boolean) =>
    loadingRuns ? "loading" : addressed && documentPending ? "before-text" : "ready";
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
          const child = cardChildren.get(task.id);
          const shownRuns = runs ?? { needs: null, planned: [], rows: [], task: task.id };
          const cardAddressed = active && target === task.id && otherTarget === undefined;
          return (
            <Task
              child={child}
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
                {query.data === undefined ? null : child === undefined ? (
                  <TaskSection task={shownRuns} />
                ) : (
                  <BoundTaskRuns active={active} child={child.key} runs={shownRuns} />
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

export function PlanTab({
  active = true,
  artifact,
  children,
  documentHasWords,
  issueKey,
}: RoleDocumentTabProps): ReactNode {
  const { key, pathname, search } = useLocation();
  const legacy = pathname.endsWith("/steps");
  const addressed = new URLSearchParams(search).get("task") || undefined;
  const saved = active && (legacy || addressed !== undefined);
  const addressPosition = useMemo<RunAddress | undefined>(
    () => (saved ? { arrival: key, readerMoved: false } : undefined),
    [key, saved]
  );
  useLayoutEffect(() => {
    if (addressPosition === undefined) return;
    return watchTheReadersScroll(() => {
      addressPosition.readerMoved = true;
    });
  }, [addressPosition]);
  if (artifact === undefined) {
    return (
      <div className="space-y-4" data-testid="plan-empty">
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
          issueKey={issueKey}
          legacy={legacy}
          markEmpty={false}
        />
      </div>
    );
  }

  return (
    <section className="space-y-4" data-testid="plan-tab">
      <div className="flex flex-wrap items-center gap-2" data-testid="plan-approval">
        <ApprovalChip artifact={artifact} />
      </div>
      {children}
      <Tasks
        active={active}
        addressed={addressed}
        addressPosition={addressPosition}
        artifact={artifact}
        documentPending={documentHasWords === undefined}
        issueKey={issueKey}
        legacy={legacy}
        markEmpty={documentHasWords === false}
      />
    </section>
  );
}
