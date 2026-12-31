import { act } from "react";

type Observer = { fire(): void };

/**
 * Lays out each table's box for `run`, as happy-dom computes no layout: a box that holds a table
 * is `width` pixels wide and the table 100 pixels per header cell. Resize observers are kept, so
 * `resize` changes the width and tells them, as a browser does when the screen changes.
 */
export function withBoxWidth<T>(width: number, run: (resize: (width: number) => void) => T): T {
  let boxWidth = width;
  const observers = new Set<Observer>();
  class FakeResizeObserver {
    constructor(private readonly callback: ResizeObserverCallback) {}
    observe() {
      observers.add(this);
    }
    unobserve() {}
    disconnect() {
      observers.delete(this);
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
      return held ? Math.max(boxWidth, 100 * held.querySelectorAll("th").length) : 0;
    },
  });
  Object.defineProperty(prototype, "clientWidth", {
    configurable: true,
    get(this: HTMLElement) {
      return this.querySelector(":scope > table") ? boxWidth : 0;
    },
  });
  globalThis.ResizeObserver = FakeResizeObserver as unknown as typeof ResizeObserver;
  const resize = (next: number) => {
    boxWidth = next;
    act(() => {
      for (const observer of [...observers]) observer.fire();
    });
  };
  try {
    return run(resize);
  } finally {
    globalThis.ResizeObserver = saved.observer;
    for (const name of ["scrollWidth", "clientWidth"] as const) {
      const descriptor = saved[name];
      if (descriptor) Object.defineProperty(prototype, name, descriptor);
      else Reflect.deleteProperty(prototype, name);
    }
  }
}
