import { afterEach, beforeAll, beforeEach, expect, test } from "bun:test";
import { waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import { branchSuperseded, READER, supersessionOf } from "../tree-fixtures";
import {
  drawView,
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

test("a decision and each requirement it led to open their places in the conversation", async () => {
  const view = drawView("decisions");
  try {
    const decision = view.part("data-view-decision", VIEW_ROWS.q2);
    const user = userEvent.setup();
    for (const id of [VIEW_ROWS.answer2, VIEW_ROWS.r3]) {
      const link = decision.querySelector<HTMLAnchorElement>(`a[data-view-open="${id}"]`);
      if (link === null) throw new Error(`the decision has no link to ${id}`);
      await user.click(link);
    }
    expect(view.opened).toEqual([VIEW_ROWS.answer2, VIEW_ROWS.r3]);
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

test("a question whose mark waits is in Decisions, and one whose mark holds is not, whether the mark is on the question or on its answer", () => {
  const decisions = (nodes: ReturnType<typeof viewNodes>) => {
    const view = drawView("decisions", { nodes });
    try {
      return view.ids("data-view-decision");
    } finally {
      view.unmount();
    }
  };
  const branch = [VIEW_IDS.q2, VIEW_IDS.r3];
  expect(decisions(branchSuperseded(viewNodes(), branch))).toEqual([VIEW_ROWS.q1, VIEW_ROWS.q2]);
  expect(decisions(branchSuperseded(viewNodes(), branch, { state: "settled" }))).toEqual([
    VIEW_ROWS.q1,
  ]);
  const answerSuperseded = (state: "proposed" | "settled") =>
    viewNodes().map((node) => {
      if (node.id !== VIEW_IDS.q2) return node;
      const supersession = supersessionOf({ of: "answer", state });
      const at = "2026-12-20T11:00:00Z";
      const answer = { at, by: READER, first_at: at, selected: [], supersession, text: "Side." };
      return { ...node, superseded_answers: [answer], supersession };
    });
  expect(decisions(answerSuperseded("proposed"))).toEqual([VIEW_ROWS.q1, VIEW_ROWS.q2]);
  expect(decisions(answerSuperseded("settled"))).toEqual([VIEW_ROWS.q1]);
});
