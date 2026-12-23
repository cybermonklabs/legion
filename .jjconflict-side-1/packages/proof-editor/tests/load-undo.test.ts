import { expect, setSystemTime, test } from "bun:test";
import { AllSelection, TextSelection } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { createHeadlessProof } from "../src/lib-headless.js";
import { type MarksEditor, typeText, withMarksEditor } from "./marks-editor";
import { pastePlainText } from "./paste";

/** A numbered, a bullet and a task list, each with a nested item above `Target`. */
const LISTS = [
  "9. Parent\n   1. Child\n10. Target\n",
  "- Parent\n  - Child\n- Target\n",
  "- [ ] Parent\n  - [x] Child\n- [ ] Target\n",
];

function caretInTarget(view: EditorView): void {
  let caret = 0;
  view.state.doc.descendants((node, pos) => {
    if (node.isText && node.text?.includes("Target")) caret = pos + node.text.indexOf("Target") + 3;
  });
  view.dispatch(view.state.tr.setSelection(TextSelection.create(view.state.doc, caret)));
  view.dom.focus();
}

/** The two ways a host loads a stored text: its Markdown, or the tree the server read of it. */
const LOADS = {
  setMarkdown: async ({ handle }: MarksEditor, markdown: string) => handle.setMarkdown(markdown),
  setDocumentJSON: async ({ handle }: MarksEditor, markdown: string) => {
    const { parseMarkdown } = await createHeadlessProof({});
    handle.setDocumentJSON(parseMarkdown(markdown).toJSON() as never);
  },
};

for (const [load, loadText] of Object.entries(LOADS)) {
  for (const markdown of LISTS) {
    for (const [edit, makeEdit] of [
      ["a typed letter", (view: EditorView) => typeText(view, "x")],
      ["a paste", (view: EditorView) => pastePlainText(view, "word")],
    ] as const) {
      test(`after ${load}, one undo of ${edit} as the first edit keeps the loaded text: ${JSON.stringify(markdown)}`, async () => {
        await withMarksEditor(
          "",
          async (editor) => {
            const { press, view } = editor;
            await loadText(editor, markdown);
            caretInTarget(view);
            const loaded = view.state.doc.toJSON();
            makeEdit(view);
            expect(view.state.doc.toJSON()).not.toEqual(loaded);
            press("Mod-z");
            expect(view.state.doc.toJSON()).toEqual(loaded);
          },
          { proofMarks: false }
        );
      });
    }
  }
}

for (const markdown of LISTS) {
  test(`an undo past the first edit, made 1 s after the load, keeps the loaded text: ${JSON.stringify(markdown)}`, async () => {
    try {
      await withMarksEditor(
        "",
        ({ handle, press, view }) => {
          handle.setMarkdown(markdown);
          caretInTarget(view);
          const loaded = view.state.doc.toJSON();
          setSystemTime(new Date(Date.now() + 1000));
          typeText(view, "x");
          press("Mod-z");
          press("Mod-z");
          expect(view.state.doc.toJSON()).toEqual(loaded);
        },
        { proofMarks: false }
      );
    } finally {
      setSystemTime();
    }
  });
}

// A step that reaches the document's start and end maps through a later load whole, so an undo of
// it would bring back what the load replaced unless the load starts a fresh history.
test("after a newer load, an undo of an edit over the whole text keeps the newer text", async () => {
  await withMarksEditor(
    "",
    ({ handle, press, view }) => {
      handle.setMarkdown("Older text.\n");
      view.dispatch(view.state.tr.setSelection(new AllSelection(view.state.doc)));
      typeText(view, "Mine");
      handle.setMarkdown("Newer text.\n");
      const newer = view.state.doc.toJSON();
      press("Mod-z");
      expect(view.state.doc.toJSON()).toEqual(newer);
    },
    { proofMarks: false }
  );
});

// Emptying a history takes its plugin out of the editor and puts a new one back, and every plugin
// view is remade with it; a host that loads text after text, with no edit between, pays nothing.
test("a load into an editor with nothing to undo or redo keeps the editor's plugins", async () => {
  await withMarksEditor(
    "",
    ({ handle, view }) => {
      handle.setMarkdown("Older text.\n");
      const plugins = view.state.plugins;
      handle.setMarkdown("Newer text.\n");
      handle.setDocumentJSON(view.state.doc.toJSON() as never);
      expect(view.state.plugins).toBe(plugins);
    },
    { proofMarks: false }
  );
});

test("in an editor with shared undo, an undo after a load keeps the loaded text", async () => {
  await withMarksEditor(
    "Seeded text.",
    ({ handle, press, view }) => {
      view.dispatch(view.state.tr.setSelection(TextSelection.atEnd(view.state.doc)));
      view.dom.focus();
      typeText(view, " Mine.");
      handle.setMarkdown("Loaded text.\n");
      const loaded = view.state.doc.toJSON();
      press("Mod-z");
      expect(view.state.doc.toJSON()).toEqual(loaded);
    },
    { proofMarks: false, undo: "shared" }
  );
});
