import { afterEach, beforeAll, beforeEach, expect, test } from "bun:test";
import { waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import { rowIdOf } from "../assemble";
import { READER, treeNode } from "../tree-fixtures";
import { TREE_WORDS } from "../tree-words";
import {
  drawView,
  LONG_REQUIREMENT,
  refuseReads,
  VIEW_IDS,
  VIEW_ROWS,
  viewNodes,
  withChange,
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

test("beside a requirement stand the person's words that caused it, with a link that opens their place", async () => {
  const view = drawView("spec");
  try {
    const source = view.part("data-view-source", VIEW_ROWS.answer1);
    expect(words(source)).toContain("Under the answer");
    expect(words(source)).toContain(
      "I want to see the words that asked for each requirement without opening a second page."
    );
    const group = view.part("data-view-group", VIEW_ROWS.answer1);
    expect(view.ids("data-view-requirement", group)).toEqual([VIEW_ROWS.r1, VIEW_ROWS.r2]);
    expect(words(view.part("data-view-source", VIEW_ROWS.post))).toContain(
      "A check that nobody can make fail is worth nothing to me."
    );
    const link = source.querySelector<HTMLAnchorElement>(
      `a[data-view-open="${VIEW_ROWS.answer1}"]`
    );
    if (link === null) throw new Error("the source has no link to its place");
    await userEvent.setup().click(link);
    expect(view.opened).toEqual([VIEW_ROWS.answer1]);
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
  const underRejected = treeNode(
    {
      id: "a4d7f2c9-1e58-4b36-9c0a-5f8e3b7d2a14",
      kind: "requirement",
      made_at: "2026-12-20T13:30:00Z",
      state: "settled",
      text: "A reminder names the question it is about.",
    },
    rejected
  );
  const view = drawView("spec", { nodes: [...nodes, rejected, reason, fromReason, underRejected] });
  try {
    const source = view.part("data-view-source", rowIdOf("comment", reason.id));
    const asked = source.querySelector<HTMLElement>(
      `[data-view-asked="${rowIdOf("requirement", rejected.id)}"]`
    );
    if (asked === null) throw new Error("the source draws no line of what it answers");
    expect(words(asked)).toContain("A reader gets one reminder at most in any hour.");
    expect(asked.className).toContain("line-through");
    const said = view.part("data-view-source", rowIdOf("requirement", rejected.id));
    expect(words(said)).toContain("A reader gets one reminder at most in any hour.");
    expect(said.querySelector(".line-through")).not.toBeNull();
    const standing = view.part("data-view-source", VIEW_ROWS.answer1);
    expect(standing.querySelector(".line-through")).toBeNull();
    expect(source.querySelector("[data-view-asked] ~ * .line-through")).toBeNull();
  } finally {
    view.unmount();
  }
});

test("two requirements caused by one answer share its words, drawn once", () => {
  const view = drawView("spec");
  try {
    expect(view.ids("data-view-source")).toEqual([
      VIEW_ROWS.answer1,
      VIEW_ROWS.answer2,
      VIEW_ROWS.post,
    ]);
  } finally {
    view.unmount();
  }
});

test("a group reads requirement first: its requirements, then the one source that caused them after the last", () => {
  const view = drawView("spec");
  try {
    const group = view.part("data-view-group", VIEW_ROWS.answer1);
    const parts = [...group.querySelectorAll("[data-view-requirement], [data-view-source]")].map(
      (each) =>
        each.getAttribute("data-view-requirement") ??
        `source ${each.getAttribute("data-view-source")}`
    );
    expect(parts).toEqual([VIEW_ROWS.r1, VIEW_ROWS.r2, `source ${VIEW_ROWS.answer1}`]);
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

test("a further source with no choice is one line of its first words, and its whole words stand only where it is the parent", async () => {
  const view = drawView("spec");
  try {
    const informed = view.part("data-view-informed", VIEW_ROWS.constraint);
    expect(words(informed)).toContain("Nothing on the page moves when a row is accepted.");
    expect(words(informed)).not.toContain("under their eyes");
    const link = informed.querySelector<HTMLAnchorElement>(
      `a[data-view-open="${VIEW_ROWS.constraint}"]`
    );
    if (link === null) throw new Error("the further source has no link to its place");
    await userEvent.setup().click(link);
    expect(view.opened).toEqual([VIEW_ROWS.constraint]);
    await waitFor(() =>
      expect(words(view.part("data-view-source", VIEW_ROWS.answer2))).toContain(
        "Side by side on a desktop, one under the other on the folding phone."
      )
    );
    expect(words(view.container).split("Side by side on a desktop").length).toBe(2);
  } finally {
    view.unmount();
  }
});

test("a further source whose words link to a row of the tree reads that row's words, not its address, on its line and in its link's name", () => {
  const nodes = viewNodes().map((node) =>
    node.id === VIEW_IDS.constraint
      ? { ...node, text: `Same rule as dispatch://requirement/${VIEW_IDS.r2}` }
      : node
  );
  const view = drawView("spec", { nodes });
  try {
    const informed = view.part("data-view-informed", VIEW_ROWS.constraint);
    expect(words(informed)).toContain(
      "Same rule as The Spec shows beside each requirement the person's words that caused it."
    );
    expect(words(informed)).not.toContain("dispatch://");
    const link = informed.querySelector(`a[data-view-open="${VIEW_ROWS.constraint}"]`);
    expect(link?.getAttribute("aria-label") ?? "").not.toContain("dispatch://");
    const bullet = view.part("data-view-requirement", VIEW_ROWS.r3);
    expect(bullet.innerHTML).not.toContain("dispatch://requirement/");
  } finally {
    view.unmount();
  }
});

test("a waiting requirement is marked as waiting and an accepted one is not", () => {
  const view = drawView("spec");
  try {
    const waiting = view.part("data-view-requirement", VIEW_ROWS.r1);
    expect(waiting.querySelector("[data-view-waits]")?.textContent).toBe(VIEW_WORDS.waits);
    expect(
      view.part("data-view-requirement", VIEW_ROWS.r2).querySelector("[data-view-waits]")
    ).toBeNull();
  } finally {
    view.unmount();
  }
  const reader = drawView("spec", { maySettle: false, nodes: viewNodes() });
  try {
    expect(
      reader.part("data-view-requirement", VIEW_ROWS.r1).querySelector("[data-view-waits]")
        ?.textContent
    ).toBe(VIEW_WORDS.proposed);
  } finally {
    reader.unmount();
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

const R2_WORDS = "The Spec shows beside each requirement the person's words that caused it.";
const R2_CHANGE = "The Spec shows the person's words above each requirement.";

test("an accepted requirement that an agent changed keeps the accepted words as an accepted row, with the change that waits directly under it", async () => {
  const view = drawView("spec", { nodes: withChange(VIEW_IDS.r2, { text: R2_CHANGE }) });
  try {
    expect(view.ids("data-view-requirement")).toEqual([
      VIEW_ROWS.r1,
      VIEW_ROWS.r2,
      VIEW_ROWS.r3,
      VIEW_ROWS.r4,
    ]);
    const accepted = view.part("data-view-requirement", VIEW_ROWS.r2);
    await waitFor(() => expect(words(accepted)).toContain(R2_WORDS));
    expect(words(accepted)).not.toContain(R2_CHANGE);
    expect(accepted.querySelector("[data-view-waits]")).toBeNull();
    const change = view.part("data-view-change", VIEW_ROWS.r2);
    expect(accepted.nextElementSibling).toBe(change);
    expect(view.ids("data-view-change")).toEqual([VIEW_ROWS.r2]);
    expect(words(change)).toContain(R2_CHANGE);
    expect(change.querySelector("[data-view-waits]")?.textContent).toBe(VIEW_WORDS.waits);
    const user = userEvent.setup();
    await user.click(within(change).getByRole("button", { name: TREE_WORDS.acts.accept }));
    expect(document.activeElement).toBe(accepted.querySelector("a"));
    await user.click(within(change).getByRole("button", { name: TREE_WORDS.acts.reject }));
    expect(view.pressed).toEqual([`accept ${VIEW_ROWS.r2}`, `reject ${VIEW_ROWS.r2}`]);
  } finally {
    view.unmount();
  }
});

test("a requirement that an agent moved stays beside the words it was accepted under, and its change names the words it would stand under", () => {
  const view = drawView("spec", { nodes: withChange(VIEW_IDS.r2, {}, VIEW_IDS.post) });
  try {
    const group = view.part("data-view-group", VIEW_ROWS.answer1);
    expect(view.ids("data-view-requirement", group)).toContain(VIEW_ROWS.r2);
    const change = view.part("data-view-change", VIEW_ROWS.r2);
    expect(group.contains(change)).toBe(true);
    expect(view.ids("data-view-informed", change)).toEqual([VIEW_ROWS.post]);
  } finally {
    view.unmount();
  }
});

test("a reader who may not settle sees the change that waits and no Accept or Reject", () => {
  const view = drawView("spec", {
    maySettle: false,
    nodes: withChange(VIEW_IDS.r2, { text: R2_CHANGE }),
  });
  try {
    const change = view.part("data-view-change", VIEW_ROWS.r2);
    expect(change.querySelector("[data-view-waits]")?.textContent).toBe(VIEW_WORDS.proposed);
    expect(within(change).queryAllByRole("button")).toHaveLength(0);
  } finally {
    view.unmount();
  }
});

test("a refused Accept or Reject says why on the change", () => {
  const view = drawView("spec", {
    nodes: withChange(VIEW_IDS.r2, { text: R2_CHANGE }),
    notes: new Map([[VIEW_ROWS.r2, TREE_WORDS.notes.changed]]),
  });
  try {
    const change = view.part("data-view-change", VIEW_ROWS.r2);
    expect(within(change).getByRole("status").textContent).toBe(TREE_WORDS.notes.changed);
  } finally {
    view.unmount();
  }
});
