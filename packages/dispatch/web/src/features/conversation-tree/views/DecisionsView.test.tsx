import { afterEach, beforeAll, beforeEach, expect, test } from "bun:test";
import { waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import { TREE_WORDS } from "../tree-words";
import { drawView, refuseReads, VIEW_ROWS, viewNodes, wordsOf as words } from "./view-fixtures";
import { VIEW_WORDS } from "./view-words";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

let restore = (): void => {};
beforeEach(() => {
  restore = refuseReads();
});
afterEach(() => restore());

test("Decisions draws each answered question in the tree's order and leaves the unanswered one out", () => {
  const view = drawView("decisions");
  try {
    expect(view.ids("data-view-decision")).toEqual([VIEW_ROWS.q1, VIEW_ROWS.q2]);
    expect(words(view.container)).not.toContain(
      "Should the views show who wrote each requirement?"
    );
  } finally {
    view.unmount();
  }
});

test("a decision shows its question, what was chosen and the answer's words", async () => {
  const view = drawView("decisions");
  try {
    const decision = view.part("data-view-decision", VIEW_ROWS.q1);
    expect(decision.querySelector("[data-view-chosen]")?.textContent).toBe("Under the answer");
    await waitFor(() => {
      expect(words(decision)).toContain(
        "Where should a requirement stand: under the answer that caused it, or in a list of its own?"
      );
      expect(words(decision)).toContain(
        "I want to see the words that asked for each requirement without opening a second page."
      );
    });
  } finally {
    view.unmount();
  }
});

test("under each decision stand the requirements it led to, rejected ones left out", async () => {
  const view = drawView("decisions");
  try {
    const decision = view.part("data-view-decision", VIEW_ROWS.q1);
    expect(view.ids("data-view-requirement", decision)).toEqual([VIEW_ROWS.r1, VIEW_ROWS.r2]);
    await waitFor(() =>
      expect(words(decision)).toContain(
        "The Spec shows beside each requirement the person's words that caused it."
      )
    );
    expect(words(view.container)).not.toContain("a table of their own");
  } finally {
    view.unmount();
  }
});

test("a requirement that names an answer as a further source stands under that decision too", () => {
  const view = drawView("decisions");
  try {
    expect(
      view.ids("data-view-requirement", view.part("data-view-decision", VIEW_ROWS.q2))
    ).toEqual([VIEW_ROWS.r2, VIEW_ROWS.r3]);
  } finally {
    view.unmount();
  }
});

test("a proposed requirement under a decision says it waits: for the reader who may settle it, and as Proposed for every other reader; an accepted one says neither", () => {
  for (const [maySettle, said] of [
    [true, TREE_WORDS.waits],
    [false, "Proposed"],
  ] as const) {
    const view = drawView("decisions", { maySettle });
    try {
      const decision = view.part("data-view-decision", VIEW_ROWS.q1);
      const mark = (id: string) =>
        decision.querySelector(`[data-view-requirement="${id}"] [data-view-waits]`);
      expect(mark(VIEW_ROWS.r1)?.textContent).toBe(said);
      expect(mark(VIEW_ROWS.r1)?.querySelector(".text-page-waiting-text")).not.toBeNull();
      expect(mark(VIEW_ROWS.r2)).toBeNull();
    } finally {
      view.unmount();
    }
  }
});

test("a decision's question, its answer and each requirement it led to open their own places in the conversation", async () => {
  const view = drawView("decisions");
  try {
    const decision = view.part("data-view-decision", VIEW_ROWS.q2);
    const user = userEvent.setup();
    for (const id of [VIEW_ROWS.q2, VIEW_ROWS.answer2, VIEW_ROWS.r3]) {
      const link = decision.querySelector<HTMLAnchorElement>(`a[data-view-open="${id}"]`);
      if (link === null) throw new Error(`the decision has no link to ${id}`);
      await user.click(link);
    }
    expect(view.opened).toEqual([VIEW_ROWS.q2, VIEW_ROWS.answer2, VIEW_ROWS.r3]);
  } finally {
    view.unmount();
  }
});

test("with no answered question the Decisions view says so", () => {
  const view = drawView("decisions", {
    nodes: viewNodes().map((node) => {
      const { answer: _, ...unanswered } = node;
      return unanswered;
    }),
  });
  try {
    expect(view.ids("data-view-decision")).toEqual([]);
    expect(words(view.container)).toContain(VIEW_WORDS.noDecisions);
  } finally {
    view.unmount();
  }
});
