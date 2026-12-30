import { expect, test } from "bun:test";

import { installResizeObserver } from "./scroll-box";

test("an observer that disconnects and observes again still hears its target resize", () => {
  const control = installResizeObserver();
  try {
    const target = document.createElement("div");
    let heard = 0;
    const observer = new ResizeObserver(() => {
      heard += 1;
    });
    observer.observe(target);
    observer.disconnect();
    observer.observe(target);
    control.resize(target);
    expect(heard).toBe(1);
  } finally {
    control.restore();
  }
});

test("an observer hears no target it disconnected from or unobserved, as a browser's does", () => {
  const control = installResizeObserver();
  try {
    const [first, second, third] = ["first", "second", "third"].map((id) => {
      const element = document.createElement("div");
      element.id = id;
      return element;
    });
    if (first === undefined || second === undefined || third === undefined) {
      throw new Error("three targets were not made");
    }
    const heard: number[] = [];
    const observer = new ResizeObserver(() => {
      heard.push(heard.length);
    });
    observer.observe(first);
    observer.disconnect();
    observer.observe(second);
    observer.observe(third);
    observer.unobserve(third);
    control.resize(first);
    control.resize(third);
    expect(heard, "a target the observer no longer watches").toEqual([]);
    expect(control.observed()).toEqual([second]);
    control.resize(second);
    expect(heard).toEqual([0]);
  } finally {
    control.restore();
  }
});
