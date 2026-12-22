/**
 * A document holding a requirement and the keystrokes of a list in it, for the web rows of the
 * creation hold: the editor declines a document's first list while creation is held, and the
 * status corner says so (`features/doc/creation-hold-line.ts`).
 */

import { type EditorView, TextSelection, Y } from "@legion/proof-editor/testing";

import { fixture } from "./pmdoc-fixtures";

/** The corpus document holding a requirement (`editor-frames-requirement`), as stored. */
export function requirementUpdate(): Uint8Array {
  return Uint8Array.from(
    Buffer.from(fixture("editor-frames-requirement").yjs_update_v1_b64, "base64")
  );
}

/** A server's document holding that requirement. */
export function serverWithRequirement(): Y.Doc {
  const server = new Y.Doc();
  Y.applyUpdate(server, requirementUpdate());
  return server;
}

/** The position of the start of the requirement's first text block in `view`. */
function requirementStart(view: EditorView): number {
  let at = -1;
  view.state.doc.descendants((node, pos) => {
    if (at !== -1) return false;
    if (node.type.name === "requirement") {
      at = pos + 2;
      return false;
    }
    return true;
  });
  if (at === -1) throw new Error("the document holds a requirement");
  return at;
}

/** Types `text` at the start of the requirement's first paragraph, one character at a time, as a
 *  keystroke reaches the editor: every plugin's `handleTextInput` first, its input rules among
 *  them, and the browser's own insert where none takes it. */
export function typeInRequirement(view: EditorView, text: string): void {
  let at = requirementStart(view);
  for (const character of text) {
    view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, at)));
    const insert = () => view.state.tr.insertText(character, at, at);
    const taken = view.someProp("handleTextInput", (handle) =>
      handle(view, at, at, character, insert)
    );
    if (taken !== true) view.dispatch(insert());
    at = view.state.selection.from;
  }
}

/** The types of the requirement's children in `view`, in order. */
export function requirementChildren(view: EditorView): string[] {
  const children: string[] = [];
  view.state.doc.descendants((node) => {
    if (node.type.name !== "requirement") return children.length === 0;
    node.forEach((child) => {
      children.push(child.type.name);
    });
    return false;
  });
  return children;
}
