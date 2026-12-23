import { describe, expect, test } from "bun:test";
import type { EditorView } from "@milkdown/kit/prose/view";
import { comment, suggestReplace } from "proof-sdk-upstream/src/editor/plugins/marks";
import { recordMarkHistoryPlugin } from "../src/record-mark-history";
import { removeRecordMark, retypeMark } from "../src/record-mark-retype";
import { withMarksEditor } from "./marks-editor";

const BY = "alice";
const SENTENCE = "The quick brown fox";
// "quick brown" inside the paragraph "The quick brown fox" (the paragraph opens at 0, text at 1).
const RANGE = { from: 5, to: 16 };
const BROWN = { from: 11, to: 16 };

function markTypes(view: EditorView): string[] {
  const types: string[] = [];
  view.state.doc.descendants((node) => {
    if (!node.isText) return true;
    for (const mark of node.marks) types.push(mark.type.name);
    return true;
  });
  return types;
}

function spansOf(view: EditorView, markId: string): { from: number; to: number }[] {
  const spans: { from: number; to: number }[] = [];
  view.state.doc.descendants((node, pos) => {
    if (!node.isText) return true;
    if (node.marks.some((mark) => mark.attrs.id === markId)) {
      const last = spans[spans.length - 1];
      if (last !== undefined && last.to === pos) last.to = pos + node.nodeSize;
      else spans.push({ from: pos, to: pos + node.nodeSize });
    }
    return true;
  });
  return spans;
}

function markAttrs(view: EditorView, markId: string): Record<string, unknown> | undefined {
  let attrs: Record<string, unknown> | undefined;
  view.state.doc.descendants((node) => {
    attrs ??= node.marks.find((mark) => mark.attrs.id === markId)?.attrs;
    return attrs === undefined;
  });
  return attrs;
}

const NOTHING_RECORDED = { history: 0, yjs: 0 };

// Each row runs with both kinds of undo. With shared undo, the kind Dispatch's room editor takes,
// Undo and Redo are Yjs's (`EditorUndoManager`), and both managers record what the editor writes.
// With local undo, Undo and Redo are ProseMirror history's, and the Yjs manager captures nothing
// (`connectWithLocalUndo`): it reads 0 whatever the editor writes, so there a row's `yjs: 0`
// checks nothing, and its history depth and the marks it leaves are what it checks.

for (const undo of ["local", "shared"] as const) {
  describe(`${undo} undo`, () => {
    const withEditor = (run: Parameters<typeof withMarksEditor>[1]) =>
      withMarksEditor(SENTENCE, run, { undo });

    test("after a Comment → Ask switch neither undo manager holds a step, and undo, undo, redo write no record mark", async () => {
      await withEditor(({ depths, press, view }) => {
        const start = comment(view, "quick brown", BY, "", RANGE);
        const ask = retypeMark(view, start.id, "ask", BY);
        if ("refused" in ask) throw new Error(`the ask retype was refused: ${ask.refused}`);
        expect(markTypes(view)).toEqual(["dispatchAsk"]);
        expect(depths()).toEqual(NOTHING_RECORDED);
        press("Mod-z");
        press("Mod-z");
        press("Mod-Shift-z");
        expect(markTypes(view)).toEqual(["dispatchAsk"]);
      });
    });

    test("after a cancelled comment neither undo manager holds a step, and undo and redo write no record mark", async () => {
      await withEditor(({ depths, press, view }) => {
        const start = comment(view, "quick brown", BY, "", RANGE);
        expect(removeRecordMark(view, start.id)).toBe(true);
        expect(markTypes(view)).toEqual([]);
        expect(depths()).toEqual(NOTHING_RECORDED);
        press("Mod-z");
        press("Mod-Shift-z");
        expect(markTypes(view)).toEqual([]);
      });
    });

    test("beside a recorded suggestion the composer's writes still leave no undo step", async () => {
      await withEditor(({ depths, handle, press, view }) => {
        // A recorded suggestion: the bar wrote its mark with no replacement, and the server projects
        // the replacement and its own time into the marks map, which the browser reads without
        // touching the document. Upstream's creators then restamp that mark's attributes on every
        // later mark write: a removal and an addition of the same mark, which take nothing from it.
        const suggestion = suggestReplace(view, "quick", "bob", "", { from: 5, to: 10 });
        if (suggestion === null) throw new Error("the suggestion was not written");
        handle.applyRemoteMarks(
          {
            [suggestion.id]: {
              by: "bob",
              content: "red",
              createdAt: "2026-01-01T00:00:00.000Z",
              kind: "replace",
              quote: "quick",
              status: "pending",
            },
          },
          { hydrateAnchors: false }
        );
        expect(markAttrs(view, suggestion.id)?.content).toBe("");

        const start = comment(view, "brown", BY, "", BROWN);
        expect(markAttrs(view, suggestion.id)?.content).toBe("red");
        const ask = retypeMark(view, start.id, "ask", BY);
        if ("refused" in ask) throw new Error(`the ask retype was refused: ${ask.refused}`);
        expect(depths()).toEqual(NOTHING_RECORDED);
        press("Mod-z");
        press("Mod-z");
        press("Mod-Shift-z");
        expect(markTypes(view)).toEqual(["proofSuggestion", "dispatchAsk"]);
      });
    });

    test("a bar action over the open composer's own mark, which the margin then removes, leaves no undo step", async () => {
      await withEditor(({ depths, press, view }) => {
        // The reader comments on "quick brown", then refines the selection to "brown" before closing
        // that composer: the second comment sits inside the first composer's mark (LEGION-458), the
        // margin removes the first and the second composer takes over, as `composeForMark` does.
        const first = comment(view, "quick brown", BY, "", RANGE);
        const second = comment(view, "brown", BY, "", BROWN);
        expect(spansOf(view, first.id)).toEqual([RANGE]);
        removeRecordMark(view, first.id);
        expect(spansOf(view, second.id)).toEqual([BROWN]);
        expect(depths()).toEqual(NOTHING_RECORDED);
        removeRecordMark(view, second.id);
        press("Mod-z");
        press("Mod-z");
        press("Mod-Shift-z");
        expect(markTypes(view)).toEqual([]);
      });
    });

    test("a bar Comment over text another record's comment covers leaves that comment whole and is no undo step", async () => {
      await withEditor(({ depths, press, view }) => {
        // Bob's recorded comment covers "quick brown"; Alice's bar Comment over "brown" sits inside
        // it rather than cutting "brown" out of it (LEGION-458), so the creation removes nothing and
        // is the composer's own write, which undo does not take back.
        const bob = comment(view, "quick brown", "bob", "", RANGE);
        const alice = comment(view, "brown", BY, "", BROWN);
        expect(spansOf(view, bob.id)).toEqual([RANGE]);
        expect(spansOf(view, alice.id)).toEqual([BROWN]);
        expect(depths()).toEqual(NOTHING_RECORDED);
        press("Mod-z");
        expect(spansOf(view, bob.id)).toEqual([RANGE]);
        expect(spansOf(view, alice.id)).toEqual([BROWN]);
      });
    });

    test("a record-mark removal removeRecordMark did not make keeps its undo step", async () => {
      await withEditor(({ depths, press, view }) => {
        // Only removeRecordMark labels its removal as the composer's own, with a key and value no
        // other module holds. Any other removal of a record mark - here one carrying string metas
        // named like that key - is an edit, and one undo restores the span.
        const bob = comment(view, "quick brown", "bob", "", RANGE);
        const mark = view.state.doc
          .nodeAt(RANGE.from)
          ?.marks.find((candidate) => candidate.attrs.id === bob.id);
        if (mark === undefined) throw new Error("Bob's comment mark is not in the document");
        view.dispatch(
          view.state.tr
            .setMeta("recordMarkRemoval", true)
            .setMeta("recordMarkRemoval$", true)
            .removeMark(RANGE.from, RANGE.to, mark)
        );
        expect(spansOf(view, bob.id)).toEqual([]);
        expect(depths().history).toBe(1);
        if (undo === "shared") expect(depths().yjs).toBe(1);
        press("Mod-z");
        expect(spansOf(view, bob.id)).toEqual([RANGE]);
        if (undo === "shared") expect(depths()).toEqual({ history: 1, yjs: 0 });
      });
    });

    test("the reader's own edits stay undoable", async () => {
      await withEditor(({ depths, press, view }) => {
        view.dispatch(view.state.tr.insertText("!", 20, 20));
        expect(view.state.doc.textContent).toBe("The quick brown fox!");
        // With shared undo both managers record the reader's own edit: the positive control for
        // every `yjs: 0` above, which would also read 0 if the Yjs manager had stopped recording.
        // With local undo the Yjs manager records nothing, and Undo and Redo are the history's.
        expect(depths()).toEqual({ history: 1, yjs: undo === "shared" ? 1 : 0 });
        press("Mod-z");
        expect(view.state.doc.textContent).toBe("The quick brown fox");
        if (undo === "shared") expect(depths()).toEqual({ history: 1, yjs: 0 });
        press("Mod-Shift-z");
        expect(view.state.doc.textContent).toBe("The quick brown fox!");
      });
    });
  });
}

// The control for the rows above: without the plugin, prosemirror-history records every mark
// write, and undo, undo, redo leaves the comment mark in the document again - the defect the
// plugin exists for.
test("without the plugin, undo, undo, redo puts the comment mark back", async () => {
  await withMarksEditor(SENTENCE, ({ depths, press, view }) => {
    const plugin = recordMarkHistoryPlugin.plugin();
    view.updateState(
      view.state.reconfigure({
        plugins: view.state.plugins.filter((candidate) => candidate !== plugin),
      })
    );
    const start = comment(view, "quick brown", BY, "", RANGE);
    const ask = retypeMark(view, start.id, "ask", BY);
    if ("refused" in ask) throw new Error(`the ask retype was refused: ${ask.refused}`);
    expect(depths().history).toBe(3);
    press("Mod-z");
    press("Mod-z");
    press("Mod-Shift-z");
    expect(markTypes(view)).toContain("proofComment");
  });
});
