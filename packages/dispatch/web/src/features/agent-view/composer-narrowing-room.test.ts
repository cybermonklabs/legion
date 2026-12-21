import { afterEach, beforeEach, expect, spyOn, test } from "bun:test";
import { act, cleanup, render, screen } from "@testing-library/react";
import { createElement, useRef } from "react";

import { afterFrameAndTasks } from "../../__tests__/frames";
import { installResizeObserver, type ResizeControl } from "../../__tests__/scroll-box";
import {
  type ComposerNarrowingRoom,
  measuredComposerRoom,
  reserveComposerRoom,
} from "./composer-narrowing-room";
import { FOCUS_PENDING, useWorkspaceFocusFallback } from "./workspace-focus";

let pane: HTMLElement;
let input: HTMLTextAreaElement;
let button: HTMLButtonElement;
let room: ComposerNarrowingRoom | null;
let resize: ResizeControl;
const spies: { mockRestore: () => void }[] = [];

beforeEach(() => {
  resize = installResizeObserver();
  room = null;
  pane = document.createElement("section");
  pane.setAttribute("data-pane", "left");
  input = document.createElement("textarea");
  input.setAttribute("data-agent-message", "");
  input.value = "A draft that wrapped in the split.";
  input.style.setProperty("min-height", "20px", "important");
  input.style.maxHeight = "240px";
  button = document.createElement("button");
  button.type = "button";
  pane.append(input, button);
  document.body.append(pane);
  spies.push(spyOn(input, "getBoundingClientRect").mockReturnValue(new DOMRect(0, 0, 390, 56)));
});

afterEach(() => {
  room?.release();
  cleanup();
  pane.remove();
  resize.restore();
  for (const spy of spies.splice(0)) spy.mockRestore();
});

test("the pre-commit room restores the original inline minimum and priority for a caused loss", () => {
  room = reserveComposerRoom(pane);
  expect(room).not.toBeNull();
  expect(input.style.minHeight).toBe("56px");
  expect(resize.live()).toBe(0);
  room?.commit(true);
  expect(input.style.minHeight).toBe("20px");
  expect(input.style.getPropertyPriority("min-height")).toBe("important");
  expect(resize.live()).toBe(0);
});

// The pane area narrows while the right pane is drawn, so the retained left composer's room is
// reserved, and widens again before React commits the narrow width: the right pane is still
// drawn, no commit takes it away, and none would ever commit or release that room.
test("a narrowing that widens again before its commit lets go of the room it reserved", () => {
  const area = document.createElement("div");
  const right = document.createElement("section");
  right.setAttribute("data-pane", "right");
  area.append(pane, right);
  document.body.append(area);
  try {
    room = measuredComposerRoom(null, area, true, true);
    expect(room).not.toBeNull();
    expect(input.style.minHeight).toBe("56px");
    room = measuredComposerRoom(room, area, false, true);
    expect(room).toBeNull();
    expect(input.style.minHeight).toBe("20px");
    expect(input.style.getPropertyPriority("min-height")).toBe("important");
  } finally {
    area.remove();
  }
});

test("a retained room survives passive autosize and a later commit's unrelated cause", async () => {
  room = reserveComposerRoom(pane);
  room?.commit(false);
  input.style.height = "44px";
  resize.resize(input);
  await afterFrameAndTasks();
  expect(input.style.minHeight).toBe("56px");
  expect(resize.observed()).toContain(input);
  room?.commit(true);
  expect(input.style.minHeight).toBe("56px");
});

for (const type of ["beforeinput", "input", "paste", "drop", "submit", "keydown"] as const) {
  test(`${type} resumes natural fitting and disconnects the room's watches`, () => {
    room = reserveComposerRoom(pane);
    room?.commit(false);
    expect(resize.live()).toBe(1);
    input.dispatchEvent(new Event(type, { bubbles: true }));
    expect(input.style.minHeight).toBe("20px");
    expect(input.style.getPropertyPriority("min-height")).toBe("important");
    expect(resize.live()).toBe(0);
  });
}

test("pointer focus and a second pending press keep controls still until their click finishes", async () => {
  room = reserveComposerRoom(pane);
  room?.commit(false);
  button.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true, pointerId: 1 }));
  button.focus();
  expect(input.style.minHeight).toBe("56px");
  button.dispatchEvent(new PointerEvent("pointerup", { bubbles: true, pointerId: 1 }));
  button.click();
  expect(input.style.minHeight).toBe("56px");
  button.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true, pointerId: 2 }));
  await afterFrameAndTasks();
  expect(input.style.minHeight).toBe("56px");
  button.dispatchEvent(new PointerEvent("pointerup", { bubbles: true, pointerId: 2 }));
  await afterFrameAndTasks();
  expect(input.style.minHeight).toBe("56px");
  let atClick = "";
  button.addEventListener("click", () => {
    atClick = input.style.minHeight;
  });
  button.click();
  await afterFrameAndTasks();
  expect(atClick).toBe("56px");
  expect(input.style.minHeight).toBe("20px");
  expect(resize.live()).toBe(0);
});

test("release cancels a click's pending frame and removes a minimum that was originally absent", async () => {
  input.style.removeProperty("min-height");
  room = reserveComposerRoom(pane);
  room?.commit(false);
  button.click();
  room?.release();
  expect(input.style.minHeight).toBe("");
  input.style.minHeight = "72px";
  await afterFrameAndTasks();
  expect(input.style.minHeight).toBe("72px");
  expect(resize.live()).toBe(0);
});

test("a reduced CSS cap releases even when the held minimum would override it", async () => {
  room = reserveComposerRoom(pane);
  room?.commit(false);
  input.style.maxHeight = "0px";
  await afterFrameAndTasks();
  expect(input.style.minHeight).toBe("20px");
  expect(resize.live()).toBe(0);
});

test("a real viewport resize releases the room", async () => {
  const viewport = window as unknown as {
    happyDOM: { setViewport: (size: { height: number }) => void };
  };
  const height = window.innerHeight;
  room = reserveComposerRoom(pane);
  room?.commit(false);
  try {
    viewport.happyDOM.setViewport({ height: height - 100 });
    await afterFrameAndTasks();
    expect(input.style.minHeight).toBe("20px");
    expect(resize.live()).toBe(0);
  } finally {
    viewport.happyDOM.setViewport({ height });
  }
});

test("an empty draft keeps the existing empty-composer path", () => {
  input.value = "";
  expect(reserveComposerRoom(pane)).toBeNull();
  expect(input.style.minHeight).toBe("20px");
  expect(resize.live()).toBe(0);
});

test("a pending focus target keeps no cause for a later geometry change", async () => {
  let focusCause = () => false;
  let layoutCause = () => false;
  function Workspace({ removed }: { removed: boolean }) {
    const root = useRef<HTMLDivElement>(null);
    useWorkspaceFocusFallback(
      root,
      undefined,
      {
        area: root,
        areaWidth: 0,
        focusOnNarrowing: (focus, layout) => {
          focusCause = focus;
          layoutCause = layout;
        },
        shown: true,
      },
      () => FOCUS_PENDING
    );
    return createElement(
      "div",
      { ref: root },
      removed ? null : createElement("button", { type: "button" }, "Resize source")
    );
  }
  const viewport = window as unknown as {
    happyDOM: { setViewport: (size: { width: number }) => void };
  };
  const width = window.innerWidth;
  const { rerender } = render(createElement(Workspace, { removed: false }));
  act(() => screen.getByRole("button", { name: "Resize source" }).focus());
  try {
    act(() => viewport.happyDOM.setViewport({ width: width - 16 }));
    rerender(createElement(Workspace, { removed: true }));
    resize.resize();
    await afterFrameAndTasks();
    expect(focusCause()).toBe(true);
    expect(layoutCause()).toBe(false);
  } finally {
    act(() => viewport.happyDOM.setViewport({ width }));
  }
});
