/** @stack real
 *  The row seeds an issue whose spec holds four agent decisions through the API and reads
 *  `/issues/<key>/decisions` with the new issue page on: the server's decisions read decides
 *  which of them stand in the Decisions view's foot, and so the count its control draws before
 *  its label. */

import { blockNodeId } from "../web/src/features/issue-page/statement-rules";
import { seedReviewList } from "./issue-layout-seed";
import { phase } from "./issue-page";
import { DESKTOP, expectIssuePageDrawn, PHONE } from "./issue-page-g";
import { openPreset } from "./issue-page-i";
import { decisionsFoot, decisionsPartRows } from "./issue-page-q";
import { settledValue } from "./settled";
import { expect, type Page, test } from "./test";

/** One run of characters the page draws, up to the white space after it, and the box its
 *  characters take on screen. */
interface DrawnWord {
  readonly bottom: number;
  readonly left: number;
  readonly right: number;
  readonly text: string;
  readonly top: number;
}

/** The foot control's count and the first word of the label after it, each read from the text
 *  node the page draws it in, with the width and the pointer the page was read at. */
interface FootWords {
  readonly coarse: boolean;
  readonly count: DrawnWord;
  readonly width: number;
  readonly word: DrawnWord;
}

/** Where the Decisions view's foot control draws its count and its label's first word, read once
 *  the page's faces have loaded: the count's last box, where the number ends, and the word's
 *  first box, where it starts. */
function footWords(page: Page): Promise<FootWords> {
  return decisionsFoot(page).evaluate(async (control) => {
    await document.fonts.ready;
    const count = control.querySelector("[data-decisions-count]");
    if (count === null) throw new Error("the foot's control draws no count");
    const drawn = (node: Text, start: number, box: "first" | "last") => {
      const text = /^\S+/u.exec(node.data.slice(start))?.[0] ?? "";
      const range = document.createRange();
      range.setStart(node, start);
      range.setEnd(node, start + text.length);
      const rects = [...range.getClientRects()];
      const rect = box === "first" ? rects[0] : rects.at(-1);
      if (rect === undefined) throw new Error(`the page draws no box for "${text}"`);
      return { bottom: rect.bottom, left: rect.left, right: rect.right, text, top: rect.top };
    };
    let counted: DrawnWord | null = null;
    let word: DrawnWord | null = null;
    const texts = document.createTreeWalker(control, NodeFilter.SHOW_TEXT);
    for (let node = texts.nextNode(); node !== null && word === null; node = texts.nextNode()) {
      if (!(node instanceof Text)) continue;
      const start = node.data.search(/\S/u);
      if (start < 0) continue;
      if (count.contains(node)) counted ??= drawn(node, start, "last");
      else if (counted !== null) word = drawn(node, start, "first");
    }
    if (counted === null) throw new Error("the foot's count draws no number");
    if (word === null) throw new Error("the foot's control draws no label after its count");
    return {
      coarse: matchMedia("(any-pointer: coarse)").matches,
      count: counted,
      width: innerWidth,
      word,
    };
  });
}

/** What is wrong with the boundary between the foot's count and its label's first word, or null:
 *  on the count's line the word starts strictly after the number ends, so a reader sees a space
 *  between them; on a later line the line's break is that boundary, wherever the label wraps. */
function boundaryFault({ count, word }: FootWords): string | null {
  const sameLine = word.top < count.bottom && word.bottom > count.top;
  if (!sameLine) {
    return word.top >= count.bottom
      ? null
      : `"${word.text}" is drawn on a line above the count "${count.text}"`;
  }
  return word.left > count.right
    ? null
    : `"${word.text}" starts at ${word.left} px and the count "${count.text}" ends at ` +
        `${count.right} px on the same line, so the two read as one word`;
}

// The Decisions view's foot control names how many agent decisions it holds, then what they
// are: a reader reads the count and the label's first word as two words at each width, with a
// space between them where they share a line. The seed's two decisions that shape no statement
// stand in the foot, which opens unfolded.
// SLOW(>=2s): a seeded issue whose Decisions view is loaded at two widths, each waited on until
// the foot draws its rows and two readings of its words agree.
test("the Decisions view's foot draws its count apart from its label's first word @phone", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  // The `iphone` project is the phone half of the pair, so it reads 390 px alone, with the
  // phone's coarse pointer: the desktop is `chromium`'s to read, and 1440 px in a phone's
  // context is a layout no reader has.
  const phone = test.info().project.name === "iphone";
  const sizes = phone ? [PHONE] : [DESKTOP, PHONE];
  await phase(browser, seedReviewList, async (page, seeded) => {
    const footRows = [seeded.tiedToNote, seeded.untied]
      .map((block) => blockNodeId(seeded.specSlug, block))
      .sort();
    for (const size of sizes) {
      const at = `at ${size.width} px`;
      await page.setViewportSize(size);
      await openPreset(page, seeded.key, "decisions");
      // The row's first reading, so a page whose view draws nothing fails here.
      await expect
        .poll(async () => [...(await decisionsPartRows(page, "agents"))].sort(), {
          message: `the foot's rows ${at}`,
        })
        .toEqual(footRows);
      await expectIssuePageDrawn(page);
      await expect(decisionsFoot(page), `the foot opens folded ${at}`).toHaveAttribute(
        "aria-expanded",
        "true"
      );
      const drawn = await settledValue(`the foot's count and first word ${at}`, () =>
        footWords(page)
      );
      // What the reading covers: the width the row set, the pointer of the project's device, and
      // a count that is the number of rows the foot draws.
      expect(
        { coarse: drawn.coarse, count: drawn.count.text, width: drawn.width },
        `the foot's reading ${at}`
      ).toEqual({ coarse: phone, count: String(footRows.length), width: size.width });
      expect(boundaryFault(drawn), `the foot's count and label ${at}`).toBeNull();
    }
  });
});
