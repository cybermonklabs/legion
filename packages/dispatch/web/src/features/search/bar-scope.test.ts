import { afterEach, expect, test } from "bun:test";

import { BLOCK_ID_ATTRIBUTE, DOCUMENT_REF_ATTRIBUTE } from "../doc/block-id";
import {
  barTargets,
  blockReferenceOf,
  leavePageSelection,
  notePageSelection,
  readHeldSelection,
  SELECTED_BLOCKS_MAX,
  SELECTION_MAX,
  scopeAtCursor,
  selectionContext,
} from "./bar-scope";

const block = "the block “The sextant sights the horizon.”";
const page = { block, issue: "CORE-1", project: "CORE" };

test("the chip the page leaves: the handoff acts on the issue, the new issue on its project", () => {
  expect(barTargets("page", page)).toEqual({ block: undefined, issue: "CORE-1", project: "CORE" });
});

test("the chip after Backspace: the handoff has no issue to act on, the new issue has the project", () => {
  expect(barTargets("project", page)).toEqual({
    block: undefined,
    issue: undefined,
    project: "CORE",
  });
});

test("the chip after Tab: the handoff acts on that block of its issue, the new issue on the project", () => {
  expect(barTargets("block", page)).toEqual({ block, issue: "CORE-1", project: "CORE" });
});

test("a page naming no block or issue leaves the block and the issue to no offer", () => {
  const bare = { block: undefined, issue: undefined, project: "CORE" };
  expect(barTargets("block", bare)).toEqual(bare);
  expect(barTargets("page", bare)).toEqual(bare);
});

function blockOnThePage(words: string, editable: boolean): HTMLElement {
  const holder = document.createElement("div");
  if (editable) holder.setAttribute("contenteditable", "true");
  const paragraph = document.createElement("p");
  paragraph.setAttribute(BLOCK_ID_ATTRIBUTE, "r1");
  paragraph.textContent = words;
  holder.append(paragraph);
  document.body.append(holder);
  return paragraph;
}

function select(block: HTMLElement, whole: boolean): void {
  const range = document.createRange();
  const text = block.firstChild ?? block;
  range.setStart(text, 0);
  if (whole) range.setEnd(text, (text.textContent ?? "").length);
  else range.collapse(true);
  const selection = window.getSelection();
  selection?.removeAllRanges();
  selection?.addRange(range);
}

function blocksOnThePage(words: readonly string[]): HTMLElement[] {
  const holder = document.createElement("div");
  const blocks = words.map((text, at) => {
    const paragraph = document.createElement("p");
    paragraph.setAttribute(BLOCK_ID_ATTRIBUTE, `r${at + 1}`);
    paragraph.textContent = text;
    return paragraph;
  });
  holder.append(...blocks);
  document.body.append(holder);
  return blocks;
}

function selectBetween(from: Node, start: number, to: Node, end: number): void {
  const range = document.createRange();
  range.setStart(from, start);
  range.setEnd(to, end);
  const selection = window.getSelection();
  selection?.removeAllRanges();
  selection?.addRange(range);
}

function textOf(block: HTMLElement | undefined): Node {
  const text = block?.firstChild;
  if (text == null) throw new Error("the block holds no text");
  return text;
}

afterEach(() => {
  window.getSelection()?.removeAllRanges();
  document.body.replaceChildren();
  leavePageSelection("");
});

test("the text a person selected in a document names its block, outside an editor", () => {
  const block = blockOnThePage("The sextant sights the horizon.", false);
  select(block, true);
  expect(scopeAtCursor()).toEqual({
    blocks: [{ document: "", id: "r1" }],
    name: { lead: "the block ", name: "“The sextant sights the horizon.”" },
    text: "The sextant sights the horizon.",
  });
});

test("a caret that selects nothing outside an editor names no block", () => {
  const block = blockOnThePage("The sextant sights the horizon.", false);
  select(block, false);
  expect(scopeAtCursor()).toBeUndefined();
});

test("the caret in an editor still names its block, with nothing selected", () => {
  const block = blockOnThePage("The sextant sights the horizon.", true);
  const holder = block.parentElement;
  holder?.focus();
  select(block, false);
  expect(scopeAtCursor()).toEqual({
    blocks: [{ document: "", id: "r1" }],
    name: { lead: "the block ", name: "“The sextant sights the horizon.”" },
    text: "",
  });
});

test("the block of a page is a reference a run can carry, and a page that holds no document gives none", () => {
  expect(blockReferenceOf("/issues/CORE-1/spec", "", "r1")).toBe("dispatch://CORE-1/spec#b-r1");
  expect(blockReferenceOf("/issues/CORE-1/artifacts/design-notes", "", "intro")).toBe(
    "dispatch://CORE-1/artifact/design-notes#b-intro"
  );
  expect(blockReferenceOf("/projects/CORE/documents/design-notes", "", "intro")).toBe(
    "dispatch://CORE/artifact/design-notes#b-intro"
  );
  expect(blockReferenceOf("/projects/CORE/issues", "", "r1")).toBe("");
  expect(blockReferenceOf("/issues/CORE-1/spec", "", "")).toBe("");
});

test("a document read at an older version carries no block, because the reference would name that version", () => {
  expect(blockReferenceOf("/issues/CORE-1/spec", "?v=2", "r1")).toBe("");
});

test("a span inside a block carries that span as the selected text and names it", () => {
  const block = blockOnThePage("Not selected. SELECTED. Also not selected.", false);
  selectBetween(textOf(block), 14, textOf(block), 22);
  expect(scopeAtCursor()).toEqual({
    blocks: [{ document: "", id: "r1" }],
    name: { lead: "the selection ", name: "“SELECTED”" },
    text: "SELECTED",
  });
});

test("a selection across two blocks carries both blocks in document order and the text of both", () => {
  const [first, second] = blocksOnThePage(["First block words", "Second block words"]);
  selectBetween(textOf(first), 6, textOf(second), 6);
  const scope = scopeAtCursor();
  expect(scope?.blocks.map((block) => block.id)).toEqual(["r1", "r2"]);
  expect(scope?.text.replace(/\s+/gu, " ")).toMatch(/^block words ?Second$/u);
  expect(scope?.name.lead).toBe("the selection ");
});

test("a selection that ends where the next block starts does not carry the next block", () => {
  const [first, second] = blocksOnThePage(["First block words", "Second block words"]);
  selectBetween(textOf(first), 0, textOf(second), 0);
  expect(scopeAtCursor()?.blocks.map((block) => block.id)).toEqual(["r1"]);
});

test("a selection inside a block within a block carries the inner block alone", () => {
  const outer = document.createElement("div");
  outer.setAttribute(BLOCK_ID_ATTRIBUTE, "callout");
  const inner = document.createElement("p");
  inner.setAttribute(BLOCK_ID_ATTRIBUTE, "r1");
  inner.textContent = "Inside the callout.";
  outer.append(inner);
  document.body.append(outer);
  selectBetween(textOf(inner), 0, textOf(inner), 6);
  expect(scopeAtCursor()?.blocks.map((block) => block.id)).toEqual(["r1"]);
});

test("a selection over more blocks than a run takes carries the first of them and their text alone", () => {
  const words = Array.from({ length: SELECTED_BLOCKS_MAX + 5 }, (_, at) => `Line ${at + 1} ends.`);
  const blocks = blocksOnThePage(words);
  selectBetween(textOf(blocks[0]), 0, textOf(blocks.at(-1)), 4);
  const scope = scopeAtCursor();
  expect(scope?.blocks.map((block) => block.id)).toEqual(
    words.slice(0, SELECTED_BLOCKS_MAX).map((_, at) => `r${at + 1}`)
  );
  expect(scope?.text).toContain(`Line ${SELECTED_BLOCKS_MAX} ends.`);
  expect(scope?.text).not.toContain(`Line ${SELECTED_BLOCKS_MAX + 1} ends.`);
});

test("a selected text longer than a run takes is cut to the bound", () => {
  const block = blockOnThePage("a".repeat(SELECTION_MAX + 10), false);
  select(block, true);
  expect(scopeAtCursor()?.text.length).toBe(SELECTION_MAX);
});

test("the run carries every block reference and the text only where each block has a reference it can send", () => {
  const scope = {
    blocks: [
      { document: "", id: "r1" },
      { document: "", id: "r2" },
    ],
    name: { lead: "the selection ", name: "“a”" },
    text: "a b",
  };
  expect(selectionContext(scope, "/issues/CORE-1/spec", "")).toEqual({
    block: "dispatch://CORE-1/spec#b-r1",
    blocks: ["dispatch://CORE-1/spec#b-r1", "dispatch://CORE-1/spec#b-r2"],
    selection: "a b",
  });
  expect(selectionContext(scope, "/issues/CORE-1/spec", "?v=2")).toEqual({
    block: "",
    blocks: [],
    selection: "",
  });
  const long = {
    ...scope,
    blocks: [
      { document: "", id: "r1" },
      { document: "", id: "x".repeat(2000) },
    ],
  };
  expect(selectionContext(long, "/issues/CORE-1/spec", "")).toEqual({
    block: "dispatch://CORE-1/spec#b-r1",
    blocks: ["dispatch://CORE-1/spec#b-r1"],
    selection: "",
  });
});

test("the page keeps the last selection while the person types in a box, and a new page drops it", () => {
  const block = blockOnThePage("The sextant sights the horizon.", false);
  const box = document.createElement("textarea");
  document.body.append(box);
  select(block, true);
  notePageSelection("/issues/CORE-1/spec");
  box.focus();
  window.getSelection()?.removeAllRanges();
  notePageSelection("/issues/CORE-1/spec");
  expect(readHeldSelection()?.scope.text).toBe("The sextant sights the horizon.");
  leavePageSelection("/issues/CORE-2/spec");
  expect(readHeldSelection()).toBeUndefined();
});

test("a click on the page that selects nothing drops the selection it held", () => {
  const block = blockOnThePage("The sextant sights the horizon.", false);
  select(block, true);
  notePageSelection("/issues/CORE-1/spec");
  select(block, false);
  notePageSelection("/issues/CORE-1/spec");
  expect(readHeldSelection()).toBeUndefined();
});

test("a block drawn inside a document carries that document's reference on any page", () => {
  const article = document.createElement("article");
  article.setAttribute(DOCUMENT_REF_ATTRIBUTE, "dispatch://CORE-1/spec");
  const block = document.createElement("p");
  block.setAttribute(BLOCK_ID_ATTRIBUTE, "r1");
  block.textContent = "The sextant sights the horizon.";
  article.append(block);
  document.body.append(article);
  select(block, true);
  const scope = scopeAtCursor();
  expect(scope?.blocks).toEqual([{ document: "dispatch://CORE-1/spec", id: "r1" }]);
  expect(selectionContext(scope, "/issues/CORE-1", "")).toEqual({
    block: "dispatch://CORE-1/spec#b-r1",
    blocks: ["dispatch://CORE-1/spec#b-r1"],
    selection: "The sextant sights the horizon.",
  });
});

test("with the cursor in a diagram's source, the chip names the block by that source alone", () => {
  const editable = document.createElement("div");
  editable.setAttribute("contenteditable", "true");
  editable.innerHTML =
    `<div ${BLOCK_ID_ATTRIBUTE}="b-1"><div contenteditable="false">Unable to render.</div>` +
    '<details open><summary contenteditable="false">Mermaid source</summary>' +
    "<pre><code>graph TD\n  Reader --&gt; Writer</code></pre></details></div>";
  document.body.append(editable);
  try {
    editable.focus();
    const source = editable.querySelector("code")?.firstChild;
    if (source == null) throw new Error("the diagram has no source");
    window.getSelection()?.collapse(source, 3);

    expect(scopeAtCursor()).toEqual({
      blocks: [{ document: "", id: "b-1" }],
      name: { lead: "the block ", name: "“graph TD Reader --> Writer”" },
      text: "",
    });
  } finally {
    window.getSelection()?.removeAllRanges();
    editable.remove();
  }
});
