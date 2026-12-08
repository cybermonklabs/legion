import { useQueries } from "@tanstack/react-query";
import { type ComponentProps, type ReactNode, useId, useMemo, useRef, useState } from "react";

import { artifactBlocksQuery } from "../../../api/queries";
import { Chip, ChipSegments } from "../../../components/Chip";
import { textMutedOnCanvas } from "../../../theme/classes";
import { pageMutedText } from "../../../theme/shell-classes";
import { PublishedReferenceNames, type PublishedReferences } from "../../refs/reference-names";
import {
  type HeadingGroups,
  type HeadingWords,
  nodeHeadingWords,
  useOfferHeadings,
} from "../heading-groups";
import { IssueTree } from "../IssueTree";
import { heldBy, type TreeNode } from "../issue-tree";
import type { FailedRead, OutlineReads } from "../outline-reads";
import { authorText, pageChrome } from "../page-structure";
import {
  CONTROL_LABELS,
  FILTER_SIGNAL_WORDS,
  PLAN_WORDS,
  PRESET_NAMES,
  STATE_LINES,
} from "../page-words";
import { useStandingRow } from "../readers-row-landing";
import { useOfferDrawings } from "../readers-row-record";
import { NamedFailedReadLines } from "../slots/failed-read-line";
import { useFollowing } from "../slots/following";
import { useAddressLanding, useAddressStop } from "../spec-filter/address-landing";
import { CycleLine, cycleIds, PlanChart, rowHolding } from "./PlanChart";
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
 * The return record's row, else the task the address names, takes the focus once per following
 * for the whole view. That landing is held here rather than in either drawing, since each is
 * drawn anew at every press of the switch: "Chart" or "Steps" is the reader taking over and leaves
 * the focus on the button pressed. Held by the chart, the address would take the focus back
 * from "Chart" each time the chart is drawn again.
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
  readersRow,
  readsSettled = true,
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
  const body = useRef<HTMLDivElement | null>(null);
  const following = useFollowing();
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
  // A chart cycle is one drawing, but it can stand for any of its tasks (`rowHolding`). Steps
  // draw each task separately. The standing row is chosen once per following, not on live loss.
  const drawingIds = useMemo(() => {
    if (steps) return new Set(ordered.children.map(({ id }) => id));
    return new Set(
      chart.rows.flatMap((row) => {
        const tasks = row.kind === "bar" ? [row.task] : row.tasks;
        return tasks.some(({ id }) => inView.has(id)) ? tasks.map(({ id }) => id) : [];
      })
    );
  }, [chart, inView, ordered, steps]);
  const had = useStandingRow({
    acts: tree.addressActs,
    draws: ({ id }) => drawingIds.has(id),
    record: readersRow,
    settled: readsSettled,
    tree: body,
  });
  // A complete return record owns this visit. Losing its row to a live update must not start
  // a second landing on the address's original task (decision 645).
  const revealed =
    readersRow?.readerPlace === undefined
      ? (had?.readerRow ?? tree.reveal?.at(-1)?.id)
      : had?.readerRow;
  // A press of the drawing switch consumes only this following's landing. A later Back or
  // Forward is another visit, even when it returns to the same task and history key.
  const [taken, setTaken] = useState<{ readonly following: string }>();
  if (taken !== undefined && taken.following !== following) setTaken(undefined);
  const landing =
    tree.focusReveal && readsSettled && taken?.following !== following ? revealed : undefined;
  const addressStop = useAddressStop(tree.addressActs, landing);
  const drawings = useMemo(
    () => (steps ? ordered.children.map(({ id }) => ({ id })) : undefined),
    [ordered, steps]
  );
  useOfferDrawings(drawings);
  const drawn = useMemo(() => [...drawingIds].join(" "), [drawingIds]);
  const landingHold = useAddressLanding({
    acts: tree.addressActs,
    drawn,
    findRow: steps ? undefined : rowHolding,
    id: landing,
    readerRow: had,
    tree: body,
  });
  const show = (next: boolean): void => {
    landingHold.current?.abort();
    setTaken({ following });
    setSteps(next);
  };
  // A view with no task to draw - none in the view, or the reads not yet answered - draws no
  // header and no switch, having nothing to switch between, and draws its own tree (below),
  // with the line the slot hands on (`emptyLine`) once the reads have answered.
  const empty = inView.size === 0;
  // The groups the heading line under the view row names under Steps (design part 5.5): each
  // step, by its place in the plan and its first line, or the page's word for its kind where it
  // holds no words. The chart is one line a step already, and offers none, so none are built
  // while it is drawn.
  const places = useMemo(() => chartPlaces(chart.rows), [chart]);
  const headings = useMemo<HeadingGroups | undefined>(
    () =>
      !steps || empty
        ? undefined
        : {
            heads: STEP_HEADS,
            idOf: (head) => head.dataset.nodeId,
            words: new Map(
              ordered.children.map((task): [string, HeadingWords] => {
                const place = places.get(task.id);
                return [
                  task.id,
                  {
                    ...nodeHeadingWords(task),
                    ...(place === undefined ? {} : { lead: String(place) }),
                  },
                ];
              })
            ),
          },
    [empty, ordered, places, steps]
  );
  useOfferHeadings(headings);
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
  const drawnBody = (
    <div
      className="mt-3 mb-[120px] flex w-full min-w-0 flex-col max-[761px]:mt-0"
      data-plan-body=""
      ref={body}
    >
      {/* Each line, one in the page's words with a Retry that asks its read alone again, over
          the tree (`FailedReadLine`), each in an element that names its read. A line the
          reader's own Retry takes away with the focus in it hands the focus on inside the view,
          and one a read nobody asked for takes away leaves it on the page's body
          (`slots/stage.tsx`'s `StageBox`). */}
      <NamedFailedReadLines
        className="mb-2.5"
        lines={failedLines}
        nameAttribute="data-plan-unreadable"
      />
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
        <div className="mb-3 flex min-w-0 flex-col">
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
          {/* The containing view owns both drawings' landing, so switching draws no new one. */}
          <IssueTree
            {...tree}
            focusReveal={false}
            {...(addressStop === undefined ? {} : { initialStop: addressStop })}
            published={published}
            {...(had === undefined ? {} : { readersRow: had })}
            reveal={
              revealed === undefined
                ? undefined
                : [ordered, ...ordered.children.filter(({ id }) => id === revealed)]
            }
            root={ordered}
            trailUnderWords
          />
        </div>
      ) : (
        <PlanChart
          chart={chart}
          holdsEscape={tree.holdsEscape}
          inView={inView}
          initialStop={addressStop}
          places={places}
          readings={published.readings}
          readerRow={had}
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
 * control of two parts: the shared chip's segmented shape (`ChipSegments`, `Chip`'s
 * `pageShape="segment"`), each part a control of the page's height with its hit area by touch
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
      <ChipSegments aria-label={PRESET_NAMES.plan} hooks={{ "data-plan-switch": "" }}>
        <Chip
          hooks={{ ...pageChrome, "data-plan-view": "chart" }}
          onClick={() => onShow(false)}
          pageShape="segment"
          selected={!stepsShown}
        >
          {PLAN_WORDS.chart}
        </Chip>
        <Chip
          hooks={{ ...pageChrome, "data-plan-view": "steps" }}
          onClick={() => onShow(true)}
          pageShape="segment"
          selected={stepsShown}
        >
          {PLAN_WORDS.steps}
        </Chip>
      </ChipSegments>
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
