/** The caret placement of "Drawing transitions": where a row's caret starts, and the shape of one
 *  step's reading (`readStep`, `./transitions.ts`, reads the head's editor after every step).
 *
 *  The caret is placed in ProseMirror's own selection - fixture setup, as the plan allows - at an
 *  offset into the first paragraph of the first task of the document: 0 is immediately before
 *  the comment, 1 immediately after it. Every edit after that is a real key of the browser's
 *  keyboard or a step of an input method (`Input.imeSetComposition` and `Input.insertText`,
 *  `./transitions.ts`). */

import type { DocumentJSON } from "@legion/proof-editor/document-json";

import { documentEditor } from "../editor";
import { expect, type Page } from "../test";
import { type EditorState, settledEditor } from "./surfaces";
import { htmlOccurrences } from "./trees";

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

/** Whether the head's tree holds a comment the predicate takes. */
export function holdsForm(doc: DocumentJSON): boolean {
  return htmlOccurrences(doc).some((occurrence) => occurrence.qualifies);
}
