import { afterEach, beforeAll, expect, spyOn, test } from "bun:test";
import { onlineManager, QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, type RenderResult, render, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode, RefObject } from "react";
import { MemoryRouter, useLocation } from "react-router-dom";

import { displayTree } from "../../../__tests__/display-trees";
import { nextFrame } from "../../../__tests__/frames";
import { api } from "../../../api/client";
import {
  artifactBlocksQuery,
  issueAsksQuery,
  issueCoverageQuery,
  issueResultsQuery,
  whoAmIQuery,
} from "../../../api/queries";
import type { Artifact, ArtifactBlock, IssueDetails } from "../../../api/types";
import { abortOnReaderAct } from "../../../components/reader-acts";
import { pageFocusedRow } from "../../../theme/classes";
import { issueDecisionsQuery } from "../../doc/spec-marks";
import { MarginProvider } from "../../margin/margin-context";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import { type PublishedReferences, ReferenceNamesProvider } from "../../refs/reference-names";
import { KeymapProvider } from "../../shell/KeymapProvider";
import { useKeymapScope } from "../../shell/keymap";
import { focusPageMain } from "../../shell/roving";
import { artifact, issueDetails } from "../decisions-filter/decisions-fixtures";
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

type DrawnBody = RenderResult & {
  readonly redraw: (root: TreeNode, reads: PlanReads, published?: PublishedReferences) => void;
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
    written,
  }: {
    addressActs?: RefObject<AbortController | undefined>;
    client?: QueryClient;
    container?: HTMLElement;
    plan?: readonly TreeNode[];
    published?: PublishedReferences;
    reads?: PlanReads;
    reveal?: readonly TreeNode[];
    written?: readonly string[];
  } = {}
): DrawnBody {
  const client =
    given ??
    new QueryClient({
      defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
    });
  const artifacts = new Map<string, Artifact>();
  if (written !== undefined) {
    artifacts.set(PLAN, { id: PLAN_ARTIFACT, slug: PLAN } as Artifact);
    client.setQueryData(
      ["artifact", PLAN_ARTIFACT, "blocks"],
      written.map((id) => ({ id }))
    );
  }
  const publications = new WeakMap<TreeNode, PublishedReferences>();
  const publishedFor = (shown: TreeNode): PublishedReferences => {
    const held = publications.get(shown) ?? publishedPlan(plan ?? shown.children);
    publications.set(shown, held);
    return held;
  };
  const draw = (shown: TreeNode, held: PlanReads, names: PublishedReferences): ReactNode => (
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
                    emptyLine={EMPTY_STATE_LINES.plan}
                    filtering
                    focusReveal
                    holdsEscape={false}
                    isClosed={false}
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
  const view = render(
    draw(root, reads, published ?? publishedFor(root)),
    container === undefined ? {} : { container }
  );
  return {
    ...view,
    redraw: (shown, held, names) => view.rerender(draw(shown, held, names ?? publishedFor(shown))),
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
  await userEvent.click(view.getByRole("button", { name: PLAN_WORDS.steps }));
}

test("the plan opens on the chart: one bar per step, each after every step it needs", () => {
  setViewport(1440);
  const whole = issue([
    task("t3", { needs: ["t1"], parentLine: serves("r2", "The outline draws one body") }),
    task("t1", { parentLine: serves("r1", "The page draws the conversation") }),
    task("t2", { needs: ["t3"], parentLine: serves("r1", "The page draws the conversation") }),
  ]);
  const view = renderBody(whole);
  let start: string | null = null;
  try {
    expect(view.container.querySelectorAll("[data-plan-chart]")).toHaveLength(1);
    expect(view.getByRole("button", { name: PLAN_WORDS.chart }).getAttribute("aria-pressed")).toBe(
      "true"
    );
    expect(view.getByRole("button", { name: PLAN_WORDS.steps }).getAttribute("aria-pressed")).toBe(
      "false"
    );
    expect(rowIds(view.container)).toEqual([D("t1"), D("t3"), D("t2")]);
    expect(
      ["t1", "t3", "t2"].map((id) => [
        rowOf(view, id).getAttribute("data-plan-start"),
        rowOf(view, id).querySelectorAll("[data-plan-bar]").length,
        rowOf(view, id).querySelector("[data-plan-no-size]")?.textContent,
        rowOf(view, id).querySelector("[data-plan-bar]")?.getAttribute("style"),
      ])
    ).toEqual([
      ["0", 1, PLAN_WORDS.no_size, expect.stringContaining("left: 0%")],
      ["1", 1, PLAN_WORDS.no_size, expect.stringContaining("left: 33.3")],
      ["2", 1, PLAN_WORDS.no_size, expect.stringContaining("left: 66.6")],
    ]);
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
    start = rowOf(view, "t2").getAttribute("data-plan-start");
  } finally {
    view.unmount();
  }
  const filtered = renderBody(
    { ...whole, children: whole.children.filter((one) => one.id === D("t2")), held: 1 },
    { plan: whole.children }
  );
  try {
    expect(rowIds(filtered.container)).toEqual([D("t2")]);
    const last = rowOf(filtered, "t2");
    expect(last.getAttribute("data-plan-start")).toBe(start);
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

function taskBlock(id: string): ArtifactBlock {
  return {
    attributes: [],
    from: 0,
    id,
    references: { asks: 0, comments: 0 },
    to: 1,
    token: id,
    type: "plan_task",
  };
}

function slotClient({
  planHeld = true,
  specHeld = true,
}: {
  planHeld?: boolean;
  specHeld?: boolean;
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
  if (planHeld) {
    client.setQueryData(artifactBlocksQuery(PLAN_ARTIFACT).queryKey, [
      taskBlock("t1"),
      taskBlock("t2"),
    ]);
  }
  if (specHeld) client.setQueryData(artifactBlocksQuery(SPEC_ARTIFACT).queryKey, []);
  return client;
}

type DrawnSlot = RenderResult & { readonly redraw: (issue: IssueDetails) => void };

function renderSlot(client: QueryClient, shown: IssueDetails): DrawnSlot {
  const route = { key: KEY, kind: "issue" } as const;
  const draw = (issue: IssueDetails): ReactNode => (
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <MarginProvider>
            <ProvidersSlot issue={issue} route={route}>
              <IssueScope />
              <ViewStage>
                <ViewPlanSlot issue={issue} route={route} />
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
    issue([task("t3", { needs: ["t1"] }), task("t1"), task("t2", { needs: ["t3"] })])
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
  const view = renderBody(root, { reveal: [root, second] });
  try {
    const drawn = [
      ...view.container.querySelectorAll(
        "[data-plan-chart] :is([data-plan-bar-row], [data-plan-cycle])"
      ),
    ].map((row) => row.getAttribute("data-node-id") ?? "cycle");
    expect(drawn).toEqual([D("t1"), "cycle", D("t6")]);
    expect(rowOf(view, "t6").getAttribute("data-plan-start")).toBe("2");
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
    ])
  );
  try {
    expect(rowIds(view.container)).toEqual([D("t2"), D("t1")]);
    expect(["t2", "t1"].map((id) => rowOf(view, id).getAttribute("data-plan-start"))).toEqual([
      "0",
      "0",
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
    { written: ["t1", "t2", "t3"] }
  );
  try {
    expect(rowIds(view.container)).toEqual([D("t2"), D("t1"), D("t3")]);
    expect(["t2", "t1", "t3"].map((id) => rowOf(view, id).getAttribute("data-plan-start"))).toEqual(
      ["0", "0", "1"]
    );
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
        ["artifact", PLAN_ARTIFACT, "blocks"],
        ["t3", "t1", "t2"].map((id) => ({ id }))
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
