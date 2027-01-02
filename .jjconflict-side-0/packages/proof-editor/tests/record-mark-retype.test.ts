import { expect, test } from "bun:test";
import { EditorState } from "@milkdown/kit/prose/state";
import type { EditorView } from "@milkdown/kit/prose/view";
import { comment, getMarks, marksPluginKey } from "proof-sdk-upstream/src/editor/plugins/marks";
import { createAskMark } from "../src/dispatch-marks";
import type { MarkAction } from "../src/lib";
import {
  findRecordMark,
  placementOf,
  QUOTE_CONTEXT_CHARS,
  RECORD_MARK_TYPES,
  remarkRecordMark,
  removeRecordMark,
  retypeMark,
} from "../src/record-mark-retype";
import { type MarksEditor, withMarksEditor } from "./marks-editor";
import { cellHolding, cellPositions, endOfText, selectCells } from "./paste";

const BY = "alice";
const SENTENCE = "The quick brown fox";
const RANGE = { from: 5, to: 16 };

function marksInDoc(view: EditorView) {
  const marks: { type: string; id: unknown; from: number; to: number; kind?: unknown }[] = [];
  view.state.doc.descendants((node, pos) => {
    if (!node.isText) return true;
    for (const mark of node.marks) {
      marks.push({
        type: mark.type.name,
        id: mark.attrs.id,
        from: pos,
        to: pos + node.nodeSize,
        kind: mark.attrs.kind,
      });
    }
    return true;
  });
  return marks;
}

function markAttrs(view: EditorView, markId: string): Record<string, unknown> | undefined {
  let attrs: Record<string, unknown> | undefined;
  view.state.doc.descendants((node) => {
    if (!node.isInline) return true;
    for (const mark of node.marks) {
      if (
        attrs === undefined &&
        RECORD_MARK_TYPES.has(mark.type.name) &&
        mark.attrs.id === markId
      ) {
        attrs = mark.attrs;
      }
    }
    return true;
  });
  return attrs;
}

test("retypeMark replaces the mark with one of the new kind over the same text, under a new id", async () => {
  await withMarksEditor(SENTENCE, ({ view }) => {
    const start = comment(view, "quick brown", BY, "", RANGE);

    const ask = retypeMark(view, start.id, "ask", BY);
    if ("refused" in ask) throw new Error(`the ask retype was refused: ${ask.refused}`);
    expect(ask.quote).toBe("quick brown");
    expect(ask.markId).not.toBe(start.id);
    expect(marksInDoc(view)).toEqual([
      expect.objectContaining({ type: "dispatchAsk", id: ask.markId, from: 5, to: 16 }),
    ]);
    expect(findRecordMark(view.state.doc, ask.markId)).toEqual({
      ranges: [RANGE],
      type: "dispatchAsk",
    });

    const suggest = retypeMark(view, ask.markId, "suggest", BY);
    if ("refused" in suggest) throw new Error(`the suggest retype was refused: ${suggest.refused}`);
    expect(marksInDoc(view)).toEqual([
      expect.objectContaining({
        type: "proofSuggestion",
        id: suggest.markId,
        from: 5,
        to: 16,
        kind: "replace",
      }),
    ]);
    expect(getMarks(view.state).map((mark) => ({ id: mark.id, kind: mark.kind }))).toEqual([
      { id: suggest.markId, kind: "replace" },
    ]);

    const back = retypeMark(view, suggest.markId, "comment", BY);
    if ("refused" in back) throw new Error(`the comment retype was refused: ${back.refused}`);
    expect(marksInDoc(view)).toEqual([
      expect.objectContaining({ type: "proofComment", id: back.markId, from: 5, to: 16 }),
    ]);
    expect(Object.keys(marksPluginKey.getState(view.state)?.metadata ?? {})).toEqual([back.markId]);
  });
});

test("retypeMark refuses, changing nothing, a mark the document does not hold and a suggestion upstream will not write", async () => {
  await withMarksEditor(SENTENCE, ({ view }) => {
    const start = comment(view, "quick brown", BY, "", RANGE);
    const before = marksInDoc(view);
    expect(retypeMark(view, "never", "ask", BY)).toEqual({ refused: "missing" });
    expect(marksInDoc(view)).toEqual(before);
    expect(retypeMark(view, start.id, "comment", BY)).toEqual({
      markId: start.id,
      placement: { blockId: expect.any(String), prefix: "The ", readings: 1, suffix: " fox" },
      quote: "quick brown",
    });
    expect(marksInDoc(view)).toEqual(before);
    const midWord = comment(view, "ick", BY, "", { from: 7, to: 10 });
    const withMidWord = marksInDoc(view);
    expect(retypeMark(view, midWord.id, "suggest", BY)).toEqual({ refused: "unmarkable" });
    expect(marksInDoc(view)).toEqual(withMidWord);
  });
  await withMarksEditor("| alpha | beta |\n| --- | --- |\n| x | y |", ({ view }) => {
    const across = comment(view, "alpha\nbeta", BY, "", { from: 4, to: 17 });
    const before = marksInDoc(view);
    expect(before.map((mark) => mark.type)).toEqual(["proofComment", "proofComment"]);
    expect(retypeMark(view, across.id, "suggest", BY)).toEqual({ refused: "unmarkable" });
    expect(marksInDoc(view)).toEqual(before);
    const ask = retypeMark(view, across.id, "ask", BY);
    if ("refused" in ask) throw new Error(`the ask retype was refused: ${ask.refused}`);
    expect(marksInDoc(view).map((mark) => mark.type)).toEqual(["dispatchAsk", "dispatchAsk"]);
  });
});

test("a retype onto text another record's mark of the new kind covers goes through and leaves that mark whole", async () => {
  await withMarksEditor(SENTENCE, ({ view }) => {
    const brown = { from: 11, to: 16 };
    const bob = comment(view, "quick brown", "bob", "", RANGE);
    const alice = createAskMark(view, [brown], BY);
    if (alice === null) throw new Error("the ask mark was not written");
    const bobsSpans = [
      expect.objectContaining({ type: "proofComment", id: bob.id, from: 5, to: 11 }),
      expect.objectContaining({ type: "proofComment", id: bob.id, from: 11, to: 16 }),
    ];
    const bobs = () => marksInDoc(view).filter((mark) => mark.id === bob.id);
    expect(bobs()).toEqual(bobsSpans);

    const asComment = retypeMark(view, alice.id, "comment", BY);
    if ("refused" in asComment) {
      throw new Error(`the comment retype was refused: ${asComment.refused}`);
    }
    expect(asComment.quote).toBe("brown");
    expect(findRecordMark(view.state.doc, asComment.markId)).toEqual({
      ranges: [brown],
      type: "proofComment",
    });
    expect(bobs()).toEqual(bobsSpans);

    const suggest = retypeMark(view, asComment.markId, "suggest", BY);
    if ("refused" in suggest) throw new Error(`the suggest retype was refused: ${suggest.refused}`);
    expect(bobs()).toEqual(bobsSpans);
    const back = retypeMark(view, suggest.markId, "ask", BY);
    if ("refused" in back) throw new Error(`the ask retype was refused: ${back.refused}`);
    expect(marksInDoc(view)).toEqual([
      expect.objectContaining({ type: "proofComment", id: bob.id, from: 5, to: 11 }),
      expect.objectContaining({ type: "proofComment", id: bob.id, from: 11, to: 16 }),
      expect.objectContaining({ type: "dispatchAsk", id: back.markId, from: 11, to: 16 }),
    ]);
    expect(findRecordMark(view.state.doc, bob.id)).toEqual({
      ranges: [RANGE],
      type: "proofComment",
    });
  });
});

test("removeRecordMark removes a provisional comment the unified marks system cannot see", async () => {
  await withMarksEditor(SENTENCE, ({ view }) => {
    const start = comment(view, "quick brown", BY, "", RANGE);
    expect(removeRecordMark(view, start.id)).toBe(true);
    expect(marksInDoc(view)).toEqual([]);
    expect(removeRecordMark(view, start.id)).toBe(false);
  });
});

function recordMarksOnInline(view: EditorView): string[] {
  const marks: string[] = [];
  view.state.doc.descendants((node) => {
    if (!node.isInline) return true;
    for (const mark of node.marks) {
      if (RECORD_MARK_TYPES.has(mark.type.name)) {
        marks.push(`${node.type.name}:${mark.type.name}#${mark.attrs.id}`);
      }
    }
    return true;
  });
  return marks;
}

function imagePosition(view: EditorView): number {
  let image = -1;
  view.state.doc.descendants((node, pos) => {
    if (node.type.name === "image" && image === -1) image = pos;
    return true;
  });
  if (image === -1) throw new Error("the document has no image");
  return image;
}

function wordEnd(view: EditorView, word: string): number {
  let end = -1;
  view.state.doc.descendants((node, pos) => {
    const at = node.isText ? (node.text ?? "").indexOf(word) : -1;
    if (at !== -1 && end === -1) end = pos + at + word.length;
    return true;
  });
  if (end === -1) throw new Error(`the document has no "${word}"`);
  return end;
}

test("a retype and a removal over a selection with an inline image leave no record mark on the image", async () => {
  await withMarksEditor("The quick ![pic](/p.png) brown fox", ({ view }) => {
    const start = comment(view, "quick \n brown", BY, "", { from: 5, to: wordEnd(view, "brown") });
    expect(recordMarksOnInline(view)).toContain(`image:proofComment#${start.id}`);
    const ask = retypeMark(view, start.id, "ask", BY);
    if ("refused" in ask) throw new Error(`the ask retype was refused: ${ask.refused}`);
    expect(recordMarksOnInline(view).filter((mark) => mark.includes(start.id))).toEqual([]);
    expect(recordMarksOnInline(view)).toContain(`image:dispatchAsk#${ask.markId}`);
    removeRecordMark(view, ask.markId);
    expect(recordMarksOnInline(view)).toEqual([]);
  });
});

test("a retype keeps a mark that starts on an inline image whole", async () => {
  await withMarksEditor("The ![pic](/p.png) brown fox", ({ view }) => {
    const image = imagePosition(view);
    const brownEnd = wordEnd(view, "brown");
    const start = comment(view, "\n brown", BY, "", { from: image, to: brownEnd });
    expect(findRecordMark(view.state.doc, start.id)).toEqual({
      ranges: [{ from: image, to: brownEnd }],
      type: "proofComment",
    });
    const ask = retypeMark(view, start.id, "ask", BY);
    if ("refused" in ask) throw new Error(`the ask retype was refused: ${ask.refused}`);
    expect(recordMarksOnInline(view)).toEqual([
      `image:dispatchAsk#${ask.markId}`,
      `text:dispatchAsk#${ask.markId}`,
    ]);
  });
});

test("a retype over an inline image another record's mark of the new kind holds leaves that mark on the image", async () => {
  await withMarksEditor("The quick ![pic](/p.png) brown fox", ({ view }) => {
    const image = imagePosition(view);
    const bob = comment(view, "\n", "bob", "", { from: image, to: image + 1 });
    const alice = createAskMark(view, [{ from: 5, to: wordEnd(view, "brown") }], BY);
    if (alice === null) throw new Error("the ask mark was not written");
    const asComment = retypeMark(view, alice.id, "comment", BY);
    if ("refused" in asComment) {
      throw new Error(`the comment retype was refused: ${asComment.refused}`);
    }
    expect(recordMarksOnInline(view)).toContain(`image:proofComment#${bob.id}`);
    expect(recordMarksOnInline(view)).toContain(`image:proofComment#${asComment.markId}`);
  });
});

test("retypeMark refuses a mark the document holds only on an inline image", async () => {
  await withMarksEditor("The quick ![pic](/p.png) brown fox", ({ view }) => {
    const image = imagePosition(view);
    const start = comment(view, "quick \n brown", BY, "", { from: 5, to: wordEnd(view, "brown") });
    view.dispatch(view.state.tr.delete(image + 1, wordEnd(view, "brown")));
    view.dispatch(view.state.tr.delete(5, image));
    expect(recordMarksOnInline(view)).toEqual([`image:proofComment#${start.id}`]);
    expect(findRecordMark(view.state.doc, start.id)).toBeNull();
    expect(retypeMark(view, start.id, "ask", BY)).toEqual({ refused: "missing" });
    expect(recordMarksOnInline(view)).toEqual([`image:proofComment#${start.id}`]);
    expect(removeRecordMark(view, start.id)).toBe(true);
    expect(recordMarksOnInline(view)).toEqual([]);
  });
});

const PARAGRAPH = "The quick brown fox jumps over the lazy dog.";
const QUOTE = "jumps over the lazy dog";

function quoteRange(text = PARAGRAPH): { from: number; to: number } {
  const at = text.indexOf(QUOTE) + 1;
  return { from: at, to: at + QUOTE.length };
}

function rewriteParagraph(view: EditorView, text: string): void {
  const paragraph = view.state.doc.child(0);
  view.dispatch(
    view.state.tr.replaceWith(1, 1 + paragraph.content.size, view.state.schema.text(text))
  );
}

function dropParagraph(view: EditorView): void {
  view.dispatch(view.state.tr.delete(0, view.state.doc.child(0).nodeSize));
}

function dropMark(view: EditorView, markId: string): void {
  const held = findRecordMark(view.state.doc, markId);
  if (held === null) throw new Error(`the document does not hold ${markId}`);
  const type = view.state.schema.marks[held.type];
  if (type === undefined) throw new Error(`no mark type ${held.type}`);
  const transaction = view.state.tr;
  for (const { from, to } of held.ranges) transaction.removeMark(from, to, type);
  view.dispatch(transaction);
}

function rebuildEditorState(view: EditorView): void {
  view.updateState(EditorState.create({ doc: view.state.doc, plugins: view.state.plugins }));
}

function placementFor(view: EditorView, range: { from: number; to: number }, quote: string) {
  const placement = placementOf(view.state.doc, [range], quote);
  if (placement === null || placement === "apart") throw new Error(`no placement for: ${quote}`);
  return placement;
}

const TWICE = "The quick brown fox jumps over the lazy dog. The vet looks at the lazy dog again.";
const REPEATED = "the lazy dog";
const SECOND = TWICE.indexOf(REPEATED, TWICE.indexOf(REPEATED) + 1) + 1;
const SECOND_RANGE = { from: SECOND, to: SECOND + REPEATED.length };

test("remarkRecordMark re-marks the text the document still holds the mark on, under a fresh id", async () => {
  await withMarksEditor(PARAGRAPH, ({ view }) => {
    const range = quoteRange();
    const start = comment(view, QUOTE, BY, "", range);
    const placement = placementFor(view, range, QUOTE);

    const again = remarkRecordMark(view, start.id, "comment", BY, QUOTE, placement);
    if ("refused" in again) throw new Error(`the re-mark was refused: ${again.refused}`);
    expect(again.markId).not.toBe(start.id);
    expect(again.quote).toBe(QUOTE);
    expect(again.placement).toEqual(placement);
    expect(marksInDoc(view)).toEqual([
      expect.objectContaining({ type: "proofComment", id: again.markId, ...range }),
    ]);

    const third = remarkRecordMark(view, again.markId, "comment", BY, QUOTE, again.placement);
    if ("refused" in third) throw new Error(`the re-mark was refused: ${third.refused}`);
    expect(third.markId).not.toBe(again.markId);
  });
});

test("remarkRecordMark puts the mark back on the reading its surroundings name, in a block that still holds both", async () => {
  await withMarksEditor(TWICE, ({ view }) => {
    const start = comment(view, REPEATED, BY, "", SECOND_RANGE);
    const placement = placementFor(view, SECOND_RANGE, REPEATED);
    expect(placement).toEqual({
      blockId: expect.any(String),
      prefix: TWICE.slice(SECOND - 1 - QUOTE_CONTEXT_CHARS, SECOND - 1),
      readings: 2,
      suffix: " again.",
    });
    dropMark(view, start.id);
    rebuildEditorState(view);

    const again = remarkRecordMark(view, start.id, "comment", BY, REPEATED, placement);
    if ("refused" in again) throw new Error(`the re-mark was refused: ${again.refused}`);
    expect(again.placement).toEqual(placement);
    expect(marksInDoc(view)).toEqual([
      expect.objectContaining({ type: "proofComment", id: again.markId, ...SECOND_RANGE }),
    ]);
  });
});

const TWO_READINGS = "Alpha the lazy dog. Beta the lazy dog.";
const THREE_READINGS = "Zero the lazy dog. Alpha the lazy dog. Beta the lazy dog.";

const LONG_TWO_READINGS = "Alpha the lazy dog sits here. Beta the lazy dog.";
const LONG_THREE_READINGS = "Zero the lazy dog. Alpha the lazy dog sits here. Beta the lazy dog.";

function lastReading(text: string): { from: number; to: number } {
  const at = text.lastIndexOf(REPEATED) + 1;
  return { from: at, to: at + REPEATED.length };
}

test("remarkRecordMark keeps the reader's own reading when another writer adds one in front of it in the same block", async () => {
  await withMarksEditor(LONG_TWO_READINGS, ({ view }) => {
    const range = lastReading(LONG_TWO_READINGS);
    const start = comment(view, REPEATED, BY, "", range);
    const placement = placementFor(view, range, REPEATED);
    expect(placement.prefix).toHaveLength(QUOTE_CONTEXT_CHARS);
    rewriteParagraph(view, LONG_THREE_READINGS);
    rebuildEditorState(view);

    const again = remarkRecordMark(view, start.id, "comment", BY, REPEATED, placement);
    if ("refused" in again) throw new Error(`the re-mark was refused: ${again.refused}`);
    expect(marksInDoc(view)).toEqual([
      expect.objectContaining({
        type: "proofComment",
        id: again.markId,
        ...lastReading(LONG_THREE_READINGS),
      }),
    ]);
  });
});

test("remarkRecordMark refuses the reading in a block another writer has written in front of, where the placement kept that block's start", async () => {
  await withMarksEditor(TWO_READINGS, ({ view }) => {
    const range = lastReading(TWO_READINGS);
    const start = comment(view, REPEATED, BY, "", range);
    const placement = placementFor(view, range, REPEATED);
    expect(placement.prefix).toBe("Alpha the lazy dog. Beta ");
    expect(placement.prefix.length).toBeLessThan(QUOTE_CONTEXT_CHARS);
    rewriteParagraph(view, THREE_READINGS);
    rebuildEditorState(view);

    expect(remarkRecordMark(view, start.id, "comment", BY, REPEATED, placement)).toEqual({
      refused: "unsurrounded",
    });
    expect(marksInDoc(view)).toEqual([]);
  });
});

test("the surroundings the cap keeps tell those readings apart where a shorter prefix would not", async () => {
  await withMarksEditor(LONG_TWO_READINGS, ({ view }) => {
    const range = lastReading(LONG_TWO_READINGS);
    const start = comment(view, REPEATED, BY, "", range);
    const placement = placementFor(view, range, REPEATED);
    expect(placement.prefix).toBe("ha the lazy dog sits here. Beta ");
    rewriteParagraph(view, LONG_THREE_READINGS);
    rebuildEditorState(view);

    const shorter = { ...placement, prefix: placement.prefix.slice(-2) };
    expect(remarkRecordMark(view, start.id, "comment", BY, REPEATED, shorter)).toEqual({
      refused: "unsurrounded",
    });
    expect(marksInDoc(view)).toEqual([]);

    const again = remarkRecordMark(view, start.id, "comment", BY, REPEATED, placement);
    if ("refused" in again) throw new Error(`the re-mark was refused: ${again.refused}`);
    expect(marksInDoc(view)).toEqual([
      expect.objectContaining({
        type: "proofComment",
        id: again.markId,
        ...lastReading(LONG_THREE_READINGS),
      }),
    ]);
  });
});

const REPEATED_LINE = "Ask the operator. ".repeat(6).trim();
const OPERATOR = "the operator";

test("remarkRecordMark refuses two readings of a block whose surroundings both match", async () => {
  await withMarksEditor(REPEATED_LINE, ({ view }) => {
    const at = REPEATED_LINE.indexOf(OPERATOR, REPEATED_LINE.indexOf(OPERATOR) + 1) + 1;
    const third = REPEATED_LINE.indexOf(OPERATOR, at) + 1;
    const range = { from: third, to: third + OPERATOR.length };
    const start = comment(view, OPERATOR, BY, "", range);
    const placement = placementFor(view, range, OPERATOR);
    expect(placement.prefix).toHaveLength(QUOTE_CONTEXT_CHARS);
    expect(placement.suffix).toHaveLength(QUOTE_CONTEXT_CHARS);
    dropMark(view, start.id);
    rebuildEditorState(view);

    expect(remarkRecordMark(view, start.id, "comment", BY, OPERATOR, placement)).toEqual({
      refused: "ambiguous",
    });
    expect(marksInDoc(view)).toEqual([]);

    rewriteParagraph(view, "Ask the operator. ".repeat(5).trim());
    rebuildEditorState(view);
    const again = remarkRecordMark(view, start.id, "comment", BY, OPERATOR, placement);
    if ("refused" in again) throw new Error(`the re-mark was refused: ${again.refused}`);
    expect(marksInDoc(view)).toEqual([
      expect.objectContaining({
        type: "proofComment",
        id: again.markId,
        from: third,
        to: third + OPERATOR.length,
      }),
    ]);
  });
});

test("remarkRecordMark marks the one reading of a block that held the quote once, however its sentence was rewritten", async () => {
  const rewritten = `The swift red fox ${QUOTE}.`;
  await withMarksEditor(PARAGRAPH, ({ view }) => {
    const start = comment(view, QUOTE, BY, "", quoteRange());
    const placement = placementFor(view, quoteRange(), QUOTE);
    expect(placement.readings).toBe(1);
    rewriteParagraph(view, rewritten);
    rebuildEditorState(view);

    const again = remarkRecordMark(view, start.id, "comment", BY, QUOTE, placement);
    if ("refused" in again) throw new Error(`the re-mark was refused: ${again.refused}`);
    expect(again.placement).toEqual({
      blockId: placement.blockId,
      prefix: "The swift red fox ",
      readings: 1,
      suffix: ".",
    });
    expect(marksInDoc(view)).toEqual([
      expect.objectContaining({
        type: "proofComment",
        id: again.markId,
        ...quoteRange(rewritten),
      }),
    ]);
  });
});

test("remarkRecordMark refuses the reading left in a block that held the quote twice when the reader's own words are deleted", async () => {
  const kept = "Alpha the lazy dog.";
  await withMarksEditor(TWO_READINGS, ({ view }) => {
    const range = lastReading(TWO_READINGS);
    const start = comment(view, REPEATED, BY, "", range);
    const placement = placementFor(view, range, REPEATED);
    expect(placement.readings).toBe(2);
    rewriteParagraph(view, kept);
    rebuildEditorState(view);

    expect(remarkRecordMark(view, start.id, "comment", BY, REPEATED, placement)).toEqual({
      refused: "unsurrounded",
    });
    expect(marksInDoc(view)).toEqual([]);
  });
});

test("remarkRecordMark refuses a block whose readings are all surrounded by words the reader never read", async () => {
  await withMarksEditor(TWO_READINGS, ({ view }) => {
    const range = lastReading(TWO_READINGS);
    const start = comment(view, REPEATED, BY, "", range);
    const placement = placementFor(view, range, REPEATED);
    rewriteParagraph(view, "Alpha the lazy dog. Bravo the lazy dog.");
    rebuildEditorState(view);

    expect(remarkRecordMark(view, start.id, "comment", BY, REPEATED, placement)).toEqual({
      refused: "unsurrounded",
    });
    expect(marksInDoc(view)).toEqual([]);
  });
});

test("remarkRecordMark refuses when the reader's own block reads the quote nowhere and another block does", async () => {
  await withMarksEditor(`${TWICE}\n\nAnd again: ${REPEATED}.`, ({ view }) => {
    const start = comment(view, REPEATED, BY, "", SECOND_RANGE);
    const placement = placementFor(view, SECOND_RANGE, REPEATED);
    rewriteParagraph(view, "The swift red fox naps.");
    rebuildEditorState(view);

    expect(remarkRecordMark(view, start.id, "comment", BY, REPEATED, placement)).toEqual({
      refused: "unplaceable",
    });
    expect(marksInDoc(view)).toEqual([]);
  });
});

test("remarkRecordMark takes the reading the whole document surrounds as the reader's once their block is gone, calls a reading among other words unplaceable, and two readings alike ambiguous", async () => {
  await withMarksEditor(`${PARAGRAPH}\n\n${PARAGRAPH}`, ({ view }) => {
    const start = comment(view, QUOTE, BY, "", quoteRange());
    const placement = placementFor(view, quoteRange(), QUOTE);
    dropParagraph(view);
    rebuildEditorState(view);

    const again = remarkRecordMark(view, start.id, "comment", BY, QUOTE, placement);
    if ("refused" in again) throw new Error(`the re-mark was refused: ${again.refused}`);
    expect(marksInDoc(view)).toEqual([
      expect.objectContaining({ type: "proofComment", id: again.markId, ...quoteRange() }),
    ]);
  });
  await withMarksEditor(`${PARAGRAPH}\n\nAnd again: ${QUOTE}.`, ({ view }) => {
    const start = comment(view, QUOTE, BY, "", quoteRange());
    const placement = placementFor(view, quoteRange(), QUOTE);
    dropParagraph(view);
    rebuildEditorState(view);

    expect(remarkRecordMark(view, start.id, "comment", BY, QUOTE, placement)).toEqual({
      refused: "unplaceable",
    });
    expect(marksInDoc(view)).toEqual([]);
  });
  await withMarksEditor(`${PARAGRAPH}\n\n${PARAGRAPH}\n\n${PARAGRAPH}`, ({ view }) => {
    const start = comment(view, QUOTE, BY, "", quoteRange());
    const placement = placementFor(view, quoteRange(), QUOTE);
    dropParagraph(view);
    rebuildEditorState(view);

    expect(remarkRecordMark(view, start.id, "comment", BY, QUOTE, placement)).toEqual({
      refused: "ambiguous",
    });
    expect(marksInDoc(view)).toEqual([]);
  });
});

const WHOLE_BLOCK = "Ship it now.";

test("remarkRecordMark refuses a block the reader selected whole once it reads their words twice among other text", async () => {
  await withMarksEditor(WHOLE_BLOCK, ({ view }) => {
    const range = { from: 1, to: 1 + WHOLE_BLOCK.length };
    const start = comment(view, WHOLE_BLOCK, BY, "", range);
    const placement = placementFor(view, range, WHOLE_BLOCK);
    expect(placement).toEqual({
      blockId: expect.any(String),
      prefix: "",
      readings: 1,
      suffix: "",
    });
    rewriteParagraph(view, "We said Ship it now. Then: Ship it now. again");
    rebuildEditorState(view);

    expect(remarkRecordMark(view, start.id, "comment", BY, WHOLE_BLOCK, placement)).toEqual({
      refused: "unsurrounded",
    });
    expect(marksInDoc(view)).toEqual([]);
  });
});

test("remarkRecordMark refuses an unrelated reading elsewhere once the block the reader selected whole is gone", async () => {
  await withMarksEditor(`${QUOTE}\n\nI saw it ${QUOTE} today.`, ({ view }) => {
    const range = { from: 1, to: 1 + QUOTE.length };
    const start = comment(view, QUOTE, BY, "", range);
    const placement = placementFor(view, range, QUOTE);
    expect(placement.prefix).toBe("");
    expect(placement.suffix).toBe("");
    dropParagraph(view);
    rebuildEditorState(view);

    expect(remarkRecordMark(view, start.id, "comment", BY, QUOTE, placement)).toEqual({
      refused: "unplaceable",
    });
    expect(marksInDoc(view)).toEqual([]);
  });
});

const HARD_BREAK_LINES = `Notes:\\\n${WHOLE_BLOCK}\\\nLater text here.`;
const CODE_BLOCK_LINES = `\`\`\`\nNotes:\n${WHOLE_BLOCK}\nLater text here.\n\`\`\``;

test("remarkRecordMark refuses a line inside another block once the block the reader selected whole is gone", async () => {
  for (const lines of [HARD_BREAK_LINES, CODE_BLOCK_LINES]) {
    await withMarksEditor(`${WHOLE_BLOCK}\n\n${lines}`, ({ view }) => {
      const range = { from: 1, to: 1 + WHOLE_BLOCK.length };
      const start = comment(view, WHOLE_BLOCK, BY, "", range);
      const placement = placementFor(view, range, WHOLE_BLOCK);
      expect(placement).toEqual({
        blockId: expect.any(String),
        prefix: "",
        readings: 1,
        suffix: "",
      });
      dropParagraph(view);
      rebuildEditorState(view);

      expect(remarkRecordMark(view, start.id, "comment", BY, WHOLE_BLOCK, placement)).toEqual({
        refused: "unplaceable",
      });
      expect(marksInDoc(view)).toEqual([]);
    });
  }
});

test("remarkRecordMark refuses two blocks the document reads the reader's whole block in once theirs is gone", async () => {
  await withMarksEditor(`${WHOLE_BLOCK}\n\n${WHOLE_BLOCK}\n\n${WHOLE_BLOCK}`, ({ view }) => {
    const range = { from: 1, to: 1 + WHOLE_BLOCK.length };
    const start = comment(view, WHOLE_BLOCK, BY, "", range);
    const placement = placementFor(view, range, WHOLE_BLOCK);
    dropParagraph(view);
    rebuildEditorState(view);

    expect(remarkRecordMark(view, start.id, "comment", BY, WHOLE_BLOCK, placement)).toEqual({
      refused: "ambiguous",
    });
    expect(marksInDoc(view)).toEqual([]);
  });
});

test("remarkRecordMark marks the one place the quote reads in the document when nothing was remembered", async () => {
  await withMarksEditor(PARAGRAPH, ({ view }) => {
    const start = comment(view, QUOTE, BY, "", quoteRange());
    dropMark(view, start.id);
    rebuildEditorState(view);

    const again = remarkRecordMark(view, start.id, "comment", BY, QUOTE, null);
    if ("refused" in again) throw new Error(`the re-mark was refused: ${again.refused}`);
    expect(again.quote).toBe(QUOTE);
    expect(marksInDoc(view)).toEqual([
      expect.objectContaining({ type: "proofComment", id: again.markId, ...quoteRange() }),
    ]);
  });
  await withMarksEditor(`${PARAGRAPH}\n\nAnd again: ${QUOTE}.`, ({ view }) => {
    const start = comment(view, QUOTE, BY, "", quoteRange());
    dropMark(view, start.id);
    rebuildEditorState(view);

    expect(remarkRecordMark(view, start.id, "comment", BY, QUOTE, null)).toEqual({
      refused: "unremembered",
    });
    expect(marksInDoc(view)).toEqual([]);
  });
});

const FIRST_BLOCK = "The quick brown fox jumps over the lazy dog.";
const SECOND_BLOCK = "The vet looks at the lazy dog again.";
const ACROSS_BLOCKS = "lazy dog.\nThe vet looks";

function acrossBlocksRange(): { from: number; to: number } {
  const [head, tail] = ACROSS_BLOCKS.split("\n");
  return {
    from: 1 + FIRST_BLOCK.indexOf(head ?? ""),
    to: FIRST_BLOCK.length + 3 + (tail ?? "").length,
  };
}

test("remarkRecordMark puts the mark back over a quote that runs across two blocks", async () => {
  await withMarksEditor(`${FIRST_BLOCK}\n\n${SECOND_BLOCK}`, ({ view }) => {
    const range = acrossBlocksRange();
    expect(view.state.doc.textBetween(range.from, range.to, "\n", "\n")).toBe(ACROSS_BLOCKS);
    const start = comment(view, ACROSS_BLOCKS, BY, "", range);
    expect(placementOf(view.state.doc, [range], ACROSS_BLOCKS)).toBeNull();
    dropMark(view, start.id);
    rebuildEditorState(view);

    const again = remarkRecordMark(view, start.id, "comment", BY, ACROSS_BLOCKS, null);
    if ("refused" in again) throw new Error(`the re-mark was refused: ${again.refused}`);
    expect(again.quote).toBe(ACROSS_BLOCKS);
    expect(again.placement).toBeNull();
    expect(marksInDoc(view)).toEqual([
      expect.objectContaining({
        type: "proofComment",
        id: again.markId,
        from: range.from,
        to: FIRST_BLOCK.length + 1,
      }),
      expect.objectContaining({
        type: "proofComment",
        id: again.markId,
        from: FIRST_BLOCK.length + 3,
        to: range.to,
      }),
    ]);
  });
  await withMarksEditor(
    `${FIRST_BLOCK}\n\n${SECOND_BLOCK}\n\n${FIRST_BLOCK}\n\n${SECOND_BLOCK}`,
    ({ view }) => {
      const range = acrossBlocksRange();
      const start = comment(view, ACROSS_BLOCKS, BY, "", range);
      dropMark(view, start.id);
      rebuildEditorState(view);

      expect(remarkRecordMark(view, start.id, "comment", BY, ACROSS_BLOCKS, null)).toEqual({
        refused: "unremembered",
      });
      expect(marksInDoc(view)).toEqual([]);
    }
  );
});

test("remarkRecordMark refuses when the words are gone, when the block reads them twice, and for a quote the document never held", async () => {
  await withMarksEditor(PARAGRAPH, ({ view }) => {
    const start = comment(view, QUOTE, BY, "", quoteRange());
    const placement = placementFor(view, quoteRange(), QUOTE);
    rewriteParagraph(view, "The swift red fox naps.");
    expect(remarkRecordMark(view, start.id, "comment", BY, QUOTE, placement)).toEqual({
      refused: "gone",
    });
    expect(marksInDoc(view)).toEqual([]);
  });
  await withMarksEditor(PARAGRAPH, ({ view }) => {
    const start = comment(view, QUOTE, BY, "", quoteRange());
    rewriteParagraph(view, `${QUOTE}, and ${QUOTE}.`);
    expect(remarkRecordMark(view, start.id, "comment", BY, QUOTE, null)).toEqual({
      refused: "unremembered",
    });
    expect(marksInDoc(view)).toEqual([]);
  });
  await withMarksEditor(PARAGRAPH, ({ view }) => {
    const start = comment(view, QUOTE, BY, "", quoteRange());
    const placement = placementFor(view, quoteRange(), QUOTE);
    removeRecordMark(view, start.id);
    rewriteParagraph(view, "The swift red fox naps.");
    expect(remarkRecordMark(view, start.id, "comment", BY, QUOTE, placement)).toEqual({
      refused: "gone",
    });
    expect(remarkRecordMark(view, "never", "comment", BY, QUOTE, placement)).toEqual({
      refused: "gone",
    });
  });
});

test("remarkRecordMark writes the mark each composer kind anchors to", async () => {
  for (const kind of ["comment", "suggest", "ask"] as const) {
    await withMarksEditor(PARAGRAPH, ({ view }) => {
      const start = comment(view, QUOTE, BY, "", quoteRange());
      const placement = placementFor(view, quoteRange(), QUOTE);
      rewriteParagraph(view, `The swift red fox ${QUOTE}.`);
      const again = remarkRecordMark(view, start.id, kind, BY, QUOTE, placement);
      if ("refused" in again) throw new Error(`the ${kind} re-mark was refused: ${again.refused}`);
      const range = quoteRange(`The swift red fox ${QUOTE}.`);
      expect(marksInDoc(view)).toEqual([
        expect.objectContaining({
          type:
            kind === "comment"
              ? "proofComment"
              : kind === "suggest"
                ? "proofSuggestion"
                : "dispatchAsk",
          id: again.markId,
          ...range,
          ...(kind === "suggest" ? { kind: "replace" } : {}),
        }),
      ]);
      expect(markAttrs(view, again.markId)).toMatchObject({ by: BY, id: again.markId });
    });
  }
});

const CELLS = [
  "| a1 | b1 | c1 |",
  "| --- | --- | --- |",
  "| a2 | b2 | c2 |",
  "| a3 | b3 | c3 |",
].join("\n");
const COLUMN = ["b1", "b2", "b3"];
const COLUMN_QUOTE = COLUMN.join("\n");

function commentOnColumn({ handle, view }: MarksEditor): string {
  const { doc } = view.state;
  selectCells(view, cellHolding(doc, "b1"), cellHolding(doc, "b3"));
  expect(handle.commentOnSelection()).toBe(true);
  const [mark] = marksInDoc(view);
  return String(mark.id);
}

function columnMarks(view: EditorView, id: string, type: string) {
  return COLUMN.map((text) => {
    const to = endOfText(view.state.doc, text);
    return expect.objectContaining({ from: to - text.length, id, to, type });
  });
}

test("a kind switch over a column of cells marks the same cells again and none between, and is refused for a suggestion", async () => {
  await withMarksEditor(CELLS, (editor) => {
    const { view } = editor;
    const start = commentOnColumn(editor);
    expect(marksInDoc(view)).toEqual(columnMarks(view, start, "proofComment"));

    const ask = retypeMark(view, start, "ask", BY);
    if ("refused" in ask) throw new Error(`the ask retype was refused: ${ask.refused}`);
    expect(ask).toEqual({ markId: ask.markId, placement: "apart", quote: COLUMN_QUOTE });
    expect(marksInDoc(view)).toEqual(columnMarks(view, ask.markId, "dispatchAsk"));

    expect(retypeMark(view, ask.markId, "suggest", BY)).toEqual({ refused: "unmarkable" });
    expect(marksInDoc(view)).toEqual(columnMarks(view, ask.markId, "dispatchAsk"));

    const back = retypeMark(view, ask.markId, "comment", BY);
    if ("refused" in back) throw new Error(`the comment retype was refused: ${back.refused}`);
    expect(marksInDoc(view)).toEqual(columnMarks(view, back.markId, "proofComment"));
  });
});

test("remarkRecordMark marks again each cell of a column that the document still holds the mark on", async () => {
  await withMarksEditor(CELLS, (editor) => {
    const { view } = editor;
    const start = commentOnColumn(editor);
    const again = remarkRecordMark(view, start, "comment", BY, COLUMN_QUOTE, "apart");
    if ("refused" in again) throw new Error(`the re-mark was refused: ${again.refused}`);
    expect(again).toEqual({ markId: again.markId, placement: "apart", quote: COLUMN_QUOTE });
    expect(again.markId).not.toBe(start);
    expect(marksInDoc(view)).toEqual(columnMarks(view, again.markId, "proofComment"));
    expect(remarkRecordMark(view, again.markId, "suggest", BY, COLUMN_QUOTE, "apart")).toEqual({
      refused: "unmarkable",
    });
    expect(marksInDoc(view)).toEqual(columnMarks(view, again.markId, "proofComment"));
  });
});

for (const { edited, name, rows, to } of [
  {
    edited: false,
    name: "a column, where a row reads the same words",
    rows: ["| yes | no |", "| no | no |"],
    to: 2,
  },
  {
    edited: false,
    name: "a row with an empty cell, where the next row reads the same words",
    rows: ["| yes |  | no |", "| yes | no | x |"],
    to: 2,
  },
  {
    edited: true,
    name: "a row, where the end of one row and the start of the next read the same words",
    rows: ["| yes | no |", "| x | yes |", "| no | y |"],
    to: 1,
  },
]) {
  test(`a lost mark over ${name}, is not put back there`, async () => {
    const actions: MarkAction[] = [];
    const [head, ...body] = rows;
    const rule = head.replace(/[^|]+/g, " --- ");
    await withMarksEditor(
      [head, rule, ...body].join("\n"),
      ({ handle, view }) => {
        const cells = cellPositions(view);
        selectCells(view, cells[0].pos, cells[to].pos);
        expect(handle.commentOnSelection()).toBe(true);
        const [action] = actions;
        if (action.kind !== "comment") throw new Error("the bar reported no comment");
        expect(action.quote).toBe("yes\nno");
        expect(marksInDoc(view)).toHaveLength(2);
        handle.removeMark(action.markId);
        if (edited) view.dispatch(view.state.tr.insertText("-", cells[0].pos + 3));

        const { doc } = view.state;
        const text = doc.textBetween(0, doc.content.size, "\n", "\n");
        expect(text.split(action.quote), "a search finds the quote once").toHaveLength(2);
        expect(
          remarkRecordMark(view, action.markId, "comment", BY, action.quote, action.placement)
        ).toEqual({ refused: "unplaceable" });
        expect(marksInDoc(view)).toEqual([]);
      },
      { onMarkAction: (action) => void actions.push(action) }
    );
  });
}

test("a kind switch over a row with an empty cell keeps the quote of the cells that hold text", async () => {
  await withMarksEditor("| a1 |  | c1 |\n| --- | --- | --- |", ({ handle, view }) => {
    const [first, , last] = cellPositions(view);
    selectCells(view, first.pos, last.pos);
    expect(handle.commentOnSelection()).toBe(true);
    const ask = retypeMark(view, String(marksInDoc(view)[0].id), "ask", BY);
    expect(ask).toEqual({ markId: expect.any(String), placement: "apart", quote: "a1\nc1" });
    if ("refused" in ask) throw new Error(`the ask retype was refused: ${ask.refused}`);
    expect(retypeMark(view, ask.markId, "suggest", BY)).toEqual({ refused: "unmarkable" });
  });
});

test("a comment that runs from a paragraph into two cells is placed as one on several cells is", async () => {
  await withMarksEditor(`Words above\n\n${CELLS}`, ({ view }) => {
    const { doc } = view.state;
    const intoCells = (text: string) => [{ from: 1, to: endOfText(doc, text) }] as const;
    const one = intoCells("a1");
    const two = intoCells("b1");
    expect(placementOf(doc, one, "Words above\na1")).toBeNull();
    expect(placementOf(doc, two, "Words above\na1\nb1")).toBe("apart");
  });
});

test("focusComment puts the caret at the first cell of a comment over a column", async () => {
  await withMarksEditor(CELLS, (editor) => {
    const { handle, view } = editor;
    const start = commentOnColumn(editor);
    handle.focusComment({ mark_id: start, quote: COLUMN_QUOTE });
    const { empty, from } = view.state.selection;
    expect({ empty, from }).toEqual({ empty: true, from: endOfText(view.state.doc, "b1") - 2 });
  });
});

test("a kind switch over blocks with a rule between keeps the quote by which a lost mark is put back", async () => {
  await withMarksEditor("First words\n\n---\n\nLast words", ({ view }) => {
    const { doc } = view.state;
    const range = { from: 1, to: endOfText(doc, "Last words") };
    const quote = doc.textBetween(range.from, range.to, "\n", "\n");
    const start = comment(view, quote, BY, "", range);
    const ask = retypeMark(view, start.id, "ask", BY);
    if ("refused" in ask) throw new Error(`the ask retype was refused: ${ask.refused}`);
    expect(ask.quote).toBe(quote);
    const marked = marksInDoc(view).map(({ from, to }) => ({ from, to }));
    dropMark(view, ask.markId);
    const again = remarkRecordMark(view, ask.markId, "ask", BY, ask.quote, null);
    if ("refused" in again) throw new Error(`the re-mark was refused: ${again.refused}`);
    expect(marksInDoc(view).map(({ from, to }) => ({ from, to }))).toEqual(marked);
  });
});
