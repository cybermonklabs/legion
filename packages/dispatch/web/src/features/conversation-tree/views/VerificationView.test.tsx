import { afterEach, beforeAll, beforeEach, expect, test } from "bun:test";
import { waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import { checkFields } from "../check-fields";
import type { ConversationNode } from "../conversation-wire";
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

test("Verification draws each standing requirement in the tree's order with its words whole", async () => {
  const view = drawView("verification");
  try {
    expect(view.ids("data-view-requirement")).toEqual([
      VIEW_ROWS.r1,
      VIEW_ROWS.r2,
      VIEW_ROWS.r3,
      VIEW_ROWS.r4,
    ]);
    const requirement = view.part("data-view-requirement", VIEW_ROWS.r1);
    for (const paragraph of LONG_REQUIREMENT.split("\n\n")) {
      await waitFor(() => expect(words(requirement)).toContain(paragraph));
    }
  } finally {
    view.unmount();
  }
});

test("each requirement has its checks under it, and a check that serves two requirements is under both", () => {
  const view = drawView("verification");
  try {
    const checksOf = (id: string) =>
      view.ids("data-view-check", view.part("data-view-requirement", id));
    expect(checksOf(VIEW_ROWS.r1)).toEqual([VIEW_ROWS.c1]);
    expect(checksOf(VIEW_ROWS.r2)).toEqual([VIEW_ROWS.c1]);
    expect(checksOf(VIEW_ROWS.r4)).toEqual([VIEW_ROWS.c2]);
  } finally {
    view.unmount();
  }
});

test("a requirement with no check says so, and one with a check does not", () => {
  const view = drawView("verification");
  try {
    const bare = view.part("data-view-requirement", VIEW_ROWS.r3);
    expect(view.ids("data-view-check", bare)).toEqual([]);
    expect(bare.querySelector("[data-view-no-check]")?.textContent).toBe(VIEW_WORDS.noCheck);
    for (const id of [VIEW_ROWS.r1, VIEW_ROWS.r2, VIEW_ROWS.r4]) {
      expect(
        view.part("data-view-requirement", id).querySelector("[data-view-no-check]")
      ).toBeNull();
    }
  } finally {
    view.unmount();
  }
});

test("a rejected requirement and a rejected check are in no part of Verification", () => {
  const view = drawView("verification");
  try {
    expect(view.ids("data-view-check")).toContain(VIEW_ROWS.c2);
    expect(view.ids("data-view-check")).not.toContain(VIEW_ROWS.cGone);
    expect(view.ids("data-view-requirement")).toContain(VIEW_ROWS.r4);
    expect(view.ids("data-view-requirement")).not.toContain(VIEW_ROWS.rGone);
    expect(words(view.container)).not.toContain("A reviewer reads each check by eye.");
    expect(words(view.container)).not.toContain("a table of their own");
  } finally {
    view.unmount();
  }
});

test("each check says what it fails when, and when it runs only when that is not before the merge", async () => {
  const view = drawView("verification");
  try {
    const check = view.part("data-view-check", VIEW_ROWS.c1);
    await waitFor(() =>
      expect(words(check)).toContain(
        "A row test reads the outline and finds each requirement under its source answer."
      )
    );
    const fails = check.querySelector("[data-view-fails]");
    if (fails === null) throw new Error("the check does not say how it could fail");
    expect(words(fails)).toBe(
      `${VIEW_WORDS.failsWhen} every requirement is drawn at the root of the tree.`
    );
    expect(check.querySelector("[data-view-runs]")).toBeNull();
    expect(words(check)).not.toContain("before the merge");
    expect(
      view.part("data-view-check", VIEW_ROWS.c2).querySelector("[data-view-runs]")?.textContent
    ).toBe(VIEW_WORDS.runs("after the merge"));
  } finally {
    view.unmount();
  }
});

test("each check says where it looks and what it runs, as the outline does, and says nothing of either when it holds neither", () => {
  const nodes = viewNodes().map((node) =>
    node.id === VIEW_IDS.c1
      ? {
          ...node,
          attributes: {
            ...node.attributes,
            run: "bun test outline-rows",
            surface: "the outline at 800 px",
          },
        }
      : node
  );
  const view = drawView("verification", { nodes });
  try {
    const check = view.part("data-view-check", VIEW_ROWS.c1);
    const labels = new Map(
      checkFields({ run: "r", surface: "s" }).map((field) => [field.name, field.label])
    );
    expect(words(check.querySelector('[data-view-field="surface"]') ?? check)).toBe(
      `${labels.get("surface")} the outline at 800 px`
    );
    expect(words(check.querySelector('[data-view-field="run"]') ?? check)).toBe(
      `${labels.get("run")} bun test outline-rows`
    );
    expect(
      view.part("data-view-check", VIEW_ROWS.c2).querySelectorAll("[data-view-field]")
    ).toHaveLength(0);
  } finally {
    view.unmount();
  }
});

test("a check opens its place in the conversation", async () => {
  const view = drawView("verification");
  try {
    const link = view
      .part("data-view-check", VIEW_ROWS.c2)
      .querySelector<HTMLAnchorElement>(`a[data-view-open="${VIEW_ROWS.c2}"]`);
    if (link === null) throw new Error("the check has no link to its place");
    await userEvent.setup().click(link);
    expect(view.opened).toEqual([VIEW_ROWS.c2]);
  } finally {
    view.unmount();
  }
});

test("a check whose serves, attributes or time has the wrong shape keeps its place under its requirement, and only that field is left out", () => {
  const wrong = (node: ConversationNode, fields: Record<string, unknown>) =>
    ({ ...node, ...fields }) as unknown as ConversationNode;
  const nodes = viewNodes().map((node) => {
    if (node.id === VIEW_IDS.c1) return wrong(node, { attributes: null, serves: {} });
    if (node.id === VIEW_IDS.c2) {
      return wrong(node, { attributes: { ...node.attributes, run: 7, when: 1 } });
    }
    return node;
  });
  const view = drawView("verification", { nodes });
  try {
    const checksOf = (id: string) =>
      view.ids("data-view-check", view.part("data-view-requirement", id));
    expect(checksOf(VIEW_ROWS.r1)).toEqual([VIEW_ROWS.c1]);
    expect(checksOf(VIEW_ROWS.r2)).toEqual([]);
    expect(checksOf(VIEW_ROWS.r4)).toEqual([VIEW_ROWS.c2]);
    const c1 = view.part("data-view-check", VIEW_ROWS.c1);
    expect(c1.querySelector("[data-view-no-fails]")).not.toBeNull();
    const c2 = view.part("data-view-check", VIEW_ROWS.c2);
    expect(words(c2.querySelector("[data-view-fails]") ?? c2)).toContain(
      "a check without a negative control is put before the lint."
    );
    expect(c2.querySelector("[data-view-runs]")).toBeNull();
    expect(c2.querySelector('[data-view-field="run"]')).toBeNull();
  } finally {
    view.unmount();
  }
});

test("a check whose Fails when and requirements an agent changed keeps what was accepted, with the change directly under it", async () => {
  const fails = "a requirement is drawn without the words that caused it.";
  const view = drawView("verification", {
    nodes: withChange(VIEW_IDS.c1, {
      attributes: { negative_control: fails, when: "before_merge" },
      serves: [`dispatch://requirement/${VIEW_IDS.r1}`, `dispatch://requirement/${VIEW_IDS.r3}`],
    }),
  });
  try {
    const under = view.part("data-view-requirement", VIEW_ROWS.r1);
    const accepted = under.querySelector<HTMLElement>(`[data-view-check="${VIEW_ROWS.c1}"]`);
    const change = accepted?.nextElementSibling as HTMLElement | null;
    if (accepted === null || change === null) throw new Error("no change stands under the check");
    expect(words(accepted)).toContain("every requirement is drawn at the root of the tree.");
    expect(accepted.querySelector("[data-view-waits]")).toBeNull();
    expect(change.getAttribute("data-view-change")).toBe(VIEW_ROWS.c1);
    expect(words(change)).toContain(`${VIEW_WORDS.failsWhen} ${fails}`);
    const serves = words(change.querySelector('[data-view-field="serves"]') ?? change);
    expect(serves).toContain("A requirement stands under the answer or the post that caused it");
    expect(serves).toContain("At 800 px wide, a requirement and its source stand one under");
    await userEvent
      .setup()
      .click(within(change).getByRole("button", { name: TREE_WORDS.acts.reject }));
    expect(view.pressed).toEqual([`reject ${VIEW_ROWS.c1}`]);

    const dropped = view.part("data-view-requirement", VIEW_ROWS.r2);
    expect(view.ids("data-view-check", dropped)).toEqual([VIEW_ROWS.c1]);
    const added = view.part("data-view-requirement", VIEW_ROWS.r3);
    expect(view.ids("data-view-check", added)).toEqual([]);
    expect(view.ids("data-view-change", added)).toEqual([VIEW_ROWS.c1]);
    expect(added.querySelector("[data-view-no-check]")).toBeNull();
  } finally {
    view.unmount();
  }
});

test("a changed requirement stands in Verification with its accepted words and the change directly under them, above no check", async () => {
  const text = "The Spec shows the person's words above each requirement.";
  const view = drawView("verification", { nodes: withChange(VIEW_IDS.r2, { text }) });
  try {
    const entry = view.part("data-view-requirement", VIEW_ROWS.r2);
    const change = entry.querySelector<HTMLElement>(`[data-view-change="${VIEW_ROWS.r2}"]`);
    if (change === null) throw new Error("the entry holds no change of the requirement");
    await waitFor(() =>
      expect(words(change.previousElementSibling ?? entry)).toContain(
        "The Spec shows beside each requirement the person's words that caused it."
      )
    );
    expect(words(change)).toContain(text);
    expect(view.ids("data-view-check", entry)).toEqual([VIEW_ROWS.c1]);
  } finally {
    view.unmount();
  }
});
