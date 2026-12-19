import { afterEach, beforeAll, expect, setSystemTime, spyOn, test } from "bun:test";
import { onlineManager, type QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, type RenderResult, render, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode, RefObject } from "react";
import { MemoryRouter, useLocation } from "react-router-dom";

import { displayTree } from "../../../__tests__/display-trees";
import { jump, onFakeClock, tick } from "../../../__tests__/fake-clock";
import { nextFrame } from "../../../__tests__/frames";
import { api } from "../../../__tests__/shared-api";
import {
  artifactBlocksQuery,
  issueAsksQuery,
  issueCoverageQuery,
  issueResultsQuery,
  issueStepsQuery,
  whoAmIQuery,
} from "../../../api/queries";
import { DispatchQueryClient } from "../../../api/query-client";
import { refreshQueries } from "../../../api/query-refresh";
import type { Artifact, ArtifactBlock, IssueDetails, IssueSteps } from "../../../api/types";
import { abortOnReaderAct } from "../../../components/reader-acts";
import { pageFocusedRow } from "../../../theme/classes";
import { issueDecisionsQuery } from "../../doc/spec-marks";
import { MarginProvider } from "../../margin/margin-context";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import type { IssueRoute } from "../../refs/page-routes";
import { type PublishedReferences, ReferenceNamesProvider } from "../../refs/reference-names";
import { KeymapProvider } from "../../shell/KeymapProvider";
import { appKeymap, useKeymapScope } from "../../shell/keymap";
import { focusPageMain } from "../../shell/roving";
import { stepRecord } from "../../steps/step-record-fixture";
import { artifact, issueDetails } from "../decisions-filter/decisions-fixtures";
import { conversationPath } from "../decisions-filter/decisions-parts";
import { firstLineOf } from "../first-line";
import { FocusedNodeProvider, useFocusedNode } from "../focused-node";
import type { IssueTreeReads, NodeChip, ParentLine, TreeNode } from "../issue-tree";
import { FirstLine } from "../node-line";
import {
  BLOCK_ATTRIBUTE_LABELS,
  CONTROL_LABELS,
  EMPTY_STATE_LINES,
  NODE_TYPE_NAMES,
  type NodeType,
  nodeFactLabel,
  PLAN_WORDS,
  STATE_LINES,
} from "../page-words";
import {
  blockReads,
  Publisher,
  publishedChips,
  publishedNames,
  publishingNames,
} from "../projection-fixture";
import { ProvidersSlot } from "../slots/providers";
import { ViewStage } from "../slots/stage";
import { ViewPlanSlot } from "../slots/view-plan";
import { blockNodeId } from "../statement-rules";
import { treeContext } from "../target-naming";
import { NO_FAILED_READS } from "../tree-read-state";
import { treeEnterKey } from "../useTreeKeymap";
import { axisTicksFor, GanttChart } from "./GanttChart";
import { SHAPE_MIN_WIDTH, spanStyle } from "./GanttTimeMarks";
import { PlanFilterBody, type PlanRead, type PlanReads } from "./PlanFilterBody";
import { type GanttRow, planChart, planOrder } from "./plan-order";

/**
 * What the Plan filter's body draws: it opens on the Gantt chart (`GanttChart.tsx`) - one row per
 * step, its planned bar as long as its estimate and starting where every step it needs ends, its
 * actual bar from Legion's step records, each row saying its estimate or that it holds none, what
 * it needs and what it serves - and one control switches to the ordered steps, which are the
 * outline's own rows; a cycle is one line that lists its tasks.
 *
 * The nodes are built as `presets.ts`'s `filterView` leaves them for the Plan filter: each task
 * a row of its own, the statement it serves its parent line, and any further statement a chip
 * naming what it is also under; and each chip carries the reading the tree names its target by,
 * made by the page's own rule (`tree-drafts.ts`'s `treeContext`) from the reads the page names
 * the tasks and the statements from (`planReads`). The body is drawn under the names store, with
 * what the page publishes for those tasks, their statements and their chips, by that rule too
 * (`publishedPlan`): the view draws the names the store projects from it and names no edge
 * itself. A task's estimate is the `size` attribute of its block in the plan's blocks read, which
 * a case holds in the query client under that read's key (`renderBody`'s `sizes`).
 *
 * Some cases draw the Plan view's slot itself (`slots/view-plan.tsx`), over a query client that
 * holds the reads the issue's tree is built from, for what the slot hands the body as the reads
 * change: the body kept mounted, a refused read's line and Retry, the estimates once the plan's
 * blocks answer, the steps read and its line, and the due date.
 */

const KEY = "CORE-1";
const PLAN = "plan-md";
const SPEC = "spec-md";

/** happy-dom answers every media query against its own window; the tree reads one to tell the
 *  width it is read at (`IssueTree.tsx`'s `ZOOMED_TREE_QUERY`), so a test sets it. */
function setViewport(width: number): void {
  window.matchMedia = ((query: string) => {
    const max = /max-width:\s*([\d.]+)px/.exec(query)?.[1];
    const min = /min-width:\s*([\d.]+)rem/.exec(query)?.[1];
    const matched =
      max !== undefined ? width <= Number(max) : min !== undefined && width >= Number(min) * 16;
    return {
      addEventListener: () => {},
      addListener: () => {},
      dispatchEvent: () => true,
      matches: query.startsWith("not all and ") ? !matched : matched,
      media: query,
      onchange: null,
      removeEventListener: () => {},
      removeListener: () => {},
    } as MediaQueryList;
  }) as typeof window.matchMedia;
}

const originalMatchMedia = window.matchMedia;
afterEach(() => {
  window.matchMedia = originalMatchMedia;
});

// The steps are the outline's rows, whose chips draw nothing until the markdown engine has
// answered (`NodeRow.tsx`'s `Chip`): loaded once before the tests, as the row's own tests load
// it, so a reading of a chip under Steps reads the chip and not the engine's first load.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

function taskRef(blockId: string): string {
  return `dispatch://${KEY}/artifact/${PLAN}#b-${blockId}`;
}

/** The chip the tree draws for one `needs` pointer of a task's block (`tree-drafts.ts`'s
 *  `placeBlocks`), under the attribute's own word; `issue` names it as the tree names the task it
 *  points at, once a test has built every task. */
function need(blockId: string): NodeChip {
  return {
    answered: true,
    gone: false,
    label: BLOCK_ATTRIBUTE_LABELS.needs,
    ref: taskRef(blockId),
  };
}

/** One statement, as a task's row holds the parent the filter draws as no row: its words, and
 *  the server's reading of them, which a line under Steps is projected from. */
function serves(blockId: string, words: string): ParentLine {
  const tree = displayTree(words);
  return {
    id: blockNodeId(SPEC, blockId),
    reference: `dispatch://${KEY}/spec#b-${blockId}`,
    text: words,
    ...(tree === undefined ? {} : { tree }),
    type: "requirement",
  };
}

/** The reads the page names `nodes` from (`blockReads`): the issue's read, which holds the spec
 *  and the plan (`issueRead`); the server's reading of each node's words, the node's own where
 *  it holds one, as a statement does (`serves`), and that of its text where it holds none, since
 *  the server sends one for every block it answers for; and each of `gone` answered as gone, as
 *  the read answers for a block a write removed. */
function planReads(
  nodes: readonly (ParentLine | TreeNode)[],
  gone: readonly string[] = []
): IssueTreeReads {
  const reads = blockReads(
    issueRead(),
    nodes.map((one) => ({ ...one, tree: one.tree ?? displayTree(one.text) }))
  );
  return {
    ...reads,
    targets: [
      ...(reads.targets ?? []),
      ...gone.map((ref) => ({ gone: true, kind: "block", name: "", ref })),
    ],
  };
}

/** The reads the page names a plan's `tasks` from (`planReads`): each task, each statement a
 *  task serves as its parent, and each task a chip of theirs points at that none of them is,
 *  which the read answers gone. */
function tasksReads(tasks: readonly TreeNode[]): IssueTreeReads {
  const held = new Set(tasks.map((one) => one.reference));
  return planReads(
    tasks.flatMap((one) => (one.parentLine === undefined ? [one] : [one, one.parentLine])),
    tasks.flatMap((one) => one.chips.map((chip) => chip.ref)).filter((ref) => !held.has(ref))
  );
}

/** The chip of `statement` on a task that is also under it, as the tree names the statement
 *  (`treeContext`'s `chipOf`) from the reads the page names it from (`planReads`). */
function alsoUnder(statement: ParentLine): NodeChip {
  return treeContext(planReads([statement])).chipOf(statement.reference ?? "");
}

/** One plan task, by its block id: what it needs, by their block ids, and the statement it
 *  serves, where the plan gives it one. */
function task(
  blockId: string,
  {
    needs = [],
    parentLine,
    type = "plan_task",
  }: { needs?: readonly string[]; parentLine?: ParentLine; type?: NodeType } = {}
): TreeNode {
  return {
    alsoUnder: [],
    children: [],
    chips: needs.map(need),
    facts: [],
    gaps: [],
    held: 0,
    id: blockNodeId(PLAN, blockId),
    ...(parentLine === undefined ? {} : { parentLine }),
    question: false,
    reference: taskRef(blockId),
    replaced: false,
    text: `Task ${blockId}`,
    transcluded: false,
    type,
    waiting: false,
  };
}

/** The issue's root over a test's tasks, each `needs` chip named as the tree names it, from the
 *  reads the page names the tasks from (`tasksReads`, `treeContext`'s `chipOf`), with its label
 *  spread into a chip of its own, as the filter's view hands the tree over. */
function issue(tasks: readonly TreeNode[]): TreeNode {
  const { chipOf } = treeContext(tasksReads(tasks));
  const children = tasks.map((one) => ({
    ...one,
    chips: one.chips.map((chip) =>
      chip.label === BLOCK_ATTRIBUTE_LABELS.needs
        ? { ...chipOf(chip.ref), label: chip.label }
        : chip
    ),
  }));
  return {
    alsoUnder: [],
    children,
    chips: [],
    facts: [],
    gaps: [],
    held: children.length,
    id: KEY,
    question: false,
    replaced: false,
    text: `${KEY} The issue page draws one ordered body`,
    transcluded: false,
    type: "issue",
    waiting: false,
  };
}

/** The page's own `issue` scope, which every key of the body is registered in. */
function IssueScope(): ReactNode {
  useKeymapScope("issue");
  return null;
}

/** What the page would hold of the reader's place: the address, and the node Details draws. */
function Place(): ReactNode {
  const { hash, pathname } = useLocation();
  const focused = useFocusedNode();
  return <output data-focused={focused?.id ?? ""} data-path={`${pathname}${hash}`} data-place="" />;
}

/** What the page publishes for `tasks`, by its own rule (`target-naming.ts`'s `chipNaming`, as
 *  `targetNaming` names the read's targets): each task, and each statement a task serves as its
 *  parent, by the chip the tree names it by from the reads the page names them from
 *  (`tasksReads`, `treeContext`'s `chipOf`), whose reading the names store projects the line a
 *  chip of the chart names it by from (`KnownReferences.lines`); each chip the tasks hold, a
 *  `needs` chip and one of a statement a task is also under, by the reading it carries; and every
 *  one of their addresses as one the page asks for. */
function publishedPlan(tasks: readonly TreeNode[]): PublishedReferences {
  const { chipOf } = treeContext(tasksReads(tasks));
  return publishedChips(
    tasks.flatMap((one) => [
      ...(one.reference === undefined ? [] : [chipOf(one.reference)]),
      ...(one.parentLine?.reference === undefined ? [] : [chipOf(one.parentLine.reference)]),
      ...one.chips,
      ...one.alsoUnder,
    ])
  );
}

/** The plan document, as the issue's read names it. */
const PLAN_ARTIFACT = "artifact-plan";

/** Both reads answered, which every case draws under unless it gives another. */
const ANSWERED: PlanReads = { state: "answered" };

/** What the slot hands the body beside its tree (`slots/view-plan.tsx`): the issue's due date,
 *  the steps read's answer and whether a words filter is on. */
interface BodyGiven {
  readonly due?: string;
  readonly filtered?: boolean;
  readonly stepsRead?: IssueSteps;
}

/** A body `renderBody` drew, with `redraw`, which draws it again over another `root` and `reads`,
 *  and where a case gives them, another `published` and other reads beside the tree (`given`,
 *  each in place of the one drawn before). */
type DrawnBody = RenderResult & {
  readonly redraw: (
    root: TreeNode,
    reads: PlanReads,
    published?: PublishedReferences,
    given?: BodyGiven
  ) => void;
};

/** Draws the body over `root`, the view's tasks, in the stage the page draws a view in
 *  (`slots/stage.tsx`), which keeps the focus in the view. `plan` is the whole plan's tasks, which the
 *  order and the chart's rows are worked out from (`slots/view-plan.tsx`): the view's own
 *  tasks unless a case draws the view a words filter leaves. `reveal` is the chain down to the
 *  node the address names. `written` is the block ids of the plan document in the order they
 *  are written, as the page's own blocks read holds them (`useIssueTree.ts`); where a case gives
 *  none the page holds no document, as on a tree drawn before that read answered. `sizes` gives
 *  the `size` attribute of each task's block by its block id, which the chart reads its estimate
 *  from: where a case gives sizes and no `written`, the plan document holds the plan's tasks in
 *  the order `plan` hands them over. `reads` is how the plan's and the spec's blocks reads and the
 *  steps read stand, as the slot hands them on (`slots/view-plan.tsx`): answered unless a case
 *  gives another. `published` is what the page publishes of its batched names read, which is
 *  published to the names store the body is drawn under and handed to the body, as the slot
 *  hands it: what it publishes for the whole plan (`publishedPlan`) where a case gives nothing
 *  else, one value for as long as the tree it is drawn over is the same, as the page's is.
 *  `client` is the query client, by default one whose reads never go stale. `container` is the
 *  element the body is drawn in, by default one the test adds to the page. `redraw` draws the
 *  same body again where it is mounted, over another `root` and `reads`, as the slot does when
 *  the issue's reads change. The rest is what the slot hands the body beside the tree
 *  (`BodyGiven`): no due date, no steps read's answer and no words filter unless a case gives
 *  them; the issue's read is `issueRead`'s. */
function renderBody(
  root: TreeNode,
  {
    addressActs,
    client: given,
    container,
    plan,
    published,
    reads = ANSWERED,
    reveal,
    sizes,
    written,
    ...beside
  }: BodyGiven & {
    addressActs?: RefObject<AbortController | undefined>;
    client?: QueryClient;
    container?: HTMLElement;
    plan?: readonly TreeNode[];
    published?: PublishedReferences;
    reads?: PlanReads;
    reveal?: readonly TreeNode[];
    sizes?: Readonly<Record<string, number>>;
    written?: readonly string[];
  } = {}
): DrawnBody {
  const client =
    given ??
    new DispatchQueryClient({
      defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
    });
  const artifacts = new Map<string, Artifact>();
  const blockIds =
    written ??
    (sizes === undefined
      ? undefined
      : (plan ?? root.children).map((one) => one.id.slice(`${PLAN}#b-`.length)));
  if (blockIds !== undefined) {
    artifacts.set(PLAN, { id: PLAN_ARTIFACT, slug: PLAN } as Artifact);
    client.setQueryData(
      artifactBlocksQuery(PLAN_ARTIFACT).queryKey,
      blockIds.map((id) => taskBlock(id, sizes?.[id]))
    );
  }
  const publications = new WeakMap<TreeNode, PublishedReferences>();
  const publishedFor = (shown: TreeNode): PublishedReferences => {
    const held = publications.get(shown) ?? publishedPlan(plan ?? shown.children);
    publications.set(shown, held);
    return held;
  };
  const theIssue = issueRead();
  const draw = (
    shown: TreeNode,
    held: PlanReads,
    names: PublishedReferences,
    { due, filtered = false, stepsRead }: BodyGiven
  ): ReactNode => (
    <ReferenceNamesProvider>
      <MemoryRouter>
        <QueryClientProvider client={client}>
          <KeymapProvider>
            <MarginProvider>
              <FocusedNodeProvider>
                <IssueScope />
                <Place />
                <Publisher published={names} />
                <ViewStage {...(addressActs === undefined ? {} : { acts: addressActs })}>
                  <PlanFilterBody
                    {...(addressActs === undefined ? {} : { addressActs })}
                    artifacts={artifacts}
                    context={new Set()}
                    due={due}
                    emptyLine={EMPTY_STATE_LINES.plan}
                    filtered={filtered}
                    filtering
                    focusReveal
                    holdsEscape={false}
                    isClosed={false}
                    issue={theIssue}
                    namesLine={NO_FAILED_READS}
                    onEditing={() => {}}
                    plan={plan ?? shown.children}
                    published={names}
                    reads={held}
                    reveal={reveal}
                    root={shown}
                    rootRow={false}
                    stepsRead={stepsRead}
                  />
                </ViewStage>
              </FocusedNodeProvider>
            </MarginProvider>
          </KeymapProvider>
        </QueryClientProvider>
      </MemoryRouter>
    </ReferenceNamesProvider>
  );
  const view = render(
    draw(root, reads, published ?? publishedFor(root), beside),
    container === undefined ? {} : { container }
  );
  return {
    ...view,
    redraw: (shown, held, names, given) =>
      view.rerender(draw(shown, held, names ?? publishedFor(shown), given ?? beside)),
  };
}

const D = (blockId: string): string => blockNodeId(PLAN, blockId);

/** The ids of the rows the body drew, in the order it drew them: in the chart a cycle's row too,
 *  by the task it stands for. */
function rowIds(container: HTMLElement): (string | null)[] {
  return [...container.querySelectorAll("[data-node-row]")].map((row) =>
    row.getAttribute("data-node-id")
  );
}

function rowOf(view: RenderResult, blockId: string): HTMLElement {
  const row = view.container.querySelector<HTMLElement>(
    `[data-node-row][data-node-id="${D(blockId)}"]`
  );
  if (row === null) throw new Error(`the body draws no row for ${blockId}`);
  return row;
}

/** Which row holds the focus, by its node's id: for a cycle's row, the task it stands for. */
function focusedRow(): string | null {
  return document.activeElement?.getAttribute("data-node-id") ?? null;
}

async function showSteps(view: RenderResult): Promise<void> {
  await userEvent.click(view.getByRole("button", { name: PLAN_WORDS.steps }));
}

const MINUTE = 60_000;

/** The clock of the cases that fix one: the moment v-plan reads the chart at. */
const NOW = Date.parse("2026-11-24T19:00:00Z");

/** One shape of a row as the chart marks it (`selector`: `[data-plan-bar]`, `[data-plan-actual]`
 *  or `[data-plan-overrun]`), from and to in epoch milliseconds, or null where the row draws
 *  none. */
function shapeOf(row: Element, selector: string): { from: number; to: number } | null {
  const shape = row.querySelector(selector);
  if (shape === null) return null;
  return {
    from: Date.parse(shape.getAttribute("data-from") ?? ""),
    to: Date.parse(shape.getAttribute("data-to") ?? ""),
  };
}

/** Where a row's now line stands, in epoch milliseconds. */
function nowOf(row: Element): number {
  return Date.parse(row.querySelector("[data-plan-now]")?.getAttribute("data-at") ?? "");
}

/** How long after now a row's planned bar starts, in milliseconds. */
function sinceNow(row: Element): number {
  return (shapeOf(row, "[data-plan-bar]")?.from ?? Number.NaN) - nowOf(row);
}

/** What a row's facts say of its estimate: their first part. */
function estimateOf(row: Element): string | undefined {
  return row.querySelector("[data-plan-facts] > span")?.textContent ?? undefined;
}

/** Every task of the three-task plans below holds a size of 30 minutes. */
const HALF_HOURS = { t1: 30, t2: 30, t3: 30 } as const;

// The Plan filter opens on the chart, and its one control switches to the ordered steps: one row
// per task, its planned bar starting where every task it needs ends, each row labelled with the
// task's first line and saying its estimate. Every task holds a size of 30 minutes in the plan's
// blocks, so each has a known end and the arrows join two drawn bars.
test("the plan opens on the chart: one bar per step, each after every step it needs", () => {
  setViewport(1440);
  // The plan writes the third task first: the third needs the first, and the second the third.
  const whole = issue([
    task("t3", { needs: ["t1"], parentLine: serves("r2", "The outline draws one body") }),
    task("t1", { parentLine: serves("r1", "The page draws the conversation") }),
    task("t2", { needs: ["t3"], parentLine: serves("r1", "The page draws the conversation") }),
  ]);
  const view = renderBody(whole, { sizes: HALF_HOURS });
  let start: number | undefined;
  try {
    expect(view.container.querySelectorAll("[data-plan-chart]")).toHaveLength(1);
    expect(view.getByRole("button", { name: PLAN_WORDS.chart }).getAttribute("aria-pressed")).toBe(
      "true"
    );
    expect(view.getByRole("button", { name: PLAN_WORDS.steps }).getAttribute("aria-pressed")).toBe(
      "false"
    );
    expect(rowIds(view.container)).toEqual([D("t1"), D("t3"), D("t2")]);
    // One planned bar per step, 30 minutes long, each starting where the step it needs ends:
    // the first, which needs nothing and has no Legion task, at now. Its row says its estimate.
    // The axis runs from now to the last bar's end, so the bars stand at its start, a third of
    // the way along and two thirds.
    const bars = ["t1", "t3", "t2"].map((id) => shapeOf(rowOf(view, id), "[data-plan-bar]"));
    expect(bars.map((bar) => (bar === null ? null : bar.to - bar.from))).toEqual([
      30 * MINUTE,
      30 * MINUTE,
      30 * MINUTE,
    ]);
    expect([bars[0]?.from, bars[1]?.from, bars[2]?.from]).toEqual([
      nowOf(rowOf(view, "t1")),
      bars[0]?.to,
      bars[1]?.to,
    ]);
    expect(
      ["t1", "t3", "t2"].map((id) => [
        rowOf(view, id).querySelectorAll("[data-plan-bar]").length,
        estimateOf(rowOf(view, id)),
        rowOf(view, id).querySelector("[data-plan-bar]")?.getAttribute("style"),
      ])
    ).toEqual([
      [1, "30m", expect.stringContaining("left: 0%")],
      [1, "30m", expect.stringContaining("left: 33.3")],
      [1, "30m", expect.stringContaining("left: 66.6")],
    ]);
    expect(view.container.textContent).not.toContain(PLAN_WORDS.no_estimate);
    // The row is named by what it draws, which begins with the task's first line, and says
    // what the step needs and the statement it serves, as a chip holding a link to that
    // statement.
    const step = rowOf(view, "t3");
    expect(step.querySelector("[data-node-words]")?.textContent).toBe("Task t3");
    expect(
      [...step.querySelectorAll("[data-plan-need]")].map((one) => [
        one.getAttribute("data-plan-need"),
        one.textContent,
      ])
    ).toEqual([[D("t1"), "Task t1"]]);
    expect(
      [...step.querySelectorAll("[data-plan-serve]")].map((one) => [
        one.textContent,
        one.querySelector("a")?.getAttribute("href"),
      ])
    ).toEqual([["The outline draws one body", `/issues/${KEY}/spec#b-r2`]]);
    expect(rowOf(view, "t1").querySelectorAll("[data-plan-need]")).toHaveLength(0);
    // The chart is the one tree of the page, and one row of it is in the tab order.
    expect(view.container.querySelectorAll('[role="tree"]')).toHaveLength(1);
    expect(
      [...view.container.querySelectorAll('[role="treeitem"][tabindex="0"]')].map((row) =>
        row.getAttribute("data-node-id")
      )
    ).toEqual([D("t1")]);
    // A curve for each need between two bars.
    expect(view.container.querySelectorAll("[data-plan-link]")).toHaveLength(2);
    start = sinceNow(rowOf(view, "t2"));
  } finally {
    view.unmount();
  }
  // The words filter leaves the view the last step alone: the chart draws that step alone, where
  // it stands on the whole plan, and names after "needs" the step it needs, which it does not
  // draw; no curve joins it to a bar that is not drawn.
  const filtered = renderBody(
    { ...whole, children: whole.children.filter((one) => one.id === D("t2")), held: 1 },
    { filtered: true, plan: whole.children, sizes: HALF_HOURS }
  );
  try {
    expect(rowIds(filtered.container)).toEqual([D("t2")]);
    const last = rowOf(filtered, "t2");
    expect(sinceNow(last)).toBe(start ?? Number.NaN);
    expect(last.querySelector("[data-plan-bar]")?.getAttribute("style")).toContain("left: 66.6");
    expect(
      [...last.querySelectorAll("[data-plan-need]")].map((one) => [
        one.getAttribute("data-plan-need"),
        one.textContent,
      ])
    ).toEqual([[D("t3"), "Task t3"]]);
    expect(filtered.container.querySelectorAll("[data-plan-link]")).toHaveLength(0);
  } finally {
    filtered.unmount();
  }
  // A need whose chip the tree's names read has not answered yet (`answered: false`, no
  // reading): the row names no need and draws no "needs" with nothing after it, and the curves
  // still join the bars, whatever the names.
  const unanswered = renderBody(
    {
      ...whole,
      children: whole.children.map((one) => ({
        ...one,
        chips: one.chips.map((chip) => ({ ...chip, answered: false, reading: undefined })),
      })),
    },
    { sizes: HALF_HOURS }
  );
  try {
    for (const blockId of ["t3", "t2"]) {
      const row = rowOf(unanswered, blockId);
      expect(row.querySelectorAll("[data-plan-need]")).toHaveLength(0);
      expect(row.querySelector("[data-plan-facts]")?.textContent).not.toContain(PLAN_WORDS.needs);
    }
    expect(unanswered.container.querySelectorAll("[data-plan-link]")).toHaveLength(2);
  } finally {
    unanswered.unmount();
  }
  // A first line `firstLineOf` cuts inside its sentence is drawn with an ellipsis, on the bar's
  // row and in a cycle's line, as the outline's row draws the same task under "Steps"
  // (`drawnLine`).
  const long = (blockId: string): string =>
    `Task ${blockId} ${"carries its one sentence on ".repeat(5)}to its end`;
  const cut = (blockId: string): string => {
    const first = firstLineOf(long(blockId));
    expect(first.cut).toBe(true);
    return `${first.line}…`;
  };
  const cutView = renderBody(
    issue([
      { ...task("t1"), text: long("t1") },
      { ...task("t2", { needs: ["t3"] }), text: long("t2") },
      task("t3", { needs: ["t2"] }),
    ])
  );
  try {
    expect(rowOf(cutView, "t1").querySelector("[data-node-words]")?.textContent).toBe(cut("t1"));
    expect(
      [...cutView.container.querySelectorAll("[data-plan-cycle] a")].map((one) => one.textContent)
    ).toEqual([cut("t2"), "Task t3"]);
  } finally {
    cutView.unmount();
  }
});

// A task is named by its own one line, projected from its words as the outline projects its
// folded line (`useTaskLine`), not by its stored text: the cycle line names a task whose words
// hold markdown by those words as they read, with no syntax of the source. Every other row's
// tasks have plain words, which read the same either way.
test("a cycle names a task by its projected line, not its stored marks", async () => {
  setViewport(1440);
  const view = renderBody(
    issue([
      { ...task("t2", { needs: ["t3"] }), text: "**Draw** the `rows` first" },
      task("t3", { needs: ["t2"] }),
    ])
  );
  try {
    await waitFor(() =>
      expect(
        [...view.container.querySelectorAll("[data-plan-cycle] a")].map((one) => one.textContent)
      ).toEqual(["Draw the rows first", "Task t3"])
    );
  } finally {
    view.unmount();
  }
});

// A step's line is the task's own one line, read as the outline reads the same task's folded
// line (`useTaskLine`, `node-line.tsx`'s `useNodeLine`), and no title over one record: an
// address of another node in it reads by the name the page published for that node from its
// batched read - an issue, once named, by its key alone, as plain text writes an issue reference -
// and not as the address its author wrote, as the line the names store projects beside the task's
// name reads it (`KnownReferences.lines`).
test("a step's line reads a reference by its target's name, as the task's folded line does", async () => {
  setViewport(1440);
  const cited = "dispatch://CORE-2";
  const names = new Map([[cited, "Ship the release"]]);
  const words = `Wait for ${cited} to land.`;
  const tree = displayTree(words);
  const waiting: TreeNode = { ...task("t1"), text: words, ...(tree === undefined ? {} : { tree }) };
  const root = issue([waiting]);
  // What the page publishes for the plan, and the name its batched read gave the issue the task
  // cites, as one value, as the page's one read publishes both.
  const plan = publishedPlan(root.children);
  const issueName = publishedNames(names);
  const published: PublishedReferences = {
    ...plan,
    asked: new Set([...plan.asked, ...issueName.asked]),
    readings: new Map([...plan.readings, ...issueName.readings]),
  };
  const line = "Wait for CORE-2 to land.";
  const view = renderBody(root, { published });
  try {
    await waitFor(() =>
      expect(rowOf(view, "t1").querySelector("[data-node-words]")?.textContent).toBe(line)
    );
  } finally {
    view.unmount();
  }
  const folded = render(<FirstLine node={waiting} />, { wrapper: publishingNames(names) });
  try {
    await waitFor(() =>
      expect(folded.container.querySelector("[data-node-first-line]")?.textContent).toBe(line)
    );
  } finally {
    folded.unmount();
  }
});

// A task's serves chips can repeat: two chips of one task can carry the same words, or the same
// reference, since the server refuses a pointer named twice only by its raw value. The row draws
// each of them, and React is never handed two chips under one key, which would drop or reorder
// one of them as the row is drawn again. A chip's words are the line the names store projects
// for its statement (`KnownReferences.lines`), so two chips carry the same words where two
// statements read the same.
test("a bar draws every serves chip, two with the same words or the same reference included", () => {
  setViewport(1440);
  // A chip of a statement the task is also under, carrying the reading the tree names the
  // statement by (`alsoUnder`), which the page publishes for it (`publishedPlan`).
  const same = serves("r3", "The same statement");
  const errors = spyOn(console, "error");
  const view = renderBody(
    issue([
      {
        ...task("t1"),
        alsoUnder: [
          alsoUnder(serves("r4", "Same words")),
          alsoUnder(serves("r5", "Same words")),
          alsoUnder(same),
          alsoUnder(same),
        ],
      },
    ])
  );
  try {
    expect(
      [...rowOf(view, "t1").querySelectorAll("[data-plan-serve]")].map((one) => [
        one.textContent,
        one.querySelector("a")?.getAttribute("href"),
      ])
    ).toEqual([
      ["Same words", `/issues/${KEY}/spec#b-r4`],
      ["Same words", `/issues/${KEY}/spec#b-r5`],
      ["The same statement", `/issues/${KEY}/spec#b-r3`],
      ["The same statement", `/issues/${KEY}/spec#b-r3`],
    ]);
    expect(
      errors.mock.calls
        .map((call) => call.map(String).join(" "))
        .filter((said) => said.includes("same key")),
      "React was handed two serves chips of one task under one key"
    ).toEqual([]);
  } finally {
    view.unmount();
    errors.mockRestore();
  }
});

// The chart's bars are reached in order with the keyboard, by the outline's keys.
test("the keys reach the bars in order, and the focused step's facts go to Details", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const view = renderBody(
    issue([
      task("t1", { parentLine: serves("r1", "The page draws the conversation") }),
      task("t2", { needs: ["t1"] }),
      task("t3", { needs: ["t2"] }),
    ])
  );
  try {
    const place = view.container.querySelector("[data-place]");
    act(() => rowOf(view, "t1").focus());
    expect(place?.getAttribute("data-focused")).toBe(D("t1"));
    await user.keyboard("{ArrowDown}");
    expect(focusedRow()).toBe(D("t2"));
    expect(place?.getAttribute("data-focused")).toBe(D("t2"));
    await user.keyboard("j");
    expect(focusedRow()).toBe(D("t3"));
    await user.keyboard("j");
    expect(focusedRow()).toBe(D("t3"));
    await user.keyboard("k");
    expect(focusedRow()).toBe(D("t2"));
    await user.keyboard("{Home}");
    expect(focusedRow()).toBe(D("t1"));
    await user.keyboard("{End}");
    expect(focusedRow()).toBe(D("t3"));
    // The tab stop follows the reader, so Tab back into the chart lands where they stood.
    expect(
      [...view.container.querySelectorAll('[role="treeitem"][tabindex="0"]')].map((row) =>
        row.getAttribute("data-node-id")
      )
    ).toEqual([D("t3")]);
    // `f` reaches the statement a step serves, which is in no tab order of its own.
    await user.keyboard("{Home}f");
    expect(document.activeElement?.getAttribute("href")).toBe(`/issues/${KEY}/spec#b-r1`);
    // Escape gives the row back from its link, and leaves the chart from the row, as the
    // outline's Escape does.
    await user.keyboard("{Escape}");
    expect(focusedRow()).toBe(D("t1"));
    await user.keyboard("{Escape}");
    expect(document.activeElement).toBe(document.body);
    // Tab from the page itself enters the chart at its one tab stop, the row the reader last
    // stood on, as Tab enters the outline (`useTreeKeymap.ts`'s `tree-enter`): after Escape the
    // same Tab goes back to the row under either drawing.
    await user.keyboard("{Tab}");
    expect(focusedRow()).toBe(D("t1"));
    await user.keyboard("{End}{Escape}");
    expect(document.activeElement).toBe(document.body);
    await user.keyboard("{Tab}");
    expect(focusedRow()).toBe(D("t3"));
    // A focus inside a row takes that row, as a pointer going down on a statement's link does
    // while another row holds the focus: Details and the one tab stop go with it.
    act(() => rowOf(view, "t2").focus());
    expect(place?.getAttribute("data-focused")).toBe(D("t2"));
    const link = rowOf(view, "t1").querySelector<HTMLElement>("a[href]");
    expect(link?.getAttribute("href")).toBe(`/issues/${KEY}/spec#b-r1`);
    act(() => link?.focus());
    expect(document.activeElement).toBe(link);
    expect(place?.getAttribute("data-focused")).toBe(D("t1"));
    expect(
      [...view.container.querySelectorAll('[role="treeitem"][tabindex="0"]')].map((row) =>
        row.getAttribute("data-node-id")
      )
    ).toEqual([D("t1")]);
    // Enter on a step goes to it in the conversation, where it is edited.
    act(() => rowOf(view, "t2").focus());
    await user.keyboard("{Enter}");
    expect(place?.getAttribute("data-path")).toBe(`/issues/${KEY}/conversation#b-t2`);
  } finally {
    view.unmount();
  }
});

// An address that names a step lands on it, in the view the filter opens on. The landing focuses
// the row in the frame after the commit that draws it (`IssueTree.tsx`'s `landOnRow`).
test("an address naming a step puts the focus on its bar's row", async () => {
  setViewport(1440);
  const named = task("t2", { needs: ["t1"] });
  const root = issue([task("t1"), named]);
  const view = renderBody(root, { reveal: [root, named] });
  try {
    await waitFor(() => expect(focusedRow()).toBe(D("t2")));
  } finally {
    view.unmount();
  }
});

// An address opened before the view's reads answer - a fresh load, or a link - and one under a
// refused read that a Retry asks again: once the reads answer, the focus lands on the step the
// address names and not on the first bar, which the stage gives a focus nobody holds to where the
// address's row is not the tree's tab stop (`slots/stage.tsx`).
test("an address opened before the reads answer lands on its step once they answer", async () => {
  setViewport(1440);
  const named = task("t2", { needs: ["t1"] });
  const root = issue([task("t1"), named]);
  const opened = renderBody(root, { reads: { state: "waiting" }, reveal: [root, named] });
  try {
    opened.redraw(root, ANSWERED);
    await settled();
    await aFrame();
    expect(
      focusedRow(),
      "an address opened before the reads answer lands on the first bar once they answer"
    ).toBe(D("t2"));
  } finally {
    opened.unmount();
  }
  const asked: PlanRead[] = [];
  const refused = renderBody(root, { reads: failed(asked, "plan"), reveal: [root, named] });
  try {
    await settled();
    expect(document.activeElement).toBe(retryOf(refused, "plan"));
    await userEvent.keyboard("{Enter}");
    expect(asked).toEqual(["plan"]);
    refused.redraw(root, failedAs([], [{ failure: 1, read: "plan", retrying: true }], true));
    refused.redraw(root, ANSWERED);
    await settled();
    await aFrame();
    expect(
      focusedRow(),
      "an address under a refused read lands on the first bar once a Retry has it answer"
    ).toBe(D("t2"));
  } finally {
    refused.unmount();
  }
});

test("a Plan address whose chart row arrives after the reader's act and a live loss leaves focus on the body", async () => {
  setViewport(1440);
  const named = task("t2", { needs: ["t1"] });
  const root = issue([task("t1"), named]);
  const acts = abortOnReaderAct();
  const view = renderBody(root, {
    addressActs: { current: acts },
    reads: { state: "waiting" },
    reveal: [root, named],
  });
  const control = document.createElement("button");
  document.body.append(control);
  try {
    expect(view.container.querySelectorAll("[data-node-row]")).toHaveLength(0);
    act(() => {
      control.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true }));
      control.focus();
    });
    expect(control).toHaveFocus();
    act(() => control.remove());
    expect(document.activeElement).toBe(document.body);
    await act(async () => view.redraw(root, ANSWERED));
    await settled();
    await aFrame();
    expect(view.container.querySelector(`[data-node-id="${named.id}"]`)).not.toBeNull();
    expect(document.activeElement).toBe(document.body);
  } finally {
    view.unmount();
    acts.abort();
    control.remove();
  }
});

test("the control switches to the ordered steps, which are the outline's own rows", async () => {
  setViewport(1440);
  // The address names the first task's step.
  const named = task("t1", { parentLine: serves("r1", "The page draws the conversation") });
  const root = issue([
    task("t3", { needs: ["t1"], parentLine: serves("r2", "The outline draws one body") }),
    named,
    task("t2", { needs: ["t3"], parentLine: serves("r1", "The page draws the conversation") }),
  ]);
  const view = renderBody(root, { reveal: [root, named] });
  try {
    // The address's step takes the focus once for the whole view: a press on the switch is the
    // reader's, and leaves the focus on the button pressed, since neither drawing takes the
    // address's step again.
    await waitFor(() => expect(focusedRow()).toBe(D("t1")));
    await showSteps(view);
    expect(document.activeElement).toBe(view.getByRole("button", { name: PLAN_WORDS.steps }));
    expect(view.container.querySelectorAll("[data-plan-chart]")).toHaveLength(0);
    expect(view.getByRole("button", { name: PLAN_WORDS.steps }).getAttribute("aria-pressed")).toBe(
      "true"
    );
    expect(rowIds(view.container)).toEqual([D("t1"), D("t3"), D("t2")]);
    const step = rowOf(view, "t3");
    expect(step.textContent).toContain("Task t1");
    const line = step.querySelector("[data-node-parent-line]");
    expect(line?.getAttribute("data-parent-id")).toBe(blockNodeId(SPEC, "r2"));
    expect(line?.textContent).toContain("The outline draws one body");
    expect(view.container.querySelectorAll('[role="tree"]')).toHaveLength(1);
    // And back to the chart.
    await userEvent.click(view.getByRole("button", { name: PLAN_WORDS.chart }));
    expect(view.container.querySelectorAll("[data-plan-chart]")).toHaveLength(1);
    expect(document.activeElement).toBe(view.getByRole("button", { name: PLAN_WORDS.chart }));
  } finally {
    view.unmount();
  }
});

// A step's serves chips name each statement it serves as every chip of the page names a block
// (`chipLine`, `chipName`), the statement its parent is (`parentLine`) as the statements it is
// also under: by the line the names store projects from the reading the page published for it,
// its first block that holds words (`KnownReferences.lines`), with no mark the author typed and
// no markdown pass over the words, so words that open on "1." keep it. A statement the store
// holds no line for yet is named by nothing, and draws no chip, until it does.
test("a step's serves chips name each statement by the line the store projects for it, and nothing before", async () => {
  setViewport(1440);
  const other = `dispatch://${KEY}/spec#b-r2`;
  const root = issue([
    {
      ...task("t1", { parentLine: serves("r1", "**Stand** the page up first.\n\nThen the rest.") }),
      alsoUnder: [alsoUnder(serves("r2", "1\\. Number the steps."))],
    },
  ]);
  const asked = [taskRef("t1"), `dispatch://${KEY}/spec#b-r1`, other];
  const view = renderBody(root, { published: publishedNames(new Map(), { asked }) });
  const chips = () =>
    [...rowOf(view, "t1").querySelectorAll("[data-plan-serve]")].map((one) => [
      one.textContent,
      one.querySelector("a")?.getAttribute("href"),
    ]);
  try {
    expect(chips(), "a serves chip was drawn before the store held its statement's line").toEqual(
      []
    );
    view.redraw(root, ANSWERED);
    await waitFor(() =>
      expect(chips()).toEqual([
        ["Stand the page up first.", `/issues/${KEY}/spec#b-r1`],
        ["1. Number the steps.", `/issues/${KEY}/spec#b-r2`],
      ])
    );
  } finally {
    view.unmount();
  }
});

// A statement whose words hold no block of words is named by the page's word for its kind, as the
// tree names it (`tree-drafts.ts`'s `treeContext`) and a tie's chip draws it (`NodeRow.tsx`'s
// `Chip`): the names store holds that word as the statement's name and projects no line for it.
// A step's serves chip names it by that word, as the row's needs are named (`chipLine`), the
// statement its parent is (`parentLine`) as one it is also under, and draws no chip of it short.
test("a task that serves a statement with no worded block draws a serves chip named by the statement's kind word", async () => {
  setViewport(1440);
  const view = renderBody(
    issue([
      {
        ...task("t1", { parentLine: serves("r1", "") }),
        alsoUnder: [alsoUnder(serves("r2", ""))],
      },
    ])
  );
  try {
    await waitFor(() =>
      expect(
        [...rowOf(view, "t1").querySelectorAll("[data-plan-serve]")].map((one) => [
          one.textContent,
          one.querySelector("a")?.getAttribute("href"),
        ])
      ).toEqual([
        [NODE_TYPE_NAMES.requirement, `/issues/${KEY}/spec#b-r1`],
        [NODE_TYPE_NAMES.requirement, `/issues/${KEY}/spec#b-r2`],
      ])
    );
  } finally {
    view.unmount();
  }
});

// The chart's chips, a step's needs and the statements it serves, each name a block as a tie's
// chip names one (`chipLine`, the reading list's `node-row-chip`): by the line the names store
// projects for it, the first block of its words that holds any, so a heading is never run into
// the paragraph after it and no mark the author typed is drawn, cut at a word to a chip's room
// with an ellipsis (`chipName`). A need is words alone, and a serves chip a link to its statement.
test("a step's needs and serves chips name each block by its first worded block, cut to a chip's room", async () => {
  setViewport(1440);
  const root = issue([
    { ...task("t1"), text: "# Stand the **harness** up\n\nThen read the rows." },
    { ...task("t2"), text: "Read every row of the harness and say which one failed." },
    {
      ...task("t3", {
        needs: ["t1", "t2"],
        parentLine: serves("r1", "# Draw the **chart**\n\nThen the rest."),
      }),
      alsoUnder: [alsoUnder(serves("r2", "Draw each bar of the chart after every bar it needs."))],
    },
  ]);
  const view = renderBody(root);
  try {
    await waitFor(() => {
      expect(
        [...rowOf(view, "t3").querySelectorAll("[data-plan-need]")].map((one) => [
          one.getAttribute("data-plan-need"),
          one.textContent,
        ])
      ).toEqual([
        [D("t1"), "Stand the harness up"],
        [D("t2"), "Read every row of the harness…"],
      ]);
      expect(
        [...rowOf(view, "t3").querySelectorAll("[data-plan-serve]")].map((one) => [
          one.textContent,
          one.querySelector("a")?.getAttribute("href"),
        ])
      ).toEqual([
        ["Draw the chart", `/issues/${KEY}/spec#b-r1`],
        ["Draw each bar of the chart…", `/issues/${KEY}/spec#b-r2`],
      ]);
    });
  } finally {
    view.unmount();
  }
});

// The body hands its rows what the page publishes of its batched names read in the render that
// draws them (`published`), the steps' rows through the outline's tree (`IssueTree`'s
// `published`), and the page publishes to the names store only after the rows have rendered
// (`Publisher`): so a reference the page asks for waits on the page's answer from a row's first
// render, drawn as its author wrote it meanwhile, and is never read by the row; a row that read
// the store alone read it itself first.
test("a step's row waits on the page's read for a reference the page asks for", async () => {
  setViewport(1440);
  const address = "dispatch://CORE-2/spec#b-r1";
  const words = `See ${address} first.`;
  const name = "the queue's drain";
  const getReferences = spyOn(api, "getReferences").mockImplementation(() => new Promise(() => {}));
  const root = issue([{ ...task("t1"), text: words }]);
  const view = renderBody(root, { published: publishedNames(new Map(), { asked: [address] }) });
  const rowWords = () => rowOf(view, "t1").querySelector("[data-node-words]")?.textContent ?? "";
  try {
    await showSteps(view);
    await waitFor(() => expect(rowWords()).toContain(words));
    expect(getReferences, "a row read the reference the page asks for").not.toHaveBeenCalled();
    view.redraw(root, ANSWERED, publishedNames(new Map([[address, name]])));
    await waitFor(() => expect(rowWords()).toContain(`See ${name} first.`));
    expect(getReferences, "a row read the reference the page named").not.toHaveBeenCalled();
  } finally {
    getReferences.mockRestore();
    view.unmount();
  }
});

/** The spec and the Verification document, by the ids the issue read names them by. */
const SPEC_ARTIFACT = "artifact-spec";
const VERIFICATION_ARTIFACT = "artifact-verification";

/** The issue as its read hands it to the slot (`decisions-fixtures.ts`'s `issueDetails`, with
 *  this file's documents): its spec and its plan, and the Verification document where a case
 *  gives one. */
function issueRead(verification?: Artifact): IssueDetails {
  return {
    ...issueDetails(),
    artifacts: [
      artifact(SPEC_ARTIFACT, SPEC, true),
      { ...artifact(PLAN_ARTIFACT, PLAN), role: "plan" },
      ...(verification === undefined ? [] : [verification]),
    ],
    decisions_artifact_id: "",
    plan_artifact_id: PLAN_ARTIFACT,
    primary_artifact_id: SPEC_ARTIFACT,
    verification_artifact_id: verification?.id ?? "",
  };
}

/** A plan task's block, as the plan document's blocks read holds it, with its `size` item, of kind
 *  `minutes`, as the server answers it, a JSON number of minutes, where a case gives one. */
function taskBlock(id: string, size?: number): ArtifactBlock {
  return {
    attributes: size === undefined ? [] : [{ kind: "minutes", name: "size", value: size }],
    from: 0,
    id,
    references: { asks: 0, comments: 0 },
    to: 1,
    token: id,
    type: "plan_task",
  };
}

/** The issue's steps read with no Legion task, as the read answers an issue Legion never ran. */
const NO_STEPS: IssueSteps = { issue: KEY, tasks: [] };

/** A query client holding every read the issue's tree is built from (`useIssueTree.ts`), each
 *  answered and never stale, so none is sent: the plan's blocks (`planBlocks`, its two tasks
 *  unless a case gives others), and the spec's blocks, either of which a case may leave unheld
 *  for its read to go to `api.getArtifactBlocks`; and the issue's steps read (`steps`), answered
 *  with no task unless a case holds another answer, or none (`null`), which the view then sends
 *  once it is drawn. */
function slotClient({
  planBlocks = [taskBlock("t1"), taskBlock("t2")],
  planHeld = true,
  specHeld = true,
  steps = NO_STEPS,
}: {
  planBlocks?: readonly ArtifactBlock[];
  planHeld?: boolean;
  specHeld?: boolean;
  steps?: IssueSteps | null;
} = {}): QueryClient {
  const client = new DispatchQueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  client.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login: "alice" });
  client.setQueryData(issueCoverageQuery(KEY).queryKey, {
    gaps: [],
    has_plan: true,
    issue: KEY,
    requirements: [],
    spec_artifact_id: SPEC_ARTIFACT,
  });
  client.setQueryData(issueResultsQuery(KEY).queryKey, {
    checks: [],
    issue: KEY,
    verification_artifact_id: "",
  });
  client.setQueryData(issueDecisionsQuery(KEY, true).queryKey, {
    decisions: [],
    document: null,
    open_questions: [],
  });
  client.setQueryData(issueAsksQuery(KEY).queryKey, []);
  for (const read of ["comments", "issue-messages"]) client.setQueryData([read, KEY], []);
  if (planHeld) client.setQueryData(artifactBlocksQuery(PLAN_ARTIFACT).queryKey, [...planBlocks]);
  if (specHeld) client.setQueryData(artifactBlocksQuery(SPEC_ARTIFACT).queryKey, []);
  if (steps !== null) client.setQueryData(issueStepsQuery(KEY).queryKey, steps);
  return client;
}

/** A slot `renderSlot` drew, with `redraw`, which draws it again for another read of the issue. */
type DrawnSlot = RenderResult & { readonly redraw: (issue: IssueDetails) => void };

/** Draws the Plan view's slot (`slots/view-plan.tsx`) for `shown` over `client`, in the stage the
 *  page draws a view in (`slots/stage.tsx`), with the providers the page draws every slot under
 *  (`slots/providers.tsx`). `at` is the address the router holds and the slot's route for it,
 *  where a case gives one; where none is given the router holds no address the page reads, and
 *  the slot is handed the issue's own route. `onAddressDrawn` is the stage's call the slot tells
 *  whether it draws the address's node, where a case listens for it. */
function renderSlot(
  client: QueryClient,
  shown: IssueDetails,
  at?: { readonly path: string; readonly route: IssueRoute },
  onAddressDrawn?: (drawn: boolean) => void
): DrawnSlot {
  const route = at?.route ?? ({ key: KEY, kind: "issue" } as const);
  const draw = (issue: IssueDetails): ReactNode => (
    <MemoryRouter {...(at === undefined ? {} : { initialEntries: [at.path] })}>
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <MarginProvider>
            <ProvidersSlot issue={issue} route={route}>
              <IssueScope />
              <ViewStage>
                <ViewPlanSlot
                  issue={issue}
                  route={route}
                  {...(onAddressDrawn === undefined ? {} : { onAddressDrawn })}
                />
              </ViewStage>
            </ProvidersSlot>
          </MarginProvider>
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const view = render(draw(shown));
  return { ...view, redraw: (issue) => view.rerender(draw(issue)) };
}

// A Verification or decisions document made while the reader is on Plan rebuilds the issue's
// tree and opens a read of its blocks that holds nothing yet, and the slot draws the same body
// again over the same tasks, still mounted (`slots/view-plan.tsx`): the reader's press of
// "Steps", the focused row and its mark stay.
test("the body drawn again over the same tasks keeps Steps pressed and the focused row marked", async () => {
  setViewport(1440);
  const held = Promise.withResolvers<never>();
  const blocks = spyOn(api, "getArtifactBlocks").mockReturnValue(held.promise as never);
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  const view = renderSlot(slotClient(), issueRead());
  try {
    const steps = () => view.getByRole("button", { name: PLAN_WORDS.steps });
    const card = () => rowOf(view, "t2").querySelector("[data-node-card]")?.className;
    await showSteps(view);
    act(() => rowOf(view, "t2").focus());
    expect([steps().getAttribute("aria-pressed"), focusedRow()]).toEqual(["true", D("t2")]);
    expect(card()).toContain(pageFocusedRow);
    view.redraw(
      issueRead({ ...artifact(VERIFICATION_ARTIFACT, "verification-md"), role: "verification" })
    );
    await waitFor(() => expect(blocks).toHaveBeenCalledWith(VERIFICATION_ARTIFACT));
    expect(
      steps().getAttribute("aria-pressed"),
      "the body drawn again over the same tasks is back on the chart"
    ).toBe("true");
    expect(focusedRow()).toBe(D("t2"));
    expect(card()).toContain(pageFocusedRow);
  } finally {
    view.unmount();
    blocks.mockRestore();
    names.mockRestore();
  }
});

// The spec's blocks read refused before it first answered: the view says, in the page's words,
// that it could not load the spec, with a Retry that asks the spec's blocks again.
test("a refused read of the spec's blocks says so, with a Retry that reads them again", async () => {
  setViewport(1440);
  const blocks = spyOn(api, "getArtifactBlocks").mockRejectedValue(new Error("refused"));
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  const view = renderSlot(slotClient({ specHeld: false }), issueRead());
  try {
    const line = await waitFor(() => {
      const found = view.container.querySelector('[data-plan-unreadable="statements"]');
      if (found === null) throw new Error("the view says nothing of the refused statements read");
      return found;
    });
    expect(line.querySelector("p")?.textContent).toBe(STATE_LINES.spec_unreadable);
    expect(view.container.querySelectorAll("[data-plan-unreadable]")).toHaveLength(1);
    const asked = () => blocks.mock.calls.filter(([id]) => id === SPEC_ARTIFACT).length;
    const before = asked();
    expect(before, "the tree sends no read of the spec's blocks").toBe(1);
    await userEvent.click(retryOf(view, "statements"));
    await waitFor(() =>
      expect(asked(), "Retry on the statements line does not read the spec's blocks").toBe(
        before + 1
      )
    );
  } finally {
    view.unmount();
    blocks.mockRestore();
    names.mockRestore();
  }
});

// A read asked again that holds no answer is out again rather than failed while it runs, and its
// line stays drawn through that run, its Retry busy and still holding the focus, so a second
// press asks nothing and the focus never leaves the line (`slots/view-plan.tsx`'s
// `standsFailed`, `FailedReadLine`).
test("a refused read's line stays drawn while its Retry reads again, its Retry busy and focused", async () => {
  setViewport(1440);
  const again = Promise.withResolvers<never>();
  let specReads = 0;
  const blocks = spyOn(api, "getArtifactBlocks").mockImplementation(((id: string) => {
    if (id !== SPEC_ARTIFACT) return again.promise;
    specReads += 1;
    return specReads === 1 ? Promise.reject(new Error("refused")) : again.promise;
  }) as never);
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  const view = renderSlot(slotClient({ specHeld: false }), issueRead());
  try {
    const line = () => view.container.querySelector('[data-plan-unreadable="statements"]');
    await waitFor(() => {
      if (line() === null) throw new Error("the view says nothing of the refused statements read");
    });
    await userEvent.click(retryOf(view, "statements"));
    await waitFor(() =>
      expect(specReads, "Retry on the statements line does not read the spec's blocks").toBe(2)
    );
    await settled();
    expect(line(), "the statements line leaves while its read runs again").not.toBeNull();
    const retry = retryOf(view, "statements");
    expect(retry.getAttribute("aria-busy"), "the Retry of a read running again is not busy").toBe(
      "true"
    );
    expect(
      view.container
        .querySelector(`[role="tree"][aria-label="${CONTROL_LABELS.tree}"]`)
        ?.getAttribute("aria-busy"),
      "the view's empty tree is not busy while its refused read runs again"
    ).toBe("true");
    expect(document.activeElement, "the focus leaves the Retry while its read runs again").toBe(
      retry
    );
    await userEvent.click(retry);
    await settled();
    expect(specReads, "a second press of a busy Retry asks the spec's blocks again").toBe(2);
  } finally {
    view.unmount();
    blocks.mockRestore();
    names.mockRestore();
  }
});

// A refused read asked again while the browser is offline is held, not sent: TanStack Query
// pauses its fetch until the network is back, and the read, which holds no answer, goes to
// `pending` with its error cleared and its fetch `paused`, so it is neither in error nor running,
// and keeps its error count. It still stands failed (`api/read-failure.ts`'s `standsFailed`),
// so its line stays drawn with its Retry.
test("a refused read's line stays drawn while its Retry waits for the network", async () => {
  setViewport(1440);
  const again = Promise.withResolvers<never>();
  let specReads = 0;
  const blocks = spyOn(api, "getArtifactBlocks").mockImplementation(((id: string) => {
    if (id !== SPEC_ARTIFACT) return again.promise;
    specReads += 1;
    return specReads === 1 ? Promise.reject(new Error("refused")) : again.promise;
  }) as never);
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  const client = slotClient({ specHeld: false });
  const view = renderSlot(client, issueRead());
  try {
    const line = () => view.container.querySelector('[data-plan-unreadable="statements"]');
    await waitFor(() => {
      if (line() === null) throw new Error("the view says nothing of the refused statements read");
    });
    onlineManager.setOnline(false);
    await userEvent.click(retryOf(view, "statements"));
    const state = () => client.getQueryState(artifactBlocksQuery(SPEC_ARTIFACT).queryKey);
    await waitFor(() =>
      expect(state()?.fetchStatus, "Retry offline does not hold the spec's blocks read").toBe(
        "paused"
      )
    );
    await settled();
    const read = state();
    expect(
      {
        data: read?.data,
        errorUpdateCount: read?.errorUpdateCount,
        fetchStatus: read?.fetchStatus,
        status: read?.status,
      },
      "the spec's blocks read asked again offline is not a paused refetch that holds no answer"
    ).toEqual({ data: undefined, errorUpdateCount: 1, fetchStatus: "paused", status: "pending" });
    expect(specReads, "Retry offline sent the spec's blocks read").toBe(1);
    expect(
      line(),
      "the statements line leaves while its Retry waits for the network"
    ).not.toBeNull();
    expect(
      line()?.querySelector("button")?.textContent,
      "the statements line drops its Retry while its Retry waits for the network"
    ).toBe(CONTROL_LABELS.retry);
    expect(
      view.container
        .querySelector(`[role="tree"][aria-label="${CONTROL_LABELS.tree}"]`)
        ?.getAttribute("aria-busy"),
      "the view's empty tree reads busy while its refused read waits for the network"
    ).toBe("false");
  } finally {
    view.unmount();
    // Back online once the view is gone: its query client no longer listens for the network
    // then, so the held read is never sent.
    onlineManager.setOnline(true);
    blocks.mockRestore();
    names.mockRestore();
  }
});

/** The reads as the slot hands them on where `reads` failed before they first answered, in the
 *  order given, each after its first failure and not running again, with no read out, each Retry
 *  noting its read in `asked`. */
function failed(asked: PlanRead[], ...reads: PlanRead[]): PlanReads {
  return failedAs(
    asked,
    reads.map((read) => ({ failure: 1, read, retrying: false })),
    false
  );
}

/** The reads as the slot hands them on where each of `lines` failed before it first answered:
 *  which failure it is, and whether it runs again, as a read asked again does; and whether a
 *  read is still out (`out`), as a line that runs again is. The plan's and the spec's blocks
 *  reads hold no answer (`held`), so no row is drawn under the lines. */
function failedAs(
  asked: PlanRead[],
  lines: readonly { failure: number; read: PlanRead; retrying: boolean }[],
  out: boolean
): PlanReads {
  return {
    failed: lines.map((line) => ({ ...line, retry: () => asked.push(line.read) })),
    held: false,
    out,
    state: "failed",
  };
}

/** Lets the stage place the focus after a render: it looks again once the page's elements
 *  change, and once a failed line has left with the focus in it, each in a microtask after the
 *  render (`slots/stage.tsx`). */
async function settled(): Promise<void> {
  await act(async () => {
    await Promise.resolve();
  });
}

/** Lets one frame pass, in which the address's landing focuses its row (`landOnRow`). */
async function aFrame(): Promise<void> {
  await act(async () => {
    await nextFrame();
  });
}

// The view waits on the plan's and the spec's blocks reads (`slots/view-plan.tsx`): while one is
// out its tree holds nothing, and a read refused before it first answered is one line over the
// tree, in the page's words, with a Retry that asks that read again. Neither draws a row, the
// switch or the empty line, and the tree itself stays. With the focus on nothing, the first Retry
// takes it, and Enter on it, once the reads answer, leaves the focus on the chart's first row.
test("while a read is out the view draws nothing, and a read that failed says so with a Retry that takes the focus", async () => {
  setViewport(1440);
  const root = issue([task("t1"), task("t2", { needs: ["t1"] })]);
  const asked: PlanRead[] = [];
  const view = renderBody(root, { reads: { state: "waiting" } });
  try {
    const drawn = () => ({
      charts: view.container.querySelectorAll("[data-plan-chart]").length,
      empty: view.container.textContent?.includes(EMPTY_STATE_LINES.plan),
      rows: rowIds(view.container),
      switches: view.container.querySelectorAll("[data-plan-switch]").length,
      trees: view.container.querySelectorAll('[role="tree"]').length,
    });
    const nothing = { charts: 0, empty: false, rows: [], switches: 0, trees: 1 };
    const lines = () => [...view.container.querySelectorAll("[data-plan-unreadable]")];
    expect(drawn()).toEqual(nothing);
    expect(lines()).toHaveLength(0);

    view.redraw(root, failed(asked, "plan", "statements"));
    await settled();
    expect(drawn()).toEqual(nothing);
    expect(
      lines().map((line) => [
        line.getAttribute("data-plan-unreadable"),
        line.querySelector("p")?.textContent,
        line.closest('[role="tree"]'),
      ])
    ).toEqual([
      ["plan", STATE_LINES.plan_unreadable, null],
      ["statements", STATE_LINES.spec_unreadable, null],
    ]);
    const retry = lines()[0]?.querySelector("button");
    if (retry == null) throw new Error("the plan's line draws no Retry");
    expect(document.activeElement, "the first line's Retry does not take the focus").toBe(retry);
    await userEvent.keyboard("{Enter}");
    expect(asked).toEqual(["plan"]);

    view.redraw(root, ANSWERED);
    await settled();
    expect(lines()).toHaveLength(0);
    expect(rowIds(view.container)).toEqual([D("t1"), D("t2")]);
    expect(view.container.querySelectorAll("[data-plan-switch]")).toHaveLength(1);
    expect(focusedRow(), "Enter on Retry does not leave the focus on the first row").toBe(D("t1"));
  } finally {
    view.unmount();
  }
});

// A read asked again that holds no answer runs again with its line still drawn
// (`slots/view-plan.tsx`), and its Retry reads busy and keeps the focus: after a press of that
// Retry, and after the page asked the read again with no press, on the window's focus or on an
// event. The focus stays in the view all the while, and goes on to the Retry of a read refused
// again, to the first row once the reads answer, or to the view's tree where they answer with no
// task; with both reads refused, the second line's Retry gives it to the first's once its read
// answers. The stage the view is drawn in moves it (`slots/stage.tsx`).
test("the focus stays in the view while a retried read is out, and goes on to a Retry or the first row", async () => {
  setViewport(1440);
  const root = issue([task("t1"), task("t2", { needs: ["t1"] })]);
  /** The plan's read, after its first failure, running again. */
  const planRunsAgain = failedAs([], [{ failure: 1, read: "plan", retrying: true }], true);
  /** Draws the view with `reads` refused and the focus on the Retry of `on`, then runs `steps`. */
  const from = async (
    reads: readonly PlanRead[],
    on: PlanRead,
    steps: (view: DrawnBody, asked: readonly PlanRead[]) => Promise<void>
  ): Promise<void> => {
    const asked: PlanRead[] = [];
    const view = renderBody(root, { reads: failed(asked, ...reads) });
    try {
      act(() => retryOf(view, on).focus());
      expect(document.activeElement).toBe(retryOf(view, on));
      await steps(view, asked);
    } finally {
      view.unmount();
    }
  };
  /** Fails the case where the focus is on the page's body, or anywhere outside the view. */
  const inTheView = (view: RenderResult, step: string): void => {
    expect(document.activeElement, `${step}: the focus fell to the page's body`).not.toBe(
      document.body
    );
    expect(
      view.container.contains(document.activeElement),
      `${step}: the focus left the view`
    ).toBe(true);
  };
  /** Fails the case where the line of `read`, running again, is not drawn, its Retry does not
   *  read busy, or the focus is off that Retry. */
  const runningAgain = (view: RenderResult, read: PlanRead): void => {
    const retry = retryOf(view, read);
    expect(retry.getAttribute("aria-busy"), `the ${read} read's Retry does not read busy`).toBe(
      "true"
    );
    expect(document.activeElement, `the ${read} read running again moved the focus`).toBe(retry);
  };

  // Failed, then running again once its Retry is pressed, then answered.
  await from(["plan"], "plan", async (view, asked) => {
    await userEvent.keyboard("{Enter}");
    expect(asked).toEqual(["plan"]);
    view.redraw(root, planRunsAgain);
    inTheView(view, "the read Retry asked again is out");
    runningAgain(view, "plan");
    view.redraw(root, ANSWERED);
    await settled();
    inTheView(view, "the read Retry asked again has answered");
    expect(
      focusedRow(),
      "the read Retry asked again answered leaves the focus off the first row"
    ).toBe(D("t1"));
  });
  // Failed, then running again once its Retry is pressed, then refused again: the Retry, the same
  // control all the while, keeps the focus.
  await from(["plan"], "plan", async (view) => {
    await userEvent.keyboard("{Enter}");
    view.redraw(root, planRunsAgain);
    inTheView(view, "the read Retry asked again is out");
    runningAgain(view, "plan");
    view.redraw(root, failedAs([], [{ failure: 2, read: "plan", retrying: false }], false));
    inTheView(view, "the read Retry asked again is refused again");
    expect(document.activeElement, "the read refused again leaves the focus off its Retry").toBe(
      retryOf(view, "plan")
    );
  });
  // Failed, then running again once its Retry is pressed, then answered with no task: the view
  // draws the issue's empty line, and the focus goes to its tree, which is all the view holds.
  await from(["plan"], "plan", async (view) => {
    await userEvent.keyboard("{Enter}");
    view.redraw(root, planRunsAgain);
    inTheView(view, "the read Retry asked again is out");
    runningAgain(view, "plan");
    view.redraw(issue([]), ANSWERED);
    await settled();
    inTheView(view, "the read Retry asked again has answered with no task");
    expect(
      document.activeElement,
      "the read Retry asked again answered with no task leaves the focus off the view's tree"
    ).toBe(view.container.querySelector(`[role="tree"][aria-label="${CONTROL_LABELS.tree}"]`));
    expect(view.container.textContent).toContain(EMPTY_STATE_LINES.plan);
    // The tree the focus rests on is described by the empty line, so a screen reader says it.
    const tree = document.activeElement;
    const described = tree?.getAttribute("aria-describedby") ?? "";
    expect(
      described === "" ? undefined : document.getElementById(described)?.textContent,
      "the view's tree is not described by the empty line"
    ).toBe(EMPTY_STATE_LINES.plan);
    expect(tree?.getAttribute("aria-busy"), "the tree of a view whose reads answered is busy").toBe(
      "false"
    );
  });
  // Both refused, and the statements line's Retry pressed: that read runs again with its line
  // drawn, and once it answers its line goes, and the plan's line stays.
  await from(["plan", "statements"], "statements", async (view, asked) => {
    await userEvent.keyboard("{Enter}");
    expect(asked).toEqual(["statements"]);
    view.redraw(
      root,
      failedAs(
        [],
        [
          { failure: 1, read: "plan", retrying: false },
          { failure: 1, read: "statements", retrying: true },
        ],
        true
      )
    );
    inTheView(view, "the statements read Retry asked again is out");
    runningAgain(view, "statements");
    view.redraw(root, failed([], "plan"));
    await settled();
    expect(
      document.activeElement,
      "the statements line's Retry pressed leaves the focus off the plan's Retry"
    ).toBe(retryOf(view, "plan"));
  });
  // Asked again with no press, with the focus on its Retry - on the window's focus, or on an
  // event - and answered.
  await from(["plan"], "plan", async (view, asked) => {
    view.redraw(root, planRunsAgain);
    inTheView(view, "the read the page asked again is out");
    runningAgain(view, "plan");
    view.redraw(root, ANSWERED);
    await settled();
    inTheView(view, "the read the page asked again has answered");
    expect(asked).toEqual([]);
    expect(
      focusedRow(),
      "the read the page asked again answered leaves the focus off the first row"
    ).toBe(D("t1"));
  });
});

// A failed line says its failure in an alert, which a screen reader reads each time the alert is
// drawn anew. A refused read running again that stops with no new refusal - its run paused,
// waiting for the network - keeps the line's alert as it was, so nothing is said again; a new
// refusal draws the alert anew, so the new failure is said. The line counts by the read's own
// failures (`failure`), not by the runs it saw end.
test("a failed line says its failure again only on a new refusal, not when a run stops without one", () => {
  setViewport(1440);
  const root = issue([task("t1")]);
  const view = renderBody(root, {
    reads: failedAs([], [{ failure: 1, read: "plan", retrying: true }], true),
  });
  try {
    const alert = () =>
      view.container.querySelector('[data-plan-unreadable="plan"] [role="alert"]');
    const running = alert();
    if (running === null) throw new Error("the plan's failed line draws no alert");
    view.redraw(root, failedAs([], [{ failure: 1, read: "plan", retrying: false }], false));
    expect(alert(), "a run that stopped with no new refusal says the failure again").toBe(running);
    view.redraw(root, failedAs([], [{ failure: 2, read: "plan", retrying: false }], false));
    const refused = alert();
    expect(refused, "a new refusal leaves the plan's failed line").not.toBeNull();
    expect(refused, "a new refusal says nothing again").not.toBe(running);
  } finally {
    view.unmount();
  }
});

/** The Retry of the line that says `read` failed. */
function retryOf(view: RenderResult, read: PlanRead): HTMLElement {
  const retry = view.container.querySelector<HTMLElement>(
    `[data-plan-unreadable="${read}"] button`
  );
  if (retry === null) throw new Error(`the line saying the ${read} read failed draws no Retry`);
  return retry;
}

// `t p` with a read refused: the page's chord focuses the view's tree (`useIssueKeymap.ts`'s
// `reachPart`), which holds nothing while the reads have not answered, and the stage hands the
// focus on to the first Retry, from wherever the reader stood: here a control outside the view.
test("the view's tree focused with a read refused hands the focus to its Retry", () => {
  setViewport(1440);
  const control = document.createElement("button");
  document.body.append(control);
  const view = renderBody(issue([task("t1")]), { reads: failed([], "plan") });
  try {
    act(() => control.focus());
    expect(document.activeElement).toBe(control);
    const tree = view.container.querySelector<HTMLElement>(
      `[role="tree"][aria-label="${CONTROL_LABELS.tree}"]`
    );
    act(() => tree?.focus({ preventScroll: true }));
    expect(document.activeElement, "the tree focused with a read refused keeps the focus").toBe(
      retryOf(view, "plan")
    );
  } finally {
    view.unmount();
    control.remove();
  }
});

// A focus that moves onto the view's tree from inside the view - a reader moving on from the
// Retry, or a screen reader's cursor, which moves the focus onto what it reads - is the reader's
// own, and stays on the tree: only a focus from outside the view is handed on to the Retry.
test("a focus moved onto the view's tree from its Retry stays on the tree", async () => {
  setViewport(1440);
  const view = renderBody(issue([task("t1")]), { reads: failed([], "plan") });
  try {
    const tree = view.container.querySelector<HTMLElement>(
      `[role="tree"][aria-label="${CONTROL_LABELS.tree}"]`
    );
    if (tree === null) throw new Error("the view draws no tree");
    // The stage gives the Retry the focus as the view is drawn, and counts a focus moved off it
    // onto the tree in that same frame as the chord's (`slots/stage.tsx`'s `placed`): a reader
    // moves a frame later at the soonest.
    await aFrame();
    act(() => retryOf(view, "plan").focus());
    expect(document.activeElement).toBe(retryOf(view, "plan"));
    act(() => tree.focus({ preventScroll: true }));
    expect(
      document.activeElement,
      "a focus moved from the Retry onto the tree is sent back to the Retry"
    ).toBe(tree);
    // The tree holds nothing while its reads have not answered, and reads busy only while a read
    // is out: a refused read that is not running again leaves it not busy.
    expect(
      tree.getAttribute("aria-busy"),
      "the tree of a view whose refused read is not running reads busy"
    ).toBe("false");
  } finally {
    view.unmount();
  }
});

// A read still out beside one that was refused - here the spec's blocks not yet answered, and
// the plan's refused - leaves the view's tree busy: it holds nothing because a read has not
// answered yet. Once the spec's answer is in, only the refused read is left, waiting for its
// Retry, and the tree is not busy.
test("the view's tree reads busy while a read is out beside a refused one, and not once it answers", async () => {
  setViewport(1440);
  const spec = Promise.withResolvers<ArtifactBlock[]>();
  const blocks = spyOn(api, "getArtifactBlocks").mockImplementation(((id: string) =>
    id === PLAN_ARTIFACT ? Promise.reject(new Error("refused")) : spec.promise) as never);
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  const view = renderSlot(slotClient({ planHeld: false, specHeld: false }), issueRead());
  try {
    const busy = () =>
      view.container
        .querySelector(`[role="tree"][aria-label="${CONTROL_LABELS.tree}"]`)
        ?.getAttribute("aria-busy");
    const lines = () =>
      [...view.container.querySelectorAll("[data-plan-unreadable]")].map((line) =>
        line.getAttribute("data-plan-unreadable")
      );
    await waitFor(() =>
      expect(lines(), "the view says nothing of the refused plan read").toEqual(["plan"])
    );
    await settled();
    expect(
      busy(),
      "the tree of a view whose spec read is out beside a refused one is not busy"
    ).toBe("true");
    spec.resolve([]);
    await waitFor(() =>
      expect(busy(), "the tree of a view whose one read not answered is refused reads busy").toBe(
        "false"
      )
    );
    expect(lines(), "the refused plan read's line leaves once the spec's blocks answer").toEqual([
      "plan",
    ]);
  } finally {
    view.unmount();
    blocks.mockRestore();
    names.mockRestore();
  }
});

// A reader who moved the focus from the Retry onto the view's tree keeps it there, and the tree
// leaves the page once the reads answer with tasks: the focus goes on to the first row, as it
// does from a failed line that leaves with the focus in it (`slots/stage.tsx`).
test("the view's tree leaving the page with the focus on it gives the focus to the first row", async () => {
  setViewport(1440);
  const root = issue([task("t1"), task("t2", { needs: ["t1"] })]);
  const view = renderBody(root, { reads: failed([], "plan") });
  try {
    const tree = view.container.querySelector<HTMLElement>(
      `[role="tree"][aria-label="${CONTROL_LABELS.tree}"]`
    );
    if (tree === null) throw new Error("the view draws no tree");
    // A reader moves a frame after the stage gave the Retry the focus at the soonest, as above.
    await aFrame();
    act(() => retryOf(view, "plan").focus());
    act(() => tree.focus({ preventScroll: true }));
    expect(document.activeElement).toBe(tree);
    view.redraw(root, ANSWERED);
    await settled();
    expect(
      document.activeElement,
      "the view's tree leaving the page with the focus on it drops the focus to the page's body"
    ).not.toBe(document.body);
    expect(
      focusedRow(),
      "the view's tree leaving the page with the focus on it leaves the focus off the first row"
    ).toBe(D("t1"));
  } finally {
    view.unmount();
  }
});

// A page opened at the view's address from another issue starts with the focus on the app's main
// element (`app.tsx`), which holds the view: nothing holds that focus, so a Retry drawn then
// takes it, as it takes a focus on the page itself.
test("a Retry drawn while the element around the view holds the focus takes it", async () => {
  setViewport(1440);
  const main = document.createElement("div");
  main.tabIndex = -1;
  document.body.append(main);
  const root = issue([task("t1")]);
  const view = renderBody(root, { container: main, reads: { state: "waiting" } });
  try {
    act(() => focusPageMain(main));
    expect(document.activeElement).toBe(main);
    view.redraw(root, failed([], "plan"));
    await settled();
    expect(
      document.activeElement,
      "a read refused while the element around the view holds the focus leaves the focus off its Retry"
    ).toBe(retryOf(view, "plan"));
  } finally {
    view.unmount();
    main.remove();
  }
});

// The focus leaving the chart lets go of its row by the outline's own rule (`IssueTree.tsx`'s
// `useReleaseFocus`): with no press under way, the row's mark and its heavier curves go at once,
// and Details goes back to the issue's facts with them; a press that takes the focus elsewhere
// keeps the row while it is under way, and lets go of it once it has ended, in the task after
// its release, where its click has landed.
test("a row lets go of its mark when the focus leaves the chart for another control, at once or once the press has ended", async () => {
  setViewport(1440);
  const view = renderBody(
    issue([task("t3", { needs: ["t1"] }), task("t1"), task("t2", { needs: ["t3"] })]),
    { sizes: HALF_HOURS }
  );
  try {
    const chart = view.getByRole("button", { name: PLAN_WORDS.chart });
    const place = view.container.querySelector("[data-place]");
    const marked = () => rowOf(view, "t2").classList.contains("bg-page-step-tint");
    const curve = () =>
      view.container
        .querySelector(`[data-plan-link="${D("t3")} ${D("t2")}"]`)
        ?.getAttribute("stroke-width");
    act(() => rowOf(view, "t2").focus());
    expect([marked(), curve(), place?.getAttribute("data-focused")]).toEqual([true, "2", D("t2")]);
    act(() => chart.focus());
    expect([marked(), curve(), place?.getAttribute("data-focused")]).toEqual([false, "1.4", ""]);

    const user = userEvent.setup();
    act(() => rowOf(view, "t2").focus());
    await user.pointer({ keys: "[MouseLeft>]", target: chart });
    expect(document.activeElement).toBe(chart);
    expect([marked(), curve()]).toEqual([true, "2"]);
    await user.pointer({ keys: "[/MouseLeft]", target: chart });
    await act(async () => {
      const { promise, resolve } = Promise.withResolvers<void>();
      setTimeout(resolve, 0);
      await promise;
    });
    expect([marked(), curve(), place?.getAttribute("data-focused")]).toEqual([false, "1.4", ""]);
  } finally {
    view.unmount();
  }
});

// A cycle is one line that lists the tasks in it. It stands where the order puts it, after the
// step its tasks need and before the step that waits on one of them, and an address naming one
// of its tasks lands on a row.
test("tasks that need each other are one line at their place, and rows at that place as steps", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const second = task("t5", { needs: ["t4"] });
  const root = issue([
    task("t6", { needs: ["t5"] }),
    task("t4", { needs: ["t5", "t1"] }),
    second,
    task("t1", { parentLine: serves("r1", "The page draws the conversation") }),
  ]);
  // The address names the cycle's second task. Every task holds 30 minutes.
  const view = renderBody(root, {
    reveal: [root, second],
    sizes: { t1: 30, t4: 30, t5: 30, t6: 30 },
  });
  try {
    // The chart: the step the cycle needs, the cycle's line, and the step after it, whose bar
    // starts where the cycle's task it needs ends: t5 plans from its dependencies outside the
    // cycle, which are none, so from now, and ends 30 minutes on.
    const drawn = [
      ...view.container.querySelectorAll(
        "[data-plan-chart] :is([data-plan-bar-row], [data-plan-cycle])"
      ),
    ].map((row) => row.getAttribute("data-node-id") ?? "cycle");
    expect(drawn).toEqual([D("t1"), "cycle", D("t6")]);
    expect(sinceNow(rowOf(view, "t6"))).toBe(30 * MINUTE);
    expect(rowOf(view, "t6").querySelector("[data-plan-need]")?.textContent).toBe("Task t5");
    const lines = [...view.container.querySelectorAll("[data-plan-cycle]")];
    expect(lines).toHaveLength(1);
    expect(lines[0]?.textContent).toContain(PLAN_WORDS.cycle);
    // Each task in the line is the link a reader follows to that task.
    expect(
      [...(lines[0]?.querySelectorAll("a") ?? [])].map((link) => [
        link.textContent,
        link.getAttribute("href"),
      ])
    ).toEqual([
      ["Task t4", `/issues/${KEY}/artifacts/${PLAN}#b-t4`],
      ["Task t5", `/issues/${KEY}/artifacts/${PLAN}#b-t5`],
    ]);
    // The address puts the focus on the cycle's row, which stands for the task it names in
    // Details, and the arrows go from it to the steps on either side of it, as they pass over it.
    const cycle = view.container.querySelector<HTMLElement>("[data-plan-cycle-row]");
    await waitFor(() => expect(document.activeElement).toBe(cycle));
    expect(cycle?.getAttribute("data-plan-cycle-row")).toBe(`${D("t4")} ${D("t5")}`);
    expect(focusedRow()).toBe(D("t5"));
    expect(view.container.querySelector("[data-place]")?.getAttribute("data-focused")).toBe(
      D("t5")
    );
    await user.keyboard("j");
    expect(focusedRow()).toBe(D("t6"));
    act(() => cycle?.focus());
    await user.keyboard("k");
    expect(focusedRow()).toBe(D("t1"));
    // A focus inside the cycle's row, on one of its task links, takes the focus for the row from
    // the step that held it, as a focus inside a step's row does: the row is the one tab stop and
    // Details draws the task the row stands for, the one the address names, not the link's
    // (`CycleRow`).
    const place = view.container.querySelector("[data-place]");
    expect(place?.getAttribute("data-focused")).toBe(D("t1"));
    const link = cycle?.querySelector<HTMLElement>("a[href]") ?? null;
    expect(link?.getAttribute("href")).toBe(`/issues/${KEY}/artifacts/${PLAN}#b-t4`);
    act(() => link?.focus());
    expect(document.activeElement).toBe(link);
    expect(
      [...view.container.querySelectorAll('[role="treeitem"][tabindex="0"]')].map((row) =>
        row.getAttribute("data-plan-cycle-row")
      )
    ).toEqual([`${D("t4")} ${D("t5")}`]);
    expect(place?.getAttribute("data-focused")).toBe(D("t5"));

    // The steps: the same line, and the cycle's tasks as rows where the order puts the cycle.
    await showSteps(view);
    expect(rowIds(view.container)).toEqual([D("t1"), D("t4"), D("t5"), D("t6")]);
    expect(view.container.querySelectorAll("[data-plan-cycle]")).toHaveLength(1);
  } finally {
    view.unmount();
  }
});

test("a plan whose every task is in a cycle draws the line, and its tasks as steps", async () => {
  setViewport(1440);
  const view = renderBody(issue([task("t1", { needs: ["t2"] }), task("t2", { needs: ["t1"] })]));
  try {
    expect(view.container.querySelectorAll("[data-plan-bar-row]")).toHaveLength(0);
    expect(view.container.querySelectorAll("[data-plan-cycle]")).toHaveLength(1);
    expect(view.container.querySelectorAll('[role="tree"]')).toHaveLength(1);
    // The chart draws no bar, so the cycle's row is its one Tab stop.
    expect(
      [...view.container.querySelectorAll('[role="treeitem"][tabindex="0"]')].map((row) =>
        row.getAttribute("data-plan-cycle-row")
      )
    ).toEqual([`${D("t1")} ${D("t2")}`]);
    expect(view.container.textContent).not.toContain(EMPTY_STATE_LINES.plan);
    await showSteps(view);
    expect(rowIds(view.container)).toEqual([D("t1"), D("t2")]);
    expect(view.container.textContent).not.toContain(EMPTY_STATE_LINES.plan);
  } finally {
    view.unmount();
  }
});

test("a plan with no tasks says so in the one line the page has for it, and draws no control", () => {
  setViewport(1440);
  const view = renderBody(issue([]));
  try {
    expect(view.container.querySelectorAll("[data-plan-switch]")).toHaveLength(0);
    expect(view.container.querySelectorAll("[data-plan-chart]")).toHaveLength(0);
    expect(view.container.querySelectorAll("[data-plan-cycle]")).toHaveLength(0);
    expect(view.container.textContent).toContain(EMPTY_STATE_LINES.plan);
  } finally {
    view.unmount();
  }
  // While its reads are out (`slots/view-plan.tsx`) a view with no task is one whose tasks have
  // not arrived, and it draws nothing - no line, no switch and no chart.
  const held = renderBody(issue([]), { reads: { state: "waiting" } });
  try {
    expect(held.container.querySelectorAll("[data-plan-switch]")).toHaveLength(0);
    expect(held.container.querySelectorAll("[data-plan-chart]")).toHaveLength(0);
    expect(held.container.querySelector("[data-plan-body]")?.textContent).toBe("");
  } finally {
    held.unmount();
  }
});

test("a task whose needs names a task the plan does not hold keeps the plan's own order", () => {
  setViewport(1440);
  const view = renderBody(
    issue([
      task("t2", { needs: ["t9"], parentLine: serves("r1", "The page draws the conversation") }),
      task("t1"),
    ]),
    { sizes: { t1: 30, t2: 30 } }
  );
  try {
    expect(rowIds(view.container)).toEqual([D("t2"), D("t1")]);
    // Both plan from now, and the need of a task the plan does not hold makes t2 wait on nothing.
    expect(
      ["t2", "t1"].map((id) => [
        sinceNow(rowOf(view, id)),
        rowOf(view, id).getAttribute("data-plan-reason"),
      ])
    ).toEqual([
      [0, null],
      [0, null],
    ]);
    expect(view.container.querySelectorAll("[data-plan-need]")).toHaveLength(0);
    expect(view.container.querySelectorAll("[data-plan-cycle]")).toHaveLength(0);
  } finally {
    view.unmount();
  }
});

// The filter's view hands the tasks over grouped by the statement each one serves, which is the
// spec's order. The walk starts from each task nothing needs, in the order the plan is written
// in, and places the tasks one needs above it, so a task that needs nothing stands just above the
// first task that needs it, not at the top. Each task is drawn once.
test("a task stands just above the first task that needs it, not at the top", () => {
  setViewport(1440);
  // The view hands the third task over first and the first twice, by the statements they serve;
  // the plan writes the three in their numbers' order, and the third needs the first. Nothing
  // needs the second or the third, so the walk starts from the second, then from the third,
  // which places the first just above it.
  const view = renderBody(
    issue([task("t3", { needs: ["t1"] }), task("t1"), task("t2"), task("t1")]),
    { sizes: HALF_HOURS, written: ["t1", "t2", "t3"] }
  );
  try {
    expect(rowIds(view.container)).toEqual([D("t2"), D("t1"), D("t3")]);
    expect(["t2", "t1", "t3"].map((id) => sinceNow(rowOf(view, id)))).toEqual([0, 0, 30 * MINUTE]);
  } finally {
    view.unmount();
  }
});

// The written order reads the plan's blocks under the key `useIssueTree` fills, and sends no
// read of its own: on a client that counts every read stale at once, an enabled observer would
// fetch them again on mount. The order follows those blocks when the tree's read changes them.
test("the written order reads the cached blocks and sends no blocks read of its own", async () => {
  setViewport(1440);
  const client = new DispatchQueryClient({
    defaultOptions: { queries: { retry: false, staleTime: 0 } },
  });
  const read = spyOn(api, "getArtifactBlocks").mockResolvedValue([]);
  const view = renderBody(issue([task("t3", { needs: ["t1"] }), task("t1"), task("t2")]), {
    client,
    written: ["t1", "t2", "t3"],
  });
  try {
    expect(read, "the body sends a read of the plan's blocks of its own").not.toHaveBeenCalled();
    expect(rowIds(view.container)).toEqual([D("t2"), D("t1"), D("t3")]);
    await act(async () => {
      client.setQueryData(
        artifactBlocksQuery(PLAN_ARTIFACT).queryKey,
        ["t3", "t1", "t2"].map((id) => taskBlock(id))
      );
      const { promise, resolve } = Promise.withResolvers<void>();
      setTimeout(resolve, 0);
      await promise;
    });
    expect(rowIds(view.container)).toEqual([D("t1"), D("t3"), D("t2")]);
    expect(read, "the body sends a read of the plan's blocks of its own").not.toHaveBeenCalled();
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

// A task that holds no words is named by the page's word for its kind wherever the view names it
// - its own row, the line of a cycle it is in and the needs of a task that waits on it - and
// never by its id, which is nobody's word.
test("a task with no words is named by its kind, never by its id", async () => {
  setViewport(1440);
  const blank = (blockId: string, needs: readonly string[] = []): TreeNode => ({
    ...task(blockId, { needs }),
    text: "",
  });
  const view = renderBody(
    issue([
      blank("t1"),
      task("t2", { needs: ["t1"] }),
      blank("t3", ["t4"]),
      task("t4", { needs: ["t3"] }),
    ])
  );
  try {
    const kind = NODE_TYPE_NAMES.plan_task;
    expect(rowOf(view, "t1").querySelector("[data-node-words]")?.textContent).toBe(kind);
    expect(rowOf(view, "t2").querySelector("[data-plan-need]")?.textContent).toBe(kind);
    const cycles = [...view.container.querySelectorAll("[data-plan-cycle]")];
    expect(cycles).toHaveLength(1);
    expect([...(cycles[0]?.querySelectorAll("a") ?? [])].map((link) => link.textContent)).toEqual([
      kind,
      "Task t4",
    ]);
    for (const id of ["t1", "t3"]) expect(view.container.textContent).not.toContain(D(id));
    // Under "Steps" the row that waits on it names it after "needs" by the same word: the tree's
    // name of its needs chip, read on the chip, since the outline's row draws the kind's tag
    // "plan task" on every task row.
    await showSteps(view);
    expect(rowOf(view, "t2").textContent).toContain(kind);
    expect(rowOf(view, "t2").querySelector("[data-node-chip] [data-chip-name]")?.textContent).toBe(
      kind
    );
    for (const id of ["t1", "t3"]) expect(view.container.textContent).not.toContain(D(id));
  } finally {
    view.unmount();
  }
});

// The view names no need from its own node. The tree hands a `needs` chip over with no reading
// while the names read is out, and where the server's name of the target ends inside its
// directive's opening line, as for a task whose `needs` holds eleven pointers on one line. While
// a chip has no reading the row draws no need for it, whatever the names store holds for the
// task it points at, and "· needs" only when it draws a need: an empty need after "· needs"
// names no task at all.
test("a need the tree has not named draws no empty need and no '· needs' with nothing after it", () => {
  setViewport(1440);
  // The third task needs the first two, the fourth the first alone; the tree names the second
  // and not the first.
  const root = issue([
    task("t1"),
    task("t2"),
    task("t3", { needs: ["t1", "t2"] }),
    task("t4", { needs: ["t1"] }),
  ]);
  const unnamed: TreeNode = {
    ...root,
    children: root.children.map((one) => ({
      ...one,
      chips: one.chips.map((chip) =>
        chip.ref.endsWith("#b-t1") ? { ...chip, reading: undefined } : chip
      ),
    })),
  };
  const view = renderBody(unnamed);
  try {
    const [both, alone] = ["t3", "t4"].map((blockId) => rowOf(view, blockId));
    expect(
      [...(both?.querySelectorAll("[data-plan-need]") ?? [])].map((one) => [
        one.getAttribute("data-plan-need"),
        one.textContent,
      ])
    ).toEqual([[D("t2"), "Task t2"]]);
    expect(both?.querySelector("[data-plan-facts]")?.textContent).toContain(PLAN_WORDS.needs);
    expect(alone?.querySelectorAll("[data-plan-need]")).toHaveLength(0);
    expect(alone?.querySelector("[data-plan-facts]")?.textContent).not.toContain(PLAN_WORDS.needs);
  } finally {
    view.unmount();
  }
});

// The Gantt chart: the shapes it draws, what a row says where it draws no
// planned bar, the axis and its clock, the due mark, the keys and the kinds of row; and through the
// slot, what it draws while each of its reads is out, refused or moved by a refresh (check
// v-reads).

// R4: the chart allows one tick for each 48 px of its axis column, and never more than 12: no tick
// on a column too narrow for one label, one tick below 96 px and two from 96 px, four on the
// column a 1024 px window draws beside the Contents pane, and 12 from 576 px up.
test("`axisTicksFor` allows 0 ticks at 47 px, 1 at 95 px, 2 at 96 px, 4 at 228 px, 12 at 624 px and 12 at 700 px", () => {
  expect([47, 95, 96, 228, 624, 700].map(axisTicksFor)).toEqual([0, 1, 2, 4, 12, 12]);
});

/** Draws `GanttChart` alone over `rows`, laid out at `now` with `due` and 12 ticks in the reader's
 *  zone, with no handler of the page's: for the shapes of rows given as the chart's own type
 *  rather than made from a plan. */
function renderChart(
  rows: readonly GanttRow[],
  { due, now }: { due?: string; now: number }
): RenderResult {
  const timeZone = new Intl.DateTimeFormat().resolvedOptions().timeZone;
  const layout = planChart(planOrder(rows), { due, now, ticks: 12, timeZone });
  return render(
    <GanttChart
      heading={PLAN_WORDS.steps}
      holdsEscape={false}
      land={undefined}
      layout={layout}
      onAxisTicks={() => {}}
      onEnterRow={() => {}}
      onFocusRow={() => {}}
      onLand={() => {}}
      renderCycle={() => null}
      renderFacts={() => null}
      renderLabel={(row) => row.label}
      reveal={undefined}
      rowMarks={(key) => ({ "data-node-id": key, "data-node-row": "" })}
      timeZone={timeZone}
    />
  );
}

/** The drawn row of `key` in a chart, whatever kind of row it is. */
function chartRow(view: RenderResult, key: string): HTMLElement {
  const row = view.container.querySelector<HTMLElement>(`[data-plan-bar-row="${CSS.escape(key)}"]`);
  if (row === null) throw new Error(`the chart draws no row of ${key}`);
  return row;
}

// R3: an arrow is marked as in the warning colour only where the actual times break its order: X
// started while Y, which X is blocked by, had not ended. Z, blocked by Y too and not started, is not.
test("only the arrow whose actual times break its order carries `data-plan-link-warning`", () => {
  const view = renderChart(
    [
      {
        dependsOn: [],
        end: NOW - 30 * MINUTE,
        estimate: 60,
        key: "Y",
        label: "Y",
        start: NOW - 120 * MINUTE,
      },
      {
        dependsOn: ["Y"],
        estimate: 30,
        key: "X",
        label: "X",
        start: NOW - 60 * MINUTE,
      },
      { dependsOn: ["Y"], estimate: 30, key: "Z", label: "Z" },
    ],
    { now: NOW }
  );
  try {
    const arrow = (key: string) => view.container.querySelector(`[data-plan-link="Y ${key}"]`);
    expect(["X", "Z"].map((key) => arrow(key)?.hasAttribute("data-plan-link-warning"))).toEqual([
      true,
      false,
    ]);
  } finally {
    view.unmount();
  }
});

/** The instants a row's times are written in, as the chart writes them in the reader's zone. */
function rowTimes(): Intl.DateTimeFormat {
  return new Intl.DateTimeFormat(undefined, {
    day: "numeric",
    hour: "2-digit",
    hourCycle: "h23",
    minute: "2-digit",
    month: "short",
    timeZone: new Intl.DateTimeFormat().resolvedOptions().timeZone,
  });
}

/** A row's name: its label, then its words, matched as they are written. */
function named(label: string, words: string): RegExp {
  return new RegExp(
    `^${label}${words === "" ? "" : `\\s*${words.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")}`}$`
  );
}

// R6539 M2: the actual bar, the overrun and the arrows are hidden from a screen reader, so each row
// says in words what they show, and its name reads them. Y, which ran from 17:00 to 18:30, says when
// it started and ended. X, which started at 18:00 while Y was open and is past its planned end of
// 18:30, says when it started, that it is past its planned end and that it started before the end
// of Y. Z, which has not started and is not past its planned end, says none of these. The arrow
// from Y to X, in the warning colour, is dashed, so its colour is not all that tells it apart; the
// arrow from Y to Z is not.
test("a row's name says when it ran, that it is past its planned end and which row it started before the end of, and its warning arrow is dashed", () => {
  const view = renderChart(
    [
      {
        dependsOn: [],
        end: NOW - 30 * MINUTE,
        estimate: 60,
        key: "Y",
        label: "Y",
        start: NOW - 120 * MINUTE,
      },
      { dependsOn: ["Y"], estimate: 30, key: "X", label: "X", start: NOW - 60 * MINUTE },
      { dependsOn: ["Y"], estimate: 30, key: "Z", label: "Z" },
    ],
    { now: NOW }
  );
  try {
    const format = rowTimes();
    expect(chartRow(view, "Y")).toHaveAccessibleName(
      named(
        "Y",
        `${PLAN_WORDS.started} ${format.format(NOW - 120 * MINUTE)} ${PLAN_WORDS.ended} ${format.format(NOW - 30 * MINUTE)}`
      )
    );
    expect(chartRow(view, "X")).toHaveAccessibleName(
      named(
        "X",
        `${PLAN_WORDS.started} ${format.format(NOW - 60 * MINUTE)} ${PLAN_WORDS.past_planned_end} ${PLAN_WORDS.started_before_end_of} Y`
      )
    );
    expect(chartRow(view, "Z")).toHaveAccessibleName(named("Z", ""));
    const dash = (key: string) =>
      view.container.querySelector(`[data-plan-link="Y ${key}"]`)?.getAttribute("stroke-dasharray");
    expect(["X", "Z"].map(dash)).toEqual(["5 3", null]);
  } finally {
    view.unmount();
  }
});

// TD6539 N2, as the plan owner ruled. S, a finished task whose end landed at 18:30 and whose
// start never did, draws no bar and says in its track "Ended" and its end, then that its start is
// not recorded; its name says its end once. N, a task that never ran on an issue closed at 18:50,
// draws no bar and says it did not run and when the issue closed. C, a task a default that has
// ended carries, with no record of its own, draws no bar and says no time is recorded for it.
test("a finished task with no start says when it ended and that its start is not recorded, a task that never ran says when the issue closed, and a carried task with no record says no time is recorded", () => {
  const view = renderChart(
    [
      { dependsOn: [], end: NOW - 30 * MINUTE, estimate: 60, key: "S", label: "S" },
      { closed: NOW - 10 * MINUTE, dependsOn: [], estimate: 30, key: "N", label: "N" },
      { dependsOn: [], ended: true, estimate: 30, key: "C", label: "C" },
    ],
    { now: NOW }
  );
  try {
    const format = rowTimes();
    const endedAt = `${PLAN_WORDS.ended} ${format.format(NOW - 30 * MINUTE)}`;
    const ended = `${endedAt}${PLAN_WORDS.start_not_recorded}`;
    const notRun = `${PLAN_WORDS.not_run} ${format.format(NOW - 10 * MINUTE)}`;
    expect(
      ["S", "N", "C"].map((key) => {
        const row = chartRow(view, key);
        return [
          row.getAttribute("data-plan-reason"),
          row.querySelector("[data-plan-bar]") !== null,
          row.querySelector("[data-plan-track-reason]")?.textContent,
        ];
      })
    ).toEqual([
      ["no-start", false, ended],
      ["not-run", false, notRun],
      ["no-time", false, "No time recorded for this task"],
    ]);
    expect(ended).toBe(`Ended ${format.format(NOW - 30 * MINUTE)}; start not recorded`);
    expect(notRun).toBe(`Not run; the issue closed ${format.format(NOW - 10 * MINUTE)}`);
    // The name says S's end once, and the words after it. The test's DOM parts two sibling spans
    // with a space when it computes a name, so it reads one between the time and those words.
    expect(chartRow(view, "S")).toHaveAccessibleName(
      new RegExp(`^S\\s*${endedAt}\\s?${PLAN_WORDS.start_not_recorded}$`)
    );
    expect(chartRow(view, "N")).toHaveAccessibleName(named("N", notRun));
  } finally {
    view.unmount();
  }
});

// TD6539 F2: an actual bar whose end `planChart` holds at its start - here a step the server
// started 3 minutes after the browser's now - has no length; it is drawn from its start at the
// narrowest width a shape takes. A shape of no length at the axis's end grows to the left from
// there, so it stays inside the column.
test("an actual bar with no length is drawn from its start at the narrowest width, inside its column", () => {
  const timeZone = new Intl.DateTimeFormat().resolvedOptions().timeZone;
  const started = NOW + 3 * MINUTE;
  const layout = planChart(planOrder([{ dependsOn: [], key: "S", label: "S", start: started }]), {
    now: NOW,
    ticks: 12,
    timeZone,
  });
  const line = layout.rows[0];
  const actual = line?.kind === "row" ? line.actual : undefined;
  expect(actual).toEqual({ from: started, to: started });
  const { axis } = layout;
  const at = ((started - axis.from) / (axis.to - axis.from)) * 100;
  expect(actual === undefined ? undefined : spanStyle(axis, actual)).toEqual({
    left: `${at}%`,
    minWidth: SHAPE_MIN_WIDTH,
    width: "0%",
  });
  expect(spanStyle(axis, { from: axis.to, to: axis.to })).toEqual({
    minWidth: SHAPE_MIN_WIDTH,
    right: "0%",
    width: "0%",
  });
});

test("ticks follow the reader's clock across local midnight", () => {
  const local = (day: number, hour: number) => new Date(2026, 10, day, hour).toISOString();
  const view = renderChart(
    [{ dependsOn: [], estimate: 300, key: "A", label: "A", plansFrom: Date.parse(local(24, 21)) }],
    { now: Date.parse(local(24, 21)) }
  );
  try {
    expect(
      [...view.container.querySelectorAll("[data-plan-head] [data-plan-tick]")].map((tick) =>
        tick.getAttribute("data-at")
      )
    ).toEqual([
      local(24, 21),
      local(24, 22),
      local(24, 23),
      local(25, 0),
      local(25, 1),
      local(25, 2),
    ]);
  } finally {
    view.unmount();
  }
});

// R2, R6: a row that draws no planned bar says why in its track, in muted words: a task with no
// size says "No estimate", and a task that waits on a row whose end is not known says "Waits on"
// and that row's label, the task's own line.
test("a row with no planned bar says why in its track: Waits on and a label, or No estimate", () => {
  setViewport(1440);
  const view = renderBody(issue([task("t1"), task("t2", { needs: ["t1"] })]), {
    sizes: { t2: 30 },
  });
  try {
    expect(
      ["t1", "t2"].map((id) => {
        const row = rowOf(view, id);
        return [
          row.querySelector("[data-plan-bar]"),
          row.getAttribute("data-plan-reason"),
          row.getAttribute("data-plan-waits-on"),
          row.querySelector("[data-plan-track]")?.textContent,
        ];
      })
    ).toEqual([
      [null, "no-estimate", null, PLAN_WORDS.no_estimate],
      [null, "waits", D("t1"), `${PLAN_WORDS.waits_on} Task t1`],
    ]);
    expect([estimateOf(rowOf(view, "t1")), estimateOf(rowOf(view, "t2"))]).toEqual([
      PLAN_WORDS.no_estimate,
      "30m",
    ]);
  } finally {
    view.unmount();
  }
});

// R4: the chart takes now again each minute (`useMinute`), so a minute later the now line, the
// overrun of a task open past its planned end and that task's end, which is now while it is open,
// each stand one minute on. The task's Legion task started an hour ago, and it holds 30 minutes.
test("the now line, the overrun and an open row's end move when a minute passes", async () => {
  setViewport(1440);
  await onFakeClock(async () => {
    setSystemTime(new Date(NOW));
    const view = renderBody(issue([task("t1")]), {
      sizes: { t1: 30 },
      stepsRead: {
        issue: KEY,
        tasks: [
          {
            needs: null,
            steps: [
              stepRecord({
                ended_at: null,
                id: "t1-run",
                result: "",
                started_at: new Date(NOW - 60 * MINUTE).toISOString(),
                task: "t1",
              }),
            ],
            task: "t1",
          },
        ],
      },
    });
    try {
      const row = rowOf(view, "t1");
      const moving = () => [
        nowOf(row),
        shapeOf(row, "[data-plan-overrun]")?.to,
        Date.parse(row.getAttribute("data-plan-end") ?? ""),
      ];
      expect(shapeOf(row, "[data-plan-actual]")).toEqual({ from: NOW - 60 * MINUTE, to: NOW });
      expect(shapeOf(row, "[data-plan-overrun]")?.from).toBe(NOW - 30 * MINUTE);
      expect(moving()).toEqual([NOW, NOW, NOW]);
      await jump(MINUTE);
      expect(moving()).toEqual([NOW + MINUTE, NOW + MINUTE, NOW + MINUTE]);
    } finally {
      view.unmount();
      setSystemTime();
    }
  });
});

/** Each fact a row's body draws under Steps (`NodeFacts`), as its label and its value. */
function stepFactsOf(row: HTMLElement): [string, string][] {
  return [...row.querySelectorAll("[data-node-body] dt")].map((term) => [
    term.textContent ?? "",
    term.nextElementSibling?.textContent ?? "",
  ]);
}

// Under Steps a task's row says its estimate as its row in the chart does, and a task that holds
// no size says "No estimate": a fact of the row's body, which the focused row draws.
test("under Steps a task says its estimate, and a task with no size says No estimate", async () => {
  setViewport(1440);
  const view = renderBody(issue([task("t1"), task("t2")]), { sizes: { t1: 45 } });
  try {
    await showSteps(view);
    act(() => rowOf(view, "t1").focus());
    expect(stepFactsOf(rowOf(view, "t1"))).toEqual([[nodeFactLabel("size"), "45m"]]);
    act(() => rowOf(view, "t2").focus());
    expect(stepFactsOf(rowOf(view, "t2"))).toEqual([
      [nodeFactLabel("size"), PLAN_WORDS.no_estimate],
    ]);
  } finally {
    view.unmount();
  }
});

// R8: the chart registers the outline's keys under the ids the outline registers them with, each
// once, so `?` names each once: its one tab stop's key, and j, Down, k, Up, Home, End, f, Enter
// and Escape.
test("the chart registers its one tab stop and the outline's nine keys under the outline's ids", () => {
  setViewport(1440);
  const view = renderBody(issue([task("t1")]), { sizes: { t1: 30 } });
  try {
    const enter = treeEnterKey({ moveTo: () => {}, rows: () => [] }).id;
    const issueKeys = appKeymap.describe().filter((binding) => binding.scope === "issue");
    const keysOf = (id: string) =>
      issueKeys.filter((binding) => binding.id === id).map((binding) => [...binding.keys]);
    expect(
      [
        enter,
        "tree-next",
        "tree-previous",
        "tree-first",
        "tree-last",
        "tree-link",
        "tree-edit",
        "tree-leave",
      ].map((id) => [id, keysOf(id)])
    ).toEqual([
      [enter, [["Tab", "Shift+Tab"]]],
      ["tree-next", [["j", "ArrowDown"]]],
      ["tree-previous", [["k", "ArrowUp"]]],
      ["tree-first", [["Home"]]],
      ["tree-last", [["End"]]],
      ["tree-link", [["f"]]],
      ["tree-edit", [["Enter"]]],
      ["tree-leave", [["Escape"]]],
    ]);
  } finally {
    view.unmount();
  }
});

// R6, R8: each kind of row's key, label, what the focus on it puts in Details, where Enter on it
// goes, and whether it is a row under Steps and under a words filter. A Legion task that no plan
// task stands behind - Legion's run and another - puts nothing in Details, so the issue's own
// facts come back; Enter on it goes nowhere, and it is no row under Steps or under a words
// filter. A cycle's row stands for the task the address names, else its first.
test("each kind of row takes the focus, Details and Enter as its kind says", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const own = task("t1");
  const first = task("t5", { needs: ["t6"] });
  const root = issue([own, first, task("t6", { needs: ["t5"] })]);
  const running = (id: string, legionTask: string) =>
    stepRecord({ ended_at: null, id, result: "", task: legionTask });
  const stepsRead: IssueSteps = {
    issue: KEY,
    tasks: [
      { needs: null, steps: [running("default-run", "default")], task: "default" },
      { needs: null, steps: [running("spike-run", "spike")], task: "spike" },
    ],
  };
  const sizes = { t1: 30 };
  const view = renderBody(root, { sizes, stepsRead });
  try {
    const place = view.container.querySelector("[data-place]");
    const focused = () => place?.getAttribute("data-focused");
    const path = () => place?.getAttribute("data-path");
    const words = (row: Element) => row.querySelector("[data-node-words]")?.textContent;
    const cycle = view.container.querySelector<HTMLElement>("[data-plan-cycle-row]");
    expect(rowIds(view.container)).toEqual([D("t1"), D("t5"), "default", "spike"]);
    expect(
      [D("t1"), "default", "spike"].map((key) => [
        words(chartRow(view, key)),
        estimateOf(chartRow(view, key)),
        chartRow(view, key).querySelectorAll("[data-plan-actual]").length,
      ])
    ).toEqual([
      ["Task t1", "30m", 0],
      [PLAN_WORDS.legion_run, PLAN_WORDS.no_estimate, 1],
      ["spike", PLAN_WORDS.no_estimate, 1],
    ]);
    expect([
      cycle?.getAttribute("data-plan-cycle-row"),
      cycle?.getAttribute("data-node-id"),
      cycle?.querySelector("[data-plan-cycle]")?.textContent?.startsWith(PLAN_WORDS.cycle),
    ]).toEqual([`${D("t5")} ${D("t6")}`, D("t5"), true]);

    // A task's row and the cycle's put their task in Details, and Enter goes to it in the
    // conversation; every other row puts the issue's own facts back, and Enter goes nowhere.
    const entered: [string, string | null | undefined, string | null | undefined][] = [];
    for (const [key, row] of [
      [D("t1"), chartRow(view, D("t1"))],
      ["default", chartRow(view, "default")],
      ["spike", chartRow(view, "spike")],
      ["cycle", cycle],
    ] as const) {
      act(() => chartRow(view, D("t1")).focus());
      act(() => row?.focus());
      const before = path();
      await user.keyboard("{Enter}");
      entered.push([key, focused(), path() === before ? "nowhere" : path()]);
    }
    expect(entered).toEqual([
      [D("t1"), D("t1"), conversationPath(own)],
      ["default", "", "nowhere"],
      ["spike", "", "nowhere"],
      ["cycle", D("t5"), conversationPath(first)],
    ]);
    // Under Steps the tasks are rows and the cycle the line above them; no other row is drawn.
    await showSteps(view);
    expect(rowIds(view.container)).toEqual([D("t1"), D("t5"), D("t6")]);
    expect(view.container.querySelectorAll("[data-plan-cycle]")).toHaveLength(1);
  } finally {
    view.unmount();
  }
  // Under a words filter that leaves the own task alone, the chart draws it and no row that no
  // task stands behind.
  const filtered = renderBody(
    { ...root, children: [own], held: 1 },
    { filtered: true, plan: root.children, sizes, stepsRead }
  );
  try {
    expect(rowIds(filtered.container)).toEqual([D("t1")]);
  } finally {
    filtered.unmount();
  }
});

/** The view's empty tree: busy while a read is out. */
function emptyTree(view: RenderResult): Element | null {
  return view.container.querySelector(`[role="tree"][aria-label="${CONTROL_LABELS.tree}"]`);
}

/** The page's names read, answered with no name, which every case through the slot sends. */
function spyNames() {
  return spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
}

// Check v-reads: while the plan's blocks read is out, no row says "No estimate"; once it answers,
// each task whose size is a number from 1 to 10,000 minutes, as the server answers it, shows its
// estimate as `estimateWords` writes it, its planned bar as long, and the tasks with 0, with
// 10,001 and with no size say "No estimate" and draw no planned bar.
test("while the plan's blocks read is out no row says No estimate, and once it answers each size reads as `estimateWords` writes it", async () => {
  setViewport(1440);
  const planAnswer = Promise.withResolvers<ArtifactBlock[]>();
  const blocks = spyOn(api, "getArtifactBlocks").mockImplementation(((id: string) =>
    id === PLAN_ARTIFACT ? planAnswer.promise : Promise.resolve([])) as never);
  const names = spyNames();
  const view = renderSlot(slotClient({ planHeld: false }), issueRead());
  try {
    await waitFor(() => expect(blocks).toHaveBeenCalledWith(PLAN_ARTIFACT));
    await settled();
    expect(rowIds(view.container)).toEqual([]);
    expect(view.container.textContent).not.toContain(PLAN_WORDS.no_estimate);
    await act(async () =>
      planAnswer.resolve([
        taskBlock("t1", 45),
        taskBlock("t2", 120),
        taskBlock("t3", 90),
        taskBlock("t4", 0),
        taskBlock("t5", 10_001),
        taskBlock("t6"),
      ])
    );
    const ids = ["t1", "t2", "t3", "t4", "t5", "t6"];
    await waitFor(() =>
      expect(ids.map((id) => estimateOf(rowOf(view, id)))).toEqual([
        "45m",
        "2h",
        "1h30m",
        PLAN_WORDS.no_estimate,
        PLAN_WORDS.no_estimate,
        PLAN_WORDS.no_estimate,
      ])
    );
    expect(
      ids.map((id) => {
        const bar = shapeOf(rowOf(view, id), "[data-plan-bar]");
        return bar === null ? rowOf(view, id).getAttribute("data-plan-reason") : bar.to - bar.from;
      })
    ).toEqual([
      45 * MINUTE,
      120 * MINUTE,
      90 * MINUTE,
      "no-estimate",
      "no-estimate",
      "no-estimate",
    ]);
  } finally {
    view.unmount();
    blocks.mockRestore();
    names.mockRestore();
  }
});

// With both documents' blocks answered and the steps read out, the view draws no row - no task
// drawn as one Legion never ran before Legion's runs are in - and its tree reads busy.
test("with the blocks answered and the steps read out, the view draws no row and its tree is busy", async () => {
  setViewport(1440);
  const listSteps = spyOn(api, "listSteps").mockReturnValue(new Promise<never>(() => {}));
  const names = spyNames();
  const view = renderSlot(slotClient({ steps: null }), issueRead());
  try {
    await waitFor(() => expect(listSteps).toHaveBeenCalledTimes(1));
    await settled();
    expect(rowIds(view.container)).toEqual([]);
    expect(view.container.textContent).not.toContain(PLAN_WORDS.no_estimate);
    expect(emptyTree(view)?.getAttribute("aria-busy")).toBe("true");
  } finally {
    view.unmount();
    listSteps.mockRestore();
    names.mockRestore();
  }
});

/** The steps read of Legion's run and of t1, each still running for the last hour. */
function runningSteps(): IssueSteps {
  const started = new Date(Date.now() - 60 * MINUTE).toISOString();
  return {
    issue: KEY,
    tasks: [
      {
        needs: null,
        steps: [stepRecord({ ended_at: null, id: "default-run", result: "", started_at: started })],
        task: "default",
      },
      {
        needs: null,
        steps: [
          stepRecord({ ended_at: null, id: "t1-run", result: "", started_at: started, task: "t1" }),
        ],
        task: "t1",
      },
    ],
  };
}

// Check v-reads, R6: the steps read refused before it first answered draws a failed line of its
// own, "Could not load Legion's runs.", with a Retry, over the chart; both documents' blocks have
// answered, so it hides no row, and no row has an actual bar. Its Retry asks the steps read alone
// again, and once that read answers the line leaves, and the actual bars and Legion's run are
// drawn.
test("a refused steps read draws its own line over the chart with no actual bar, and its Retry asks the steps read alone again", async () => {
  setViewport(1440);
  const again = Promise.withResolvers<IssueSteps>();
  let stepsReads = 0;
  const listSteps = spyOn(api, "listSteps").mockImplementation((() => {
    stepsReads += 1;
    return stepsReads === 1 ? Promise.reject(new Error("refused")) : again.promise;
  }) as never);
  const blocks = spyOn(api, "getArtifactBlocks").mockResolvedValue([]);
  const names = spyNames();
  const view = renderSlot(slotClient({ steps: null }), issueRead());
  try {
    const line = await waitFor(() => {
      const found = view.container.querySelector('[data-plan-unreadable="steps"]');
      if (found === null) throw new Error("the view says nothing of the refused steps read");
      return found;
    });
    expect([line.querySelector("p")?.textContent, retryOf(view, "steps").textContent]).toEqual([
      STATE_LINES.steps_unreadable,
      CONTROL_LABELS.retry,
    ]);
    expect(view.container.querySelectorAll("[data-plan-unreadable]")).toHaveLength(1);
    expect(
      (line.compareDocumentPosition(
        view.container.querySelector("[data-plan-chart]") ?? document.body
      ) &
        Node.DOCUMENT_POSITION_FOLLOWING) !==
        0,
      "the steps read's line is not drawn over the chart"
    ).toBe(true);
    expect(rowIds(view.container)).toEqual([D("t1"), D("t2")]);
    expect(view.container.querySelectorAll("[data-plan-actual]")).toHaveLength(0);

    await userEvent.click(retryOf(view, "steps"));
    await waitFor(() => expect(listSteps).toHaveBeenCalledTimes(2));
    await settled();
    expect(listSteps.mock.calls).toEqual([[KEY], [KEY]]);
    expect(blocks, "the Retry of the steps read read a document's blocks").not.toHaveBeenCalled();
    expect(retryOf(view, "steps").getAttribute("aria-busy")).toBe("true");

    await act(async () => again.resolve(runningSteps()));
    await waitFor(() =>
      expect(view.container.querySelector('[data-plan-unreadable="steps"]')).toBeNull()
    );
    await settled();
    expect(rowIds(view.container)).toEqual([D("t1"), D("t2"), "default"]);
    expect(
      [D("t1"), "default"].map(
        (key) => chartRow(view, key).querySelectorAll("[data-plan-actual]").length
      )
    ).toEqual([1, 1]);
    expect(chartRow(view, "default").querySelector("[data-node-words]")?.textContent).toBe(
      PLAN_WORDS.legion_run
    );
    expect(view.container.contains(document.activeElement), "the focus left the view").toBe(true);
  } finally {
    view.unmount();
    listSteps.mockRestore();
    blocks.mockRestore();
    names.mockRestore();
  }
});

// R6: a refused steps read's line stands beside the failed lines of the plan's and the spec's
// reads. The plan's blocks read and the steps read refused together draw both lines, each with its
// own Retry; the view draws the plan's first.
test("a refused steps read draws its line after a refused plan read's line, each with its own Retry", async () => {
  setViewport(1440);
  const listSteps = spyOn(api, "listSteps").mockRejectedValue(new Error("refused"));
  const blocks = spyOn(api, "getArtifactBlocks").mockRejectedValue(new Error("refused"));
  const names = spyNames();
  const view = renderSlot(slotClient({ planHeld: false, steps: null }), issueRead());
  const reads: PlanRead[] = ["plan", "steps"];
  try {
    await waitFor(() =>
      expect(
        [...view.container.querySelectorAll("[data-plan-unreadable]")].map((line) =>
          line.getAttribute("data-plan-unreadable")
        )
      ).toEqual(reads)
    );
    expect(
      reads.map((read) => [
        view.container.querySelector(`[data-plan-unreadable="${read}"] p`)?.textContent,
        retryOf(view, read).textContent,
      ])
    ).toEqual([
      [STATE_LINES.plan_unreadable, CONTROL_LABELS.retry],
      [STATE_LINES.steps_unreadable, CONTROL_LABELS.retry],
    ]);
  } finally {
    view.unmount();
    listSteps.mockRestore();
    blocks.mockRestore();
    names.mockRestore();
  }
});

// Check v-reads: an issue that runs the default plan, with no plan task and a steps read that
// holds Legion's task `default` alone, draws the switch and one row, Legion's run.
test("an issue whose steps read holds only the task default draws the switch and one row, Legion's run", async () => {
  setViewport(1440);
  const names = spyNames();
  const started = new Date(Date.now() - 60 * MINUTE).toISOString();
  const view = renderSlot(
    slotClient({
      planBlocks: [],
      steps: {
        issue: KEY,
        tasks: [
          {
            needs: null,
            steps: [
              stepRecord({ ended_at: null, id: "default-run", result: "", started_at: started }),
            ],
            task: "default",
          },
        ],
      },
    }),
    issueRead()
  );
  try {
    await waitFor(() => expect(rowIds(view.container)).toEqual(["default"]));
    expect(view.container.querySelectorAll("[data-plan-switch]")).toHaveLength(1);
    const run = chartRow(view, "default");
    expect([
      run.querySelector("[data-node-words]")?.textContent,
      shapeOf(run, "[data-plan-actual]")?.from,
      estimateOf(run),
    ]).toEqual([PLAN_WORDS.legion_run, Date.parse(started), PLAN_WORDS.no_estimate]);
    expect(view.container.textContent).not.toContain(EMPTY_STATE_LINES.plan);
  } finally {
    view.unmount();
    names.mockRestore();
  }
});

// An issue with no plan task and a steps read with no task draws the empty line and no switch,
// after the one steps read the view sends.
test("an issue with no plan task and no Legion task draws the empty line and no switch, after one steps read", async () => {
  setViewport(1440);
  const listSteps = spyOn(api, "listSteps").mockResolvedValue(NO_STEPS);
  const names = spyNames();
  const view = renderSlot(slotClient({ planBlocks: [], steps: null }), issueRead());
  try {
    await waitFor(() => expect(view.container.textContent).toContain(EMPTY_STATE_LINES.plan));
    expect(view.container.querySelectorAll("[data-plan-switch]")).toHaveLength(0);
    expect(listSteps.mock.calls).toEqual([[KEY]]);
  } finally {
    view.unmount();
    listSteps.mockRestore();
    names.mockRestore();
  }
});

// An address that names a task, with the steps read out: no row, and the view tells the stage
// nothing; once the steps read answers, the rows are drawn, the task's row takes the focus, and
// the view tells the stage it draws the task only then, with the task's row drawn.
test("an address naming a task lands on its row once the steps read answers, and the view tells the stage only then", async () => {
  setViewport(1440);
  const steps = Promise.withResolvers<IssueSteps>();
  const listSteps = spyOn(api, "listSteps").mockReturnValue(steps.promise);
  const names = spyNames();
  const told: [boolean, boolean][] = [];
  const view = renderSlot(
    slotClient({ steps: null }),
    issueRead(),
    { path: `/issues/${KEY}/plan#b-t2`, route: { key: KEY, kind: "plan" } },
    (drawn) => told.push([drawn, document.querySelector("[data-plan-bar-row]") !== null])
  );
  try {
    await waitFor(() => expect(listSteps).toHaveBeenCalledTimes(1));
    await settled();
    expect(rowIds(view.container)).toEqual([]);
    expect(told, "the view told the stage before the steps read answered").toEqual([]);
    await act(async () => steps.resolve(NO_STEPS));
    await waitFor(() => expect(focusedRow()).toBe(D("t2")));
    expect(told.length).toBeGreaterThan(0);
    expect(told, "the view told the stage before its rows were drawn").toEqual(
      told.map(() => [true, true])
    );
  } finally {
    view.unmount();
    listSteps.mockRestore();
    names.mockRestore();
  }
});

// Check v-reads, R4: the slot hands the body the issue's due date (`due_date`), which draws the
// due mark at the end of that day on the reader's clock; an issue read with no due date draws
// none.
test("the issue's due date draws the due mark, and an issue with no due date draws none", async () => {
  setViewport(1440);
  const names = spyNames();
  const view = renderSlot(slotClient(), { ...issueRead(), due_date: "2026-11-25" });
  try {
    const end = new Date(2026, 10, 26).toISOString();
    await waitFor(() =>
      expect(
        view.container.querySelector("[data-plan-head] [data-plan-due]")?.getAttribute("data-at")
      ).toBe(end)
    );
    expect(
      [...rowOf(view, "t1").querySelectorAll("[data-plan-due]")].map((mark) =>
        mark.getAttribute("data-at")
      )
    ).toEqual([end]);
    view.redraw({ ...issueRead(), due_date: null });
    await waitFor(() => expect(view.container.querySelectorAll("[data-plan-due]")).toHaveLength(0));
    expect(rowIds(view.container)).toEqual([D("t1"), D("t2")]);
  } finally {
    view.unmount();
    names.mockRestore();
  }
});

// A refresh that reaches the steps read - here one that names it exactly, as an event of the
// issue that comes with a phase moving does (`changesSteps`) - starts the Steps tab's catch-up: a
// read at once and again at 2 s. The view mounted over a steps read its cache holds sent none.
test("a refresh that reaches the steps read asks it again at once, and again at the catch-up's 2 s", async () => {
  setViewport(1440);
  const listSteps = spyOn(api, "listSteps").mockResolvedValue(NO_STEPS);
  const names = spyNames();
  const client = slotClient();
  const view = renderSlot(client, issueRead());
  try {
    await waitFor(() => expect(rowIds(view.container)).toEqual([D("t1"), D("t2")]));
    expect(listSteps, "the view read the steps its cache held").not.toHaveBeenCalled();
    await onFakeClock(async () => {
      act(() => refreshQueries(client, [{ exact: true, queryKey: issueStepsQuery(KEY).queryKey }]));
      await tick(0);
      expect(listSteps).toHaveBeenCalledTimes(1);
      await tick(2_000);
      expect(listSteps).toHaveBeenCalledTimes(2);
    });
  } finally {
    view.unmount();
    listSteps.mockRestore();
    names.mockRestore();
  }
});

// The view's reads follow events, never the age of an answer: mounted again past the steps
// read's 30 s of freshness with no event between, it sends no steps read and draws its rows as
// before; nor does it read at 2, 5 or 15 s after the mount.
test("the view mounted again past 30 s with no event between sends no steps read", async () => {
  setViewport(1440);
  const listSteps = spyOn(api, "listSteps").mockResolvedValue(NO_STEPS);
  const names = spyNames();
  const client = slotClient({ steps: null });
  client.setQueryDefaults(issueStepsQuery(KEY).queryKey, { staleTime: 30_000 });
  try {
    const first = renderSlot(client, issueRead());
    try {
      await waitFor(() => expect(rowIds(first.container)).toEqual([D("t1"), D("t2")]));
      expect(listSteps).toHaveBeenCalledTimes(1);
    } finally {
      first.unmount();
    }
    await onFakeClock(async () => {
      setSystemTime(new Date(Date.now() + 31_000));
      const again = renderSlot(client, issueRead());
      try {
        await tick(0);
        expect(rowIds(again.container)).toEqual([D("t1"), D("t2")]);
        await tick(15_000);
        expect(
          listSteps,
          "the view mounted again read the steps by their age"
        ).toHaveBeenCalledTimes(1);
      } finally {
        again.unmount();
      }
    });
  } finally {
    setSystemTime();
    listSteps.mockRestore();
    names.mockRestore();
  }
});

// A refresh marked the steps read stale while the view was not mounted; the view mounted reads it
// once, and starts no catch-up: no read at 2, 5 or 15 s after it.
test("a steps read a refresh marked stale while the view was not mounted is read once as it mounts, with no catch-up", async () => {
  setViewport(1440);
  const listSteps = spyOn(api, "listSteps").mockResolvedValue(NO_STEPS);
  const names = spyNames();
  const client = slotClient();
  refreshQueries(client, [{ exact: true, queryKey: issueStepsQuery(KEY).queryKey }]);
  expect(client.getQueryState(issueStepsQuery(KEY).queryKey)?.isInvalidated).toBe(true);
  try {
    await onFakeClock(async () => {
      const view = renderSlot(client, issueRead());
      try {
        await tick(0);
        expect(listSteps).toHaveBeenCalledTimes(1);
        await tick(15_000);
        expect(
          listSteps,
          "the view mounted over a stale read started a catch-up"
        ).toHaveBeenCalledTimes(1);
      } finally {
        view.unmount();
      }
    });
  } finally {
    listSteps.mockRestore();
    names.mockRestore();
  }
});
