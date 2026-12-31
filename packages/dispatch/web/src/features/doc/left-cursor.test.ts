import { afterEach, expect, test } from "bun:test";

import { DOCUMENT_PLACE, QUESTION } from "../shell/typing-hold";
import type { EditorConstruction, EditorHandle } from "./editor";
import { cursorLeftIn, returnToTheCursor } from "./left-cursor";

afterEach(() => document.body.replaceChildren());

const TEXT = { anchor: {}, anchorBlock: "b-1", head: {}, headBlock: "b-1", type: "text" };

function editorWith(question?: string) {
  const place = document.body.appendChild(document.createElement("section"));
  place.setAttribute(DOCUMENT_PLACE, "artifact-1");
  const dom = place.appendChild(document.createElement("div"));
  const block = dom.appendChild(document.createElement("section"));
  if (question !== undefined) block.setAttribute(QUESTION, question);
  const returned: unknown[] = [];
  const view = {
    coordsAtPos: () => new DOMRect(0, 0, 1, 20),
    dom,
    state: { selection: { head: 1 } },
  };
  const construction = { cursorPlace: () => TEXT, view } as unknown as EditorConstruction;
  const handle = {
    returnCursor: (kept: unknown) => {
      returned.push(kept);
      return "back";
    },
    view,
  } as unknown as EditorHandle;
  return { block, construction, dom, handle, returned };
}

function box(within: Element, answers: boolean, text: string): HTMLTextAreaElement {
  const field = within.appendChild(document.createElement("textarea"));
  if (answers) field.dataset.askAnswer = "";
  field.value = text;
  return field;
}

test("the cursor of the text comes back in the text", () => {
  const { construction, dom, handle, returned } = editorWith();
  returnToTheCursor(handle, cursorLeftIn(construction, dom));
  expect(returned).toEqual([TEXT]);
});

test("the cursor of a link's address box or of another box of a question comes back nowhere", () => {
  const link = editorWith();
  const form = document.body.appendChild(document.createElement("form"));
  const address = form.appendChild(document.createElement("input"));
  expect(returnToTheCursor(link.handle, cursorLeftIn(link.construction, address))).toBe("gone");
  expect(link.returned, "into the words that were selected for the link").toEqual([]);

  const question = editorWith("b-2");
  const answer = box(question.block, true, "Both of them");
  const instructions = box(question.block, false, "Shorter");
  instructions.setSelectionRange(2, 2);
  answer.setSelectionRange(0, 0);
  returnToTheCursor(question.handle, cursorLeftIn(question.construction, instructions));
  expect(question.returned).toEqual([]);
  expect(document.activeElement).not.toBe(answer);
  expect(answer.selectionStart).toBe(0);
});

test("the selection of an answer box comes back with its direction", () => {
  const { block, construction } = editorWith("b-2");
  const answer = box(block, true, "Both of them");
  answer.setSelectionRange(2, 6, "backward");
  const left = cursorLeftIn(construction, answer);

  const again = editorWith("b-2");
  const back = box(again.block, true, "Both of them");
  expect(returnToTheCursor(editorWith().handle, left), "its question is not drawn").toBe("later");
  expect(returnToTheCursor(again.handle, left)).toBe("back");
  expect(document.activeElement).toBe(back);
  expect([back.selectionStart, back.selectionEnd, back.selectionDirection]).toEqual([
    2,
    6,
    "backward",
  ]);
});
