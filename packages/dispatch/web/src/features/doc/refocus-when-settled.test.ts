import { afterAll, afterEach, beforeAll, beforeEach, expect, jest, test } from "bun:test";
import { turn } from "@legion/test-fixtures/fake-clock";
import { jump, realClock } from "../../__tests__/fake-clock";
import { nextFrame } from "../../__tests__/frames";
import {
  bindTheIssuePagesKeys,
  eventOf,
  holdThePagePortForEachRow,
  type ReadersStep,
  THE_READERS_CASES,
} from "../../__tests__/readers-place-harness";
import { installResizeObserver, type ResizeControl } from "../../__tests__/scroll-box";
import { appKeymap } from "../shell/keymap";
import { moveTheScroll, placeInView, putTheBoxAt } from "./readers-place";
import { theReaderIsScrolling, watchTheReadersScroll } from "./readers-scroll";
import { refocusWhenSettled } from "./refocus-when-settled";
import { scrollElementToTop } from "./scroll-block";

let sizes: ResizeControl;
let restoreScroll: (() => void) | undefined;
let restorePageHeight: (() => void) | undefined;

holdThePagePortForEachRow();

beforeEach(() => {
  jest.useFakeTimers();
  sizes = installResizeObserver();
});

afterEach(() => {
  sizes.restore();
  restoreScroll?.();
  restoreScroll = undefined;
  restorePageHeight?.();
  restorePageHeight = undefined;
  document.getSelection()?.removeAllRanges();
  realClock();
});

function drawnRoot(): {
  element: HTMLElement;
  grow(by: number): void;
  growAbove(by: number): void;
} {
  let height = 100;
  let inThePage = 0;
  const element = document.createElement("div");
  element.getBoundingClientRect = () => ({ height, top: inThePage - window.scrollY }) as DOMRect;
  return {
    element,
    grow(by: number) {
      height += by;
      sizes.resize();
    },
    growAbove(by: number) {
      inThePage += by;
    },
  };
}

async function finishCorrectionScroll(): Promise<void> {
  await jump(400);
}

function toldTheListeners(): Promise<void> {
  return turn().then(() => {
    window.dispatchEvent(new Event("scroll"));
  });
}

interface ThePage {
  to(top: number): Promise<void>;
}

function pageScroll(): ThePage {
  let top = 0;
  const scrollY = Object.getOwnPropertyDescriptor(window, "scrollY");
  const scrollBy = window.scrollBy;
  Object.defineProperty(window, "scrollY", { configurable: true, get: () => top });
  window.scrollBy = ((_x: number, y: number) => {
    top += y;
    void toldTheListeners();
  }) as never;
  restoreScroll = () => {
    if (scrollY !== undefined) Object.defineProperty(window, "scrollY", scrollY);
    window.scrollBy = scrollBy;
  };
  return {
    to(next: number) {
      top = next;
      return toldTheListeners();
    },
  };
}

function readingColumn(): {
  column: HTMLElement;
  drawn: { element: HTMLElement; grow(by: number): void };
  heading: HTMLElement;
} {
  let scrolled = 0;
  let height = 100;
  const column = document.createElement("div");
  column.style.overflowY = "auto";
  Object.defineProperty(column, "scrollHeight", { configurable: true, get: () => 4_000 });
  Object.defineProperty(column, "clientHeight", { configurable: true, get: () => 400 });
  Object.defineProperty(column, "scrollTop", {
    configurable: true,
    get: () => scrolled,
    set: (next: number) => {
      scrolled = next;
      void toldTheListeners();
    },
  });
  column.getBoundingClientRect = () => ({ height: 400, top: 0 }) as DOMRect;
  const element = document.createElement("div");
  element.getBoundingClientRect = () => ({ height, top: -scrolled }) as DOMRect;
  const heading = document.createElement("section");
  heading.getBoundingClientRect = () => ({ top: HEADING_BELOW_PX - scrolled }) as DOMRect;
  element.append(heading);
  column.append(element);
  document.body.append(column);
  return {
    column,
    drawn: {
      element,
      grow(by: number) {
        height += by;
        sizes.resize();
      },
    },
    heading,
  };
}

const HEADING_BELOW_PX = 300;

test("a document that grows under the target focuses it again, once", async () => {
  const drawn = drawnRoot();
  let focused = 0;
  const stop = refocusWhenSettled(() => (focused += 1), drawn.element);

  try {
    drawn.grow(300);
    drawn.grow(500);
    await nextFrame();
    expect(focused).toBe(1);
    await nextFrame();
    expect(focused).toBe(1);
  } finally {
    stop();
  }
});

test("a document that keeps its height leaves the target where the focus put it", async () => {
  const drawn = drawnRoot();
  let focused = 0;
  const stop = refocusWhenSettled(() => (focused += 1), drawn.element);

  try {
    drawn.grow(0);
    await nextFrame();
    expect(focused).toBe(0);
  } finally {
    stop();
  }
});

test("a reader who moved on after the document grew is not pulled back", async () => {
  const drawn = drawnRoot();
  let focused = 0;
  const stop = refocusWhenSettled(() => (focused += 1), drawn.element);

  try {
    drawn.grow(300);
    window.dispatchEvent(new Event("wheel"));
    await nextFrame();
    expect(focused).toBe(0);
  } finally {
    stop();
  }
});

test("a dropped re-run never runs, however the document grows after it", async () => {
  const drawn = drawnRoot();
  let focused = 0;
  refocusWhenSettled(() => (focused += 1), drawn.element)();

  drawn.grow(300);
  await nextFrame();
  expect(focused).toBe(0);
});

test("a caller with no drawn root and no diagram waiting arms nothing", async () => {
  let focused = 0;
  const stop = refocusWhenSettled(() => (focused += 1));

  try {
    expect(sizes.live()).toBe(0);
    await nextFrame();
    expect(focused).toBe(0);
  } finally {
    stop();
  }
});

/** A page 2,000 px tall in a window 720 px tall, which content drawn below the document lengthens
 *  without moving anything above it: happy-dom lays nothing out, so the page is as tall as the
 *  row says, and the body the content is drawn in is resized when the row says it was. The page
 *  stands where the row scrolls it (`pageScroll`). */
function pageHeight(): { lengthen(by: number): void } {
  let height = 2_000;
  const root = document.documentElement;
  Object.defineProperty(root, "scrollHeight", { configurable: true, get: () => height });
  Object.defineProperty(root, "clientHeight", { configurable: true, get: () => 720 });
  restorePageHeight = () => {
    Reflect.deleteProperty(root, "scrollHeight");
    Reflect.deleteProperty(root, "clientHeight");
  };
  return {
    lengthen(by: number) {
      height += by;
      sizes.resize(document.body);
    },
  };
}

test("content drawn below the document that lengthens the page at its end focuses the target again, once", async () => {
  const scroll = pageScroll();
  const page = pageHeight();
  // The target is the document's last line, so the focus stopped at the page's end.
  await scroll.to(1_280);
  const drawn = drawnRoot();
  let focused = 0;
  const stop = refocusWhenSettled(() => (focused += 1), drawn.element);

  try {
    // The line drawn under the document lets the page go 70 px further and moves nothing above
    // it.
    page.lengthen(70);
    await nextFrame();
    expect(focused).toBe(1);
    await nextFrame();
    expect(focused).toBe(1);
  } finally {
    stop();
  }
});

test("a page lengthened below a focus that stopped short of its end leaves the target where the focus put it", async () => {
  const scroll = pageScroll();
  const page = pageHeight();
  await scroll.to(500);
  const drawn = drawnRoot();
  let focused = 0;
  const stop = refocusWhenSettled(() => (focused += 1), drawn.element);

  try {
    page.lengthen(70);
    await nextFrame();
    expect(focused).toBe(0);
  } finally {
    stop();
  }
});

test("a resize below the document that keeps the page's height leaves the target where the focus put it", async () => {
  const scroll = pageScroll();
  const page = pageHeight();
  await scroll.to(1_280);
  const drawn = drawnRoot();
  let focused = 0;
  const stop = refocusWhenSettled(() => (focused += 1), drawn.element);

  try {
    page.lengthen(0);
    await nextFrame();
    expect(focused).toBe(0);
  } finally {
    stop();
  }
});

test("content drawn below the document in its reading column, at the column's end, focuses the target again", async () => {
  let height = 1_000;
  const column = document.createElement("div");
  column.style.overflowY = "auto";
  Object.defineProperty(column, "scrollHeight", { configurable: true, get: () => height });
  Object.defineProperty(column, "clientHeight", { configurable: true, get: () => 400 });
  Object.defineProperty(column, "scrollTop", { configurable: true, get: () => 600 });
  const drawn = document.createElement("div");
  drawn.getBoundingClientRect = () => ({ height: 900, top: -600 }) as DOMRect;
  const below = document.createElement("section");
  column.append(drawn, below);
  document.body.append(column);
  let focused = 0;
  const stop = refocusWhenSettled(() => (focused += 1), drawn);

  try {
    height += 70;
    sizes.resize(below);
    await nextFrame();
    expect(focused).toBe(1);
  } finally {
    stop();
    column.remove();
  }
});

test("a scroll the watch did not make ends it", async () => {
  const page = pageScroll();
  const drawn = drawnRoot();
  let focused = 0;
  const stop = refocusWhenSettled(() => (focused += 1), drawn.element);

  try {
    await finishCorrectionScroll();
    await page.to(900);
    drawn.grow(300);
    await nextFrame();
    expect(focused).toBe(0);
  } finally {
    stop();
  }
});

test("the frames of a scroll the watch did make leave it watching", async () => {
  const page = pageScroll();
  const drawn = drawnRoot();
  let focused = 0;
  const stop = refocusWhenSettled(() => (focused += 1), drawn.element);

  try {
    for (const top of [120, 480, 900]) await page.to(top);
    drawn.grow(300);
    await nextFrame();
    expect(focused).toBe(1);
  } finally {
    stop();
  }
});

test("a reader selecting words in the document ends it", async () => {
  const drawn = drawnRoot();
  drawn.element.append(document.createTextNode("Paragraph 2: surrounding context"));
  document.body.append(drawn.element);
  let focused = 0;
  const stop = refocusWhenSettled(() => (focused += 1), drawn.element);

  try {
    document.getSelection()?.selectAllChildren(drawn.element);
    drawn.grow(300);
    await nextFrame();
    expect(focused).toBe(0);
  } finally {
    stop();
    drawn.element.remove();
  }
});

test("the caret the page put in the document before the watch began leaves it watching", async () => {
  const drawn = drawnRoot();
  const words = document.createTextNode("Paragraph 2: surrounding context");
  drawn.element.append(words);
  document.body.append(drawn.element);
  document.getSelection()?.setBaseAndExtent(words, 12, words, 12);
  let focused = 0;
  const stop = refocusWhenSettled(() => (focused += 1), drawn.element);

  try {
    await turn();
    document.dispatchEvent(new Event("selectionchange"));
    drawn.grow(300);
    await nextFrame();
    expect(focused).toBe(1);
  } finally {
    stop();
    drawn.element.remove();
  }
});

test("a letter typed after the page put its caret moves that caret in its own text, which ends the watch", async () => {
  const drawn = drawnRoot();
  const words = document.createTextNode("Paragraph 2: surrounding context");
  drawn.element.append(words);
  document.body.append(drawn.element);
  document.getSelection()?.setBaseAndExtent(words, 12, words, 12);
  let focused = 0;
  const stop = refocusWhenSettled(() => (focused += 1), drawn.element);

  try {
    await turn();
    document.dispatchEvent(new Event("selectionchange"));
    drawn.element.dispatchEvent(new KeyboardEvent("keydown", { bubbles: true, key: "a" }));
    document.getSelection()?.setBaseAndExtent(words, 13, words, 13);
    document.dispatchEvent(new Event("selectionchange"));
    drawn.grow(300);
    await nextFrame();
    expect(focused, "the caret a typed letter moved left the landing correcting").toBe(0);
  } finally {
    stop();
    drawn.element.remove();
  }
});

test("a selection made outside the document leaves the target where the link put it", async () => {
  const drawn = drawnRoot();
  document.body.append(drawn.element);
  const elsewhere = document.createElement("p");
  elsewhere.append(document.createTextNode("A card in the margin"));
  document.body.append(elsewhere);
  let focused = 0;
  const stop = refocusWhenSettled(() => (focused += 1), drawn.element);

  try {
    document.getSelection()?.selectAllChildren(elsewhere);
    drawn.grow(300);
    await nextFrame();
    expect(focused).toBe(1);
  } finally {
    stop();
    drawn.element.remove();
    elsewhere.remove();
  }
});

test("a scroll the page's own place-keeping made leaves it watching", async () => {
  pageScroll();
  const drawn = drawnRoot();
  let focused = 0;
  const stop = refocusWhenSettled(() => (focused += 1), drawn.element);

  try {
    await finishCorrectionScroll();
    moveTheScroll(drawn.element, 900);
    await turn();
    drawn.grow(300);
    await nextFrame();
    expect(focused).toBe(1);
  } finally {
    stop();
  }
});

test("a scroll answering a growth above the document leaves it watching", async () => {
  const page = pageScroll();
  const drawn = drawnRoot();
  let focused = 0;
  const stop = refocusWhenSettled(() => (focused += 1), drawn.element);

  try {
    await finishCorrectionScroll();
    drawn.growAbove(21);
    await page.to(21);
    drawn.grow(300);
    await nextFrame();
    expect(focused).toBe(1);
  } finally {
    stop();
  }
});

test("a press held across a landing's correction leaves the landing correcting and opens no keepers' window", async () => {
  const page = pageScroll();
  const drawn = drawnRoot();
  document.body.append(drawn.element);
  const windows: boolean[] = [];
  const releaseTheKeepers = watchTheReadersScroll((scrolled) => {
    windows.push(scrolled);
  });
  let landed = 0;
  const stop = refocusWhenSettled(() => {
    landed += 1;
    void page.to(1_000 + 300 * landed);
  }, drawn.element);
  try {
    await finishCorrectionScroll();
    document.body.dispatchEvent(eventOf({ pointerType: "mouse", type: "pointerdown" }));
    drawn.grow(300);
    await nextFrame();
    await turn();
    drawn.grow(300);
    await nextFrame();
    await turn();

    expect({ landed, scrolling: theReaderIsScrolling(), windows }).toEqual({
      landed: 2,
      scrolling: false,
      windows: [],
    });
  } finally {
    document.body.dispatchEvent(new Event("pointerup", { bubbles: true }));
    stop();
    releaseTheKeepers();
    drawn.element.remove();
  }
});

test("a press held across a scroll answering a growth above the document leaves the landing correcting", async () => {
  const page = pageScroll();
  const drawn = drawnRoot();
  let landed = 0;
  const stop = refocusWhenSettled(() => (landed += 1), drawn.element);
  try {
    await finishCorrectionScroll();
    document.body.dispatchEvent(eventOf({ pointerType: "mouse", type: "pointerdown" }));
    drawn.growAbove(64);
    await page.to(64);
    drawn.grow(300);
    await nextFrame();

    expect(landed).toBe(1);
  } finally {
    document.body.dispatchEvent(new Event("pointerup", { bubbles: true }));
    stop();
  }
});

test("a press that drags the page back to where the page's own place-keeping left it before the press ends the landing", async () => {
  const page = pageScroll();
  const drawn = drawnRoot();
  moveTheScroll(drawn.element, 900);
  await turn();
  const landing = page.to(1_000);
  let focused = 0;
  const stop = refocusWhenSettled(() => (focused += 1), drawn.element);
  try {
    await landing;
    await finishCorrectionScroll();
    document.body.dispatchEvent(eventOf({ pointerType: "mouse", type: "pointerdown" }));
    await page.to(900);
    drawn.grow(300);
    await nextFrame();

    expect(focused).toBe(0);
  } finally {
    document.body.dispatchEvent(new Event("pointerup", { bubbles: true }));
    stop();
  }
});

test("a press that drags the reading column sideways ends the landing", async () => {
  const { column, drawn } = readingColumn();
  let focused = 0;
  const stop = refocusWhenSettled(() => (focused += 1), drawn.element);
  try {
    await finishCorrectionScroll();
    document.body.dispatchEvent(eventOf({ pointerType: "mouse", type: "pointerdown" }));
    column.scrollLeft = 40;
    await toldTheListeners();
    drawn.grow(300);
    await nextFrame();

    expect(focused).toBe(0);
  } finally {
    document.body.dispatchEvent(new Event("pointerup", { bubbles: true }));
    stop();
    column.remove();
  }
});

test("the reading column's own placement leaves the watch watching", async () => {
  const { column, drawn, heading } = readingColumn();
  let focused = 0;
  const stop = refocusWhenSettled(() => (focused += 1), drawn.element);

  try {
    await finishCorrectionScroll();
    scrollElementToTop(heading, column);
    expect(column.scrollTop).toBe(HEADING_BELOW_PX);
    await turn();
    drawn.grow(300);
    await nextFrame();
    expect(focused).toBe(1);
  } finally {
    stop();
    column.remove();
  }
});

test("a block the page placed in view leaves the watch watching", async () => {
  const { column, drawn, heading } = readingColumn();
  let focused = 0;
  const stop = refocusWhenSettled(() => (focused += 1), drawn.element);

  try {
    await finishCorrectionScroll();
    placeInView(heading, { block: "start" });
    expect(column.scrollTop).toBe(HEADING_BELOW_PX);
    await turn();
    drawn.grow(300);
    await nextFrame();
    expect(focused).toBe(1);
  } finally {
    stop();
    column.remove();
  }
});

test("a box the page put at a place of its own leaves the watch watching", async () => {
  const { column, drawn } = readingColumn();
  let focused = 0;
  const stop = refocusWhenSettled(() => (focused += 1), drawn.element);

  try {
    await finishCorrectionScroll();
    putTheBoxAt(column, HEADING_BELOW_PX);
    expect(column.scrollTop).toBe(HEADING_BELOW_PX);
    await turn();
    drawn.grow(300);
    await nextFrame();
    expect(focused).toBe(1);
  } finally {
    stop();
    column.remove();
  }
});

test("a reader scrolling the reading column ends the watch", async () => {
  const { column, drawn } = readingColumn();
  let focused = 0;
  const stop = refocusWhenSettled(() => (focused += 1), drawn.element);

  try {
    await finishCorrectionScroll();
    column.scrollTop = HEADING_BELOW_PX;
    await turn();
    drawn.grow(300);
    await nextFrame();
    expect(focused).toBe(0);
  } finally {
    stop();
    column.remove();
  }
});

type Situation = "a panel's arrival" | "a link's landing";

function pressOnThePage(key: string): void {
  const event = eventOf({ key, onThePage: true, type: "keydown" }) as KeyboardEvent;
  document.body.dispatchEvent(event);
  appKeymap.handleKeyDown(event);
}

const A_DRAG_PX = 333;

async function deliver(
  input: readonly ReadersStep[],
  editor: HTMLElement,
  page: ThePage
): Promise<void> {
  for (const step of input) {
    if (step.type === "scroll") {
      await page.to(window.scrollY + A_DRAG_PX);
    } else if (step.type === "pointerdown") {
      document.body.dispatchEvent(eventOf(step));
    } else if (step.type !== "keydown" || step.key === undefined) {
      window.dispatchEvent(eventOf(step));
    } else {
      const into = step.into?.(editor) ?? document.body;
      const placed = !into.isConnected;
      if (placed) document.body.append(into);
      const event = eventOf(step) as KeyboardEvent;
      try {
        into.dispatchEvent(event);
      } finally {
        if (placed) into.remove();
      }
      if (step.onThePage === true) appKeymap.handleKeyDown(event);
    }
  }
}

let unregister: (() => void) | undefined;
beforeAll(() => {
  unregister = bindTheIssuePagesKeys();
});
afterAll(() => unregister?.());

async function stillPutsThemBack(
  situation: Situation,
  act: (editor: HTMLElement, page: ThePage) => Promise<void>
): Promise<boolean> {
  const page = pageScroll();
  const drawn = drawnRoot();
  drawn.element.contentEditable = "true";
  document.body.append(drawn.element);
  let focused = 0;
  const stop = refocusWhenSettled(() => (focused += 1), drawn.element);
  try {
    if (situation === "a panel's arrival") {
      await finishCorrectionScroll();
      await act(drawn.element, page);
      drawn.growAbove(88);
      moveTheScroll(drawn.element, 88);
      await turn();
    } else {
      await act(drawn.element, page);
    }
    drawn.grow(300);
    await nextFrame();
    return focused > 0;
  } finally {
    stop();
    drawn.element.remove();
    restoreScroll?.();
    restoreScroll = undefined;
  }
}

const references = new Map<string, Promise<boolean>>();
function reference(situation: Situation, act: "a wheel" | "nothing"): Promise<boolean> {
  const name = `${act} in ${situation}`;
  let read = references.get(name);
  if (read === undefined) {
    read = stillPutsThemBack(situation, async () => {
      if (act === "a wheel") window.dispatchEvent(new Event("wheel"));
    });
    references.set(name, read);
  }
  return read;
}

for (const situation of ["a link's landing", "a panel's arrival"] as const) {
  test(`a wheel and no act at all leave the put-back differently during ${situation}`, async () => {
    const untouched = await reference(situation, "nothing");

    expect(await reference(situation, "a wheel")).not.toBe(untouched);
  });

  for (const row of THE_READERS_CASES) {
    const outcome = row.moves
      ? "is the reader moving on, as a wheel is"
      : "leaves the put-back as no act at all leaves it";
    test(`${row.entry}: ${row.name} during ${situation} ${outcome}`, async () => {
      const read = await stillPutsThemBack(situation, (editor, page) =>
        deliver(row.input, editor, page)
      );

      expect(read).toBe(await reference(situation, row.moves ? "a wheel" : "nothing"));
    });
  }

  test(`the focus moving out of the document: a focus moved to a control outside the document during ${situation} is the reader moving on, as a wheel is`, async () => {
    const read = await stillPutsThemBack(situation, async () => {
      const control = document.createElement("button");
      document.body.append(control);
      control.dispatchEvent(eventOf({ pointerType: "mouse", type: "pointerdown" }));
      control.focus();
      control.remove();
    });

    expect(read).toBe(await reference(situation, "a wheel"));
  });

  test(`the focus moving out of the document: a focus the page moves to a field outside the document by itself during ${situation} leaves the put-back as no act at all leaves it`, async () => {
    const read = await stillPutsThemBack(situation, async () => {
      const field = document.createElement("textarea");
      document.body.append(field);
      field.focus();
      field.remove();
    });

    expect(read).toBe(await reference(situation, "nothing"));
  });
}

test("a shortcut that focuses a header control ends a link's landing, though its scroll comes inside a correction", async () => {
  const page = pageScroll();
  await page.to(1_050);
  const drawn = drawnRoot();
  document.body.append(drawn.element);
  let landed = 0;
  const stop = refocusWhenSettled(() => (landed += 1), drawn.element);
  const header = appKeymap.register("global", [
    {
      effect: "moves the reader",
      id: "priority-in-the-header",
      keys: "p",
      label: "Focus the priority",
      run: () => void page.to(0),
    },
  ]);
  try {
    pressOnThePage("p");
    await turn();
    drawn.grow(300);
    await nextFrame();

    expect(landed).toBe(0);
  } finally {
    header();
    stop();
    drawn.element.remove();
  }
});
