import { afterEach, beforeEach, expect, spyOn, test } from "bun:test";

import { afterFrameAndTasks } from "../../__tests__/frames";
import { installResizeObserver, type ResizeControl } from "../../__tests__/scroll-box";
import { type ComposerNarrowingRoom, measuredComposerRoom } from "./composer-narrowing-room";

let area: HTMLElement;
let header: HTMLElement;
let footer: HTMLElement;
let thread: HTMLElement;
let input: HTMLTextAreaElement;
let room: ComposerNarrowingRoom | null;
let resize: ResizeControl;
const spies: { mockRestore: () => void }[] = [];

function measured<T extends HTMLElement>(element: T, height: number): T {
  const box: HTMLElement = element;
  spies.push(spyOn(box, "getBoundingClientRect").mockReturnValue(new DOMRect(0, 0, 454, height)));
  return element;
}

beforeEach(() => {
  resize = installResizeObserver();
  area = document.createElement("div");
  const left = document.createElement("section");
  left.setAttribute("data-pane", "left");
  const right = document.createElement("section");
  right.setAttribute("data-pane", "right");
  const view = document.createElement("div");
  header = measured(document.createElement("header"), 32);
  header.style.setProperty("min-height", "8px", "important");
  const body = document.createElement("div");
  thread = measured(document.createElement("div"), 627);
  thread.setAttribute("data-live-thread", "");
  const form = measured(document.createElement("form"), 93);
  input = measured(document.createElement("textarea"), 56);
  input.setAttribute("data-agent-message", "");
  form.append(input);
  body.append(thread, form);
  footer = measured(document.createElement("div"), 76);
  view.append(header, body, footer);
  left.append(view);
  area.append(left, right);
  document.body.append(area);
  room = measuredComposerRoom(null, area, true, true);
  room?.commit(false);
});

afterEach(() => {
  room?.release();
  area.remove();
  resize.restore();
  for (const spy of spies.splice(0)) spy.mockRestore();
});

function expectHeld(): void {
  expect(header.style.minHeight).toBe("32px");
  expect(footer.style.minHeight).toBe("76px");
  expect(input.style.minHeight).toBe("56px");
}

function expectLetGo(): void {
  expect(header.style.minHeight).toBe("8px");
  expect(header.style.getPropertyPriority("min-height")).toBe("important");
  expect(footer.style.minHeight).toBe("");
  expect(input.style.minHeight).toBe("");
  expect(resize.live()).toBe(0);
}

test("a key after a press that ended in another tab lets the held chrome go", async () => {
  expectHeld();
  thread.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true, pointerId: 1 }));
  await afterFrameAndTasks();
  expectHeld();
  document.body.dispatchEvent(new KeyboardEvent("keydown", { bubbles: true, key: "ArrowDown" }));
  await afterFrameAndTasks();
  expectLetGo();
});

test("a right press that opens the context menu lets the held chrome go", async () => {
  thread.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true, button: 2, pointerId: 1 }));
  thread.dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, button: 2 }));
  await afterFrameAndTasks();
  expectLetGo();
});

test("a middle press that ends with no click lets the held chrome go", async () => {
  thread.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true, button: 1, pointerId: 1 }));
  thread.dispatchEvent(new PointerEvent("pointerup", { bubbles: true, button: 1, pointerId: 1 }));
  thread.dispatchEvent(new MouseEvent("auxclick", { bubbles: true, button: 1 }));
  await afterFrameAndTasks();
  expectLetGo();
});

test("a press keeps the held chrome still until its click lands", async () => {
  let atClick = "";
  thread.addEventListener("click", () => {
    atClick = footer.style.minHeight;
  });
  thread.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true, pointerId: 1 }));
  expectHeld();
  thread.dispatchEvent(new PointerEvent("pointerup", { bubbles: true, pointerId: 1 }));
  thread.click();
  expect(atClick).toBe("76px");
  await afterFrameAndTasks();
  expectLetGo();
});

test("a tab the reader hides lets the held chrome go", () => {
  Object.defineProperty(document, "visibilityState", { configurable: true, get: () => "hidden" });
  try {
    document.dispatchEvent(new Event("visibilitychange"));
    expectLetGo();
  } finally {
    Reflect.deleteProperty(document, "visibilityState");
  }
});

test("the window losing focus lets the held chrome go, and a box losing it does not", () => {
  input.dispatchEvent(new FocusEvent("blur"));
  expectHeld();
  window.dispatchEvent(new FocusEvent("blur"));
  expectLetGo();
});
