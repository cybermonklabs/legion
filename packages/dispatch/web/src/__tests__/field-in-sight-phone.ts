import { renderHook } from "@testing-library/react";

import { useFieldInSight } from "../features/conversation-tree/field-in-sight";

export const LINE = 24;

const lineHeight = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "offsetHeight");
const realSizes = globalThis.ResizeObserver;
const watchers = new Set<() => void>();

class Sizes {
  constructor(private readonly heard: () => void) {}
  observe(): void {
    watchers.add(this.heard);
  }
  unobserve(): void {}
  disconnect(): void {
    watchers.delete(this.heard);
  }
}
const scrollBy = window.scrollBy;
const windowSizes = ["visualViewport", "innerHeight", "scrollY"].map(
  (name) => [name, Object.getOwnPropertyDescriptor(window, name)] as const
);

export function measureLines(): void {
  globalThis.ResizeObserver = Sizes as unknown as typeof ResizeObserver;
  Object.defineProperty(HTMLElement.prototype, "offsetHeight", {
    configurable: true,
    get(this: HTMLElement) {
      return this instanceof HTMLSpanElement ? LINE : 0;
    },
  });
}

export function forgetThePhone(): void {
  globalThis.ResizeObserver = realSizes;
  watchers.clear();
  if (lineHeight !== undefined) {
    Object.defineProperty(HTMLElement.prototype, "offsetHeight", lineHeight);
  }
  window.scrollBy = scrollBy;
  for (const [name, size] of windowSizes) {
    if (size === undefined) Reflect.deleteProperty(window, name);
    else Object.defineProperty(window, name, size);
  }
  for (const name of ["scrollHeight", "clientHeight"]) {
    Reflect.deleteProperty(document.documentElement, name);
  }
  document.body.replaceChildren();
}

function frames(count: number): Promise<void> {
  return new Promise((done) => {
    const next = (left: number) => {
      if (left === 0) done();
      else requestAnimationFrame(() => next(left - 1));
    };
    next(count);
  });
}

interface PhoneOptions {
  readonly fieldTop?: number;
  readonly fieldHeight?: number;
  readonly pageHeight?: number;
  readonly room?: number;
  readonly inTree?: boolean;
  readonly pane?: boolean;
}

export function phone({
  fieldTop = 488,
  fieldHeight = LINE,
  pageHeight = 5000,
  room = 664,
  inTree = true,
  pane = false,
}: PhoneOptions = {}) {
  let page = 0;
  let inside = 0;
  let layout = 664;
  let moves = 0;
  const viewport = Object.assign(new EventTarget(), { height: room, offsetTop: 0, scale: 1 });
  const scroller = document.createElement("div");
  const tab = document.createElement("div");
  const field = document.createElement("textarea");
  const roomOf = () => Number.parseFloat(tab.style.paddingBottom) || 0;
  const foot = () => pageHeight + roomOf();
  Object.defineProperty(window, "visualViewport", { configurable: true, value: viewport });
  Object.defineProperty(window, "innerHeight", { configurable: true, get: () => layout });
  const clamp = () => {
    page = Math.min(Math.max(0, page), Math.max(0, foot() - layout));
    return page;
  };
  Object.defineProperty(window, "scrollY", { configurable: true, get: clamp });
  Object.defineProperty(document.documentElement, "scrollHeight", {
    configurable: true,
    get: foot,
  });
  Object.defineProperty(document.documentElement, "clientHeight", {
    configurable: true,
    get: () => layout,
  });
  window.scrollBy = ((_across: number, down: number) => {
    moves += 1;
    page += down;
    clamp();
  }) as typeof window.scrollBy;
  if (pane) {
    scroller.style.overflowY = "auto";
    Object.defineProperty(scroller, "scrollHeight", { value: 3000 });
    Object.defineProperty(scroller, "clientHeight", { value: 664 });
    Object.defineProperty(scroller, "scrollTop", {
      get: () => inside,
      set: (value: number) => {
        moves += 1;
        inside = value;
      },
    });
    scroller.getBoundingClientRect = () => ({ bottom: 664, top: 0 }) as DOMRect;
  }
  scroller.append(tab);
  document.body.append(scroller);
  const place = (element: HTMLElement, top: number, height: number) => {
    element.getBoundingClientRect = () => {
      const at = top - clamp() - inside;
      return { bottom: at + height, top: at } as DOMRect;
    };
  };
  if (inTree) tab.append(field);
  else document.body.append(field);
  place(field, fieldTop, fieldHeight);
  const hook = renderHook(() => useFieldInSight(tab));
  field.focus();
  const caret = () => {
    const top = fieldTop - clamp() - inside;
    return { bottom: top + LINE, top };
  };
  return {
    caret,
    hook,
    inside: () => inside,
    moves: () => moves,
    page: clamp,
    room: roomOf,
    async pinch(scale: number, offsetTop = 0) {
      window.dispatchEvent(new Event("touchmove"));
      viewport.height = (viewport.height * viewport.scale) / scale;
      viewport.scale = scale;
      viewport.offsetTop = offsetTop;
      viewport.dispatchEvent(new Event("resize"));
      viewport.dispatchEvent(new Event("scroll"));
      await frames(4);
    },
    async keyboard(height: number, offsetTop = 0) {
      viewport.height = height / viewport.scale;
      viewport.offsetTop = offsetTop;
      viewport.dispatchEvent(new Event("resize"));
      await frames(1);
    },
    async windowKeyboard(height: number) {
      layout = height;
      viewport.height = height;
      clamp();
      window.dispatchEvent(new Event("resize"));
      viewport.dispatchEvent(new Event("resize"));
      await frames(1);
    },
    async pan(offsetTop: number) {
      viewport.offsetTop = offsetTop;
      viewport.dispatchEvent(new Event("scroll"));
      await frames(1);
    },
    async finger(by: number) {
      window.dispatchEvent(new Event("touchmove"));
      if (by !== 0) {
        page += by;
        clamp();
        window.dispatchEvent(new Event("scroll"));
      }
      await frames(4);
    },
    still: () => frames(4),
    async push(by: number) {
      page -= by;
      for (const heard of [...watchers]) heard();
      await frames(1);
    },
    async type() {
      document.activeElement?.dispatchEvent(
        new KeyboardEvent("keydown", { bubbles: true, key: "a" })
      );
      await frames(1);
    },
    async tapTheField() {
      for (const type of ["pointerdown", "touchstart", "touchend", "pointerup"]) {
        field.dispatchEvent(new Event(type, { bubbles: true }));
      }
      await frames(1);
    },
    async open(top: number) {
      const next = document.createElement("textarea");
      tab.append(next);
      place(next, top, LINE);
      next.focus();
      await frames(1);
      return () => {
        const at = top - clamp() - inside;
        return { bottom: at + LINE, top: at };
      };
    },
    async leave() {
      const button = document.createElement("button");
      document.body.append(button);
      button.focus();
      await frames(1);
    },
  };
}

type Phone = ReturnType<typeof phone>;

export async function onThePhone(
  options: PhoneOptions,
  act: (drawn: Phone) => Promise<void>
): Promise<void> {
  const drawn = phone(options);
  try {
    await act(drawn);
  } finally {
    drawn.hook.unmount();
  }
}
