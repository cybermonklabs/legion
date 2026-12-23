import { expect, test } from "bun:test";
import { foldAnchor, OUTLINE_HIDDEN_ATTR, rangeBoxOutsideFolds } from "../src/fold-anchor";
import { withDomWindow } from "./dom-window";

/** A document as the outliner draws it with three folds closed: a list item's fold hides the
 *  items after the first, one of which holds a list hidden by its own item's fold, and a heading's
 *  fold hides its section. Each block and mark span carries an ID unique in the document. */
const DRAWN = `
  <p data-block-id="open"><span data-id="mark">Open</span></p>
  <ul data-block-id="list">
    <li data-block-id="first">First</li>
    <li data-block-id="outer" ${OUTLINE_HIDDEN_ATTR} hidden="until-found">
      <p data-block-id="inside"><span data-id="hidden-mark">Inside</span></p>
      <ul data-block-id="inner" ${OUTLINE_HIDDEN_ATTR} hidden="until-found">
        <li data-block-id="nested"><p data-block-id="nested-text">Nested</p></li>
      </ul>
    </li>
  </ul>
  <h2 data-block-id="heading">Heading</h2>
  <p data-block-id="section" ${OUTLINE_HIDDEN_ATTR} hidden="until-found">Section</p>
  <p data-block-id="after">After</p>
`;

/** The ID of the anchor of each of `ids`, read in `DRAWN` drawn in a page of its own. */
function anchorsOf(ids: readonly string[]): Promise<(string | null)[]> {
  return withDomWindow((window) => {
    const document = window.document as unknown as Document;
    const root = document.body.appendChild(document.createElement("div"));
    root.innerHTML = DRAWN;
    return ids.map((id) => {
      const element = root.querySelector(`[data-block-id="${id}"], [data-id="${id}"]`);
      if (element === null) throw new Error(`the drawn document holds no ${id}`);
      const anchor = foldAnchor(element);
      return anchor.getAttribute("data-block-id") ?? anchor.getAttribute("data-id");
    });
  });
}

test("an element outside any fold is its own anchor", async () => {
  const ids = ["open", "mark", "list", "first", "heading", "after"];
  expect(await anchorsOf(ids)).toEqual(ids);
});

test("a block inside a hidden block anchors to that hidden block", async () => {
  expect(await anchorsOf(["inside", "hidden-mark"])).toEqual(["outer", "outer"]);
});

test("a block inside a hidden block nested in another anchors to the outermost hidden block", async () => {
  expect(await anchorsOf(["inner", "nested", "nested-text"])).toEqual(["outer", "outer", "outer"]);
});

test("a hidden block that no other hidden block encloses is its own anchor", async () => {
  expect(await anchorsOf(["outer", "section"])).toEqual(["outer", "section"]);
});

/** A heading's fold closed over two paragraphs, between two visible paragraphs. Each block's box
 *  as a browser draws it: a hidden block is a box of no height where its fold closes, while the
 *  words it holds are laid out below the page when a range read reaches them. */
const FOLDED = `<p data-block-id="open">Open</p><h2 data-block-id="heading">Heading</h2><p data-block-id="section" ${OUTLINE_HIDDEN_ATTR} hidden="until-found">Section</p><p data-block-id="more" ${OUTLINE_HIDDEN_ATTR} hidden="until-found">More</p><p data-block-id="after">After</p>`;
const BLOCKS: Record<
  string,
  { top: number; bottom: number; words?: { top: number; bottom: number } }
> = {
  open: { top: 0, bottom: 20 },
  heading: { top: 20, bottom: 40 },
  section: { top: 40, bottom: 40, words: { top: 300, bottom: 320 } },
  more: { top: 40, bottom: 40, words: { top: 320, bottom: 340 } },
  after: { top: 40, bottom: 60 },
};

/** The box `rangeBoxOutsideFolds` gives for the range from `start` to `end`, each a block and an
 *  offset in its words, and every range read it made that reached a hidden block's words. */
function foldedBox(
  start: readonly [string, number],
  end: readonly [string, number]
): Promise<{ box: number[]; hiddenReads: number }> {
  return withDomWindow((window) => {
    const document = window.document as unknown as Document;
    const root = document.body.appendChild(document.createElement("div"));
    root.innerHTML = FOLDED;
    const block = (id: string) => root.querySelector(`[data-block-id="${id}"]`) as HTMLElement;
    const words = (id: string) => block(id).firstChild as Text;
    const box = (top: number, bottom: number) => new window.DOMRect(10, top, 490, bottom - top);
    for (const [id, { top, bottom }] of Object.entries(BLOCKS)) {
      block(id).getBoundingClientRect = () => box(top, bottom) as unknown as DOMRect;
    }
    let hiddenReads = 0;
    window.Range.prototype.getBoundingClientRect = function (this: Range) {
      const met = Object.entries(BLOCKS).filter(([id]) => this.intersectsNode(words(id)));
      if (met.some(([id]) => block(id).hasAttribute(OUTLINE_HIDDEN_ATTR))) hiddenReads += 1;
      const drawn = met.map(([, { words: laid, ...at }]) => laid ?? at);
      return box(
        Math.min(...drawn.map((at) => at.top)),
        Math.max(...drawn.map((at) => at.bottom))
      ) as unknown as DOMRect;
    } as unknown as typeof window.Range.prototype.getBoundingClientRect;
    const range = document.createRange();
    range.setStart(words(start[0]), start[1]);
    range.setEnd(words(end[0]), end[1]);
    const { left, top, right, bottom } = rangeBoxOutsideFolds(range);
    return { box: [left, top, right, bottom], hiddenReads };
  });
}

test("a range that meets no fold is measured as the browser draws it", async () => {
  expect(await foldedBox(["open", 0], ["heading", 3])).toEqual({
    box: [10, 0, 500, 40],
    hiddenReads: 0,
  });
});

test("a range that ends inside a fold ends at the fold, where its hidden block stands", async () => {
  expect(await foldedBox(["open", 0], ["section", 3])).toEqual({
    box: [10, 0, 500, 40],
    hiddenReads: 0,
  });
});

test("a range that starts inside a fold starts at the fold", async () => {
  expect(await foldedBox(["section", 2], ["after", 3])).toEqual({
    box: [10, 40, 500, 60],
    hiddenReads: 0,
  });
});

test("a range across a fold measures the visible words on each side and the fold, not its words", async () => {
  expect(await foldedBox(["open", 0], ["after", 3])).toEqual({
    box: [10, 0, 500, 60],
    hiddenReads: 0,
  });
});

test("a range inside one fold stands at that fold", async () => {
  expect(await foldedBox(["section", 1], ["section", 4])).toEqual({
    box: [10, 40, 500, 40],
    hiddenReads: 0,
  });
});

test("a range from one hidden block of a fold to the next stands at that fold", async () => {
  expect(await foldedBox(["section", 2], ["more", 2])).toEqual({
    box: [10, 40, 500, 40],
    hiddenReads: 0,
  });
});
