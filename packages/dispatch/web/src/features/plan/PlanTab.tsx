import { parseBlockPointerValue } from "@legion/contracts/dispatch-block-ref";
import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";

import { readFailed, usePageRead } from "../../api/page-error";
import { artifactBlocksQuery, referenceTargetsQuery } from "../../api/queries";
import type {
  Artifact,
  ArtifactBlock,
  IssueSteps,
  ReferenceTarget,
  StepRecord,
} from "../../api/types";
import { EmptyState } from "../../components/EmptyState";
import { SectionError } from "../../components/SectionError";
import { useAddressParams, usePageAddress } from "../../lib/page-address";
import { newestTimeFirst } from "../../lib/timestamps";
import { textMutedOnCanvas } from "../../theme/classes";
import { card, textMutedOnSurface } from "../../theme/shell-classes";
import { ReplacingUploadNote } from "../artifacts/ArtifactUpload";
import { ApprovalChip } from "../doc/ApprovalChip";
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
import { type StepTaskRows, stepTasks, stepVariant } from "../steps/steps-model";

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

function RunDisclosure({
  addressed,
  addressedTask,
  children,
  label,
  placement,
  onOpen,
}: {
  addressed: boolean;
  addressedTask?: string | undefined;
  children: ReactNode;
  label: string;
  placement: "loading" | "before-text" | "ready";
  onOpen: () => void;
}): ReactNode {
  const disclosure = useRef<HTMLDetailsElement>(null);
  const placed = useRef<{ target: HTMLElement; readerMoved: boolean } | null>(null);
  const [openedBy, setOpenedBy] = useState<"address" | "reader" | null>(null);
  useEffect(() => {
    if (!addressed) return;
    setOpenedBy("address");
    if (addressedTask === undefined) disclosure.current?.scrollIntoView?.({ block: "start" });
  }, [addressed, addressedTask]);
  useLayoutEffect(() => {
    const previous = placed.current;
    placed.current = null;
    const container = disclosure.current;
    if (openedBy === null || container === null) return;
    // Back can remove the task address before the first Steps response arrives.
    if (openedBy === "address" && !addressed) return;
    const landing =
      addressedTask === undefined
        ? container
        : [...container.querySelectorAll<HTMLElement>("[data-step-task]")].find(
            (section) => section.dataset.stepTask === addressedTask
          );
    if (landing === undefined) return;
    // The reader can leave while either Steps or the document above it is loading.
    const position = {
      target: landing,
      readerMoved: previous?.target === landing && previous.readerMoved,
    };
    placed.current = position;
    if (position.readerMoved) return;
    if (placement !== "loading") landing.scrollIntoView?.({ block: "start" });
    if (placement === "ready") return;
    const stop = watchTheReadersScroll((scrolled) => {
      position.readerMoved ||= scrolled;
    });
    return () => {
      position.readerMoved ||= theReaderIsScrolling();
      stop();
    };
  }, [addressed, addressedTask, openedBy, placement]);
  return (
    <details
      className="min-w-0 scroll-mt-20 space-y-2"
      open={openedBy !== null}
      onToggle={({ currentTarget }) => {
        if (currentTarget.open) {
          setOpenedBy((source) => source ?? (addressed ? "address" : "reader"));
          onOpen();
        } else {
          setOpenedBy(null);
        }
      }}
      ref={disclosure}
    >
      <summary className="w-fit cursor-pointer text-sm font-medium">{label}</summary>
      {openedBy !== null ? children : null}
    </details>
  );
}

function newestRunTask(steps: IssueSteps | undefined): string | undefined {
  let newest: StepRecord | undefined;
  for (const task of steps?.tasks ?? []) {
    for (const run of task.steps ?? []) {
      if (
        newest === undefined ||
        run.generation > newest.generation ||
        (run.generation === newest.generation &&
          newestTimeFirst(
            run.started_at ?? run.ended_at ?? "",
            newest.started_at ?? newest.ended_at ?? ""
          ) < 0)
      ) {
        newest = run;
      }
    }
  }
  return newest?.task;
}

function Task({
  recordedNeeds,
  task,
  runs,
  targets,
}: {
  recordedNeeds: boolean;
  task: PlanTask;
  runs: ReactNode;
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
      {runs}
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
  artifact,
  issueKey,
  documentPending = false,
  markEmpty,
}: {
  active: boolean;
  artifact: Artifact | undefined;
  issueKey: string;
  documentPending?: boolean;
  markEmpty: boolean;
}): ReactNode {
  const { pathname } = usePageAddress();
  const addressed = useAddressParams().get("task") || undefined;
  const legacy = pathname.endsWith("/steps");
  const [runsRequested, setRunsRequested] = useState(legacy || addressed !== undefined);
  const query = useStepRecords(
    issueKey,
    active && (runsRequested || legacy || addressed !== undefined)
  );
  const receiveRuns = () => setRunsRequested(true);
  const runTasks = useMemo(() => {
    const byTask = new Map<string, StepTaskRows>();
    if (query.data !== undefined) {
      for (const task of stepTasks(query.data)) byTask.set(task.task, task);
    }
    return byTask;
  }, [query.data]);
  const blocksQuery = artifactBlocksQuery(artifact?.id ?? "");
  const blocks = useQuery({ ...blocksQuery, enabled: artifact !== undefined });
  const blocksRead = usePageRead(blocksQuery.queryKey, blocks);
  const blocksFailed = readFailed(blocks);
  const data = blocksFailed ? undefined : blocks.data;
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
  const named = useQuery({ ...names, ...EVENT_FRESH }).data;
  const targets = useMemo(
    () => new Map(named?.targets.map((target) => [target.ref, target])),
    [named]
  );

  const [legacyTarget, setLegacyTarget] = useState<{ task: string | undefined }>();
  useEffect(() => {
    if (!legacy) {
      setLegacyTarget(undefined);
    } else if (legacyTarget === undefined && query.data !== undefined) {
      setLegacyTarget({ task: newestRunTask(query.data) });
    }
  }, [legacy, legacyTarget, query.data]);
  const target =
    addressed ??
    (legacy && legacyTarget !== undefined ? (legacyTarget.task ?? tasks[0]?.id) : undefined);
  const otherTasks = useMemo(() => {
    const planned = new Set(tasks.map((task) => task.id));
    return [...runTasks.values()].filter((task) => !planned.has(task.task));
  }, [runTasks, tasks]);
  const loadingCards = artifact !== undefined && blocks.isPending && !blocksFailed;
  const otherTarget =
    active &&
    !loadingCards &&
    target !== undefined &&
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
      addressed={otherAddressed}
      addressedTask={otherTarget}
      label="Other task runs"
      onOpen={receiveRuns}
      placement={placement(otherAddressed)}
    >
      {disclosureNotice}
      {query.data === undefined ? null : <StepHistory tasks={otherTasks} />}
    </RunDisclosure>
  );
  let cards: ReactNode = null;
  if (loadingCards) {
    cards = (
      <p className={textMutedOnCanvas} data-testid="plan-loading">
        Loading tasks…
      </p>
    );
  } else if (artifact !== undefined && blocksFailed) {
    cards = (
      <div data-testid="plan-error">
        <SectionError message="Could not load the plan's tasks." reads={[blocksRead]} />
      </div>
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
          const runs = runTasks.get(task.id);
          return (
            <Task
              key={task.id}
              recordedNeeds={runs !== undefined && taskNeedsLine(runs) !== null}
              runs={
                <RunDisclosure
                  addressed={active && target === task.id}
                  label="Steps and runs"
                  onOpen={receiveRuns}
                  placement={placement(active && target === task.id)}
                >
                  {disclosureNotice}
                  {query.data === undefined ? null : (
                    <TaskSection
                      task={runs ?? { needs: null, planned: [], rows: [], task: task.id }}
                    />
                  )}
                </RunDisclosure>
              }
              task={task}
              targets={targets}
            />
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
        <Tasks active={active} artifact={artifact} issueKey={issueKey} markEmpty={false} />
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
        artifact={artifact}
        documentPending={documentHasWords === undefined}
        issueKey={issueKey}
        markEmpty={documentHasWords === false}
      />
    </section>
  );
}
