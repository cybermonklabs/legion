import { afterEach, beforeAll, beforeEach, expect, test } from "bun:test";
import { waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http } from "msw";

import { answerRequests } from "../../../__tests__/network";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import { answerRowId } from "../assemble";
import type { ConversationNode } from "../conversation-wire";
import { rowIdOf } from "../row-id";
import { answered, KEY, READER, treeNode } from "../tree-fixtures";
import { TREE_WORDS } from "../tree-words";
import {
  drawView,
  LONG_REQUIREMENT,
  refuseReads,
  VIEW_IDS,
  VIEW_ROWS,
  viewNodes,
  wordsOf as words,
} from "./view-fixtures";
import { VIEW_WORDS } from "./view-words";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

let restore = (): void => {};
beforeEach(() => {
  restore = refuseReads();
});
afterEach(() => restore());

test("the Spec lists the accepted and waiting requirements in the tree's order and leaves the rejected one out", () => {
  const view = drawView("spec");
  try {
    expect(view.ids("data-view-requirement")).toEqual([
      VIEW_ROWS.r1,
      VIEW_ROWS.r2,
      VIEW_ROWS.r3,
      VIEW_ROWS.r4,
    ]);
    expect(words(view.container)).not.toContain("a table of their own");
  } finally {
    view.unmount();
  }
});

test("a requirement's words are drawn whole, every paragraph and the last sentence", async () => {
  const view = drawView("spec");
  try {
    const requirement = view.part("data-view-requirement", VIEW_ROWS.r1);
    for (const paragraph of LONG_REQUIREMENT.split("\n\n")) {
      await waitFor(() => expect(words(requirement)).toContain(paragraph));
    }
  } finally {
    view.unmount();
  }
});

test("beside a requirement stand the person's words that caused it under the question they answer, each with a link that opens its own place", async () => {
  const view = drawView("spec");
  try {
    const source = view.part("data-view-source", VIEW_ROWS.answer1);
    expect(words(source)).toContain("Under the answer");
    expect(words(source)).toContain(
      "I want to see the words that asked for each requirement without opening a second page."
    );
    expect(words(view.part("data-view-source", VIEW_ROWS.post))).toContain(
      "A check that nobody can make fail is worth nothing to me."
    );
    const user = userEvent.setup();
    for (const id of [VIEW_ROWS.q1, VIEW_ROWS.answer1]) {
      const link = source.querySelector<HTMLAnchorElement>(`a[data-view-open="${id}"]`);
      if (link === null) throw new Error(`the source has no link to ${id}`);
      await user.click(link);
    }
    expect(view.opened).toEqual([VIEW_ROWS.q1, VIEW_ROWS.answer1]);
  } finally {
    view.unmount();
  }
});

test("what a source answers is struck through when nobody holds it any more, and so are a source's own words", () => {
  const nodes = viewNodes();
  const question = nodes.find((node) => node.id === VIEW_IDS.q1);
  if (question === undefined) throw new Error("the fixture holds no first question");
  const rejected = treeNode(
    {
      id: "6f2d8b14-9a37-4c05-b8e1-2d7c4a9f3e60",
      kind: "requirement",
      made_at: "2026-12-20T13:00:00Z",
      state: "rejected",
      text: "A reader gets one reminder at most in any hour.",
    },
    question
  );
  const reason = treeNode(
    {
      author: [READER],
      id: "c-view-reason",
      kind: "comment",
      made_at: "2026-12-20T13:10:00Z",
      text: "One an hour is too many for a reader who is away.",
    },
    rejected
  );
  const fromReason = treeNode(
    {
      id: "3c8e1a57-6b92-4d40-a7f3-9e5b2d1c8f06",
      kind: "requirement",
      made_at: "2026-12-20T13:20:00Z",
      state: "settled",
      text: "A reader who is away gets no reminder until they are back.",
    },
    reason
  );
  const deleted = treeNode({
    author: [READER],
    id: "c-view-deleted",
    kind: "comment",
    made_at: "2026-12-22T09:00:00Z",
    state: "deleted",
    text: "Send the reminder by mail as well.",
  });
  const fromDeleted = treeNode(
    {
      id: "a4d7f2c9-1e58-4b36-9c0a-5f8e3b7d2a14",
      kind: "requirement",
      made_at: "2026-12-22T09:05:00Z",
      state: "settled",
      text: "A reminder goes out by mail too.",
    },
    deleted
  );
  const view = drawView("spec", {
    nodes: [...nodes, rejected, reason, fromReason, deleted, fromDeleted],
  });
  try {
    const source = view.part("data-view-source", rowIdOf("comment", reason.id));
    const asked = source.querySelector<HTMLElement>(
      `[data-view-asked="${rowIdOf("requirement", rejected.id)}"]`
    );
    if (asked === null) throw new Error("the source draws no line of what it answers");
    expect(words(asked)).toContain("A reader gets one reminder at most in any hour.");
    expect(asked.className).toContain("line-through");
    const said = view.part("data-view-source", rowIdOf("comment", deleted.id));
    expect(words(said)).toContain("Send the reminder by mail as well.");
    expect(said.querySelector(".line-through")).not.toBeNull();
    const standing = view.part("data-view-source", VIEW_ROWS.answer1);
    expect(standing.querySelector(".line-through")).toBeNull();
    expect(source.querySelector("[data-view-asked] ~ * .line-through")).toBeNull();
  } finally {
    view.unmount();
  }
});

test("a statement under a rejected one stands beside the answer above both, not beside the rejected words", () => {
  const nodes = viewNodes();
  const question = nodes.find((node) => node.id === VIEW_IDS.q1);
  if (question === undefined) throw new Error("the fixture holds no first question");
  const rejected = treeNode(
    {
      id: "6f2d8b14-9a37-4c05-b8e1-2d7c4a9f3e60",
      kind: "requirement",
      made_at: "2026-12-20T13:00:00Z",
      state: "rejected",
      text: "A reader gets one reminder at most in any hour.",
    },
    question
  );
  const under = treeNode(
    {
      id: "a4d7f2c9-1e58-4b36-9c0a-5f8e3b7d2a14",
      kind: "requirement",
      made_at: "2026-12-20T13:30:00Z",
      state: "settled",
      text: "A reminder names the question it is about.",
    },
    rejected
  );
  const view = drawView("spec", { nodes: [...nodes, rejected, under] });
  try {
    expect(view.ids("data-view-source")).not.toContain(rowIdOf("requirement", rejected.id));
    expect(words(view.container)).not.toContain("one reminder at most");
  } finally {
    view.unmount();
  }
});

function sourcesAnswer(nodes: ConversationNode[]): ConversationNode[] {
  return nodes.map((node) =>
    node.id === VIEW_IDS.r2 ? ({ ...node, informed_by: [] } as ConversationNode) : node
  );
}

test("two statements with the same decisions share one block beside them, each decision drawn once", () => {
  const view = drawView("spec", { nodes: sourcesAnswer(viewNodes()) });
  try {
    expect(view.ids("data-view-source")).toEqual([
      VIEW_ROWS.answer1,
      VIEW_ROWS.answer2,
      VIEW_ROWS.constraint,
      VIEW_ROWS.post,
    ]);
    expect(view.container.querySelectorAll("[class*='view:col-start-2']").length).toBe(3);
  } finally {
    view.unmount();
  }
});

test("each group reads statement first: its statements, then each of their decisions in order after the last", () => {
  const view = drawView("spec");
  try {
    const parts = [
      ...view.container.querySelectorAll("[data-view-requirement], [data-view-source]"),
    ].map(
      (each) =>
        each.getAttribute("data-view-requirement") ??
        `source ${each.getAttribute("data-view-source")}`
    );
    expect(parts).toEqual([
      VIEW_ROWS.r1,
      `source ${VIEW_ROWS.answer1}`,
      VIEW_ROWS.r2,
      `source ${VIEW_ROWS.answer1}`,
      `source ${VIEW_ROWS.answer2}`,
      VIEW_ROWS.r3,
      `source ${VIEW_ROWS.answer2}`,
      `source ${VIEW_ROWS.constraint}`,
      VIEW_ROWS.r4,
      `source ${VIEW_ROWS.post}`,
    ]);
  } finally {
    view.unmount();
  }
});

test("each statement keeps a link to each of its further decisions at its own end, before the next statement, also where two share one block", () => {
  const further = [
    `dispatch://${KEY}/ask/${VIEW_IDS.q2}`,
    `dispatch://${KEY}/comment/${VIEW_IDS.post}`,
  ];
  const nodes = viewNodes().map((node) =>
    node.id === VIEW_IDS.r1 || node.id === VIEW_IDS.r2
      ? ({ ...node, informed_by: further } as ConversationNode)
      : node
  );
  const view = drawView("spec", { nodes });
  try {
    const order = [
      ...view.container.querySelectorAll("[data-view-requirement], [data-view-informed]"),
    ].map(
      (each) =>
        each.getAttribute("data-view-requirement") ??
        `link ${each.getAttribute("data-view-informed")}`
    );
    expect(order).toEqual([
      VIEW_ROWS.r1,
      `link ${VIEW_ROWS.answer2}`,
      `link ${VIEW_ROWS.post}`,
      VIEW_ROWS.r2,
      `link ${VIEW_ROWS.answer2}`,
      `link ${VIEW_ROWS.post}`,
      VIEW_ROWS.r3,
      `link ${VIEW_ROWS.constraint}`,
      VIEW_ROWS.r4,
    ]);
    for (const statement of [VIEW_ROWS.r1, VIEW_ROWS.r2]) {
      expect(view.ids("data-view-informed", view.part("data-view-requirement", statement))).toEqual(
        [VIEW_ROWS.answer2, VIEW_ROWS.post]
      );
    }
    expect(view.ids("data-view-source").slice(0, 3)).toEqual([
      VIEW_ROWS.answer1,
      VIEW_ROWS.answer2,
      VIEW_ROWS.post,
    ]);
  } finally {
    view.unmount();
  }
});

test("an answered ask that a statement cites in its own words stands beside it in full, and the statement grows no second link for it", async () => {
  answerRequests(
    http.get("/api/v1/asks/:id", () =>
      Response.json({ code: "NOT_FOUND", error: "no such ask" }, { status: 404 })
    )
  );
  const nodes = viewNodes().map((node) =>
    node.id === VIEW_IDS.r1
      ? ({
          ...node,
          text: `${node.text} As dispatch://${KEY}/ask/${VIEW_IDS.q2} says.`,
        } as ConversationNode)
      : node
  );
  const view = drawView("spec", { nodes });
  try {
    const parts = [
      ...view.container.querySelectorAll("[data-view-requirement], [data-view-source]"),
    ].map(
      (each) =>
        each.getAttribute("data-view-requirement") ??
        `source ${each.getAttribute("data-view-source")}`
    );
    expect(parts.slice(0, 4)).toEqual([
      VIEW_ROWS.r1,
      VIEW_ROWS.r2,
      `source ${VIEW_ROWS.answer1}`,
      `source ${VIEW_ROWS.answer2}`,
    ]);
    const beside = view.part("data-view-source", VIEW_ROWS.answer2);
    await waitFor(() =>
      expect(words(beside)).toContain(
        "On a wide screen, should a requirement and its source stand side by side?"
      )
    );
    expect(words(beside.querySelector("[data-view-chosen]") ?? beside).trim()).toBe("Side by side");
    expect(
      view.ids("data-view-informed", view.part("data-view-requirement", VIEW_ROWS.r1))
    ).toEqual([]);
    expect(
      view.ids("data-view-informed", view.part("data-view-requirement", VIEW_ROWS.r2))
    ).toEqual([VIEW_ROWS.answer2]);
  } finally {
    view.unmount();
  }
});

test("beside a statement under only an agent's post or an open question the Spec keeps that row, and a statement with nothing above has no block at all", () => {
  const agentPost = treeNode({
    id: "c-agent-top",
    kind: "comment",
    made_at: "2026-12-20T09:00:00Z",
    text: "Here is a plan for the reminders.",
  });
  const open = treeNode({
    id: "a-open",
    kind: "ask",
    made_at: "2026-12-20T09:30:00Z",
    text: "Should a reminder repeat?",
  });
  const underAgent = treeNode(
    {
      id: "3f0c8e21-6b47-4d95-a1e3-7c2b9d5f8a10",
      kind: "requirement",
      made_at: "2026-12-20T09:10:00Z",
      state: "settled",
      text: "A reminder goes out once.",
    },
    agentPost
  );
  const underOpen = treeNode(
    {
      id: "7a5d2c94-1e38-4f60-b9c7-4d1e8a3f6b25",
      kind: "requirement",
      made_at: "2026-12-20T09:40:00Z",
      state: "settled",
      text: "A reminder repeats after a day.",
    },
    open
  );
  const alone = treeNode({
    id: "c2e9b716-4d83-4a05-9f12-8b6c3e7d1a94",
    kind: "requirement",
    made_at: "2026-12-20T10:00:00Z",
    state: "settled",
    text: "A reminder names its issue.",
  });
  const view = drawView("spec", { nodes: [agentPost, underAgent, open, underOpen, alone] });
  try {
    expect(view.ids("data-view-requirement")).toEqual([
      rowIdOf("requirement", underAgent.id),
      rowIdOf("requirement", underOpen.id),
      rowIdOf("requirement", alone.id),
    ]);
    expect(view.ids("data-view-source")).toEqual([
      rowIdOf("comment", agentPost.id),
      rowIdOf("ask", open.id),
    ]);
    expect(view.container.querySelectorAll("[class*='view:col-start-2']").length).toBe(2);
  } finally {
    view.unmount();
  }
});

const question = answered(treeNode({ id: "a-first", kind: "ask", text: "Where does it go?" }), {
  text: "To the log.",
});
const madeAt = "2026-12-20T12:00:00Z";
const between = treeNode(
  { id: "a-between", kind: "ask", made_at: madeAt, text: "And after a failure?" },
  question
);
const requirement = (id: string, parent: ConversationNode = question): ConversationNode =>
  treeNode({ id, kind: "requirement", made_at: madeAt, text: `Rule ${id}.` }, parent);
const read = requirement("read");
const other = requirement("other");
const first = requirement("first");
const under = requirement("under", between);

test.each<[string, ConversationNode[], ConversationNode[], string[]]>([
  [
    "another one of its group moves above the question before them",
    [between, under, read, other],
    [other, between, under, read],
    ["other", "under", "read"],
  ],
  [
    "one is written above the question before its group",
    [between, under, read, other],
    [first, between, under, read, other],
    ["first", "under", "read", "other"],
  ],
  [
    "the only one above the question before its group is rejected",
    [first, between, under, read, other],
    [{ ...first, state: "gone" }, between, under, read, other],
    ["under", "read", "other"],
  ],
  [
    "the first one of its group is rejected",
    [other, read],
    [{ ...other, state: "gone" }, read],
    ["read"],
  ],
])(
  "a requirement of the Spec and the words that caused it are not drawn new when %s",
  (_what, before, after, order) => {
    const view = drawView("spec", { nodes: [question, ...before] });
    try {
      const answer = answerRowId(rowIdOf("ask", question.id));
      const drawn = new Map(
        [...view.container.querySelectorAll("[data-view-requirement]")].map((each) => [
          each.getAttribute("data-view-requirement"),
          each,
        ])
      );
      const words = view.part("data-view-source", answer);
      view.redraw([question, ...after]);
      const ids = order.map((id) => rowIdOf("requirement", id));
      expect(view.ids("data-view-requirement")).toEqual(ids);
      const drawnNew = ids.filter(
        (id) => drawn.has(id) && drawn.get(id) !== view.part("data-view-requirement", id)
      );
      expect(drawnNew).toEqual([]);
      expect(view.part("data-view-source", answer)).toBe(words);
    } finally {
      view.unmount();
    }
  }
);

test("a further answer that informed a statement stands beside it in full: its question, what was chosen and what was said, with a link that opens its place", async () => {
  const view = drawView("spec");
  try {
    const beside = view.part("data-view-source", VIEW_ROWS.answer2);
    await waitFor(() =>
      expect(words(beside)).toContain(
        "Side by side on a desktop, one under the other on the folding phone."
      )
    );
    expect(words(beside)).toContain(
      "On a wide screen, should a requirement and its source stand side by side?"
    );
    expect(words(beside.querySelector("[data-view-chosen]") ?? beside).trim()).toBe("Side by side");
    const link = beside.querySelector<HTMLAnchorElement>(
      `a[data-view-open="${VIEW_ROWS.answer2}"]`
    );
    if (link === null) throw new Error("the decision has no link to its place");
    await userEvent.setup().click(link);
    expect(view.opened).toEqual([VIEW_ROWS.answer2]);
    expect(
      view.ids("data-view-informed", view.part("data-view-requirement", VIEW_ROWS.r2))
    ).toEqual([VIEW_ROWS.answer2]);
  } finally {
    view.unmount();
  }
});

test("a further answer that informed a requirement is one line under it: the chosen words, as a link that opens its place", async () => {
  const view = drawView("spec");
  try {
    const requirement = view.part("data-view-requirement", VIEW_ROWS.r2);
    expect(view.ids("data-view-informed", requirement)).toEqual([VIEW_ROWS.answer2]);
    const informed = view.part("data-view-informed", VIEW_ROWS.answer2);
    expect(words(informed).trim()).toBe("Side by side");
    const link = informed.querySelector<HTMLAnchorElement>(
      `a[data-view-open="${VIEW_ROWS.answer2}"]`
    );
    if (link === null) throw new Error("the further source has no link to its place");
    await userEvent.setup().click(link);
    expect(view.opened).toEqual([VIEW_ROWS.answer2]);
    expect(
      view.ids("data-view-informed", view.part("data-view-requirement", VIEW_ROWS.r1))
    ).toEqual([]);
  } finally {
    view.unmount();
  }
});

test("a further source with no choice stands beside its statement with all its words, not a cut line", async () => {
  const view = drawView("spec");
  try {
    const beside = view.part("data-view-source", VIEW_ROWS.constraint);
    await waitFor(() => expect(words(beside)).toContain("under their eyes"));
    expect(words(beside)).toContain("Nothing on the page moves when a row is accepted.");
    const link = beside.querySelector<HTMLAnchorElement>(
      `a[data-view-open="${VIEW_ROWS.constraint}"]`
    );
    if (link === null) throw new Error("the decision has no link to its place");
    await userEvent.setup().click(link);
    expect(view.opened).toEqual([VIEW_ROWS.constraint]);
  } finally {
    view.unmount();
  }
});

test("a further source whose words link to a row of the tree reads that row's words, not its address", async () => {
  const nodes = viewNodes().map((node) =>
    node.id === VIEW_IDS.constraint
      ? { ...node, text: `Same rule as dispatch://requirement/${VIEW_IDS.r2}` }
      : node
  );
  const view = drawView("spec", { nodes });
  try {
    const beside = view.part("data-view-source", VIEW_ROWS.constraint);
    await waitFor(() =>
      expect(words(beside)).toContain(
        "The Spec shows beside each requirement the person's words that caused it."
      )
    );
    expect(words(beside)).not.toContain("dispatch://");
    const bullet = view.part("data-view-requirement", VIEW_ROWS.r3);
    expect(bullet.innerHTML).not.toContain("dispatch://requirement/");
  } finally {
    view.unmount();
  }
});

test("a proposed requirement says it waits at the end of its count line, with or without a check: for the reader who may settle it, and as Proposed for every other reader, in the waiting colour; an accepted one says neither", () => {
  const unchecked = viewNodes().filter((node) => node.id !== VIEW_IDS.c1);
  for (const [maySettle, said] of [
    [true, TREE_WORDS.waits],
    [false, "Proposed"],
  ] as const) {
    for (const [nodes, count] of [
      [viewNodes(), 1],
      [unchecked, 0],
    ] as const) {
      const view = drawView("spec", { maySettle, nodes: [...nodes] });
      try {
        const statement = view.part("data-view-requirement", VIEW_ROWS.r1);
        const marks = statement.querySelectorAll("[data-view-waits]");
        expect(marks).toHaveLength(1);
        const line = marks[0]?.closest("[data-view-check-count]");
        expect(line?.getAttribute("data-view-check-count")).toBe(String(count));
        expect(line?.textContent?.startsWith(VIEW_WORDS.checkCount(count))).toBe(true);
        expect(line?.textContent?.endsWith(` · ${said}`)).toBe(true);
        expect(marks[0]?.querySelector(".text-page-waiting-text")).not.toBeNull();
        expect(
          view.part("data-view-requirement", VIEW_ROWS.r2).querySelector("[data-view-waits]")
        ).toBeNull();
      } finally {
        view.unmount();
      }
    }
  }
});

test("with no requirement in the tree the Spec says so", () => {
  const view = drawView("spec", {
    nodes: viewNodes().filter((node) => node.kind !== "requirement"),
  });
  try {
    expect(view.ids("data-view-requirement")).toEqual([]);
    expect(words(view.container)).toContain(VIEW_WORDS.noRequirements);
  } finally {
    view.unmount();
  }
});

test("a link to a place carries the row's address, a plain click opens it here, and a modified click is the browser's", () => {
  const view = drawView("spec", { hrefOf: (row) => `/issues/CORE-1/conversation?row=${row}` });
  const leftToBrowser: boolean[] = [];
  const record = (event: Event): void => {
    leftToBrowser.push(!event.defaultPrevented);
    event.preventDefault();
  };
  window.addEventListener("click", record);
  try {
    const link = view
      .part("data-view-source", VIEW_ROWS.answer1)
      .querySelector<HTMLAnchorElement>(`a[data-view-open="${VIEW_ROWS.answer1}"]`);
    if (link === null) throw new Error("the source has no link to its place");
    expect(link.getAttribute("href")).toBe(`/issues/CORE-1/conversation?row=${VIEW_ROWS.answer1}`);
    link.dispatchEvent(new MouseEvent("click", { bubbles: true, button: 0, cancelable: true }));
    link.dispatchEvent(
      new MouseEvent("click", { bubbles: true, button: 0, cancelable: true, ctrlKey: true })
    );
    link.dispatchEvent(
      new MouseEvent("click", { bubbles: true, button: 0, cancelable: true, metaKey: true })
    );
    expect(view.opened).toEqual([VIEW_ROWS.answer1]);
    expect(leftToBrowser).toEqual([false, true, true]);
  } finally {
    window.removeEventListener("click", record);
    view.unmount();
  }
});
