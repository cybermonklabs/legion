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

for (const [where, blocks] of [
  ["inside it", 40],
  ["below it", 10],
] as const) {
  test(`a body that grows above a reader ${where} by parts of a pixel, batch after batch, keeps their words on a page that scrolls by whole ones`, () => {
    const page = pageOf(blocks, 0);
    page.landOnWholePixels();
    page.scrollTo(1_250);
    const release = keepTheReadersPlace(page.drawn);
    try {
      for (let batch = 0; batch < 8; batch += 1) {
        page.grow(3, 10.625);
        page.resized();
        hear(new Event("scroll"));
      }

      expect(page.scrollY()).toBe(1_335);
    } finally {
      release();
    }
  });
}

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
    page.scrollTo(2_500);
    page.grow(3, 332);
    page.resized();

    expect(page.scrollY()).toBe(2_832);
  } finally {
    release();
  }
});

test("a tab chord that hides the document under the reader scrolls nothing", () => {
  const page = pageOf(40, 0);
  page.scrollTo(1_040);
  const release = keepTheReadersPlace(page.drawn);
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

test("a document shown again after the reader read another tab leaves the page where it stood", () => {
  const page = pageOf(40, 0);
  page.scrollTo(1_040);
  const release = keepTheReadersPlace(page.drawn);
  try {
    page.hide(true);
    page.resized();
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

test("a card landing above the reader in a reading column leaves their words where they were", () => {
  const column = columnOf(40, 0);
  column.scrollTo(1_250);
  const release = keepTheReadersPlace(column.drawn);
  try {
    column.grow(3, 332);
    column.resized();

    expect(column.scrollTop()).toBe(1_582);
  } finally {
    release();
  }
});

test("where the reader is is read down the reading column, not down the window", () => {
  const column = columnOf(40, 0);
  column.scrollTo(1_250);
  const box = whatScrolls(column.drawn);

  expect(box).toBe(column.drawn.parentElement);
  expect(whereTheReaderIs(box)).toBe(1_250);
  expect(scrollportTop(box)).toBe(COLUMN_TOP);
  expect(scrollportHeight(box)).toBe(COLUMN_HEIGHT);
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

const LIST_TOP = 100;
const LIST_HEIGHT = 300;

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
    placeInView(row, { block: "nearest" });

    expect(box.scrollTop).toBe(240);
    expect(row.getBoundingClientRect().bottom).toBe(LIST_TOP + LIST_HEIGHT);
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
    expect(thePageLeftItThere(box)).toBe(false);
  } finally {
    box.remove();
  }
});

test("a row taller than the box is brought to the top edge rather than its own end", () => {
  const { box, row } = listOf(500, 500);

  try {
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
    box.scrollTop = 600;

    placeInView(row, { block: "nearest" });

    expect(box.scrollTop).toBe(500);
    expect(row.getBoundingClientRect().bottom).toBe(LIST_TOP + LIST_HEIGHT);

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

const LIST_BORDER = 10;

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
      placeInView(row, { block });

      expect({ block, lands: box.scrollTop }).toEqual({ block, lands });
    } finally {
      box.remove();
    }
  }
});

const DIALOG_HEIGHT = 200;
const LIST_IN_DIALOG = 220;
const DIALOG_CONTENT = LIST_IN_DIALOG + LIST_HEIGHT;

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
    placeInView(row, { block: "nearest" });

    expect(list.scrollTop).toBe(500 + 40 - LIST_HEIGHT);
    expect(dialog.scrollTop).toBe(DIALOG_CONTENT - DIALOG_HEIGHT);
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
    placeInView(card, { block: "nearest" });

    expect(page.scrollY()).toBe(1_050 - thePagePort.height);
    expect(thePageLeftItThere(null)).toBe(true);
  } finally {
    card.remove();
  }
});

test("the page's port is what its document element shows, not the window a scrollbar crosses", () => {
  const page = pageOf(1, 0);
  thePagePort.height = window.innerHeight - 15;
  const card = document.createElement("div");
  card.getBoundingClientRect = () =>
    ({ bottom: 1_050 - page.scrollY(), height: 50, top: 1_000 - page.scrollY() }) as DOMRect;
  document.body.append(card);

  try {
    placeInView(card, { block: "nearest" });

    expect(page.scrollY()).toBe(1_050 - (window.innerHeight - 15));
  } finally {
    card.remove();
  }
});

const FIXED_LIST_TOP = window.innerHeight - LIST_HEIGHT;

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

test("a named difference: an out-of-flow row whose containing block is outside its list scrolls the list", () => {
  const { box, row } = listOf(500, 40);

  try {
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
