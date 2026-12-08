/** @stack real two readers share one document's live room: one widens an earlier paragraph while
 *  the other holds a selection after it, and each row reads where that reader's selection bar
 *  stands */
// Where the selection bar stands once another reader's change has moved the selection on screen
// (c-selection-cost step 4). The bar reads the selection's place in the animation frame after each
// editor update (`positionBar` in packages/proof-editor/src/dispatch-action-bar.ts), so a change
// anywhere in the document moves it with the selection, even one that leaves both of the
// selection's ends, and the blocks they stand in, as they were.
//
// Each row opens one document in two readers' pages. The other reader replaces a run of narrow
// characters in an earlier paragraph with as many wide ones, in one edit: the paragraph wraps onto
// more lines and keeps its ProseMirror size, so every position after it keeps its number. The
// first row's reader holds a selection of words in the later paragraph, which the growth pushes
// down the screen; the second row's reader holds the whole document (Mod+A).
//
// The page computes where the bar's own rule puts the bar for the selection's place now - the rule
// of `positionBar`, applied to the selection's start and end boxes as ProseMirror's `coordsAtPos`
// reads them - and the row holds the bar to it within a pixel. In the first row the bar stands
// above or below the selection both before and after the change, never clamped by the viewport,
// so its place moves with the selection, and the row asserts that the place after the change is
// more than that pixel from where the bar stood before it: a bar that kept its first coordinates
// until a block at one of the selection's ends changed would still stand there, and fail. The
// second row's rule may clamp the bar, where its right place need not move, so that row alone
// proves no such thing.
import { createIssue, createProject } from "./api";
import {
  actionBar,
  barAction,
  composer,
  documentEditor,
  openSpec,
  placeCaret,
  selectEditorText,
} from "./editor";
import { settledValue } from "./settled";
import { type Browser, expect, type Page, test } from "./test";
import { asUser } from "./users";

const OPENING = "The opening paragraph stands first.";
/** The earlier paragraph's own words, before the run the other reader replaces. */
const EARLIER = "The earlier paragraph:";
/** Narrow characters that fit on few lines, and as many wide ones, which wrap onto more. */
const NARROW = Array.from({ length: 16 }, () => "iiiiiiii").join(" ");
const WIDE = NARROW.replaceAll("i", "W");
const LATER = "The later paragraph holds the selected words near its middle.";
/** The words the first row's reader selects: inside one text node, away from its edges, so each
 *  end's box is a character's. */
const QUOTE = "selected words";
const SPEC = `${[OPENING, `${EARLIER} ${NARROW}`, LATER].join("\n\n")}\n`;

/** One end of the page's selection: the text of the paragraph it is in and its offset in that
 *  text, or, at the editor's own level, a null paragraph and its offset among the editor's
 *  children. */
type End = { offset: number; paragraph: string | null };

/** A box as ProseMirror's `coordsAtPos` answers it. */
type Box = { bottom: number; left: number; right: number; top: number };

/** What the reader's page shows of its selection and its bar, read in one frame. */
type BarReading = {
  /** Where the bar is drawn, and whether it shows. */
  bar: { left: number; shown: boolean; top: number };
  /** The earlier paragraph's height. */
  earlier: number;
  ends: { end: End; start: End };
  /** Where the bar's rule puts the bar for the selection's place now, and which of the rule's
   *  branches put it there: above the selection, below it, or clamped. */
  placement: { branch: "above" | "below" | "clamped"; left: number; top: number };
  /** The box of the selection's start. */
  start: Box;
  text: string;
};

/** Opens `SPEC` in `page`, alice's, and in a page of bob's, and runs `run` with bob's page. */
async function withTwoReaders(
  browser: Browser,
  page: Page,
  run: (other: Page) => Promise<void>
): Promise<void> {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", spec: SPEC, title: "Bar placement" });
  const bob = await asUser(browser, "bob");
  try {
    const other = await bob.newPage();
    await Promise.all([openSpec(page, issue.key, LATER), openSpec(other, issue.key, LATER)]);
    await run(other);
  } finally {
    await bob.close();
  }
}

/** Replaces the narrow run, which `other` holds selected, with the wide one, and waits until
 *  `page` shows it. One insertion is one ProseMirror transaction and one Yjs update, so the
 *  reader's document never holds a shorter paragraph in between, and no position after it ever
 *  takes another number. */
async function widenEarlier(other: Page, page: Page): Promise<void> {
  await other.keyboard.insertText(WIDE);
  await expect(documentEditor(page)).toContainText(WIDE);
}

/** Reads `page`'s selection and bar in the next animation frame, once the page's fonts have
 *  loaded. The bar asked for its frame in the editor update the row waited for, before this asks
 *  for one, so its read for that update has run by then. */
function readSelectionAndBar(page: Page): Promise<BarReading> {
  return documentEditor(page).evaluate(async (editor, earlier) => {
    await document.fonts.ready;
    const frame = Promise.withResolvers<void>();
    requestAnimationFrame(() => frame.resolve());
    await frame.promise;
    const bar = editor.parentElement?.querySelector<HTMLElement>(":scope > .dispatch-action-bar");
    const selection = window.getSelection();
    if (!bar || !selection || selection.rangeCount === 0) {
      throw new Error("the page holds no selection bar or no selection");
    }
    const range = selection.getRangeAt(0);
    const plain = (rect: Box): Box => ({
      bottom: rect.bottom,
      left: rect.left,
      right: rect.right,
      top: rect.top,
    });
    // ProseMirror's `coordsAtPos` with its default side, for the DOM point its `domFromPos` gives
    // a position (prosemirror-view's `coordsAtPos`, `singleRect`, `flattenV` and `flattenH`):
    // in text, the box of the character after the point flattened to its left edge, or at a text
    // node's end its empty range's box; at the editor's own level, the edge of the block the point
    // stands before, or the bottom of the one it stands after at the end.
    const singleRect = (target: Range | Element, bias: number): DOMRect => {
      const nonZero = (rect: DOMRect) => rect.top < rect.bottom || rect.left < rect.right;
      const rects = Array.from(target.getClientRects());
      const first = rects[bias < 0 ? 0 : rects.length - 1];
      if (first !== undefined && nonZero(first)) return first;
      return rects.find(nonZero) ?? target.getBoundingClientRect();
    };
    const textRange = (node: Node, from: number, to: number): Range => {
      const text = document.createRange();
      text.setEnd(node, to);
      text.setStart(node, from);
      return text;
    };
    const flattenV = (rect: DOMRect, left: boolean): Box => {
      if (rect.width === 0) return plain(rect);
      const x = left ? rect.left : rect.right;
      return { bottom: rect.bottom, left: x, right: x, top: rect.top };
    };
    const flattenH = (rect: DOMRect, top: boolean): Box => {
      if (rect.height === 0) return plain(rect);
      const y = top ? rect.top : rect.bottom;
      return { bottom: y, left: rect.left, right: rect.right, top: y };
    };
    const supportEmptyRange =
      "webkitFontSmoothing" in document.documentElement.style ||
      /gecko\/\d+/i.test(navigator.userAgent);
    const pointBox = (node: Node, offset: number): Box => {
      if (node.nodeType === Node.TEXT_NODE) {
        const length = node.nodeValue?.length ?? 0;
        const bidi = /[\u0590-\u05f4\u0600-\u06ff\u0700-\u08ac]/.test(node.nodeValue ?? "");
        if (supportEmptyRange && (bidi || offset === length)) {
          return plain(singleRect(textRange(node, offset, offset), 1));
        }
        if (offset === length) {
          return flattenV(singleRect(textRange(node, offset - 1, offset), 1), false);
        }
        return flattenV(singleRect(textRange(node, offset, offset + 1), -1), true);
      }
      if (node === editor) {
        const before = editor.childNodes[offset - 1];
        if (offset > 0 && offset === editor.childNodes.length && before instanceof Element) {
          return flattenH(before.getBoundingClientRect(), false);
        }
        const after = editor.childNodes[offset];
        if (after instanceof Element) return flattenH(after.getBoundingClientRect(), true);
        return flattenH(editor.getBoundingClientRect(), true);
      }
      throw new Error(`the selection ends in a <${node.nodeName}>, where this row reads no box`);
    };
    const describe = (node: Node, offset: number) => {
      if (node === editor) return { offset, paragraph: null };
      const element = node instanceof Element ? node : node.parentElement;
      const paragraph = element?.closest("p");
      if (!paragraph || !editor.contains(paragraph)) {
        throw new Error(
          `the selection ends outside a paragraph of the editor, in ${node.nodeName}`
        );
      }
      const leading = document.createRange();
      leading.setStart(paragraph, 0);
      leading.setEnd(node, offset);
      return { offset: leading.toString().length, paragraph: paragraph.textContent };
    };

    // `positionBar`'s rule, with its margin, for the selection's start and end boxes.
    const margin = 12;
    const from = pointBox(range.startContainer, range.startOffset);
    const to = pointBox(range.endContainer, range.endOffset);
    const anchor = {
      bottom: Math.max(from.bottom, to.bottom),
      left: Math.min(from.left, to.left),
      right: Math.max(from.right, to.right),
      top: Math.min(from.top, to.top),
    };
    const barBox = bar.getBoundingClientRect();
    const minTop = Math.max(margin, editor.getBoundingClientRect().top);
    const maxTop = Math.max(minTop, window.innerHeight - barBox.height - margin);
    const aboveTop = anchor.top - barBox.height - margin;
    const belowTop = anchor.bottom + margin;
    const branch =
      aboveTop >= minTop
        ? "above"
        : belowTop + barBox.height <= window.innerHeight - margin
          ? "below"
          : "clamped";
    const top =
      branch === "above"
        ? aboveTop
        : branch === "below"
          ? belowTop
          : Math.max(minTop, Math.min(anchor.top, maxTop));
    const center = (anchor.left + anchor.right) / 2;
    const left = Math.max(
      margin,
      Math.min(center - barBox.width / 2, window.innerWidth - barBox.width - margin)
    );

    const earlierParagraph = Array.from(editor.querySelectorAll("p")).find((paragraph) =>
      paragraph.textContent?.startsWith(earlier)
    );
    if (!earlierParagraph) throw new Error(`no paragraph of the editor starts ${earlier}`);
    return {
      bar: {
        left: barBox.left,
        shown: getComputedStyle(bar).display !== "none",
        top: barBox.top,
      },
      earlier: earlierParagraph.getBoundingClientRect().height,
      ends: {
        end: describe(range.endContainer, range.endOffset),
        start: describe(range.startContainer, range.startOffset),
      },
      placement: { branch, left, top },
      start: from,
      text: selection.toString(),
    } satisfies BarReading;
  }, EARLIER);
}

/** Holds the bar to the place its rule gives the selection's place now, within a pixel. */
function expectAtItsPlace(reading: BarReading, when: string): void {
  const shown = JSON.stringify(reading);
  expect(reading.bar.shown, `the bar shows ${when}`).toBe(true);
  expect(
    Math.abs(reading.bar.top - reading.placement.top),
    `the bar's top ${when}, against its rule's: ${shown}`
  ).toBeLessThanOrEqual(1);
  expect(
    Math.abs(reading.bar.left - reading.placement.left),
    `the bar's left ${when}, against its rule's: ${shown}`
  ).toBeLessThanOrEqual(1);
}

// SLOW(>=2s): two readers open the document in two browser contexts, one widens a paragraph in
// the other's live room, and the other's bar is read until two frames agree before and after.
test("the selection bar follows a later paragraph's selection that an earlier paragraph's growth moved", async ({
  browser,
  page,
}) => {
  await withTwoReaders(browser, page, async (other) => {
    await selectEditorText(other, NARROW);
    await selectEditorText(page, QUOTE);
    const before = await settledValue("the reader's selection and bar before the change", () =>
      readSelectionAndBar(page)
    );
    expect(before.text).toBe(QUOTE);
    expect(before.placement.branch, "the branch of the bar's rule before the change").not.toBe(
      "clamped"
    );
    expectAtItsPlace(before, "before the change");

    await widenEarlier(other, page);
    const after = await settledValue("the reader's selection and bar after the change", () =>
      readSelectionAndBar(page)
    );
    expect(after.earlier, "the earlier paragraph's height").toBeGreaterThan(before.earlier);
    expect(after.ends, "the selection's ends").toEqual(before.ends);
    expect(after.text).toBe(QUOTE);
    expect(after.start.top - before.start.top, "how far the selection moved down").toBeGreaterThan(
      1
    );
    expect(after.placement.branch, "the branch of the bar's rule after the change").toBe(
      before.placement.branch
    );
    // A bar that kept its coordinates would stand where it stood before the change.
    expect(
      Math.abs(after.placement.top - before.bar.top),
      "how far the bar's place now is from where the bar stood before"
    ).toBeGreaterThan(1);
    expectAtItsPlace(after, "after the change");

    await barAction(page, "Comment");
    await expect(composer(page).locator("blockquote")).toHaveText(QUOTE);
    await expect(documentEditor(page).locator('span[data-proof="comment"][data-id]')).toHaveText([
      QUOTE,
    ]);
  });
});

// SLOW(>=2s): two readers open the document in two browser contexts, one widens a paragraph in
// the other's live room, and the other's bar is read until two frames agree before and after.
test("the selection bar over the whole document stands where its rule puts it after an earlier paragraph grows", async ({
  browser,
  page,
}) => {
  await withTwoReaders(browser, page, async (other) => {
    await selectEditorText(other, NARROW);
    await placeCaret(page, "after", QUOTE);
    await page.keyboard.press("ControlOrMeta+a");
    await expect(actionBar(page)).toBeVisible();
    const before = await settledValue("the reader's selection and bar before the change", () =>
      readSelectionAndBar(page)
    );
    for (const words of [OPENING, NARROW, LATER]) {
      expect(before.text, "the whole document's selection").toContain(words);
    }
    expectAtItsPlace(before, "before the change");

    await widenEarlier(other, page);
    const after = await settledValue("the reader's selection and bar after the change", () =>
      readSelectionAndBar(page)
    );
    expect(after.earlier, "the earlier paragraph's height").toBeGreaterThan(before.earlier);
    expect(after.ends, "the selection's ends").toEqual(before.ends);
    for (const words of [OPENING, WIDE, LATER]) {
      expect(after.text, "the whole document's selection").toContain(words);
    }
    expectAtItsPlace(after, "after the change");

    // The composer's quote is the document's text. `toHaveText` with a string normalizes the
    // whitespace of both sides, so the paragraphs are joined here by a space, and the row does not
    // read where one paragraph ends. The mark's own spans are not read: the other reader's cursor
    // label stands inside the marked range, in the paragraph that reader changed, and its name is
    // text of the spans around it.
    await barAction(page, "Comment");
    await expect(composer(page).locator("blockquote")).toHaveText(
      [OPENING, `${EARLIER} ${WIDE}`, LATER].join(" ")
    );
  });
});
