import { afterEach, expect, spyOn, test } from "bun:test";

import {
  INBOX_OPEN_MISSING,
  INBOX_OPEN_PAINTED_HOLDERS,
  type InboxOpenEntry,
  inboxOpenDemanded,
  inboxOpenEnd,
  inboxOpenIdentifier,
  inboxOpenInView,
  inboxOpenLatestInsertion,
  inboxOpenPrefix,
  isInboxOpenIdentifier,
} from "./inbox-open-end";

afterEach(() => {
  document.body.replaceChildren();
});

const PREFIX = inboxOpenPrefix("7", "thread-1");
const SHOWN = { height: 20, width: 200 };
const EMPTY = { height: 0, width: 0 };

/** An entry of `element`'s paint under the open's prefix, presented at `renderTime`, painted in
 *  view unless `intersectionRect` says otherwise. */
function paint(
  element: string,
  renderTime: number,
  rest: Partial<InboxOpenEntry<string>> = {}
): InboxOpenEntry<string> {
  return {
    element,
    identifier: inboxOpenIdentifier(PREFIX, element),
    intersectionRect: SHOWN,
    renderTime,
    ...rest,
  };
}

/** The end rule over `entries` for the elements `inView` at moment 1000, each put into the page
 *  when `inserted` says. */
function endOf(
  entries: readonly InboxOpenEntry<string>[],
  inView: readonly string[],
  inserted: Readonly<Record<string, number>> = {}
) {
  return inboxOpenEnd({
    entries,
    inView,
    latestInsertion: (element) => inserted[element],
    moment: 1_000,
    prefix: PREFIX,
  });
}

// The completion lab's page script parses this text by itself and builds the prefix again from
// its parts (`e2e/inbox-open-completion-page.ts`), so the text's form is pinned here.
test("an Inbox result's identifiers carry its selection generation and its thread", () => {
  expect(PREFIX).toBe("inbox-open:7:thread-1:");
  expect(inboxOpenIdentifier(PREFIX, "body")).toBe("inbox-open:7:thread-1:body");
  expect(inboxOpenIdentifier(PREFIX, "body")).not.toStartWith(inboxOpenPrefix("8", "thread-1"));
  expect(isInboxOpenIdentifier("inbox-open:8:thread-2:body")).toBe(true);
  expect(isInboxOpenIdentifier("inbox-content")).toBe(false);
});

test("the open ends at the latest valid entry among the elements in view", () => {
  expect(endOf([paint("root", 240), paint("reply", 300)], ["root", "reply"])).toEqual({
    credited: [],
    end: 300,
  });
});

test("an element in view with no entry makes a missing observation, never an earlier end", () => {
  expect(endOf([paint("root", 240)], ["root", "reply"])).toEqual({
    missing: [{ element: "reply", reason: INBOX_OPEN_MISSING.noEntry }],
  });
});

test("no element in view gives no end, and names that as its reason", () => {
  expect(endOf([paint("root", 240)], [])).toEqual({
    missing: [],
    reason: "nothing_in_view",
  });
});

test("an element's entry painted out of view never stands for it in view", () => {
  expect(endOf([paint("root", 240, { intersectionRect: EMPTY })], ["root"])).toEqual({
    missing: [{ element: "root", reason: INBOX_OPEN_MISSING.paintedOutOfView }],
  });
});

test("a paint from before the element's latest insertion does not show it, and one after does", () => {
  expect(endOf([paint("para", 240)], ["para"], { para: 260 })).toEqual({
    missing: [{ element: "para", reason: INBOX_OPEN_MISSING.beforeInsertion }],
  });
  expect(endOf([paint("para", 240), paint("para", 280)], ["para"], { para: 260 })).toEqual({
    credited: [],
    end: 280,
  });
});

// Chromium presents a frame after its paint phase, so a frame painted before an insertion can be
// presented after it: the paint phase decides where the browser gives it.
test("a frame painted before an insertion and presented after it does not show the element", () => {
  expect(endOf([paint("para", 270, { paintTime: 250 })], ["para"], { para: 260 })).toEqual({
    missing: [{ element: "para", reason: INBOX_OPEN_MISSING.beforeInsertion }],
  });
  expect(endOf([paint("para", 290, { paintTime: 265 })], ["para"], { para: 260 })).toEqual({
    credited: [],
    end: 290,
  });
});

test("another selection's identifier never ends the open", () => {
  const old = inboxOpenIdentifier(inboxOpenPrefix("6", "thread-1"), "root");
  expect(endOf([{ ...paint("root", 240), identifier: old }], ["root"])).toEqual({
    missing: [{ element: "root", reason: INBOX_OPEN_MISSING.otherSelection }],
  });
  expect(endOf([{ ...paint("root", 240), identifier: PREFIX }], ["root"])).toEqual({
    missing: [{ element: "root", reason: INBOX_OPEN_MISSING.otherSelection }],
  });
});

test("an extra tagged element in view that painted earlier never makes the end earlier", () => {
  const base = [paint("root", 240)];
  expect(endOf(base, ["root"])).toEqual({ credited: [], end: 240 });
  expect(endOf([...base, paint("copy", 230)], ["root", "copy"])).toEqual({
    credited: [],
    end: 240,
  });
});

test("an element out of view at the decision moves no end, whatever it painted", () => {
  expect(endOf([paint("root", 240), paint("tail", 900)], ["root"])).toEqual({
    credited: [],
    end: 240,
  });
});

test("an element whose only paint after its insertion came out of view is named for that paint", () => {
  expect(
    endOf([paint("para", 240), paint("para", 280, { intersectionRect: EMPTY })], ["para"], {
      para: 260,
    })
  ).toEqual({ missing: [{ element: "para", reason: INBOX_OPEN_MISSING.paintedOutOfView }] });
});

/** The times the watcher's frame callback ran: `moved` entered the view at 320, in the frame
 *  sampled at 316, whose paint phase began at 318. */
const FRAMES = [300, 316, 332, 348];

/** The end rule at moment 1000, as `endOf`, given the watcher's records: when each element entered
 *  the view (`entered`, by default `moved` at 320), the frames sampled (`FRAMES`), and the reader's
 *  acts, each with the elements whose scroller it moved. */
function endWithMoves(
  entries: readonly InboxOpenEntry<string>[],
  inView: readonly string[],
  {
    entered = { moved: [320] },
    inserted = {},
    readerActs = [],
  }: {
    readonly entered?: Readonly<Record<string, readonly number[]>>;
    readonly inserted?: Readonly<Record<string, number>>;
    readonly readerActs?: readonly { readonly at: number; readonly around: readonly string[] }[];
  } = {}
) {
  return inboxOpenEnd({
    enteredView: (element, after, moment) =>
      entered[element]?.find((at) => at > after && at <= moment),
    entries,
    frameSampledAt: (time) => {
      let sampled: number | undefined;
      for (const at of FRAMES) if (at <= time) sampled = at;
      return sampled;
    },
    inView,
    latestInsertion: (element) => inserted[element],
    moment: 1_000,
    prefix: PREFIX,
    readerActed: (element, from, to) =>
      readerActs.some(({ at, around }) => at > from && at <= to && around.includes(element)),
  });
}

/** `moved` painted at 230 while it stood below the view, and presented at 240. */
const OUT_OF_VIEW = paint("moved", 240, { intersectionRect: EMPTY, paintTime: 230 });

/** An entry of `part` painted in the frame that moved `moved` into view, presented at 330. */
function inTheMovingFrame(part: string): InboxOpenEntry<string> {
  return paint(part, 330, { paintTime: 318 });
}

test("an element the page's layout moved into view is credited with the frame that moved it", () => {
  const entry = inTheMovingFrame("inserted");
  expect(endWithMoves([OUT_OF_VIEW, entry], ["moved"])).toEqual({
    credited: [{ element: "moved", enteredAt: 320, entry }],
    end: 330,
  });
});

test("an entry painted in the moving frame by an element put in earlier credits the move", () => {
  const entry = inTheMovingFrame("earlier");
  expect(endWithMoves([OUT_OF_VIEW, entry], ["moved"], { inserted: { earlier: 120 } })).toEqual({
    credited: [{ element: "moved", enteredAt: 320, entry }],
    end: 330,
  });
});

test.each([
  { frame: "one frame early, before the frame's sample", paintTime: 302, renderTime: 314 },
  { frame: "one frame late, after the entering-view record", paintTime: 334, renderTime: 346 },
])("an entry painted $frame does not credit the move", ({ paintTime, renderTime }) => {
  expect(
    endWithMoves([OUT_OF_VIEW, paint("inserted", renderTime, { paintTime })], ["moved"])
  ).toEqual({ missing: [{ element: "moved", reason: INBOX_OPEN_MISSING.movedUnpainted }] });
});

test("an element whose entering-view record falls in another frame than the entry gets no credit", () => {
  expect(
    endWithMoves([OUT_OF_VIEW, inTheMovingFrame("inserted")], ["moved"], {
      entered: { moved: [352] },
    })
  ).toEqual({ missing: [{ element: "moved", reason: INBOX_OPEN_MISSING.movedUnpainted }] });
});

test("an element in view at completion with no entering-view record gets no credit", () => {
  expect(
    endWithMoves([OUT_OF_VIEW, inTheMovingFrame("inserted")], ["moved"], { entered: {} })
  ).toEqual({ missing: [{ element: "moved", reason: INBOX_OPEN_MISSING.paintedOutOfView }] });
});

test("an element whose entering-view record comes before any frame the watcher sampled gets no credit", () => {
  expect(
    endWithMoves([OUT_OF_VIEW, paint("inserted", 260, { paintTime: 245 })], ["moved"], {
      entered: { moved: [250] },
    })
  ).toEqual({ missing: [{ element: "moved", reason: INBOX_OPEN_MISSING.paintedOutOfView }] });
});

test("a move into view in a frame that painted no entry leaves the element missing as moved unpainted", () => {
  expect(endWithMoves([OUT_OF_VIEW, paint("root", 240)], ["root", "moved"])).toEqual({
    missing: [{ element: "moved", reason: INBOX_OPEN_MISSING.movedUnpainted }],
  });
});

test("a reader's scroll around the element in the frame that moved it gets no credit, though that frame painted a tagged insertion", () => {
  const entry = inTheMovingFrame("inserted");
  expect(
    endWithMoves([OUT_OF_VIEW, entry], ["moved"], {
      readerActs: [{ around: ["moved"], at: 314 }],
    })
  ).toEqual({ missing: [{ element: "moved", reason: INBOX_OPEN_MISSING.paintedOutOfView }] });
  expect(
    endWithMoves([OUT_OF_VIEW, entry], ["moved"], {
      readerActs: [{ around: ["elsewhere"], at: 314 }],
    })
  ).toEqual({ credited: [{ element: "moved", enteredAt: 320, entry }], end: 330 });
});

test("an entry with no paint time never credits a move", () => {
  expect(endWithMoves([OUT_OF_VIEW, paint("inserted", 318)], ["moved"])).toEqual({
    missing: [{ element: "moved", reason: INBOX_OPEN_MISSING.movedUnpainted }],
  });
});

test("another selection's entry painted in the moving frame does not credit the move", () => {
  const old = inboxOpenIdentifier(inboxOpenPrefix("6", "thread-1"), "inserted");
  expect(
    endWithMoves([OUT_OF_VIEW, { ...inTheMovingFrame("inserted"), identifier: old }], ["moved"])
  ).toEqual({ missing: [{ element: "moved", reason: INBOX_OPEN_MISSING.movedUnpainted }] });
});

test("an element put into the page again since its paint out of view gets no credit", () => {
  expect(
    endWithMoves([OUT_OF_VIEW, inTheMovingFrame("inserted")], ["moved"], {
      inserted: { moved: 250 },
    })
  ).toEqual({ missing: [{ element: "moved", reason: INBOX_OPEN_MISSING.beforeInsertion }] });
});

// An element's entering-view records last the whole watch: one from before its latest paint out
// of view shows nothing of that paint, and its frame is not the frame that moved it in again.
test("an element that entered the view before its latest paint out of view gets no credit from that entering", () => {
  expect(
    endWithMoves(
      [
        OUT_OF_VIEW,
        paint("moved", 335, { intersectionRect: EMPTY, paintTime: 325 }),
        inTheMovingFrame("inserted"),
      ],
      ["moved"],
      { inserted: { moved: 322 } }
    )
  ).toEqual({ missing: [{ element: "moved", reason: INBOX_OPEN_MISSING.paintedOutOfView }] });
});

test("a credit makes the end later or leaves it, never earlier than a valid entry", () => {
  const entry = inTheMovingFrame("inserted");
  const credited = [{ element: "moved", enteredAt: 320, entry }];
  expect(endWithMoves([OUT_OF_VIEW, entry, paint("root", 400)], ["root", "moved"])).toEqual({
    credited,
    end: 400,
  });
  expect(endWithMoves([OUT_OF_VIEW, entry, paint("root", 240)], ["root", "moved"])).toEqual({
    credited,
    end: 330,
  });
});

test("the end rule reads each element's latest insertion at its decision moment", () => {
  const asked: number[] = [];
  inboxOpenEnd({
    entries: [paint("root", 240)],
    inView: ["root"],
    latestInsertion: (_element, moment) => {
      asked.push(moment);
      return undefined;
    },
    moment: 1_234,
    prefix: PREFIX,
  });
  expect(asked).toEqual([1_234]);
});

test("an element's latest insertion is its own or that of an element around it, whichever is later", () => {
  const host = document.createElement("div");
  const body = document.createElement("div");
  const para = document.createElement("p");
  host.append(body);
  body.append(para);
  const inserted = new Map<Node, number>([
    [para, 120],
    [host, 300],
  ]);
  const at = (moment: number) =>
    inboxOpenLatestInsertion(para, (node) => inserted.get(node), moment);
  expect(at(1_000)).toBe(300);
  inserted.set(para, 400);
  expect(at(1_000)).toBe(400);
  // A put-in recorded after the decision is not one the decision saw.
  expect(at(350)).toBe(300);
  expect(inboxOpenLatestInsertion(body, () => undefined, 1_000)).toBeUndefined();
});

/** `html` in the page, read back as its first element. */
function drawn(html: string): HTMLElement {
  document.body.innerHTML = html;
  return document.body.firstElementChild as HTMLElement;
}

test("a block whose own inline content holds words is demanded", () => {
  expect(inboxOpenDemanded(drawn("<p>The reply's words</p>"))).toBe(true);
  expect(inboxOpenDemanded(drawn("<p><a href='#x'><em>Linked</em></a></p>"))).toBe(true);
  expect(inboxOpenDemanded(drawn("<p>   </p>"))).toBe(false);
});

test("an element whose words sit in a block inside it is not demanded", () => {
  const loose = drawn("<ul><li><p>A loose item's words sit in its paragraph</p></li></ul>");
  expect(inboxOpenDemanded(loose.querySelector("li") as Element)).toBe(false);
  expect(inboxOpenDemanded(loose.querySelector("p") as Element)).toBe(true);
  const task = drawn("<ul><li><input type='checkbox'><figure data-snippet></figure></li></ul>");
  expect(inboxOpenDemanded(task.querySelector("li") as Element)).toBe(false);
  expect(inboxOpenDemanded(task.querySelector("figure") as Element)).toBe(false);
});

test("an empty cell is not demanded, and a cell with words is", () => {
  // happy-dom computes no `table-cell` display, so the cells are given a block's.
  const table = drawn(
    "<table><tr><td style='display: block'></td><td style='display: block'>4</td></tr></table>"
  );
  const [empty, full] = table.querySelectorAll("td");
  expect(inboxOpenDemanded(empty as Element)).toBe(false);
  expect(inboxOpenDemanded(full as Element)).toBe(true);
});

test("an owner's inner text box is demanded, and the control around it lends it no words", () => {
  const link = drawn(
    "<a href='#s'><span data-inbox-open-text style='display: inline-block'>Ada</span></a>"
  );
  expect(inboxOpenDemanded(link.querySelector("[data-inbox-open-text]") as Element)).toBe(true);
  const row = drawn(
    "<div><span data-inbox-open-text style='display: inline-block'>Option one</span></div>"
  );
  expect(inboxOpenDemanded(row)).toBe(false);
});

test("an inline element is not demanded: its words are the box around it's", () => {
  expect(
    inboxOpenDemanded(drawn("<p><span>words</span></p>").querySelector("span") as Element)
  ).toBe(false);
});

test("a loaded image is demanded, and one loading or failed is not", () => {
  const image = drawn("<img alt=''>") as HTMLImageElement;
  const state = (complete: boolean, naturalWidth: number) => {
    Object.defineProperty(image, "complete", { configurable: true, value: complete });
    Object.defineProperty(image, "naturalWidth", { configurable: true, value: naturalWidth });
    return inboxOpenDemanded(image);
  };
  expect(state(true, 640)).toBe(true);
  expect(state(false, 0)).toBe(false);
  expect(state(true, 0)).toBe(false);
});

test("the demanded predicate runs from its source text, as a page script carries it", () => {
  const carried = new Function(`return (${inboxOpenDemanded.toString()})`)() as (
    element: Element
  ) => boolean;
  expect(carried(drawn("<p>Carried</p>"))).toBe(true);
  expect(carried(drawn("<ul><li><p>Inner</p></li></ul>").querySelector("li") as Element)).toBe(
    false
  );
});

test("the painter's holders include a Mermaid block's disclosure summary and its refusal's status, and no other status", () => {
  const page = drawn(
    "<div><div class='dispatch-mermaid'><details><summary>Diagram source</summary><pre>graph</pre></details><div role='status'>The diagram could not be drawn</div></div><div role='status'>Saved</div></div>"
  );
  const summary = page.querySelector("summary");
  const refusal = page.querySelector(".dispatch-mermaid [role=status]");
  const saved = page.querySelector(":scope > [role=status]");
  expect(summary?.matches(INBOX_OPEN_PAINTED_HOLDERS)).toBe(true);
  expect(refusal?.matches(INBOX_OPEN_PAINTED_HOLDERS)).toBe(true);
  expect(saved?.matches(INBOX_OPEN_PAINTED_HOLDERS)).toBe(false);
  expect(
    drawn("<details><summary>Elsewhere</summary></details>")
      .querySelector("summary")
      ?.matches(INBOX_OPEN_PAINTED_HOLDERS)
  ).toBe(false);
});

test("a Mermaid block's summary and refusal status with words are demanded", () => {
  // happy-dom computes no display for `summary`, so the summary is given a block's.
  const diagram = drawn(
    "<div class='dispatch-mermaid'><details open><summary style='display: block'>Diagram source</summary></details><div role='status'>The diagram could not be drawn</div></div>"
  );
  expect(inboxOpenDemanded(diagram.querySelector("summary") as Element)).toBe(true);
  expect(inboxOpenDemanded(diagram.querySelector("[role=status]") as Element)).toBe(true);
});

/** `element` laid out at `rect`, and scrolling when `scroller` gives its client box. */
function place(
  element: Element,
  rect: DOMRect,
  scroller?: { readonly width: number; readonly height: number }
): void {
  element.getBoundingClientRect = () => rect;
  if (scroller === undefined) return;
  Object.defineProperty(element, "clientWidth", { configurable: true, value: scroller.width });
  Object.defineProperty(element, "clientHeight", { configurable: true, value: scroller.height });
}

test("an element is in view while some of it is shown in the window", () => {
  const para = drawn("<p>words</p>");
  place(para, new DOMRect(0, 767, 200, 20));
  expect(inboxOpenInView(para)).toBe(true);
  place(para, new DOMRect(0, 768, 200, 20));
  expect(inboxOpenInView(para)).toBe(false);
  place(para, new DOMRect(1_024, 10, 200, 20));
  expect(inboxOpenInView(para)).toBe(false);
});

test("a cell scrolled out of its table's own sideways scroller is not in view", () => {
  const scroller = drawn(
    "<div style='overflow-x: auto'><table><tr><td>near</td><td>far</td></tr></table></div>"
  );
  place(scroller, new DOMRect(0, 0, 300, 100), { height: 100, width: 300 });
  const [near, far] = scroller.querySelectorAll("td");
  place(near as Element, new DOMRect(10, 10, 100, 20));
  place(far as Element, new DOMRect(400, 10, 100, 20));
  expect(inboxOpenInView(near as Element)).toBe(true);
  expect(inboxOpenInView(far as Element)).toBe(false);
});

// happy-dom computes no longhand from the `overflow` shorthand, so each box names its longhands.
test("a box an overflow-hidden ancestor cuts off is not in view, and one inside it is", () => {
  const clip = drawn(
    "<div style='overflow-x: hidden; overflow-y: hidden'><div><p>inside</p><p>cut</p></div></div>"
  );
  place(clip, new DOMRect(0, 100, 400, 50), { height: 50, width: 400 });
  const [inside, cut] = clip.querySelectorAll("p");
  place(inside as Element, new DOMRect(0, 120, 200, 20));
  place(cut as Element, new DOMRect(0, 160, 200, 20));
  expect(inboxOpenInView(inside as Element)).toBe(true);
  expect(inboxOpenInView(cut as Element)).toBe(false);
});

test("a box in a scroller, in an overflow-hidden box and in the window is in view only where all of them show it", () => {
  const pane = drawn(
    "<section data-inbox-pane-scroller style='overflow-y: auto'><div style='overflow-x: hidden; overflow-y: hidden'><div style='overflow-x: auto'><p>words</p></div></div></section>"
  );
  const [clip, sideways] = pane.querySelectorAll("div");
  const para = pane.querySelector("p") as Element;
  place(pane, new DOMRect(0, 0, 600, 700), { height: 700, width: 600 });
  place(clip as Element, new DOMRect(0, 50, 500, 600), { height: 600, width: 500 });
  place(sideways as Element, new DOMRect(0, 50, 400, 600), { height: 600, width: 400 });
  place(para, new DOMRect(100, 300, 200, 20));
  expect(inboxOpenInView(para)).toBe(true);
  // Each cut alone hides it: the sideways scroller's, the clip's, the pane's and the window's.
  for (const rect of [
    new DOMRect(450, 300, 40, 20),
    new DOMRect(100, 660, 200, 20),
    new DOMRect(100, 30, 200, 15),
    new DOMRect(100, -40, 200, 20),
  ]) {
    place(para, rect);
    expect(inboxOpenInView(para)).toBe(false);
  }
});

test("a hidden box, or one the browser does not show, is not in view", () => {
  const para = drawn("<p>words</p>");
  place(para, new DOMRect(0, 10, 200, 20));
  para.hidden = true;
  expect(inboxOpenInView(para)).toBe(false);
  para.hidden = false;
  para.checkVisibility = () => false;
  expect(inboxOpenInView(para)).toBe(false);
});

// `aria-hidden` hides a box from assistive technology alone: the browser still paints it.
test("a painted box under aria-hidden is in view", () => {
  const decorated = drawn("<div aria-hidden='true'><p>words</p></div>");
  const para = decorated.querySelector("p") as HTMLElement;
  place(para, new DOMRect(0, 10, 200, 20));
  expect(inboxOpenInView(para)).toBe(true);
});

/** Lays out the words of each text node `words` names at its rectangle, as a Range over them
 *  reports it; happy-dom lays out no words. Answers what puts the layout back. */
function layOutWords(words: ReadonlyMap<Node, DOMRect>): () => void {
  const rects = spyOn(Range.prototype, "getClientRects").mockImplementation(function (this: Range) {
    const rect = words.get(this.startContainer);
    return (rect === undefined ? [] : [rect]) as unknown as DOMRectList;
  });
  return () => rects.mockRestore();
}

/** A list item at the foot of an Inbox column whose visible area ends at 696 px: its box runs
 *  from 694.97 to 714.97, and its words, a 14 px font on a 20 px line, start `wordsTop` down. */
function itemAtTheColumnFoot(wordsTop: number) {
  const column = drawn(
    "<section data-inbox-pane-scroller style='overflow-y: auto'><ul><li>Item 259 of the long body.</li></ul></section>"
  );
  place(column, new DOMRect(0, 0, 600, 696), { height: 696, width: 600 });
  const item = column.querySelector("li") as HTMLElement;
  place(item, new DOMRect(0, 694.97, 400, 20));
  const restore = layOutWords(
    new Map([[item.firstChild as Node, new DOMRect(0, wordsTop, 180, 16)]])
  );
  return { item, restore };
}

// Chromium credits a text holder with its painted words, not its box: a column edge that cuts the
// box above its first line of words leaves the element painted out of view.
test("an element whose box overlaps the view by a pixel but whose words lie wholly outside it is not in view", () => {
  const { item, restore } = itemAtTheColumnFoot(696.47);
  try {
    expect(inboxOpenInView(item)).toBe(false);
  } finally {
    restore();
  }
});

test("an element whose words overlap the view by a pixel is in view", () => {
  const { item, restore } = itemAtTheColumnFoot(695);
  try {
    expect(inboxOpenInView(item)).toBe(true);
  } finally {
    restore();
  }
});

test("an element's words inside an inline element of it are its words", () => {
  const para = drawn("<p><a href='#x'>linked words</a></p>");
  place(para, new DOMRect(0, 760, 200, 20));
  const link = para.querySelector("a") as HTMLElement;
  const words = new Map([[link.firstChild as Node, new DOMRect(0, 770, 80, 14)]]);
  const restore = layOutWords(words);
  try {
    expect(inboxOpenInView(para)).toBe(false);
    words.set(link.firstChild as Node, new DOMRect(0, 762, 80, 14));
    expect(inboxOpenInView(para)).toBe(true);
  } finally {
    restore();
  }
});

// The window's cut of the box comes before any word is read, so a long thread's boxes below the
// fold cost no style read; words that spill out of such a box go uncounted.
test("a box wholly below the window is not in view though its words overflow up into it", () => {
  const para = drawn("<p>words that spill upward</p>");
  place(para, new DOMRect(0, 800, 200, 20));
  const restore = layOutWords(new Map([[para.firstChild as Node, new DOMRect(0, 750, 180, 16)]]));
  try {
    expect(inboxOpenInView(para)).toBe(false);
  } finally {
    restore();
  }
});

test("a picture, and a box with no words of its own, keep the box rule", () => {
  const column = drawn(
    "<section style='overflow-y: auto'><img alt='a chart'><div data-inbox-open-body><p>Below</p></div></section>"
  );
  place(column, new DOMRect(0, 0, 600, 696), { height: 696, width: 600 });
  const picture = column.querySelector("img") as HTMLElement;
  const body = column.querySelector("div") as HTMLElement;
  place(picture, new DOMRect(0, 695, 200, 100));
  place(body, new DOMRect(0, 695, 400, 40));
  const restore = layOutWords(
    new Map([[column.querySelector("p")?.firstChild as Node, new DOMRect(0, 710, 60, 16)]])
  );
  try {
    expect(inboxOpenInView(picture)).toBe(true);
    expect(inboxOpenInView(body)).toBe(true);
  } finally {
    restore();
  }
});

// A picture nothing sizes lays out 0 × 0 until its load gives it a size: it lies in view by where
// its box stands, though it paints no area yet.
test("a picture at no size is in view by its place only where that place lies in every cut", () => {
  const column = drawn("<section style='overflow-y: auto'><img alt=''></section>");
  place(column, new DOMRect(0, 0, 600, 696), { height: 696, width: 600 });
  const picture = column.querySelector("img") as HTMLElement;
  place(picture, new DOMRect(12, 40, 0, 0));
  expect(inboxOpenInView(picture)).toBe(false);
  expect(inboxOpenInView(picture, "placed")).toBe(true);
  // Below the column's foot, still in the window; below the window; left of the window.
  for (const rect of [
    new DOMRect(12, 696, 0, 0),
    new DOMRect(12, 900, 0, 0),
    new DOMRect(-1, 40, 0, 0),
  ]) {
    place(picture, rect);
    expect(inboxOpenInView(picture, "placed")).toBe(false);
  }
  picture.hidden = true;
  place(picture, new DOMRect(12, 40, 0, 0));
  expect(inboxOpenInView(picture, "placed")).toBe(false);
});

/** A code block in a 600 px column that scrolls its two lines sideways inside its 300 px box,
 *  their words laid out at `first` and `second`. */
function scrolledCode(first: DOMRect, second: DOMRect) {
  const column = drawn(
    "<section style='overflow-y: auto'><pre style='overflow-x: auto'><span>const first = 1;</span>\n<span>const second = 2;</span></pre></section>"
  );
  place(column, new DOMRect(0, 0, 600, 700), { height: 700, width: 600 });
  const code = column.querySelector("pre") as HTMLElement;
  place(code, new DOMRect(0, 10, 300, 60), { height: 60, width: 300 });
  const [one, two] = code.querySelectorAll("span");
  const restore = layOutWords(
    new Map([
      [one?.firstChild as Node, first],
      [two?.firstChild as Node, second],
    ])
  );
  return { code, restore };
}

// A holder that clips its own overflow paints none of its words outside its own box, though they
// lie in the column: a code block scrolled sideways, or a name cut with an ellipsis.
test("a code block whose every word is scrolled out of its box is not in view", () => {
  const { code, restore } = scrolledCode(
    new DOMRect(320, 15, 180, 16),
    new DOMRect(340, 35, 200, 16)
  );
  try {
    expect(inboxOpenInView(code)).toBe(false);
  } finally {
    restore();
  }
});

test("a code block scrolled sideways is in view by the words its box still shows", () => {
  const { code, restore } = scrolledCode(
    new DOMRect(320, 15, 180, 16),
    new DOMRect(250, 35, 200, 16)
  );
  try {
    expect(inboxOpenInView(code)).toBe(true);
  } finally {
    restore();
  }
});

/** A byline's cut name box, 80 px wide at `left`, in a sideways scroller that shows 200 to 600 px,
 *  its name's words running on from its box to 400 px. */
function cutName(left: number) {
  const scroller = drawn(
    "<div style='overflow-x: auto'><a href='#s'><span data-inbox-open-text style='display: inline-block; overflow-x: hidden; overflow-y: hidden'>A session with a very long name</span></a></div>"
  );
  place(scroller, new DOMRect(200, 0, 400, 100), { height: 100, width: 400 });
  const name = scroller.querySelector("[data-inbox-open-text]") as HTMLElement;
  place(name, new DOMRect(left, 10, 80, 20), { height: 20, width: 80 });
  const restore = layOutWords(
    new Map([[name.firstChild as Node, new DOMRect(left, 12, 400 - left, 16)]])
  );
  return { name, restore };
}

test("a cut name box counts only the words inside its box", () => {
  const hidden = cutName(100);
  try {
    expect(inboxOpenInView(hidden.name)).toBe(false);
  } finally {
    hidden.restore();
  }
  const shown = cutName(250);
  try {
    expect(inboxOpenInView(shown.name)).toBe(true);
  } finally {
    shown.restore();
  }
});

test("a text holder's words are cut by its table's sideways scroller", () => {
  const scroller = drawn(
    "<div style='overflow-x: auto'><table><tr><td>near</td><td>far</td></tr></table></div>"
  );
  place(scroller, new DOMRect(0, 0, 300, 100), { height: 100, width: 300 });
  const [near, far] = scroller.querySelectorAll("td");
  // Both cells' boxes reach into the scroller; only the near cell's words do.
  place(near as Element, new DOMRect(200, 10, 120, 20));
  place(far as Element, new DOMRect(290, 10, 120, 20));
  const restore = layOutWords(
    new Map([
      [near?.firstChild as Node, new DOMRect(205, 12, 40, 16)],
      [far?.firstChild as Node, new DOMRect(305, 12, 40, 16)],
    ])
  );
  try {
    expect(inboxOpenInView(near as Element)).toBe(true);
    expect(inboxOpenInView(far as Element)).toBe(false);
  } finally {
    restore();
  }
});

test("the in-view rule runs from its source text, as a page script carries it", () => {
  const carried = new Function(
    `return (${inboxOpenInView.toString()})`
  )() as typeof inboxOpenInView;
  const { item, restore } = itemAtTheColumnFoot(696.47);
  try {
    expect(carried(item)).toBe(false);
  } finally {
    restore();
  }
  const picture = drawn("<img alt=''>");
  place(picture, new DOMRect(12, 40, 0, 0));
  expect(carried(picture)).toBe(false);
  expect(carried(picture, "placed")).toBe(true);
});

test("the latest-insertion rule runs from its source text, as a page script carries it", () => {
  const carried = new Function(
    `return (${inboxOpenLatestInsertion.toString()})`
  )() as typeof inboxOpenLatestInsertion;
  const host = document.createElement("div");
  const para = document.createElement("p");
  host.append(para);
  const inserted = new Map<Node, number>([
    [para, 120],
    [host, 300],
  ]);
  expect(carried(para, (node) => inserted.get(node), 1_000)).toBe(300);
  expect(carried(para, (node) => inserted.get(node), 200)).toBe(120);
});
