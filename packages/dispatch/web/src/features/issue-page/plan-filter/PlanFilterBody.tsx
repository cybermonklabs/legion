import type { ArtifactBlock, IssueDetails } from "@legion/contracts";
import type { TimelineTask } from "@legion/contracts/dispatch-api-v2";
import { PaletteScope, SegmentedControl } from "@legion/design/ui";
import { hashKey, useQueries, useQuery } from "@tanstack/react-query";
import {
  type ComponentProps,
  type ReactNode,
  useCallback,
  useContext,
  useEffect,
  useId,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { Link } from "react-router-dom";

import { roleDocument } from "../../../api/issue-cache";
import { useRowAnswer } from "../../../api/page-error";
import {
  artifactBlocksQuery,
  issueMilestonesQuery,
  issueTimelineQuery,
} from "../../../api/queries";
import { LoadingLine } from "../../../components/LoadingLine";
import { textMutedOnCanvas } from "../../../theme/classes";
import { pageMutedText } from "../../../theme/shell-classes";
import { PublishedReferenceNames, type PublishedReferences } from "../../refs/reference-names";
import { standsFailed } from "../../refs/reference-target";
import { parseNodeReference, referenceHref } from "../../refs/routes";
import { conversationPath } from "../decisions-filter/decisions-parts";
import { useSetFocusedNode } from "../focused-node";
import { focusedNodeOf, IssueTree, landOnRow } from "../IssueTree";
import { documentOfNode } from "../issue-artifacts";
import { heldBy, type NodeFact, type TreeNode } from "../issue-tree";
import { renderNodeLineName, useNodeLine } from "../node-line";
import type { OutlineReads } from "../outline-reads";
import { authorText, pageChrome } from "../page-structure";
import { ANSWER_LINES, CONTROL_LABELS, PLAN_WORDS, PRESET_NAMES, STATE_LINES } from "../page-words";
import { FailedLineLeaves, RefusedReadLine } from "../slots/failed-read-line";
import { ownDocumentRefs, showsWork } from "../timeline/own-documents";
import { Timeline, TimelineLate } from "../timeline/Timeline";
import { TIMELINE_WORDS } from "../timeline/timeline-words";
import type { FailedRead } from "../tree-read-state";
import { estimateWords, planTaskRows } from "./gantt-rows";
import { planOrder, taskDocumentIds, writtenOrder } from "./plan-order";

export type PlanRead = "plan" | "statements" | "steps";

export type PlanFailedRead = Pick<
  FailedRead,
  "error" | "failure" | "hashes" | "retry" | "retrying"
> & {
  readonly read: PlanRead;
};

export type PlanReads =
  | { readonly state: "waiting" }
  | { readonly state: "answered" }
  | { readonly state: "runs-again" }
  | {
      readonly state: "failed";
      readonly failed: readonly PlanFailedRead[];
      /** Whether the plan's and the spec's blocks reads hold their answers, so the rows are drawn
       *  under the failed lines: only the steps read stands failed, which hides no row. */
      readonly held: boolean;
      readonly out: boolean;
    };

/** The steps read, which only the Tasks side and the cards of runs under the chart wait for. */
export type PlanStepsRead =
  | { readonly state: "waiting" | "answered" | "runs-again" }
  | { readonly state: "failed"; readonly failed: PlanFailedRead };

export function PlanFilterBody({
  children,
  emptyLine,
  filtered,
  issue,
  landTask,
  namesLine,
  plan,
  published,
  reads,
  root,
  stepsNeeded,
  stepsRead = { state: "answered" },
  ...tree
}: ComponentProps<typeof IssueTree> & {
  children?: (steps: boolean, lands: (task: string) => boolean) => ReactNode;
  filtered: boolean;
  issue: IssueDetails;
  /** The plan task, by its block id, that an address names for the chart to land on and open. */
  landTask?: string | undefined;
  namesLine: OutlineReads["names"];
  plan: readonly TreeNode[];
  published: PublishedReferences;
  reads: PlanReads;
  stepsNeeded?: (lands: (task: string) => boolean) => boolean;
  stepsRead?: PlanStepsRead;
}): ReactNode {
  const [steps, setSteps] = useState(false);
  const { artifacts } = tree;
  // The whole plan's tasks by id, each as the plan hands it over first.
  const tasks = useMemo(() => {
    const held = new Map<string, TreeNode>();
    for (const node of plan) if (!held.has(node.id)) held.set(node.id, node);
    return held;
  }, [plan]);
  // The documents the plan's tasks are blocks of, and each one's blocks in the order it is
  // gives them. The plan document's blocks also give each task its estimate (`planTaskRows`).
  const documentIds = useMemo(() => taskDocumentIds(plan, artifacts), [artifacts, plan]);
  const written = useQueries({
    combine: blocksOf,
    queries: documentIds.map((id) => ({ ...artifactBlocksQuery(id), enabled: false })),
  });
  const planId = roleDocument(issue, "plan")?.id;
  const entries = useMemo(() => {
    const held = new Map<string, readonly string[]>();
    for (const [rank, id] of documentIds.entries()) {
      const blocks = written[rank];
      if (blocks !== undefined)
        held.set(
          id,
          blocks.map((block) => block.id)
        );
    }
    return planOrder(
      planTaskRows({
        blocks: planId === undefined ? undefined : written[documentIds.indexOf(planId)],
        issue,
        tasks: writtenOrder(plan, artifacts, held),
      })
    );
  }, [artifacts, documentIds, issue, plan, planId, written]);
  // The view's tasks by id, each as the view gives it and once, as the order holds it: the rows
  // drawn are those holding one of them, and none until the reads have answered, or until only
  // the steps read stands failed or is read again (`slots/view-plan.tsx`).
  const drawsRows =
    reads.state === "answered" ||
    reads.state === "runs-again" ||
    (reads.state === "failed" && reads.held);
  const inView = useMemo(() => {
    const held = new Map<string, TreeNode>();
    if (!drawsRows) return held;
    for (const node of root.children) if (!held.has(node.id)) held.set(node.id, node);
    return held;
  }, [drawsRows, root]);
  const only = useMemo(
    () =>
      filtered
        ? new Set([...inView.keys()].flatMap((id) => documentOfNode(id, artifacts)?.blockId ?? []))
        : undefined,
    [artifacts, filtered, inView]
  );
  const cycles = useMemo(
    () =>
      entries.flatMap((entry) =>
        entry.kind === "cycle" && entry.rows.some((row) => inView.has(row.key))
          ? [entry.rows.flatMap((row) => tasks.get(row.key) ?? [])]
          : []
      ),
    [entries, inView, tasks]
  );
  const ordered = useMemo(() => {
    const rows = entries
      .flatMap((entry) => (entry.kind === "row" ? [entry.row] : entry.rows))
      .flatMap((row) => {
        const node = inView.get(row.key);
        return node === undefined
          ? []
          : [{ ...node, facts: [...node.facts, estimateFact(row.estimate)] }];
      });
    return { ...root, children: rows, held: heldBy(rows) };
  }, [entries, inView, root]);
  const order = useMemo(
    () => ordered.children.flatMap((node) => documentOfNode(node.id, artifacts)?.blockId ?? []),
    [artifacts, ordered]
  );
  const revealed = tree.reveal?.at(-1)?.id;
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
  const [taskTaken, setTaskTaken] = useState<string | undefined>(undefined);
  const show = (next: boolean): void => {
    setTaken(revealed);
    setTaskTaken(landTask);
    setSteps(next);
  };
  const landingHold = useRef<AbortController | undefined>(undefined);
  useEffect(() => () => landingHold.current?.abort(), []);
  const { addressActs } = tree;
  const land = useCallback(
    (row: HTMLElement) => {
      setTaken(revealed);
      landOnRow(row, landingHold, undefined, addressActs?.current?.signal);
    },
    [addressActs, revealed]
  );
  const landOn =
    landing && revealed !== undefined
      ? documentOfNode(revealed, artifacts)?.blockId
      : landTask === taskTaken
        ? undefined
        : landTask;
  const byBlock = useMemo(() => {
    const held = new Map<string, TreeNode>();
    for (const node of tasks.values()) {
      const blockId = documentOfNode(node.id, artifacts)?.blockId;
      if (blockId !== undefined && !held.has(blockId)) held.set(blockId, node);
    }
    return held;
  }, [artifacts, tasks]);
  const setFocusedNode = useSetFocusedNode();
  const nodeOfRow = (task: TimelineTask): TreeNode | undefined => byBlock.get(task.key);
  const focusRow = (task: TimelineTask): void => {
    const node = nodeOfRow(task);
    setFocusedNode(node === undefined ? undefined : focusedNodeOf(node));
  };
  const taskText = (task: TimelineTask): string | undefined => {
    const node = nodeOfRow(task);
    return node === undefined ? undefined : conversationPath(node);
  };
  const empty = !entries.some((entry) =>
    entry.kind === "row" ? inView.has(entry.row.key) : entry.rows.some((row) => inView.has(row.key))
  );
  const charting = empty && drawsRows && !filtered;
  const timelineQuery = issueTimelineQuery(issue.key);
  const timelineRead = useRowAnswer(
    timelineQuery.queryKey,
    useQuery({ ...timelineQuery, enabled: charting })
  );
  const milestonesQuery = issueMilestonesQuery(issue.key);
  const milestonesRead = useRowAnswer(
    milestonesQuery.queryKey,
    useQuery({ ...milestonesQuery, enabled: charting })
  );
  const timeline = timelineRead.data;
  const milestones = milestonesRead.data;
  const milestonesFailed = standsFailed(milestonesRead);
  const lands = (key: string): boolean =>
    timeline === undefined
      ? !standsFailed(timelineRead)
      : timeline.tasks.some(
          (task) => task.key === key && task.in_plan && task.issue_key === undefined
        );
  const stepsShown = steps || stepsNeeded?.(lands) === true;
  const unreadable = [
    ...(reads.state === "failed" ? reads.failed : []),
    ...(stepsShown && stepsRead.state === "failed" ? [stepsRead.failed] : []),
  ];
  const failedLines = [
    ...unreadable.map(({ error, failure, hashes, read, retry, retrying }) => ({
      error,
      failure,
      hashes,
      key: read,
      message: UNREADABLE_LINES[read],
      retry,
      retrying,
    })),
    ...namesLine,
  ];
  const timelineTasks = timeline?.tasks;
  const chartsWork =
    timeline === undefined ||
    showsWork(timeline, ownDocumentRefs(issue, undefined)) ||
    (milestones !== undefined && milestones.length > 0);
  const chartless = charting && timeline !== undefined && !chartsWork;
  const saysEmpty =
    empty &&
    drawsRows &&
    reads.state !== "runs-again" &&
    emptyLine !== undefined &&
    (filtered ||
      (timelineTasks?.some((task) => task.in_plan) === false && milestones?.length === 0));
  const emptyLineId = useId();
  const leaves = useContext(FailedLineLeaves);
  const treeBox = useCallback(
    (element: HTMLDivElement | null) =>
      element === null
        ? undefined
        : () => {
            if (element.contains(document.activeElement)) leaves?.();
          },
    [leaves]
  );

  const drawnBody = (
    <div
      aria-busy={
        reads.state === "runs-again" ||
        (stepsShown && stepsRead.state === "runs-again") ||
        undefined
      }
      className="mt-3 mb-8 flex w-full min-w-0 flex-col max-[761px]:mt-0"
      data-plan-body=""
    >
      {failedLines.map((line) => (
        <div className="mb-3" data-plan-unreadable={line.key} key={line.key}>
          <RefusedReadLine
            error={line.error}
            failure={line.failure}
            hashes={line.hashes}
            message={line.message}
            onRetry={line.retry}
            retrying={line.retrying}
          />
        </div>
      ))}
      {empty ? null : (
        <div className="mb-3">
          <PaletteScope name="page">
            <SegmentedControl
              data-plan-switch=""
              label={PRESET_NAMES.plan}
              onChange={(view) => show(view === "steps")}
              parts={[
                { label: PLAN_WORDS.chart, value: "chart" },
                { label: PLAN_WORDS.tasks, value: "steps" },
              ]}
              size="page"
              value={steps ? "steps" : "chart"}
            />
          </PaletteScope>
        </div>
      )}
      {empty ? (
        <div className="mb-3 flex min-w-0 flex-col" ref={treeBox}>
          <div
            aria-busy={
              reads.state === "waiting" ||
              reads.state === "runs-again" ||
              (reads.state === "failed" && reads.out)
            }
            aria-describedby={saysEmpty ? emptyLineId : undefined}
            aria-label={CONTROL_LABELS.tree}
            className="flex min-w-0 flex-col"
            role="tree"
            tabIndex={-1}
          />
          {chartless && (milestones !== undefined || milestonesFailed) ? (
            <TimelineLate read={timeline} />
          ) : null}
          {chartless && milestones === undefined && !milestonesFailed ? (
            <LoadingLine className="text-sm" {...pageChrome}>
              {TIMELINE_WORDS.loading}
            </LoadingLine>
          ) : null}
          {chartless && milestonesFailed ? (
            <div className="mb-3" data-plan-unreadable="milestones">
              <RefusedReadLine
                error={milestonesRead.error}
                failure={milestonesRead.errorUpdateCount}
                hashes={[hashKey(milestonesQuery.queryKey)]}
                message={TIMELINE_WORDS.milestones_unreadable}
                onRetry={() => void milestonesRead.refetch()}
                retrying={milestonesRead.fetchStatus !== "idle"}
              />
            </div>
          ) : null}
          {saysEmpty ? (
            <p className={`py-1 text-sm ${textMutedOnCanvas}`} id={emptyLineId} {...pageChrome}>
              {emptyLine}
            </p>
          ) : null}
          {drawsRows && !filtered && chartsWork ? (
            <Timeline
              holdsEscape={tree.holdsEscape}
              issueKey={issue.key}
              nodeOf={nodeOfRow}
              onFocusRow={focusRow}
              order={order}
            />
          ) : null}
        </div>
      ) : steps ? (
        <>
          {cycles.map((cycle) => (
            <CycleLine key={cycle.map((one) => one.id).join(" ")} tasks={cycle} />
          ))}
          <IssueTree
            {...tree}
            focusReveal={tree.focusReveal && landing}
            published={published}
            root={ordered}
          />
        </>
      ) : (
        <Timeline
          holdsEscape={tree.holdsEscape}
          issueKey={issue.key}
          land={landOn}
          nodeOf={nodeOfRow}
          onFocusRow={focusRow}
          onLand={land}
          only={only}
          order={order}
          taskText={taskText}
        />
      )}
      {reads.state === "runs-again" || (stepsShown && stepsRead.state === "runs-again") ? (
        <LoadingLine className="mt-2 text-sm" {...pageChrome}>
          {ANSWER_LINES.steps_loading}
        </LoadingLine>
      ) : null}
      {children?.(steps, lands)}
    </div>
  );
  return <PublishedReferenceNames published={published}>{drawnBody}</PublishedReferenceNames>;
}

const UNREADABLE_LINES: Readonly<Record<PlanRead, string>> = {
  plan: STATE_LINES.plan_unreadable,
  statements: STATE_LINES.spec_unreadable,
  steps: STATE_LINES.steps_unreadable,
};

/** Each document's blocks in the order they are written, or undefined while its read is out. It
 *  is one function for every render, so the reads' answer is one value until a read changes
 *  (`useQueries`' `combine`). */
function blocksOf(
  answers: readonly { readonly data?: readonly ArtifactBlock[] | undefined }[]
): readonly (readonly ArtifactBlock[] | undefined)[] {
  return answers.map((answer) => answer.data);
}

function estimateFact(minutes: number | undefined): NodeFact {
  return minutes === undefined
    ? { draw: "word", name: "size", value: PLAN_WORDS.no_estimate }
    : { draw: "text", name: "size", value: estimateWords(minutes) };
}

function CycleLine({ tasks }: { tasks: readonly TreeNode[] }): ReactNode {
  return (
    <p
      className={`mb-3 flex min-w-0 flex-wrap items-baseline gap-x-2 text-sm ${pageMutedText}`}
      data-plan-cycle=""
    >
      <span {...pageChrome}>{PLAN_WORDS.cycle}</span>
      {tasks.map((task) => (
        <TaskLink key={task.id} task={task} />
      ))}
    </p>
  );
}

function TaskLink({ task }: { task: TreeNode }): ReactNode {
  const route = task.reference === undefined ? undefined : parseNodeReference(task.reference);
  const href = route === undefined ? undefined : referenceHref(route);
  const title = useNodeLine(task, { surface: "plan-task-line" });
  const marks = title.line === "" ? pageChrome : authorText;
  const words = renderNodeLineName(title, task.type);
  return href === undefined ? (
    <span className="min-w-0 break-words" {...marks}>
      {title.reads}
      {words}
    </span>
  ) : (
    <Link
      className={`dispatch-inline-link min-w-0 break-words underline decoration-page-hair underline-offset-[3px] ${pageMutedText}`}
      to={href}
      {...marks}
    >
      {title.reads}
      {words}
    </Link>
  );
}
