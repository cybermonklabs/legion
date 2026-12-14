/** @stack real two readers share one document's live room: one widens an earlier paragraph while
 *  the other holds a selection after it, and each row reads where that reader's selection bar
 *  stands */
// Where the selection bar stands once another reader's change has moved the selection on screen.
// The bar reads the selection's place in the animation frame after each editor update
// (`positionBar` in packages/proof-editor/src/dispatch-action-bar.ts), so a change anywhere in the
// document moves it with the selection, even one that leaves both of the selection's ends, and
// the blocks they stand in, as they were.
//
// Each row opens one document in two readers' pages. The other reader replaces a run of narrow
// characters in an earlier paragraph with as many wide ones, in one edit: the paragraph wraps onto
// more lines and keeps its ProseMirror size, so every position after it keeps its number. The
// first row's reader holds a selection of words in the later paragraph, which the growth pushes
// down the screen; the second row's reader holds the whole document (Mod+A).
//
// The bar's own rule is what each row holds it to. On a `scroll` event the bar places itself at
// once for the selection's place now (`handleScroll` calls `positionBar`), so the row reads the
// bar's box, dispatches a `scroll` event on the window, reads the box again and holds the two
// within a pixel: a bar left at stale coordinates moves on that event, and fails. In the first
// row the bar stands above or below the selection's box both before and after the change, never
// over it as the rule's clamp to the viewport puts it, so its place moves with the selection, and
// the row asserts that the place after the change is more than that pixel from where the bar
// stood before it: a bar that kept its first coordinates until a block at one of the selection's
// ends changed would still stand there, and fail. The second row's rule may clamp the bar, where
// its right place need not move, so that row alone proves no such thing.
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
/** The words the first row's reader selects: inside one text node, away from its edges. */
const QUOTE = "selected words";
const SPEC = `${[OPENING, `${EARLIER} ${NARROW}`, LATER].join("\n\n")}\n`;

/** One end of the page's selection: the text of the paragraph it is in and its offset in that
 *  text, or, at the editor's own level, a null paragraph and its offset among the editor's
 *  children. */
type End = { offset: number; paragraph: string | null };

/** Where the bar is drawn. */
type BarBox = { left: number; top: number };

/** What the reader's page shows of its selection and its bar, read in one frame. */
type BarReading = {
  /** Where the bar is drawn, and whether it shows. */
  bar: BarBox & { bottom: number; shown: boolean };
  /** The earlier paragraph's height. */
  earlier: number;
  ends: { end: End; start: End };
  /** The box of the selection's range. */
  range: { bottom: number; top: number };
  /** Where the bar stands against the selection's box: clear of it above or below, as the bar's
   *  rule puts it where the viewport has room on that side, or over it, as the rule's clamp to
   *  the viewport may. */
  side: "above" | "below" | "over";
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

    const earlierParagraph = Array.from(editor.querySelectorAll("p")).find((paragraph) =>
      paragraph.textContent?.startsWith(earlier)
    );
    if (!earlierParagraph) throw new Error(`no paragraph of the editor starts ${earlier}`);
    const barBox = bar.getBoundingClientRect();
    const rangeBox = range.getBoundingClientRect();
    return {
      bar: {
        bottom: barBox.bottom,
        left: barBox.left,
        shown: getComputedStyle(bar).display !== "none",
        top: barBox.top,
      },
      earlier: earlierParagraph.getBoundingClientRect().height,
      ends: {
        end: describe(range.endContainer, range.endOffset),
        start: describe(range.startContainer, range.startOffset),
      },
      range: { bottom: rangeBox.bottom, top: rangeBox.top },
      // A pixel's room for a box's rounding.
      side:
        barBox.bottom <= rangeBox.top + 1
          ? "above"
          : barBox.top >= rangeBox.bottom - 1
            ? "below"
            : "over",
      text: selection.toString(),
    } satisfies BarReading;
  }, EARLIER);
}

/** Where `page`'s bar stands, and where it stands once a `scroll` event on the window has had it
 *  place itself for the selection's place now (`handleScroll`, which calls `positionBar` at
 *  once), both read in one task. */
function barBoxAroundScroll(page: Page): Promise<{ placed: BarBox; stood: BarBox }> {
  return documentEditor(page).evaluate((editor) => {
    const bar = editor.parentElement?.querySelector<HTMLElement>(":scope > .dispatch-action-bar");
    if (!bar) throw new Error("the page holds no selection bar");
    const stood = bar.getBoundingClientRect();
    window.dispatchEvent(new Event("scroll"));
    const placed = bar.getBoundingClientRect();
    return {
      placed: { left: placed.left, top: placed.top },
      stood: { left: stood.left, top: stood.top },
    };
  });
}

/** Holds the bar, which `reading` read once it had settled, to the place its own rule gives the
 *  selection's place now, within a pixel: a `scroll` event moves it no further. Answers that
 *  place. */
async function expectAtItsPlace(page: Page, reading: BarReading, when: string): Promise<BarBox> {
  expect(reading.bar.shown, `the bar shows ${when}`).toBe(true);
  const boxes = await barBoxAroundScroll(page);
  const shown = JSON.stringify(boxes);
  expect(
    Math.abs(boxes.stood.top - boxes.placed.top),
    `the bar's top ${when}, against where a scroll event places it: ${shown}`
  ).toBeLessThanOrEqual(1);
  expect(
    Math.abs(boxes.stood.left - boxes.placed.left),
    `the bar's left ${when}, against where a scroll event places it: ${shown}`
  ).toBeLessThanOrEqual(1);
  return boxes.placed;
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
    expect(
      before.side,
      `where the bar stands against the selection before the change: ${JSON.stringify(before)}`
    ).not.toBe("over");
    await expectAtItsPlace(page, before, "before the change");

    await widenEarlier(other, page);
    const after = await settledValue("the reader's selection and bar after the change", () =>
      readSelectionAndBar(page)
    );
    expect(after.earlier, "the earlier paragraph's height").toBeGreaterThan(before.earlier);
    expect(after.ends, "the selection's ends").toEqual(before.ends);
    expect(after.text).toBe(QUOTE);
    expect(after.range.top - before.range.top, "how far the selection moved down").toBeGreaterThan(
      1
    );
    expect(
      after.side,
      `where the bar stands against the selection after the change: ${JSON.stringify(after)}`
    ).toBe(before.side);
    const place = await expectAtItsPlace(page, after, "after the change");
    // A bar that kept its coordinates would stand where it stood before the change.
    expect(
      Math.abs(place.top - before.bar.top),
      "how far the bar's place now is from where the bar stood before"
    ).toBeGreaterThan(1);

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
    await expectAtItsPlace(page, before, "before the change");

    await widenEarlier(other, page);
    const after = await settledValue("the reader's selection and bar after the change", () =>
      readSelectionAndBar(page)
    );
    expect(after.earlier, "the earlier paragraph's height").toBeGreaterThan(before.earlier);
    expect(after.ends, "the selection's ends").toEqual(before.ends);
    for (const words of [OPENING, WIDE, LATER]) {
      expect(after.text, "the whole document's selection").toContain(words);
    }
    await expectAtItsPlace(page, after, "after the change");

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
