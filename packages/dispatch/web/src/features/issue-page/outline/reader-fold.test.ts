import { describe, expect, test } from "bun:test";
import { createKeymap } from "../../shell/keymap";
import type { TreeNode } from "../issue-tree";
import {
  createReaderFolds,
  foldNode,
  foldPreview,
  heldChildrenSummary,
  readerFoldBindings,
  readerFoldKey,
  readerTreeRows,
  unfoldAll,
  unfoldNode,
} from "./reader-fold";

function node(id: string, children: readonly TreeNode[] = [], replaced = false): TreeNode {
  return {
    id,
    children,
    replaced,
    alsoUnder: [],
    chips: [],
    facts: [],
    gaps: [],
    text: id,
    held: children.reduce((count, child) => count + child.held + 1, 0),
    question: false,
    transcluded: false,
    type: "requirement",
    waiting: false,
  };
}

function keyHarness() {
  let folds = createReaderFolds();
  let hasFocus = true;
  const keymap = createKeymap({ strict: true });
  const pop = keymap.pushScope("issue");
  return {
    folds: () => folds,
    focus: (value: boolean) => {
      hasFocus = value;
    },
    close: pop,
    press: (key: string, target?: HTMLElement) => {
      const remove = keymap.register(
        "issue",
        readerFoldBindings({
          folds,
          nodeId: "shared",
          hasChildren: true,
          hasRowFocus: () => hasFocus,
          onChange: (next) => {
            folds = next;
          },
        })
      );
      const event = new KeyboardEvent("keydown", { key, bubbles: true, cancelable: true });
      if (target !== undefined) Object.defineProperty(event, "target", { value: target });
      keymap.handleKeyDown(event);
      expect(keymap.conflicts()).toEqual([]);
      remove();
      return event.defaultPrevented;
    },
  };
}

describe("UT-04 reader folds belong to the current load", () => {
  test("the page folds nothing, at any depth or decision state", () => {
    let root = node("leaf");
    for (let depth = 0; depth < 34; depth += 1) root = node(`parent-${depth}`, [root], true);
    const rows = readerTreeRows(root);
    expect(rows).toHaveLength(35);
    expect(
      rows.every((row) => row.kind === "node" && row.expanded !== false && row.folded === undefined)
    ).toBe(true);
    expect(createReaderFolds().size).toBe(0);
  });

  test("Left and Right fold and unfold; o toggles the same stored identity", () => {
    const keys = keyHarness();
    try {
      expect(keys.press("ArrowLeft")).toBe(true);
      expect([...keys.folds()]).toEqual(["shared"]);
      expect(keys.press("ArrowRight")).toBe(true);
      expect(keys.folds().size).toBe(0);
      keys.press("o");
      expect(keys.folds().has("shared")).toBe(true);
      keys.press("o");
      expect(keys.folds().size).toBe(0);
    } finally {
      keys.close();
    }
  });

  test("z unfolds all reader folds, and a fresh load retains none", () => {
    const original = foldNode(foldNode(createReaderFolds(), "one"), "two");
    expect([...original]).toEqual(["one", "two"]);
    expect(unfoldAll(original).size).toBe(0);
    expect(createReaderFolds().size).toBe(0);
    expect(original.size).toBe(2);
    const keys = keyHarness();
    try {
      keys.press("o");
      expect(keys.press("z")).toBe(true);
      expect(keys.folds().size).toBe(0);
    } finally {
      keys.close();
    }
  });

  test("fold keys do nothing without a row focus or inside text and popups", () => {
    const keys = keyHarness();
    try {
      keys.focus(false);
      for (const key of ["ArrowLeft", "ArrowRight", "o", "z"]) expect(keys.press(key)).toBe(false);
      keys.focus(true);
      const input = document.createElement("textarea");
      expect(keys.press("o", input)).toBe(false);
      const panel = document.createElement("div");
      panel.setAttribute("data-anchored-panel", "");
      const button = document.createElement("button");
      panel.append(button);
      expect(keys.press("o", button)).toBe(false);
      expect(keys.folds().size).toBe(0);
    } finally {
      keys.close();
    }
  });

  test("all placements of one nodeId share fold state without sharing placement keys", () => {
    const shared = node("shared", [node("held")]);
    const root = node("root", [node("first", [shared]), node("second", [shared])]);
    const folds = foldNode(createReaderFolds(), shared.id);
    const rows = readerTreeRows(root, folds);
    const placements = rows.filter((row) => row.kind === "node" && row.node.id === shared.id);
    expect(placements).toHaveLength(2);
    expect(placements.map((row) => row.kind === "node" && [row.expanded, row.folded])).toEqual([
      [false, 1],
      [false, 1],
    ]);
    expect(placements.map((row) => row.trail)).toEqual([
      ["root", "first"],
      ["root", "second"],
    ]);
    expect(rows.some((row) => row.kind === "node" && row.node.id === "held")).toBe(false);
    expect(
      readerTreeRows(root, unfoldNode(folds, shared.id)).filter(
        (row) => row.kind === "node" && row.node.id === "held"
      )
    ).toHaveLength(2);
  });

  test("fold transitions preserve immutable input and ignore unrelated keys", () => {
    const initial = createReaderFolds();
    const folded = readerFoldKey(initial, "node", "ArrowLeft");
    expect(initial.size).toBe(0);
    expect(foldNode(folded, "node")).toBe(folded);
    expect(unfoldNode(initial, "node")).toBe(initial);
    expect(readerFoldKey(folded, "node", "x")).toBe(folded);
    expect(readerFoldKey(folded, "node", "ArrowRight").size).toBe(0);
    expect(readerFoldKey(folded, "node", "z").size).toBe(0);
  });
});

describe("UT-04 folded words and held counts", () => {
  test("the first sentence retains its closing punctuation, not later sentences", () => {
    expect(foldPreview("She said “Keep it.” Another sentence follows.")).toBe(
      "She said “Keep it.”"
    );
    expect(foldPreview("Which option? Keep the rest whole when unfolded.")).toBe("Which option?");
    expect(foldPreview("No. 3 stays here. Another sentence.")).toBe("No. 3 stays here.");
  });

  test("a long sentence or no sentence cuts at a word within the first 100 characters", () => {
    const text = `${"complete ".repeat(16)}Last words. Another sentence.`;
    const preview = foldPreview(text);
    expect(preview).toBe(`${"complete ".repeat(11).trimEnd()}…`);
    expect(preview.replace(/…$/, "").length).toBeLessThanOrEqual(100);
    expect(text.startsWith(preview.replace(/…$/, ""))).toBe(true);
    expect(foldPreview("short unpunctuated text")).toBe("short unpunctuated text");
    expect(foldPreview(" ")).toBe("");
  });

  test("only an overlong single token is split, without splitting a Unicode surrogate pair", () => {
    expect(foldPreview("x".repeat(120))).toBe(`${"x".repeat(100)}…`);
    const text = `${"x".repeat(99)}😀tail`;
    expect(foldPreview(text)).toBe(`${"x".repeat(99)}…`);
  });

  test("the exact held count uses singular and plural words, even beyond a loaded page", () => {
    expect(heldChildrenSummary(0)).toBe("0 rows hidden inside");
    expect(heldChildrenSummary(1)).toBe("1 row hidden inside");
    expect(heldChildrenSummary(251)).toBe("251 rows hidden inside");
  });
});
