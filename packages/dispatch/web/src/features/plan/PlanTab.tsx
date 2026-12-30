import { parseBlockPointerValue } from "@legion/contracts/dispatch-block-ref";
import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import { useLocation } from "react-router-dom";

import { artifactBlocksQuery, referenceTargetsQuery } from "../../api/queries";
import type { Artifact, ArtifactBlock, ReferenceTarget, StepRecord } from "../../api/types";
import { EmptyState } from "../../components/EmptyState";
import { textMutedOnCanvas } from "../../theme/classes";
import { card, dangerText, textMutedOnSurface } from "../../theme/shell-classes";
import { ReplacingUploadNote } from "../artifacts/ArtifactUpload";
import { ApprovalChip } from "../doc/ApprovalChip";
import { placingPort, whatScrolls } from "../doc/readers-place";
import { theReaderIsScrolling, watchTheReadersScroll } from "../doc/readers-scroll";
import type { RoleDocumentTabProps } from "../issue-page/role-document-tab";
import { withBlock } from "../refs/block-reference";
import { postDeletion } from "../refs/post-marks";
import { BlockReferences } from "../refs/ReferencedBy";
import { ReferenceLink } from "../refs/ReferenceLink";
import { EVENT_FRESH, useReferenceHeadline, useReferenceLabel } from "../refs/reference-target";
import { buildDispatchReference, documentRoute, parseNodeReference } from "../refs/routes";
import {
  StepHistory,
  StepReadNotice,
  TaskSection,
  taskNeedsLine,
  useStepRecords,
} from "../steps/StepsTab";
import { stepVariant } from "../steps/steps-model";
import { newestRun, planRuns } from "./plan-runs";

function pointers(block: ArtifactBlock, name: string): readonly string[] {
  const value = block.attributes?.find((attribute) => attribute.name === name)?.value;
  return typeof value === "string" ? (parseBlockPointerValue(value) ?? []) : [];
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
      title: headline?.text,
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

function namedInWindow(disclosure: HTMLElement): boolean {
  const name = disclosure.querySelector("summary") ?? disclosure;
  return name.getBoundingClientRect().bottom <= placingPort(whatScrolls(disclosure)).bottom;
}

function RunDisclosure({
  addressPosition,
  addressReplaced = false,
  addressedTask,
  children,
  label,
  placement,
  onOpen,
  onPress,
}: {
  addressPosition?: RunAddress | undefined;
  addressReplaced?: boolean;
  addressedTask?: string | undefined;
  children: ReactNode;
  label: string;
  placement: "loading" | "before-text" | "ready";
  onOpen: () => void;
  onPress: () => void;
}): ReactNode {
  const disclosure = useRef<HTMLDetailsElement>(null);
  const placed = useRef<{
    addressPosition: RunAddress | undefined;
    readerMoved: boolean;
  } | null>(null);
  const [openedBy, setOpenedBy] = useState<"address" | "reader" | null>(null);
  const [pressedAt, setPressedAt] = useState<RunAddress>();
  const address = pressedAt === addressPosition ? undefined : addressPosition;
  const section = address === undefined ? undefined : addressedTask;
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
    if (openedBy === "address" && address === undefined) return;
    const landing =
      section === undefined
        ? container
        : [...container.querySelectorAll<HTMLElement>("[data-step-task]")].find(
            ({ dataset }) => dataset.stepTask === section
          );
    if (landing === undefined) return;
    const position = {
      addressPosition: address,
      readerMoved:
        address === undefined &&
        (previous?.addressPosition !== undefined || previous?.readerMoved === true),
    };
    placed.current = position;
    if (position.readerMoved || address?.readerMoved) return;
    if (address !== undefined && theReaderIsScrolling()) {
      address.readerMoved = true;
      return;
    }
    const wholeAddressed = address !== undefined && section === undefined;
    if (placement !== "loading" || wholeAddressed) {
      const card = wholeAddressed ? container.closest("[data-plan-task]") : null;
      card?.scrollIntoView?.({ block: "start" });
      if (card === null || !namedInWindow(container)) landing.scrollIntoView?.({ block: "start" });
    }
    if (placement === "ready" || address !== undefined) return;
    const readerMoved = (scrolled: boolean) => {
      position.readerMoved ||= scrolled;
    };
    const stop = watchTheReadersScroll(readerMoved);
    return () => {
      readerMoved(theReaderIsScrolling());
      stop();
    };
  }, [address, expanded, openedBy, placement, section]);
  return (
    <details
      className="min-w-0 scroll-mt-4 space-y-2"
      open={expanded}
      onToggle={({ currentTarget }) => {
        if (currentTarget.open !== expanded) {
          onPress();
          setPressedAt(addressPosition);
          setOpenedBy(currentTarget.open ? "reader" : null);
        }
        if (currentTarget.open) onOpen();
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
      className={`scroll-mt-4 space-y-2 rounded-lg p-3 ${card}`}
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

interface PlanTask {
  readonly id: string;
  readonly reference: string;
  readonly serves: readonly string[];
  readonly needs: readonly string[];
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
  const receiveRuns = () => setRunsRequested(true);
  const endTheLanding = () => {
    if (addressPosition !== undefined) addressPosition.readerMoved = true;
  };
  const blocks = useQuery({
    ...artifactBlocksQuery(artifact?.id ?? ""),
    enabled: artifact !== undefined,
  });
  const data = blocks.isError ? undefined : blocks.data;
  const tasks = useMemo<readonly PlanTask[]>(() => {
    if (data === undefined || artifact === undefined) {
      return [];
    }
    const document = documentRoute(artifact);
    return data
      .filter((block) => block.type === "plan_task")
      .flatMap((block) => {
        const route = withBlock(document, block.id);
        return route === undefined
          ? []
          : [
              {
                id: block.id,
                reference: buildDispatchReference(route),
                serves: pointers(block, "serves"),
                needs: pointers(block, "needs"),
              },
            ];
      });
  }, [artifact, data]);
  const names = useMemo(() => {
    const refs: string[] = [];
    for (const task of tasks) refs.push(task.reference, ...task.serves, ...task.needs);
    return referenceTargetsQuery(refs);
  }, [tasks]);
  const { data: named, isLoading: namesLoading } = useQuery({ ...names, ...EVENT_FRESH });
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
  // The editor above the cards can gain its height after the runs arrive.
  const placement = (addressed: boolean) =>
    loadingRuns
      ? "loading"
      : addressed && (documentPending || namesLoading)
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
      onPress={endTheLanding}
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
                onPress={endTheLanding}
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
      <div data-testid="plan-empty">
        <EmptyState
          elementTiming="issue-panel-empty"
          action={
            <>
              <code>{`dispatch artifact --issue ${issueKey} --name plan.md`}</code>
              <ReplacingUploadNote />
            </>
          }
          label="Plan empty state"
          message={`${issueKey} has no plan document. Make one with:`}
        />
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
