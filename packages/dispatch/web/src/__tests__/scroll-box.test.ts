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
