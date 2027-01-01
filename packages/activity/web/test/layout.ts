import { act } from "react";

type Observer = { fire(): void; watches(element: Element): boolean };

/**
 * Lays out each table's box for `run`, as happy-dom computes no layout: a box that holds a table
 * is `width` pixels wide and the table 100 pixels per header cell. Resize observers are kept, so
 * `resize` changes the box's width and tells only the observers that watch a box, as a browser
 * does when the screen changes, and `resizeTables` changes each header cell's width and tells
 * only the observers that watch a table, as a browser does when a table's content grows inside
 * a box of the same width.
 */
export function withBoxWidth<T>(
  width: number,
  run: (resize: (width: number) => void, resizeTables: (cellWidth: number) => void) => T
): T {
  let boxWidth = width;
  let cellWidth = 100;
  const observers = new Set<Observer>();
  class FakeResizeObserver {
    private readonly targets = new Set<Element>();
    constructor(private readonly callback: ResizeObserverCallback) {}
    observe(target: Element) {
      this.targets.add(target);
      observers.add(this);
    }
    unobserve(target: Element) {
      this.targets.delete(target);
    }
    disconnect() {
      this.targets.clear();
      observers.delete(this);
    }
    watches(element: Element) {
      return this.targets.has(element);
    }
    fire() {
      this.callback([], this as unknown as ResizeObserver);
    }
  }
  const prototype = HTMLElement.prototype;
  const saved = {
    observer: globalThis.ResizeObserver,
    scrollWidth: Object.getOwnPropertyDescriptor(prototype, "scrollWidth"),
    clientWidth: Object.getOwnPropertyDescriptor(prototype, "clientWidth"),
  };
  Object.defineProperty(prototype, "scrollWidth", {
    configurable: true,
    get(this: HTMLElement) {
      const held = this.querySelector(":scope > table");
      return held ? Math.max(boxWidth, cellWidth * held.querySelectorAll("th").length) : 0;
    },
  });
  Object.defineProperty(prototype, "clientWidth", {
    configurable: true,
    get(this: HTMLElement) {
      return this.querySelector(":scope > table") ? boxWidth : 0;
    },
  });
  globalThis.ResizeObserver = FakeResizeObserver as unknown as typeof ResizeObserver;
  // Each observer that watches one of `elements` is told once.
  const tell = (elements: Element[]) =>
    act(() => {
      for (const observer of [...observers]) {
        if (elements.some((element) => observer.watches(element))) observer.fire();
      }
    });
  const resize = (next: number) => {
    boxWidth = next;
    const boxes = [...document.querySelectorAll("table")].map((table) => table.parentElement);
    tell(boxes.filter((box) => box !== null));
  };
  const resizeTables = (next: number) => {
    cellWidth = next;
    tell([...document.querySelectorAll("table")]);
  };
  try {
    return run(resize, resizeTables);
  } finally {
    globalThis.ResizeObserver = saved.observer;
    for (const name of ["scrollWidth", "clientWidth"] as const) {
      const descriptor = saved[name];
      if (descriptor) Object.defineProperty(prototype, name, descriptor);
      else Reflect.deleteProperty(prototype, name);
    }
  }
}
