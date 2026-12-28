import { parseBlockPointerValue } from "@legion/contracts/dispatch-block-ref";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import {
  type ReactNode,
  type RefObject,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";

import { artifactBlocksQuery, issueStepsQuery, referenceTargetsQuery } from "../../api/queries";
import { owesRefresh } from "../../api/query-refresh";
import type {
  Artifact,
  ArtifactBlock,
  IssueSteps,
  ReferenceTarget,
  StepRecord,
} from "../../api/types";
import { EmptyState } from "../../components/EmptyState";
import { focusForFollowing } from "../../components/reader-acts";
import { useAddressParams, usePageAddress } from "../../lib/page-address";
import { newestTimeFirst } from "../../lib/timestamps";
import { textMutedOnCanvas } from "../../theme/classes";
import { card, dangerText, textMutedOnSurface } from "../../theme/shell-classes";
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
} from "../steps/StepsTab";
import { useStepsCatchUp } from "../steps/steps-catch-up";
import { planRuns, stepVariant } from "../steps/steps-model";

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

interface RunVisit {
  readonly task: string | undefined;
  readonly answersAtEntry: number;
  readerMoved: boolean;
}

function RunDisclosure({
  addressed,
  addressedTask,
  children,
  following,
  label,
  placement,
  visit,
  onOpen,
}: {
  addressed: boolean;
  addressedTask?: string | undefined;
  following?: RefObject<AbortController | undefined> | undefined;
  children: ReactNode;
  label: string;
  placement: "loading" | "before-text" | "ready";
  visit: RunVisit;
  onOpen: () => void;
}): ReactNode {
  const disclosure = useRef<HTMLDetailsElement>(null);
  const manual = useRef({ readerMoved: false });
  const [openedBy, setOpenedBy] = useState<"address" | "reader" | null>(null);
  useEffect(() => {
    if (!addressed) {
      // Close a provisional selection when the answer identifies a different disclosure.
      if (visit.task !== undefined) setOpenedBy((by) => (by === "address" ? null : by));
      return;
    }
    setOpenedBy("address");
    const signal = following?.current?.signal;
    if (signal?.aborted || visit.readerMoved) return;
    // The preview otherwise focuses the first chart row, which scrolls itself back on screen.
    const summary = disclosure.current?.querySelector("summary");
    if (signal && summary) focusForFollowing(signal, summary, { preventScroll: true });
    disclosure.current?.scrollIntoView?.({ block: "start" });
  }, [addressed, addressedTask, following, visit]);
  useLayoutEffect(() => {
    const container = disclosure.current;
    if (openedBy === null || container === null) return;
    // Back can remove the task address before the first Steps response arrives.
    if (openedBy === "address" && (!addressed || following?.current?.signal.aborted)) return;
    const landing =
      addressedTask === undefined
        ? container
        : [...container.querySelectorAll<HTMLElement>("[data-step-task]")].find(
            (section) => section.dataset.stepTask === addressedTask
          );
    // Movement during the first read belongs to the visit, even if its target changes.
    const position = openedBy === "address" ? visit : manual.current;
    if (position.readerMoved) return;
    if (placement !== "loading") landing?.scrollIntoView?.({ block: "start" });
    if (placement === "ready") return;
    const stop = watchTheReadersScroll((scrolled) => {
      position.readerMoved ||= scrolled;
    });
    return () => {
      position.readerMoved ||= theReaderIsScrolling();
      stop();
    };
  }, [addressed, addressedTask, following, openedBy, placement, visit]);
  return (
    <details
      className="min-w-0 scroll-mt-20 space-y-2"
      open={openedBy !== null}
      onToggle={({ currentTarget }) => {
        if (currentTarget.open) {
          setOpenedBy((source) => source ?? (addressed ? "address" : "reader"));
          onOpen();
        } else {
          manual.current = { readerMoved: false };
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

function newestRun(steps: IssueSteps): StepRecord | undefined {
  let newest: StepRecord | undefined;
  for (const task of steps.tasks ?? []) {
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
  return newest;
}

function Task({
  recordedNeeds,
  previewName,
  task,
  runs,
  targets,
}: {
  recordedNeeds: boolean;
  previewName: string | undefined;
  task: PlanTask;
  runs: ReactNode;
  targets: ReadonlyMap<string, ReferenceTarget>;
}): ReactNode {
  if (previewName !== undefined) {
    return (
      <li className={`min-w-0 space-y-2 rounded-lg p-3 ${card}`} data-plan-task={task.id}>
        <p className="break-words text-sm">{previewName}</p>
        {runs}
      </li>
    );
  }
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

interface TasksProps {
  active: boolean;
  artifact: Artifact | undefined;
  issueKey: string;
  documentPending?: boolean;
  markEmpty: boolean;
  following?: RefObject<AbortController | undefined> | undefined;
  previewNames?: ReadonlyMap<string, string>;
}

export function PlanTasks(props: TasksProps): ReactNode {
  const { pathname } = usePageAddress();
  const addressed = useAddressParams().get("task") || undefined;
  const bare = props.active && pathname.endsWith("/steps") && addressed === undefined;
  const [requested, setRequested] = useState(bare || addressed !== undefined);
  const read = props.active && (requested || bare || addressed !== undefined);
  // A new bare visit needs its own first read, even if this issue's query is already cached.
  return (
    <Tasks
      {...props}
      addressed={addressed}
      key={bare ? "bare" : "plan"}
      legacy={bare}
      read={read}
      receiveRuns={() => setRequested(true)}
    />
  );
}

function Tasks({
  active,
  addressed,
  artifact,
  documentPending = false,
  following,
  issueKey,
  legacy,
  markEmpty,
  previewNames,
  read,
  receiveRuns,
}: TasksProps & {
  addressed: string | undefined;
  legacy: boolean;
  read: boolean;
  receiveRuns: () => void;
}): ReactNode {
  const client = useQueryClient();
  const steps = issueStepsQuery(issueKey);
  const query = useQuery({
    ...steps,
    enabled: false,
    notifyOnChangeProps: "all",
    retry: false,
  });
  useStepsCatchUp(issueKey, read, "catch-up", addressed);
  const blocks = useQuery({
    ...artifactBlocksQuery(artifact?.id ?? ""),
    enabled: artifact !== undefined && previewNames === undefined,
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
    if (previewNames !== undefined) return referenceTargetsQuery([]);
    const refs: string[] = [];
    for (const task of tasks) refs.push(task.reference, ...task.serves, ...task.needs);
    return referenceTargetsQuery(refs);
  }, [previewNames, tasks]);
  const named = useQuery({ ...names, ...EVENT_FRESH }).data;
  const targets = useMemo(
    () => new Map(named?.targets.map((target) => [target.ref, target])),
    [named]
  );

  const visit = useMemo<RunVisit>(
    () => ({
      answersAtEntry: client.getQueryState(issueStepsQuery(issueKey).queryKey)?.dataUpdateCount ?? 0,
      readerMoved: false,
      task: active ? addressed : undefined,
    }),
    [active, addressed, client, issueKey]
  );
  const observed = client.getQueryCache().find({ queryKey: steps.queryKey });
  const answers = observed?.state.dataUpdateCount ?? 0;
  const waitingForRefresh =
    query.fetchStatus !== "idle" || (observed !== undefined && owesRefresh(client, observed));
  const planned = useMemo(() => new Set(tasks.map((task) => task.id)), [tasks]);
  const { current: runTasks, other: otherTasks } = useMemo(
    () => planRuns(query.data, artifact, planned),
    [artifact, planned, query.data]
  );
  const loadingCards = artifact !== undefined && blocks.isPending;
  const [chosen, choose] = useState<{
    visit: RunVisit;
    target: string | undefined;
    other: boolean;
  }>();
  const choice = chosen?.visit === visit ? chosen : undefined;
  // A bare link or a slow document can leave the visit without a disclosure to watch yet.
  useLayoutEffect(() => {
    if (choice || (!legacy && visit.task === undefined)) return;
    const stop = watchTheReadersScroll((scrolled) => {
      visit.readerMoved ||= scrolled;
    });
    return () => {
      visit.readerMoved ||= theReaderIsScrolling();
      stop();
    };
  }, [choice, legacy, visit]);
  // The first answer chooses the disclosure. Later catch-up reads only update its contents.
  useLayoutEffect(() => {
    if (choice || loadingCards || (!legacy && visit.task === undefined)) return;
    // A request from the previous visit can finish while the fresh read is still owed.
    if (answers <= visit.answersAtEntry || waitingForRefresh || !query.isSuccess) return;
    const newest = legacy ? newestRun(query.data) : undefined;
    const target = visit.task ?? newest?.task ?? tasks[0]?.id;
    const card = target === undefined ? undefined : runTasks.get(target);
    const other =
      target === undefined ||
      !planned.has(target) ||
      (newest !== undefined && newest.plan_document?.artifact_id !== artifact?.id) ||
      (card?.runsElsewhere === true && card.rows.length === 0);
    choose({ other, target, visit });
  }, [
    answers,
    artifact,
    choice,
    legacy,
    loadingCards,
    planned,
    query.data,
    query.isSuccess,
    runTasks,
    tasks,
    visit,
    waitingForRefresh,
  ]);
  const target = choice?.target ?? visit.task;
  const otherAddressed =
    choice?.other ?? (!loadingCards && target !== undefined && !planned.has(target));
  const otherTarget = otherAddressed ? target : undefined;
  const notice =
    previewNames !== undefined && query.isError ? null : (
      <StepReadNotice issueKey={issueKey} query={query} />
    );
  const awaitingTarget = legacy && choice === undefined;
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
      following={following}
      label="Other task runs"
      onOpen={receiveRuns}
      placement={placement(otherAddressed)}
      visit={visit}
    >
      {disclosureNotice}
      {query.data === undefined ? null : <StepHistory tasks={otherTasks} />}
    </RunDisclosure>
  );
  // The preview already shows the chart, its empty state and its retry controls.
  if (previewNames !== undefined && !read && !query.data?.tasks?.length) return null;
  let cards: ReactNode = null;
  if (previewNames !== undefined && tasks.length === 0) {
    cards = null;
  } else if (loadingCards) {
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
          const runs = runTasks.get(task.id);
          const selected = active && target === task.id && otherTarget === undefined;
          return (
            <Task
              key={task.id}
              previewName={previewNames && (previewNames.get(task.id) ?? task.id)}
              recordedNeeds={runs !== undefined && taskNeedsLine(runs) !== null}
              runs={
                <RunDisclosure
                  addressed={selected}
                  following={following}
                  label="Steps and runs"
                  onOpen={receiveRuns}
                  placement={placement(selected)}
                  visit={visit}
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
        <PlanTasks active={active} artifact={artifact} issueKey={issueKey} markEmpty={false} />
      </div>
    );
  }

  return (
    <section className="space-y-4" data-testid="plan-tab">
      <div className="flex flex-wrap items-center gap-2" data-testid="plan-approval">
        <ApprovalChip artifact={artifact} />
      </div>
      {children}
      <PlanTasks
        active={active}
        artifact={artifact}
        documentPending={documentHasWords === undefined}
        issueKey={issueKey}
        markEmpty={documentHasWords === false}
      />
    </section>
  );
}
