import { afterEach, expect, test } from "bun:test";

import { BLOCK_ID_ATTRIBUTE } from "../doc/block-id";
import { barTargets, blockReferenceOf, scopeAtCursor } from "./bar-scope";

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

afterEach(() => {
  window.getSelection()?.removeAllRanges();
  document.body.replaceChildren();
});

test("the text a person selected in a document names its block, outside an editor", () => {
  const block = blockOnThePage("The sextant sights the horizon.", false);
  select(block, true);
  expect(scopeAtCursor()).toEqual({
    id: "r1",
    name: { lead: "the block ", name: "“The sextant sights the horizon.”" },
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
  expect(scopeAtCursor()?.id).toBe("r1");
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
