/** @stack real two readers share one document's live room: one widens an earlier paragraph while
 *  the other holds a selection after it, and each row reads where that reader's selection bar
 *  stands */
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
const EARLIER = "The earlier paragraph:";
const NARROW = Array.from({ length: 16 }, () => "iiiiiiii").join(" ");
const WIDE = NARROW.replaceAll("i", "W");
const LATER = "The later paragraph holds the selected words near its middle.";
const QUOTE = "selected words";
const SPEC = `${[OPENING, `${EARLIER} ${NARROW}`, LATER].join("\n\n")}\n`;

type End = { offset: number; paragraph: string | null };

type BarBox = { left: number; top: number };

type BarReading = {
  bar: BarBox & { bottom: number; shown: boolean };
  earlier: number;
  ends: { end: End; start: End };
  range: { bottom: number; top: number };
  side: "above" | "below" | "over";
  text: string;
};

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

async function widenEarlier(other: Page, page: Page): Promise<void> {
  await other.keyboard.insertText(WIDE);
  await expect(documentEditor(page)).toContainText(WIDE);
}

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

    await barAction(page, "Comment");
    await expect(composer(page).locator("blockquote")).toHaveText(
      [OPENING, `${EARLIER} ${WIDE}`, LATER].join(" ")
    );
  });
});
