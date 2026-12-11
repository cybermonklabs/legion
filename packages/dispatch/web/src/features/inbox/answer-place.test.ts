import { afterEach, expect, test } from "bun:test";
import { keepAnswerPlace } from "./answer-place";

const original = globalThis.ResizeObserver;
let resized: (() => void) | undefined;

afterEach(() => {
  globalThis.ResizeObserver = original;
  document.body.replaceChildren();
  resized = undefined;
});

function column(contentHeight = 1000, withTurn = true) {
  let growth = 0;
  let headerGrowth = 0;
  let formGrowth = 0;
  let notices = 0;
  let scroll = 0;
  const scroller = document.createElement("div");
  const content = document.createElement("div");
  const card = document.createElement("article");
  const header = document.createElement("div");
  const turn = document.createElement("div");
  const turnLine = document.createElement("p");
  const thread = document.createElement("div");
  const form = document.createElement("form");
  const spacer = document.createElement("div");
  if (withTurn) turn.append(turnLine);
  card.append(header, turn, thread, form);
  content.append(card, spacer);
  scroller.append(content);
  document.body.append(scroller);
  Object.defineProperty(scroller, "clientHeight", { value: 600 });
  Object.defineProperty(scroller, "clientTop", { value: 0 });
  Object.defineProperty(scroller, "scrollHeight", {
    get: () =>
      Math.max(
        600,
        contentHeight + growth + formGrowth + (Number.parseFloat(spacer.style.height) || 0)
      ),
  });
  Object.defineProperty(scroller, "scrollTop", {
    get: () => scroll,
    set: (value: number) => {
      scroll = Math.max(0, Math.min(value, scroller.scrollHeight - 600));
    },
  });
  scroller.getBoundingClientRect = () => ({ top: 100, bottom: 700 }) as DOMRect;
  header.getBoundingClientRect = () => ({ bottom: 250 + headerGrowth - scroll }) as DOMRect;
  content.getBoundingClientRect = () =>
    ({
      bottom:
        100 +
        contentHeight +
        growth +
        formGrowth +
        (Number.parseFloat(spacer.style.height) || 0) -
        scroll,
    }) as DOMRect;
  form.getBoundingClientRect = () =>
    ({ top: 400 + growth - scroll, bottom: 500 + growth + formGrowth - scroll }) as DOMRect;
  let headerResized: (() => void) | undefined;
  const observed = new Set<Element>();
  globalThis.ResizeObserver = class {
    private readonly fire: () => void;
    constructor(callback: ResizeObserverCallback) {
      this.fire = () => {
        notices += 1;
        callback([], this as unknown as ResizeObserver);
      };
    }
    observe(element: Element) {
      if (element === header) headerResized = this.fire;
      else resized = this.fire;
      observed.add(element);
    }
    unobserve(element: Element) {
      observed.delete(element);
    }
    disconnect() {
      observed.clear();
    }
  } as typeof ResizeObserver;
  const stop = keepAnswerPlace(scroller, content, card, header, turn, thread, form, spacer);
  return {
    stop,
    notices: () => notices,
    scroll: () => scroll,
    grow(amount: number) {
      growth += amount;
      resized?.();
    },
    growHeader(amount: number) {
      growth += amount;
      headerGrowth += amount;
    },
    settleHeader() {
      if (observed.has(header)) headerResized?.();
    },
    growAboveThread(amount: number) {
      growth += amount;
      if (observed.has(turnLine)) resized?.();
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
      if (observed.has(thread)) resized?.();
    },
    nativeAnchor(amount: number, applied = amount) {
      growth += amount;
      scroller.scrollTop += applied;
      resized?.();
    },
    move(top: number) {
      scroller.scrollTop = top;
      scroller.dispatchEvent(new Event("scroll"));
    },
    act(event: Event) {
      thread.dispatchEvent(event);
    },
    spacer,
  };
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

test("a reply after a question change uses the reader's new answer position", () => {
  const c = column();
  try {
    c.growHeader(49);
    c.settleHeader();
    expect(c.notices()).toBe(1);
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
    const frame = Promise.withResolvers<void>();
    requestAnimationFrame(() => frame.resolve());
    await frame.promise;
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
    const frame = Promise.withResolvers<void>();
    requestAnimationFrame(() => frame.resolve());
    await frame.promise;
    expect(c.scroll()).toBe(22);
  } finally {
    c.stop();
  }
});

test("a question or header change does not move the reader", async () => {
  const c = column();
  try {
    c.growWithAttribute(22);
    const frame = Promise.withResolvers<void>();
    requestAnimationFrame(() => frame.resolve());
    await frame.promise;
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
    const frame = Promise.withResolvers<void>();
    requestAnimationFrame(() => frame.resolve());
    await frame.promise;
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
    const frame = Promise.withResolvers<void>();
    requestAnimationFrame(() => frame.resolve());
    await frame.promise;
    expect(c.notices()).toBe(1);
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
    expect(Number.parseFloat(c.spacer.style.height)).toBe(100);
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
    expect(Number.parseFloat(c.spacer.style.height)).toBe(100);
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
    const frame = Promise.withResolvers<void>();
    requestAnimationFrame(() => frame.resolve());
    await frame.promise;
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
