import { expect, test } from "bun:test";

import { afterFrameAndTasks } from "../../__tests__/frames";
import { installResizeObserver } from "../../__tests__/scroll-box";
import { measuredComposerRoom } from "./composer-narrowing-room";

function split(draft: string) {
  const area = document.createElement("div");
  const pane = document.createElement("section");
  pane.setAttribute("data-pane", "left");
  const right = document.createElement("section");
  right.setAttribute("data-pane", "right");
  const input = document.createElement("textarea");
  input.setAttribute("data-agent-message", "");
  input.value = draft;
  input.style.maxHeight = "360px";
  input.getBoundingClientRect = () => new DOMRect(0, 0, 260, 60);
  const footer = document.createElement("div");
  footer.setAttribute("data-agent-footer", "");
  footer.style.minHeight = "20px";
  footer.getBoundingClientRect = () => new DOMRect(0, 60, 390, 76);
  pane.append(input, footer);
  area.append(pane, right);
  document.body.append(area);
  return { area, footer, input, pane, right };
}

test.each(["", "A draft that wraps in the split."])(
  "passive pane loss keeps the session footer's room until the reader types: %j",
  (draft) => {
    const sizes = installResizeObserver();
    const scene = split(draft);
    const room = measuredComposerRoom(null, scene.area, true, true);
    try {
      expect(room).not.toBeNull();
      expect(scene.footer.style.minHeight).toBe("76px");
      expect(scene.input.style.minHeight).toBe(draft === "" ? "" : "60px");
      scene.right.remove();
      room?.commit(false);
      expect(scene.footer.style.minHeight).toBe("76px");

      scene.input.dispatchEvent(new Event("beforeinput", { bubbles: true }));
      expect(scene.footer.style.minHeight).toBe("20px");
      expect(scene.input.style.minHeight).toBe("");
      expect(sizes.live()).toBe(0);
    } finally {
      room?.release();
      scene.area.remove();
      sizes.restore();
    }
  }
);

test("a reader-caused pane loss leaves the footer and draft free to shrink", () => {
  const scene = split("A wrapping draft.");
  const room = measuredComposerRoom(null, scene.area, true, true);
  try {
    expect(scene.footer.style.minHeight).toBe("76px");
    scene.right.remove();
    room?.commit(true);
    expect(scene.footer.style.minHeight).toBe("20px");
    expect(scene.input.style.minHeight).toBe("");
  } finally {
    room?.release();
    scene.area.remove();
  }
});

test("a later window resize releases both the passive footer and draft reservations", async () => {
  const sizes = installResizeObserver();
  const scene = split("A wrapping draft.");
  const room = measuredComposerRoom(null, scene.area, true, true);
  try {
    scene.right.remove();
    room?.commit(false);
    expect(scene.footer.style.minHeight).toBe("76px");
    expect(scene.input.style.minHeight).toBe("60px");
    const width = window.innerWidth;
    const descriptor = Object.getOwnPropertyDescriptor(window, "innerWidth");
    try {
      Object.defineProperty(window, "innerWidth", { configurable: true, value: width + 24 });
      window.dispatchEvent(new Event("resize"));
      await afterFrameAndTasks();
      expect(scene.footer.style.minHeight).toBe("20px");
      expect(scene.input.style.minHeight).toBe("");
      expect(sizes.live()).toBe(0);
    } finally {
      if (descriptor === undefined) Reflect.deleteProperty(window, "innerWidth");
      else Object.defineProperty(window, "innerWidth", descriptor);
    }
  } finally {
    room?.release();
    scene.area.remove();
    sizes.restore();
  }
});
