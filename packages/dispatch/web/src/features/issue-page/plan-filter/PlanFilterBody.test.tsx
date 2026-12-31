import { afterEach, beforeAll, expect, setSystemTime, spyOn, test } from "bun:test";
import { onlineManager, QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, type RenderResult, render, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, type RefObject, Suspense, useRef } from "react";
import {
  MemoryRouter,
  type NavigateFunction,
  useLocation,
  useNavigate,
  useNavigationType,
} from "react-router-dom";

import { displayTree } from "../../../__tests__/display-trees";
import { jump, onFakeClock, tick } from "../../../__tests__/fake-clock";
import { holdFrames, nextFrame } from "../../../__tests__/frames";
import { api } from "../../../api/client";
import {
  artifactBlocksQuery,
  issueAsksQuery,
  issueCoverageQuery,
  issueResultsQuery,
  issueStepsQuery,
  whoAmIQuery,
} from "../../../api/queries";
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
import { PageDrawings } from "../drawing";
import { firstLineOf } from "../first-line";
import { FocusedNodeProvider, useFocusedNode } from "../focused-node";
import { IssueOutlinePage } from "../IssueOutlinePage";
import { landOnRow } from "../IssueTree";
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

const KEY = "CORE-1";
const PLAN = "plan-md";
const SPEC = "spec-md";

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

beforeAll(async () => {
  await warmMarkdownRenderer();
});

function taskRef(blockId: string): string {
  return `dispatch://${KEY}/artifact/${PLAN}#b-${blockId}`;
}

function need(blockId: string): NodeChip {
  return {
    answered: true,
    gone: false,
    label: BLOCK_ATTRIBUTE_LABELS.needs,
    localNeedId: blockNodeId(PLAN, blockId),
    ref: taskRef(blockId),
  };
}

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

function tasksReads(tasks: readonly TreeNode[]): IssueTreeReads {
  const held = new Set(tasks.map((one) => one.reference));
  return planReads(
    tasks.flatMap((one) => (one.parentLine === undefined ? [one] : [one, one.parentLine])),
    tasks.flatMap((one) => one.chips.map((chip) => chip.ref)).filter((ref) => !held.has(ref))
  );
}

function alsoUnder(statement: ParentLine): NodeChip {
  return treeContext(planReads([statement])).chipOf(statement.reference ?? "");
}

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

function issue(tasks: readonly TreeNode[]): TreeNode {
  const { chipOf } = treeContext(tasksReads(tasks));
  const children = tasks.map((one) => ({
    ...one,
    chips: one.chips.map((chip) =>
      chip.label === BLOCK_ATTRIBUTE_LABELS.needs ? { ...chip, ...chipOf(chip.ref) } : chip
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

function IssueScope(): ReactNode {
  useKeymapScope("issue");
  return null;
}

function Place(): ReactNode {
  const { hash, pathname } = useLocation();
  const focused = useFocusedNode();
  return <output data-focused={focused?.id ?? ""} data-path={`${pathname}${hash}`} data-place="" />;
}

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

const PLAN_ARTIFACT = "artifact-plan";

const ANSWERED: PlanReads = { state: "answered" };

/** What the slot hands the body beside its tree (`slots/view-plan.tsx`): the issue's due date,
 *  the steps read's answer and whether a words filter is on. */
interface BodyGiven {
  readonly due?: string;
  readonly filtered?: boolean;
  readonly stepsRead?: IssueSteps;
}

type DrawnBody = RenderResult & {
  readonly redraw: (
    root: TreeNode,
    reads: PlanReads,
    published?: PublishedReferences,
    given?: BodyGiven
  ) => void;
};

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
    wrap,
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
    /** What the body is drawn inside, for a case that needs a Suspense boundary over it. */
    wrap?: (drawn: ReactNode) => ReactNode;
    written?: readonly string[];
  } = {}
): DrawnBody {
  const client =
    given ??
    new QueryClient({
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
  const drawn = (
    shown: TreeNode,
    held: PlanReads,
    names: PublishedReferences,
    given: BodyGiven
  ): ReactNode => {
    const body = draw(shown, held, names, given);
    return wrap === undefined ? body : wrap(body);
  };
  const view = render(
    drawn(root, reads, published ?? publishedFor(root), beside),
    container === undefined ? {} : { container }
  );
  return {
    ...view,
    redraw: (shown, held, names, given) =>
      view.rerender(drawn(shown, held, names ?? publishedFor(shown), given ?? beside)),
  };
}

const D = (blockId: string): string => blockNodeId(PLAN, blockId);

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

function focusedRow(): string | null {
  return document.activeElement?.getAttribute("data-node-id") ?? null;
}

async function showSteps(view: RenderResult): Promise<void> {
  await userEvent.click(view.getByRole("button", { name: "Tasks" }));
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
    expect(view.getByRole("button", { name: "Tasks" }).getAttribute("aria-pressed")).toBe("false");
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
    expect(view.container.querySelectorAll('[role="tree"]')).toHaveLength(1);
    expect(
      [...view.container.querySelectorAll('[role="treeitem"][tabindex="0"]')].map((row) =>
        row.getAttribute("data-node-id")
      )
    ).toEqual([D("t1")]);
    expect(view.container.querySelectorAll("[data-plan-link]")).toHaveLength(2);
    start = sinceNow(rowOf(view, "t2"));
  } finally {
    view.unmount();
  }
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

test("a step's line reads a reference by its target's name, as the task's folded line does", async () => {
  setViewport(1440);
  const cited = "dispatch://CORE-2";
  const names = new Map([[cited, "Ship the release"]]);
  const words = `Wait for ${cited} to land.`;
  const tree = displayTree(words);
  const waiting: TreeNode = { ...task("t1"), text: words, ...(tree === undefined ? {} : { tree }) };
  const root = issue([waiting]);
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

test("a bar draws every serves chip, two with the same words or the same reference included", () => {
  setViewport(1440);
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
    expect(
      [...view.container.querySelectorAll('[role="treeitem"][tabindex="0"]')].map((row) =>
        row.getAttribute("data-node-id")
      )
    ).toEqual([D("t3")]);
    await user.keyboard("{Home}f");
    expect(document.activeElement?.getAttribute("href")).toBe(`/issues/${KEY}/spec#b-r1`);
    await user.keyboard("{Escape}");
    expect(focusedRow()).toBe(D("t1"));
    await user.keyboard("{Escape}");
    expect(document.activeElement).toBe(document.body);
    await user.keyboard("{Tab}");
    expect(focusedRow()).toBe(D("t1"));
    await user.keyboard("{End}{Escape}");
    expect(document.activeElement).toBe(document.body);
    await user.keyboard("{Tab}");
    expect(focusedRow()).toBe(D("t3"));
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
    act(() => rowOf(view, "t2").focus());
    await user.keyboard("{Enter}");
    expect(place?.getAttribute("data-path")).toBe(`/issues/${KEY}/conversation#b-t2`);
  } finally {
    view.unmount();
  }
});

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

function heldInbox() {
  const navigate: { current?: NavigateFunction } = {};
  const loading = new Promise<never>(() => {});
  function RouteContent({ children }: { children: ReactNode }): ReactNode {
    const { pathname } = useLocation();
    if (pathname === "/") throw loading;
    if (pathname === `/issues/${KEY}/steps`) return <IssueOutlinePage />;
    return children;
  }
  function Shell({ children }: { children: ReactNode }): ReactNode {
    const main = useRef<HTMLElement>(null);
    const { hash, key, pathname, search } = useLocation();
    const navigation = useNavigationType();
    return (
      <main
        data-entry={key}
        data-navigation={navigation}
        data-path={`${pathname}${search}${hash}`}
        ref={main}
        tabIndex={-1}
      >
        <Suspense fallback={<p>Loading the Inbox</p>}>
          <PageDrawings page={main}>
            <RouteContent>{children}</RouteContent>
          </PageDrawings>
        </Suspense>
      </main>
    );
  }
  return { navigate, wrap: (plan: ReactNode) => <Shell>{plan}</Shell> };
}

// The shell draws one Suspense fallback while a route's code loads (`app.tsx`), which hides this
// page instead of taking it away. A Back drawn before that code arrives draws the same chart
// again, with the state it already held: the browser dropped the focus of the row while the page
// was hidden, and the chart lands the address's step again. The browser row that meets this is
// "the Plan chart drawn again after the shell's fallback lands the address's step" in
// `e2e/issue-page-k.e2e.ts`.
test.each(["Chart", "Tasks", "reader blur"] as const)(
  "%s after the shell's fallback places focus only if the reader is still waiting",
  async (mode) => {
    setViewport(1440);
    const names = spyNames();
    const shell = heldInbox();
    const path = `/issues/${KEY}/plan#b-t2`;
    const view = renderSlot(slotClient(), issueRead(), {
      ...shell,
      path,
      route: { key: KEY, kind: "plan" },
    });
    const queued = new Map<number, FrameRequestCallback>();
    let nextFrameId = 0;
    const cancelFrame = window.cancelAnimationFrame.bind(window);
    const frames = mode === "reader blur" ? spyOn(window, "requestAnimationFrame") : undefined;
    const cancels = mode === "reader blur" ? spyOn(window, "cancelAnimationFrame") : undefined;
    const tickFrames = () =>
      act(async () => {
        for (const [id, callback] of [...queued]) {
          if (queued.delete(id)) callback(performance.now());
        }
      });
    try {
      const follow = shell.navigate.current;
      if (follow === undefined) throw new Error("The Plan router did not mount");
      const main = view.getByRole("main");
      expect(main).toHaveAttribute("data-path", path);
      const entry = main.getAttribute("data-entry");
      await waitFor(() => expect(rowOf(view, "t2")).toHaveFocus());
      const switchName = mode === "Tasks" ? PLAN_WORDS.tasks : PLAN_WORDS.chart;
      const switcher = view.getByRole("button", { name: switchName });
      if (mode !== "reader blur") await userEvent.click(switcher);
      expect(switcher).toHaveAttribute("aria-pressed", "true");
      const row = rowOf(view, "t2");
      const left = mode === "reader blur" ? row : switcher;
      expect(left).toHaveFocus();

      await act(async () => follow("/"));
      expect(main).toHaveAttribute("data-path", "/");
      expect(view.getByText("Loading the Inbox")).toBeVisible();
      expect(left).toBeInTheDocument();
      expect(left).not.toBeVisible();
      expect(switcher).toBeEnabled();
      act(() => left.blur());
      expect(document.body).toHaveFocus();

      if (frames !== undefined && cancels !== undefined) {
        frames.mockImplementation((callback) => {
          nextFrameId -= 1;
          queued.set(nextFrameId, callback);
          return nextFrameId;
        });
        cancels.mockImplementation((id) => {
          if (id < 0) queued.delete(id);
          else cancelFrame(id);
        });
      }

      await act(async () => follow(-1));
      expect(main).toHaveAttribute("data-path", path);
      expect(main).toHaveAttribute("data-navigation", "POP");
      expect(main.getAttribute("data-entry")).toBe(entry);
      expect(view.queryByText("Loading the Inbox")).toBeNull();
      expect(view.getByRole("button", { name: switchName })).toBe(switcher);
      expect(switcher).toBeEnabled();
      expect(switcher).toHaveAttribute("aria-pressed", "true");
      expect(rowOf(view, "t2")).toBe(row);
      if (mode === "reader blur") {
        act(() => focusPageMain(main));
        expect(main).toHaveFocus();
        await tickFrames();
        expect(main).toHaveFocus();
        expect(queued.size).toBeGreaterThan(0);
        act(() => main.blur());
        expect(document.body).toHaveFocus();
        await tickFrames();
        expect(document.body, "the chart moved focus after the reader blurred main").toHaveFocus();
        return;
      }
      const restored = mode === "Chart" ? switcher : row;
      await waitFor(() => expect(restored).toHaveFocus(), { timeout: 5_000 });
      await aFrame();
      await aFrame();
      expect(restored).toHaveFocus();
    } finally {
      view.unmount();
      frames?.mockRestore();
      cancels?.mockRestore();
      names.mockRestore();
    }
  }
);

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

test("a late chart row leaves focus on the body after the shell could not take focus from an outside control", async () => {
  setViewport(1440);
  const named = task("t2", { needs: ["t1"] });
  const root = issue([task("t1"), named]);
  const code = Promise.withResolvers<void>();
  const held: { loading?: Promise<void> } = {};
  const Hold = (): null => {
    if (held.loading !== undefined) throw held.loading;
    return null;
  };
  function Page({ children }: { children: ReactNode }) {
    const main = useRef<HTMLElement>(null);
    return (
      <main ref={main} tabIndex={-1}>
        <Suspense fallback={<p>A page is loading</p>}>
          <PageDrawings page={main}>
            <Hold />
            {children}
          </PageDrawings>
        </Suspense>
      </main>
    );
  }
  const control = document.createElement("button");
  document.body.append(control);
  act(() => control.focus());
  const acts = abortOnReaderAct();
  const waiting = { state: "waiting" } as const;
  const view = renderBody(root, {
    addressActs: { current: acts },
    reads: waiting,
    reveal: [root, named],
    wrap: (drawn) => <Page>{drawn}</Page>,
  });
  try {
    held.loading = code.promise;
    await act(async () => view.redraw(root, waiting));
    expect(view.queryByText("A page is loading")).not.toBeNull();
    held.loading = undefined;
    const main = view.getByRole("main");
    const refuseFocus = spyOn(main, "focus").mockImplementation(() => {});
    try {
      await act(async () => {
        code.resolve();
        view.redraw(root, waiting);
      });
      expect(view.queryByText("A page is loading")).toBeNull();
      act(() => focusPageMain(main));
      expect(control).toHaveFocus();
    } finally {
      refuseFocus.mockRestore();
    }
    expect(view.container.querySelectorAll("[data-node-row]")).toHaveLength(0);
    act(() => control.remove());
    expect(document.body).toHaveFocus();
    await act(async () => view.redraw(root, ANSWERED));
    await settled();
    await aFrame();
    await aFrame();
    expect(view.container.querySelector(`[data-node-id="${named.id}"]`)).not.toBeNull();
    expect(document.body, "the late task reclaimed the reader's focus").toHaveFocus();
  } finally {
    view.unmount();
    acts.abort();
    control.remove();
  }
});

test("a Chart with no addressed row leaves the run section's landing active after a shell redraw", async () => {
  setViewport(1440);
  const root = issue([task("t1")]);
  const code = Promise.withResolvers<void>();
  const loading: { value?: Promise<void> } = {};
  const acts = abortOnReaderAct();
  const hold: { current: AbortController | undefined } = { current: undefined };
  function Hold(): null {
    if (loading.value !== undefined) throw loading.value;
    return null;
  }
  function Page({ children }: { children: ReactNode }) {
    const main = useRef<HTMLElement>(null);
    return (
      <main ref={main} tabIndex={-1}>
        <Suspense fallback={<p>A page is loading</p>}>
          <PageDrawings page={main}>
            <Hold />
            {children}
            <section aria-label="Run details" tabIndex={-1} />
          </PageDrawings>
        </Suspense>
      </main>
    );
  }
  const view = renderBody(root, {
    addressActs: { current: acts },
    wrap: (body) => <Page>{body}</Page>,
  });
  try {
    loading.value = code.promise;
    await act(async () => view.redraw(root, ANSWERED));
    expect(view.getByText("A page is loading")).not.toBeNull();
    await act(async () => {
      delete loading.value;
      code.resolve();
      view.redraw(root, ANSWERED);
    });
    const section = view.getByRole("region", { name: "Run details" });
    act(() => {
      landOnRow(section, hold, undefined, acts.signal);
    });
    await waitFor(() => expect(section).toHaveFocus());
    expect(acts.signal.aborted).toBe(false);
  } finally {
    hold.current?.abort();
    acts.abort();
    view.unmount();
  }
});

test("the control switches to the ordered steps, which are the outline's own rows", async () => {
  setViewport(1440);
  const named = task("t1", { parentLine: serves("r1", "The page draws the conversation") });
  const root = issue([
    task("t3", { needs: ["t1"], parentLine: serves("r2", "The outline draws one body") }),
    named,
    task("t2", { needs: ["t3"], parentLine: serves("r1", "The page draws the conversation") }),
  ]);
  const view = renderBody(root, { reveal: [root, named] });
  try {
    await waitFor(() => expect(focusedRow()).toBe(D("t1")));
    await showSteps(view);
    expect(document.activeElement).toBe(view.getByRole("button", { name: "Tasks" }));
    expect(view.container.querySelectorAll("[data-plan-chart]")).toHaveLength(0);
    expect(view.getByRole("button", { name: "Tasks" }).getAttribute("aria-pressed")).toBe("true");
    expect(rowIds(view.container)).toEqual([D("t1"), D("t3"), D("t2")]);
    const step = rowOf(view, "t3");
    expect(step.textContent).toContain("Task t1");
    const line = step.querySelector("[data-node-parent-line]");
    expect(line?.getAttribute("data-parent-id")).toBe(blockNodeId(SPEC, "r2"));
    expect(line?.textContent).toContain("The outline draws one body");
    expect(view.container.querySelectorAll('[role="tree"]')).toHaveLength(1);
    await userEvent.click(view.getByRole("button", { name: PLAN_WORDS.chart }));
    expect(view.container.querySelectorAll("[data-plan-chart]")).toHaveLength(1);
    expect(document.activeElement).toBe(view.getByRole("button", { name: PLAN_WORDS.chart }));
  } finally {
    view.unmount();
  }
});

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
    await waitFor(() => expect(rowWords()).toContain(`See ${NODE_TYPE_NAMES.document} first.`));
    expect(getReferences, "a row read the reference the page asks for").not.toHaveBeenCalled();
    view.redraw(root, ANSWERED, publishedNames(new Map([[address, name]])));
    await waitFor(() => expect(rowWords()).toContain(`See ${name} first.`));
    expect(getReferences, "a row read the reference the page named").not.toHaveBeenCalled();
  } finally {
    getReferences.mockRestore();
    view.unmount();
  }
});

const SPEC_ARTIFACT = "artifact-spec";
const VERIFICATION_ARTIFACT = "artifact-verification";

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
  client.setQueryData(issueAsksQuery(KEY).queryKey, []);
  for (const read of ["comments", "issue-messages"]) client.setQueryData([read, KEY], []);
  if (planHeld) client.setQueryData(artifactBlocksQuery(PLAN_ARTIFACT).queryKey, [...planBlocks]);
  if (specHeld) client.setQueryData(artifactBlocksQuery(SPEC_ARTIFACT).queryKey, []);
  if (steps !== null) client.setQueryData(issueStepsQuery(KEY).queryKey, steps);
  return client;
}

type DrawnSlot = RenderResult & { readonly redraw: (issue: IssueDetails) => void };

function renderSlot(
  client: QueryClient,
  shown: IssueDetails,
  at?: {
    readonly path: string;
    readonly route: IssueRoute;
    readonly navigate?: { current?: NavigateFunction };
    readonly wrap?: (plan: ReactNode) => ReactNode;
  },
  onAddressDrawn?: (drawn: boolean) => void
): DrawnSlot {
  const route = at?.route ?? ({ key: KEY, kind: "issue" } as const);
  function Navigation(): null {
    const navigate = useNavigate();
    if (at?.navigate !== undefined) at.navigate.current = navigate;
    return null;
  }
  const drawPlan = (issue: IssueDetails): ReactNode => {
    const plan = (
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
    );
    return at?.wrap?.(plan) ?? plan;
  };
  const draw = (issue: IssueDetails): ReactNode => (
    <MemoryRouter {...(at === undefined ? {} : { initialEntries: [at.path] })}>
      {at?.navigate === undefined ? null : <Navigation />}
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <MarginProvider>{drawPlan(issue)}</MarginProvider>
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const view = render(draw(shown));
  return { ...view, redraw: (issue) => view.rerender(draw(issue)) };
}

test("the body drawn again over the same tasks keeps Steps pressed and the focused row marked", async () => {
  setViewport(1440);
  const held = Promise.withResolvers<never>();
  const blocks = spyOn(api, "getArtifactBlocks").mockReturnValue(held.promise as never);
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  const view = renderSlot(slotClient(), issueRead());
  try {
    const steps = () => view.getByRole("button", { name: "Tasks" });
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

test("Tasks returns to the first address after the reader toggles it and visits another task", async () => {
  setViewport(1440);
  const names = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
  const navigate: { current?: NavigateFunction } = {};
  const path = `/issues/${KEY}/plan`;
  const view = renderSlot(slotClient(), issueRead(), {
    navigate,
    path: `${path}#b-t1`,
    route: { key: KEY, kind: "plan" },
  });
  try {
    await waitFor(() => expect(focusedRow()).toBe(D("t1")));
    await showSteps(view);
    const toggle = view.getByRole("button", { name: /^(Steps|Tasks)$/ });
    expect(toggle).toHaveFocus();
    const follow = navigate.current;
    if (follow === undefined) throw new Error("The Plan router did not mount");
    await act(async () => follow(`${path}#b-t2`));
    await waitFor(() => expect(focusedRow(), "the next address did not open").toBe(D("t2")));
    await act(async () => follow(-1));
    await waitFor(() => expect(focusedRow(), "Back lost the first address").toBe(D("t1")));
    expect(toggle.getAttribute("aria-pressed")).toBe("true");
  } finally {
    view.unmount();
    names.mockRestore();
  }
});

test("a saved Steps address refocuses its historical run on the second Back from the loading Inbox", async () => {
  setViewport(1440);
  const names = spyNames();
  const shell = heldInbox();
  const plan = `/issues/${KEY}/plan`;
  const client = slotClient({
    steps: {
      issue: KEY,
      tasks: [
        {
          document: null,
          needs: null,
          steps: [
            stepRecord({
              id: "retired-run",
              plan_document: { artifact_id: "retired-plan", version: 7 },
              task: "retired",
            }),
          ],
          task: "retired",
        },
      ],
    },
  });
  const view = renderSlot(client, issueRead(), {
    ...shell,
    path: `/issues/${KEY}/steps`,
    route: { key: KEY, kind: "plan" },
  });
  try {
    const follow = shell.navigate.current;
    if (follow === undefined) throw new Error("The Plan router did not mount");
    const main = view.getByRole("main");
    await waitFor(() => expect(main).toHaveAttribute("data-path", plan));
    expect(main).toHaveAttribute("data-navigation", "REPLACE");
    const entry = main.getAttribute("data-entry");
    const otherRuns = view
      .getByText("Other task runs", { exact: true })
      .closest<HTMLDetailsElement>("details[open]");
    if (otherRuns === null) throw new Error("The saved Steps address did not open Other task runs");
    const region = within(otherRuns).getByRole("region", { name: "Task retired" });
    const landing = region.parentElement;
    if (landing === null) throw new Error("The historical run has no focus container");
    const table = within(region).getByRole("table", { name: "Steps of task retired" });
    expect(within(table).getByText("Other plan v7")).toBeVisible();
    const chart = view.getByRole("button", { name: PLAN_WORDS.chart });
    expect(chart).toHaveAttribute("aria-pressed", "true");
    await waitFor(() => expect(landing).toHaveFocus());

    for (const [back, left] of [
      ["first Back", landing],
      ["second Back", chart],
    ] as const) {
      act(() => left.focus());
      expect(left).toHaveFocus();
      await act(async () => follow("/"));
      expect(main).toHaveAttribute("data-path", "/");
      expect(view.getByText("Loading the Inbox")).toBeVisible();
      expect(table).toBeInTheDocument();
      expect(table).not.toBeVisible();
      expect(left).toBeInTheDocument();
      expect(left).not.toBeVisible();
      act(() => left.blur());
      expect(document.body).toHaveFocus();

      const releaseFrames = holdFrames();
      try {
        await act(async () => follow(-1));
        expect(main).toHaveAttribute("data-path", plan);
        expect(main).toHaveAttribute("data-navigation", "POP");
        expect(main.getAttribute("data-entry")).toBe(entry);
        expect(view.queryByText("Loading the Inbox")).toBeNull();
        expect(view.getByRole("button", { name: PLAN_WORDS.chart })).toBe(chart);
        expect(view.getByRole("region", { name: "Task retired" }).parentElement).toBe(landing);
        expect(view.getByRole("table", { name: "Steps of task retired" })).toBe(table);
        expect(document.body).toHaveFocus();
      } finally {
        await releaseFrames();
      }
      await waitFor(() => expect(landing, back).toHaveFocus());
    }
  } finally {
    view.unmount();
    names.mockRestore();
  }
});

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
    onlineManager.setOnline(true);
    blocks.mockRestore();
    names.mockRestore();
  }
});

function failed(asked: PlanRead[], ...reads: PlanRead[]): PlanReads {
  return failedAs(
    asked,
    reads.map((read) => ({ failure: 1, read, retrying: false })),
    false
  );
}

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

async function settled(): Promise<void> {
  await act(async () => {
    await Promise.resolve();
  });
}

async function aFrame(): Promise<void> {
  await act(async () => {
    await nextFrame();
  });
}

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

test("the focus stays in the view while a retried read is out, and goes on to a Retry or the first row", async () => {
  setViewport(1440);
  const root = issue([task("t1"), task("t2", { needs: ["t1"] })]);
  const planRunsAgain = failedAs([], [{ failure: 1, read: "plan", retrying: true }], true);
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
  const inTheView = (view: RenderResult, step: string): void => {
    expect(document.activeElement, `${step}: the focus fell to the page's body`).not.toBe(
      document.body
    );
    expect(
      view.container.contains(document.activeElement),
      `${step}: the focus left the view`
    ).toBe(true);
  };
  const runningAgain = (view: RenderResult, read: PlanRead): void => {
    const retry = retryOf(view, read);
    expect(retry.getAttribute("aria-busy"), `the ${read} read's Retry does not read busy`).toBe(
      "true"
    );
    expect(document.activeElement, `the ${read} read running again moved the focus`).toBe(retry);
  };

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

function retryOf(view: RenderResult, read: PlanRead): HTMLElement {
  const retry = view.container.querySelector<HTMLElement>(
    `[data-plan-unreadable="${read}"] button`
  );
  if (retry === null) throw new Error(`the line saying the ${read} read failed draws no Retry`);
  return retry;
}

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

test("a focus moved onto the view's tree from its Retry stays on the tree", async () => {
  setViewport(1440);
  const view = renderBody(issue([task("t1")]), { reads: failed([], "plan") });
  try {
    const tree = view.container.querySelector<HTMLElement>(
      `[role="tree"][aria-label="${CONTROL_LABELS.tree}"]`
    );
    if (tree === null) throw new Error("the view draws no tree");
    await aFrame();
    act(() => retryOf(view, "plan").focus());
    expect(document.activeElement).toBe(retryOf(view, "plan"));
    act(() => tree.focus({ preventScroll: true }));
    expect(
      document.activeElement,
      "a focus moved from the Retry onto the tree is sent back to the Retry"
    ).toBe(tree);
    expect(
      tree.getAttribute("aria-busy"),
      "the tree of a view whose refused read is not running reads busy"
    ).toBe("false");
  } finally {
    view.unmount();
  }
});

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

test("the view's tree leaving the page with the focus on it gives the focus to the first row", async () => {
  setViewport(1440);
  const root = issue([task("t1"), task("t2", { needs: ["t1"] })]);
  const view = renderBody(root, { reads: failed([], "plan") });
  try {
    const tree = view.container.querySelector<HTMLElement>(
      `[role="tree"][aria-label="${CONTROL_LABELS.tree}"]`
    );
    if (tree === null) throw new Error("the view draws no tree");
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
    expect(
      [...(lines[0]?.querySelectorAll("a") ?? [])].map((link) => [
        link.textContent,
        link.getAttribute("href"),
      ])
    ).toEqual([
      ["Task t4", `/issues/${KEY}/artifacts/${PLAN}#b-t4`],
      ["Task t5", `/issues/${KEY}/artifacts/${PLAN}#b-t5`],
    ]);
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

test("a task stands just above the first task that needs it, not at the top", () => {
  setViewport(1440);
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

test("the written order reads the cached blocks and sends no blocks read of its own", async () => {
  setViewport(1440);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: 0 } } });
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

test("a need the tree has not named draws no empty need and no '· needs' with nothing after it", () => {
  setViewport(1440);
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
            document: null,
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
    const enter = treeEnterKey({ entry: { armed: true }, moveTo: () => {}, rows: () => [] }).id;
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
      { document: null, needs: null, steps: [running("default-run", "default")], task: "default" },
      { document: null, needs: null, steps: [running("spike-run", "spike")], task: "spike" },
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
        document: null,
        needs: null,
        steps: [stepRecord({ ended_at: null, id: "default-run", result: "", started_at: started })],
        task: "default",
      },
      {
        document: null,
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
            document: null,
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
