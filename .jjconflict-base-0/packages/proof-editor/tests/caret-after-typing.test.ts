import { expect, test } from "bun:test";
import { TextSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { ySyncPluginKey } from "y-prosemirror";
import { withMarksEditor } from "./marks-editor";

function theBrowserTyped(view: EditorView, text: string, caret: "after" | "before"): number {
  const at = view.state.selection.from;
  view.someProp("handleTextInput", (handleTextInput) =>
    handleTextInput(view, at, at, text, () => view.state.tr.insertText(text, at, at))
  );
  const tr = view.state.tr.insertText(text, at, at);
  view.dispatch(
    tr.setSelection(TextSelection.create(tr.doc, caret === "before" ? at : at + text.length))
  );
  return at;
}

function lastBlock(view: EditorView): string {
  return view.state.doc.lastChild?.textContent ?? "";
}

test("a character the browser leaves the caret in front of still ends with the caret after it", async () => {
  await withMarksEditor("Original paragraph.", ({ press, view }) => {
    view.dispatch(
      view.state.tr.setSelection(
        TextSelection.create(view.state.doc, view.state.doc.content.size - 1)
      )
    );
    press("Enter");
    expect(lastBlock(view)).toBe("");

    const at = theBrowserTyped(view, "P", "before");
    expect(view.state.selection.from).toBe(at + 1);
    theBrowserTyped(view, "a", "after");
    theBrowserTyped(view, "n", "after");
    expect(lastBlock(view)).toBe("Pan");
  });
});

test("a character the browser leaves the caret after is left exactly where it is", async () => {
  await withMarksEditor("Original paragraph.", ({ view }) => {
    view.dispatch(
      view.state.tr.setSelection(
        TextSelection.create(view.state.doc, view.state.doc.content.size - 1)
      )
    );
    const at = theBrowserTyped(view, "x", "after");
    expect(view.state.selection.from).toBe(at + 1);
    expect(lastBlock(view)).toBe("Original paragraph.x");
  });
});

test("another person's insert at the caret leaves the caret in front of it, as it always did", async () => {
  await withMarksEditor("Original paragraph.", ({ view }) => {
    const at = 1;
    view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, at)));
    const tr = view.state.tr.insertText("Their words. ", at, at);
    view.dispatch(
      tr.setSelection(TextSelection.create(tr.doc, at)).setMeta(ySyncPluginKey, {
        isChangeOrigin: true,
      })
    );
    expect(view.state.selection.from).toBe(at);
    expect(lastBlock(view)).toBe("Their words. Original paragraph.");
  });
});
