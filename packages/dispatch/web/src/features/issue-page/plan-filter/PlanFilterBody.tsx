import { useQueries } from "@tanstack/react-query";
import {
  type ComponentProps,
  type ReactNode,
  useCallback,
  useContext,
  useId,
  useMemo,
  useState,
} from "react";

import { artifactBlocksQuery } from "../../../api/queries";

import {
  pageControlHeight,
  pageControlHitArea,
  pageHairBorder,
  pagePaperBg,
  textMutedOnCanvas,
} from "../../../theme/classes";
import { focusVisibleRing, pageInkFill, pageMutedText } from "../../../theme/shell-classes";
import { PublishedReferenceNames, type PublishedReferences } from "../../refs/reference-names";
import { type HeadingGroups, type HeadingWords, useOfferHeadings } from "../heading-groups";
import { IssueTree } from "../IssueTree";
import { heldBy, lineWordsRaw, type TreeNode } from "../issue-tree";
import type { FailedRead, OutlineReads } from "../outline-reads";
import { authorText, pageChrome } from "../page-structure";
import {
  CONTROL_LABELS,
  FILTER_SIGNAL_WORDS,
  NODE_TYPE_NAMES,
  PLAN_WORDS,
  PRESET_NAMES,
  STATE_LINES,
  sentenceCase,
} from "../page-words";
import { FailedLineLeaves, FailedReadLine } from "../slots/failed-read-line";
import { CycleLine, cycleIds, PlanChart } from "./PlanChart";
import { chartPlaces, planChart, planOrder, taskDocumentIds, writtenOrder } from "./plan-order";

/** The two reads the Plan view is drawn from (`slots/view-plan.tsx`): the plan document's
 *  blocks, which are its tasks, and the spec's blocks, which are the statements a task serves. */
export type PlanRead = "plan" | "statements";

/** A read that failed before it first answered, with the press that asks that read alone again:
 *  whether it runs again (`retrying`), and which failure it is (`failure`), as the slot reads
 *  them (`slots/view-plan.tsx`). Those three mean what they mean on the outline's line
 *  (`outline-reads.ts`'s `FailedRead`); `read` says which of the view's two reads failed. */
export type PlanFailedRead = Pick<FailedRead, "failure" | "retry" | "retrying"> & {
  readonly read: PlanRead;
};

/** How the reads the body is drawn from stand: one still out, both answered, or one or both
 *  failed before they first answered, in the order the slot gives them (`slots/view-plan.tsx`). */
export type PlanReads =
  | { readonly state: "waiting" }
  | { readonly state: "answered" }
  | {
      readonly state: "failed";
      readonly failed: readonly PlanFailedRead[];
      /** Whether a read of the view's is still out, waiting for its first answer or running
       *  again: a refused read running again is out, and one that waits for its Retry or for the
       *  network is not. */
      readonly out: boolean;
    };

/** Each step's row under Steps, which the heading line under the view row names the step at
 *  the top of the column by (`heading-line.tsx`). */
const STEP_HEADS = '[data-plan-steps] [data-node-row][aria-level="1"]';

/**
 * The Plan filter's body (dispatch://INFRA-6968's design part 5.5, root R26).
 *
 * Its header counts the steps and the longest chain of steps that each need the one before
 * ("33 steps · longest chain 13"), and holds the one control of two parts that switches between
 * the chart and the ordered steps. It opens on the chart (`PlanChart.tsx`): one line for each
 * step in the plan's order, at every width. Under "Steps" the steps are the outline's own rows in
 * the same order (`IssueTree`): each task after every task in its `needs`, each row drawing the
 * task's words whole, 16 px from the next with a line between, and one line of links under them,
 * its size, the statement it serves - the parent the filter draws as no row - what it needs, its
 * other statements and its gaps (`trailUnderWords`); the heading line under the view row names
 * the step at the top of the column by its place and its first line (`useOfferHeadings`).
 *
 * Tasks that need each other can be given no place of their own, so the order gives the cycle
 * one place (`plan-order.ts`): the chart draws it there as one row that lists its tasks, and
 * the steps draw that line over the tree and the cycle's tasks as rows at its place, so a step
 * that waits on one of them stands after it and an address naming one lands on a row.
 *
 * The order and the chart's places are the whole plan's (`plan`, the Plan view with no words
 * filter on), and the view's own tasks (`root`) choose which places are drawn: a step where its
 * task is in the view, a cycle where any of its tasks is, and under Steps the view's tasks as
 * rows in that order. So under a words filter a drawn step keeps its place on the whole plan and
 * names every step it waits on that the plan holds, drawn or not.
 *
 * The node the address names takes the focus once per address for the whole view, which is
 * held here rather than in the chart or the tree, since each is drawn anew at every press of
 * the switch: a press on "Chart" or "Steps" is the reader taking over, and leaves the focus on
 * the button pressed. Held by the chart, the address would take the focus back from "Chart"
 * each time the chart is drawn again.
 *
 * What it draws while its reads are out or refused is the slot's rule (`slots/view-plan.tsx`).
 *
 * ## What the reads give, and what they do not
 *
 * - **The plan's own order** is the order the tasks are written in (`plan-order.ts`'s
 *   `writtenOrder`), read from the blocks of the plan document the page already holds
 *   (`useIssueTree.ts` reads them under the same key, so this costs no request): the filter's
 *   view hands the tasks over grouped by the statement each serves, which is the spec's order
 *   and not the plan's.
 * - **A step's place and what it waits on** are worked out here from the `needs` the plan
 *   document holds, since no read gives a task its place.
 * - **A step's size** is not held: the `plan_task` block declares none, so the plan holds no
 *   bar, and each row says why in its cell ("No estimate", "after 12"); the label then takes
 *   the rest of the row. The points of work and the longest path the pictures name need sizes,
 *   so the view draws neither.
 * - **A step's state** is drawn nowhere: the model holds none, so the page draws none, and the
 *   states the pictures show are made up.
 * - **Who carries a step out**, and a parent's children's tasks in its own Plan filter, are
 *   drawn nowhere: no read gives them.
 */
export function PlanFilterBody({
  emptyLine,
  namesLine,
  plan,
  published,
  reads,
  root,
  ...tree
}: ComponentProps<typeof IssueTree> & {
  /** The names' line while the page's names reads stand failed (`outline-reads.ts`'s
   *  `useOutlineReads`), the outline's own: its words and a Retry that asks those reads again, and
   *  none while they do not stand failed. Every reference the chart and the steps draw waits on
   *  those names (`published`), so while they stand failed each is drawn as its address or as
   *  nothing; the line says why. The body draws it over the tree after the lines of its own
   *  reads (`reads`), as the outline draws it after the lines of the reads its rows come from. */
  namesLine: OutlineReads["names"];
  /** The whole plan's tasks, as the Plan view gives them with no words filter on
   *  (`slots/view-plan.tsx`): the order and the chart's places are worked out from them, and
   *  `root`, the view, chooses which of those places are drawn. */
  plan: readonly TreeNode[];
  /** What the page publishes of its one batched names read (`useIssueTree.ts`'s `published`),
   *  which the body hands every row it draws, the chart's and the steps', in the render that
   *  draws it (`PublishedReferenceNames`), as the outline does (`IssueTree`'s `published`): a
   *  reference the page is asking for waits on the page's answer from a row's first render,
   *  rather than being read again by the row (R8). */
  published: PublishedReferences;
  /** How the plan's and the spec's blocks reads stand, which the body draws its tasks after. */
  reads: PlanReads;
}): ReactNode {
  // Which of the two the reader is looking at: the chart, which the filter opens on, or the
  // ordered steps.
  const [steps, setSteps] = useState(false);
  const { artifacts } = tree;
  // The documents the plan's tasks are blocks of, and each one's block ids in the order it is
  // written (`writtenOrder`): every task of the plan, so a words filter changes no task's place.
  // A document whose read has not answered is left out, so its tasks keep the places the view
  // gives them.
  const documentIds = useMemo(() => taskDocumentIds(plan, artifacts), [artifacts, plan]);
  // Observers that fetch nothing, by the slot's rule (`slots/view-plan.tsx`).
  const written = useQueries({
    combine: blockIdsOf,
    queries: documentIds.map((id) => ({ ...artifactBlocksQuery(id), enabled: false })),
  });
  const entries = useMemo(() => {
    const held = new Map<string, readonly string[]>();
    for (const [rank, id] of documentIds.entries()) {
      const blocks = written[rank];
      if (blocks !== undefined) held.set(id, blocks);
    }
    return planOrder(writtenOrder(plan, artifacts, held));
  }, [artifacts, documentIds, plan, written]);
  // The whole plan's chart: its rows in the plan's order, and how long its longest chain is.
  const chart = useMemo(() => planChart(entries), [entries]);
  // The view's tasks by id, each as the view gives it and once, as the order holds it: the
  // places drawn are those holding one of them, and none until the reads have answered
  // (`slots/view-plan.tsx`).
  const answered = reads.state === "answered";
  const inView = useMemo(() => {
    const held = new Map<string, TreeNode>();
    if (!answered) return held;
    for (const node of root.children) if (!held.has(node.id)) held.set(node.id, node);
    return held;
  }, [answered, root]);
  const cycles = useMemo(
    () =>
      entries.flatMap((entry) =>
        entry.kind === "cycle" && entry.tasks.some((task) => inView.has(task.id)) ? [entry] : []
      ),
    [entries, inView]
  );
  // The steps, in the plan's order, with the tasks of a cycle at the cycle's place: the view's
  // tasks alone. Each row is its task as the filter's view gives it: its `needs` chips carry the
  // tree's names - the needed task's first line, and the page's word for its kind where that
  // task holds no words - which are the names the chart's opened step draws for the same needs
  // (`needsChip`), so the switch changes the drawing alone.
  const ordered = useMemo(() => {
    const rows = entries
      .flatMap((entry) => (entry.kind === "step" ? [entry.task] : entry.tasks))
      .flatMap((task) => {
        const node = inView.get(task.id);
        return node === undefined ? [] : [node];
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
  // A view with no task to draw - none in the view, or the reads not yet answered - draws no
  // header and no switch, having nothing to switch between, and draws its own tree (below),
  // with the line the slot hands on (`emptyLine`) once the reads have answered.
  const empty = inView.size === 0;
  // The groups the heading line under the view row names under Steps (design part 5.5): each
  // step, by its place in the plan and its first line, or the page's word for its kind where it
  // holds no words. The chart is one line a step already, and offers none.
  const headings = useMemo<HeadingGroups>(() => {
    const places = chartPlaces(chart.rows);
    return {
      heads: STEP_HEADS,
      idOf: (head) => head.dataset.nodeId,
      words: new Map(
        ordered.children.map((task): [string, HeadingWords] => {
          const place = places.get(task.id);
          const words = lineWordsRaw(task);
          return [
            task.id,
            {
              counts: [],
              ...(place === undefined ? {} : { lead: String(place) }),
              ...(words === ""
                ? { pageWords: true, words: sentenceCase(NODE_TYPE_NAMES[task.type]) }
                : { words }),
            },
          ];
        })
      ),
    };
  }, [chart, ordered]);
  useOfferHeadings(steps && !empty ? headings : undefined);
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
  const saysEmpty = empty && answered && emptyLine !== undefined;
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
      {empty ? null : (
        <PlanHeader chain={chart.end} onShow={show} steps={inView.size} stepsShown={steps} />
      )}
      {empty ? (
        // Where the view holds no task to draw its tree is its own, in the box `IssueTree` draws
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
        <div className="flex min-w-0 flex-col" data-plan-steps="">
          {cycles.map((cycle) => (
            <CycleLine cycle={cycle} key={cycleIds(cycle.tasks)} />
          ))}
          {/* The tree takes the address's node only while the view has not: drawn after a
              press of the switch, it leaves the focus on the button pressed. */}
          <IssueTree
            {...tree}
            focusReveal={tree.focusReveal && landing}
            published={published}
            root={ordered}
            trailUnderWords
          />
        </div>
      ) : (
        <PlanChart
          chart={chart}
          holdsEscape={tree.holdsEscape}
          inView={inView}
          land={landing ? revealed : undefined}
          onLanded={setTaken}
          readings={published.readings}
          reveal={revealed}
        />
      )}
    </div>
  );
  return <PublishedReferenceNames published={published}>{drawnBody}</PublishedReferenceNames>;
}

/**
 * The view's header (design part 5.5): how many steps the view draws and how many steps the
 * plan's longest chain holds, each a step that needs the one before it, a cycle counted as one -
 * "33 steps · longest chain 13" - and the switch between the chart and the ordered steps, one
 * control of two parts: each part a control of the page's height with its hit area by touch
 * (design part 4), side by side in one frame. It scrolls away with the page.
 */
function PlanHeader({
  chain,
  onShow,
  steps,
  stepsShown,
}: {
  /** How many steps the plan's longest chain holds (`planChart`'s `end`). */
  chain: number;
  onShow: (steps: boolean) => void;
  /** How many steps the view draws. */
  steps: number;
  /** Whether the ordered steps are drawn, rather than the chart. */
  stepsShown: boolean;
}): ReactNode {
  const part = (pressed: boolean): string =>
    `inline-flex items-center rounded-full px-3 text-sm leading-5 font-semibold ${pageControlHeight} ${pageControlHitArea} ${focusVisibleRing} ${
      pressed ? pageInkFill : pageMutedText
    }`;
  return (
    <div
      className={`mb-3 flex min-w-0 flex-wrap items-center justify-between gap-x-3 gap-y-2 text-sm leading-5 ${pageMutedText}`}
      data-plan-header=""
      data-view-header=""
    >
      <p className="min-w-0" data-plan-count="">
        <span {...authorText}>{steps.toLocaleString()}</span>{" "}
        <span {...pageChrome}>{steps === 1 ? PLAN_WORDS.step : FILTER_SIGNAL_WORDS.steps}</span>{" "}
        <span {...pageChrome}>·</span> <span {...pageChrome}>{PLAN_WORDS.longest_chain}</span>{" "}
        <span {...authorText}>{chain.toLocaleString()}</span>
      </p>
      {/* biome-ignore lint/a11y/useSemanticElements: two toggles of one control; a fieldset would draw a frame of its own over the control's. */}
      <div
        aria-label={PRESET_NAMES.plan}
        className={`inline-flex shrink-0 rounded-full border ${pageHairBorder} ${pagePaperBg}`}
        data-plan-switch=""
        role="group"
      >
        <button
          aria-pressed={!stepsShown}
          className={part(!stepsShown)}
          data-plan-view="chart"
          onClick={() => onShow(false)}
          type="button"
          {...pageChrome}
        >
          {PLAN_WORDS.chart}
        </button>
        <button
          aria-pressed={stepsShown}
          className={part(stepsShown)}
          data-plan-view="steps"
          onClick={() => onShow(true)}
          type="button"
          {...pageChrome}
        >
          {PLAN_WORDS.steps}
        </button>
      </div>
    </div>
  );
}

/** What the body says of each read that failed before it first answered: the outline's own
 *  words for that read, since the outline reads the same blocks and draws the same failure on
 *  load (`outline-reads.ts`), the plan for the plan document's blocks, which hold its tasks, and
 *  the spec for the spec's blocks, which hold the statements. */
const UNREADABLE_LINES: Readonly<Record<PlanRead, string>> = {
  plan: STATE_LINES.plan_unreadable,
  statements: STATE_LINES.spec_unreadable,
};

/** Each document's block ids in the order they are written, or undefined while its read is
 *  out. It is one function for every render, so the reads' answer is one value until a read
 *  changes (`useQueries`' `combine`). */
function blockIdsOf(
  answers: readonly { readonly data?: readonly { readonly id: string }[] | undefined }[]
): readonly (readonly string[] | undefined)[] {
  return answers.map((answer) => answer.data?.map((block) => block.id));
}
