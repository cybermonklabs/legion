/** The caret placement of "Drawing transitions" and the comparison after each step: where a row's
 *  caret starts, and what it compares between the head and pinned main after every step it takes.
 *
 *  The caret is placed in ProseMirror's own selection - fixture setup, as the plan allows - at an
 *  offset into the first paragraph of the first task of the document: 0 is immediately before
 *  the comment, 1 immediately after it. Every edit after that is a real key of the browser's
 *  keyboard or a step of an input method (`Input.imeSetComposition` and `Input.insertText`,
 *  `./pinned-transitions.ts`). After each step both pages are read through their views
 *  (`settledEditor`), and the head's tree and selection must equal pinned main's, its fixture
 *  block ids kept and only the ids of blocks a step made renamed by order (`comparable`), while
 *  each `html` node is drawn as the predicate reads that very tree on the head and as written on
 *  pinned main, and each comment the head hides draws its mark exactly while the head's selection
 *  covers it (`expectMarksFollowSelection`).
 *
 *  A view that takes no edit is selected in as a reader selects in it, with a drag of the mouse
 *  (`dragAcrossTask`). */

import type { DocumentJSON } from "@legion/proof-editor/document-json";

import { documentEditor } from "../editor";
import { expect, type Locator, type Page } from "../test";
import {
  type EditorState,
  expectHtmlFollowsPredicate,
  expectMarksFollowSelection,
  settledEditor,
} from "./surfaces";
import { comparable, comparableDifferences, htmlOccurrences } from "./trees";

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

/** One step's reading of both builds. */
export interface StepReading {
  readonly step: string;
  readonly head: EditorState;
  readonly pinned: EditorState;
}

/** Reads both pages after `step` and asserts the head's tree and selection are pinned main's, the
 *  head draws each `html` node as the predicate reads its own tree and marks each one it hides
 *  exactly while its selection covers it, and pinned main draws every one. Answers the reading
 *  for the row's record. */
export async function compareStep(
  step: string,
  head: Page,
  pinned: Page,
  fixtureIds: ReadonlySet<string>
): Promise<StepReading> {
  const read = async (): Promise<{ head: EditorState; pinned: EditorState }> => ({
    head: await settledEditor(head, "document"),
    pinned: await settledEditor(pinned, "document"),
  });
  // Both pages apply the step on their own timing, so both are read until they agree or the
  // project's timeout says the head and pinned main took the step differently. The poll answers
  // each difference, so a timeout names it: the head's value first, then pinned main's.
  await expect
    .poll(
      async () => {
        const both = await read();
        const differences = comparableDifferences(both.pinned.doc, both.head.doc, fixtureIds);
        const held = JSON.stringify(both.head.selection);
        const wanted = JSON.stringify(both.pinned.selection);
        if (held !== wanted) differences.push(`selection ${held}, not ${wanted}`);
        return differences;
      },
      { message: `${step}: the head's tree and selection are pinned main's` }
    )
    .toEqual([]);
  const both = await read();
  expect(comparable(both.head.doc, fixtureIds), `${step}: tree`).toEqual(
    comparable(both.pinned.doc, fixtureIds)
  );
  expect(both.head.selection, `${step}: selection`).toEqual(both.pinned.selection);
  expectHtmlFollowsPredicate(both.head, htmlOccurrences(both.head.doc), `${step} on the head`);
  expectMarksFollowSelection(both.head, htmlOccurrences(both.head.doc), `${step} on the head`);
  expect(
    both.pinned.html.map((node) => node.shown),
    `${step}: pinned main draws every html node`
  ).toEqual(both.pinned.html.map(() => true));
  return { head: both.head, pinned: both.pinned, step };
}

/** Whether the head's tree holds a comment the predicate takes. */
export function holdsForm(doc: DocumentJSON): boolean {
  return htmlOccurrences(doc).some((occurrence) => occurrence.qualifies);
}

/** Drags a selection with the mouse across the first paragraph of the first task `root` draws, as
 *  a reader selects it, from the task's box into the block after the paragraph. The drag starts
 *  just past the box, in its end margin, where the paragraph and its comment start: Chromium
 *  starts no selection from a press on a checkbox. */
export async function dragAcrossTask(page: Page, root: Locator): Promise<void> {
  const item = root.locator('li[data-item-type="task"]').first();
  const box = item.locator('input[type="checkbox"]').first();
  const block = item.locator("h1, h2, h3, h4, h5, h6, blockquote").first();
  await expect(box, "the task's box is drawn").toBeVisible();
  await expect(block, "the block after the task's first paragraph is drawn").toBeVisible();
  await item.scrollIntoViewIfNeeded();
  // The wait above drew the task's box, and a drawn element has a box, so it has one.
  const from = await box.boundingBox();
  // The block after the paragraph was waited for above too, so its box is there as well.
  const to = await block.boundingBox();
  if (from === null || to === null) throw new Error("the task form has no layout");
  await page.mouse.move(from.x + from.width + 1, from.y + from.height / 2);
  await page.mouse.down();
  await page.mouse.move(to.x + to.width / 2, to.y + to.height / 2, { steps: 10 });
  await page.mouse.up();
}
