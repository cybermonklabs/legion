import { useQueries, useQuery } from "@tanstack/react-query";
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
import { Link, useNavigate } from "react-router-dom";

import { roleDocument } from "../../../api/issue-cache";
import { artifactBlocksQuery, issueTimelineQuery } from "../../../api/queries";
import type { ArtifactBlock, IssueDetails, TimelineTask } from "../../../api/types";
import { LoadingLine } from "../../../components/LoadingLine";
import { textMutedOnCanvas } from "../../../theme/classes";
import { pageMutedText, pressClearance } from "../../../theme/shell-classes";
import { ownDocumentRefs, showsWork } from "../../plan/own-documents";
import { PublishedReferenceNames, type PublishedReferences } from "../../refs/reference-names";
import { parseNodeReference, referenceHref } from "../../refs/routes";
import { conversationPath } from "../decisions-filter/decisions-parts";
import { useSetFocusedNode } from "../focused-node";
import { focusedNodeOf, IssueTree, landOnRow } from "../IssueTree";
import { documentOfNode } from "../issue-artifacts";
import { heldBy, type NodeFact, type TreeNode } from "../issue-tree";
import { renderNodeLineName, useNodeLine } from "../node-line";
import type { OutlineReads } from "../outline-reads";
import { PageButton } from "../PageButton";
import { authorText, pageChrome } from "../page-structure";
import { ANSWER_LINES, CONTROL_LABELS, PLAN_WORDS, PRESET_NAMES, STATE_LINES } from "../page-words";
import { FailedLineLeaves, FailedReadLine } from "../slots/failed-read-line";
import { Timeline } from "../timeline/Timeline";
import type { FailedRead } from "../tree-read-state";
import { estimateWords, planTaskRows } from "./gantt-rows";
import { planOrder, taskDocumentIds, writtenOrder } from "./plan-order";

export type PlanRead = "plan" | "statements" | "steps";

export type PlanFailedRead = Pick<FailedRead, "failure" | "retry" | "retrying"> & {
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

export function PlanFilterBody({
  children,
  emptyLine,
  filtered,
  issue,
  namesLine,
  plan,
  published,
  reads,
  root,
  ...tree
}: ComponentProps<typeof IssueTree> & {
  children?: (steps: boolean) => ReactNode;
  filtered: boolean;
  issue: IssueDetails;
  namesLine: OutlineReads["names"];
  plan: readonly TreeNode[];
  published: PublishedReferences;
  reads: PlanReads;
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
  // The shell draws one Suspense fallback while a route's code loads (`app.tsx`), which hides
  // this page instead of taking it away, and draws it again where the reader comes back to it.
  // The browser drops the focus of the row the chart landed on, so the landing belongs to each
  // drawing of the page: React makes the layout effects again as it draws the page, which is how
  // the chart knows to land again.
  const drawnBefore = useRef(false);
  useLayoutEffect(() => {
    if (!drawnBefore.current) {
      drawnBefore.current = true;
      return;
    }
    setTaken(undefined);
  }, []);
  const landing = revealed !== undefined && revealed !== taken;
  const show = (next: boolean): void => {
    setTaken(revealed);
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
    landing && revealed !== undefined ? documentOfNode(revealed, artifacts)?.blockId : undefined;
  const byBlock = useMemo(() => {
    const held = new Map<string, TreeNode>();
    for (const node of tasks.values()) {
      const blockId = documentOfNode(node.id, artifacts)?.blockId;
      if (blockId !== undefined && !held.has(blockId)) held.set(blockId, node);
    }
    return held;
  }, [artifacts, tasks]);
  const navigate = useNavigate();
  const setFocusedNode = useSetFocusedNode();
  const nodeOfRow = (task: TimelineTask): TreeNode | undefined => byBlock.get(task.key);
  const focusRow = (task: TimelineTask): void => {
    const node = nodeOfRow(task);
    setFocusedNode(node === undefined ? undefined : focusedNodeOf(node));
  };
  const enterRow = (task: TimelineTask): void => {
    const node = nodeOfRow(task);
    const path = node === undefined ? undefined : conversationPath(node);
    if (path !== undefined) navigate(path);
  };
  const empty = !entries.some((entry) =>
    entry.kind === "row" ? inView.has(entry.row.key) : entry.rows.some((row) => inView.has(row.key))
  );
  const unreadable = reads.state === "failed" ? reads.failed : [];
  const failedLines = [
    ...unreadable.map(({ failure, read, retry, retrying }) => ({
      failure,
      key: read,
      message: UNREADABLE_LINES[read],
      retry,
      retrying,
    })),
    ...namesLine,
  ];
  const timeline = useQuery({
    ...issueTimelineQuery(issue.key),
    enabled: empty && drawsRows && !filtered,
  }).data;
  const timelineTasks = timeline?.tasks;
  const chartsWork =
    timeline === undefined || showsWork(timeline, ownDocumentRefs(issue, undefined));
  const saysEmpty =
    empty &&
    drawsRows &&
    reads.state !== "runs-again" &&
    emptyLine !== undefined &&
    (filtered || timelineTasks?.some((task) => task.in_plan) === false);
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
      aria-busy={reads.state === "runs-again" || undefined}
      className="mt-3 mb-8 flex w-full min-w-0 flex-col max-[761px]:mt-0"
      data-plan-body=""
    >
      {}
      {failedLines.map((line) => (
        <div className="mb-2.5" data-plan-unreadable={line.key} key={line.key}>
          <FailedReadLine
            failure={line.failure}
            message={line.message}
            onRetry={line.retry}
            retrying={line.retrying}
          />
        </div>
      ))}
      {/* The one control: the chart of time, or the ordered steps. A plan with no row has
          nothing to switch between. The box is 24 px under the view row, and 12 px at 760 px
          and below: the issue's column already stands 12 px under the row (`pt-3` of
          `[data-testid="issue-column"]`), so the box adds 12 px, and nothing at 760 px and
          below. */}
      {empty ? null : (
        // biome-ignore lint/a11y/useSemanticElements: two toggles of one control; a fieldset would draw a frame the picture has none of.
        <div
          aria-label={PRESET_NAMES.plan}
          className={`mb-3 flex min-w-0 flex-wrap gap-2 ${pressClearance}`}
          data-plan-switch=""
          role="group"
        >
          <PageButton
            aria-pressed={!steps}
            data-plan-view="chart"
            onClick={() => show(false)}
            variant={steps ? "secondary" : "primary"}
          >
            {PLAN_WORDS.chart}
          </PageButton>
          <PageButton
            aria-pressed={steps}
            data-plan-view="steps"
            onClick={() => show(true)}
            variant={steps ? "primary" : "secondary"}
          >
            {PLAN_WORDS.tasks}
          </PageButton>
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
          {saysEmpty ? (
            <p className={`py-1 text-sm ${textMutedOnCanvas}`} id={emptyLineId} {...pageChrome}>
              {emptyLine}
            </p>
          ) : null}
          {drawsRows && !filtered && chartsWork ? (
            <Timeline
              holdsEscape={tree.holdsEscape}
              issueKey={issue.key}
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
          {}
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
          onEnterRow={enterRow}
          onFocusRow={focusRow}
          onLand={land}
          only={only}
          order={order}
        />
      )}
      {reads.state === "runs-again" ? (
        <LoadingLine className="mt-2 text-sm" {...pageChrome}>
          {ANSWER_LINES.steps_loading}
        </LoadingLine>
      ) : null}
      {children?.(steps)}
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

/** The estimate a step's row draws in its body under Steps, which the chart draws in the row's
 *  facts: its size in words (`estimateWords`), or "No estimate" where it holds none. */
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
