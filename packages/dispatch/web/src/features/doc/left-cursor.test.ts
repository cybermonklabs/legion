import { afterEach, beforeAll, expect, onTestFinished, test } from "bun:test";
import { TextSelection } from "@legion/proof-editor";
import { Y } from "@legion/proof-editor/testing";

import { warmMarkdownRenderer } from "../refs/markdown-engine";
import {
  DOCUMENT_PLACE,
  holdKeysOfALostText,
  leaveCursor,
  leftCursor,
  QUESTION,
} from "../shell/typing-hold";
import { createEditor, type EditorConstruction } from "./editor";
import { cursorLeftIn, returnToTheCursor } from "./left-cursor";
import { compiledBlockSchema } from "./schema";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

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
  const construction = {
    cursorPlace: () => TEXT,
    returnCursor: (kept: unknown) => {
      returned.push(kept);
      return "back";
    },
    view,
  } as unknown as EditorConstruction;
  return { block, construction, dom, returned };
}

function box(within: Element, answers: boolean, text: string): HTMLTextAreaElement {
  const field = within.appendChild(document.createElement("textarea"));
  if (answers) field.dataset.askAnswer = "";
  field.value = text;
  return field;
}

test("the cursor of the text comes back in the text", () => {
  const { construction, dom, returned } = editorWith();
  returnToTheCursor(construction, cursorLeftIn(construction, dom));
  expect(returned).toEqual([TEXT]);
});

test("the cursor of a link's address box or of another box of a question comes back nowhere", () => {
  const link = editorWith();
  const form = document.body.appendChild(document.createElement("form"));
  const address = form.appendChild(document.createElement("input"));
  expect(returnToTheCursor(link.construction, cursorLeftIn(link.construction, address))).toBe(
    "gone"
  );
  expect(link.returned, "into the words that were selected for the link").toEqual([]);

  const question = editorWith("b-2");
  const answer = box(question.block, true, "Both of them");
  const instructions = box(question.block, false, "Shorter");
  instructions.setSelectionRange(2, 2);
  answer.setSelectionRange(0, 0);
  returnToTheCursor(question.construction, cursorLeftIn(question.construction, instructions));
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
  expect(returnToTheCursor(editorWith().construction, left), "its question is not drawn").toBe(
    "later"
  );
  expect(returnToTheCursor(again.construction, left)).toBe("back");
  expect(document.activeElement).toBe(back);
  expect([back.selectionStart, back.selectionEnd, back.selectionDirection]).toEqual([
    2,
    6,
    "backward",
  ]);
});

test("in a list Control+M before the cursor is back and Tab after it lead out of the text", async () => {
  onTestFinished(holdKeysOfALostText());
  const place = document.body.appendChild(document.createElement("section"));
  place.setAttribute(DOCUMENT_PLACE, "artifact-1");
  const ydoc = new Y.Doc();
  const build = async (landed: (made: EditorConstruction) => void) => {
    const root = place.appendChild(document.createElement("div"));
    let made: EditorConstruction | undefined;
    const handle = await createEditor(root, {
      awareness: null,
      blockSchema: compiledBlockSchema,
      onAskBlockHosts: () => {},
      onBatch: () => () => {
        if (made !== undefined) landed(made);
      },
      onConstructed: (construction) => {
        made = construction;
      },
      user: { color: "#f59e0b", name: "alice" },
      watchPicture: () => () => {},
      ydoc,
    });
    return { handle, root };
  };
  const press = (key: string, init: KeyboardEventInit = {}) => {
    const event = new KeyboardEvent("keydown", { bubbles: true, cancelable: true, key, ...init });
    (document.activeElement ?? document.body).dispatchEvent(event);
    return event;
  };

  let construction: EditorConstruction | undefined;
  const first = await build((made) => {
    construction = made;
  });
  first.handle.setMarkdown("- One\n- Two\n");
  const list = first.handle.getMarkdown();
  const { view } = first.handle;
  view.focus();
  view.dispatch(view.state.tr.setSelection(TextSelection.atEnd(view.state.doc)));
  leaveCursor(view.dom, () => {
    const text = construction?.cursorPlace();
    return { at: undefined, inView: false, place: text === undefined ? undefined : { text } };
  });
  await first.handle.destroy();
  first.root.remove();
  expect(press("m", { ctrlKey: true }).defaultPrevented, "the hold hears it").toBe(true);

  const answers: unknown[] = [];
  const second = await build((made) => {
    const cursor = leftCursor(made.view.dom);
    if (cursor !== undefined) answers.push(returnToTheCursor(made, cursor));
  });
  expect(answers).toEqual(["back"]);
  expect(press("Tab").defaultPrevented, "the browser moves the focus").toBe(false);
  expect(second.handle.getMarkdown()).toBe(list);
  expect(press("Tab").defaultPrevented, "the next Tab is typing again").toBe(true);
  await second.handle.destroy();
});
