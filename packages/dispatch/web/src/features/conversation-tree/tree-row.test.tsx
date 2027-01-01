import { expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, type RenderResult, render, waitFor, within } from "@testing-library/react";

import type { ReactNode } from "react";

import { api } from "../../api/client";
import type { DisplayTree } from "../../api/types";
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
  READER,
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
  answering = false,
  menuOpen = false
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
          menuOpen={menuOpen}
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
  mayWrite = false,
  menuOpen = false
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
          menuOpen={menuOpen}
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

const menuHead = (): string => document.querySelector("[data-tree-menu-head]")?.textContent ?? "";

function namedInMenu(author: typeof AGENT, wrap: (node: ReactNode) => ReactNode): Promise<string> {
  return drawn(
    treeNode({ author: [author], id: IDS.q1, kind: "ask", text: "Which order?" }),
    wrap,
    menuHead,
    false,
    true
  );
}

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

test("an agent is named in a row's menu by its session's title, and an agent with no title is called an agent, never by its id", async () => {
  const agents = spyOn(api, "listAgents").mockResolvedValue([]);
  const states = spyOn(api, "listAgentStates").mockResolvedValue([] as never);
  const asks = spyOn(api, "listIssueAsks").mockResolvedValue([]);
  try {
    const page = (node: ReactNode) => <NoTooltips>{node}</NoTooltips>;
    const untitled = await namedInMenu(AGENT, page);
    expect(untitled).toContain("An agent");
    expect(untitled).not.toContain("session:");
    const titled = await namedInMenu({ ...AGENT, origin: { session_title: "Architect" } }, page);
    expect(titled).toContain("Architect");
    const bare = await namedInMenu(AGENT, (node) => node);
    expect(bare).toContain("session:");
  } finally {
    agents.mockRestore();
    states.mockRestore();
    asks.mockRestore();
  }
});

const FIT_STEPS = ["dot", "tight", "kind", "when", "whom", "who"];

test("a by line fits its words again when a note joins them, and a draw of the same words measures nothing", async () => {
  const agents = spyOn(api, "listAgents").mockResolvedValue([]);
  const states = spyOn(api, "listAgentStates").mockResolvedValue([] as never);
  const asks = spyOn(api, "listIssueAsks").mockResolvedValue([]);
  const lineMeasures: string[] = [];
  const rect = spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function (
    this: HTMLElement
  ) {
    if (this.dataset.treeField === "by") {
      lineMeasures.push(this.textContent ?? "");
      return new DOMRect(0, 0, 500, 20);
    }
    return new DOMRect(0, 0, (this.textContent ?? "").length * 10, 20);
  });
  const node = treeNode({ author: [AGENT], id: IDS.q1, kind: "ask", text: "Which order?" });
  const row = assembleTree([node]).rows.get(rowIdOf("ask", node.id));
  if (row === undefined) throw new Error("the tree holds no question row");
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const item = (note: string | undefined) => (
    <QueryClientProvider client={client}>
      <TreeRowItem
        answering={false}
        asked={false}
        depth={0}
        draft=""
        editing={false}
        folded={false}
        hands={HANDS}
        here={false}
        issueKey="CORE-1"
        maySettle={false}
        mayWrite={false}
        menuItems={[]}
        menuOpen={false}
        near={NO_NEAR_CARDS}
        note={note}
        parentNode={null}
        pending={false}
        position={1}
        row={row}
        selected={false}
        serves={[]}
        siblings={1}
        tabStop
      />
    </QueryClientProvider>
  );
  const note =
    "The server refused this write because the row changed under it, so nothing of it was kept.";
  const view = render(item(undefined));
  try {
    const steps = () =>
      FIT_STEPS.filter((step) =>
        view.container.querySelector('[data-tree-field="by"]')?.hasAttribute(`data-fit-${step}`)
      );
    await act(async () => {});
    const bare = steps();
    view.rerender(item(note));
    await act(async () => {});
    const noted = steps();
    const measured = lineMeasures.length;
    view.rerender(item(note));
    await act(async () => {});
    expect({ again: lineMeasures.length - measured, bare, noted }).toEqual({
      again: 0,
      bare: [],
      noted: FIT_STEPS,
    });
  } finally {
    view.unmount();
    rect.mockRestore();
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

function paragraphTree(text: string): DisplayTree {
  return { content: [{ content: [{ text, type: "text" }], type: "paragraph" }], type: "doc" };
}

test("a chosen label and a closing reason are drawn from the trees that the answer brought, a part of a wrong shape beside them too", async () => {
  const question = treeNode({ id: IDS.q2, kind: "ask", text: "Which order?" });
  const asks = spyOn(api, "listIssueAsks").mockResolvedValue([]);
  const drawn = async (parts: unknown, id: string, selector: string) => {
    const view = drawnRow([{ ...question, ...(parts as object) } as ConversationNode], id);
    try {
      await waitFor(() =>
        expect(view.container.querySelector(selector)?.textContent).toContain("the tree")
      );
      return view.container.querySelector(selector)?.textContent;
    } finally {
      view.unmount();
    }
  };
  const id = rowIdOf("ask", IDS.q2);
  try {
    for (const by of [{ id: "alice", kind: "user" }, null]) {
      const at = "2026-12-20T11:00:00Z";
      const answer = {
        at,
        by,
        first_at: at,
        selected: ["one", "two"],
        selected_trees: [paragraphTree("One of the tree"), paragraphTree("two of the tree")],
        text: null,
      };
      expect(await drawn({ answer }, answerRowId(id), "[data-tree-answer-line]")).toBe(
        "One of the tree, two of the tree"
      );
      const resolution = {
        at,
        by,
        kind: "resolved",
        reason: "why",
        reason_tree: paragraphTree("Why, in the tree"),
      };
      expect(await drawn({ resolution }, id, "[data-tree-reason]")).toBe("Why, in the tree");
    }
  } finally {
    asks.mockRestore();
  }
});

test("an answer whose author has the wrong shape draws its words, and its menu's head its time and no name", async () => {
  const question = treeNode({ id: IDS.q2, kind: "ask", text: "Which order?" });
  const node = {
    ...question,
    answer: { at: "2026-12-20T11:00:00Z", by: null, selected: [], text: "Oldest first." },
  } as unknown as ConversationNode;
  const asks = spyOn(api, "listIssueAsks").mockResolvedValue([]);
  const view = drawnRow([node], answerRowId(rowIdOf("ask", IDS.q2)), false, false, true);
  try {
    const head = document.querySelector("[data-tree-menu-head]");
    const time = head?.querySelector("time")?.textContent ?? "";
    expect(time).not.toBe("");
    expect(head?.textContent).toBe(`${TREE_WORDS.kinds.answer} · ${time}`);
    expect(view.container.querySelector("[data-tree-fields]")?.textContent).toBe("");
    await waitFor(() => expect(view.container.textContent).toContain("Oldest first."));
  } finally {
    view.unmount();
    asks.mockRestore();
  }
});

test("no row draws a name or a time under its words, whoever wrote it; its menu's head says who wrote it and when, and who removed it and when", async () => {
  const bob = { id: "bob", kind: "user" } as const;
  const own = treeNode({ author: [READER], id: "c-own", kind: "comment", text: "My thought." });
  const theirs = treeNode({
    author: [bob],
    id: "c-theirs",
    kind: "comment",
    text: "Their thought.",
  });
  const removed = treeNode({
    author: [bob],
    deleted_at: "2026-12-20T12:00:00Z",
    deleted_by: READER,
    id: "c-removed",
    kind: "comment",
    state: "deleted",
    text: "A thought taken back.",
  });
  for (const [node, writer, under] of [
    [own, READER.id, ""],
    [theirs, bob.id, ""],
    [removed, bob.id, TREE_WORDS.states.deleted],
  ] as const) {
    const view = drawnRow([node], rowIdOf("comment", node.id), false, true, true);
    try {
      expect(view.container.querySelector("[data-tree-fields]")?.textContent, node.id).toBe(under);
      expect(
        view.container.querySelectorAll("time"),
        `${node.id}: no time on the row`
      ).toHaveLength(0);
      expect(view.container.textContent, `${node.id}: no name on the row`).not.toContain(writer);
      const head = document.querySelector("[data-tree-menu-head]");
      const [written, ending] = [...(head?.querySelectorAll("time") ?? [])].map(
        (time) => time.textContent ?? ""
      );
      expect(written, `${node.id}: the head says when it was written`).not.toBe("");
      expect(head?.firstChild?.textContent, node.id).toBe(TREE_WORDS.kinds.post);
      expect(head?.textContent, node.id).toStartWith(
        `${TREE_WORDS.kinds.post} · ${writer} · ${written}`
      );
      const ended = head?.querySelector("[data-tree-menu-ending]")?.textContent;
      expect(ended, node.id).toBe(
        node === removed
          ? `${TREE_WORDS.states.deleted} ${TREE_WORDS.by} ${READER.id} · ${ending}`
          : undefined
      );
    } finally {
      view.unmount();
    }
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
