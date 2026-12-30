import { afterEach, beforeEach, expect, test } from "bun:test";

import { afterFrameAndTasks } from "../../__tests__/frames";
import { installResizeObserver, type ResizeControl } from "../../__tests__/scroll-box";
import { type ComposerNarrowingRoom, measuredComposerRoom } from "./composer-narrowing-room";

let area: HTMLElement;
let right: HTMLElement;
let header: HTMLElement;
let form: HTMLElement;
let footer: HTMLElement;
let thread: HTMLElement;
let input: HTMLTextAreaElement;
let room: ComposerNarrowingRoom | null;
let resize: ResizeControl;

function measured<T extends HTMLElement>(element: T, height: number): T {
  element.getBoundingClientRect = () => new DOMRect(0, 0, 454, height);
  return element;
}

beforeEach(() => {
  resize = installResizeObserver();
  room = null;
  area = document.createElement("div");
  const left = document.createElement("section");
  left.setAttribute("data-pane", "left");
  right = document.createElement("section");
  right.setAttribute("data-pane", "right");
  const view = document.createElement("div");
  header = measured(document.createElement("header"), 32);
  header.style.setProperty("min-height", "8px", "important");
  const body = document.createElement("div");
  const transcript = document.createElement("div");
  thread = measured(document.createElement("div"), 627);
  thread.setAttribute("data-live-thread", "");
  transcript.append(thread);
  form = measured(document.createElement("form"), 93);
  input = measured(document.createElement("textarea"), 56);
  input.setAttribute("data-agent-message", "");
  input.style.maxHeight = "360px";
  form.append(input);
  body.append(transcript, form);
  footer = measured(document.createElement("div"), 76);
  footer.setAttribute("data-agent-footer", "");
  view.append(header, body, footer);
  left.append(view);
  area.append(left, right);
  document.body.append(area);
});

afterEach(() => {
  room?.release();
  area.remove();
  resize.restore();
});

function reserve(): void {
  room = measuredComposerRoom(null, area, true, true);
  expect(room).not.toBeNull();
  right.remove();
  room?.commit(false);
}

function expectHeld(): void {
  expect(header.style.minHeight).toBe("32px");
  expect(form.style.minHeight).toBe("93px");
  expect(footer.style.minHeight).toBe("76px");
  expect(input.style.minHeight).toBe("56px");
}

function expectLetGo(footerMinimum = ""): void {
  expect(header.style.minHeight).toBe("8px");
  expect(header.style.getPropertyPriority("min-height")).toBe("important");
  expect(form.style.minHeight).toBe("");
  expect(footer.style.minHeight).toBe(footerMinimum);
  expect(input.style.minHeight).toBe("");
  expect(resize.live()).toBe(0);
}

test("a key after a press that ended in another tab lets the held chrome go", async () => {
  reserve();
  expectHeld();
  thread.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true, pointerId: 1 }));
  await afterFrameAndTasks();
  expectHeld();
  document.body.dispatchEvent(new KeyboardEvent("keydown", { bubbles: true, key: "ArrowDown" }));
  await afterFrameAndTasks();
  expectLetGo();
});

test("a right press that opens the context menu lets the held chrome go", async () => {
  reserve();
  thread.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true, button: 2, pointerId: 1 }));
  thread.dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, button: 2 }));
  await afterFrameAndTasks();
  expectLetGo();
});

test("a middle press that ends with no click lets the held chrome go", async () => {
  reserve();
  thread.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true, button: 1, pointerId: 1 }));
  thread.dispatchEvent(new PointerEvent("pointerup", { bubbles: true, button: 1, pointerId: 1 }));
  thread.dispatchEvent(new MouseEvent("auxclick", { bubbles: true, button: 1 }));
  await afterFrameAndTasks();
  expectLetGo();
});

test("a press keeps the held chrome still until its click lands", async () => {
  reserve();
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
  reserve();
  Object.defineProperty(document, "visibilityState", { configurable: true, get: () => "hidden" });
  try {
    document.dispatchEvent(new Event("visibilitychange"));
    expectLetGo();
  } finally {
    Reflect.deleteProperty(document, "visibilityState");
  }
});

test("the window losing focus lets the held chrome go, and a box losing it does not", () => {
  reserve();
  input.dispatchEvent(new FocusEvent("blur"));
  expectHeld();
  window.dispatchEvent(new FocusEvent("blur"));
  expectLetGo();
});

test.each(["", "A draft that wraps in the split."])(
  "passive pane loss keeps the session footer's room until the reader types: %j",
  (draft) => {
    input.value = draft;
    footer.style.minHeight = "20px";
    room = measuredComposerRoom(null, area, true, true);
    expect(room).not.toBeNull();
    expectHeld();
    right.remove();
    room?.commit(false);
    expect(footer.style.minHeight).toBe("76px");

    input.dispatchEvent(new Event("beforeinput", { bubbles: true }));
    expectLetGo("20px");
  }
);

test("a reader-caused pane loss leaves the footer and draft free to shrink", () => {
  input.value = "A wrapping draft.";
  footer.style.minHeight = "20px";
  room = measuredComposerRoom(null, area, true, true);
  expect(room).not.toBeNull();
  expectHeld();
  right.remove();
  room?.commit(true);
  expectLetGo("20px");
});

test("a later window resize releases both the passive footer and draft reservations", async () => {
  input.value = "A wrapping draft.";
  footer.style.minHeight = "20px";
  reserve();
  expectHeld();
  const width = window.innerWidth;
  const descriptor = Object.getOwnPropertyDescriptor(window, "innerWidth");
  try {
    Object.defineProperty(window, "innerWidth", { configurable: true, value: width + 24 });
    window.dispatchEvent(new Event("resize"));
    await afterFrameAndTasks();
    expectLetGo("20px");
  } finally {
    if (descriptor === undefined) Reflect.deleteProperty(window, "innerWidth");
    else Object.defineProperty(window, "innerWidth", descriptor);
  }
});
