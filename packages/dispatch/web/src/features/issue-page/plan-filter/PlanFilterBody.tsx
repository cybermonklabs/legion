import { useQueries } from "@tanstack/react-query";
import {
  type ComponentProps,
  type ReactNode,
  type RefObject,
  useCallback,
  useContext,
  useEffect,
  useId,
  useMemo,
  useRef,
  useState,
} from "react";
import { Link, useNavigate } from "react-router-dom";

import { roleDocument } from "../../../api/issue-cache";
import { artifactBlocksQuery } from "../../../api/queries";
import type { ArtifactBlock, IssueDetails, IssueSteps } from "../../../api/types";
import { Chip } from "../../../components/Chip";
import { pageHairBorder, textMutedOnCanvas } from "../../../theme/classes";
import { pageMutedText } from "../../../theme/shell-classes";
import {
  type KnownReferences,
  namesBlockByLine,
  PublishedReferenceNames,
  type PublishedReferences,
  useKnownReferences,
} from "../../refs/reference-names";
import { parseNodeReference, referenceHref } from "../../refs/routes";
import { conversationPath } from "../decisions-filter/decisions-parts";
import { chipName } from "../first-line";
import { useSetFocusedNode } from "../focused-node";
import { focusedNodeOf, IssueTree, landOnRow, useReleaseFocus } from "../IssueTree";
import { heldBy, type NodeChip, type NodeFact, type TreeNode } from "../issue-tree";
import { useRowOnScreen } from "../NodeRow";
import { lineOrKindWord, useNodeLine } from "../node-line";
import type { OutlineReads } from "../outline-reads";
import { authorText, pageChrome } from "../page-structure";
import { CONTROL_LABELS, PLAN_WORDS, PRESET_NAMES, STATE_LINES } from "../page-words";
import { FailedLineLeaves, FailedReadLine } from "../slots/failed-read-line";
import type { FailedRead } from "../tree-read-state";
import { GanttChart, type GanttChartProps } from "./GanttChart";
import { useMinute } from "./gantt-clock";
import { estimateWords, neededIds, planTaskRows } from "./gantt-rows";
import {
  type GanttEntry,
  type GanttRow,
  needsChip,
  planChart,
  planOrder,
  taskDocumentIds,
  writtenOrder,
} from "./plan-order";

/** The three reads the Plan view is drawn from (`slots/view-plan.tsx`): the plan document's
 *  blocks, which are its tasks and their estimates, the spec's blocks, which are the statements a
 *  task serves, and the issue's steps read, the runs Legion recorded, which the chart's actual
 *  bars come from. */
export type PlanRead = "plan" | "statements" | "steps";

/** A read that failed before it first answered, with the press that asks that read alone again:
 *  whether it runs again (`retrying`), and which failure it is (`failure`), as the slot reads
 *  them (`slots/view-plan.tsx`). Those three mean what they mean on the outline's line
 *  (`tree-read-state.ts`'s `FailedRead`); `read` says which of the view's reads failed. */
export type PlanFailedRead = Pick<FailedRead, "failure" | "retry" | "retrying"> & {
  readonly read: PlanRead;
};

/** How the reads the body is drawn from stand: one still out, all answered, or one or more
 *  failed before they first answered, in the order the slot gives them (`slots/view-plan.tsx`). */
export type PlanReads =
  | { readonly state: "waiting" }
  | { readonly state: "answered" }
  | {
      readonly state: "failed";
      readonly failed: readonly PlanFailedRead[];
      /** Whether the plan's and the spec's blocks reads hold their answers, so the rows are drawn
       *  under the failed lines: only the steps read stands failed, which hides no row
       *  (dispatch://INFRA-5519 R6). */
      readonly held: boolean;
      /** Whether a read of the view's is still out, waiting for its first answer or running
       *  again: a refused read running again is out, and one that waits for its Retry or for the
       *  network is not. */
      readonly out: boolean;
    };

/**
 * The Plan filter's body (the picture `page-v3-plan-1440.png` and the prototype's `.plan`).
 *
 * It opens on the Gantt chart (`GanttChart.tsx`, dispatch://INFRA-5519): one row for each task
 * of the plan, with its estimate as a planned bar and its actual time from Legion's step records
 * as an actual bar, the arrows between a task and what it needs, the task's words beside its
 * bars and the statements it serves at the end of its row, a now line and the due mark, on one
 * time axis in the reader's zone. One control switches to the ordered steps, which are the
 * outline's own rows in the same order (`IssueTree`): each task after every task in its `needs`,
 * each row drawing the task's words, the chips naming what it needs by the names the tree gives
 * them (`buildIssueTree`), and the line naming the statement it serves, which is the parent the
 * filter draws as no row.
 *
 * Tasks that need each other can be given no place of their own, so the order gives the cycle
 * one place (`plan-order.ts`): the chart draws it there as one line that lists its tasks, and
 * the steps draw that line over the tree and the cycle's tasks as rows at its place, so a step
 * that waits on one of them stands after it and an address naming one lands on a row.
 *
 * The chart's rows are made by `planTaskRows` (`gantt-rows.ts`) from the whole plan's tasks
 * (`plan`, the Plan view with no words filter on) in the order the plan is written in
 * (`writtenOrder`), the plan's blocks, the issue's read and its steps read; `planOrder` orders
 * them and `planChart` lays them out (`plan-order.ts`). The view's own tasks (`root`) choose
 * which rows are drawn: a task's where it is in the view, a cycle's where any of its tasks is,
 * and under Steps the view's tasks as rows in that order. A row of Legion's that no task stands
 * behind - Legion's run, the task `default` - is drawn only while no words filter is on
 * (`filtered`), and is no row under Steps, since no block of the plan stands behind it. So under
 * a words filter a drawn task's bars stand where they do on the whole plan and its facts name,
 * after "needs", every task it needs that the plan holds, drawn or not, and an arrow joins two
 * drawn rows alone.
 *
 * The node the address names takes the focus once per address for the whole view, which is
 * held here rather than in the chart or the tree, since each is drawn anew at every press of
 * the switch: a press on "Chart" or "Steps" is the reader taking over, and leaves the focus on
 * the button pressed. Held by the chart, the address would take the focus back from "Chart"
 * each time the chart is drawn again.
 *
 * What it draws while its reads are out or refused is the slot's rule (`slots/view-plan.tsx`):
 * no row until the plan's and the spec's reads hold data and the steps read holds data or stands
 * failed; a refused steps read is a failed line of its own, with a Retry that asks it alone
 * again, and hides no row.
 *
 * ## What the reads give, and what they do not
 *
 * - **The plan's own order** is the order the tasks are written in (`plan-order.ts`'s
 *   `writtenOrder`), read from the blocks of the plan document the page already holds
 *   (`useIssueTree.ts` reads them under the same key, so this costs no request): the filter's
 *   view hands the tasks over grouped by the statement each serves, which is the spec's order
 *   and not the plan's.
 * - **A row's place** is worked out here from the `needs` the plan document holds, since no read
 *   gives a task its place.
 * - **The estimate** is the `size` attribute of the task's block in those same blocks
 *   (`gantt-rows.ts`' `estimateMinutes`), drawn in words (`estimateWords`) in the row's facts and
 *   as a fact of the task's row under Steps, or "No estimate" in both places for a task that
 *   holds none.
 * - **The actual times** are Legion's step records of the issue's tasks, from the steps read
 *   (`planTaskRows`), and the due mark is the issue's due date (`due`).
 * - **A step's state** is drawn nowhere but its bars: the model holds none, so the page draws
 *   none, and the states the pictures show are made up.
 * - **Who carries a step out**, and a parent's children's tasks in its own Plan filter, are
 *   drawn nowhere: no read gives them.
 */
export function PlanFilterBody({
  due,
  emptyLine,
  filtered,
  issue,
  namesLine,
  plan,
  published,
  reads,
  root,
  stepsRead,
  ...tree
}: ComponentProps<typeof IssueTree> & {
  /** The issue's due date, `YYYY-MM-DD` (INFRA-5517): the chart marks the end of that day in the
   *  reader's zone, and nothing where none is given. */
  due?: string | undefined;
  /** Whether a words filter is on, under which the chart draws the view's tasks alone and no row
   *  that no task stands behind. */
  filtered: boolean;
  /** The issue's read, as the slot is handed it: its close, and which of its documents is its
   *  plan (`planTaskRows`). */
  issue: IssueDetails;
  /** The names' line while the page's names reads stand failed (`outline-reads.ts`'s
   *  `useOutlineReads`), the outline's own: its words and a Retry that asks those reads again, and
   *  none while they do not stand failed. Every reference the bars, the chips and the steps draw
   *  waits on those names (`published`), so while they stand failed each is drawn as its address
   *  or as nothing; the line says why. The body draws it over the tree after the lines of its
   *  own reads (`reads`), as the outline draws it after the lines of the reads its rows come
   *  from. */
  namesLine: OutlineReads["names"];
  /** The whole plan's tasks, as the Plan view gives them with no words filter on
   *  (`slots/view-plan.tsx`): the chart's rows and their order are made from them, and `root`,
   *  the view, chooses which of those rows are drawn. */
  plan: readonly TreeNode[];
  /** What the page publishes of its one batched names read (`useIssueTree.ts`'s `published`),
   *  which the body hands every row it draws, the chart's and the steps', in the render that
   *  draws it (`PublishedReferenceNames`), as the outline does (`IssueTree`'s `published`): a
   *  reference the page is asking for waits on the page's answer from a row's first render,
   *  rather than being read again by the row (R8). */
  published: PublishedReferences;
  /** How the plan's and the spec's blocks reads and the steps read stand, which the body draws
   *  its rows after. */
  reads: PlanReads;
  /** The issue's steps read, where it holds an answer. */
  stepsRead: IssueSteps | undefined;
}): ReactNode {
  // Which of the two the reader is looking at: the chart, which the filter opens on, or the
  // ordered steps.
  const [steps, setSteps] = useState(false);
  const { artifacts } = tree;
  // The whole plan's tasks by id, each as the plan hands it over first.
  const tasks = useMemo(() => {
    const held = new Map<string, TreeNode>();
    for (const node of plan) if (!held.has(node.id)) held.set(node.id, node);
    return held;
  }, [plan]);
  // The documents the plan's tasks are blocks of, and each one's blocks in the order it is
  // written (`writtenOrder`): every task of the plan, so a words filter changes no task's place.
  // A document whose read has not answered is left out, so its tasks keep the places the view
  // gives them. The plan document's blocks also give each task its estimate (`planTaskRows`).
  const documentIds = useMemo(() => taskDocumentIds(plan, artifacts), [artifacts, plan]);
  // Observers that fetch nothing, by the slot's rule (`slots/view-plan.tsx`).
  const written = useQueries({
    combine: blocksOf,
    queries: documentIds.map((id) => ({ ...artifactBlocksQuery(id), enabled: false })),
  });
  const planId = roleDocument(issue, "plan")?.id;
  // The chart's rows and their order, from every task of the plan, so a words filter changes no
  // row's times or place.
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
        steps: stepsRead,
        tasks: writtenOrder(plan, artifacts, held),
      })
    );
  }, [artifacts, documentIds, issue, plan, planId, stepsRead, written]);
  // How many ticks the chart's axis column allows, as the chart says (`onAxisTicks`), and the
  // reader's zone, which the chart is drawn in (`PlanChart`).
  const [axisTicks, setAxisTicks] = useState<number | undefined>(undefined);
  const timeZone = useMemo(() => new Intl.DateTimeFormat().resolvedOptions().timeZone, []);
  // The view's tasks by id, each as the view gives it and once, as the order holds it: the rows
  // drawn are those holding one of them, and none until the reads have answered, or until only
  // the steps read stands failed (`slots/view-plan.tsx`).
  const drawsRows = reads.state === "answered" || (reads.state === "failed" && reads.held);
  const inView = useMemo(() => {
    const held = new Map<string, TreeNode>();
    if (!drawsRows) return held;
    for (const node of root.children) if (!held.has(node.id)) held.set(node.id, node);
    return held;
  }, [drawsRows, root]);
  // Whether the chart draws the row of `key`: a task's where the view holds it, and a row that
  // no task stands behind while no words filter is on.
  const draws = useCallback(
    (key: string) => (tasks.has(key) ? inView.has(key) : drawsRows && !filtered),
    [drawsRows, filtered, inView, tasks]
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
  // The steps, in the plan's order, with the tasks of a cycle at the cycle's place: the view's
  // tasks alone. Each row is its task as the filter's view gives it: its `needs` chips carry the
  // tree's names - the needed task's first line, and the page's word for its kind where that
  // task holds no words - which are the names the chart draws for the same needs (`needsChip`),
  // so the switch changes the drawing alone. Each row carries the estimate the chart draws in its
  // facts (`estimateFact`).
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
  // The node the address names, and the one the view has put the focus on or the reader went
  // past with a press of the switch: the address's node takes the focus while the two differ.
  const revealed = tree.reveal?.at(-1)?.id;
  const [taken, setTaken] = useState<string | undefined>(undefined);
  const landing = revealed !== undefined && revealed !== taken;
  const show = (next: boolean): void => {
    setTaken(revealed);
    setSteps(next);
  };
  // A view with no row to draw - none in the view, or the reads not yet answered - draws no
  // switch, having nothing to switch between, and draws its own tree (below), with the line the
  // slot hands on (`emptyLine`) once the reads have answered. A view with no task but a row of
  // Legion's run draws the switch and that row. The chart draws one line for each entry, in their
  // order, holding the entry's own rows (`planChart`), so the entries say which rows it draws.
  const empty = !entries.some((entry) =>
    entry.kind === "row" ? draws(entry.row.key) : entry.rows.some((row) => draws(row.key))
  );
  // The lines the body says over the tree: each read that failed before it first answered, in
  // the order the slot hands them on, then the names' line (`namesLine`), as the outline draws
  // it after the lines of the reads its rows come from (`outline-reads.ts`'s `useOutlineReads`).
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
  // Whether the empty tree says the view holds no task: once the reads have answered, in the
  // slot's line, which describes the tree.
  const saysEmpty = empty && drawsRows && emptyLine !== undefined;
  const emptyLineId = useId();
  // A copy of `FailedReadLine`'s ref callback (`slots/failed-read-line.tsx`), for a box that is
  // no failed line: when the empty tree leaves the page with the focus on it - a reader rested
  // there, then tasks came - it calls the failed-line context (`FailedLineLeaves`) as a failed
  // line leaving with the focus does, and leans on the stage's order of fallbacks for that line
  // (`slots/stage.tsx`'s `StageBox`) to put the focus back in the view: on the tree's tab-stop
  // row, since no Retry is left once tasks came. It stays a copy until that ref callback is
  // exported for other boxes.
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

  // The chart's handlers, the issue page's, as the outline's are. The focus on a task's row puts
  // its task in Details by the outline's own facts of it (`focusedNodeOf`: who wrote it, the item
  // it is, its address, its state, its first line as its title, its kind), so a step's facts in
  // Details are the same in the chart and under "Steps"; a row that no task stands behind puts the
  // issue's own facts back. Enter on a task's row goes to it in the conversation, where it is
  // edited, and on any other row nowhere.
  const navigate = useNavigate();
  const setFocusedNode = useSetFocusedNode();
  const focusRow = (key: string): void => {
    const task = tasks.get(key);
    setFocusedNode(task === undefined ? undefined : focusedNodeOf(task));
  };
  const enterRow = (key: string): void => {
    const task = tasks.get(key);
    const path = task === undefined ? undefined : conversationPath(task);
    if (path !== undefined) navigate(path);
  };
  // A task's row carries its node's marks, so the page's `[data-node-row]` readers (`t p`,
  // Details) reach it as any row, and a row that no task stands behind its key.
  const rowMarks = (key: string): Readonly<Record<string, string>> => {
    const task = tasks.get(key);
    return {
      "data-node-id": key,
      "data-node-row": "",
      ...(task === undefined ? {} : { "data-node-type": task.type }),
    };
  };
  // Each row's words: a task's own line; Legion's run in the page's words, and any other Legion
  // task by its id.
  const label = (row: GanttRow): ReactNode => {
    const task = tasks.get(row.key);
    if (task !== undefined) return <TaskLine task={task} />;
    return (
      <span {...(row.label === PLAN_WORDS.legion_run ? pageChrome : authorText)}>{row.label}</span>
    );
  };

  const drawnBody = (
    <div
      className="mt-3 mb-[120px] flex w-full min-w-0 flex-col max-[761px]:mt-0"
      data-plan-body=""
    >
      {/* Each line, one in the page's words with a Retry that asks its read alone again, over
          the tree (`FailedReadLine`), each in an element that names its read. The stage the view
          is drawn in keeps the focus in the view when a line leaves with the focus in it, and
          hands a focus on the empty tree to a Retry or to the rows once they come
          (`slots/stage.tsx`). */}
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
          nothing to switch between. The box is 22 px under the view row, and 10 px at 760 px
          and below, as the prototype's `.plan` is: the issue's column already stands 10 px
          under the row (`pt-2.5` of `[data-testid="issue-column"]`), so the box adds 12 px, and
          nothing at 760 px and below. The 120 px above the page's foot are the box's, so the
          steps keep them as the chart does. */}
      {empty ? null : (
        // biome-ignore lint/a11y/useSemanticElements: two toggles of one control; a fieldset would draw a frame the picture has none of.
        <div
          aria-label={PRESET_NAMES.plan}
          className="mb-2.5 flex min-w-0 flex-wrap gap-1.5"
          data-plan-switch=""
          role="group"
        >
          <Chip
            hooks={{ "data-plan-view": "chart" }}
            onClick={() => show(false)}
            pageShape="pill"
            selected={!steps}
          >
            <span {...pageChrome}>{PLAN_WORDS.chart}</span>
          </Chip>
          <Chip
            hooks={{ "data-plan-view": "steps" }}
            onClick={() => show(true)}
            pageShape="pill"
            selected={steps}
          >
            <span {...pageChrome}>{PLAN_WORDS.steps}</span>
          </Chip>
        </div>
      )}
      {empty ? (
        // Where the view holds no row to draw its tree is its own, in the box `IssueTree` draws
        // its tree in and under the outline's name, which is how `t p` finds it
        // (`useIssueKeymap.ts`'s `reachPart`): it holds nothing, and once the reads have
        // answered the empty line stands under it, as `IssueTree` draws that line, and describes
        // it. `IssueTree`'s tree takes no focus; this one does, so the chord and the stage have a
        // tree in the view to put the focus on. It reads busy while a read is out, still waiting
        // for its first answer or running again (`PlanReads`' `out`), and not while each read
        // not yet answered is refused and waits, for its Retry or for the network.
        <div className="mb-3 flex min-w-0 flex-col" ref={treeBox}>
          <div
            aria-busy={reads.state === "waiting" || (reads.state === "failed" && reads.out)}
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
        </div>
      ) : steps ? (
        <>
          {cycles.map((cycle) => (
            <CycleLine key={cycle.map((one) => one.id).join(" ")} tasks={cycle} />
          ))}
          {/* The tree takes the address's node only while the view has not: drawn after a
              press of the switch, it leaves the focus on the button pressed. */}
          <IssueTree
            {...tree}
            focusReveal={tree.focusReveal && landing}
            published={published}
            root={ordered}
          />
        </>
      ) : (
        <PlanChart
          {...(tree.addressActs === undefined ? {} : { addressActs: tree.addressActs })}
          axisTicks={axisTicks}
          draws={draws}
          due={due}
          entries={entries}
          heading={PLAN_WORDS.steps}
          holdsEscape={tree.holdsEscape}
          land={landing ? revealed : undefined}
          onAxisTicks={setAxisTicks}
          onEnterRow={enterRow}
          onFocusRow={focusRow}
          onLanded={setTaken}
          placeRow={useRowOnScreen}
          releaseFocus={useChartRelease}
          renderCycle={(rows) => (
            <CycleLine inChart tasks={rows.flatMap((row) => tasks.get(row.key) ?? [])} />
          )}
          renderFacts={(row) => {
            const task = tasks.get(row.key);
            return task === undefined ? (
              <EstimateWords minutes={row.estimate} />
            ) : (
              <TaskFacts row={row} task={task} tasks={tasks} />
            );
          }}
          renderLabel={label}
          reveal={revealed}
          rowMarks={rowMarks}
          third={{
            heading: PLAN_WORDS.serves,
            render: (row) => {
              const task = tasks.get(row.key);
              return task === undefined ? null : (
                <TaskServes readings={published.readings} task={task} />
              );
            },
          }}
          timeZone={timeZone}
        />
      )}
    </div>
  );
  return <PublishedReferenceNames published={published}>{drawnBody}</PublishedReferenceNames>;
}

/**
 * The Plan view's chart (`GanttChart`) of `entries` at now, taken each minute (`useMinute`), in
 * the reader's zone, with as many ticks as its axis column allows: `axisTicks`, and 12 until the
 * chart says and where it draws no axis column. The body draws it only where it draws the chart,
 * so the minute's timer and its render reach the chart alone, and not the body under Steps,
 * while its reads are out, or on an empty view.
 *
 * An address that names a task puts the focus on its row, a cycle's included, and holds the row
 * on screen until the reader acts, by the outline's own landing (`IssueTree.tsx`'s `landOnRow`):
 * the rows around it are still arriving and push it down the page. The hold is the chart's, and
 * ends as it leaves the page. The landing takes the following's acts (`addressActs`), including
 * the frame before focus; see the module doc of `components/focus-place.ts`.
 */
function PlanChart({
  addressActs,
  axisTicks,
  due,
  entries,
  onLanded,
  ...chart
}: Omit<GanttChartProps, "layout" | "onLand"> & {
  readonly addressActs?: RefObject<AbortController | undefined>;
  /** How many ticks the chart's axis column allows, where the chart has said. */
  readonly axisTicks: number | undefined;
  /** The issue's due date, `YYYY-MM-DD`, where it has one. */
  readonly due: string | undefined;
  /** The chart's rows in their order (`planOrder`). */
  readonly entries: readonly GanttEntry[];
  /** Says the address's node has taken the focus. */
  readonly onLanded: (key: string) => void;
}): ReactNode {
  const now = useMinute();
  const { timeZone } = chart;
  const layout = useMemo(
    () => planChart(entries, { due, now, ticks: axisTicks ?? 12, timeZone }),
    [axisTicks, due, entries, now, timeZone]
  );
  const landingHold = useRef<AbortController | undefined>(undefined);
  useEffect(() => () => landingHold.current?.abort(), []);
  const land = useCallback(
    (row: HTMLElement, key: string) => {
      onLanded(key);
      landOnRow(row, landingHold, undefined, addressActs?.current?.signal);
    },
    [addressActs, onLanded]
  );
  return <GanttChart {...chart} layout={layout} onLand={land} />;
}

/** The chart's release of its focused row, the outline's own (`IssueTree.tsx`'s
 *  `useReleaseFocus`), which the chart calls once with its own leave: the focus leaving the chart
 *  with no press under way runs `leave` at once, and a press that takes it elsewhere runs it once
 *  that press has ended, unless the focus is back in the chart by then, and Details goes back to
 *  the issue's own facts as the focus leaves. The chart edits no row (Enter goes to the
 *  conversation), so no edit holds the focus. */
function useChartRelease(onLeave: () => void) {
  return useReleaseFocus({ editing: false, onLeave });
}

/** What the body says of each read that failed before it first answered: the outline's own
 *  words for that read, since the outline reads the same blocks and draws the same failure on
 *  load (`useIssueTree.ts`), the plan for the plan document's blocks, which hold its tasks, and
 *  the spec for the spec's blocks, which hold the statements; and the steps read's own line, for
 *  the runs Legion recorded. */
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

/** An estimate as the chart's facts draw it (`estimateWords`): "No estimate" is the page's own
 *  words, and an estimate's minutes and hours are a value (`authorText`), as a fact's value is
 *  (`NodeFacts.tsx`). */
function EstimateWords({ minutes }: { minutes: number | undefined }): ReactNode {
  return minutes === undefined ? (
    <span {...pageChrome}>{PLAN_WORDS.no_estimate}</span>
  ) : (
    <span {...authorText}>{estimateWords(minutes)}</span>
  );
}

/** The estimate a step's row draws in its body under Steps, which the chart draws in the row's
 *  facts: its size in words (`estimateWords`), or "No estimate" where it holds none. */
function estimateFact(minutes: number | undefined): NodeFact {
  return minutes === undefined
    ? { draw: "word", name: "size", value: PLAN_WORDS.no_estimate }
    : { draw: "text", name: "size", value: estimateWords(minutes) };
}

/** One cycle, as one line that lists the tasks in it, each a link that lands on that task.
 *  The line is the prototype's own line above the plan (`.psum`, proto-v3.html :490).
 *
 *  In the chart the line is a row of the tree, which is one stop of Tab, so its links take
 *  none and `f` reaches them. Above the steps it is outside the tree, so its links take Tab as
 *  any link does: a task of a cycle is reached by the keyboard in both drawings. */
function CycleLine({
  inChart = false,
  tasks,
}: {
  inChart?: boolean;
  tasks: readonly TreeNode[];
}): ReactNode {
  return (
    <p
      className={`mb-2.5 flex min-w-0 flex-wrap items-baseline gap-x-2 text-sm leading-5 ${pageMutedText}`}
      data-plan-cycle=""
    >
      <span {...pageChrome}>{PLAN_WORDS.cycle}</span>
      {tasks.map((task) => (
        <TaskLink inChart={inChart} key={task.id} task={task} />
      ))}
    </p>
  );
}

/** The task's one line, the line the page draws for it wherever it draws one and the label of
 *  its row in the chart: the node's own one line, read as the outline reads the same node's
 *  folded line (`node-line.tsx`'s `useNodeLine`): its first block that holds words, so a heading
 *  is never run into the paragraph after it, cut by R1's first-line rule with an ellipsis where
 *  the cut falls inside a sentence, and a reference in it read by its target's name once the
 *  page's batched read names it and as the words its author wrote until then (R8), as the task's
 *  row under Steps reads it, so the switch changes the drawing alone. It is the node's own line,
 *  not a title over one record: the line the names store projects beside the task's name, in
 *  which a reference reads as its short form, names the task in a `needs` chip pointing at it
 *  (`chipLine`), as a tie's chip names it under Steps. A task that holds no words is named by the
 *  page's word for its kind, never by its id (`lineOrKindWord`), and every task by nothing until
 *  the projection answers, one pre-paint commit on a page whose engine is loaded. The marks say
 *  whose words the line is: the author's, or the page's own for a task that holds none. `reads`
 *  draws nothing, and the caller mounts it where it draws the line. */
function useTaskLine(task: TreeNode): {
  readonly marks: Readonly<Record<string, string>>;
  readonly reads: ReactNode;
  readonly words: string;
} {
  const { line, reads } = useNodeLine(task, { surface: "plan-task-line" });
  return {
    marks: line === "" ? pageChrome : authorText,
    reads,
    words: lineOrKindWord(line, task.type),
  };
}

/** A task's line (`useTaskLine`) in the marks that say whose words it is: the label of its row
 *  in the chart, and the row a row that waits on it names. */
function TaskLine({ task }: { task: TreeNode }): ReactNode {
  const line = useTaskLine(task);
  return (
    <span {...line.marks}>
      {line.reads}
      {line.words}
    </span>
  );
}

/** The words the chart names a chip's target by - a need's, and a statement's a step serves - as
 *  a tie's chip names it (`NodeRow.tsx`'s `Chip`): a block whose words the chip's reading holds by
 *  the line the names store projects from that reading (`namesBlockByLine`,
 *  `KnownReferences.lines`), and any other target by the name the store holds for it - a task or
 *  a statement whose words hold none by the page's word for its kind (`target-naming.ts`'s
 *  `treeContext`) - each cut as a chip cuts it (`chipName`). Nothing for a chip the tree has not
 *  named (no `reading`), and nothing while the store holds no name for it. The reading list's
 *  `node-row-chip` (`DISPATCH_READING_SURFACES`) says why a chip draws its words so. */
function chipLine(
  chip: Pick<NodeChip, "reading" | "ref"> | undefined,
  { lines, names }: KnownReferences
): string {
  if (chip?.reading === undefined) return "";
  const route = parseNodeReference(chip.ref);
  const name = namesBlockByLine(route, chip.reading) ? lines.get(chip.ref) : names.get(chip.ref);
  return name === undefined ? "" : chipName(route, name);
}

/** One task of a cycle, by its own first line, as the link a reader follows to it where its
 *  address names a page (`referenceHref`): in no tab order of its own where the line is a row of
 *  the chart (`CycleLine`). */
function TaskLink({ inChart, task }: { inChart: boolean; task: TreeNode }): ReactNode {
  const route = task.reference === undefined ? undefined : parseNodeReference(task.reference);
  const href = route === undefined ? undefined : referenceHref(route);
  const line = useTaskLine(task);
  return href === undefined ? (
    <span className="min-w-0 break-words" {...line.marks}>
      {line.reads}
      {line.words}
    </span>
  ) : (
    <Link
      className={`dispatch-inline-link min-w-0 break-words underline decoration-page-hair underline-offset-[3px] ${pageMutedText}`}
      {...(inChart ? { tabIndex: -1 } : {})}
      to={href}
      {...line.marks}
    >
      {line.reads}
      {line.words}
    </Link>
  );
}

/**
 * A task's facts in the chart: its estimate in words, or "No estimate" (`EstimateWords`), and what
 * it needs, each by the task's own `needs` chip for it (`needsChip`), as the tree names it and the
 * steps' row draws it, in the needed task's marks: the author's words, or the page's own where
 * that task holds none, since the tree names it then by its kind's word. A chip the tree has not
 * named, or names by no words, names no task, so the row draws no need for it, names none from
 * the needed task's own node, and draws "· needs" only before a need it draws. The arrows are the
 * chart's, and join two drawn rows whatever the names.
 */
function TaskFacts({
  row,
  task,
  tasks,
}: {
  row: GanttRow;
  task: TreeNode;
  tasks: ReadonlyMap<string, TreeNode>;
}): ReactNode {
  const known = useKnownReferences();
  const needs = neededIds(task).flatMap((id) => {
    const needed = tasks.get(id);
    if (needed === undefined) return [];
    const words = chipLine(needsChip(task, needed), known);
    const marks =
      needed.reference !== undefined && known.lines.has(needed.reference) ? authorText : pageChrome;
    return words === "" ? [] : [{ marks, needed, words }];
  });
  return (
    <>
      <EstimateWords minutes={row.estimate} />
      {needs.length === 0 ? null : (
        <>
          <span {...pageChrome}>· {PLAN_WORDS.needs}</span>
          {needs.map(({ marks, needed, words }) => (
            <span data-plan-need={needed.id} key={needed.id} {...marks}>
              {words}
            </span>
          ))}
        </>
      )}
    </>
  );
}

/**
 * The statements a task serves, each a chip, in the chart's third column: the parent the filter
 * draws as no row, where it is a statement, and each statement the task is also under. The parent
 * is drawn as a chip beside those, not as a row's text line, so it is named as they are and not
 * through `node-line.tsx`'s `NodeParentLine`, which draws a parent as the text line of a row: each
 * as the row's needs are named (`chipLine`), so as a tie's chip names it - by the line the names
 * store projects from the reading the page published for it where that reading holds words, and
 * by the page's word for its kind where it holds none - a reference inside the line read as its
 * short form, since a name inside a name resolves nothing. The tree draws the parent no chip, so
 * the parent is named by its address and the reading the page published for it (`readings`),
 * which is the reading the tree's chip of it carries. One the store holds no name for yet, one the
 * page published no reading for, and a parent the model gives no address, are named by nothing,
 * as a chip draws nothing until its name comes.
 *
 * Each chip's React key is unique within the task and the same on every render. Two chips of one
 * task can carry the same reference: the server refuses a pointer named twice only by its raw
 * value, so two written differently can name one statement. A chip is keyed by its reference,
 * which every chip drawn has, and a repeat of that key by the count of chips before it that hold
 * it: `ref:` begins the first, and a count and a space begin each repeat, so no repeat takes
 * another chip's key.
 */
function TaskServes({
  readings,
  task,
}: {
  /** How the page names each target its batched read answered (`PublishedReferences.readings`):
   *  the reading the statement the row is drawn under is named by, as the tree's chip of it would
   *  carry it (`target-naming.ts`'s `targetNaming`). */
  readings: PublishedReferences["readings"];
  task: TreeNode;
}): ReactNode {
  const known = useKnownReferences();
  const keyed = new Map<string, number>();
  const parent = task.parentLine;
  const serves = [
    ...(parent?.type !== "requirement" || parent.reference === undefined
      ? []
      : [{ reading: readings.get(parent.reference), ref: parent.reference }]),
    ...task.alsoUnder,
  ]
    .flatMap((chip) => {
      const line = chipLine(chip, known);
      return line === ""
        ? []
        : [{ line, reference: chip.ref, route: parseNodeReference(chip.ref) }];
    })
    .map((one) => {
      const base = `ref:${one.reference}`;
      const before = keyed.get(base) ?? 0;
      keyed.set(base, before + 1);
      return { ...one, key: before === 0 ? base : `${before} ${base}` };
    });
  return serves.map((one) => {
    const href = one.route === undefined ? undefined : referenceHref(one.route);
    // The chip is a box of its own, `data-plan-serve` for either kind, which draws its border and
    // padding and wraps a long first word inside the column rather than run past it. A linked
    // chip's link inside it draws none: below 1280 px a `dispatch-inline-link` takes 6 px of
    // padding above and below (`styles.css`), which an inline link inside the box's 18 px line
    // takes without growing the box. The chip draws a border and padding around its link, so the
    // link is stretched over the whole box, its border included (the link's `::after`, laid over
    // the box it is `relative` to): a press anywhere on the chip opens the statement, where a
    // press on its edge would land on the row and give the row the focus.
    const look = `min-w-0 rounded-[5px] border px-1.5 text-xs leading-[18px] font-semibold text-page-statement [overflow-wrap:anywhere] ${pageHairBorder}`;
    return href === undefined ? (
      <span className={look} data-plan-serve="" key={one.key} {...authorText}>
        {one.line}
      </span>
    ) : (
      <span className={`relative ${look}`} data-plan-serve="" key={one.key}>
        <Link
          className="dispatch-inline-link after:absolute after:-inset-px after:content-['']"
          tabIndex={-1}
          to={href}
          {...authorText}
        >
          {one.line}
        </Link>
      </span>
    );
  });
}
