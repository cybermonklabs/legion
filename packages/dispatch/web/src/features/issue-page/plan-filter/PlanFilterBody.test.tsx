import { afterEach, beforeAll, expect, setSystemTime, spyOn, test } from "bun:test";
import type { Artifact, ArtifactBlock, IssueDetails, IssueSteps } from "@legion/contracts";
import type { IssueTimeline, MilestoneRead } from "@legion/contracts/dispatch-api-v2";
import { SegmentedControl } from "@legion/design/ui";
import { onlineManager, QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, type RenderResult, render, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, type RefObject, Suspense } from "react";
import { MemoryRouter, useLocation } from "react-router-dom";
import { displayTree } from "../../../__tests__/display-trees";
import { onFakeClock, tick } from "../../../__tests__/fake-clock";
import { nextFrame } from "../../../__tests__/frames";
import { ApiError, api } from "../../../api/client";
import { lostConnectionReads } from "../../../api/event-refresh";
import {
  artifactBlocksQuery,
  issueAsksQuery,
  issueCoverageQuery,
  issueMilestonesQuery,
  issueResultsQuery,
  issueStepsQuery,
  issueTimelineQuery,
  whoAmIQuery,
} from "../../../api/queries";
import { refreshQueries } from "../../../api/query-refresh";
import { KeymapProvider } from "../../../components/KeymapProvider";
import { abortOnReaderAct } from "../../../components/reader-acts";
import { useKeymapScope } from "../../../hooks/keymap";
import { focusPageMain } from "../../../lib/roving";
import { pageFocusedRow } from "../../../theme/classes";
import { issueDecisionsQuery } from "../../doc/spec-marks";
import { MarginProvider } from "../../margin/margin-context";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import type { IssueRoute } from "../../refs/page-routes";
import { type PublishedReferences, ReferenceNamesProvider } from "../../refs/reference-names";
import { stepRecord } from "../../steps/step-record-fixture";
import { artifact, issueDetails } from "../decisions-filter/decisions-fixtures";
import { conversationPath } from "../decisions-filter/decisions-parts";
import { firstLineOf } from "../first-line";
import { FocusedNodeProvider, useFocusedNode } from "../focused-node";
import type { IssueTreeReads, NodeChip, ParentLine, TreeNode } from "../issue-tree";
import { NoTooltips } from "../NoTooltips";
import {
  ANSWER_LINES,
  BLOCK_ATTRIBUTE_LABELS,
  CONTROL_LABELS,
  EMPTY_STATE_LINES,
  NODE_TYPE_NAMES,
  type NodeType,
  nodeFactLabel,
  PLAN_WORDS,
  PRESET_NAMES,
  STATE_LINES,
} from "../page-words";
import { blockReads, Publisher, publishedChips, publishedNames } from "../projection-fixture";
import { ProvidersSlot } from "../slots/providers";
import { ViewStage } from "../slots/stage";
import { ViewPlanSlot } from "../slots/view-plan";
import { blockNodeId } from "../statement-rules";
import { treeContext } from "../target-naming";
import {
  childIssue,
  outsideWrite,
  pullRequest,
  timelineDocument,
  timelineRead,
  timelineRun,
  timelineTask,
} from "../timeline/timeline-fixture";
import { OUTSIDE_WORDS } from "../timeline/timeline-outside";
import { TIMELINE_WORDS } from "../timeline/timeline-words";
import { NO_FAILED_READS } from "../tree-read-state";
import { useIssueKeymap } from "../useIssueKeymap";
import { axisFor, axisTicksFor } from "./GanttChart";
import { type GanttTick, wallClock } from "./gantt-time";
import { PlanFilterBody, type PlanRead, type PlanReads } from "./PlanFilterBody";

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

function IssueKeys(): ReactNode {
  useIssueKeymap(KEY);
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

interface BodyGiven {
  readonly filtered?: boolean;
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
    keys = false,
    milestones = [],
    plan,
    published,
    reads = ANSWERED,
    reveal,
    sizes,
    timeline = timelineRead(),
    wrap,
    written,
    ...beside
  }: BodyGiven & {
    addressActs?: RefObject<AbortController | undefined>;
    client?: QueryClient;
    container?: HTMLElement;
    keys?: boolean;
    milestones?: readonly MilestoneRead[] | null;
    plan?: readonly TreeNode[];
    published?: PublishedReferences;
    reads?: PlanReads;
    reveal?: readonly TreeNode[];
    sizes?: Readonly<Record<string, number>>;
    timeline?: IssueTimeline;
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
  client.setQueryData(issueTimelineQuery(KEY).queryKey, timeline);
  if (milestones !== null) client.setQueryData(issueMilestonesQuery(KEY).queryKey, [...milestones]);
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
    { filtered = false }: BodyGiven
  ): ReactNode => (
    <ReferenceNamesProvider>
      <MemoryRouter>
        <QueryClientProvider client={client}>
          <KeymapProvider>
            <MarginProvider>
              <FocusedNodeProvider>
                <IssueScope />
                {keys ? <IssueKeys /> : null}
                <Place />
                <Publisher published={names} />
                <ViewStage {...(addressActs === undefined ? {} : { acts: addressActs })}>
                  <PlanFilterBody
                    {...(addressActs === undefined ? {} : { addressActs })}
                    artifacts={artifacts}
                    context={new Set()}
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
    container === undefined ? { wrapper: NoTooltips } : { container, wrapper: NoTooltips }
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

function timelineRows(container: HTMLElement): (string | null)[] {
  return [...container.querySelectorAll("[data-timeline-task]")].map((row) =>
    row.getAttribute("data-timeline-task")
  );
}

function focusedTimelineRow(): string | null {
  return document.activeElement?.getAttribute("data-timeline-task") ?? null;
}

const RUNS_CARD = '[data-testid="plan-runs"]';

/** Whether a task's card of steps and runs is open, or undefined when the view draws none. */
function runsOpen(container: HTMLElement, task: string): boolean | undefined {
  const card = container.querySelector(`${RUNS_CARD}[data-plan-task="${task}"]`);
  return card === null ? undefined : cardOpen(card);
}

function cardOpen(card: Element): boolean {
  return card.querySelector("button[aria-expanded]")?.getAttribute("aria-expanded") === "true";
}

function openRunsCard(inside: Element | null | undefined): Element | undefined {
  const card = inside?.closest(RUNS_CARD);
  return card !== null && card !== undefined && cardOpen(card) ? card : undefined;
}

function anyRunsOpen(container: HTMLElement): boolean {
  return [...container.querySelectorAll(RUNS_CARD)].some(cardOpen);
}

const WRITTEN = ["t1", "t2", "t3"] as const;

const TIMELINE = timelineRead([
  timelineTask("t1", { estimate_minutes: 30 }),
  timelineTask("t3", { estimate_minutes: 30, needs: ["t1"] }),
  timelineTask("t2", { estimate_minutes: 30, needs: ["t3"] }),
]);

const TWO_TASKS = timelineRead([timelineTask("t1"), timelineTask("t2", { needs: ["t1"] })]);

const MINUTE = 60_000;

/** Every task of the three-task plans below holds a size of 30 minutes. */
const HALF_HOURS = { t1: 30, t2: 30, t3: 30 } as const;

test("the plan opens on the timeline in the order of its steps, and under Tasks its steps stand after every step they need", async () => {
  setViewport(1440);
  const whole = issue([
    task("t3", { needs: ["t1"], parentLine: serves("r2", "The outline draws one body") }),
    task("t1", { parentLine: serves("r1", "The page draws the conversation") }),
    task("t2", { needs: ["t3"], parentLine: serves("r1", "The page draws the conversation") }),
  ]);
  const written = ["t2", "t1", "t3"].map((key) => TIMELINE.tasks.find((one) => one.key === key));
  const view = renderBody(whole, {
    sizes: HALF_HOURS,
    timeline: { ...TIMELINE, tasks: written.filter((one) => one !== undefined) },
  });
  try {
    expect(view.container.querySelectorAll("[data-timeline]")).toHaveLength(1);
    expect(view.getByRole("button", { name: PLAN_WORDS.chart }).getAttribute("aria-pressed")).toBe(
      "true"
    );
    expect(view.getByRole("button", { name: "Tasks" }).getAttribute("aria-pressed")).toBe("false");
    expect(timelineRows(view.container)).toEqual(["t1", "t3", "t2"]);
    await showSteps(view);
    expect(view.container.querySelectorAll("[data-timeline]")).toHaveLength(0);
    expect(rowIds(view.container)).toEqual([D("t1"), D("t3"), D("t2")]);
    expect(rowOf(view, "t3").querySelector("[data-node-words]")?.textContent).toStartWith(
      "Task t3"
    );
  } finally {
    view.unmount();
  }
  const long = (blockId: string): string =>
    `Task ${blockId} ${"carries its one sentence on ".repeat(5)}to its end`;
  const cutLine = (blockId: string): string => {
    const first = firstLineOf(long(blockId));
    expect(first.cut).toBe(true);
    return `${first.line}…`;
  };
  const cutView = renderBody(
    issue([
      task("t1"),
      { ...task("t2", { needs: ["t3"] }), text: long("t2") },
      task("t3", { needs: ["t2"] }),
    ])
  );
  try {
    await showSteps(cutView);
    expect(
      [...cutView.container.querySelectorAll("[data-plan-cycle] a")].map((one) => one.textContent)
    ).toEqual([cutLine("t2"), "Task t3"]);
  } finally {
    cutView.unmount();
  }
});

test("a words filter draws on the timeline the rows of the view's tasks alone", () => {
  setViewport(1440);
  const whole = issue([task("t1"), task("t3", { needs: ["t1"] }), task("t2", { needs: ["t3"] })]);
  const view = renderBody(
    { ...whole, children: whole.children.filter((one) => one.id === D("t2")), held: 1 },
    {
      filtered: true,
      plan: whole.children,
      sizes: HALF_HOURS,
      timeline: timelineRead([
        ...TIMELINE.tasks,
        timelineTask("x", { estimate_minutes: null, in_plan: false, label: "Other" }),
      ]),
    }
  );
  try {
    expect(timelineRows(view.container)).toEqual(["t2"]);
  } finally {
    view.unmount();
  }
});

test("Chart or Tasks is the package's SegmentedControl, named Plan, in the page's colours", () => {
  setViewport(1440);
  const probe = render(
    <SegmentedControl
      label="Probe"
      onChange={() => {}}
      parts={[
        { label: "Chart", value: "chart" },
        { label: "Tasks", value: "steps" },
      ]}
      size="page"
      value="chart"
    />
  );
  const look = [probe.getByRole("group"), ...probe.getAllByRole("button")].map(
    (part) => part.className
  );
  probe.unmount();
  const view = renderBody(issue([task("t1", { parentLine: serves("r1", "The page draws") })]));
  try {
    const plan = view.getByRole("group", { name: PRESET_NAMES.plan });
    expect(
      [plan, ...within(plan).getAllByRole("button")].map((part) => part.className),
      "the switch and its two parts draw as the package's SegmentedControl"
    ).toEqual(look);
    expect(
      [plan, ...within(plan).getAllByRole("button")].map((part) => part.dataset.palette),
      "the switch and its two parts draw in the page's palette"
    ).toEqual(["page", "page", "page"]);
  } finally {
    view.unmount();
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
    await showSteps(view);
    await waitFor(() =>
      expect(
        [...view.container.querySelectorAll("[data-plan-cycle] a")].map((one) => one.textContent)
      ).toEqual(["Draw the rows first", "Task t3"])
    );
  } finally {
    view.unmount();
  }
});

test("a plan task's row puts its task in Details by a key or a press, Enter shuts and opens its details with a link to its text, and a row out of the plan does neither", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const second = task("t2", { needs: ["t1"] });
  const view = renderBody(issue([task("t1"), second]), {
    timeline: timelineRead([
      timelineTask("t1", { outputs: [pullRequest(4)] }),
      timelineTask("t2", { needs: ["t1"] }),
      timelineTask("x", { estimate_minutes: null, in_plan: false, label: "Other work" }),
    ]),
    written: ["t1", "t2"],
  });
  try {
    const place = view.container.querySelector("[data-place]");
    const facts = () => [place?.getAttribute("data-focused"), place?.getAttribute("data-path")];
    const row = (key: string): HTMLElement => {
      const drawn = view.container.querySelector<HTMLElement>(`[data-timeline-task="${key}"]`);
      if (drawn === null) throw new Error(`the timeline draws no row for ${key}`);
      return drawn;
    };
    const start = place?.getAttribute("data-path");
    act(() => row("t1").focus());
    expect(facts()).toEqual([D("t1"), start]);
    await user.keyboard("j");
    expect([focusedTimelineRow(), ...facts()]).toEqual(["t2", D("t2"), start]);
    const opened = (key: string) => row(key).querySelector("[data-timeline-open]") !== null;
    expect(opened("t2")).toBe(true);
    await user.keyboard("{Enter}");
    expect([opened("t2"), ...facts()]).toEqual([false, D("t2"), start]);
    await user.keyboard("{Enter}");
    expect([opened("t2"), ...facts()]).toEqual([true, D("t2"), start]);
    expect(row("t2").querySelector("[data-timeline-text]")?.getAttribute("href")).toBe(
      conversationPath(second)
    );
    await user.click(row("x"));
    expect([focusedTimelineRow(), ...facts()]).toEqual(["x", "", start]);
    await user.keyboard("{Enter}");
    expect([opened("x"), ...facts()]).toEqual([false, "", start]);
    act(() => row("t1").querySelector<HTMLElement>("a[href]")?.focus());
    expect(facts()).toEqual([D("t1"), start]);
    await user.click(row("x"));
    expect(facts()[0]).toBe("");
    await user.click(row("t1"));
    expect([focusedTimelineRow(), ...facts()]).toEqual(["t1", D("t1"), start]);
  } finally {
    view.unmount();
  }
});

test("each row of the Plan chart carries the marks the page's row readers use, so t then p lands on the chart's first row, a milestone too, and a plan task's row names its node", async () => {
  setViewport(1440);
  const user = userEvent.setup();
  const part: Partial<MilestoneRead> = {
    done_at: null,
    due_date: null,
    due_date_by: null,
    due_date_set_at: null,
    id: "m1",
    missing_tasks: [],
    name: "First part",
    order: 0,
    tasks: ["t2"],
    updated_at: "2026-11-24T12:00:00.000Z",
    updated_by: { id: "architect", kind: "session" },
  };
  const view = renderBody(issue([task("t1"), task("t2", { needs: ["t1"] })]), {
    keys: true,
    milestones: [part as MilestoneRead],
    timeline: timelineRead([
      timelineTask("t1"),
      timelineTask("t2", { needs: ["t1"] }),
      timelineTask("x", { estimate_minutes: null, in_plan: false, label: "Other work" }),
    ]),
    written: ["t1", "t2"],
  });
  try {
    const marks = (key: string) => {
      const row = view.container.querySelector(`[data-timeline-task="${key}"]`);
      return [
        row?.hasAttribute("data-node-row"),
        row?.getAttribute("data-node-id"),
        row?.getAttribute("data-node-type"),
      ];
    };
    await waitFor(() => expect(marks("t1")).toEqual([true, D("t1"), "plan_task"]));
    expect(marks("x")).toEqual([true, "x", null]);
    const first = timelineRows(view.container)[0] ?? "";
    expect(first).toStartWith("milestone:");
    expect(marks(first)).toEqual([true, first, null]);
    await user.keyboard("tp");
    await waitFor(() => expect(focusedTimelineRow()).toBe(first));
    await user.keyboard("{ArrowDown}");
    await waitFor(() => expect(focusedTimelineRow()).not.toBe(first));
    const moved = focusedTimelineRow() ?? "";
    expect(document.activeElement?.getAttribute("data-node-id")).toBe(
      view.container.querySelector(`[data-timeline-task="${moved}"]`)?.getAttribute("data-node-id")
    );
  } finally {
    view.unmount();
  }
});

test("a row of the timeline under the empty line puts the issue's own facts back in Details", async () => {
  setViewport(1440);
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  const outOfPlan = timelineTask("default", {
    estimate_minutes: null,
    in_plan: false,
    label: "Run",
    runs: [timelineRun("implement", -1, null)],
  });
  const view = renderBody(issue([task("t1")]), {
    client,
    timeline: timelineRead([timelineTask("t1"), outOfPlan]),
    written: ["t1"],
  });
  try {
    const focused = () =>
      view.container.querySelector("[data-place]")?.getAttribute("data-focused");
    const row = (key: string) =>
      view.container.querySelector<HTMLElement>(`[data-timeline-task="${key}"]`);
    act(() => row("t1")?.focus());
    expect(focused()).toBe(D("t1"));
    act(() => client.setQueryData(issueTimelineQuery(KEY).queryKey, timelineRead([outOfPlan])));
    view.redraw(issue([]), ANSWERED);
    await waitFor(() => expect(view.container.textContent).toContain(EMPTY_STATE_LINES.plan));
    act(() => row("default")?.focus());
    expect(focused()).toBe("");
  } finally {
    view.unmount();
  }
});

const OWN_SPEC = { ...timelineDocument("spec.md", -3), ref: `dispatch://${KEY}/spec` };

test.each([
  {
    charts: false,
    children: [],
    label: "only the issue's own spec and plan",
    outputs: [OWN_SPEC, timelineDocument(PLAN, -2)],
  },
  {
    charts: true,
    children: [],
    label: "a document beside them",
    outputs: [OWN_SPEC, timelineDocument("notes-md", -1)],
  },
  {
    charts: true,
    children: [childIssue("CORE-2", "in_progress")],
    label: "a child issue beside them",
    outputs: [OWN_SPEC, timelineDocument(PLAN, -2)],
  },
])(
  "an empty plan whose timeline holds $label draws a chart under the empty line: $charts",
  async ({ charts, children, outputs }) => {
    setViewport(1440);
    const read = timelineRead([], { child_issues: [...children], outputs: [...outputs] });
    const view = renderBody(issue([]), { timeline: read });
    try {
      await waitFor(() => expect(view.container.textContent).toContain(EMPTY_STATE_LINES.plan));
      expect(view.container.querySelector("section[data-timeline]") !== null).toBe(charts);
    } finally {
      view.unmount();
    }
  }
);

test("an address naming a step puts the focus on its row of the timeline", async () => {
  setViewport(1440);
  const named = task("t2", { needs: ["t1"] });
  const root = issue([task("t1"), named]);
  const view = renderBody(root, { reveal: [root, named], timeline: TIMELINE, written: WRITTEN });
  try {
    await waitFor(() => expect(focusedTimelineRow()).toBe("t2"));
  } finally {
    view.unmount();
  }
});

test("the timeline drawn again after the shell's fallback lands the address's step again", async () => {
  setViewport(1440);
  const named = task("t2", { needs: ["t1"] });
  const root = issue([task("t1"), named]);
  const code = Promise.withResolvers<void>();
  const held: { loading?: Promise<void> } = {};
  const Hold = (): null => {
    if (held.loading !== undefined) throw held.loading;
    return null;
  };
  const view = renderBody(root, {
    reveal: [root, named],
    timeline: TIMELINE,
    written: WRITTEN,
    wrap: (drawn) => (
      <Suspense fallback={<p>A page is loading</p>}>
        <Hold />
        {drawn}
      </Suspense>
    ),
  });
  try {
    await waitFor(() => expect(focusedTimelineRow()).toBe("t2"));

    held.loading = code.promise;
    await act(async () => {
      view.redraw(root, ANSWERED);
    });
    expect(
      view.queryByText("A page is loading"),
      "the page was taken away instead of hidden under the fallback"
    ).not.toBeNull();
    // The browser drops the focus of an element it no longer draws.
    act(() => (document.activeElement as HTMLElement | null)?.blur());

    held.loading = undefined;
    await act(async () => {
      code.resolve();
      view.redraw(root, ANSWERED);
    });
    await waitFor(
      () => expect(focusedTimelineRow(), "the timeline drawn again landed on no step").toBe("t2"),
      { timeout: 5_000 }
    );
  } finally {
    view.unmount();
  }
});

test("an address opened before the reads answer lands on its step once they answer", async () => {
  setViewport(1440);
  const named = task("t2", { needs: ["t1"] });
  const root = issue([task("t1"), named]);
  const opened = renderBody(root, {
    reads: { state: "waiting" },
    reveal: [root, named],
    timeline: TIMELINE,
    written: WRITTEN,
  });
  try {
    opened.redraw(root, ANSWERED);
    await settled();
    await aFrame();
    expect(
      focusedTimelineRow(),
      "an address opened before the reads answer lands on its step once they answer"
    ).toBe("t2");
  } finally {
    opened.unmount();
  }
  const asked: PlanRead[] = [];
  const refused = renderBody(root, {
    reads: failed(asked, "plan"),
    reveal: [root, named],
    timeline: TIMELINE,
    written: WRITTEN,
  });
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
      focusedTimelineRow(),
      "an address under a refused read lands on its step once a Retry has it answer"
    ).toBe("t2");
  } finally {
    refused.unmount();
  }
});

test("a Plan address whose timeline row arrives after the reader's act and a live loss leaves focus on the body", async () => {
  setViewport(1440);
  const named = task("t2", { needs: ["t1"] });
  const root = issue([task("t1"), named]);
  const acts = abortOnReaderAct();
  const view = renderBody(root, {
    addressActs: { current: acts },
    reads: { state: "waiting" },
    reveal: [root, named],
    timeline: TIMELINE,
    written: WRITTEN,
  });
  const control = document.createElement("button");
  document.body.append(control);
  try {
    expect(timelineRows(view.container)).toEqual([]);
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
    expect(timelineRows(view.container)).toEqual(["t1", "t2", "t3"]);
    expect(document.activeElement).toBe(document.body);
  } finally {
    view.unmount();
    acts.abort();
    control.remove();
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
  const view = renderBody(root, { reveal: [root, named], timeline: TIMELINE, written: WRITTEN });
  try {
    await waitFor(() => expect(focusedTimelineRow()).toBe("t1"));
    await showSteps(view);
    expect(document.activeElement).toBe(view.getByRole("button", { name: "Tasks" }));
    expect(view.container.querySelectorAll("[data-timeline]")).toHaveLength(0);
    expect(view.getByRole("button", { name: "Tasks" }).getAttribute("aria-pressed")).toBe("true");
    expect(rowIds(view.container)).toEqual([D("t1"), D("t3"), D("t2")]);
    const step = rowOf(view, "t3");
    expect(step.textContent).toContain("Task t1");
    const line = step.querySelector("[data-node-parent-line]");
    expect(line?.getAttribute("data-parent-id")).toBe(blockNodeId(SPEC, "r2"));
    expect(line?.textContent).toContain("The outline draws one body");
    expect(view.container.querySelectorAll('[role="tree"]')).toHaveLength(1);
    await userEvent.click(view.getByRole("button", { name: PLAN_WORDS.chart }));
    expect(view.container.querySelectorAll("[data-timeline]")).toHaveLength(1);
    expect(document.activeElement).toBe(view.getByRole("button", { name: PLAN_WORDS.chart }));
  } finally {
    view.unmount();
  }
});

function alsoUnder(statement: ParentLine): NodeChip {
  return treeContext(planReads([statement])).chipOf(statement.reference ?? "");
}

test("under Tasks a step names the statement it serves and, as Also under, every other one by its projected line", async () => {
  setViewport(1440);
  const view = renderBody(
    issue([
      {
        ...task("t1", {
          parentLine: serves("r1", "**Stand** the page up first.\n\nThen the rest."),
        }),
        alsoUnder: [
          alsoUnder(serves("r2", "1\\. Number the steps.")),
          alsoUnder(serves("r3", "Same words")),
          alsoUnder(serves("r4", "Same words")),
        ],
      },
    ])
  );
  try {
    await showSteps(view);
    const row = rowOf(view, "t1");
    const line = row.querySelector("[data-node-parent-line]");
    expect([line?.getAttribute("data-parent-id"), line?.querySelector("a")?.textContent]).toEqual([
      blockNodeId(SPEC, "r1"),
      "Stand the page up first.",
    ]);
    await waitFor(() =>
      expect(
        [...row.querySelectorAll("[data-node-chip]")]
          .filter((chip) => chip.textContent?.startsWith(CONTROL_LABELS.also_under))
          .map((chip) => [chip.textContent, chip.querySelector("a")?.getAttribute("href")])
      ).toEqual([
        [`${CONTROL_LABELS.also_under} 1. Number the steps.`, `/issues/${KEY}/spec#b-r2`],
        [`${CONTROL_LABELS.also_under} Same words`, `/issues/${KEY}/spec#b-r3`],
        [`${CONTROL_LABELS.also_under} Same words`, `/issues/${KEY}/spec#b-r4`],
      ])
    );
  } finally {
    view.unmount();
  }
});

test("under Tasks a step that serves statements with no worded block names each by its kind word", async () => {
  setViewport(1440);
  const view = renderBody(
    issue([
      { ...task("t1", { parentLine: serves("r1", "") }), alsoUnder: [alsoUnder(serves("r2", ""))] },
    ])
  );
  try {
    await showSteps(view);
    const row = rowOf(view, "t1");
    await waitFor(() =>
      expect(
        [
          row.querySelector("[data-node-parent-line] a"),
          row.querySelector("[data-node-trail] [data-node-chip] a"),
        ].map((link) => [link?.textContent, link?.getAttribute("href")])
      ).toEqual([
        [NODE_TYPE_NAMES.requirement, `/issues/${KEY}/spec#b-r1`],
        [NODE_TYPE_NAMES.requirement, `/issues/${KEY}/spec#b-r2`],
      ])
    );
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
  timeline = timelineRead(),
}: {
  planBlocks?: readonly ArtifactBlock[];
  planHeld?: boolean;
  specHeld?: boolean;
  steps?: IssueSteps | null;
  timeline?: IssueTimeline;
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
  client.setQueryData(issueTimelineQuery(KEY).queryKey, timeline);
  client.setQueryData(issueMilestonesQuery(KEY).queryKey, []);
  return client;
}

type DrawnSlot = RenderResult & { readonly redraw: (issue: IssueDetails) => void };

function renderSlot(
  client: QueryClient,
  shown: IssueDetails,
  at?: {
    readonly acts?: RefObject<AbortController | undefined>;
    readonly path: string;
    readonly route: IssueRoute;
    readonly state?: unknown;
  },
  onAddressDrawn?: (drawn: boolean) => void
): DrawnSlot {
  const route = at?.route ?? ({ key: KEY, kind: "issue" } as const);
  const entry =
    at === undefined
      ? undefined
      : at.state === undefined
        ? at.path
        : { pathname: at.path, state: at.state };
  const draw = (issue: IssueDetails): ReactNode => (
    <MemoryRouter {...(entry === undefined ? {} : { initialEntries: [entry] })}>
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <MarginProvider>
            <ProvidersSlot issue={issue} route={route}>
              <IssueScope />
              <ViewStage>
                <ViewPlanSlot
                  {...(at?.acts === undefined ? {} : { acts: at.acts })}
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
  const view = renderBody(root, { reads: { state: "waiting" }, timeline: TWO_TASKS });
  try {
    const drawn = () => ({
      charts: view.container.querySelectorAll("[data-timeline]").length,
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
    expect(timelineRows(view.container)).toEqual(["t1", "t2"]);
    expect(view.container.querySelectorAll("[data-plan-switch]")).toHaveLength(1);
    expect(focusedTimelineRow(), "Enter on Retry does not leave the focus on the first row").toBe(
      "t1"
    );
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
    steps: (view: DrawnBody, asked: readonly PlanRead[]) => Promise<void>,
    timeline = TWO_TASKS
  ): Promise<void> => {
    const asked: PlanRead[] = [];
    const view = renderBody(root, { reads: failed(asked, ...reads), timeline });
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
      focusedTimelineRow(),
      "the read Retry asked again answered leaves the focus off the first row"
    ).toBe("t1");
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
  await from(
    ["plan"],
    "plan",
    async (view) => {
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
      expect(
        tree?.getAttribute("aria-busy"),
        "the tree of a view whose reads answered is busy"
      ).toBe("false");
    },
    timelineRead()
  );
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
      focusedTimelineRow(),
      "the read the page asked again answered leaves the focus off the first row"
    ).toBe("t1");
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
  const view = renderBody(root, { reads: failed([], "plan"), timeline: TWO_TASKS });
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
      focusedTimelineRow(),
      "the view's tree leaving the page with the focus on it leaves the focus off the first row"
    ).toBe("t1");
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

test("tasks that need each other are one line at their place, and rows at that place as steps", async () => {
  setViewport(1440);
  const root = issue([
    task("t6", { needs: ["t5"] }),
    task("t4", { needs: ["t5", "t1"] }),
    task("t5", { needs: ["t4"] }),
    task("t1", { parentLine: serves("r1", "The page draws the conversation") }),
  ]);
  const view = renderBody(root, { sizes: { t1: 30, t4: 30, t5: 30, t6: 30 } });
  try {
    await showSteps(view);
    expect(rowIds(view.container)).toEqual([D("t1"), D("t4"), D("t5"), D("t6")]);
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
  } finally {
    view.unmount();
  }
});

test("a plan whose every task is in a cycle draws the line, and its tasks as steps", async () => {
  setViewport(1440);
  const view = renderBody(issue([task("t1", { needs: ["t2"] }), task("t2", { needs: ["t1"] })]));
  try {
    expect(view.container.querySelectorAll("[data-plan-switch]")).toHaveLength(1);
    expect(view.container.textContent).not.toContain(EMPTY_STATE_LINES.plan);
    await showSteps(view);
    expect(view.container.querySelectorAll("[data-plan-cycle]")).toHaveLength(1);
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
    expect(view.container.querySelectorAll("[data-timeline]")).toHaveLength(0);
    expect(view.container.querySelectorAll("[data-plan-cycle]")).toHaveLength(0);
    expect(view.container.textContent).toContain(EMPTY_STATE_LINES.plan);
  } finally {
    view.unmount();
  }
  const held = renderBody(issue([]), { reads: { state: "waiting" } });
  try {
    expect(held.container.querySelectorAll("[data-plan-switch]")).toHaveLength(0);
    expect(held.container.querySelectorAll("[data-timeline]")).toHaveLength(0);
    expect(held.container.querySelector("[data-plan-body]")?.textContent).toBe("");
  } finally {
    held.unmount();
  }
});

test("a task whose needs names a task the plan does not hold keeps the plan's own order", async () => {
  setViewport(1440);
  const view = renderBody(
    issue([
      task("t2", { needs: ["t9"], parentLine: serves("r1", "The page draws the conversation") }),
      task("t1"),
    ]),
    { sizes: { t1: 30, t2: 30 } }
  );
  try {
    await showSteps(view);
    expect(rowIds(view.container)).toEqual([D("t2"), D("t1")]);
    expect(view.container.querySelectorAll("[data-plan-cycle]")).toHaveLength(0);
  } finally {
    view.unmount();
  }
});

test("a task stands just above the first task that needs it, not at the top", async () => {
  setViewport(1440);
  const view = renderBody(
    issue([task("t3", { needs: ["t1"] }), task("t1"), task("t2"), task("t1")]),
    { sizes: HALF_HOURS, written: ["t1", "t2", "t3"] }
  );
  try {
    await showSteps(view);
    expect(rowIds(view.container)).toEqual([D("t2"), D("t1"), D("t3")]);
  } finally {
    view.unmount();
  }
});

test("the written order reads the cached blocks and sends no blocks read of its own", async () => {
  setViewport(1440);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: 0 } } });
  client.setQueryDefaults(issueTimelineQuery(KEY).queryKey, {
    staleTime: Number.POSITIVE_INFINITY,
  });
  const read = spyOn(api, "getArtifactBlocks").mockResolvedValue([]);
  const view = renderBody(issue([task("t3", { needs: ["t1"] }), task("t1"), task("t2")]), {
    client,
    written: ["t1", "t2", "t3"],
  });
  try {
    await showSteps(view);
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
    await showSteps(view);
    const cycles = [...view.container.querySelectorAll("[data-plan-cycle]")];
    expect(cycles).toHaveLength(1);
    expect([...(cycles[0]?.querySelectorAll("a") ?? [])].map((link) => link.textContent)).toEqual([
      kind,
      "Task t4",
    ]);
    expect(rowOf(view, "t2").textContent).toContain(kind);
    expect(rowOf(view, "t2").querySelector("[data-node-chip] [data-chip-name]")?.textContent).toBe(
      kind
    );
    for (const id of ["t1", "t3"]) expect(view.container.textContent).not.toContain(D(id));
  } finally {
    view.unmount();
  }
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

/** The page's names read, answered with no name, which every case through the slot sends. */
function spyNames() {
  return spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] } as never);
}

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
    await waitFor(() => expect(view.container.querySelector("[data-plan-switch]")).not.toBeNull());
    await showSteps(view);
    expect(
      ids.map((id) => {
        act(() => rowOf(view, id).focus());
        return stepFactsOf(rowOf(view, id));
      })
    ).toEqual(
      ["45m", "2h", "1h30m", ...Array<string>(3).fill(PLAN_WORDS.no_estimate)].map((words) => [
        [nodeFactLabel("size"), words],
      ])
    );
  } finally {
    view.unmount();
    blocks.mockRestore();
    names.mockRestore();
  }
});

// With both documents' blocks answered and the steps read out, the view draws no row - no task
// drawn as one Legion never ran before Legion's runs are in - and its tree reads busy.
test("with the blocks answered and the steps read out, the timeline draws its rows and waits for nothing", async () => {
  setViewport(1440);
  const listSteps = spyOn(api, "listSteps").mockReturnValue(new Promise<never>(() => {}));
  const names = spyNames();
  const view = renderSlot(slotClient({ steps: null, timeline: TWO_TASKS }), issueRead());
  try {
    await waitFor(() => expect(listSteps).toHaveBeenCalledTimes(1));
    await waitFor(() => expect(timelineRows(view.container)).toEqual(["t1", "t2"]));
    expect(planBody(view)?.getAttribute("aria-busy")).toBeNull();
    expect(view.container.textContent).not.toContain(ANSWER_LINES.steps_loading);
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

test("a refused steps read draws no line over the timeline, and under Tasks draws its own line, whose Retry asks the steps read alone again", async () => {
  setViewport(1440);
  const again = Promise.withResolvers<IssueSteps>();
  let stepsReads = 0;
  const listSteps = spyOn(api, "listSteps").mockImplementation((() => {
    stepsReads += 1;
    return stepsReads === 1 ? Promise.reject(new Error("refused")) : again.promise;
  }) as never);
  const blocks = spyOn(api, "getArtifactBlocks").mockResolvedValue([]);
  const names = spyNames();
  const view = renderSlot(slotClient({ steps: null, timeline: TWO_TASKS }), issueRead());
  try {
    await waitFor(() => expect(listSteps).toHaveBeenCalledTimes(1));
    await waitFor(() => expect(timelineRows(view.container)).toEqual(["t1", "t2"]));
    await settled();
    expect(
      view.container.querySelector("[data-plan-unreadable]"),
      "the timeline says the steps read it does not draw from was refused"
    ).toBeNull();
    await showSteps(view);
    const line = await waitFor(() => {
      const found = view.container.querySelector('[data-plan-unreadable="steps"]');
      if (found === null) throw new Error("the Tasks side says nothing of the refused steps read");
      return found;
    });
    expect([line.querySelector("p")?.textContent, retryOf(view, "steps").textContent]).toEqual([
      STATE_LINES.steps_unreadable,
      CONTROL_LABELS.retry,
    ]);
    expect(view.container.querySelectorAll("[data-plan-unreadable]")).toHaveLength(1);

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
    expect(view.container.contains(document.activeElement), "the focus left the view").toBe(true);
  } finally {
    view.unmount();
    listSteps.mockRestore();
    blocks.mockRestore();
    names.mockRestore();
  }
});

function planBody(view: RenderResult): Element | null {
  return view.container.querySelector("[data-plan-body]");
}

function runsDrawn(view: RenderResult): number {
  return view.container.querySelectorAll("[data-plan-actual], [data-plan-task]").length;
}

test.each(["tasks"] as const)(
  "after the connection is lost, the Plan view's %s keeps its rows, its switch and the focused row while Legion's runs are read again, says that they load, and draws nothing of the runs read before",
  async (shown) => {
    setViewport(1440);
    const again = Promise.withResolvers<IssueSteps>();
    const listSteps = spyOn(api, "listSteps").mockReturnValue(again.promise);
    const blocks = spyOn(api, "getArtifactBlocks").mockResolvedValue([]);
    const names = spyNames();
    const client = slotClient({ steps: runningSteps() });
    const view = renderSlot(client, issueRead());
    try {
      await settled();
      if (shown === "tasks") await showSteps(view);
      const rows = rowIds(view.container);
      expect(runsDrawn(view)).toBeGreaterThan(0);
      act(() => rowOf(view, "t2").focus());
      expect(focusedRow()).toBe(D("t2"));

      act(() => refreshQueries(client, lostConnectionReads));
      await waitFor(() => expect(listSteps).toHaveBeenCalledTimes(1));
      await settled();
      expect(rowIds(view.container)).toEqual([D("t1"), D("t2")]);
      expect(focusedRow(), "the focused row lost the focus").toBe(D("t2"));
      expect(view.getByRole("button", { name: "Tasks" }).getAttribute("aria-pressed")).toBe(
        String(shown === "tasks")
      );
      expect(runsDrawn(view), "a run read before the connection was lost is still drawn").toBe(0);
      expect(planBody(view)?.getAttribute("aria-busy")).toBe("true");
      expect(view.getByText(ANSWER_LINES.steps_loading)).toHaveAttribute("role", "status");

      await act(async () => again.resolve(runningSteps()));
      await waitFor(() =>
        expect(view.container.textContent).not.toContain(ANSWER_LINES.steps_loading)
      );
      await settled();
      expect(rowIds(view.container)).toEqual(rows);
      expect(runsDrawn(view)).toBeGreaterThan(0);
      expect(planBody(view)?.getAttribute("aria-busy")).not.toBe("true");
      expect(focusedRow()).toBe(D("t2"));
    } finally {
      view.unmount();
      listSteps.mockRestore();
      blocks.mockRestore();
      names.mockRestore();
    }
  }
);

test("after the connection is lost, a steps read that is refused says so with its Retry, keeps the rows and the focus, and draws nothing of the runs read before", async () => {
  setViewport(1440);
  const listSteps = spyOn(api, "listSteps").mockRejectedValue(
    new ApiError(403, { code: "FORBIDDEN", error: "forbidden" })
  );
  const blocks = spyOn(api, "getArtifactBlocks").mockResolvedValue([]);
  const names = spyNames();
  const client = slotClient({ steps: runningSteps() });
  const view = renderSlot(client, issueRead());
  try {
    await settled();
    await showSteps(view);
    expect(runsDrawn(view)).toBeGreaterThan(0);
    act(() => rowOf(view, "t2").focus());

    act(() => refreshQueries(client, lostConnectionReads));
    const line = await waitFor(() => {
      const found = view.container.querySelector('[data-plan-unreadable="steps"]');
      if (found === null) throw new Error("the view says nothing of the refused steps read");
      return found;
    });
    expect([line.querySelector("p")?.textContent, retryOf(view, "steps").textContent]).toEqual([
      STATE_LINES.steps_unreadable,
      CONTROL_LABELS.retry,
    ]);
    expect(rowIds(view.container)).toEqual([D("t1"), D("t2")]);
    expect(runsDrawn(view), "a run read before the connection was lost is still drawn").toBe(0);
    expect(focusedRow(), "the focused row lost the focus").toBe(D("t2"));
    expect(view.container.textContent).not.toContain(ANSWER_LINES.steps_loading);
  } finally {
    view.unmount();
    listSteps.mockRestore();
    blocks.mockRestore();
    names.mockRestore();
  }
});

test("after the connection is lost, the Plan view's timeline draws none of the rows read before while it is read again, the focus waits on the timeline and goes back to its row, and the switch stays", async () => {
  setViewport(1440);
  const steps = Promise.withResolvers<IssueSteps>();
  const timeline = Promise.withResolvers<IssueTimeline>();
  const listSteps = spyOn(api, "listSteps").mockReturnValue(steps.promise);
  const reads = spyOn(api, "getIssueTimeline").mockReturnValue(timeline.promise);
  const blocks = spyOn(api, "getArtifactBlocks").mockResolvedValue([]);
  const names = spyNames();
  const client = slotClient({ steps: runningSteps(), timeline: TWO_TASKS });
  const view = renderSlot(client, issueRead());
  try {
    await waitFor(() => expect(timelineRows(view.container)).toEqual(["t1", "t2"]));
    act(() => view.container.querySelector<HTMLElement>('[data-timeline-task="t2"]')?.focus());
    expect(focusedTimelineRow()).toBe("t2");

    act(() => refreshQueries(client, lostConnectionReads));
    await waitFor(() => expect(reads).toHaveBeenCalledTimes(1));
    await settled();
    expect(
      timelineRows(view.container),
      "a row read before the connection was lost is drawn"
    ).toEqual([]);
    expect(document.activeElement, "the focus does not wait on the timeline").toBe(
      view.container.querySelector("[data-timeline]")
    );
    expect(view.getByRole("button", { name: "Tasks" }).getAttribute("aria-pressed")).toBe("false");
    expect(view.getByText(TIMELINE_WORDS.loading)).toHaveAttribute("role", "status");

    await act(async () => {
      steps.resolve(runningSteps());
      timeline.resolve(TWO_TASKS);
    });
    await waitFor(() => expect(timelineRows(view.container)).toEqual(["t1", "t2"]));
    expect(focusedTimelineRow(), "the focus did not go back to its row").toBe("t2");
    expect(view.container.textContent).not.toContain(TIMELINE_WORDS.loading);
    expect(listSteps).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
    listSteps.mockRestore();
    reads.mockRestore();
    blocks.mockRestore();
    names.mockRestore();
  }
});

test("after the connection is lost, a refused steps read draws nothing over the timeline, which keeps its rows and the focus", async () => {
  setViewport(1440);
  const listSteps = spyOn(api, "listSteps").mockRejectedValue(
    new ApiError(403, { code: "FORBIDDEN", error: "forbidden" })
  );
  const reads = spyOn(api, "getIssueTimeline").mockResolvedValue(TWO_TASKS);
  const blocks = spyOn(api, "getArtifactBlocks").mockResolvedValue([]);
  const names = spyNames();
  const client = slotClient({ steps: runningSteps(), timeline: TWO_TASKS });
  const view = renderSlot(client, issueRead());
  try {
    await waitFor(() => expect(timelineRows(view.container)).toEqual(["t1", "t2"]));
    act(() => view.container.querySelector<HTMLElement>('[data-timeline-task="t2"]')?.focus());

    act(() => refreshQueries(client, lostConnectionReads));
    await waitFor(() => expect(listSteps).toHaveBeenCalled());
    await waitFor(() => expect(timelineRows(view.container)).toEqual(["t1", "t2"]));
    await settled();
    expect(view.container.querySelector("[data-plan-unreadable]")).toBeNull();
    expect(reads).toHaveBeenCalledTimes(1);
    expect(focusedTimelineRow(), "the focus did not go back to its row").toBe("t2");
    expect(view.container.textContent).not.toContain(ANSWER_LINES.steps_loading);
  } finally {
    view.unmount();
    listSteps.mockRestore();
    reads.mockRestore();
    blocks.mockRestore();
    names.mockRestore();
  }
});

// R6: a refused plan read draws its line with its Retry. The steps read, which the timeline does
// not draw from, draws no line beside it.
test("a refused plan read draws its line with its Retry, and a steps read refused with it draws none", async () => {
  setViewport(1440);
  const listSteps = spyOn(api, "listSteps").mockRejectedValue(new Error("refused"));
  const blocks = spyOn(api, "getArtifactBlocks").mockRejectedValue(new Error("refused"));
  const names = spyNames();
  const view = renderSlot(slotClient({ planHeld: false, steps: null }), issueRead());
  const reads: PlanRead[] = ["plan"];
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
    ).toEqual([[STATE_LINES.plan_unreadable, CONTROL_LABELS.retry]]);
    await waitFor(() => expect(listSteps).toHaveBeenCalled());
    await settled();
    expect(view.container.querySelector('[data-plan-unreadable="steps"]')).toBeNull();
  } finally {
    view.unmount();
    listSteps.mockRestore();
    blocks.mockRestore();
    names.mockRestore();
  }
});

test("an issue with no plan task draws the empty line, and under it the timeline's work out of the plan", async () => {
  setViewport(1440);
  const names = spyNames();
  const view = renderSlot(
    slotClient({
      planBlocks: [],
      timeline: timelineRead([
        timelineTask("default", {
          estimate_minutes: null,
          in_plan: false,
          label: "Run",
          runs: [timelineRun("implement", -1, null)],
        }),
      ]),
    }),
    issueRead()
  );
  try {
    await waitFor(() => expect(timelineRows(view.container)).toEqual(["default"]));
    expect(view.container.textContent).toContain(EMPTY_STATE_LINES.plan);
    expect(view.container.querySelectorAll("[data-plan-switch]")).toHaveLength(0);
    expect(view.container.querySelector("[data-timeline-hours]")?.textContent).toContain(
      TIMELINE_WORDS.not_in_plan
    );
  } finally {
    view.unmount();
    names.mockRestore();
  }
});

test("an issue that only agents outside Legion wrote on draws the empty line, and under it their rows", async () => {
  setViewport(1440);
  const listSteps = spyOn(api, "listSteps").mockResolvedValue(NO_STEPS);
  const names = spyNames();
  const view = renderSlot(
    slotClient({
      planBlocks: [],
      steps: null,
      timeline: timelineRead([], { outside_writes: [outsideWrite("s-out", -5, -3, 4)] }),
    }),
    issueRead()
  );
  try {
    await waitFor(() => expect(timelineRows(view.container)).toEqual(["+outside s-out"]));
    expect(view.container.textContent).toContain(EMPTY_STATE_LINES.plan);
    expect(view.container.querySelectorAll("[data-plan-switch]")).toHaveLength(0);
  } finally {
    view.unmount();
    listSteps.mockRestore();
    names.mockRestore();
  }
});

test("an issue whose outside writes could not be read says so under the empty line", async () => {
  setViewport(1440);
  const listSteps = spyOn(api, "listSteps").mockResolvedValue(NO_STEPS);
  const names = spyNames();
  const view = renderSlot(
    slotClient({
      planBlocks: [],
      steps: null,
      timeline: timelineRead([], { omitted_outside_writes: null, outside_writes: null }),
    }),
    issueRead()
  );
  try {
    await waitFor(() => expect(view.container.textContent).toContain(OUTSIDE_WORDS.unread));
    expect(view.container.textContent).toContain(EMPTY_STATE_LINES.plan);
  } finally {
    view.unmount();
    listSteps.mockRestore();
    names.mockRestore();
  }
});

test("an issue whose one task Legion made is in the plan draws its row and no empty line", async () => {
  setViewport(1440);
  const names = spyNames();
  const view = renderSlot(
    slotClient({
      planBlocks: [],
      timeline: timelineRead([
        timelineTask("legion", {
          label: "Ship the launch notes",
          runs: [timelineRun("implement", -1, null)],
        }),
      ]),
    }),
    issueRead()
  );
  try {
    await waitFor(() => expect(timelineRows(view.container)).toEqual(["legion"]));
    expect(view.container.textContent).not.toContain(EMPTY_STATE_LINES.plan);
  } finally {
    view.unmount();
    names.mockRestore();
  }
});

test("an issue with no plan task draws the empty line only once the timeline read answers with no task in the plan", async () => {
  setViewport(1440);
  const answer = Promise.withResolvers<IssueTimeline>();
  const read = spyOn(api, "getIssueTimeline").mockReturnValue(answer.promise as never);
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  const view = renderBody(issue([]), { client });
  try {
    act(() => client.removeQueries({ queryKey: issueTimelineQuery(KEY).queryKey }));
    view.redraw(issue([]), ANSWERED);
    await waitFor(() => expect(read).toHaveBeenCalled());
    expect(view.container.textContent).not.toContain(EMPTY_STATE_LINES.plan);
    await act(async () => answer.resolve(timelineRead()));
    await waitFor(() => expect(view.container.textContent).toContain(EMPTY_STATE_LINES.plan));
  } finally {
    view.unmount();
    read.mockRestore();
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

test("the Plan reads an issue without a plan document once, then shows a saved claim outline", async () => {
  setViewport(1440);
  const listSteps = spyOn(api, "listSteps").mockResolvedValue(NO_STEPS);
  const names = spyNames();
  const client = slotClient({ steps: null });
  const issue = issueRead();
  try {
    await onFakeClock(async () => {
      const view = renderSlot(client, {
        ...issue,
        artifacts: (issue.artifacts ?? []).filter((one) => one.role !== "plan"),
        plan_artifact_id: "",
      });
      try {
        await tick(301_000, 1_000);
        expect(listSteps.mock.calls).toEqual([[KEY]]);
        expect(view.container.textContent).toContain(EMPTY_STATE_LINES.plan);

        listSteps.mockResolvedValue({
          ...NO_STEPS,
          claim_tasks: [
            {
              claim_plan: { id: "d1143036-08ea-4c92-9882-94cc688fda8f", version: 1 },
              document: null,
              needs: [],
              planned: [{ name: "reviewer", state: "not started", step: 1 }],
              steps: [],
              task: "deliver",
            },
          ],
        });
        act(() =>
          refreshQueries(client, [{ exact: true, queryKey: issueStepsQuery(KEY).queryKey }])
        );
        await tick(0);
        expect(view.getByRole("region", { name: "Claim plan" }).textContent).toContain("reviewer");
        expect(view.container.textContent).not.toContain(EMPTY_STATE_LINES.plan);
      } finally {
        view.unmount();
        client.clear();
      }
    });
  } finally {
    listSteps.mockRestore();
    names.mockRestore();
  }
});

test("an open issue past its due day with no plan task, output or issue under it says the red Late above the empty line and draws no chart; one due today, closed or with no due day says the empty line alone", async () => {
  setViewport(1440);
  const listSteps = spyOn(api, "listSteps").mockResolvedValue(NO_STEPS);
  const names = spyNames();
  const yesterday = new Date();
  yesterday.setDate(yesterday.getDate() - 1);
  const dueYesterday = yesterday.toLocaleDateString("en-CA");
  const lateWords = TIMELINE_WORDS.finish_late(
    new Intl.DateTimeFormat(undefined, { day: "numeric", month: "short" }).format(yesterday)
  );
  const seen = async (
    extra: Partial<IssueTimeline>,
    shown = issueRead()
  ): Promise<{ chart: boolean; late: string | null; lateFirst: boolean | null; lates: number }> => {
    const view = renderSlot(
      slotClient({ planBlocks: [], steps: null, timeline: timelineRead([], extra) }),
      shown
    );
    try {
      await waitFor(() => expect(view.container.textContent).toContain(EMPTY_STATE_LINES.plan));
      const body = view.container.querySelector("[data-plan-body]");
      const words = body?.textContent ?? "";
      const lates = [...(body?.querySelectorAll(".text-page-failed") ?? [])].map(
        (mark) => mark.textContent
      );
      const late = lates[0] ?? null;
      return {
        chart: body?.querySelector("section[data-timeline]") !== null,
        late,
        lateFirst:
          late === null ? null : words.indexOf(late) < words.indexOf(EMPTY_STATE_LINES.plan),
        lates: lates.length,
      };
    } finally {
      view.unmount();
    }
  };
  try {
    expect(await seen({ due_date: dueYesterday })).toEqual({
      chart: false,
      late: lateWords,
      lateFirst: true,
      lates: 1,
    });
    const planless = issueRead();
    expect(
      await seen(
        { due_date: dueYesterday },
        {
          ...planless,
          artifacts: (planless.artifacts ?? []).filter((one) => one.role !== "plan"),
          plan_artifact_id: "",
        }
      ),
      "an issue with no plan document says Late above the empty line too"
    ).toEqual({ chart: false, late: lateWords, lateFirst: true, lates: 1 });
    const alone = { chart: false, late: null, lateFirst: null, lates: 0 };
    expect(await seen({ due_date: new Date().toLocaleDateString("en-CA") })).toEqual(alone);
    expect(
      await seen({
        closed_at: new Date(Date.now() - 3_600_000).toISOString(),
        due_date: dueYesterday,
      })
    ).toEqual(alone);
    expect(await seen({})).toEqual(alone);
    expect(
      await seen({ child_issues: [childIssue("CORE-2", "in_progress")], due_date: dueYesterday }),
      "an issue whose timeline draws a chart says Late once, on the chart's line"
    ).toEqual({ chart: true, late: lateWords, lateFirst: false, lates: 1 });
  } finally {
    listSteps.mockRestore();
    names.mockRestore();
  }
});

// An address that names a task, with the steps read out: the timeline draws its rows, the task's
// row takes the focus, and the view tells the stage it draws the task only with that row drawn.
test("an address naming a task lands on its row while the steps read is out, and the view tells the stage only with its row drawn", async () => {
  setViewport(1440);
  const listSteps = spyOn(api, "listSteps").mockReturnValue(new Promise<never>(() => {}));
  const names = spyNames();
  const told: [boolean, boolean][] = [];
  const view = renderSlot(
    slotClient({ steps: null, timeline: TWO_TASKS }),
    issueRead(),
    { path: `/issues/${KEY}/plan#b-t2`, route: { key: KEY, kind: "plan" } },
    (drawn) => told.push([drawn, document.querySelector("[data-timeline-task]") !== null])
  );
  try {
    await waitFor(() => expect(focusedTimelineRow()).toBe("t2"));
    expect(listSteps).toHaveBeenCalledTimes(1);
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

test("an address naming a plan task opens its row on the chart with no box under it, and the Tasks side keeps the task's runs", async () => {
  setViewport(1440);
  const listSteps = spyOn(api, "listSteps").mockResolvedValue(NO_STEPS);
  const names = spyNames();
  const view = renderSlot(slotClient({ timeline: TWO_TASKS }), issueRead(), {
    path: `/issues/${KEY}/plan?task=t2`,
    route: { key: KEY, kind: "plan" },
  });
  try {
    await waitFor(() => expect(focusedTimelineRow()).toBe("t2"));
    await settled();
    expect(view.queryByText("Steps and runs", { exact: true })).toBeNull();
    expect(view.container.querySelector(RUNS_CARD)).toBeNull();
    await showSteps(view);
    await waitFor(() => expect(view.getByText("Steps and runs", { exact: true })).toBeDefined());
  } finally {
    view.unmount();
    listSteps.mockRestore();
    names.mockRestore();
  }
});

test("an address naming a plan task the timeline leaves out opens that task's steps and runs under the chart, and so does one whose timeline read failed", async () => {
  setViewport(1440);
  const listSteps = spyOn(api, "listSteps").mockResolvedValue(NO_STEPS);
  const reads = spyOn(api, "getIssueTimeline").mockRejectedValue(
    new ApiError(500, { code: "INTERNAL", error: "the timeline read failed" })
  );
  const names = spyNames();
  const opened = async (client: QueryClient) => {
    const view = renderSlot(client, issueRead(), {
      path: `/issues/${KEY}/plan?task=t2`,
      route: { key: KEY, kind: "plan" },
    });
    try {
      await waitFor(() => expect(view.getByText("Steps and runs", { exact: true })).toBeDefined());
      return runsOpen(view.container, "t2");
    } finally {
      view.unmount();
    }
  };
  try {
    expect(
      await opened(
        slotClient({ timeline: timelineRead([timelineTask("t1")], { omitted_tasks: 1 }) })
      )
    ).toBe(true);
    const failed = slotClient();
    failed.removeQueries({ queryKey: issueTimelineQuery(KEY).queryKey });
    expect(await opened(failed)).toBe(true);
    expect(reads).toHaveBeenCalled();
  } finally {
    listSteps.mockRestore();
    reads.mockRestore();
    names.mockRestore();
  }
});

test("a block address of a plan task the timeline leaves out opens that task's steps and runs, and one whose row the timeline draws lands on the row with no box", async () => {
  setViewport(1440);
  const listSteps = spyOn(api, "listSteps").mockResolvedValue(NO_STEPS);
  const names = spyNames();
  const visit = async (timeline: IssueTimeline) => {
    const view = renderSlot(slotClient({ timeline }), issueRead(), {
      path: `/issues/${KEY}/plan#b-t2`,
      route: { key: KEY, kind: "plan" },
    });
    try {
      await waitFor(() =>
        expect(
          focusedTimelineRow() === "t2" || view.queryByText("Steps and runs", { exact: true })
        ).toBeTruthy()
      );
      await settled();
      return {
        card: runsOpen(view.container, "t2") ?? null,
        row: focusedTimelineRow(),
      };
    } finally {
      view.unmount();
    }
  };
  try {
    expect(await visit(TWO_TASKS)).toEqual({ card: null, row: "t2" });
    expect(await visit(timelineRead([timelineTask("t1")], { omitted_tasks: 1 }))).toEqual({
      card: true,
      row: null,
    });
  } finally {
    listSteps.mockRestore();
    names.mockRestore();
  }
});

test("a failed read again of a timeline that holds the addressed row keeps the reader on the row and opens no box", async () => {
  setViewport(1440);
  const listSteps = spyOn(api, "listSteps").mockResolvedValue(NO_STEPS);
  const reads = spyOn(api, "getIssueTimeline").mockRejectedValue(
    new ApiError(500, { code: "INTERNAL", error: "the timeline read failed" })
  );
  const names = spyNames();
  const client = slotClient({ timeline: TWO_TASKS });
  const view = renderSlot(client, issueRead(), {
    path: `/issues/${KEY}/plan?task=t2`,
    route: { key: KEY, kind: "plan" },
  });
  try {
    await waitFor(() => expect(focusedTimelineRow()).toBe("t2"));
    await act(async () => {
      await client.refetchQueries({ queryKey: issueTimelineQuery(KEY).queryKey });
    });
    await settled();
    expect(client.getQueryState(issueTimelineQuery(KEY).queryKey)?.status).toBe("error");
    expect(reads).toHaveBeenCalled();
    expect(timelineRows(view.container)).toEqual(["t1", "t2"]);
    expect(view.queryByText("Steps and runs", { exact: true })).toBeNull();
    expect(focusedTimelineRow()).toBe("t2");
  } finally {
    view.unmount();
    listSteps.mockRestore();
    reads.mockRestore();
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
  const client = slotClient({ timeline: TWO_TASKS });
  const view = renderSlot(client, issueRead());
  try {
    await waitFor(() => expect(timelineRows(view.container)).toEqual(["t1", "t2"]));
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
  const client = slotClient({ steps: null, timeline: TWO_TASKS });
  client.setQueryDefaults(issueStepsQuery(KEY).queryKey, { staleTime: 30_000 });
  try {
    const first = renderSlot(client, issueRead());
    try {
      await waitFor(() => expect(timelineRows(first.container)).toEqual(["t1", "t2"]));
      expect(listSteps).toHaveBeenCalledTimes(1);
    } finally {
      first.unmount();
    }
    await onFakeClock(async () => {
      setSystemTime(new Date(Date.now() + 31_000));
      const again = renderSlot(client, issueRead());
      try {
        await tick(0);
        expect(timelineRows(again.container)).toEqual(["t1", "t2"]);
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

// R4: the chart allows one tick for each 3 rem of its axis column, 48 px in a font of 16 px, and
// never more than 12: no tick on a column too narrow for one label, one tick below 96 px and two
// from 96 px, and 12 from 576 px up.
test("`axisTicksFor` allows 0 ticks at 47 px, 1 at 95 px, 2 at 96 px, 4 at 228 px, 12 at 624 px and 12 at 700 px, and one for each 96 px in a font of 32 px", () => {
  const widths = [47, 95, 96, 228, 624, 700];
  expect(widths.map((width) => axisTicksFor(width, 16))).toEqual([0, 1, 2, 4, 12, 12]);
  expect(widths.map((width) => axisTicksFor(width, 32))).toEqual([0, 0, 1, 2, 6, 7]);
});

const DATE_WIDTHS = { "en-US": 42, "pt-BR": 61 } as const;

function axisWords(
  locale: keyof typeof DATE_WIDTHS,
  [from, to]: readonly [string, string],
  width: number
): readonly string[] {
  const date = new Intl.DateTimeFormat(locale, { day: "numeric", month: "short", timeZone: "UTC" });
  const wordsOf = ({ at, day }: GanttTick) =>
    day ? date.format(at) : new Date(at).toISOString().slice(11, 16);
  const widthOf = (words: string) => (words.includes(":") ? 31 : DATE_WIDTHS[locale]);
  const axis = axisFor(
    { from: Date.parse(from), step: 0, ticks: [], to: Date.parse(to) },
    { family: "", rem: 16, width, widthOf },
    wordsOf,
    wallClock("UTC")
  );
  return axis.ticks.map(wordsOf);
}

test("where only hours are drawn, the length of a date takes none of them away", () => {
  const plan = ["2026-11-25T00:05:00Z", "2026-11-25T02:55:00Z"] as const;
  expect(axisWords("pt-BR", plan, 184), "65 px apart").toEqual(["01:00", "02:00"]);
});

test("a date that fits after an hour keeps the step of the hours", () => {
  const plan = ["2026-11-25T00:10:00Z", "2026-11-26T00:20:00Z"] as const;
  const kept = ["06:00", "12:00", "18:00", "Nov 26"];
  expect(axisWords("en-US", plan, 194), "48.2 px apart").toEqual(kept);
  expect(axisWords("pt-BR", plan, 270), "67 px apart").toEqual([
    "06:00",
    "12:00",
    "18:00",
    "26 de nov.",
  ]);
});

test("a date that would stand on the hour before it takes the next step", () => {
  const plan = ["2026-11-25T00:10:00Z", "2026-11-26T00:20:00Z"] as const;
  expect(axisWords("pt-BR", plan, 194), "48.2 px apart").toEqual(["12:00", "26 de nov."]);
});

test("dates of months that would touch take the multiple of 28 days that gives them room", () => {
  const years = ["2025-01-01T12:00:00Z", "2026-11-24T19:00:00Z"] as const;
  expect(axisWords("en-US", years, 228), "196 days").toEqual(["Jul 17", "Jan 29", "Aug 13"]);
  expect(axisWords("pt-BR", years, 228), "224 days").toEqual([
    "14 de ago.",
    "26 de mar.",
    "5 de nov.",
  ]);
});

test("a tick nearer the axis's start than its words are wide is left out, as its words would stand outside the chart", () => {
  const near = ["2026-12-31T20:00:00Z", "2027-01-08T00:00:00Z"] as const;
  expect(axisWords("en-US", near, 228), "Jan 1 is 5.3 px from the start").toEqual([
    "Jan 3",
    "Jan 5",
    "Jan 7",
  ]);
  const fits = ["2026-12-31T04:00:00Z", "2027-01-04T04:00:00Z"] as const;
  const cut = ["2026-12-31T06:00:00Z", "2027-01-04T06:00:00Z"] as const;
  expect(axisWords("en-US", fits, 228), "Jan 1's 46 px at 47.5 px").toEqual([
    "Jan 1",
    "Jan 2",
    "Jan 3",
    "Jan 4",
  ]);
  expect(axisWords("en-US", cut, 228), "Jan 1's 46 px at 42.8 px").toEqual([
    "Jan 2",
    "Jan 3",
    "Jan 4",
  ]);
});

test("an address of a plan task the timeline leaves out says a refused steps read failed with its Retry, whose read again opens the task's steps and runs with the focus in them", async () => {
  setViewport(1440);
  const listSteps = spyOn(api, "listSteps")
    .mockRejectedValueOnce(new ApiError(403, { code: "FORBIDDEN", error: "forbidden" }))
    .mockResolvedValue(NO_STEPS);
  const names = spyNames();
  const following = new AbortController();
  const view = renderSlot(
    slotClient({ steps: null, timeline: timelineRead([timelineTask("t1")], { omitted_tasks: 1 }) }),
    issueRead(),
    {
      acts: { current: following },
      path: `/issues/${KEY}/plan?task=t2`,
      route: { key: KEY, kind: "plan" },
    }
  );
  try {
    await waitFor(() => expect(retryOf(view, "steps").textContent).toBe(CONTROL_LABELS.retry));
    expect(view.container.querySelector('[data-plan-unreadable="steps"] p')?.textContent).toBe(
      STATE_LINES.steps_unreadable
    );
    expect(timelineRows(view.container)).toEqual(["t1"]);
    following.abort();
    await userEvent.setup().click(retryOf(view, "steps"));
    await waitFor(() => expect(runsOpen(view.container, "t2")).toBe(true));
    expect(view.container.querySelector('[data-plan-unreadable="steps"]')).toBeNull();
    await waitFor(() =>
      expect(
        openRunsCard(document.activeElement)?.getAttribute("data-plan-task"),
        "the focus is not in the task's steps and runs"
      ).toBe("t2")
    );
  } finally {
    view.unmount();
    listSteps.mockRestore();
    names.mockRestore();
  }
});

test.each([
  ["with plan tasks", [taskBlock("t1"), taskBlock("t2")]],
  ["with no plan task", []],
] as const)(
  "a Steps address %s says a refused steps read failed with its Retry, whose read again opens its runs with the focus in them",
  async (_, planBlocks) => {
    setViewport(1440);
    const listSteps = spyOn(api, "listSteps")
      .mockRejectedValueOnce(new ApiError(403, { code: "FORBIDDEN", error: "forbidden" }))
      .mockResolvedValue(NO_STEPS);
    const names = spyNames();
    const following = new AbortController();
    const view = renderSlot(slotClient({ planBlocks, steps: null }), issueRead(), {
      acts: { current: following },
      path: `/issues/${KEY}/plan`,
      route: { key: KEY, kind: "plan" },
      state: { fromSteps: true },
    });
    try {
      await waitFor(() => expect(retryOf(view, "steps").textContent).toBe(CONTROL_LABELS.retry));
      expect(anyRunsOpen(view.container)).toBe(false);
      following.abort();
      await userEvent.setup().click(retryOf(view, "steps"));
      await waitFor(() => expect(anyRunsOpen(view.container)).toBe(true));
      expect(view.container.querySelector('[data-plan-unreadable="steps"]')).toBeNull();
      await waitFor(() =>
        expect(openRunsCard(document.activeElement), "the focus is not in the runs").toBeDefined()
      );
    } finally {
      view.unmount();
      listSteps.mockRestore();
      names.mockRestore();
    }
  }
);

test("under Tasks a step draws no Also under chip before the store holds the statement's line, and draws it by that line once it does", async () => {
  setViewport(1440);
  const root = issue([
    {
      ...task("t1", { parentLine: serves("r1", "**Stand** the page up first.\n\nThen the rest.") }),
      alsoUnder: [alsoUnder(serves("r2", "1\\. Number the steps."))],
    },
  ]);
  const asked = [taskRef("t1"), `dispatch://${KEY}/spec#b-r1`, `dispatch://${KEY}/spec#b-r2`];
  const view = renderBody(root, { published: publishedNames(new Map(), { asked }) });
  const chips = () =>
    [...rowOf(view, "t1").querySelectorAll("[data-node-chip]")]
      .filter((chip) => chip.textContent?.startsWith(CONTROL_LABELS.also_under))
      .map((chip) => chip.textContent);
  try {
    await showSteps(view);
    expect(chips(), "an Also under chip was drawn before the store held its line").toEqual([]);
    view.redraw(root, ANSWERED);
    await waitFor(() =>
      expect(chips()).toEqual([`${CONTROL_LABELS.also_under} 1. Number the steps.`])
    );
  } finally {
    view.unmount();
  }
});

test("a focus moved while the steps Retry waits stays where it went when the read answers", async () => {
  setViewport(1440);
  let answer: (steps: typeof NO_STEPS) => void = () => undefined;
  const listSteps = spyOn(api, "listSteps")
    .mockRejectedValueOnce(new ApiError(403, { code: "FORBIDDEN", error: "forbidden" }))
    .mockImplementationOnce(
      () =>
        new Promise((resolve) => {
          answer = resolve;
        })
    )
    .mockResolvedValue(NO_STEPS);
  const names = spyNames();
  const following = new AbortController();
  const elsewhere = document.createElement("button");
  document.body.append(elsewhere);
  const view = renderSlot(
    slotClient({ steps: null, timeline: timelineRead([timelineTask("t1")], { omitted_tasks: 1 }) }),
    issueRead(),
    {
      acts: { current: following },
      path: `/issues/${KEY}/plan?task=t2`,
      route: { key: KEY, kind: "plan" },
    }
  );
  try {
    await waitFor(() => expect(retryOf(view, "steps").textContent).toBe(CONTROL_LABELS.retry));
    following.abort();
    await userEvent.setup().click(retryOf(view, "steps"));
    await waitFor(() => expect(listSteps).toHaveBeenCalledTimes(2));
    act(() => elsewhere.focus());
    await act(async () => answer(NO_STEPS));
    await waitFor(() => expect(runsOpen(view.container, "t2")).toBe(true));
    await new Promise((settle) => requestAnimationFrame(() => settle(undefined)));
    await new Promise((settle) => setTimeout(settle, 50));
    expect(document.activeElement, "the answer took the focus back").toBe(elsewhere);
  } finally {
    view.unmount();
    elsewhere.remove();
    listSteps.mockRestore();
    names.mockRestore();
  }
});

const RELEASE = {
  done_at: null,
  due_date: null,
  due_date_by: null,
  due_date_set_at: null,
  id: "m1",
  missing_tasks: [],
  name: "Release",
  order: 0,
  tasks: [],
  updated_at: "2026-11-20T00:00:00Z",
  updated_by: { id: "architect", kind: "session" },
} as unknown as MilestoneRead;

test("an empty plan whose issue has a milestone draws the timeline with the milestone's row and no empty line", async () => {
  setViewport(1440);
  const view = renderBody(issue([]), { milestones: [RELEASE], timeline: timelineRead([]) });
  try {
    await waitFor(() =>
      expect(view.container.querySelector('[data-timeline-task="milestone:m1"]')).not.toBeNull()
    );
    expect(view.container.textContent).not.toContain(EMPTY_STATE_LINES.plan);
  } finally {
    view.unmount();
  }
});

test("an empty plan says its empty line only once its milestones are read and there are none, and says nothing empty while they are out", async () => {
  setViewport(1440);
  const out = Promise.withResolvers<MilestoneRead[]>();
  const read = spyOn(api, "getIssueMilestones").mockReturnValue(out.promise);
  const view = renderBody(issue([]), { milestones: null, timeline: timelineRead([]) });
  try {
    await waitFor(() => expect(read).toHaveBeenCalled());
    expect(view.container.textContent).not.toContain(EMPTY_STATE_LINES.plan);
    await act(async () => out.resolve([]));
    await waitFor(() => expect(view.container.textContent).toContain(EMPTY_STATE_LINES.plan));
  } finally {
    view.unmount();
    read.mockRestore();
  }
});

test("an empty plan whose milestones could not be read says so with a Retry that reads them again, and not the empty line", async () => {
  setViewport(1440);
  const read = spyOn(api, "getIssueMilestones").mockRejectedValue(
    new ApiError(503, { code: "UNAVAILABLE", error: "down" })
  );
  const view = renderBody(issue([]), { milestones: null, timeline: timelineRead([]) });
  try {
    const line = await waitFor(() => {
      const found = view.container.querySelector('[data-plan-unreadable="milestones"]');
      if (found === null) throw new Error("the view says nothing of the refused milestones read");
      return found;
    });
    expect(line.textContent).toContain(TIMELINE_WORDS.milestones_unreadable);
    expect(view.container.textContent).not.toContain(EMPTY_STATE_LINES.plan);
    const before = read.mock.calls.length;
    const retry = line.querySelector<HTMLElement>("button");
    if (retry === null) throw new Error("no Retry");
    await userEvent.click(retry);
    await waitFor(() => expect(read.mock.calls.length).toBe(before + 1));
  } finally {
    view.unmount();
    read.mockRestore();
  }
});
