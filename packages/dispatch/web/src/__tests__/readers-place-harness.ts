import { afterEach, beforeEach } from "bun:test";

import { appKeymap } from "../features/shell/keymap";

const BLOCK_HEIGHT = 100;

export const thePagePort = { height: window.innerHeight };

export interface Page {
  readonly drawn: HTMLElement;
  grow(index: number, pixels: number): void;
  scrollTo(top: number): void;
  resized(): void;
  wheel(): void;
  frame(): void;
  readonly scrollY: () => number;
}

export interface DocumentPage extends Page {
  hide(hidden: boolean): void;
  landOnWholePixels(): void;
}

const NO_BOX = { bottom: 0, height: 0, top: 0 } as DOMRect;

const observers = new Set<() => void>();
let restoreObserver: (() => void) | undefined;
let scrollListeners: ((event: Event) => void)[] = [];
let windowListeners = new Map<string, ((event: Event) => void)[]>();
let frames = new Map<number, FrameRequestCallback>();
let mounted: HTMLElement | undefined;

export function pageOf(blocks: number, documentTop: number): DocumentPage {
  let scrollY = 0;
  let hidden = false;
  const grown = new Map<number, number>();
  const topOf = (index: number) => {
    let top = documentTop;
    for (let above = 0; above < index; above += 1) {
      top += BLOCK_HEIGHT + (grown.get(above) ?? 0);
    }
    return top - scrollY;
  };
  const drawn = document.createElement("div");
  for (let index = 0; index < blocks; index += 1) {
    const block = document.createElement("section");
    block.getBoundingClientRect = () =>
      hidden
        ? NO_BOX
        : ({
            bottom: topOf(index) + BLOCK_HEIGHT + (grown.get(index) ?? 0),
            top: topOf(index),
          } as DOMRect);
    block.getClientRects = () =>
      (hidden ? [] : [block.getBoundingClientRect()]) as unknown as DOMRectList;
    drawn.append(block);
  }
  drawn.getBoundingClientRect = () =>
    hidden ? NO_BOX : ({ bottom: topOf(blocks), top: topOf(0) } as DOMRect);
  drawn.getClientRects = () =>
    (hidden ? [] : [drawn.getBoundingClientRect()]) as unknown as DOMRectList;
  document.body.append(drawn);
  const page: DocumentPage = {
    drawn,
    frame,
    grow(index, pixels) {
      grown.set(index, (grown.get(index) ?? 0) + pixels);
    },
    hide(next) {
      hidden = next;
    },
    landOnWholePixels() {
      window.scrollBy = ((_x: number, y: number) => {
        scrollY = Math.floor(scrollY + y);
      }) as never;
    },
    resized() {
      for (const fire of [...observers]) fire();
    },
    scrollTo(top) {
      scrollY = top;
      for (const listener of scrollListeners) listener(new Event("scroll"));
    },
    scrollY: () => scrollY,
    wheel,
  };
  installTheBrowser(page);
  mounted = page.drawn;
  return page;
}

export const COLUMN_TOP = 200;
export const COLUMN_HEIGHT = 600;

export interface Column extends Page {
  readonly scrollTop: () => number;
}

export function columnOf(blocks: number, documentTop: number): Column {
  let scrolled = 0;
  const grown = new Map<number, number>();
  const topOf = (index: number) => {
    let top = COLUMN_TOP + documentTop;
    for (let above = 0; above < index; above += 1) {
      top += BLOCK_HEIGHT + (grown.get(above) ?? 0);
    }
    return top - scrolled;
  };
  const column = document.createElement("div");
  column.style.overflowY = "auto";
  column.getBoundingClientRect = () =>
    ({ bottom: COLUMN_TOP + COLUMN_HEIGHT, height: COLUMN_HEIGHT, top: COLUMN_TOP }) as DOMRect;
  Object.defineProperty(column, "clientHeight", { configurable: true, get: () => COLUMN_HEIGHT });
  Object.defineProperty(column, "scrollHeight", {
    configurable: true,
    get: () => topOf(blocks) + scrolled - COLUMN_TOP,
  });
  const drawn = document.createElement("div");
  for (let index = 0; index < blocks; index += 1) {
    const block = document.createElement("section");
    block.getBoundingClientRect = () =>
      ({
        bottom: topOf(index) + BLOCK_HEIGHT + (grown.get(index) ?? 0),
        top: topOf(index),
      }) as DOMRect;
    drawn.append(block);
  }
  column.append(drawn);
  document.body.append(column);
  const page: Column = {
    drawn,
    frame,
    grow(index, pixels) {
      grown.set(index, (grown.get(index) ?? 0) + pixels);
    },
    resized() {
      for (const fire of [...observers]) fire();
    },
    scrollTo(top) {
      scrolled = top;
      for (const listener of scrollListeners) listener(new Event("scroll"));
    },
    scrollTop: () => scrolled,
    scrollY: () => 0,
    wheel,
  };
  Object.defineProperty(column, "scrollTop", {
    configurable: true,
    get: () => scrolled,
    set: (next: number) => page.scrollTo(next),
  });
  installTheBrowser(page);
  mounted = column;
  return page;
}

export function hear(event: Event): void {
  const listeners = event.type === "scroll" ? scrollListeners : windowListeners.get(event.type);
  for (const listener of listeners ?? []) listener(event);
}

function wheel(): void {
  hear(new Event("wheel"));
}

function frame(): void {
  const due = [...frames.values()];
  frames = new Map();
  for (const callback of due) callback(performance.now());
}

export function holdThePagePortForEachRow(): void {
  const root = document.documentElement;
  let port: PropertyDescriptor | undefined;
  beforeEach(() => {
    port = Object.getOwnPropertyDescriptor(root, "clientHeight");
    Object.defineProperty(root, "clientHeight", {
      configurable: true,
      get: () => thePagePort.height,
    });
  });
  afterEach(() => {
    if (port === undefined) Reflect.deleteProperty(root, "clientHeight");
    else Object.defineProperty(root, "clientHeight", port);
    thePagePort.height = window.innerHeight;
  });
}

function installTheBrowser(page: Page): void {
  const original = globalThis.ResizeObserver;
  const scrollBy = window.scrollBy;
  const scrollY = Object.getOwnPropertyDescriptor(window, "scrollY");
  const addListener = window.addEventListener;
  const removeListener = window.removeEventListener;
  const requestFrame = window.requestAnimationFrame;
  const cancelFrame = window.cancelAnimationFrame;
  scrollListeners = [];
  windowListeners = new Map();
  frames = new Map();
  class ObserverStub {
    private readonly fire: () => void;
    constructor(callback: ResizeObserverCallback) {
      this.fire = () => callback([], this as unknown as ResizeObserver);
      observers.add(this.fire);
    }
    disconnect(): void {
      observers.delete(this.fire);
    }
    observe(): void {}
    unobserve(): void {}
  }
  globalThis.ResizeObserver = ObserverStub as unknown as typeof ResizeObserver;
  Object.defineProperty(window, "scrollY", { configurable: true, get: page.scrollY });
  window.scrollBy = ((_x: number, y: number) => page.scrollTo(page.scrollY() + y)) as never;
  window.addEventListener = ((type: string, listener: (event: Event) => void) => {
    if (type === "scroll") {
      scrollListeners.push(listener);
      return;
    }
    windowListeners.set(type, [...(windowListeners.get(type) ?? []), listener]);
  }) as never;
  window.removeEventListener = ((type: string, listener: (event: Event) => void) => {
    if (type === "scroll") {
      scrollListeners = scrollListeners.filter((kept) => kept !== listener);
      return;
    }
    windowListeners.set(
      type,
      (windowListeners.get(type) ?? []).filter((kept) => kept !== listener)
    );
  }) as never;
  let lastFrame = 0;
  window.requestAnimationFrame = (callback: FrameRequestCallback) => {
    lastFrame += 1;
    frames.set(lastFrame, callback);
    return lastFrame;
  };
  window.cancelAnimationFrame = (handle: number) => {
    frames.delete(handle);
  };
  restoreObserver = () => {
    globalThis.ResizeObserver = original;
    window.scrollBy = scrollBy;
    window.addEventListener = addListener;
    window.removeEventListener = removeListener;
    window.requestAnimationFrame = requestFrame;
    window.cancelAnimationFrame = cancelFrame;
    if (scrollY !== undefined) Object.defineProperty(window, "scrollY", scrollY);
    (mounted ?? page.drawn).remove();
    mounted = undefined;
  };
}

export function restoreTheBrowser(): void {
  restoreObserver?.();
  restoreObserver = undefined;
  observers.clear();
  scrollListeners = [];
  windowListeners = new Map();
  frames = new Map();
  thePagePort.height = window.innerHeight;
}

export function bindTheIssuePagesKeys(): () => void {
  return appKeymap.register("global", [
    { effect: "moves the reader", id: "status", keys: "s", label: "Focus the status", run() {} },
    { effect: "moves nothing", id: "set-priority", keys: "1", label: "Set priority", run() {} },
    {
      effect: "moves the reader",
      id: "tab-conversation",
      keys: "t c",
      label: "Conversation tab",
      run() {},
    },
  ]);
}

export type ReadersStep =
  | {
      readonly held?: KeyboardEventInit;
      readonly into?: (editor: HTMLElement) => HTMLElement;
      readonly key?: string;
      readonly onThePage?: true;
      readonly type: "keydown";
    }
  | { readonly pointerType: "mouse" | "pen" | "touch"; readonly type: "pointerdown" }
  | { readonly type: "scroll" | "touchmove" | "touchstart" | "wheel" };

export interface ReadersCase {
  readonly entry: string;
  readonly input: readonly ReadersStep[];
  readonly moves: boolean;
  readonly name: string;
}

export function anEditor(): HTMLElement {
  const editor = document.createElement("div");
  editor.contentEditable = "true";
  return editor;
}

export function anInput(type: string): HTMLInputElement {
  const input = document.createElement("input");
  input.type = type;
  return input;
}

export function aLink(): HTMLAnchorElement {
  const link = document.createElement("a");
  link.href = "#b-block";
  return link;
}

export function eventOf(step: ReadersStep): Event {
  switch (step.type) {
    case "keydown":
      return step.key === undefined
        ? new Event("keydown")
        : new KeyboardEvent("keydown", {
            ...step.held,
            bubbles: true,
            cancelable: true,
            key: step.key,
          });
    case "pointerdown": {
      const event = new Event("pointerdown", { bubbles: true });
      Object.defineProperty(event, "pointerType", { value: step.pointerType });
      return event;
    }
    default:
      return new Event(step.type, { bubbles: true });
  }
}

export function keydown(
  key: string,
  held?: KeyboardEventInit,
  into: Element = document.body
): KeyboardEvent {
  const event = eventOf({ held, key, type: "keydown" }) as KeyboardEvent;
  Object.defineProperty(event, "target", { value: into });
  return event;
}

export function pointerdown(pointerType: "mouse" | "pen" | "touch"): Event {
  return eventOf({ pointerType, type: "pointerdown" });
}

export function hearTheReader(input: readonly ReadersStep[]): void {
  for (const step of input) {
    if (step.type !== "keydown" || step.key === undefined) {
      hear(eventOf(step));
      continue;
    }
    const event = keydown(step.key, step.held, step.into?.(anEditor()));
    hear(event);
    if (step.onThePage === true) {
      appKeymap.handleKeyDown(event);
    }
  }
}

const theEditor = (editor: HTMLElement): HTMLElement => editor;

export const THE_READERS_CASES: readonly ReadersCase[] = [
  {
    entry: "a press of a mouse, a pen or a finger",
    input: [{ pointerType: "touch", type: "pointerdown" }],
    moves: false,
    name: "a finger's pointerdown",
  },
  {
    entry: "a press of a mouse, a pen or a finger",
    input: [{ pointerType: "mouse", type: "pointerdown" }],
    moves: false,
    name: "a click that moves neither the place nor the focus",
  },
  {
    entry: "a scroll while a press is held",
    input: [{ pointerType: "mouse", type: "pointerdown" }, { type: "scroll" }],
    moves: true,
    name: "a press that has begun to scroll",
  },
  {
    entry: "a finger going down",
    input: [{ type: "touchstart" }],
    moves: false,
    name: "a touchstart",
  },
  {
    entry: "a finger moving",
    input: [{ type: "touchstart" }, { type: "touchmove" }],
    moves: true,
    name: "a finger that moves",
  },
  { entry: "a wheel", input: [{ type: "wheel" }], moves: true, name: "a wheel" },
  {
    entry: "a keydown no keyboard made",
    input: [{ type: "keydown" }],
    moves: false,
    name: "a keydown a script dispatched",
  },
  {
    entry: "a key the page binds to move the reader",
    input: [{ key: "s", onThePage: true, type: "keydown" }],
    moves: true,
    name: "a shortcut that focuses a header control",
  },
  {
    entry: "a key the page binds to move the reader",
    input: [
      { key: "t", onThePage: true, type: "keydown" },
      { key: "c", onThePage: true, type: "keydown" },
    ],
    moves: true,
    name: "a tab chord",
  },
  {
    entry: "a key the page binds to move nothing",
    input: [{ key: "1", onThePage: true, type: "keydown" }],
    moves: false,
    name: "a shortcut that writes the priority",
  },
  {
    entry: "a key the page binds to move nothing",
    input: [{ key: "t", type: "keydown" }],
    moves: false,
    name: "the first key of a chord",
  },
  { entry: "Tab", input: [{ key: "Tab", type: "keydown" }], moves: true, name: "Tab" },
  {
    entry: "PageUp or PageDown",
    input: [{ key: "PageDown", type: "keydown" }],
    moves: true,
    name: "a scroll key",
  },
  {
    entry: "PageUp or PageDown",
    input: [{ into: theEditor, key: "PageDown", type: "keydown" }],
    moves: true,
    name: "PageDown in the editor",
  },
  {
    entry: "Enter on a link",
    input: [{ into: aLink, key: "Enter", type: "keydown" }],
    moves: true,
    name: "Enter on a link",
  },
  {
    entry: "Space, an arrow, Home or End in a field",
    input: [{ into: theEditor, key: " ", type: "keydown" }],
    moves: false,
    name: "Space typed into the editor",
  },
  {
    entry: "Space, an arrow, Home or End in a field",
    input: [{ into: () => document.createElement("textarea"), key: "ArrowDown", type: "keydown" }],
    moves: false,
    name: "an arrow in a comment box",
  },
  {
    entry: "Space on a button, a checkbox or a radio",
    input: [{ into: () => document.createElement("button"), key: " ", type: "keydown" }],
    moves: false,
    name: "Space on a button",
  },
  {
    entry: "Space on a button, a checkbox or a radio",
    input: [{ into: () => anInput("checkbox"), key: " ", type: "keydown" }],
    moves: false,
    name: "Space on a checkbox",
  },
  {
    entry: "Space on a button, a checkbox or a radio",
    input: [{ into: () => anInput("radio"), key: " ", type: "keydown" }],
    moves: false,
    name: "Space on a radio",
  },
  {
    entry: "Space, an arrow, Home or End anywhere else",
    input: [{ key: "ArrowDown", type: "keydown" }],
    moves: true,
    name: "an arrow on the page",
  },
  {
    entry: "Space, an arrow, Home or End anywhere else",
    input: [{ into: () => anInput("checkbox"), key: "ArrowUp", type: "keydown" }],
    moves: true,
    name: "an arrow from a checkbox",
  },
  {
    entry: "Space, an arrow, Home or End anywhere else",
    input: [{ into: () => anInput("radio"), key: "Home", type: "keydown" }],
    moves: true,
    name: "Home from a radio",
  },
  {
    entry: "Space, an arrow, Home or End anywhere else",
    input: [{ into: () => anInput("button"), key: "End", type: "keydown" }],
    moves: true,
    name: "End from an input button",
  },
  {
    entry: "Space, an arrow, Home or End anywhere else",
    input: [{ into: () => document.createElement("button"), key: "ArrowDown", type: "keydown" }],
    moves: true,
    name: "an arrow from a button",
  },
  {
    entry: "every other key",
    input: [{ held: { shiftKey: true }, key: "Shift", type: "keydown" }],
    moves: false,
    name: "a modifier",
  },
  {
    entry: "every other key",
    input: [{ into: theEditor, key: "e", type: "keydown" }],
    moves: false,
    name: "a letter typed into the editor",
  },
  {
    entry: "every other key",
    input: [
      { held: { ctrlKey: true }, key: "Control", type: "keydown" },
      { held: { ctrlKey: true }, key: "c", type: "keydown" },
    ],
    moves: false,
    name: "a copy",
  },
  {
    entry: "every other key",
    input: [{ key: "Escape", type: "keydown" }],
    moves: false,
    name: "Escape",
  },
];
