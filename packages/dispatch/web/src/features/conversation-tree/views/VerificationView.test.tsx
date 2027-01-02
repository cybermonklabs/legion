import { afterEach, beforeAll, beforeEach, expect, spyOn, test } from "bun:test";
import { waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { COPY_THE_COMMAND } from "../../../components/CopiedRun";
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

test("a proposed statement and a proposed check say they wait: for the reader who may settle them, and as Proposed for every other reader; accepted ones say neither", () => {
  for (const [maySettle, said] of [
    [true, TREE_WORDS.waits],
    [false, "Proposed"],
  ] as const) {
    const view = drawView("verification", { maySettle });
    try {
      const statementMarks = (id: string) =>
        [...view.part("data-view-requirement", id).querySelectorAll("[data-view-waits]")]
          .filter((mark) => mark.closest("[data-view-check]") === null)
          .map((mark) => mark.textContent);
      const checkMarks = (requirement: string, check: string) =>
        [
          ...view
            .part("data-view-requirement", requirement)
            .querySelectorAll(`[data-view-check="${check}"] [data-view-waits]`),
        ].map((mark) => mark.textContent);
      expect(statementMarks(VIEW_ROWS.r1)).toEqual([said]);
      expect(statementMarks(VIEW_ROWS.r4)).toEqual([]);
      expect(checkMarks(VIEW_ROWS.r4, VIEW_ROWS.c2)).toEqual([said]);
      expect(checkMarks(VIEW_ROWS.r1, VIEW_ROWS.c1)).toEqual([]);
      for (const mark of view.container.querySelectorAll("[data-view-waits]")) {
        expect(mark.querySelector(".text-page-waiting-text")).not.toBeNull();
      }
    } finally {
      view.unmount();
    }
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

test("a check's command is drawn as code with a control that copies it whole, and where it looks is not", async () => {
  const user = userEvent.setup();
  const writeText = spyOn({ writeText: async (_text: string) => undefined }, "writeText");
  const clipboard = navigator.clipboard;
  Object.defineProperty(navigator, "clipboard", { configurable: true, value: { writeText } });
  const command = "bun test outline-rows --timeout 30000";
  const nodes = viewNodes().map((node) =>
    node.id === VIEW_IDS.c1
      ? { ...node, attributes: { ...node.attributes, run: command, surface: "the outline" } }
      : node
  );
  const view = drawView("verification", { nodes });
  try {
    const check = view.part("data-view-check", VIEW_ROWS.c1);
    const run = check.querySelector<HTMLElement>('[data-view-field="run"]');
    const surface = check.querySelector('[data-view-field="surface"]');
    if (run === null || surface === null) throw new Error("the check draws no run or no surface");
    expect(
      [...run.querySelectorAll("code")].map((code) => code.textContent),
      "the check's command is drawn as other than code"
    ).toEqual([command]);
    expect(surface.querySelectorAll("code"), "where the check looks is drawn as code").toHaveLength(
      0
    );
    await user.click(within(run).getByRole("button", { name: COPY_THE_COMMAND }));
    await waitFor(() => expect(writeText).toHaveBeenCalledWith(command));
    expect(writeText).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
    Object.defineProperty(navigator, "clipboard", { configurable: true, value: clipboard });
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
