import { expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { type RenderResult, render, waitFor, within } from "@testing-library/react";

import type { ReactNode } from "react";

import { api } from "../../api/client";
import { NO_NEAR_CARDS } from "../../lib/near-cards";
import { NoTooltips } from "../issue-page/NoTooltips";
import { quotableSelection } from "../threads/quote-reply";
import { answerRowId, assembleTree, rowIdOf } from "./assemble";
import type { ConversationNode } from "./conversation-wire";
import { type RowHands, TreeRowItem } from "./TreeRow";
import {
  AGENT,
  answered,
  askReadOf,
  IDS,
  sampleAsks,
  sampleNodes,
  treeNode,
} from "./tree-fixtures";
import { TREE_WORDS } from "./tree-words";

const HANDS: RowHands = {
  act: () => undefined,
  closeMenu: () => undefined,
  draft: () => undefined,
  leave: () => undefined,
  menuAct: () => undefined,
  quote: () => undefined,
  stopAnswer: () => undefined,
};

function drawn(
  node: ConversationNode,
  wrap: (node: ReactNode) => ReactNode,
  field: string | ((container: HTMLElement) => string),
  answering = false
): Promise<string> {
  const tree = assembleTree([node]);
  const row = tree.rows.get(rowIdOf("ask", node.id));
  if (row === undefined) throw new Error("the tree holds no question row");
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <QueryClientProvider client={client}>
      {wrap(
        <TreeRowItem
          answering={answering}
          draft=""
          editing={false}
          folded={false}
          hands={HANDS}
          asked={false}
          depth={0}
          here={false}
          menuItems={[]}
          menuOpen={false}
          issueKey="CORE-1"
          maySettle={false}
          mayWrite={answering}
          near={NO_NEAR_CARDS}
          note={undefined}
          parentNode={null}
          pending={false}
          position={1}
          row={row}
          selected={false}
          serves={[]}
          siblings={1}
          tabStop
        />
      )}
    </QueryClientProvider>
  );
  return waitFor(() => {
    const text =
      typeof field === "string"
        ? (view.container.querySelector(field)?.textContent ?? "")
        : field(view.container);
    expect(text).not.toBe("");
    return text;
  }).finally(() => view.unmount());
}

function drawnRow(
  nodes: ConversationNode[],
  id: string,
  selected = false,
  mayWrite = false
): RenderResult {
  const row = assembleTree(nodes).rows.get(id);
  if (row === undefined) throw new Error(`the tree holds no row ${id}`);
  return render(
    <QueryClientProvider client={new QueryClient()}>
      <NoTooltips>
        <TreeRowItem
          answering={false}
          asked={false}
          depth={0}
          draft=""
          editing={false}
          folded={false}
          hands={HANDS}
          here={false}
          menuItems={[]}
          menuOpen={false}
          issueKey="CORE-1"
          maySettle={false}
          mayWrite={mayWrite}
          near={NO_NEAR_CARDS}
          note={undefined}
          parentNode={null}
          pending={false}
          position={1}
          row={row}
          selected={selected}
          serves={[]}
          siblings={1}
          tabStop
        />
      </NoTooltips>
    </QueryClientProvider>
  );
}

function kindWords(nodes: ConversationNode[], id: string): readonly [string, number] {
  const view = drawnRow(nodes, id);
  try {
    return [
      view.container.querySelector("[data-tree-margin]")?.textContent ?? "",
      view.container.querySelectorAll("[data-tree-narrow-kind]").length,
    ];
  } finally {
    view.unmount();
  }
}

function byLine(author: typeof AGENT, wrap: (node: ReactNode) => ReactNode): Promise<string> {
  return drawn(
    treeNode({ author: [author], id: IDS.q1, kind: "ask", text: "Which order?" }),
    wrap,
    '[data-tree-field="by"]'
  );
}

const RULE_ABOVE = "0d4c7b2e-6f15-4a83-9b2d-8e1f3a5c7d90";

function servedAbove(node: ConversationNode): readonly (readonly [string, string | null])[] {
  const view = drawnRow([node], rowIdOf(node.kind, node.id));
  try {
    const field = view.container.querySelector('[data-tree-field="Serves"]');
    return [...(field?.querySelectorAll("[data-tree-above]") ?? [])].map((each) => [
      each.textContent ?? "",
      each.querySelector("a")?.getAttribute("href") ?? null,
    ]);
  } finally {
    view.unmount();
  }
}

test("a requirement and a check name what they serve above their issue, each a link to it there", () => {
  const rule = {
    address: `dispatch://requirement/${RULE_ABOVE}`,
    first_line: "Every write keeps its order.",
    issue: "CORE-9",
    kind: "requirement",
  } as const;
  const step = {
    address: "dispatch://CORE-9/artifact/plan-md#b-t1",
    first_line: "Do the work.",
    issue: "CORE-9",
    kind: "plan_task",
  } as const;
  const text = "The child keeps its order.";
  const ruleLink = [
    "Every write keeps its order.",
    `/issues/CORE-9/conversation?conversation=tree&row=requirement%2F${RULE_ABOVE}`,
  ] as const;
  expect(
    servedAbove(treeNode({ id: IDS.r1, kind: "requirement", serves_above: [rule], text }))
  ).toEqual([ruleLink]);
  expect(
    servedAbove(treeNode({ id: IDS.r1, kind: "requirement", serves_above: [step], text }))
  ).toEqual([["Do the work.", "/issues/CORE-9/artifacts/plan-md#b-t1"]]);
  expect(servedAbove(treeNode({ id: IDS.c1, kind: "check", serves_above: [rule], text }))).toEqual([
    ruleLink,
  ]);
  expect(servedAbove(treeNode({ id: IDS.r1, kind: "requirement", text }))).toEqual([]);
});

test("what a node serves above its issue reads struck once it is removed, and says only that much where the reader may not read it", () => {
  const text = "The child keeps its order.";
  const removed = {
    address: `dispatch://requirement/${RULE_ABOVE}`,
    first_line: "Every write keeps its order.",
    issue: "CORE-9",
    kind: "requirement",
    removed: true,
  } as const;
  const view = drawnRow(
    [treeNode({ id: IDS.r1, kind: "requirement", serves_above: [removed], text })],
    rowIdOf("requirement", IDS.r1)
  );
  try {
    expect(view.container.querySelector("[data-tree-above] a")?.className).toContain(
      "line-through"
    );
  } finally {
    view.unmount();
  }
  expect(
    servedAbove(treeNode({ id: IDS.r1, kind: "requirement", serves_above: [{}], text }))
  ).toEqual([[TREE_WORDS.hiddenAbove, null]]);
});

test("a decided question's margin says only that it is decided, never the chosen option, which it would cut", async () => {
  const asks = spyOn(api, "listIssueAsks").mockResolvedValue([]);
  try {
    const margin = await drawn(
      answered(treeNode({ author: [AGENT], id: IDS.q1, kind: "ask", text: "Which order?" }), {
        selected: ["A rather long option that the margin cannot hold"],
      }),
      (node) => <NoTooltips>{node}</NoTooltips>,
      "[data-tree-margin]"
    );
    expect(margin).toBe("decided");
  } finally {
    asks.mockRestore();
  }
});

test("an option's description stands on its line after its label, and the option's accessible name holds both, as the ask card's does", async () => {
  const node = treeNode({ author: [AGENT], id: IDS.q1, kind: "ask", text: "When do we meet?" });
  const [ask] = sampleAsks([node]);
  if (ask === undefined) throw new Error("the fixture made no ask");
  const shaped = {
    ...ask,
    options: [{ description: "09:00 in my time zone", label: "Morning" }, { label: "Evening" }],
  };
  const asks = spyOn(api, "listIssueAsks").mockResolvedValue([shaped]);
  const thread = spyOn(api, "getAsk").mockResolvedValue(askReadOf([shaped], shaped.id) as never);
  try {
    const found = await drawn(
      node,
      (row) => <NoTooltips>{row}</NoTooltips>,
      (container) => {
        const radios = within(container);
        const morning = radios.queryAllByRole("radio", { name: "Morning 09:00 in my time zone" });
        if (morning.length === 0) return "";
        const evening = radios.queryAllByRole("radio", { name: "Evening" });
        const line = morning[0]
          ?.closest("label")
          ?.querySelector("[data-ask-option-description]")?.textContent;
        return `${morning.length},${evening.length},${line ?? ""}`;
      },
      true
    );
    expect(found).toBe("1,1, 09:00 in my time zone");
  } finally {
    asks.mockRestore();
    thread.mockRestore();
  }
});

test("an agent is named by its session's title, and an agent with no title is called an agent, never by its id", async () => {
  const agents = spyOn(api, "listAgents").mockResolvedValue([]);
  const states = spyOn(api, "listAgentStates").mockResolvedValue([] as never);
  const asks = spyOn(api, "listIssueAsks").mockResolvedValue([]);
  try {
    const page = (node: ReactNode) => <NoTooltips>{node}</NoTooltips>;
    const untitled = await byLine(AGENT, page);
    expect(untitled).toContain("An agent");
    expect(untitled).not.toContain("session:");
    const titled = await byLine({ ...AGENT, origin: { session_title: "Architect" } }, page);
    expect(titled).toContain("Architect");
    const bare = await byLine(AGENT, (node) => node);
    expect(bare).toContain("session:");
  } finally {
    agents.mockRestore();
    states.mockRestore();
    asks.mockRestore();
  }
});

test("a post and an answer carry no kind word, in the margin or on a narrow screen; a requirement carries its word in both", () => {
  const post = treeNode({ id: "c-plain", kind: "comment", text: "A plain thought." });
  const question = answered(treeNode({ id: IDS.q1, kind: "ask", text: "Which order?" }), {
    text: "The order of writing.",
  });
  const requirement = treeNode(
    { id: IDS.r1, kind: "requirement", text: "Rows keep the order they were written in." },
    post
  );
  expect(kindWords([post], rowIdOf("comment", "c-plain"))).toEqual(["", 0]);
  expect(kindWords([question], answerRowId(rowIdOf("ask", IDS.q1)))).toEqual(["", 0]);
  expect(kindWords([post, requirement], rowIdOf("requirement", IDS.r1))).toEqual([
    "requirement",
    1,
  ]);
});

function boxPaint(nodes: ConversationNode[], id: string, selected: boolean): string[] {
  const view = drawnRow(nodes, id, selected);
  try {
    const item = view.container.querySelector('[role="treeitem"]');
    if (item === null) throw new Error(`row ${id} drew no tree item`);
    return [...item.classList].filter((name) =>
      /^(bg-|ring|shadow-|border|outline-(?!none$))/.test(name)
    );
  } finally {
    view.unmount();
  }
}

test("a requirement, a check and a post carry no fill across the row; only the selected row has one, quiet and with no ring", () => {
  const nodes = sampleNodes();
  const rows = {
    check: rowIdOf("check", IDS.c1),
    post: rowIdOf("comment", IDS.post),
    requirement: rowIdOf("requirement", IDS.r1),
  };
  for (const [kind, id] of Object.entries(rows)) {
    expect(boxPaint(nodes, id, false), `the ${kind} row, not selected`).toEqual([]);
    expect(boxPaint(nodes, id, true), `the ${kind} row, selected`).toEqual(["bg-page-selected"]);
  }
});

test("a question whose resolution is null stands open, and a resolution whose parts have the wrong shape closes it with only those parts left out", () => {
  const id = rowIdOf("ask", IDS.q2);
  const question = treeNode({ id: IDS.q2, kind: "ask", text: "Which order?" });
  const closedBy = (resolution: unknown) => {
    const view = drawnRow([{ ...question, resolution } as unknown as ConversationNode], id);
    try {
      const closed = view.container.querySelector("[data-tree-closed]");
      return {
        kind: closed?.getAttribute("data-tree-closed"),
        reason: view.container.querySelector("[data-tree-reason]"),
        words: closed?.textContent,
      };
    } finally {
      view.unmount();
    }
  };
  const asks = spyOn(api, "listIssueAsks").mockResolvedValue([]);
  try {
    expect(closedBy(null)).toEqual({ kind: undefined, reason: null, words: undefined });
    expect(closedBy({ at: null, by: null, kind: "declined", reason: null })).toEqual({
      kind: "declined",
      reason: null,
      words: TREE_WORDS.closed.declined,
    });
    expect(closedBy({ at: 5, by: { id: 3 }, kind: {}, reason: ["no"] })).toEqual({
      kind: "resolved",
      reason: null,
      words: TREE_WORDS.closed.resolved,
    });
  } finally {
    asks.mockRestore();
  }
});

test("an answer whose author has the wrong shape shows its time and words and no name", async () => {
  const question = treeNode({ id: IDS.q2, kind: "ask", text: "Which order?" });
  const node = {
    ...question,
    answer: { at: "2026-12-20T11:00:00Z", by: null, selected: [], text: "Oldest first." },
  } as unknown as ConversationNode;
  const asks = spyOn(api, "listIssueAsks").mockResolvedValue([]);
  const view = drawnRow([node], answerRowId(rowIdOf("ask", IDS.q2)));
  try {
    const by = view.container.querySelector('[data-tree-field="by"]');
    expect(by?.querySelector("time")).not.toBeNull();
    expect(by?.textContent).not.toContain("·");
    expect(by?.textContent?.trim()).toBe(by?.querySelector("time")?.textContent?.trim());
    await waitFor(() => expect(view.container.textContent).toContain("Oldest first."));
  } finally {
    view.unmount();
    asks.mockRestore();
  }
});

const QUOTED = "Read this before the morning run.";

for (const [what, node, offered] of [
  ["a post", treeNode({ id: IDS.post, kind: "comment", text: QUOTED }), true],
  ["an answered question", answered(treeNode({ id: IDS.q1, kind: "ask", text: QUOTED })), true],
  ["a question with no answer", treeNode({ id: IDS.q1, kind: "ask", text: QUOTED }), false],
  ["a message", treeNode({ id: "m-1", kind: "message", text: QUOTED }), false],
] as const) {
  test(`words selected in ${what} are ${offered ? "" : "not "}offered for a quote`, async () => {
    const asks = spyOn(api, "listIssueAsks").mockResolvedValue([]);
    const view = drawnRow([node], rowIdOf(node.kind, node.id), false, true);
    try {
      const words = await waitFor(() => within(view.container).getByText(QUOTED));
      window.getSelection()?.selectAllChildren(words);
      expect(quotableSelection() !== null).toBe(offered);
    } finally {
      window.getSelection()?.removeAllRanges();
      view.unmount();
      asks.mockRestore();
    }
  });
}
