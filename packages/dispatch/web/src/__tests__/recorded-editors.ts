import { TextSelection } from "@legion/proof-editor/testing";
import { within } from "@testing-library/react";

import { loadDocumentTransport } from "../features/doc/connection";
import { type CreateEditor, createEditor, type EditorHandle } from "../features/doc/editor";
import { editorAttributes } from "../features/doc/editor-attributes";
import type { DocumentRuntimeValue } from "../features/doc/runtime";
import { onRealTurns } from "./fake-clock";

/** The documents' own editor, each handle it built, and the lookup of one by its name. */
export interface RecordedEditors {
  /** Every handle the editor built, in the order it built them. */
  readonly handles: EditorHandle[];
  /** The editor named `name` once it holds its text, among the elements of `scope` (the whole
   *  document where none is given), with the handle that built it. */
  named(name: string, scope?: HTMLElement): Promise<{ box: HTMLElement; handle: EditorHandle }>;
  /** The runtime a test provides (`DocumentRuntime`) in place of the page's own. */
  readonly runtime: DocumentRuntimeValue;
}

/**
 * The documents' own editor (`features/doc/editor.ts`'s `createEditor`), keeping each handle it
 * builds: for a test of a field drawn in the real editor, which it drives through the editor's
 * own transactions, since happy-dom delivers no keystroke to ProseMirror.
 */
export function recordedEditors(): RecordedEditors {
  const handles: EditorHandle[] = [];
  const recording: CreateEditor = async (root, options) => {
    const handle = await createEditor(root, options);
    handles.push(handle);
    return handle;
  };
  return {
    handles,
    async named(name, scope = document.body) {
      const box = await within(scope).findByRole("textbox", { name });
      const handle = handles.find((candidate) => candidate.view.dom === box);
      if (handle === undefined) throw new Error(`no editor of this test is named ${name}`);
      return { box, handle };
    },
    runtime: { createEditor: recording, loadTransport: loadDocumentTransport },
  };
}

/**
 * Lets the real event loop turn, each turn inside act (`onRealTurns`), until each priority
 * description the page draws holds its editor under the name the page gives it
 * (`PriorityDescription`). While it is built the editor's text box has no name, then the
 * documents' own (`editorAttributes`), and the page names it in the commit its build's end sets,
 * so a build that ends in these turns sets the page's state inside act. `each` runs before each
 * turn, as a page that holds its editor's build until a test lets it go lets it go there. With no
 * description drawn it answers at once and runs nothing.
 */
export async function descriptionsDrawn(each?: () => void): Promise<void> {
  await onRealTurns(
    () =>
      [...document.querySelectorAll(".dispatch-description")].every((box) => {
        const name = box.querySelector('[role="textbox"]')?.getAttribute("aria-label");
        return typeof name === "string" && name !== editorAttributes["aria-label"];
      }),
    "each description the page draws holds its editor",
    each === undefined ? {} : { each }
  );
}

/** Where the editor's last text block ends: the caret a click after its last word leaves. */
function endOfText(handle: EditorHandle): number {
  let end = 0;
  handle.view.state.doc.descendants((node, pos) => {
    if (node.isTextblock) end = pos + 1 + node.content.size;
    return true;
  });
  return end;
}

/** Writes `text` after the editor's last word as a keystroke reaches the editor - every
 *  plugin's `handleTextInput` is offered it first, as the authorship tracker of the documents'
 *  editor reads it, and the text goes in as the browser puts it in where none takes it - and
 *  makes the run `bold` of it bold through the editor's own strong mark, as its Mod-b does over
 *  a selection. */
export function writeAtEnd(handle: EditorHandle, text: string, bold?: string): void {
  const { view } = handle;
  const end = endOfText(handle);
  view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, end)));
  const insert = () => view.state.tr.insertText(text, end, end);
  const taken = view.someProp("handleTextInput", (handleTextInput) =>
    handleTextInput(view, end, end, text, insert)
  );
  if (taken !== true) view.dispatch(insert());
  if (bold === undefined) return;
  const from = end + text.indexOf(bold);
  const strong = view.state.schema.marks.strong;
  if (strong === undefined || from < end) throw new Error(`"${bold}" is not in "${text}"`);
  view.dispatch(view.state.tr.addMark(from, from + bold.length, strong.create()));
}

/** Selects the first run of the editor's text that reads `quote`, as a drag over it does. */
export function selectText(handle: EditorHandle, quote: string): void {
  const { view } = handle;
  let from: number | undefined;
  view.state.doc.descendants((node, pos) => {
    if (from !== undefined || !node.isText) return from === undefined;
    const at = node.text?.indexOf(quote) ?? -1;
    if (at >= 0) from = pos + at;
    return false;
  });
  if (from === undefined) throw new Error(`"${quote}" is not in the editor`);
  view.dispatch(
    view.state.tr.setSelection(TextSelection.create(view.state.doc, from, from + quote.length))
  );
}
