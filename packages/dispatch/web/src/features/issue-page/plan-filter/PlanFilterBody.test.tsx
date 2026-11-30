import { afterEach, beforeAll, expect, setSystemTime, spyOn, test } from "bun:test";
import { onlineManager, QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, type RenderResult, render, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter, useLocation } from "react-router-dom";

import { displayTree } from "../../../__tests__/display-trees";
import { jump, onFakeClock, tick } from "../../../__tests__/fake-clock";
import { nextFrame } from "../../../__tests__/frames";
import { ApiError, api } from "../../../api/client";
import { eventRefreshTargets } from "../../../api/event-refresh";
import {
  issueAskThreadsQuery,
  issueCoverageQuery,
  issueQuery,
  issueResultsQuery,
  issueStepsQuery,
  whoAmIQuery,
} from "../../../api/queries";
import { refreshQueries } from "../../../api/query-refresh";
import type { Artifact, DispatchEvent, IssueDetails, IssueSteps } from "../../../api/types";
import {
  pageFocusedRow,
  pageGanttLink,
  pageGanttLinkWarning,
  pageGanttOverrun,
  pageGanttWait,
} from "../../../theme/classes";
import { issueDecisionsQuery } from "../../doc/spec-marks";
import { MarginProvider } from "../../margin/margin-context";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import * as referenceNames from "../../refs/reference-names";
import { type PublishedReferences, ReferenceNamesProvider } from "../../refs/reference-names";
import { buildIssuePath, type IssueRoute } from "../../refs/routes";
import { KeymapProvider } from "../../shell/KeymapProvider";
import { appKeymap, useKeymapScope } from "../../shell/keymap";
import { stepRecord } from "../../steps/step-record-fixture";
import { artifact, issueDetails } from "../decisions-filter/decisions-fixtures";
import { conversationPath } from "../decisions-filter/decisions-parts";
import { firstLineOf } from "../first-line";
import { FocusedNodeProvider, useFocusedNode } from "../focused-node";
import type { IssueTreeReads, NodeChip, ParentLine, TreeNode } from "../issue-tree";
import { NodeFacts } from "../NodeFacts";
import { FirstLine } from "../node-line";
import { NO_FAILED_READS } from "../outline-reads";
import {
  BLOCK_ATTRIBUTE_LABELS,
  CONTROL_LABELS,
  EMPTY_STATE_LINES,
  NODE_FACT_LABELS,
  NODE_TYPE_NAMES,
  type NodeType,
  PLAN_WORDS,
  STATE_LINES,
} from "../page-words";
import { presetView } from "../presets";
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
import { blockNodeId, treeContext } from "../tree-drafts";
import { treeAnswer, treeNode, treeTuple } from "../tree-read/tree-fixtures";
import { outlineQuery, type TreeAnswerNode, viewQuery } from "../tree-read/tree-read";
import { treeEnterKey } from "../useTreeKeymap";
import { GanttChart } from "./GanttChart";
import type { GanttIssue } from "./gantt-rows";
import { PlanFilterBody, type PlanRead, type PlanReads } from "./PlanFilterBody";
import { type GanttRow, planChart, planOrder } from "./plan-order";

/**
 * What the Plan filter's body draws: it opens on the chart of time - one bar per step, after
 * every step it needs and as long as its size, each row saying what it needs, its size or that it
 * holds none, and what it serves - and one control switches to the ordered steps, which are the
 * outline's own rows; a cycle is one line that lists its tasks. The steps stand in the order the
 * Plan view's read answers, each task at the place the read gives it; on an issue with issues
 * under it the tasks of each stand in the same order, each marked with its issue's key.
 *
 * The nodes are built as `presets.ts`'s `filterView` leaves them for the Plan filter: each task
 * a row of its own, the statement it serves its parent line, and any further statement a chip
 * naming what it is also under; and each chip carries the reading the tree names its target by,
 * made by the page's own rule (`tree-drafts.ts`'s `treeContext`) from the reads the page names
 * the tasks and the statements from (`planReads`). The body is drawn under the names store, with
 * what the page publishes for those tasks, their statements and their chips, by that rule too
 * (`publishedPlan`): the view draws the names the store projects from it and names no edge
 * itself. A parent's plan is drawn from the view `presetView` makes of a held Plan read.
 *
 * Some cases draw the Plan view's slot itself (`slots/view-plan.tsx`), over a query client that
 * holds the reads the issue's tree is built from, under the names store, for what the slot hands
 * the body as the reads change and what it publishes: the body kept mounted, a refused read's
 * line and Retry, and the names of a step's needs and statements.
 */

const KEY = "CORE-1";
const PLAN = "plan-md";
const SPEC = "spec-md";

/** happy-dom answers every media query against its own window; the page reads them to tell the
 *  width it is read at, so a test sets it. */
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

/** The chip the tree draws for one `needs` pointer of a task's block (`tree-read/tree-nodes.ts`'
 *  `needsChips`), under the attribute's own word, naming the task it points at by the tree's id
 *  of it (`NodeChip.node`); `issue` names it as the tree names the task it points at, once a test
 *  has built every task. */
function need(blockId: string): NodeChip {
  return {
    answered: true,
    gone: false,
    label: BLOCK_ATTRIBUTE_LABELS.needs,
    node: blockNodeId(PLAN, blockId),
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

/** One plan task, by its block id: what it needs, by their block ids, as the Plan view's read
 *  answers them (`TreeNode.needs`) and its chips name them; the statement it serves, where the
 *  plan gives it one; its place in the order the Plan view's read answers (`TreeNode.position`),
 *  where the read gives it one: a task of a cycle holds none; and the cycle the read puts it in
 *  (`TreeNode.cycle`), where it puts it in one. */
function task(
  blockId: string,
  {
    cycle,
    needs = [],
    parentLine,
    position,
    type = "plan_task",
  }: {
    cycle?: string;
    needs?: readonly string[];
    parentLine?: ParentLine;
    position?: number;
    type?: NodeType;
  } = {}
): TreeNode {
  return {
    alsoUnder: [],
    children: [],
    chips: needs.map(need),
    ...(cycle === undefined ? {} : { cycle }),
    facts: [],
    gaps: [],
    held: 0,
    id: blockNodeId(PLAN, blockId),
    ...(needs.length === 0 ? {} : { needs: needs.map((one) => blockNodeId(PLAN, one)) }),
    ...(parentLine === undefined ? {} : { parentLine }),
    ...(position === undefined ? {} : { position }),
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
 *  and the task it names spread into a chip of its own, as the filter's view hands the tree over. */
function issue(tasks: readonly TreeNode[]): TreeNode {
  const { chipOf } = treeContext(tasksReads(tasks));
  const children = tasks.map((one) => ({
    ...one,
    chips: one.chips.map((chip) =>
      chip.label === BLOCK_ATTRIBUTE_LABELS.needs
        ? {
            ...chipOf(chip.ref),
            label: chip.label,
            ...(chip.node === undefined ? {} : { node: chip.node }),
          }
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

/** What the page publishes for `tasks`, by its own rule (`issue-tree.ts`'s `chipNaming`, as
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
 *  the read of each issue a task needs, the steps read's answer and whether a words filter is
 *  on. */
interface BodyGiven {
  readonly due?: string;
  readonly filtered?: boolean;
  readonly issues?: ReadonlyMap<string, GanttIssue>;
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
 *  order and the chart's places are drawn from (`slots/view-plan.tsx`): the view's own tasks
 *  unless a case draws the view a words filter leaves. `reveal` is the chain down to the node the
 *  address names. `reads` is how the plan's and the spec's blocks reads stand, as the slot hands
 *  them on (`slots/view-plan.tsx`): answered unless a case gives another. `published` is what the
 *  page publishes of its batched names read, which is published to the names store the body is
 *  drawn under and handed to the body, as the slot hands it: what it publishes for the whole plan
 *  (`publishedPlan`) where a case gives nothing else, one value for as long as the tree it is
 *  drawn over is the same, as the page's is. That value names by hand what the page and the
 *  Plan view's own read publish together, so no case drawn here proves the slot publishes it: the
 *  case drawn through the slot itself ("a step names the step it needs and the statements it
 *  serves from the view's own tree") hands nothing by hand. `client` is the query client, by
 *  default one whose reads never go stale. `container` is the element the body is drawn in, by
 *  default one the test adds to the page. `redraw` draws the same body again where it is
 *  mounted, over another `root` and `reads`, as the slot does when the issue's reads change.
 *  The rest is what the slot hands the body beside the tree (`BodyGiven`): no due date, no
 *  issue read, no steps read's answer and no words filter unless a case gives them; the issue's
 *  read is `issueRead`'s. */
function renderBody(
  root: TreeNode,
  {
    client: given,
    container,
    plan,
    published,
    reads = ANSWERED,
    reveal,
    ...beside
  }: BodyGiven & {
    client?: QueryClient;
    container?: HTMLElement;
    plan?: readonly TreeNode[];
    published?: PublishedReferences;
    reads?: PlanReads;
    reveal?: readonly TreeNode[];
  } = {}
): DrawnBody {
  const client =
    given ??
    new QueryClient({
      defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
    });
  const artifacts = new Map<string, Artifact>();
  const publications = new WeakMap<TreeNode, PublishedReferences>();
  const publishedFor = (shown: TreeNode): PublishedReferences => {
    const held = publications.get(shown) ?? publishedPlan(plan ?? shown.children);
    publications.set(shown, held);
    return held;
  };
  const draw = (
    shown: TreeNode,
    held: PlanReads,
    names: PublishedReferences,
    { due, filtered = false, issues = new Map(), stepsRead }: BodyGiven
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
                <ViewStage>
                  <PlanFilterBody
                    artifacts={artifacts}
                    context={new Set()}
                    due={due}
                    emptyLine={EMPTY_STATE_LINES.plan}
                    filtered={filtered}
                    focusReveal
                    holdsEscape={false}
                    isClosed={false}
                    issue={theIssue}
                    issues={issues}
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
  const theIssue = issueRead();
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

const MINUTE = 60_000;

/** One shape of a row as the chart marks it (`selector`: `[data-plan-bar]`, `[data-plan-actual]`,
 *  `[data-plan-wait]` or `[data-plan-overrun]`), from and to in epoch milliseconds, or null where
 *  the row draws none. */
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

/** Which row holds the focus, by its node's id: for a cycle's row, the task it stands for. */
function focusedRow(): string | null {
  return document.activeElement?.getAttribute("data-node-id") ?? null;
}

async function showSteps(view: RenderResult): Promise<void> {
  await userEvent.click(view.getByRole("button", { name: PLAN_WORDS.steps }));
}

// The Plan filter opens on the chart, and its one control switches to the ordered steps: one row
// per task, its planned bar starting where every task it needs ends, each row labelled with the
// task's first line and saying its estimate. Every task holds a size of 30 minutes, so each has a
// known end and the arrows join two drawn bars (Departure 6 of INFRA-5519's plan).
test("the plan opens on the chart: one bar per step, each after every step it needs", () => {
  setViewport(1440);
  // The view hands the third task over first, and the read places it second: the third needs the
  // first, and the second the third.
  const whole = issue([
    {
      ...task("t3", {
        needs: ["t1"],
        parentLine: serves("r2", "The outline draws one body"),
        position: 1,
      }),
      size: 30,
    },
    {
      ...task("t1", { parentLine: serves("r1", "The page draws the conversation"), position: 0 }),
      size: 30,
    },
    {
      ...task("t2", {
        needs: ["t3"],
        parentLine: serves("r1", "The page draws the conversation"),
        position: 2,
      }),
      size: 30,
    },
  ]);
  const view = renderBody(whole);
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
        rowOf(view, id).querySelector("[data-plan-facts] > span")?.textContent,
        rowOf(view, id).querySelector("[data-plan-bar]")?.getAttribute("style"),
      ])
    ).toEqual([
      [1, "30 min", expect.stringContaining("left: 0%")],
      [1, "30 min", expect.stringContaining("left: 33.3")],
      [1, "30 min", expect.stringContaining("left: 66.6")],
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
    { filtered: true, plan: whole.children }
  );
  try {
    expect(rowIds(filtered.container)).toEqual([D("t2")]);
    const last = rowOf(filtered, "t2");
    expect(sinceNow(last)).toBe(start);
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
  const unanswered = renderBody({
    ...whole,
    children: whole.children.map((one) => ({
      ...one,
      chips: one.chips.map((chip) => ({ ...chip, answered: false, reading: undefined })),
    })),
  });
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
      { ...task("t1", { position: 0 }), text: long("t1") },
      { ...task("t2", { cycle: "c", needs: ["t3"] }), text: long("t2") },
      task("t3", { cycle: "c", needs: ["t2"] }),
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
      { ...task("t2", { cycle: "c", needs: ["t3"] }), text: "**Draw** the `rows` first" },
      task("t3", { cycle: "c", needs: ["t2"] }),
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
// batched read, an issue's key and then its title, and not as its short form, as the line the
// names store projects beside the task's name reads it (`KnownReferences.lines`).
test("a step's line reads a reference by its target's name, as the task's folded line does", async () => {
  setViewport(1440);
  const cited = "dispatch://CORE-2";
  const names = new Map([[cited, "Ship the release"]]);
  const words = `Wait for ${cited} to land.`;
  const tree = displayTree(words);
  const waiting: TreeNode = {
    ...task("t1", { position: 0 }),
    text: words,
    ...(tree === undefined ? {} : { tree }),
  };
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
  const line = "Wait for CORE-2 Ship the release to land.";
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
        ...task("t1", { position: 0 }),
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
      task("t1", { parentLine: serves("r1", "The page draws the conversation"), position: 0 }),
      task("t2", { needs: ["t1"], position: 1 }),
      task("t3", { needs: ["t2"], position: 2 }),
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
    expect(place?.getAttribute("data-path")).toBe(`/issues/${KEY}#b-t2`);
  } finally {
    view.unmount();
  }
});

// Down and Up scroll the page from the page's body, as the outline's do: the chart takes them
// only from a row or a link inside one, where they move as `j` and `k` do, while `j` from the
// page's body still goes to the first bar.
test("Plan: an arrow with the focus on the page's body is not taken", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const view = renderBody(
    issue([
      task("t1", { position: 0 }),
      task("t2", { needs: ["t1"], position: 1 }),
      task("t3", { needs: ["t2"], position: 2 }),
    ])
  );
  try {
    // The stage gives the chart's first bar the focus nobody holds; Escape leaves the chart from
    // there for the page's body.
    await waitFor(() => expect(focusedRow()).toBe(D("t1")));
    await user.keyboard("{Escape}");
    expect(document.activeElement).toBe(document.body);
    for (const key of ["ArrowDown", "ArrowUp"]) {
      const event = new KeyboardEvent("keydown", { bubbles: true, cancelable: true, key });
      act(() => {
        document.body.dispatchEvent(event);
      });
      expect(event.defaultPrevented, `the chart took ${key} from the page's body`).toBe(false);
      expect(document.activeElement, `${key} from the page's body moved the focus`).toBe(
        document.body
      );
    }
    await user.keyboard("j");
    expect(focusedRow(), "j from the page's body did not go to the first bar").toBe(D("t1"));
    await user.keyboard("{ArrowDown}");
    expect(focusedRow(), "Down from a bar did not go to the next").toBe(D("t2"));
  } finally {
    view.unmount();
  }
});

// An address that names a step lands on it, in the view the filter opens on. The landing focuses
// the row in the frame after the commit that draws it (`IssueTree.tsx`'s `landOnRow`).
test("an address naming a step puts the focus on its bar's row", async () => {
  setViewport(1440);
  const named = task("t2", { needs: ["t1"], position: 1 });
  const root = issue([task("t1", { position: 0 }), named]);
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
  const named = task("t2", { needs: ["t1"], position: 1 });
  const root = issue([task("t1", { position: 0 }), named]);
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

test("the control switches to the ordered steps, which are the outline's own rows", async () => {
  setViewport(1440);
  // The address names the first task's step.
  const named = task("t1", {
    parentLine: serves("r1", "The page draws the conversation"),
    position: 0,
  });
  const root = issue([
    task("t3", {
      needs: ["t1"],
      parentLine: serves("r2", "The outline draws one body"),
      position: 1,
    }),
    named,
    task("t2", {
      needs: ["t3"],
      parentLine: serves("r1", "The page draws the conversation"),
      position: 2,
    }),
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
      ...task("t1", {
        parentLine: serves("r1", "**Stand** the page up first.\n\nThen the rest."),
        position: 0,
      }),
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
        ...task("t1", { parentLine: serves("r1", ""), position: 0 }),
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
    { ...task("t1", { position: 0 }), text: "# Stand the **harness** up\n\nThen read the rows." },
    {
      ...task("t2", { position: 1 }),
      text: "Read every row of the harness and say which one failed.",
    },
    {
      ...task("t3", {
        needs: ["t1", "t2"],
        parentLine: serves("r1", "# Draw the **chart**\n\nThen the rest."),
        position: 2,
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
  const root = issue([{ ...task("t1", { position: 0 }), text: words }]);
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
    queries: [
      ...(verification === undefined
        ? []
        : [
            {
              query: "verification" as const,
              artifact_id: verification.id,
              takes: ["check", "result"],
              subtree: `issue:${KEY}`,
            },
          ]),
      {
        query: "plan",
        artifact_id: PLAN_ARTIFACT,
        takes: ["plan_task", "plan_role"],
        subtree: `issue:${KEY}`,
      },
    ],
  };
}

/** A plan task of the plan document as the tree read answers it, at `position` in it. */
function taskBlock(id: string, position: number): TreeAnswerNode {
  return treeNode(id, "plan_task", KEY, {
    document: { artifact_id: PLAN_ARTIFACT, position, slug: PLAN },
  });
}

/** What the Plan view's read answers of a task beside its node (`plan`): its place in the order
 *  the read answers, and no size, need, skill or doc. */
function planAt(position: number): NonNullable<TreeAnswerNode["plan"]> {
  return { cycle: false, docs: [], needs: [], position, size: null, skills: [] };
}

/** The issue's steps read with no Legion task, as the read answers an issue Legion never ran. */
const NO_STEPS: IssueSteps = { issue: KEY, tasks: [] };

/** A query client holding every read the issue's tree is built from (`useIssueTree.ts`), each
 *  answered and never stale, so none is sent: the plan's two tasks, and the spec's blocks, which
 *  a case may leave unheld for the tree read, which holds both, to go to `api.getIssueTree`; and
 *  the issue's steps read (`steps`), answered with no task unless a case holds another answer,
 *  or none (`null`), which the view then sends once it is drawn. */
function slotClient({
  specHeld = true,
  steps = NO_STEPS,
}: {
  specHeld?: boolean;
  steps?: IssueSteps | null;
} = {}): QueryClient {
  const client = new QueryClient({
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
  client.setQueryData(issueAskThreadsQuery(KEY).queryKey, []);
  client.setQueryData(["issue-messages", KEY], []);
  if (specHeld) {
    client.setQueryData(
      outlineQuery(KEY, "conversation").queryKey,
      treeAnswer([taskBlock("t1", 0), taskBlock("t2", 1)])
    );
  }
  if (steps !== null) client.setQueryData(issueStepsQuery(KEY).queryKey, steps);
  return client;
}

/** A slot `renderSlot` drew, with `redraw`, which draws it again for another read of the issue. */
type DrawnSlot = RenderResult & { readonly redraw: (issue: IssueDetails) => void };

/** Draws the Plan view's slot (`slots/view-plan.tsx`) for `shown` over `client`, in the stage the
 *  page draws a view in (`slots/stage.tsx`), with the providers the page draws every slot under
 *  (`slots/providers.tsx`), under the one names store the application draws every page under
 *  (`app.tsx`'s `ReferenceNamesProvider`), so what the slot publishes names what it draws and
 *  nothing names it by hand. `at` is the address the router holds and the slot's route for it,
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
            <ReferenceNamesProvider>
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
            </ReferenceNamesProvider>
          </MarginProvider>
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const view = render(draw(shown));
  return { ...view, redraw: (issue) => view.rerender(draw(issue)) };
}

test("a Plan block address focuses the task from the view even when the outline has no task", async () => {
  setViewport(1440);
  const client = slotClient({ specHeld: false });
  client.setQueryData(
    outlineQuery(KEY, "conversation").queryKey,
    treeAnswer([treeNode(KEY, "issue", null)])
  );
  client.setQueryData(
    viewQuery(KEY, "plan").queryKey,
    treeAnswer([
      { ...taskBlock("t1", 0), plan: planAt(0), role: "query" },
      { ...taskBlock("t2", 1), plan: planAt(1), role: "query" },
    ])
  );
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  const view = renderSlot(client, issueRead(), {
    path: `/issues/${KEY}/plan#b-t2`,
    route: { key: KEY, kind: "plan" },
  });
  try {
    await waitFor(() => expect(rowOf(view, "t2")).toHaveFocus());
    await userEvent.click(view.getByRole("button", { name: PLAN_WORDS.steps }));
    expect(view.getByRole("button", { name: PLAN_WORDS.steps })).toHaveFocus();
    expect(rowOf(view, "t2")).not.toHaveFocus();
  } finally {
    view.unmount();
    names.mockRestore();
    client.clear();
  }
});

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
    expect(
      blocks,
      "a new document opens no read of its blocks: the tree read holds them"
    ).not.toHaveBeenCalled();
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

// The Plan view's own read is the one read that holds the plan's tasks and the statement they
// stand under: the outline's read, Conversation's, holds neither, so the page's names read names
// none of them. The view publishes the reading of each block a chip or a parent line of its rows
// names (`presets.ts`' `PresetView.readings`, `slots/view-readings.ts`), and the chart names a
// step's need and the statement it serves by the line the names store projects from it. The case
// draws the slot itself, so nothing hands the body a name the slot does not publish. The view
// worked out again over the same answers names each block by equal readings, and publishes
// nothing new: the store keeps the readings it holds.
test("a step names the step it needs and the statements it serves from the view's own tree", async () => {
  setViewport(1440);
  const client = slotClient({ specHeld: false });
  client.setQueryData(
    outlineQuery(KEY, "conversation").queryKey,
    treeAnswer([treeNode(KEY, "issue", null)])
  );
  const words = (text: string) => ({ text, text_tree: displayTree(text) });
  // A step at `position` in the plan document and at `place` in the order the read answers,
  // waiting on the steps `needs` names, as the read answers them (`plan.needs`).
  const step = (
    id: string,
    position: number,
    place: number,
    text: string,
    needs: readonly string[] = []
  ): TreeAnswerNode =>
    treeNode(id, "plan_task", "r1", {
      document: { artifact_id: PLAN_ARTIFACT, position, slug: PLAN },
      plan: {
        ...planAt(place),
        needs: needs.map((one) => ({ id: `${KEY}/${PLAN}#${one}`, kind: "block" })),
      },
      role: "query",
      ...words(text),
    });
  client.setQueryData(
    viewQuery(KEY, "plan").queryKey,
    treeAnswer(
      [
        treeNode("r1", "requirement", KEY, {
          document: { artifact_id: SPEC_ARTIFACT, position: 0, slug: SPEC },
          role: "context",
          ...words("Draw the chart of the plan."),
        }),
        step("t2", 1, 0, "Stand the harness up."),
        step("t1", 0, 1, "Read every row of the harness.", ["t2"]),
      ],
      [
        treeTuple("needs", "t1", "t2"),
        treeTuple("serves", "t1", "r1"),
        treeTuple("serves", "t2", "r1"),
      ],
      { view: "plan" }
    )
  );
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  const publishes = spyOn(referenceNames, "usePublishReferenceNames");
  // The values the view publishes: the page's own names read answers no target here, so its
  // value names no reading.
  const viewValues = () =>
    publishes.mock.calls.flatMap(([value]) =>
      value === undefined || value.readings.size === 0 ? [] : [value]
    );
  const view = renderSlot(client, issueRead(), {
    path: `/issues/${KEY}/plan`,
    route: { key: KEY, kind: "plan" },
  });
  try {
    await waitFor(() => {
      expect(
        [...rowOf(view, "t1").querySelectorAll("[data-plan-need]")].map((one) => [
          one.getAttribute("data-plan-need"),
          one.textContent,
        ]),
        "t1 does not name the step it needs"
      ).toEqual([[D("t2"), "Stand the harness up."]]);
      expect(
        [...rowOf(view, "t1").querySelectorAll("[data-plan-serve]")].map((one) => [
          one.textContent,
          one.querySelector("a")?.getAttribute("href"),
        ]),
        "t1 does not name the statement it serves"
      ).toEqual([["Draw the chart of the plan.", expect.stringMatching(/#b-r1$/)]]);
    });

    const before = viewValues();
    const held = before.at(-1)?.readings;
    expect(held, "the view publishes no reading").toBeDefined();
    view.redraw(issueRead());
    await waitFor(() => expect(viewValues().length).toBeGreaterThan(before.length));
    expect(
      viewValues()
        .slice(before.length)
        .filter((value) => value.readings !== held),
      "the view worked out again over the same answers published its readings anew"
    ).toEqual([]);
  } finally {
    view.unmount();
    names.mockRestore();
    publishes.mockRestore();
    client.clear();
  }
});

// The spec's blocks read refused before it first answered: the view says, in the page's words,
// that it could not load the spec, with a Retry that asks the spec's blocks again.
test("a refused read of the spec's blocks says so, with a Retry that reads them again", async () => {
  setViewport(1440);
  const blocks = spyOn(api, "getIssueTree").mockRejectedValue(new Error("refused"));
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
    const asked = () => blocks.mock.calls.filter(([, query]) => query?.view === undefined).length;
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

// At the Plan view's own address the plan's blocks are Plan's own view read and the spec's the
// outline read (`tree-read/tree-read.ts`'s `blocksOf`). With both refused the view draws one line,
// the statements', whose one Retry reads each of the two again, and is busy while either runs:
// while Plan's view read runs on after the outline read was refused again.
test("at the Plan view's address the one Retry reads both refused reads again, busy while either runs", async () => {
  setViewport(1440);
  const outlineAgain = Promise.withResolvers<never>();
  const viewAgain = Promise.withResolvers<unknown>();
  const sent = { outline: 0, view: 0 };
  // Each read's first answer is a refusal, and each later read of it is out until the case ends it.
  const blocks = spyOn(api, "getIssueTree").mockImplementation(((
    _key: string,
    query?: { readonly view?: string }
  ) => {
    const read = query?.view === undefined ? "outline" : "view";
    sent[read] += 1;
    if (sent[read] === 1) return Promise.reject(new Error("refused"));
    return read === "outline" ? outlineAgain.promise : viewAgain.promise;
  }) as never);
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  const client = slotClient({ specHeld: false });
  // Plan's view read refused before the view is drawn, as the load leaves it, which the stage
  // sends (`ViewReadProvider`) and this case draws no stage for.
  await client.prefetchQuery(viewQuery(KEY, "plan"));
  const view = renderSlot(client, issueRead(), {
    path: `/issues/${KEY}/plan`,
    route: { key: KEY, kind: "plan" },
  });
  try {
    await waitFor(() => {
      if (view.container.querySelector('[data-plan-unreadable="statements"]') === null) {
        throw new Error("the view says nothing of the refused statements read");
      }
    });
    expect(view.container.querySelectorAll("[data-plan-unreadable]")).toHaveLength(1);
    expect(sent).toEqual({ outline: 1, view: 1 });
    await userEvent.click(retryOf(view, "statements"));
    await waitFor(() =>
      expect(sent, "Retry did not read each refused read again").toEqual({ outline: 2, view: 2 })
    );
    expect(retryOf(view, "statements")).toHaveAttribute("aria-busy", "true");
    await act(async () => outlineAgain.reject(new Error("refused")));
    await waitFor(() =>
      expect(client.getQueryState(outlineQuery(KEY, "conversation").queryKey)?.fetchStatus).toBe(
        "idle"
      )
    );
    expect(
      retryOf(view, "statements"),
      "the Retry is not busy while Plan's view read runs"
    ).toHaveAttribute("aria-busy", "true");
    await act(async () =>
      viewAgain.resolve(treeAnswer([{ ...taskBlock("t1", 0), plan: planAt(0) }]))
    );
    await waitFor(() =>
      expect(retryOf(view, "statements"), "the Retry is busy with no read out").not.toHaveAttribute(
        "aria-busy"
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
  // The spec's blocks are the tree read's (`useIssueTree`'s `blocksOf`): its first read is the
  // one refused, and every later read of it is out.
  const blocks = spyOn(api, "getIssueTree").mockImplementation(((
    _key: string,
    query?: { readonly view?: string }
  ) => {
    if (query?.view !== undefined) return again.promise;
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
    expect(retry, "the Retry of a read running again is not busy").toHaveAttribute(
      "aria-busy",
      "true"
    );
    expect(
      view.container.querySelector(`[role="tree"][aria-label="${CONTROL_LABELS.tree}"]`),
      "the view's empty tree is not busy while its refused read runs again"
    ).toHaveAttribute("aria-busy", "true");
    expect(retry, "the focus leaves the Retry while its read runs again").toHaveFocus();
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
// and keeps its error count. It still stands failed (`refs/reference-target.ts`'s `standsFailed`),
// so its line stays drawn with its Retry.
test("a refused read's line stays drawn while its Retry waits for the network", async () => {
  setViewport(1440);
  const again = Promise.withResolvers<never>();
  let specReads = 0;
  // The spec's blocks are the tree read's, as above.
  const blocks = spyOn(api, "getIssueTree").mockImplementation(((
    _key: string,
    query?: { readonly view?: string }
  ) => {
    if (query?.view !== undefined) return again.promise;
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
    const state = () => client.getQueryState(outlineQuery(KEY, "conversation").queryKey);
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
      view.container.querySelector(`[role="tree"][aria-label="${CONTROL_LABELS.tree}"]`),
      "the view's empty tree reads busy while its refused read waits for the network"
    ).toHaveAttribute("aria-busy", "false");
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
 *  which failure it is, and whether it runs again, as a read asked again does; whether a read is
 *  still out (`out`), as a line that runs again is; and whether the plan's and the spec's reads
 *  hold their answers (`held`), so the rows are drawn under the lines: not unless a case says. */
function failedAs(
  asked: PlanRead[],
  lines: readonly { failure: number; read: PlanRead; retrying: boolean }[],
  out: boolean,
  held = false
): PlanReads {
  return {
    failed: lines.map((line) => ({ ...line, retry: () => asked.push(line.read) })),
    held,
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
  const root = issue([task("t1", { position: 0 }), task("t2", { needs: ["t1"], position: 1 })]);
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
  const root = issue([task("t1", { position: 0 }), task("t2", { needs: ["t1"], position: 1 })]);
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
  const root = issue([task("t1", { position: 0 })]);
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
  const view = renderBody(issue([task("t1", { position: 0 })]), { reads: failed([], "plan") });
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
  const view = renderBody(issue([task("t1", { position: 0 })]), { reads: failed([], "plan") });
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
// Retry, and the tree is not busy. The plan's and the spec's blocks are the one tree read on the
// page (`slots/view-plan.tsx`), so the body is drawn with the reads as a slot hands them on.
test("the view's tree reads busy while a read is out beside a refused one, and not once it answers", async () => {
  setViewport(1440);
  const root = issue([task("t1", { position: 0 })]);
  const view = renderBody(root, {
    reads: failedAs([], [{ failure: 1, read: "plan", retrying: false }], true),
  });
  try {
    const tree = view.container.querySelector(`[role="tree"][aria-label="${CONTROL_LABELS.tree}"]`);
    const lines = () =>
      [...view.container.querySelectorAll("[data-plan-unreadable]")].map((line) =>
        line.getAttribute("data-plan-unreadable")
      );
    // jest-dom: the failed lines are read as the list of the reads they name, in their order.
    expect(lines(), "the view says nothing of the refused plan read").toEqual(["plan"]);
    await settled();
    expect(
      tree,
      "the tree of a view whose spec read is out beside a refused one is not busy"
    ).toHaveAttribute("aria-busy", "true");
    view.redraw(root, failed([], "plan"));
    await settled();
    expect(
      tree,
      "the tree of a view whose one read not answered is refused reads busy"
    ).toHaveAttribute("aria-busy", "false");
    // jest-dom: the failed lines are read as the list of the reads they name, in their order.
    expect(lines(), "the refused plan read's line leaves once the spec's blocks answer").toEqual([
      "plan",
    ]);
  } finally {
    view.unmount();
  }
});

// A reader who moved the focus from the Retry onto the view's tree keeps it there, and the tree
// leaves the page once the reads answer with tasks: the focus goes on to the first row, as it
// does from a failed line that leaves with the focus in it (`slots/stage.tsx`).
test("the view's tree leaving the page with the focus on it gives the focus to the first row", async () => {
  setViewport(1440);
  const root = issue([task("t1", { position: 0 }), task("t2", { needs: ["t1"], position: 1 })]);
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
  const root = issue([task("t1", { position: 0 })]);
  const view = renderBody(root, { container: main, reads: { state: "waiting" } });
  try {
    act(() => main.focus());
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
// its release, where its click has landed. Every task holds a size of 30 minutes, so each has a
// known end and the curve joins two drawn bars (Departure 6 of INFRA-5519's plan).
test("a row lets go of its mark when the focus leaves the chart for another control, at once or once the press has ended", async () => {
  setViewport(1440);
  const view = renderBody(
    issue([
      { ...task("t3", { needs: ["t1"], position: 1 }), size: 30 },
      { ...task("t1", { position: 0 }), size: 30 },
      { ...task("t2", { needs: ["t3"], position: 2 }), size: 30 },
    ])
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

// A cycle is one line that lists the tasks in it. The read gives its tasks no place, and the line
// stands just before the step that waits on one of them, which the read places after the step the
// cycle's tasks need; an address naming one of its tasks lands on a row.
test("tasks that need each other are one line at their place, and rows at that place as steps", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const second = task("t5", { cycle: "c", needs: ["t4"] });
  const root = issue([
    task("t6", { needs: ["t5"], position: 1 }),
    task("t4", { cycle: "c", needs: ["t5", "t1"] }),
    second,
    task("t1", { parentLine: serves("r1", "The page draws the conversation"), position: 0 }),
  ]);
  // The address names the cycle's second task.
  const view = renderBody(root, { reveal: [root, second] });
  try {
    // The chart: the step the cycle needs, the cycle's line, and the step after it, which waits
    // on the cycle's task it needs: no task here holds a size, so no end of the cycle is known,
    // and its row draws no planned bar and names that task in its track.
    const drawn = [
      ...view.container.querySelectorAll(
        "[data-plan-chart] :is([data-plan-bar-row], [data-plan-cycle])"
      ),
    ].map((row) => row.getAttribute("data-node-id") ?? "cycle");
    expect(drawn).toEqual([D("t1"), "cycle", D("t6")]);
    expect(
      [
        rowOf(view, "t6").getAttribute("data-plan-reason"),
        rowOf(view, "t6").getAttribute("data-plan-waits-on"),
        rowOf(view, "t6").querySelector("[data-plan-bar]"),
        rowOf(view, "t6").querySelector("[data-plan-track]")?.textContent,
      ],
      "the step after the cycle does not wait on the cycle's task it needs"
    ).toEqual(["waits", D("t5"), null, `${PLAN_WORDS.waits_on} Task t5`]);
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
  const view = renderBody(
    issue([task("t1", { cycle: "c", needs: ["t2"] }), task("t2", { cycle: "c", needs: ["t1"] })])
  );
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

// What a task waits on and the cycle it stands in are the read's alone: the Plan view's read
// answers them (`TreeNode.needs` and `TreeNode.cycle`, the read's `plan.needs` and `plan.cycle`),
// and the tree drew no `needs` chip for them, so no chip names the task a step waits on and no
// chips form the cycle. The cycle is still one line, just before the step that waits on it, and
// that step's planned bar starts where the cycle's task it needs ends, which starts where the step
// the cycle needs ends. Every task holds a size of 30 minutes, so each end is known.
test("a need and a cycle the read answers with no chip that names them place the steps and draw the cycle's line", () => {
  setViewport(1440);
  /** A task as the tree draws it with no `needs` chip on its row, with a size of 30 minutes. */
  const unchipped = (one: TreeNode): TreeNode => ({ ...one, chips: [], size: 30 });
  const view = renderBody(
    issue(
      [
        task("t4", { needs: ["t2"], position: 1 }),
        task("t2", { cycle: "c", needs: ["t3", "t1"] }),
        task("t3", { cycle: "c", needs: ["t2"] }),
        task("t1", { position: 0 }),
      ].map(unchipped)
    )
  );
  try {
    // The chart: the step the cycle needs, the cycle's line, and the step that waits on it, an
    // hour after now: 30 minutes for the step the cycle needs, then 30 for the cycle's task.
    const drawn = [
      ...view.container.querySelectorAll(
        "[data-plan-chart] :is([data-plan-bar-row], [data-plan-cycle])"
      ),
    ].map((row) => row.getAttribute("data-node-id") ?? "cycle");
    expect(drawn, "the chart's order").toEqual([D("t1"), "cycle", D("t4")]);
    expect(sinceNow(rowOf(view, "t4")), "where the step that waits on the cycle starts").toBe(
      60 * MINUTE
    );
    // One line, which lists the cycle's two tasks and no other, and one row for it.
    const lines = [...view.container.querySelectorAll("[data-plan-cycle]")];
    expect(lines, "the cycle's lines").toHaveLength(1);
    expect(
      [...(lines[0]?.querySelectorAll("a") ?? [])].map((link) => [
        link.textContent,
        link.getAttribute("href"),
      ]),
      "the tasks the cycle's line lists"
    ).toEqual([
      ["Task t2", `/issues/${KEY}/artifacts/${PLAN}#b-t2`],
      ["Task t3", `/issues/${KEY}/artifacts/${PLAN}#b-t3`],
    ]);
    expect(
      [...view.container.querySelectorAll("[data-plan-cycle-row]")].map((row) =>
        row.getAttribute("data-plan-cycle-row")
      ),
      "the cycle's rows"
    ).toEqual([`${D("t2")} ${D("t3")}`]);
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

// Each task holds a size of 30 minutes, so each draws a planned bar: the task whose need names no
// task of the plan plans from now, as the task that needs nothing does.
test("a task whose needs names a task the plan does not hold stands where the read places it and waits on nothing", () => {
  setViewport(1440);
  const view = renderBody(
    issue([
      {
        ...task("t2", {
          needs: ["t9"],
          parentLine: serves("r1", "The page draws the conversation"),
          position: 0,
        }),
        size: 30,
      },
      { ...task("t1", { position: 1 }), size: 30 },
    ])
  );
  try {
    expect(rowIds(view.container)).toEqual([D("t2"), D("t1")]);
    expect(["t2", "t1"].map((id) => sinceNow(rowOf(view, id)))).toEqual([0, 0]);
    expect(view.container.querySelectorAll("[data-plan-need]")).toHaveLength(0);
    expect(view.container.querySelectorAll("[data-plan-cycle]")).toHaveLength(0);
  } finally {
    view.unmount();
  }
});

// The filter's view hands the tasks over grouped by the statement each one serves, the first
// twice. The read places the second first, and the first just above the third, which needs it:
// the body draws them in that order, each task once. Each holds a size of 30 minutes, so the
// third plans from the first's end.
test("tasks the view hands over by statement stand in the read's order, each drawn once", () => {
  setViewport(1440);
  const view = renderBody(
    issue([
      { ...task("t3", { needs: ["t1"], position: 2 }), size: 30 },
      { ...task("t1", { position: 1 }), size: 30 },
      { ...task("t2", { position: 0 }), size: 30 },
      { ...task("t1", { position: 1 }), size: 30 },
    ])
  );
  try {
    expect(rowIds(view.container)).toEqual([D("t2"), D("t1"), D("t3")]);
    expect(["t2", "t1", "t3"].map((id) => sinceNow(rowOf(view, id)))).toEqual([0, 0, 30 * MINUTE]);
  } finally {
    view.unmount();
  }
});

// The order is the read's, which the slot hands the body again when the read changes it, and the
// body sends no read of its own for it: on a client that counts every read stale at once, an
// enabled observer would fetch on mount.
test("the order follows the read's places when the read changes them, and the body sends no blocks read of its own", async () => {
  setViewport(1440);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: 0 } } });
  const read = spyOn(api, "getArtifactBlocks").mockResolvedValue([]);
  // The three tasks at the places the read gives them; the third needs the first.
  const placedAt = (first: number, second: number, third: number): TreeNode =>
    issue([
      task("t3", { needs: ["t1"], position: third }),
      task("t1", { position: first }),
      task("t2", { position: second }),
    ]);
  const view = renderBody(placedAt(1, 0, 2), { client });
  try {
    expect(read, "the body sends a read of the plan's blocks of its own").not.toHaveBeenCalled();
    expect(rowIds(view.container)).toEqual([D("t2"), D("t1"), D("t3")]);
    await act(async () => {
      view.redraw(placedAt(0, 2, 1), ANSWERED);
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
  const blank = (blockId: string, needs: readonly string[] = [], position?: number): TreeNode => ({
    ...task(blockId, { needs, position }),
    text: "",
  });
  const view = renderBody(
    issue([
      blank("t1", [], 0),
      task("t2", { needs: ["t1"], position: 1 }),
      { ...blank("t3", ["t4"]), cycle: "c" },
      task("t4", { cycle: "c", needs: ["t3"] }),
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
    task("t1", { position: 0 }),
    task("t2", { position: 1 }),
    task("t3", { needs: ["t1", "t2"], position: 2 }),
    task("t4", { needs: ["t1"], position: 3 }),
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

/** A drawn row by its node's id, whatever the id's shape: a task of another issue is drawn by the
 *  read's id, `<KEY>/<slug>#<block id>`. */
function rowById(view: RenderResult, id: string): HTMLElement {
  const row = view.container.querySelector<HTMLElement>(
    `[data-node-row][data-node-id="${CSS.escape(id)}"]`
  );
  if (row === null) throw new Error(`the body draws no row for ${id}`);
  return row;
}

/** Each fact a row's body draws under Steps (`NodeFacts`), as its label and its value. */
function stepFactsOf(row: HTMLElement): [string, string][] {
  return [...row.querySelectorAll("[data-node-body] dt")].map((term) => [
    term.textContent ?? "",
    term.nextElementSibling?.textContent ?? "",
  ]);
}

/** How wide a row's bar is, as a share of the chart's time column. */
function barWidth(row: HTMLElement): number {
  const style = row.querySelector("[data-plan-bar]")?.getAttribute("style") ?? "";
  return Number.parseFloat(/width: ([\d.]+)%/.exec(style)?.[1] ?? "NaN");
}

// R19, R26, and INFRA-5519 R2, R4, R7: a step draws its estimate in words where the read holds
// one, in its facts in the chart and as a fact of its row under Steps, and "No estimate" only for
// the task that holds none. Each planned bar is as long as its task's estimate on the chart's one
// axis, and the task with no estimate draws no planned bar and says so in its track. The axis is
// one of clock time, its ticks a whole hour apart, and no longer one of minutes of size.
test("a step draws its estimate where the read holds one, and No estimate only where it holds none", async () => {
  setViewport(1440);
  const view = renderBody(
    issue([
      { ...task("t1", { position: 0 }), size: 90 },
      task("t2", { needs: ["t1"], position: 1 }),
      { ...task("t3", { needs: ["t1"], position: 2 }), size: 45 },
    ])
  );
  try {
    expect(
      ["t1", "t2", "t3"].map(
        (id) => rowOf(view, id).querySelector("[data-plan-facts] > span")?.textContent
      )
    ).toEqual(["1 h 30 min", PLAN_WORDS.no_estimate, "45 min"]);
    expect(barWidth(rowOf(view, "t1")) / barWidth(rowOf(view, "t3"))).toBeCloseTo(2);
    const t2 = rowOf(view, "t2");
    expect([
      t2.querySelector("[data-plan-bar]"),
      t2.getAttribute("data-plan-reason"),
      t2.querySelector("[data-plan-track]")?.textContent,
    ]).toEqual([null, "no-estimate", PLAN_WORDS.no_estimate]);
    expect(rowOf(view, "t1").querySelector("[data-plan-bar]")?.className).toContain("border-solid");
    await showSteps(view);
    expect(["t1", "t2", "t3"].map((id) => stepFactsOf(rowOf(view, id)))).toEqual([
      [[BLOCK_ATTRIBUTE_LABELS.size, "1 h 30 min"]],
      [[BLOCK_ATTRIBUTE_LABELS.size, PLAN_WORDS.no_estimate]],
      [[BLOCK_ATTRIBUTE_LABELS.size, "45 min"]],
    ]);
  } finally {
    view.unmount();
  }
  setSystemTime(new Date("2026-11-24T19:00:00Z"));
  const sized = renderBody(
    issue([
      { ...task("t1", { position: 0 }), size: 90 },
      { ...task("t3", { needs: ["t1"], position: 1 }), size: 45 },
    ])
  );
  try {
    // The span is 2 h 15 min, so the axis has a tick at each whole hour of the reader's clock.
    const ticks = [...sized.container.querySelectorAll("[data-plan-head] [data-plan-tick]")].map(
      (one) => ({ at: Date.parse(one.getAttribute("data-at") ?? ""), words: one.textContent })
    );
    expect(ticks.length).toBeGreaterThan(1);
    expect(ticks.map(({ at }) => new Date(at).getMinutes())).toEqual(ticks.map(() => 0));
    expect(ticks.slice(1).map(({ at }, index) => at - (ticks[index]?.at ?? 0))).toEqual(
      ticks.slice(1).map(() => 60 * MINUTE)
    );
    expect(ticks.map(({ words }) => words)).toEqual(
      ticks.map(({ at }) =>
        new Date(at).getHours() === 0
          ? expect.stringMatching(/^\D+ \d+$/)
          : expect.stringMatching(/^\d{2}:00$/)
      )
    );
  } finally {
    sized.unmount();
    setSystemTime();
  }
});

// R19: on an issue with issues under it the Plan read answers the tasks of every issue under it
// beside the issue's own, as context marked with their issue, and the view takes each as a row
// (`presets.ts`' `heldFilterView`). The chart and the steps draw them in the order the read
// answers, whatever order the view hands them in: the issue's own first and then the child's,
// whose `c` needs its `a`, as on the child's own page. The places leave room for each issue's
// start and done, which the read places too and the view hands over as no task. Each task of the
// child is marked with its issue's key, a link to that issue (`ChildIssueTag`), in its row's facts
// in the chart and as a fact of its row under Steps; the issue's own tasks carry none. A task of
// the child takes no actual times and its start is not known, so it draws no bar, and its track
// names its issue (INFRA-5519 R6). The key is a control
// inside a row: out of the tab order on every row, the focused one included, as every control of
// a row of the outline or the chart is (the chart's and the outline's `f` reach it), and in it in
// a view whose rows take tab stops (`tabStops`).
test("a parent's plan draws the tasks of each issue under it in the order the read answers, each marked with its issue's key, and its own with none", async () => {
  setViewport(1440);
  const child = "CORE-2";
  const own = (id: string): TreeNode => ({ ...task(id), readId: `${KEY}/${PLAN}#${id}` });
  // A task of the issue under it is drawn by the read's id (`tree-read/tree-nodes.ts`'
  // `treeIdOfNode`).
  const childId = (id: string): string => `${child}/${PLAN}#${id}`;
  const childTask = (id: string, needs: readonly string[] = []): TreeNode => ({
    ...task(id),
    chips: needs.map((one) => ({
      ...need(one),
      node: childId(one),
      reading: { words: `Task ${one}` },
      ref: `dispatch://${child}/artifact/${PLAN}#b-${one}`,
    })),
    id: childId(id),
    readId: childId(id),
    reference: `dispatch://${child}/artifact/${PLAN}#b-${id}`,
  });
  const answer = treeAnswer(
    [
      treeNode("a", "plan_task", KEY, { in: PLAN, plan: planAt(1), role: "query" }),
      treeNode("xa", "plan_task", child, {
        in: PLAN,
        issue: child,
        plan: planAt(5),
        role: "context",
      }),
      treeNode("xb", "plan_task", child, {
        in: PLAN,
        issue: child,
        plan: planAt(4),
        role: "context",
      }),
      treeNode("xc", "plan_task", child, {
        in: PLAN,
        issue: child,
        plan: planAt(6),
        role: "context",
      }),
      treeNode("b", "plan_task", KEY, { in: PLAN, plan: planAt(2), role: "query" }),
    ],
    [],
    { view: "plan" }
  );
  const outline = issue([own("a"), own("b")]);
  const root: TreeNode = {
    ...outline,
    views: {
      plan: answer,
      trees: {
        plan: {
          ...outline,
          children: [childTask("xa"), childTask("xb"), childTask("xc", ["xa"])],
        },
      },
    },
  };
  const whole = presetView(root, "plan", "");
  const view = renderBody(whole.root, { plan: whole.root.children });
  const order = [D("a"), D("b"), childId("xb"), childId("xa"), childId("xc")];
  const href = buildIssuePath({ key: child, kind: "issue" });
  const marks = () =>
    order.map((id) => {
      const key = rowById(view, id).querySelector("[data-child-key]");
      return key === null
        ? null
        : [key.textContent, key.getAttribute("href"), key.getAttribute("tabindex")];
    });
  const mark = [child, href, "-1"];
  const marked = [null, null, mark, mark, mark];
  try {
    expect(rowIds(view.container)).toEqual(order);
    expect(marks(), "the chart marks the tasks with their issue's key").toEqual(marked);
    expect(
      order.map((id) => {
        const row = rowById(view, id);
        return [
          row.querySelectorAll("[data-plan-bar], [data-plan-actual]").length,
          row.getAttribute("data-plan-reason"),
          row.querySelector("[data-plan-track]")?.textContent,
        ];
      }),
      "a task of the issue under the issue draws a bar, or does not name its issue"
    ).toEqual([
      [0, "no-estimate", PLAN_WORDS.no_estimate],
      [0, "no-estimate", PLAN_WORDS.no_estimate],
      [0, "start-unknown", child],
      [0, "start-unknown", child],
      [0, "start-unknown", child],
    ]);
    await showSteps(view);
    expect(rowIds(view.container)).toEqual(order);
    expect(marks(), "the steps mark the tasks with their issue's key").toEqual(marked);
    expect(stepFactsOf(rowById(view, childId("xa")))).toEqual([
      [NODE_FACT_LABELS.issue, child],
      [BLOCK_ATTRIBUTE_LABELS.size, PLAN_WORDS.no_estimate],
    ]);
    act(() => rowById(view, childId("xa")).focus());
    expect(focusedRow()).toBe(childId("xa"));
    expect(marks()).toEqual(marked);
  } finally {
    view.unmount();
  }
  const facts = render(
    <MemoryRouter>
      <NodeFacts facts={[{ draw: "issue", name: "issue", value: child }]} tabStops />
    </MemoryRouter>
  );
  try {
    const key = facts.container.querySelector("[data-child-key]");
    expect([key?.getAttribute("href"), key?.getAttribute("tabindex")]).toEqual([href, null]);
  } finally {
    facts.unmount();
  }
});

// ## The Gantt chart (dispatch://INFRA-5519)
//
// The cases below hold the chart the Plan view draws with `GanttChart`: its shapes and their
// colours, the reason a row draws no planned bar, the axis's words, the now line taken each
// minute and the due mark (the B rows of the plan's trace); the reads the view draws it from and
// what it draws while each is out, refused or moved by an event (the state table, a case under
// each row's number, and check v-reads); and the kinds of row and the keys (the inventory).

/** The clock of the cases that fix one: the moment v-plan reads the chart at. */
const NOW = Date.parse("2026-11-24T19:00:00Z");

/** Draws `GanttChart` alone over `rows`, laid out at `now` with `due` and 12 ticks in the reader's
 *  zone, with no handler of the page's: for the shapes of rows the Plan view does not make, such
 *  as a row that merges after another, which only issues do. */
function renderChart(rows: readonly GanttRow[], { due, now }: { due?: string; now: number }) {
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
      placeRow={() => () => {}}
      releaseFocus={() => () => {}}
      renderCycle={() => null}
      renderFacts={() => null}
      renderLabel={(row) => row.label}
      renderStartUnknown={() => null}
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

// R2: where a row it merges after ends later, a wait line in the neutral grey runs from its
// planned end to the end of that row, and the merge-after arrow ends there. Only issues merge
// after one another, so the case draws the chart alone over two rows of that kind.
test("the wait line is drawn in the quiet colour, from the planned end to the end of the row merged after", () => {
  const view = renderChart(
    [
      { dependsOn: [], estimate: 120, key: "Y", label: "Y", plansFrom: NOW },
      {
        dependsOn: [{ key: "Y", kind: "merge_after" }],
        estimate: 30,
        key: "X",
        label: "X",
        plansFrom: NOW,
      },
    ],
    { now: NOW }
  );
  try {
    const wait = chartRow(view, "X").querySelector("[data-plan-wait]");
    expect([
      shapeOf(chartRow(view, "X"), "[data-plan-bar]"),
      shapeOf(chartRow(view, "X"), "[data-plan-wait]"),
      wait?.getAttribute("class"),
    ]).toEqual([
      { from: NOW, to: NOW + 30 * MINUTE },
      { from: NOW + 30 * MINUTE, to: NOW + 120 * MINUTE },
      expect.stringContaining(pageGanttWait),
    ]);
    const arrow = view.container.querySelector('[data-plan-link="Y X"]');
    expect([
      arrow?.getAttribute("data-plan-link-kind"),
      arrow?.getAttribute("data-to"),
      arrow?.hasAttribute("data-plan-link-warning"),
    ]).toEqual(["merge_after", new Date(NOW + 120 * MINUTE).toISOString(), false]);
  } finally {
    view.unmount();
  }
});

// R2: while a row is open and now is past its planned end, the overrun runs from its planned end
// to now in the page's orange, over the wait line it covers: drawn after it.
test("the overrun is drawn after the wait line, in the page's orange", () => {
  const view = renderChart(
    [
      { dependsOn: [], estimate: 240, key: "Y", label: "Y", plansFrom: NOW - 60 * MINUTE },
      {
        dependsOn: [{ key: "Y", kind: "merge_after" }],
        estimate: 30,
        key: "X",
        label: "X",
        start: NOW - 120 * MINUTE,
      },
    ],
    { now: NOW }
  );
  try {
    const row = chartRow(view, "X");
    const wait = row.querySelector("[data-plan-wait]");
    const overrun = row.querySelector("[data-plan-overrun]");
    expect([shapeOf(row, "[data-plan-wait]"), shapeOf(row, "[data-plan-overrun]")]).toEqual([
      { from: NOW - 90 * MINUTE, to: NOW + 180 * MINUTE },
      { from: NOW - 90 * MINUTE, to: NOW },
    ]);
    expect(overrun?.getAttribute("class")).toContain(pageGanttOverrun);
    expect(
      wait !== null &&
        overrun !== null &&
        (wait.compareDocumentPosition(overrun) & Node.DOCUMENT_POSITION_FOLLOWING) !== 0,
      "the overrun is not drawn after the wait line"
    ).toBe(true);
  } finally {
    view.unmount();
  }
});

// R3: an arrow is in the warning colour only where the actual times break its order: X started
// while Y, which X is blocked by, had not ended. Z, blocked by Y too and not started, draws its
// arrow in the quiet grey.
test("an arrow in the warning colour carries `data-plan-link-warning` and the page's orange", () => {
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
        dependsOn: [{ key: "Y", kind: "blocked_by" }],
        estimate: 30,
        key: "X",
        label: "X",
        start: NOW - 60 * MINUTE,
      },
      { dependsOn: [{ key: "Y", kind: "blocked_by" }], estimate: 30, key: "Z", label: "Z" },
    ],
    { now: NOW }
  );
  try {
    const arrow = (key: string) => view.container.querySelector(`[data-plan-link="Y ${key}"]`);
    expect(
      ["X", "Z"].map((key) => [
        arrow(key)?.hasAttribute("data-plan-link-warning"),
        arrow(key)?.getAttribute("class"),
      ])
    ).toEqual([
      [true, pageGanttLinkWarning],
      [false, pageGanttLink],
    ]);
  } finally {
    view.unmount();
  }
});

// R2, R6: a row that draws no planned bar says why in its track, in muted words: a task of the
// issue under the issue names that issue, a task that waits on a row whose end is not known says
// "Waits on" and that row's label - a task's line, an issue's key - and a task with no size says
// "No estimate".
test("a row with no planned bar says why in its track: its issue, Waits on and a label, or No estimate", () => {
  setViewport(1440);
  const view = renderBody(
    issue([
      task("t1", { position: 0 }),
      { ...task("t2", { needs: ["t1"], position: 1 }), size: 30 },
      { ...task("t3", { position: 2 }), neededIssues: ["OPS-9"], size: 30 },
      { ...task("t4", { position: 3 }), issue: "CORE-2", size: 30 },
    ])
  );
  try {
    expect(
      ["t1", "t2", "t3", "t4"].map((id) => {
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
      [null, "waits", "OPS-9", `${PLAN_WORDS.waits_on} OPS-9`],
      [null, "start-unknown", null, "CORE-2"],
    ]);
    expect(
      rowOf(view, "t4").querySelector("[data-plan-track] [data-child-key]")?.getAttribute("href")
    ).toBe(buildIssuePath({ key: "CORE-2", kind: "issue" }));
  } finally {
    view.unmount();
  }
});

// R4: a tick at the start of a day names its date, and each other tick its hour, on the reader's
// wall clock: here from 21:00 to 02:00 the next day, a tick each hour.
test("a tick at local midnight names its date and each other tick its hour", () => {
  const local = (day: number, hour: number) => new Date(2026, 10, day, hour).toISOString();
  const view = renderChart(
    [{ dependsOn: [], estimate: 300, key: "A", label: "A", plansFrom: Date.parse(local(24, 21)) }],
    { now: Date.parse(local(24, 21)) }
  );
  try {
    expect(
      [...view.container.querySelectorAll("[data-plan-head] [data-plan-tick]")].map((tick) => [
        tick.getAttribute("data-at"),
        tick.textContent,
      ])
    ).toEqual([
      [local(24, 21), "21:00"],
      [local(24, 22), "22:00"],
      [local(24, 23), "23:00"],
      [local(25, 0), "Nov 25"],
      [local(25, 1), "01:00"],
      [local(25, 2), "02:00"],
    ]);
  } finally {
    view.unmount();
  }
});

// R4, and state row 10: the chart takes now again each minute (`useMinute`), so a minute later
// the now line, the overrun of a task open past its planned end and that task's end, which is
// now while it is open, each stand one minute on. The task started an hour ago, with a size of 30
// minutes.
test("state row 10: the now line, the overrun and an open row's end move when a minute passes", async () => {
  setViewport(1440);
  await onFakeClock(async () => {
    setSystemTime(new Date(NOW));
    const view = renderBody(issue([{ ...task("t1", { position: 0 }), size: 30 }]), {
      stepsRead: {
        issue: KEY,
        tasks: [
          {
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

// R4, R6: the issue's due date is a mark at the end of that day on the reader's clock, with
// "Due" and the date in the head row and its line across each row's track; with no due date the
// chart draws none.
test("a due date draws the due mark with Due and its date, and no due date draws none", () => {
  setViewport(1440);
  const root = issue([{ ...task("t1", { position: 0 }), size: 30 }]);
  const view = renderBody(root, { due: "2026-11-25" });
  try {
    const end = new Date(2026, 10, 26).toISOString();
    const head = view.container.querySelector("[data-plan-head] [data-plan-due]");
    expect([head?.textContent, head?.getAttribute("data-at")]).toEqual([
      `${PLAN_WORDS.due} Nov 25`,
      end,
    ]);
    expect(
      [...rowOf(view, "t1").querySelectorAll("[data-plan-due]")].map((mark) =>
        mark.getAttribute("data-at")
      )
    ).toEqual([end]);
    view.redraw(root, ANSWERED, undefined, {});
    expect(view.container.querySelectorAll("[data-plan-due]")).toHaveLength(0);
  } finally {
    view.unmount();
  }
});

// R7: under Steps a task that holds no size says "No estimate" as its size, as its row in the
// chart does.
test("under Steps a task with no size says No estimate", async () => {
  setViewport(1440);
  const view = renderBody(issue([task("t1", { position: 0 })]));
  try {
    await showSteps(view);
    expect(stepFactsOf(rowOf(view, "t1"))).toEqual([
      [BLOCK_ATTRIBUTE_LABELS.size, PLAN_WORDS.no_estimate],
    ]);
  } finally {
    view.unmount();
  }
});

// R8, the inventory of keys: the chart registers the outline's nine keys under the ids the outline
// registers them with, each once, so `?` names each once.
test("GanttChart registers the nine keys of the outline under their ids", () => {
  setViewport(1440);
  const view = renderBody(issue([{ ...task("t1", { position: 0 }), size: 30 }]));
  try {
    const enter = treeEnterKey({ moveTo: () => {}, rows: () => [] }).id;
    const ids = appKeymap.describe().map((binding) => binding.id);
    expect(
      [
        enter,
        "tree-next",
        "tree-previous",
        "tree-arrows",
        "tree-first",
        "tree-last",
        "tree-link",
        "tree-edit",
        "tree-leave",
      ].map((id) => [id, ids.filter((one) => one === id).length])
    ).toEqual(
      [
        enter,
        "tree-next",
        "tree-previous",
        "tree-arrows",
        "tree-first",
        "tree-last",
        "tree-link",
        "tree-edit",
        "tree-leave",
      ].map((id) => [id, 1])
    );
  } finally {
    view.unmount();
  }
});

// The inventory of the kinds of row: each kind's key, label, what the focus on it puts in Details,
// where Enter on it goes, and whether it is a row under Steps and under a words filter. Legion's
// run, another Legion task and an issue a task needs put nothing in Details - the issue's own
// facts come back - Enter on them goes nowhere, and they are no row under Steps or under a words
// filter; `f` reaches an issue row's link to the issue. A cycle's line stands for the task the
// address names, else its first.
test("each kind of row takes the focus, Details and Enter as its table says", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const own = { ...task("t1", { position: 0 }), neededIssues: ["OPS-9"], size: 30 };
  const child = { ...task("t4", { position: 1 }), issue: "CORE-2", size: 30 };
  const first = task("t5", { cycle: "c", needs: ["t6"] });
  const root = issue([own, child, first, task("t6", { cycle: "c", needs: ["t5"] })]);
  const running = (id: string, legionTask: string) =>
    stepRecord({ ended_at: null, id, result: "", task: legionTask });
  const stepsRead: IssueSteps = {
    issue: KEY,
    tasks: [
      { steps: [running("default-run", "default")], task: "default" },
      { steps: [running("spike-run", "spike")], task: "spike" },
    ],
  };
  const view = renderBody(root, { stepsRead });
  try {
    const place = view.container.querySelector("[data-place]");
    const focused = () => place?.getAttribute("data-focused");
    const path = () => place?.getAttribute("data-path");
    const words = (row: Element) => row.querySelector("[data-node-words]")?.textContent;
    const cycle = view.container.querySelector<HTMLElement>("[data-plan-cycle-row]");
    expect(
      [D("t1"), D("t4"), "default", "spike", "OPS-9"].map((key) => [
        key,
        chartRow(view, key).getAttribute("data-node-id"),
        words(chartRow(view, key)),
      ])
    ).toEqual([
      [D("t1"), D("t1"), "Task t1"],
      [D("t4"), D("t4"), "Task t4"],
      ["default", "default", PLAN_WORDS.legion_run],
      ["spike", "spike", "spike"],
      ["OPS-9", "OPS-9", "OPS-9"],
    ]);
    expect(
      chartRow(view, D("t4")).querySelector("[data-plan-facts] [data-child-key]")?.textContent
    ).toBe("CORE-2");
    expect(chartRow(view, "OPS-9").querySelector("[data-node-words] a")?.getAttribute("href")).toBe(
      buildIssuePath({ key: "OPS-9", kind: "issue" })
    );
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
      [D("t4"), chartRow(view, D("t4"))],
      ["default", chartRow(view, "default")],
      ["spike", chartRow(view, "spike")],
      ["OPS-9", chartRow(view, "OPS-9")],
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
      [D("t4"), D("t4"), conversationPath(child)],
      ["default", "", "nowhere"],
      ["spike", "", "nowhere"],
      ["OPS-9", "", "nowhere"],
      ["cycle", D("t5"), conversationPath(first)],
    ]);
    // `f` on the issue's row reaches its link to the issue.
    act(() => chartRow(view, "OPS-9").focus());
    await user.keyboard("f");
    expect(document.activeElement?.getAttribute("href")).toBe(
      buildIssuePath({ key: "OPS-9", kind: "issue" })
    );
    // Under Steps the tasks are rows and the cycle the line above them; no other row is drawn.
    await showSteps(view);
    expect(rowIds(view.container)).toEqual([D("t1"), D("t4"), D("t5"), D("t6")]);
    expect(view.container.querySelectorAll("[data-plan-cycle]")).toHaveLength(1);
  } finally {
    view.unmount();
  }
  // Under a words filter that leaves the own task alone, the chart draws it and no row that is no
  // task.
  const filtered = renderBody(
    { ...root, children: [own], held: 1 },
    { filtered: true, plan: root.children, stepsRead }
  );
  try {
    expect(rowIds(filtered.container)).toEqual([D("t1")]);
  } finally {
    filtered.unmount();
  }
});

/** A task of a plan as the Plan view's read answers it (`planView`): its block id, its size in
 *  minutes where it holds one, the tasks it needs by their block ids, and the issues whose done
 *  half it needs by their keys. */
interface Planned {
  readonly id: string;
  readonly issues?: readonly string[];
  readonly needs?: readonly string[];
  readonly size?: number;
}

/** Plan's view of the tree read over `tasks`, each a block of the plan document at its place in
 *  the document and in the read's order, with its needs as the server writes them
 *  (`plan.needs`: the start half of the issue's own, which every task carries, each task's block
 *  and each issue's done half) and as tuples. */
function planView(tasks: readonly Planned[]) {
  return treeAnswer(
    tasks.map(({ id, issues = [], needs = [], size }, place) =>
      treeNode(id, "plan_task", KEY, {
        document: { artifact_id: PLAN_ARTIFACT, position: place, slug: PLAN },
        plan: {
          ...planAt(place),
          needs: [
            { half: "start", id: KEY, kind: "issue" },
            ...needs.map((one) => ({ id: `${KEY}/${PLAN}#${one}`, kind: "block" })),
            ...issues.map((key) => ({ half: "done", id: key, kind: "issue" })),
          ],
          size: size === undefined ? null : String(size),
        },
        role: "query",
        text: `Task ${id}`,
        text_tree: displayTree(`Task ${id}`),
      })
    ),
    tasks.flatMap(({ id, needs = [] }) => needs.map((one) => treeTuple("needs", id, one))),
    { view: "plan" }
  );
}

/** A query client for the Plan view's slot over a plan of `tasks` (`planView`), its outline read
 *  holding the issue alone, and its steps read holding `steps`, or nothing where a case gives
 *  `null` (`slotClient`). */
function planClient(tasks: readonly Planned[], steps: IssueSteps | null = NO_STEPS): QueryClient {
  const client = slotClient({ specHeld: false, steps });
  client.setQueryData(
    outlineQuery(KEY, "conversation").queryKey,
    treeAnswer([treeNode(KEY, "issue", null)])
  );
  client.setQueryData(viewQuery(KEY, "plan").queryKey, planView(tasks));
  return client;
}

/** The Plan view's own address, where the slot reads Plan's own view read. */
const PLAN_AT = { path: `/issues/${KEY}/plan`, route: { key: KEY, kind: "plan" } } as const;

/** The issue the state table's plan needs, of another project. */
const E = "OPS-9";

/** The state table's plan: t1, 30 minutes; t2, 15 minutes, needing t1; t3 with no size; and t4,
 *  45 minutes, needing t2 and the issue E. */
const STATE_PLAN: readonly Planned[] = [
  { id: "t1", size: 30 },
  { id: "t2", needs: ["t1"], size: 15 },
  { id: "t3" },
  { id: "t4", issues: [E], needs: ["t2"], size: 45 },
];

/** E's issue read, closed at `closedAt` or open. */
function issueE(closedAt: string | null): IssueDetails {
  return {
    ...issueDetails(),
    blocked_by: [],
    closed_at: closedAt,
    key: E,
    project: "OPS",
    title: "Ship the proxy",
  };
}

/** The reads the Plan view's slot sends of its own, each answered as a case gives it: the steps
 *  read with no Legion task, and each issue read never, unless a case says otherwise; and the
 *  names read with no name. */
function spyPlanReads({
  getIssue = () => new Promise<never>(() => {}),
  listSteps = async () => NO_STEPS,
}: {
  getIssue?: (key: string) => Promise<IssueDetails>;
  listSteps?: (key: string) => Promise<IssueSteps>;
} = {}) {
  const spies = {
    getIssue: spyOn(api, "getIssue").mockImplementation(getIssue as never),
    listSteps: spyOn(api, "listSteps").mockImplementation(listSteps as never),
    names: spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never),
  };
  return {
    ...spies,
    restore: () => {
      for (const spy of Object.values(spies)) spy.mockRestore();
    },
  };
}

/** An event of the issue that changed its status, which comes with a phase moving. */
const STATUS_CHANGED = {
  actor: { id: "legion-daemon:CORE", kind: "session" },
  created_at: "2026-11-24T18:59:00Z",
  id: 21,
  issue_key: KEY,
  notify: false,
  payload: {
    blocked_by: [],
    changed: ["status"],
    closed_at: null,
    key: KEY,
    parent: null,
    project: "CORE",
    status: "in_review",
    title: "The issue page draws one ordered body",
  },
  project: "CORE",
  seq: 9,
  type: "issue.updated",
} as unknown as DispatchEvent;

/** The refresh the event feed asks of the steps read for `event` (`eventRefreshTargets`): its
 *  target that names the steps read's key, alone, so the case moves no other read of the page. */
function stepsRefresh(event: DispatchEvent) {
  const steps = JSON.stringify(issueStepsQuery(KEY).queryKey);
  return eventRefreshTargets(event).filter(
    (target) => target.exact === true && JSON.stringify(target.queryKey) === steps
  );
}

/** The view's empty tree: busy while a read is out. */
function emptyTree(view: RenderResult): Element | null {
  return view.container.querySelector(`[role="tree"][aria-label="${CONTROL_LABELS.tree}"]`);
}

// State row 1, and check v-reads: while Plan's view of the tree read is out, and the steps read,
// the view draws no row, its tree reads busy, and no row says "No estimate".
test("state row 1: while Plan's view of the tree read is out, no row says No estimate", async () => {
  setViewport(1440);
  const reads = spyPlanReads({ listSteps: () => new Promise<never>(() => {}) });
  const tree = spyOn(api, "getIssueTree").mockReturnValue(new Promise<never>(() => {}) as never);
  const client = slotClient({ specHeld: false, steps: null });
  client.setQueryData(
    outlineQuery(KEY, "conversation").queryKey,
    treeAnswer([treeNode(KEY, "issue", null)])
  );
  const view = renderSlot(client, issueRead(), PLAN_AT);
  try {
    await settled();
    expect(rowIds(view.container)).toEqual([]);
    expect(emptyTree(view)).toHaveAttribute("aria-busy", "true");
    expect(view.container.textContent).not.toContain(PLAN_WORDS.no_estimate);
  } finally {
    view.unmount();
    reads.restore();
    tree.mockRestore();
  }
});

// Check v-reads: once Plan's view of the tree read answers, and the steps read, each task says its
// estimate as `sizeWords` writes it, or "No estimate" where it holds no size.
test("once the tree read answers, each task shows its estimate as `sizeWords` writes it, or No estimate", async () => {
  setViewport(1440);
  const steps = Promise.withResolvers<IssueSteps>();
  const reads = spyPlanReads({ listSteps: () => steps.promise });
  const tree = spyOn(api, "getIssueTree").mockReturnValue(new Promise<never>(() => {}) as never);
  const client = slotClient({ specHeld: false, steps: null });
  client.setQueryData(
    outlineQuery(KEY, "conversation").queryKey,
    treeAnswer([treeNode(KEY, "issue", null)])
  );
  const view = renderSlot(client, issueRead(), PLAN_AT);
  try {
    await settled();
    expect(view.container.textContent).not.toContain(PLAN_WORDS.no_estimate);
    act(() => {
      client.setQueryData(
        viewQuery(KEY, "plan").queryKey,
        planView([
          { id: "t1", size: 45 },
          { id: "t2", size: 120 },
          { id: "t3", size: 90 },
          { id: "t4" },
        ])
      );
    });
    await act(async () => steps.resolve(NO_STEPS));
    await waitFor(() =>
      expect(
        ["t1", "t2", "t3", "t4"].map(
          (id) => rowOf(view, id).querySelector("[data-plan-facts] > span")?.textContent
        )
      ).toEqual(["45 min", "2 h", "1 h 30 min", PLAN_WORDS.no_estimate])
    );
  } finally {
    view.unmount();
    reads.restore();
    tree.mockRestore();
  }
});

// State row 2: Plan's view of the tree read has answered and the steps read is out: no row yet,
// and the tree reads busy.
test("state row 2: with the tree read answered and the steps read out, the view draws no row and its tree is busy", async () => {
  setViewport(1440);
  const reads = spyPlanReads({ listSteps: () => new Promise<never>(() => {}) });
  const view = renderSlot(planClient(STATE_PLAN, null), issueRead(), PLAN_AT);
  try {
    await waitFor(() => expect(reads.listSteps).toHaveBeenCalledTimes(1));
    await settled();
    expect(rowIds(view.container)).toEqual([]);
    expect(emptyTree(view)).toHaveAttribute("aria-busy", "true");
  } finally {
    view.unmount();
    reads.restore();
  }
});

// State row 3, and R6: an issue a task needs is read with the issue read (`issueQuery`), and is a
// row of its own just before the task that needs it; while its read is out the row is labelled by
// the issue's key, its end is not known, and the task that needs it draws no planned bar and says
// it waits on it.
test("state row 3: an issue a task needs is read with the issue read and drawn as a row, labelled by its key until it answers", async () => {
  setViewport(1440);
  const reads = spyPlanReads();
  const view = renderSlot(planClient(STATE_PLAN), issueRead(), PLAN_AT);
  try {
    await waitFor(() =>
      expect(rowIds(view.container)).toEqual([D("t1"), D("t2"), D("t3"), E, D("t4")])
    );
    expect(reads.getIssue.mock.calls).toEqual([[E]]);
    const e = chartRow(view, E);
    expect([
      e.querySelector("[data-node-words]")?.textContent,
      e.querySelector("[data-node-words] a")?.getAttribute("href"),
      e.hasAttribute("data-plan-end"),
    ]).toEqual([E, buildIssuePath({ key: E, kind: "issue" }), false]);
    const d = rowOf(view, "t4");
    expect([
      d.querySelector("[data-plan-bar]"),
      d.getAttribute("data-plan-reason"),
      d.getAttribute("data-plan-waits-on"),
      d.querySelector("[data-plan-track]")?.textContent,
    ]).toEqual([null, "waits", E, `${PLAN_WORDS.waits_on} ${E}`]);
  } finally {
    view.unmount();
    reads.restore();
  }
});

// State row 4: E's read answers closed, so its row ends at its close and is labelled by its title
// too, and t4 plans from E's close, which comes after t2's planned end.
test("state row 4: once E's read answers closed, t4 plans from E's close", async () => {
  setViewport(1440);
  const closed = new Date(Date.now() + 120 * MINUTE).toISOString();
  const reads = spyPlanReads({ getIssue: async () => issueE(closed) });
  const view = renderSlot(planClient(STATE_PLAN), issueRead(), PLAN_AT);
  try {
    await waitFor(() =>
      expect(shapeOf(rowOf(view, "t4"), "[data-plan-bar]")).toEqual({
        from: Date.parse(closed),
        to: Date.parse(closed) + 45 * MINUTE,
      })
    );
    const e = chartRow(view, E);
    expect([
      e.querySelector("[data-node-words]")?.textContent,
      e.getAttribute("data-plan-end"),
    ]).toEqual([`${E} Ship the proxy`, closed]);
  } finally {
    view.unmount();
    reads.restore();
  }
});

/** The steps read Legion's run and t1 answer once its Retry is pressed: each still running. */
function runningSteps(): IssueSteps {
  const started = new Date(Date.now() - 60 * MINUTE).toISOString();
  return {
    issue: KEY,
    tasks: [
      {
        steps: [stepRecord({ ended_at: null, id: "default-run", result: "", started_at: started })],
        task: "default",
      },
      {
        steps: [
          stepRecord({ ended_at: null, id: "t1-run", result: "", started_at: started, task: "t1" }),
        ],
        task: "t1",
      },
    ],
  };
}

/** The Plan view's slot over t1 and t2 with its steps read refused at first, asked again through
 *  `again`, which a case answers. */
async function refusedSteps() {
  const again = Promise.withResolvers<IssueSteps>();
  const reads = spyPlanReads({
    listSteps: () =>
      reads.listSteps.mock.calls.length === 1
        ? Promise.reject(new Error("refused"))
        : again.promise,
  });
  const view = renderSlot(planClient(STATE_PLAN.slice(0, 2), null), issueRead(), PLAN_AT);
  await waitFor(() => {
    if (view.container.querySelector('[data-plan-unreadable="steps"]') === null) {
      throw new Error("the view says nothing of the refused steps read");
    }
  });
  return { again, reads, view };
}

// State row 5, and check v-reads: the steps read refused before it first answered draws a failed
// line of its own, "Could not load Legion's runs.", with a Retry, over the chart; the rows are
// drawn, with no actual bar and no row of Legion's.
test("state row 5: a refused steps read draws its own failed line over the chart, and no row has an actual bar", async () => {
  setViewport(1440);
  const { reads, view } = await refusedSteps();
  try {
    const line = view.container.querySelector('[data-plan-unreadable="steps"]');
    expect([line?.querySelector("p")?.textContent, retryOf(view, "steps").textContent]).toEqual([
      STATE_LINES.steps_unreadable,
      CONTROL_LABELS.retry,
    ]);
    expect(view.container.querySelectorAll("[data-plan-unreadable]")).toHaveLength(1);
    expect(
      line !== null &&
        (line.compareDocumentPosition(
          view.container.querySelector("[data-plan-chart]") ?? document.body
        ) &
          Node.DOCUMENT_POSITION_FOLLOWING) !==
          0,
      "the steps read's line is not drawn over the chart"
    ).toBe(true);
    expect(rowIds(view.container)).toEqual([D("t1"), D("t2")]);
    expect(view.container.querySelectorAll("[data-plan-actual]")).toHaveLength(0);
  } finally {
    view.unmount();
    reads.restore();
  }
});

// State row 6, and check v-reads: the Retry asks the steps read alone again - no tree read and no
// issue read - and the line stays while it runs, its Retry busy.
test("state row 6: a refused steps read draws its own failed line over the chart, and its Retry asks the steps read alone again", async () => {
  setViewport(1440);
  const tree = spyOn(api, "getIssueTree").mockReturnValue(new Promise<never>(() => {}) as never);
  const { reads, view } = await refusedSteps();
  try {
    await userEvent.click(retryOf(view, "steps"));
    await waitFor(() => expect(reads.listSteps).toHaveBeenCalledTimes(2));
    await settled();
    expect(reads.listSteps.mock.calls).toEqual([[KEY], [KEY]]);
    expect(tree, "the Retry of the steps read read the tree").not.toHaveBeenCalled();
    expect(reads.getIssue).not.toHaveBeenCalled();
    expect(retryOf(view, "steps")).toHaveAttribute("aria-busy", "true");
  } finally {
    view.unmount();
    reads.restore();
    tree.mockRestore();
  }
});

// State row 7: the Retry's read answers: the line leaves, the actual bars and Legion's run are
// drawn, and the focus, which the Retry held, stays in the view.
test("state row 7: once the steps read answers after its Retry, the line leaves and the actual bars and Legion's run are drawn", async () => {
  setViewport(1440);
  const { again, reads, view } = await refusedSteps();
  try {
    await userEvent.click(retryOf(view, "steps"));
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
    reads.restore();
  }
});

// State row 8: Plan's view read refused, on an issue whose plan is the one document the view waits
// on: part T's one line for it, with its Retry, and no row; the steps read, answered, draws no
// line of its own.
test("state row 8: a refused plan read draws part T's one line and no row", async () => {
  setViewport(1440);
  const reads = spyPlanReads();
  const tree = spyOn(api, "getIssueTree").mockImplementation(((
    _key: string,
    query?: { readonly view?: string }
  ) =>
    query?.view === undefined
      ? Promise.resolve(treeAnswer([treeNode(KEY, "issue", null)]))
      : Promise.reject(new Error("refused"))) as never);
  const client = slotClient({ specHeld: false });
  client.setQueryData(
    outlineQuery(KEY, "conversation").queryKey,
    treeAnswer([treeNode(KEY, "issue", null)])
  );
  await client.prefetchQuery(viewQuery(KEY, "plan"));
  const planOnly: IssueDetails = {
    ...issueRead(),
    artifacts: [{ ...artifact(PLAN_ARTIFACT, PLAN), role: "plan" }],
    primary_artifact_id: "",
  };
  const view = renderSlot(client, planOnly, PLAN_AT);
  try {
    await waitFor(() =>
      expect(
        [...view.container.querySelectorAll("[data-plan-unreadable]")].map((line) => [
          line.getAttribute("data-plan-unreadable"),
          line.querySelector("p")?.textContent,
        ])
      ).toEqual([["plan", STATE_LINES.plan_unreadable]])
    );
    expect(rowIds(view.container)).toEqual([]);
  } finally {
    view.unmount();
    reads.restore();
    tree.mockRestore();
  }
});

// State row 9: E's read refused (403): its row stays keyed and labelled by its key, with no end,
// t4 waits on it, and the view draws no failed line for it.
test("state row 9: a refused issue read leaves its row keyed by its key with no end, and draws no failed line", async () => {
  setViewport(1440);
  const reads = spyPlanReads({
    getIssue: () =>
      Promise.reject(new ApiError(403, { code: "FORBIDDEN", error: "not your project" })),
  });
  const client = planClient(STATE_PLAN);
  const view = renderSlot(client, issueRead(), PLAN_AT);
  try {
    await waitFor(() => expect(client.getQueryState(issueQuery(E).queryKey)?.status).toBe("error"));
    await settled();
    const e = chartRow(view, E);
    expect([
      e.querySelector("[data-node-words]")?.textContent,
      e.hasAttribute("data-plan-end"),
    ]).toEqual([E, false]);
    expect([
      rowOf(view, "t4").getAttribute("data-plan-reason"),
      rowOf(view, "t4").getAttribute("data-plan-waits-on"),
    ]).toEqual(["waits", E]);
    expect(view.container.querySelectorAll("[data-plan-unreadable]")).toHaveLength(0);
  } finally {
    view.unmount();
    reads.restore();
  }
});

// State row 11, Reading 14: an event of the issue that changed its status reaches the steps read
// (`changesSteps`), which starts the Steps tab's catch-up: a read at once and again at 2 s.
test("state row 11: an event of the issue's status asks the steps read again, and again at the catch-up's 2 s", async () => {
  setViewport(1440);
  const reads = spyPlanReads();
  const client = planClient(STATE_PLAN.slice(0, 2));
  const view = renderSlot(client, issueRead(), PLAN_AT);
  try {
    await waitFor(() => expect(rowIds(view.container)).toEqual([D("t1"), D("t2")]));
    expect(reads.listSteps, "the view read the steps its cache held").not.toHaveBeenCalled();
    const targets = stepsRefresh(STATUS_CHANGED);
    expect(targets, "the status event refreshes no steps read").toHaveLength(1);
    await onFakeClock(async () => {
      act(() => refreshQueries(client, targets));
      await tick(0);
      expect(reads.listSteps).toHaveBeenCalledTimes(1);
      await tick(2_000);
      expect(reads.listSteps).toHaveBeenCalledTimes(2);
    });
  } finally {
    view.unmount();
    reads.restore();
  }
});

// State row 12, and check v-reads: an issue that runs the default plan, with no plan task and a
// steps read that holds Legion's task `default` alone, draws the switch and one row, Legion's run.
test("state row 12: an issue whose steps read holds only the task default draws the switch and one row, Legion's run", async () => {
  setViewport(1440);
  const reads = spyPlanReads();
  const started = new Date(Date.now() - 60 * MINUTE).toISOString();
  const view = renderSlot(
    planClient([], {
      issue: KEY,
      tasks: [
        {
          steps: [
            stepRecord({ ended_at: null, id: "default-run", result: "", started_at: started }),
          ],
          task: "default",
        },
      ],
    }),
    issueRead(),
    PLAN_AT
  );
  try {
    await waitFor(() => expect(rowIds(view.container)).toEqual(["default"]));
    expect(view.container.querySelectorAll("[data-plan-switch]")).toHaveLength(1);
    const run = chartRow(view, "default");
    expect([
      run.querySelector("[data-node-words]")?.textContent,
      shapeOf(run, "[data-plan-actual]")?.from,
    ]).toEqual([PLAN_WORDS.legion_run, Date.parse(started)]);
  } finally {
    view.unmount();
    reads.restore();
  }
});

// State row 13: no plan task and a steps read with no task: the empty line as today and no
// switch, after the one steps read the view sends.
test("state row 13: an issue with no plan task and no Legion task draws the empty line and no switch, after one steps read", async () => {
  setViewport(1440);
  const reads = spyPlanReads();
  const view = renderSlot(planClient([], null), issueRead(), PLAN_AT);
  try {
    await waitFor(() => expect(view.container.textContent).toContain(EMPTY_STATE_LINES.plan));
    expect(view.container.querySelectorAll("[data-plan-switch]")).toHaveLength(0);
    expect(reads.listSteps.mock.calls).toEqual([[KEY]]);
  } finally {
    view.unmount();
    reads.restore();
  }
});

// State row 14: an address that names a task, with the steps read out: no row, and the view tells
// the stage nothing; once the steps read answers, the rows are drawn, the task's row takes the
// focus, and the view tells the stage it draws the task only then.
test("state row 14: an address naming a task lands on its row once the steps read answers, and the view tells the stage only then", async () => {
  setViewport(1440);
  const steps = Promise.withResolvers<IssueSteps>();
  const reads = spyPlanReads({ listSteps: () => steps.promise });
  const told: [boolean, boolean][] = [];
  const view = renderSlot(
    planClient(STATE_PLAN.slice(0, 2), null),
    issueRead(),
    { path: `/issues/${KEY}/plan#b-t2`, route: { key: KEY, kind: "plan" } },
    (drawn) => told.push([drawn, document.querySelector("[data-plan-bar-row]") !== null])
  );
  try {
    await waitFor(() => expect(reads.listSteps).toHaveBeenCalledTimes(1));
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
    reads.restore();
  }
});

// State row 15, Reading 14: the view mounted again past the app's 30 s with no event between
// sends no steps read and no issue read - the reads follow events, never age - and draws the
// rows as before; nor does it read at 2, 5 or 15 s after the mount. The client keeps an issue's
// reads fresh for 30 s, as the app does.
test("state row 15: the view mounted again past 30 s with no event between sends no steps read and no issue read", async () => {
  setViewport(1440);
  const closed = new Date(Date.now() + 120 * MINUTE).toISOString();
  const reads = spyPlanReads({ getIssue: async () => issueE(closed) });
  const client = planClient(STATE_PLAN, null);
  client.setQueryDefaults(["issue"], { staleTime: 30_000 });
  const planned = { from: Date.parse(closed), to: Date.parse(closed) + 45 * MINUTE };
  const first = renderSlot(client, issueRead(), PLAN_AT);
  try {
    await waitFor(() => expect(shapeOf(rowOf(first, "t4"), "[data-plan-bar]")).toEqual(planned));
    expect([reads.listSteps.mock.calls.length, reads.getIssue.mock.calls.length]).toEqual([1, 1]);
  } finally {
    first.unmount();
  }
  try {
    await onFakeClock(async () => {
      setSystemTime(new Date(Date.now() + 31_000));
      const again = renderSlot(client, issueRead(), PLAN_AT);
      try {
        await tick(0);
        expect(shapeOf(rowOf(again, "t4"), "[data-plan-bar]")).toEqual(planned);
        await tick(15_000);
        expect([reads.listSteps.mock.calls.length, reads.getIssue.mock.calls.length]).toEqual([
          1, 1,
        ]);
      } finally {
        again.unmount();
      }
    });
  } finally {
    setSystemTime();
    reads.restore();
  }
});

// State row 16, Reading 14: an event marked the steps read stale while the view was not mounted;
// the view mounted reads it once, and starts no catch-up: no read at 2, 5 or 15 s after it.
test("state row 16: a steps read an event marked stale while the view was not mounted is read once as it mounts, with no catch-up", async () => {
  setViewport(1440);
  const reads = spyPlanReads();
  const client = planClient(STATE_PLAN.slice(0, 2));
  act(() => refreshQueries(client, stepsRefresh(STATUS_CHANGED)));
  expect(client.getQueryState(issueStepsQuery(KEY).queryKey)?.isInvalidated).toBe(true);
  try {
    await onFakeClock(async () => {
      const view = renderSlot(client, issueRead(), PLAN_AT);
      try {
        await tick(0);
        expect(reads.listSteps).toHaveBeenCalledTimes(1);
        await tick(15_000);
        expect(reads.listSteps).toHaveBeenCalledTimes(1);
      } finally {
        view.unmount();
      }
    });
  } finally {
    reads.restore();
  }
});

// Check v-reads, R6: on an issue with an issue under it, whose plan holds a task with a size, the
// task of the issue under it draws no bar and names its issue, and the view sends one steps read:
// the issue's own, none of the issue under it.
test("on the issue with an issue under it the view sends one steps read, the issue's own", async () => {
  setViewport(1440);
  const child = "CORE-2";
  const reads = spyPlanReads();
  const client = slotClient({ specHeld: false, steps: null });
  client.setQueryData(
    outlineQuery(KEY, "conversation").queryKey,
    treeAnswer([treeNode(KEY, "issue", null)])
  );
  client.setQueryData(
    viewQuery(KEY, "plan").queryKey,
    treeAnswer(
      [
        treeNode("t1", "plan_task", KEY, {
          document: { artifact_id: PLAN_ARTIFACT, position: 0, slug: PLAN },
          plan: { ...planAt(0), size: "30" },
          role: "query",
          text: "Task t1",
        }),
        treeNode("xa", "plan_task", child, {
          in: PLAN,
          issue: child,
          plan: { ...planAt(1), size: "30" },
          role: "context",
          text: "Task xa",
        }),
      ],
      [],
      { view: "plan" }
    )
  );
  const view = renderSlot(client, issueRead(), PLAN_AT);
  try {
    const childRow = `${child}/${PLAN}#xa`;
    await waitFor(() => expect(rowIds(view.container)).toEqual([D("t1"), childRow]));
    const row = chartRow(view, childRow);
    expect([
      row.querySelectorAll("[data-plan-bar], [data-plan-actual]").length,
      row.getAttribute("data-plan-reason"),
      row.querySelector("[data-plan-track]")?.textContent,
    ]).toEqual([0, "start-unknown", child]);
    expect(reads.listSteps.mock.calls).toEqual([[KEY]]);
  } finally {
    view.unmount();
    reads.restore();
  }
});
