import { afterEach, expect, spyOn, test } from "bun:test";
import { OUTLINE_HIDDEN_ATTR } from "@legion/proof-editor/fold-anchor";

import {
  COLUMN_HEIGHT,
  COLUMN_TOP,
  columnOf,
  hear,
  hearTheReader,
  holdThePagePortForEachRow,
  pageOf,
  restoreTheBrowser,
  thePagePort,
} from "../../__tests__/readers-place-harness";
import { appKeymap } from "../shell/keymap";
import {
  keepTheReadersPlace,
  moveTheBox,
  placeInView,
  putTheBoxAt,
  scrollportHeight,
  scrollportTop,
  thePageLeftItThere,
  whatScrolls,
  whereTheReaderIs,
} from "./readers-place";

// The reader's own scroll, the table of their inputs and the window the keepers stand down in
// are `readers-scroll.ts`'s, and so are their rows (`readers-scroll.test.ts`); the page and the
// browser both files' rows stand in are the harness's.
holdThePagePortForEachRow();
afterEach(restoreTheBrowser);

test("a panel landing above the reader leaves their words where they were", () => {
  const page = pageOf(40, 0);
  page.scrollTo(1_250);
  const release = keepTheReadersPlace(page.drawn);
  try {
    page.grow(3, 332);
    page.resized();

    expect(page.scrollY()).toBe(1_582);
  } finally {
    release();
  }
});

test("a panel landing below the reader moves nothing", () => {
  const page = pageOf(40, 0);
  page.scrollTo(1_250);
  const release = keepTheReadersPlace(page.drawn);
  try {
    page.grow(20, 332);
    page.resized();

    expect(page.scrollY()).toBe(1_250);
  } finally {
    release();
  }
});

test("a reader who has scrolled is kept where they are now, never pulled back", () => {
  const page = pageOf(40, 0);
  page.scrollTo(1_250);
  const release = keepTheReadersPlace(page.drawn);
  try {
    page.scrollTo(2_500);
    page.grow(3, 332);
    page.resized();

    expect(page.scrollY()).toBe(2_832);
  } finally {
    release();
  }
});

// The browser's own scroll anchoring and a block link's focus both move the scroll themselves.
// Where they left the reader is where the reader is, so a scroll this module did not make is
// read as their place and nothing is answered for twice.
test("growth something else has already answered for is not answered for twice", () => {
  const page = pageOf(40, 0);
  page.scrollTo(1_250);
  const release = keepTheReadersPlace(page.drawn);
  try {
    page.grow(3, 332);
    page.scrollTo(1_582);
    page.resized();

    expect(page.scrollY()).toBe(1_582);
  } finally {
    release();
  }
});

test("a panel landing before the page got to a frame is still answered for", () => {
  const page = pageOf(40, 0);
  page.scrollTo(1_250);
  const release = keepTheReadersPlace(page.drawn);
  try {
    // The scroll is read as it is told, not in a frame of its own, so a growth that lands
    // before that frame is measured against where the reader is now.
    page.scrollTo(2_500);
    page.grow(3, 332);
    page.resized();

    expect(page.scrollY()).toBe(2_832);
  } finally {
    release();
  }
});

// The keeper stays on a document in a tab the reader has switched away from: the issue page
// hides the tab's panel and leaves its editor bound. Measured as its all-zero rectangle, the
// block the reader was on moved the tab they switched to by their place's own offset - once the
// chord's window closed having seen no scroll, in a tab tall enough that the browser clamps
// nothing, and at once for a click on the tab's own button or the palette's row, which opens no
// window (1,040 to 1,080).
test("a tab chord that hides the document under the reader scrolls nothing", () => {
  const page = pageOf(40, 0);
  page.scrollTo(1_040);
  const release = keepTheReadersPlace(page.drawn);
  // `t v`, the Activity tab's chord, which hides the Spec's panel.
  const tabs = appKeymap.register("global", [
    {
      effect: "moves the reader",
      id: "tab-activity",
      keys: "t v",
      label: "Activity tab",
      run: () => {
        page.hide(true);
        page.resized();
      },
    },
  ]);
  try {
    hearTheReader([
      { key: "t", onThePage: true, type: "keydown" },
      { key: "v", onThePage: true, type: "keydown" },
    ]);
    // The chord's own frame, then the two still frames that close its window with no scroll.
    page.frame();
    page.frame();
    page.frame();

    expect(page.scrollY()).toBe(1_040);
  } finally {
    tabs();
    release();
  }
});

test("a click that hides the document under the reader scrolls nothing", () => {
  const page = pageOf(40, 0);
  page.scrollTo(1_040);
  const release = keepTheReadersPlace(page.drawn);
  try {
    hearTheReader([{ pointerType: "mouse", type: "pointerdown" }]);
    hear(new Event("pointerup"));
    page.hide(true);
    page.resized();

    expect(page.scrollY()).toBe(1_040);
  } finally {
    release();
  }
});

// Nor is a hidden document a run wholly above the reader, held by its own bottom edge: read so,
// its all-zero bottom was the line the keeper held them on, and the tab shown again moved the
// page by the whole document's height.
test("a document shown again after the reader read another tab leaves the page where it stood", () => {
  const page = pageOf(40, 0);
  page.scrollTo(1_040);
  const release = keepTheReadersPlace(page.drawn);
  try {
    page.hide(true);
    page.resized();
    // The reader scrolls the tab they switched to, and then switches back.
    page.scrollTo(500);
    page.hide(false);
    page.resized();

    expect(page.scrollY()).toBe(500);
  } finally {
    release();
  }
});

for (const initiallyFolded of [true, false]) {
  test(`a Markdown body ${initiallyFolded ? "initially folded" : "folded while kept"} reads no hidden boxes, scrolls nothing as it grows, and resumes after unfolding`, () => {
    const page = pageOf(3, 0);
    page.scrollTo(1_250);
    const shell = document.createElement("section");
    page.drawn.before(shell);
    shell.append(page.drawn);
    if (initiallyFolded) shell.setAttribute(OUTLINE_HIDDEN_ATTR, "");
    let hiddenReads = 0;
    const restore: (() => void)[] = [];
    for (const element of [page.drawn, ...page.drawn.children]) {
      const bounds = element.getBoundingClientRect.bind(element);
      const rects = element.getClientRects.bind(element);
      const boundsSpy = spyOn(element, "getBoundingClientRect").mockImplementation(() => {
        if (shell.hasAttribute(OUTLINE_HIDDEN_ATTR)) hiddenReads++;
        return bounds();
      });
      const rectsSpy = spyOn(element, "getClientRects").mockImplementation(() => {
        if (shell.hasAttribute(OUTLINE_HIDDEN_ATTR)) hiddenReads++;
        return rects();
      });
      restore.push(() => {
        boundsSpy.mockRestore();
        rectsSpy.mockRestore();
      });
    }
    const release = keepTheReadersPlace(page.drawn);
    try {
      if (!initiallyFolded) {
        page.grow(0, 20);
        page.resized();
        expect(page.scrollY()).toBe(1_270);
        shell.setAttribute(OUTLINE_HIDDEN_ATTR, "");
      }
      const foldedAt = page.scrollY();
      page.grow(0, 200);
      page.resized();
      expect(page.scrollY()).toBe(foldedAt);
      // The scroll listener must stand down too, without waiting for the fold's mutation.
      page.scrollTo(foldedAt + 10);
      page.grow(0, 50);
      page.resized();
      expect(page.scrollY()).toBe(foldedAt + 10);
      expect(hiddenReads).toBe(0);
      shell.removeAttribute(OUTLINE_HIDDEN_ATTR);
      page.resized();
      expect(page.scrollY()).toBe(foldedAt + 10);
      page.grow(0, 40);
      page.resized();
      expect(page.scrollY()).toBe(foldedAt + 50);
    } finally {
      release();
      for (const putBack of restore) putBack();
      shell.remove();
    }
  });
}

for (const trigger of ["resize", "scroll"] as const) {
  test(`a kept block folded inside a visible root is replaced by a visible place on ${trigger} without reading its hidden boxes`, () => {
    const page = pageOf(40, 0);
    page.scrollTo(1_250);
    const kept = page.drawn.children[12];
    const shell = document.createElement("section");
    const box = kept.getBoundingClientRect();
    shell.getBoundingClientRect = () => new DOMRect(0, box.top, 600, 0);
    let hiddenReads = 0;
    const bounds = kept.getBoundingClientRect.bind(kept);
    const rects = kept.getClientRects.bind(kept);
    const boundsSpy = spyOn(kept, "getBoundingClientRect").mockImplementation(() => {
      if (shell.hasAttribute(OUTLINE_HIDDEN_ATTR)) hiddenReads++;
      return bounds();
    });
    const rectsSpy = spyOn(kept, "getClientRects").mockImplementation(() => {
      if (shell.hasAttribute(OUTLINE_HIDDEN_ATTR)) hiddenReads++;
      return rects();
    });
    const release = keepTheReadersPlace(page.drawn);
    try {
      kept.before(shell);
      shell.append(kept);
      shell.setAttribute(OUTLINE_HIDDEN_ATTR, "");
      if (trigger === "resize") page.resized();
      else page.scrollTo(1_250);
      expect(page.scrollY()).toBe(1_250);
      page.grow(0, 40);
      page.resized();
      expect(page.scrollY()).toBe(1_290);
      expect(hiddenReads).toBe(0);
    } finally {
      release();
      rectsSpy.mockRestore();
      boundsSpy.mockRestore();
    }
  });
}

test("the page is left alone once the document has gone", () => {
  const page = pageOf(40, 0);
  page.scrollTo(1_250);
  keepTheReadersPlace(page.drawn)();

  page.grow(3, 332);
  page.resized();

  expect(page.scrollY()).toBe(1_250);
});

// The Inbox's reading pane draws the document in a column of its own, whose top is not the top
// of the window. Read against the window, the block a reader is on in that column is one that
// scrolled out of it above them - every block between the window's top and the column's - and a
// growth inside that block moves every word they can see while this module answers nothing.
test("a card landing above the reader in a reading column leaves their words where they were", () => {
  const column = columnOf(40, 0);
  column.scrollTo(1_250);
  const release = keepTheReadersPlace(column.drawn);
  try {
    // A decision card drawn into its block's shell, which is the growth the Inbox's column
    // meets: the block the reader scrolled past grows under them as its card lands.
    column.grow(3, 332);
    column.resized();

    expect(column.scrollTop()).toBe(1_582);
  } finally {
    release();
  }
});

// `DocumentView` draws a new version of a document whole: every block it drew before leaves the
// page, and the browser's own scroll anchoring loses the node it held with them. The keeper
// follows the block the reader was on to the block drawn again with its block id.
test("a version drawn whole above the reader in a reading column leaves their words where they were", () => {
  const column = columnOf(40, 0);
  column.scrollTo(1_250);
  const release = keepTheReadersPlace(column.drawn);
  try {
    column.redraw(3, 332);
    column.resized();

    expect(column.scrollTop()).toBe(1_582);
  } finally {
    release();
  }
});

// The block a thread's slot is drawn under stands in a wrapper of its own, which draws no block
// id; the block inside it does, and that is the id the keeper follows.
test("a version drawn whole keeps the reader on a wrapped block, found by the block inside it", () => {
  const column = columnOf(40, 0, [12]);
  column.scrollTo(1_250);
  const release = keepTheReadersPlace(column.drawn);
  try {
    column.redraw(3, 332);
    column.resized();

    expect(column.scrollTop()).toBe(1_582);
  } finally {
    release();
  }
});

// The one reading of where a reader is, and the port they read in, taken against the box that
// scrolls what they are reading. In the Inbox's reading column the window's own offset is a
// number the reader never moves, so a surface that reads it records the wrong place, measures
// the wrong distance and answers the wrong thing about whether the reader is at the top.
test("where the reader is is read down the reading column, not down the window", () => {
  const column = columnOf(40, 0);
  column.scrollTo(1_250);
  const box = whatScrolls(column.drawn);

  expect(box).toBe(column.drawn.parentElement);
  expect(whereTheReaderIs(box)).toBe(1_250);
  expect(scrollportTop(box)).toBe(COLUMN_TOP);
  expect(scrollportHeight(box)).toBe(COLUMN_HEIGHT);
  // The window stands where it stood: a reading taken from it would say the reader had never
  // moved.
  expect(window.scrollY).toBe(0);
});

test("on a document page the same readings are the page's own, and unchanged", () => {
  const page = pageOf(40, 0);
  page.scrollTo(1_250);
  const box = whatScrolls(page.drawn);

  expect(box).toBeNull();
  expect(whereTheReaderIs(box)).toBe(1_250);
  expect(whereTheReaderIs(box)).toBe(window.scrollY);
  expect(scrollportTop(box)).toBe(0);
  expect(scrollportHeight(box)).toBe(document.documentElement.clientHeight);
});

// The scrollport is the box's padding box: a box clips what it scrolls at its padding edge, so
// the first line of the document a reader can see in a bordered column is a border-width under
// the column's own top, and the page's port is what its document element shows - the window
// less a horizontal scrollbar, which `window.innerHeight` counts and the page cannot draw into.
test("the port a bordered column shows starts under its border, and the page's above its scrollbar", () => {
  const { box } = borderedListOf(500, 40);
  thePagePort.height = window.innerHeight - 15;

  try {
    expect({
      column: { height: scrollportHeight(box), top: scrollportTop(box) },
      page: { height: scrollportHeight(null), top: scrollportTop(null) },
    }).toEqual({
      column: { height: LIST_HEIGHT, top: LIST_TOP + LIST_BORDER },
      page: { height: window.innerHeight - 15, top: 0 },
    });
  } finally {
    box.remove();
  }
});

/** Where a list that scrolls in a box of its own stands, and how tall it is. */
const LIST_TOP = 100;
const LIST_HEIGHT = 300;

/** That list, with one row drawn `rowTop` down its content and `rowHeight` tall: happy-dom lays
 *  nothing out, computes no overflow and clamps no scroll, so what `whatScrolls` reads to find
 *  the box, the rectangles `placeInView` measures, and how far the box may scroll are all
 *  stated here. The box clamps as a browser does, which is what a row written past its end
 *  reads back. */
function listOf(
  rowTop: number,
  rowHeight: number
): { box: HTMLElement; content: number; row: HTMLElement } {
  const content = 4_000;
  let scrolled = 0;
  const box = document.createElement("div");
  box.style.overflowY = "auto";
  Object.defineProperty(box, "clientHeight", { configurable: true, get: () => LIST_HEIGHT });
  Object.defineProperty(box, "scrollHeight", { configurable: true, get: () => content });
  Object.defineProperty(box, "scrollTop", {
    configurable: true,
    get: () => scrolled,
    set: (next: number) => {
      scrolled = Math.max(0, Math.min(next, content - LIST_HEIGHT));
    },
  });
  box.getBoundingClientRect = () =>
    ({ bottom: LIST_TOP + LIST_HEIGHT, height: LIST_HEIGHT, top: LIST_TOP }) as DOMRect;
  const row = document.createElement("div");
  row.getBoundingClientRect = () =>
    ({
      bottom: LIST_TOP + rowTop + rowHeight - scrolled,
      height: rowHeight,
      top: LIST_TOP + rowTop - scrolled,
    }) as DOMRect;
  box.append(row);
  document.body.append(box);
  return { box, content, row };
}

test("a row below the fold is brought to the bottom edge, and the page says it moved it", () => {
  const { box, row } = listOf(500, 40);

  try {
    // `nearest`, the browser's own rule for a highlighted row the arrows have reached: the row
    // is below the box, so its bottom edge comes to the box's bottom edge and no further.
    placeInView(row, { block: "nearest" });

    expect(box.scrollTop).toBe(240);
    expect(row.getBoundingClientRect().bottom).toBe(LIST_TOP + LIST_HEIGHT);
    // Which is the whole point of the wrapper: the stop rule that tells the page's own move
    // from the reader's reads this (`thePageLeftItThere`, `refocus-when-settled.ts`), and the
    // browser's own `scrollIntoView` leaves it saying nothing.
    expect(thePageLeftItThere(box)).toBe(true);
  } finally {
    box.remove();
  }
});

test("a row above the fold is brought to the top edge", () => {
  const { box, row } = listOf(500, 40);

  try {
    box.scrollTop = 600;

    placeInView(row, { block: "nearest" });

    expect(box.scrollTop).toBe(500);
    expect(row.getBoundingClientRect().top).toBe(LIST_TOP);
  } finally {
    box.remove();
  }
});

test("a row already in view is left where it is, and nothing is recorded", () => {
  const { box, row } = listOf(500, 40);

  try {
    box.scrollTop = 450;

    placeInView(row, { block: "nearest" });

    expect(box.scrollTop).toBe(450);
    // The reader put it here, so the page must not claim it: a box the page is standing by is
    // one the stop rule would go on watching through a move the reader made next.
    expect(thePageLeftItThere(box)).toBe(false);
  } finally {
    box.remove();
  }
});

test("a row taller than the box is brought to the top edge rather than its own end", () => {
  const { box, row } = listOf(500, 500);

  try {
    // The browser's `nearest` aligns the far edge of a row that is off the far edge - except
    // where the row is taller than the box, when bringing its end up would carry its first
    // line out of sight.
    placeInView(row, { block: "nearest" });

    expect(box.scrollTop).toBe(500);
    expect(row.getBoundingClientRect().top).toBe(LIST_TOP);
  } finally {
    box.remove();
  }
});

test("a row taller than the box that starts above it is brought to its own end", () => {
  const { box, row } = listOf(300, 500);

  try {
    // The other half of that rule, and the browser's own (CSSOM View, "scroll a target into
    // view": edge A outside and the element taller aligns edge B). The row starts above the
    // box and ends inside it, so bringing its top down to the box's top would carry the end
    // the reader is reading out of sight below; its own end comes to the box's end instead.
    box.scrollTop = 600;

    placeInView(row, { block: "nearest" });

    expect(box.scrollTop).toBe(500);
    expect(row.getBoundingClientRect().bottom).toBe(LIST_TOP + LIST_HEIGHT);

    // And a row whose both edges are outside the box covers it: the reader is inside the row
    // already, and neither edge is brought anywhere.
    box.scrollTop = 450;

    placeInView(row, { block: "nearest" });

    expect(box.scrollTop).toBe(450);
  } finally {
    box.remove();
  }
});

test("a card asked for the middle of the box lands in the middle of it", () => {
  const { box, row } = listOf(500, 40);

  try {
    placeInView(row, { block: "center" });

    const card = row.getBoundingClientRect();
    expect((card.top + card.bottom) / 2).toBe(LIST_TOP + LIST_HEIGHT / 2);
    expect(thePageLeftItThere(box)).toBe(true);
  } finally {
    box.remove();
  }
});

test("a message asked for the start of the box lands on its top edge", () => {
  const { box, row } = listOf(500, 40);

  try {
    placeInView(row, { block: "start" });

    expect(row.getBoundingClientRect().top).toBe(LIST_TOP);
    expect(thePageLeftItThere(box)).toBe(true);
  } finally {
    box.remove();
  }
});

/** How thick the next row's scroller draws its top border: the slash list of the agent thread
 *  and the palette's dialog each carry one (`features/agent-view/AgentThread.tsx`,
 *  `features/search/SearchPalette.tsx`). */
const LIST_BORDER = 10;

/** The same list, drawn with a border around it. The border box is what
 *  `getBoundingClientRect` answers and the padding box is what a scroll lands content in, so
 *  the two differ by `clientTop` - which happy-dom lays out as 0 and is stated here, as every
 *  other rectangle in this file is. */
function borderedListOf(rowTop: number, rowHeight: number): { box: HTMLElement; row: HTMLElement } {
  const content = 4_000;
  let scrolled = 0;
  const box = document.createElement("div");
  box.style.overflowY = "auto";
  Object.defineProperty(box, "clientHeight", { configurable: true, get: () => LIST_HEIGHT });
  Object.defineProperty(box, "clientTop", { configurable: true, get: () => LIST_BORDER });
  Object.defineProperty(box, "scrollHeight", { configurable: true, get: () => content });
  Object.defineProperty(box, "scrollTop", {
    configurable: true,
    get: () => scrolled,
    set: (next: number) => {
      scrolled = Math.max(0, Math.min(next, content - LIST_HEIGHT));
    },
  });
  // The border box: the padding box starts `LIST_BORDER` under its top and is `LIST_HEIGHT`
  // tall, so the border box stands `2 * LIST_BORDER` taller than the port.
  box.getBoundingClientRect = () =>
    ({
      bottom: LIST_TOP + LIST_BORDER * 2 + LIST_HEIGHT,
      height: LIST_BORDER * 2 + LIST_HEIGHT,
      top: LIST_TOP,
    }) as DOMRect;
  const row = document.createElement("div");
  row.getBoundingClientRect = () =>
    ({
      bottom: LIST_TOP + LIST_BORDER + rowTop + rowHeight - scrolled,
      height: rowHeight,
      top: LIST_TOP + LIST_BORDER + rowTop - scrolled,
    }) as DOMRect;
  box.append(row);
  document.body.append(box);
  return { box, row };
}

test("a row is placed in the port a bordered scroller shows, not in its border box", () => {
  for (const [block, lands] of [
    ["start", 500],
    ["end", 500 + 40 - LIST_HEIGHT],
    ["center", 500 + 20 - LIST_HEIGHT / 2],
  ] as const) {
    const { box, row } = borderedListOf(500, 40);

    try {
      // What the browser aligns is the scrollport - the padding box - and a border read as
      // part of it places every row one border-width off (`clientTop`, which `scrollportTop`
      // adds to the border box's own top).
      placeInView(row, { block });

      expect({ block, lands: box.scrollTop }).toEqual({ block, lands });
    } finally {
      box.remove();
    }
  }
});

/** Where the clipping dialog of the next row stands, how much of its own column it shows, and
 *  how far down that column the list inside it is drawn. Its column is that list and what
 *  stands above it, so what the dialog can scroll is what the list hangs past it by. */
const DIALOG_HEIGHT = 200;
const LIST_IN_DIALOG = 220;
const DIALOG_CONTENT = LIST_IN_DIALOG + LIST_HEIGHT;

/** The search palette's shape at a short window: a dialog that clips its own column
 *  (`overflow: hidden`, a box the reader cannot drag and the page can still scroll) with the
 *  list that scrolls inside it, drawn so far down that column that the list's own port starts
 *  below what the dialog shows. Both boxes are stated, as `listOf` states its one: happy-dom
 *  lays nothing out and clamps no scroll. */
function clippedListOf(
  rowTop: number,
  rowHeight: number
): { dialog: HTMLElement; list: HTMLElement; row: HTMLElement } {
  const content = 4_000;
  let dialogScrolled = 0;
  let listScrolled = 0;
  const dialog = document.createElement("div");
  dialog.style.overflowY = "hidden";
  Object.defineProperty(dialog, "clientHeight", {
    configurable: true,
    get: () => DIALOG_HEIGHT,
  });
  Object.defineProperty(dialog, "scrollHeight", {
    configurable: true,
    get: () => DIALOG_CONTENT,
  });
  Object.defineProperty(dialog, "scrollTop", {
    configurable: true,
    get: () => dialogScrolled,
    set: (next: number) => {
      dialogScrolled = Math.max(0, Math.min(next, DIALOG_CONTENT - DIALOG_HEIGHT));
    },
  });
  dialog.getBoundingClientRect = () =>
    ({ bottom: DIALOG_HEIGHT, height: DIALOG_HEIGHT, top: 0 }) as DOMRect;
  const list = document.createElement("div");
  list.style.overflowY = "auto";
  Object.defineProperty(list, "clientHeight", { configurable: true, get: () => LIST_HEIGHT });
  Object.defineProperty(list, "scrollHeight", { configurable: true, get: () => content });
  Object.defineProperty(list, "scrollTop", {
    configurable: true,
    get: () => listScrolled,
    set: (next: number) => {
      listScrolled = Math.max(0, Math.min(next, content - LIST_HEIGHT));
    },
  });
  const listTop = () => LIST_IN_DIALOG - dialogScrolled;
  list.getBoundingClientRect = () =>
    ({ bottom: listTop() + LIST_HEIGHT, height: LIST_HEIGHT, top: listTop() }) as DOMRect;
  const row = document.createElement("div");
  row.getBoundingClientRect = () =>
    ({
      bottom: listTop() + rowTop + rowHeight - listScrolled,
      height: rowHeight,
      top: listTop() + rowTop - listScrolled,
    }) as DOMRect;
  list.append(row);
  dialog.append(list);
  document.body.append(dialog);
  return { dialog, list, row };
}

test("a row in a list the dialog around it clips is placed by moving both boxes", () => {
  const { dialog, list, row } = clippedListOf(500, 40);

  try {
    // The search palette at a short window: the row is below its own list's port, and that port
    // is below what the dialog shows. Bringing the row to the list's own bottom edge leaves it
    // where nobody can see it, so the dialog is scrolled as well - which is what the browser's
    // own call does, walking every box that scrolls the element rather than the nearest one
    // (`e2e/keyboard-palette.stub.e2e.ts`, the short-window row).
    placeInView(row, { block: "nearest" });

    expect(list.scrollTop).toBe(500 + 40 - LIST_HEIGHT);
    expect(dialog.scrollTop).toBe(DIALOG_CONTENT - DIALOG_HEIGHT);
    // Which is the row inside the part of the dialog that is drawn, at its far edge.
    expect(row.getBoundingClientRect().bottom).toBe(DIALOG_HEIGHT);
    expect(thePageLeftItThere(list)).toBe(true);
    expect(thePageLeftItThere(dialog)).toBe(true);
  } finally {
    dialog.remove();
  }
});

test("a reader who scrolls after a placement leaves the box standing somewhere else", () => {
  const { box, row } = listOf(500, 40);

  try {
    placeInView(row, { block: "nearest" });
    expect(thePageLeftItThere(box)).toBe(true);

    // A scrollbar drag, a find-in-page jump, an assistive tool: the box stands where none of
    // this module's calls left it, and the landing correction watching it stops.
    box.scrollTop = 900;

    expect(thePageLeftItThere(box)).toBe(false);
  } finally {
    box.remove();
  }
});

test("a list put back at its own start says the page put it there", () => {
  const { box, row } = listOf(500, 40);

  try {
    placeInView(row, { block: "nearest" });

    putTheBoxAt(box, 0);

    expect(box.scrollTop).toBe(0);
    expect(thePageLeftItThere(box)).toBe(true);
  } finally {
    box.remove();
  }
});

test("a transcript written to its end is recorded where the box clamped it", () => {
  const { box, content } = listOf(500, 40);

  try {
    // How the live view asks for its own end: a write past the end of the box, which the
    // browser clamps. The record is taken after the write, so it is the place the box clamped
    // the write to rather than the number that was asked for.
    putTheBoxAt(box, content);

    expect(box.scrollTop).toBe(content - LIST_HEIGHT);
    expect(thePageLeftItThere(box)).toBe(true);
  } finally {
    box.remove();
  }
});

test("a list moved across alone says the page left it there", () => {
  const { box } = listOf(500, 40);

  try {
    // A landing that brings a control the list's side cuts into view: the box moves across and
    // not down, which is the page's own move all the same, so the box the page has never moved
    // before says the page left it where it stands.
    moveTheBox(box, 0, 8);

    expect(box.scrollLeft).toBe(8);
    expect(thePageLeftItThere(box)).toBe(true);
  } finally {
    box.remove();
  }
});

test("a card the page itself scrolls is placed by moving the page, which says it moved", () => {
  const page = pageOf(1, 0);
  const card = document.createElement("div");
  card.getBoundingClientRect = () =>
    ({ bottom: 1_050 - page.scrollY(), height: 50, top: 1_000 - page.scrollY() }) as DOMRect;
  document.body.append(card);

  try {
    // A comment a link names on an issue page: no column carries it, so the box is the page
    // itself and what the document element shows is the port.
    placeInView(card, { block: "nearest" });

    expect(page.scrollY()).toBe(1_050 - thePagePort.height);
    expect(thePageLeftItThere(null)).toBe(true);
  } finally {
    card.remove();
  }
});

test("the page's port is what its document element shows, not the window a scrollbar crosses", () => {
  const page = pageOf(1, 0);
  // A page with a horizontal scrollbar: the bar stands inside the window and under the
  // document element, so `window.innerHeight` counts it and `documentElement.clientHeight`,
  // which is what the browser places against, does not.
  thePagePort.height = window.innerHeight - 15;
  const card = document.createElement("div");
  card.getBoundingClientRect = () =>
    ({ bottom: 1_050 - page.scrollY(), height: 50, top: 1_000 - page.scrollY() }) as DOMRect;
  document.body.append(card);

  try {
    placeInView(card, { block: "nearest" });

    // The card's end on the last line the page shows, rather than 15 px under it, behind the
    // scrollbar.
    expect(page.scrollY()).toBe(1_050 - (window.innerHeight - 15));
  } finally {
    card.remove();
  }
});

/** Where the next row's fixed list stands: a box the page's own scroll does not move, holding
 *  a list that ends on the window's last line - the search palette's shape
 *  (`fixed inset-x-0 top-12 bottom-0`, `features/search/SearchPalette.tsx`). */
const FIXED_LIST_TOP = window.innerHeight - LIST_HEIGHT;

/** How much of the page's own bottom a scroll may not land content in, below 1280px
 *  (`html { scroll-padding-bottom: 5rem }`, `web/src/styles.css`), which holds the fixed review
 *  sheet's height clear of whatever the page scrolls to. */
const PAGE_SCROLL_PADDING = 80;

test("a row in a list a fixed box carries is placed without scrolling the page behind it", () => {
  const page = pageOf(1, 0);
  document.documentElement.style.scrollPaddingBottom = `${PAGE_SCROLL_PADDING}px`;
  let scrolled = 0;
  const fixed = document.createElement("div");
  fixed.style.position = "fixed";
  const list = document.createElement("div");
  list.style.overflowY = "auto";
  Object.defineProperty(list, "clientHeight", { configurable: true, get: () => LIST_HEIGHT });
  Object.defineProperty(list, "scrollHeight", { configurable: true, get: () => 4_000 });
  Object.defineProperty(list, "scrollTop", {
    configurable: true,
    get: () => scrolled,
    set: (next: number) => {
      scrolled = Math.max(0, Math.min(next, 4_000 - LIST_HEIGHT));
    },
  });
  // A fixed box stands where the window puts it, whatever the page is scrolled to, and so does
  // everything in it: that is why the page's own scroll cannot place a row of this list.
  list.getBoundingClientRect = () =>
    ({
      bottom: FIXED_LIST_TOP + LIST_HEIGHT,
      height: LIST_HEIGHT,
      top: FIXED_LIST_TOP,
    }) as DOMRect;
  const row = document.createElement("div");
  row.getBoundingClientRect = () =>
    ({
      bottom: FIXED_LIST_TOP + 500 + 40 - scrolled,
      height: 40,
      top: FIXED_LIST_TOP + 500 - scrolled,
    }) as DOMRect;
  list.append(row);
  fixed.append(list);
  document.body.append(fixed);
  page.scrollTo(1_000);

  try {
    // The palette's highlighted row, arrowed down to the foot of its list: the list brings it
    // to its own bottom edge, which is the window's last line and so inside the page's bottom
    // `scroll-padding`. The page's own delta for it is not zero - and the page is not a box
    // that scrolls this row at all, since no scroll of the page moves a fixed box. Scrolling
    // the page would leave the row exactly where it stands and ask for the same move again,
    // on every arrow press and every `ResizeObserver` call the palette makes.
    placeInView(row, { block: "nearest" });

    expect(list.scrollTop).toBe(500 + 40 - LIST_HEIGHT);
    expect(row.getBoundingClientRect().bottom).toBe(FIXED_LIST_TOP + LIST_HEIGHT);
    expect(page.scrollY()).toBe(1_000);
    expect(thePageLeftItThere(null)).toBe(false);
  } finally {
    document.documentElement.style.scrollPaddingBottom = "";
    fixed.remove();
  }
});

test("an element with no box of its own is left where it is, as the browser leaves it", () => {
  const placed = (["none", "contents"] as const).map((display) => {
    const { box, row } = listOf(500, 40);

    try {
      box.scrollTop = 500;
      // A browser draws no box for an element that is `display: none` or `display: contents`,
      // so it reports no client rects and a bounding rect of zeros - which happy-dom, laying
      // nothing out, is told here. Its `scrollIntoView` stops there (CSSOM View,
      // `scrollIntoView()`: an element with no associated box is left alone); measured as the
      // all-zero box, the row would be brought to the list's end from above it, 400 px off.
      row.style.display = display;
      row.getClientRects = () => [] as unknown as DOMRectList;
      row.getBoundingClientRect = () => ({ bottom: 0, height: 0, top: 0 }) as DOMRect;

      placeInView(row, { block: "end" });

      return { display, recorded: thePageLeftItThere(box), scrollTop: box.scrollTop };
    } finally {
      box.remove();
    }
  });

  expect(placed).toEqual([
    { display: "none", recorded: false, scrollTop: 500 },
    { display: "contents", recorded: false, scrollTop: 500 },
  ]);
});

// The two places `placeInView` is known to answer otherwise than the browser, each named in its
// docstring: both turn on which ancestor is an element's containing block, which the DOM does
// not report. These rows hold the module to what that docstring says it does.
test("a named difference: an out-of-flow row whose containing block is outside its list scrolls the list", () => {
  const { box, row } = listOf(500, 40);

  try {
    // An absolutely placed row whose containing block is the page rather than the list: the
    // list does not carry it, so its rectangle stays where it is whatever the list is scrolled
    // to, and the browser's own call leaves the list at 0. The walk here goes up the element's
    // parents, which the list is one of, and moves it by what the row's end hangs past it.
    row.style.position = "absolute";
    row.getBoundingClientRect = () => ({ bottom: 640, height: 40, top: 600 }) as DOMRect;

    placeInView(row, { block: "nearest" });

    expect(box.scrollTop).toBe(640 - (LIST_TOP + LIST_HEIGHT));
  } finally {
    box.remove();
  }
});

test("a named difference: a fixed card under a transformed ancestor does not scroll the page", () => {
  const page = pageOf(1, 0);
  // A transform makes its element the containing block of a fixed box inside it, so that box
  // scrolls with the page and the browser's own call scrolls the page to bring it in. The walk
  // here reads a fixed box as one the window holds still, and leaves the page where it is.
  const transformed = document.createElement("div");
  transformed.style.transform = "translateY(0)";
  const card = document.createElement("div");
  card.style.position = "fixed";
  card.getBoundingClientRect = () =>
    ({ bottom: 1_050 - page.scrollY(), height: 50, top: 1_000 - page.scrollY() }) as DOMRect;
  transformed.append(card);
  document.body.append(transformed);

  try {
    placeInView(card, { block: "nearest" });

    expect(page.scrollY()).toBe(0);
  } finally {
    transformed.remove();
  }
});
