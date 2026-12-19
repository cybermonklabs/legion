import { afterEach, expect, spyOn, test } from "bun:test";
import { act, type RenderResult } from "@testing-library/react";
import { createElement, Fragment } from "react";

import { displayTree } from "../../__tests__/display-trees";
import { renderWithQueries } from "../../__tests__/query-provider";
import { MarkdownBody } from "../refs/MarkdownBody";
import * as markdownEngine from "../refs/markdown-engine";
import { WHOLE_TEXT } from "../refs/task-comments";
import { keepAnswerPlace, theAnswerKeeperMovedIt } from "./answer-place";

const original = globalThis.ResizeObserver;

/** A ResizeObserver the test resizes by hand: `resize` calls each observer watching one of the
 *  elements it names, in the order the observers were made, as a browser does. */
class FakeObserver {
  readonly targets = new Set<Element>();
  constructor(readonly callback: ResizeObserverCallback) {
    observers.push(this);
  }
  observe(element: Element) {
    this.targets.add(element);
  }
  unobserve(element: Element) {
    this.targets.delete(element);
  }
  disconnect() {
    this.targets.clear();
  }
}

let observers: FakeObserver[] = [];

afterEach(() => {
  globalThis.ResizeObserver = original;
  document.body.replaceChildren();
  observers = [];
});

function heightOf(room: HTMLElement): number {
  return Number.parseFloat(room.style.height) || 0;
}

/** A reading column of 600 px under a top at 100 px, holding a card whose answer form starts
 *  300 px down its content; `contentHeight` is how tall the content is before any change. */
function column(contentHeight = 1000, withTurn = true, drawThread?: (thread: HTMLElement) => void) {
  let growth = 0;
  let headerGrowth = 0;
  let formGrowth = 0;
  let scroll = 0;
  let width = 800;
  const box = <K extends keyof HTMLElementTagNameMap>(tag: K, attribute?: string) => {
    const element = document.createElement(tag);
    if (attribute !== undefined) element.setAttribute(attribute, "");
    return element;
  };
  const scroller = box("div");
  scroller.setAttribute("data-testid", "inbox-pane-scroller");
  const content = box("div", "data-inbox-pane-content");
  const above = box("div");
  const below = box("div");
  const card = box("article");
  const header = box("div", "data-ask-header");
  const turn = box("div", "data-ask-turn-region");
  const turnLine = box("p");
  const thread = box("div", "data-ask-answer-thread");
  const form = box("form");
  form.setAttribute("data-ask-answer-form", "ask-1");
  if (withTurn) turn.append(turnLine);
  card.append(header, turn, thread, form);
  content.append(above, card, below);
  scroller.append(content);
  document.body.append(scroller);
  // Where the room above the card and the scroll put the card.
  const shift = () => heightOf(above) - scroll;
  Object.defineProperty(scroller, "clientHeight", { value: 600 });
  Object.defineProperty(scroller, "clientTop", { value: 0 });
  Object.defineProperty(scroller, "scrollHeight", {
    get: () =>
      Math.max(600, contentHeight + heightOf(above) + growth + formGrowth + heightOf(below)),
  });
  Object.defineProperty(scroller, "scrollTop", {
    get: () => scroll,
    set: (value: number) => {
      scroll = Math.max(0, Math.min(value, scroller.scrollHeight - 600));
    },
  });
  scroller.getBoundingClientRect = () => ({ top: 100, bottom: 700 }) as DOMRect;
  header.getBoundingClientRect = () => ({ bottom: 250 + headerGrowth + shift() }) as DOMRect;
  content.getBoundingClientRect = () =>
    ({ bottom: 100 + contentHeight + growth + formGrowth + heightOf(below) + shift() }) as DOMRect;
  form.getBoundingClientRect = () =>
    ({
      top: 400 + growth + shift(),
      bottom: 500 + growth + formGrowth + shift(),
    }) as DOMRect;
  globalThis.ResizeObserver = FakeObserver as unknown as typeof ResizeObserver;
  const resize = (...elements: Element[]) => {
    for (const observer of observers) {
      const entries = elements
        .filter((element) => observer.targets.has(element))
        .map((target) => ({ contentRect: { width }, target }) as unknown as ResizeObserverEntry);
      if (entries.length > 0) observer.callback(entries, observer as unknown as ResizeObserver);
    }
  };
  drawThread?.(thread);
  const stop = keepAnswerPlace(card, { above, below });
  // A browser reports every element an observer starts watching once, at its first frame.
  resize(header, thread, ...turn.children);
  return {
    stop,
    above,
    below,
    scroller,
    scroll: () => scroll,
    answerTop: () => form.getBoundingClientRect().top,
    grow(amount: number, paint?: () => void) {
      growth += amount;
      paint?.();
      resize(thread);
    },
    reorder(answerFirst: boolean, by: number) {
      growth += by;
      if (answerFirst) card.insertBefore(form, thread);
      else card.insertBefore(thread, form);
      resize(thread);
    },
    growHeader(amount: number) {
      growth += amount;
      headerGrowth += amount;
    },
    settleHeader() {
      resize(header);
    },
    growAboveThread(amount: number) {
      growth += amount;
      resize(turnLine);
    },
    addTurn(amount: number) {
      growth += amount;
      turn.append(turnLine);
    },
    growWithAttribute(amount: number) {
      growth += amount;
      card.setAttribute("data-reflow", "changed");
    },
    growTogether() {
      growth += 102;
      card.setAttribute("data-reflow", "changed");
      thread.append(document.createElement("div"));
    },
    growTurnWithAttribute(amount: number) {
      growth += amount;
      turnLine.setAttribute("data-reflow", "changed");
    },
    growInsideForm(amount: number) {
      formGrowth += amount;
      form.setAttribute("data-growth", String(formGrowth));
      resize(thread);
    },
    /** The column narrows: the question and the thread wrap onto more lines, with nothing
     *  written in either. */
    narrow(questionReflow: number, threadReflow: number) {
      width -= 200;
      growth += questionReflow + threadReflow;
      headerGrowth += questionReflow;
      resize(header, thread);
    },
    nativeAnchor(amount: number, applied = amount) {
      growth += amount;
      scroller.scrollTop += applied;
      resize(thread);
    },
    move(top: number) {
      scroller.scrollTop = top;
      scroller.dispatchEvent(new Event("scroll"));
    },
    act(event: Event) {
      thread.dispatchEvent(event);
    },
  };
}

async function nextFrame(): Promise<void> {
  const frame = Promise.withResolvers<void>();
  requestAnimationFrame(() => frame.resolve());
  await frame.promise;
}

function holdMarkdownPaints(pending: boolean) {
  const own = markdownEngine.renderWithEngine;
  const waiting = new Set<() => void>();
  const held = spyOn(markdownEngine, "renderWithEngine").mockImplementation((...args) => {
    if (pending) {
      args[4]({
        engine: undefined,
        openMermaidFence: undefined,
        parsed: undefined,
        pending: true,
      });
    }
    let cancel: (() => void) | undefined;
    const paint = () => {
      cancel = own(...args);
    };
    waiting.add(paint);
    return () => {
      waiting.delete(paint);
      cancel?.();
    };
  });
  return {
    release() {
      for (const paint of waiting) {
        waiting.delete(paint);
        paint();
      }
    },
    restore: () => held.mockRestore(),
  };
}

for (const pending of [false, true]) {
  test(`the initial ${pending ? "pending" : "empty"} Markdown paint does not scroll, but later replies and repaints hold Answer`, async () => {
    await markdownEngine.warmMarkdownRenderer();
    const paints = holdMarkdownPaints(pending);
    const body = (key: string, markdown: string) =>
      createElement(MarkdownBody, {
        key,
        markdown,
        taskComments: WHOLE_TEXT,
        tree: pending ? undefined : displayTree(markdown),
      });
    const initial = body("initial", "The mirror is ready.");
    let view: RenderResult | undefined;
    const c = column(500, true, (thread) => {
      view = renderWithQueries(createElement(Fragment, null, initial), { container: thread });
    });
    try {
      if (view === undefined) throw new Error("The initial Markdown body did not mount.");
      await act(async () => {
        c.grow(224, paints.release);
      });
      await nextFrame();
      expect(c.scroll()).toBe(0);
      expect(heightOf(c.above)).toBe(0);
      expect(heightOf(c.below)).toBe(0);

      c.move(100);
      const later = body("later", "The ledger is ready too.");
      view.rerender(createElement(Fragment, null, initial, later));
      await act(async () => {
        c.grow(80, paints.release);
      });
      await nextFrame();
      expect(c.scroll()).toBe(180);

      view.rerender(
        createElement(Fragment, null, body("initial", "The mirror is ready tonight."), later)
      );
      await act(async () => {
        c.grow(40, paints.release);
      });
      await nextFrame();
      expect(c.scroll()).toBe(220);
    } finally {
      c.stop();
      view?.unmount();
      paints.restore();
    }
  });
}

test("a reply above an answer keeps it on screen", () => {
  const c = column();
  try {
    c.grow(80);
    expect(c.scroll()).toBe(80);
  } finally {
    c.stop();
  }
});

test("a reply that folds a longer one at the column's top keeps the answer still", () => {
  const c = column();
  try {
    const before = c.answerTop();
    c.grow(-120);
    expect(c.answerTop()).toBe(before);
    expect(c.scroll()).toBe(0);
    expect(heightOf(c.above)).toBe(120);
  } finally {
    c.stop();
  }
});

test("a shrink the column can scroll back takes no room above the card", () => {
  const c = column();
  try {
    c.move(200);
    const before = c.answerTop();
    c.grow(-120);
    expect(c.answerTop()).toBe(before);
    expect(c.scroll()).toBe(80);
    expect(heightOf(c.above)).toBe(0);
  } finally {
    c.stop();
  }
});

test("a shrink larger than the scroll above the card takes the rest as room", () => {
  const c = column();
  try {
    c.move(50);
    const before = c.answerTop();
    c.grow(-120);
    expect(c.answerTop()).toBe(before);
    expect(c.scroll()).toBe(0);
    expect(heightOf(c.above)).toBe(70);
  } finally {
    c.stop();
  }
});

test("a narrower column moves the place the answer is held at, not the column", () => {
  const c = column();
  try {
    c.narrow(40, 60);
    expect(c.scroll()).toBe(0);
    c.grow(80);
    expect(c.scroll()).toBe(80);
  } finally {
    c.stop();
  }
});

test("a reader's thread-order changes do not scroll or add room, and the next reply is held", () => {
  const c = column();
  try {
    c.reorder(true, -150);
    expect(c.scroll()).toBe(0);
    expect(heightOf(c.above)).toBe(0);
    c.reorder(false, 150);
    expect(c.scroll()).toBe(0);
    expect(heightOf(c.above)).toBe(0);
    c.grow(80);
    expect(c.scroll()).toBe(80);
  } finally {
    c.stop();
  }
});

test("the keeper's correction is the keeper's for one scroll event", () => {
  const c = column();
  try {
    c.grow(80);
    expect(theAnswerKeeperMovedIt(c.scroller)).toBe(true);
    expect(theAnswerKeeperMovedIt(c.scroller)).toBe(false);
  } finally {
    c.stop();
  }
});

test("a correction that scrolls nothing, and any other scroll, are not the keeper's", () => {
  const c = column();
  try {
    c.grow(-120);
    expect(theAnswerKeeperMovedIt(c.scroller)).toBe(false);
    c.grow(80);
    c.move(300);
    expect(theAnswerKeeperMovedIt(c.scroller)).toBe(false);
  } finally {
    c.stop();
  }
});

test("a reply after a question change uses the reader's new answer position", () => {
  const c = column();
  try {
    c.growHeader(49);
    c.settleHeader();
    expect(c.scroll()).toBe(0);
    c.grow(80);
    expect(c.scroll()).toBe(80);
  } finally {
    c.stop();
  }
});

test("a reply concurrent with question growth holds the full movement", () => {
  const c = column();
  try {
    c.growHeader(24);
    c.grow(80);
    c.settleHeader();
    expect(c.scroll()).toBe(104);
  } finally {
    c.stop();
  }
});

test("a waiting line above the thread does not move the answer", () => {
  const c = column();
  try {
    c.growAboveThread(22);
    expect(c.scroll()).toBe(22);
  } finally {
    c.stop();
  }
});

test("a newly rendered turn line and its later growth keep the answer still", async () => {
  const c = column(1000, false);
  try {
    c.addTurn(22);
    await nextFrame();
    expect(c.scroll()).toBe(22);
    c.growAboveThread(8);
    expect(c.scroll()).toBe(30);
  } finally {
    c.stop();
  }
});

test("a waiting line attribute change keeps the answer in place", async () => {
  const c = column();
  try {
    c.growTurnWithAttribute(22);
    await nextFrame();
    expect(c.scroll()).toBe(22);
  } finally {
    c.stop();
  }
});

test("a question or header change does not move the reader", async () => {
  const c = column();
  try {
    c.growWithAttribute(22);
    await nextFrame();
    expect(c.scroll()).toBe(0);
    c.grow(80);
    expect(c.scroll()).toBe(80);
  } finally {
    c.stop();
  }
});

test("a thread change is corrected before the same batch refreshes the baseline", async () => {
  const c = column();
  try {
    c.growTogether();
    await nextFrame();
    expect(c.scroll()).toBe(102);
    c.grow(80);
    expect(c.scroll()).toBe(182);
  } finally {
    c.stop();
  }
});

test("the answer box growing inside its form does not move the reader", async () => {
  const c = column();
  try {
    c.growInsideForm(80);
    await nextFrame();
    expect(c.scroll()).toBe(0);
  } finally {
    c.stop();
  }
});

test("the answer has scroll room when the short card did not fill the column", () => {
  const c = column(500);
  try {
    c.grow(80);
    expect(c.scroll()).toBe(80);
    expect(heightOf(c.below)).toBe(100);
  } finally {
    c.stop();
  }
});

test("subsequent replies add only the room they need", () => {
  const c = column(500);
  try {
    c.grow(80);
    c.grow(80);
    expect(c.scroll()).toBe(160);
    expect(heightOf(c.below)).toBe(100);
  } finally {
    c.stop();
  }
});

test("the browser's own anchoring is not applied twice", () => {
  const c = column();
  try {
    c.nativeAnchor(80);
    expect(c.scroll()).toBe(80);
  } finally {
    c.stop();
  }
});

test("a partial browser anchor is completed rather than mistaken for the reader's scroll", () => {
  const c = column();
  try {
    c.nativeAnchor(80, 40);
    expect(c.scroll()).toBe(80);
  } finally {
    c.stop();
  }
});

test("a reply does not interrupt the reader's active wheel scroll", () => {
  const c = column();
  try {
    window.dispatchEvent(new WheelEvent("wheel", { deltaY: 40 }));
    c.nativeAnchor(80, 40);
    expect(c.scroll()).toBe(40);
  } finally {
    c.stop();
  }
});

test("a reader's scroll replaces the held position", () => {
  const c = column();
  try {
    c.move(100);
    c.grow(80);
    expect(c.scroll()).toBe(180);
  } finally {
    c.stop();
  }
});

for (const type of ["click", "keydown"]) {
  test(`a reader's ${type} in the thread does not scroll their column`, () => {
    const c = column();
    try {
      c.act(new Event(type, { bubbles: true }));
      c.grow(80);
      expect(c.scroll()).toBe(0);
    } finally {
      c.stop();
    }
  });
}

test("a later reply is held after the reader opens the fold", async () => {
  const c = column();
  try {
    c.act(new Event("click", { bubbles: true }));
    c.grow(80);
    expect(c.scroll()).toBe(0);
    await nextFrame();
    c.grow(80);
    expect(c.scroll()).toBe(80);
  } finally {
    c.stop();
  }
});

test("an answer the reader cannot see does not move their column", () => {
  const c = column();
  try {
    c.move(400);
    c.grow(80);
    expect(c.scroll()).toBe(400);
  } finally {
    c.stop();
  }
});

test("a card outside the reading column is not held", () => {
  const card = document.createElement("article");
  const stop = keepAnswerPlace(card, {
    above: document.createElement("div"),
    below: document.createElement("div"),
  });
  expect(observers).toHaveLength(0);
  stop();
});
