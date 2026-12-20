/** The caret placement of "Drawing transitions" and the reading after each step: where a row's
 *  caret starts, and what it holds of the head's editor after every step it takes.
 *
 *  The caret is placed in ProseMirror's own selection - fixture setup, as the plan allows - at an
 *  offset into the first paragraph of the first task of the document: 0 is immediately before
 *  the comment, 1 immediately after it. Every edit after that is a real key of the browser's
 *  keyboard or a step of an input method (`Input.imeSetComposition` and `Input.insertText`,
 *  `./transitions.ts`). After each step the page is read through its view (`settledEditor`), and
 *  each `html` node must be drawn as the predicate reads that very tree, and each comment the
 *  head hides must draw its mark, and the page's selection cover its element, exactly while the
 *  editor's selection covers it (`expectMarksFollowSelection`). */

import type { DocumentJSON } from "@legion/proof-editor/document-json";

import { documentEditor } from "../editor";
import { expect, type Page } from "../test";
import {
  type EditorState,
  expectHtmlFollowsPredicate,
  expectMarksFollowSelection,
  settledEditor,
} from "./surfaces";
import { capturingTransitions, expectationFor, recordStep } from "./transitions-main";
import { comparable, htmlOccurrences } from "./trees";

/** Puts ProseMirror's caret at `offset` into the first paragraph of the document's first task,
 *  once the editor has the focus, and waits until the view holds it. */
export async function placeCaretInTask(page: Page, offset: number): Promise<number> {
  await documentEditor(page).focus();
  const position = await page.evaluate((into) => {
    type PmNode = {
      type: { name: string };
      attrs: Record<string, unknown>;
      firstChild: PmNode | null;
      descendants(visit: (node: PmNode, position: number) => boolean): void;
    };
    const view = window.__unreadCaretView as unknown as
      | {
          state: {
            doc: PmNode;
            selection: { toJSON(): { type: string }; constructor: unknown };
            tr: { setSelection(selection: unknown): unknown };
          };
          dispatch(transaction: unknown): void;
          focus(): void;
        }
      | undefined;
    if (view === undefined) throw new Error("no document view is kept on the page");
    let at: number | undefined;
    view.state.doc.descendants((node, position) => {
      if (at !== undefined) return false;
      if (node.type.name === "list_item" && typeof node.attrs.checked === "boolean") {
        // The item's first child, its paragraph, opens right inside the item.
        at = position + 2 + into;
        return false;
      }
      return true;
    });
    if (at === undefined) throw new Error("the document holds no task");
    const current = view.state.selection;
    if (current.toJSON().type !== "text") {
      throw new Error(`the focused editor holds a ${current.toJSON().type} selection`);
    }
    const TextSelection = current.constructor as {
      create(doc: PmNode, anchor: number): unknown;
    };
    view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, at)));
    view.focus();
    return at;
  }, offset);
  await expect
    .poll(async () => (await settledEditor(page, "document")).selection, {
      message: `the caret stands at ${position}`,
    })
    .toEqual({ anchor: position, head: position, type: "text" });
  return position;
}

/** One step's reading of the head's editor. */
export interface StepReading {
  readonly step: string;
  readonly head: EditorState;
}

/** Reads the page after the step `key` names (`<fixture>/<step>`). In the capture
 *  (`capturingTransitions`, run with hiding switched off) it asserts that every html node is drawn
 *  shown and records the step's comparable document, selection and drawn nodes. Otherwise it holds
 *  each `html` node's drawing to the predicate read off the editor's own tree and each hidden
 *  comment's mark to the selection, and holds the document and the selection to the recorded entry
 *  (`transitions-main.json`), so a key that edits differently while the comment is hidden fails
 *  here, naming its step. Answers the reading for the row's record. */
export async function readStep(
  step: string,
  head: Page,
  ids: ReadonlySet<string>,
  key: string
): Promise<StepReading> {
  const state = await settledEditor(head, "document");
  const tree = comparable(state.doc, ids);
  const shown = state.html.map((node) => node.shown);
  if (capturingTransitions) {
    expect(shown, `${step}: with hiding off, every html node is drawn shown`).toEqual(
      shown.map(() => true)
    );
    recordStep(key, { selection: state.selection, shown, tree });
    return { head: state, step };
  }
  const occurrences = htmlOccurrences(state.doc);
  expectHtmlFollowsPredicate(state, occurrences, `${step} on the head`);
  expectMarksFollowSelection(state, occurrences, `${step} on the head`);
  const expected = expectationFor(key);
  expect(tree, `${step}: the document after the step`).toEqual(expected.tree);
  expect(state.selection, `${step}: the selection after the step`).toEqual(expected.selection);
  return { head: state, step };
}

/** Whether the head's tree holds a comment the predicate takes. */
export function holdsForm(doc: DocumentJSON): boolean {
  return htmlOccurrences(doc).some((occurrence) => occurrence.qualifies);
}
