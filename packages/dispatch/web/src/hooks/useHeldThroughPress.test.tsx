import { afterEach, beforeEach, expect, jest, test } from "bun:test";
import { act, render, screen } from "@testing-library/react";
import type { ReactNode } from "react";

import { LATEST_TAP_CLICK_MS, useHeldThroughPress } from "./useHeldThroughPress";

function Words({ current }: { current: string }): ReactNode {
  const { drawn, holdThroughPress } = useHeldThroughPress(current);
  return (
    <button onPointerDown={holdThroughPress} type="button">
      {drawn}
    </button>
  );
}

const button = () => screen.getByRole("button");
const send = (event: Event, target: EventTarget = button()) =>
  act(() => target.dispatchEvent(event));
const down = (pointer: PointerEventInit = {}, target: EventTarget = button()) =>
  send(new PointerEvent("pointerdown", { bubbles: true, ...pointer }), target);
const up = (pointer: PointerEventInit = {}, target: EventTarget = button()) =>
  send(new PointerEvent("pointerup", { bubbles: true, ...pointer }), target);
const click = (pointer: PointerEventInit = {}, target: EventTarget = button()) =>
  send(new PointerEvent("click", { bubbles: true, detail: 1, ...pointer }), target);
const mouse = { pointerId: 1, pointerType: "mouse" };
const finger = { pointerId: 2, pointerType: "touch" };
const pen = { pointerId: 4, pointerType: "pen" };
const hover = (pointer: PointerEventInit) =>
  send(new PointerEvent("pointermove", { bubbles: true, buttons: 0, ...pointer }));
const pass = (ms: number) => act(() => jest.advanceTimersByTime(ms));

beforeEach(() => {
  jest.useFakeTimers();
});

afterEach(() => {
  jest.useRealTimers();
});

test("what a press began on stays drawn until a task after its click", () => {
  const view = render(<Words current="before" />);
  down(finger);
  view.rerender(<Words current="after" />);
  pass(5_000);
  up(finger);
  pass(LATEST_TAP_CLICK_MS - 1);
  expect(button()).toHaveTextContent("before");
  click(finger);
  expect(button()).toHaveTextContent("before");
  pass(0);
  expect(button()).toHaveTextContent("after");
  view.unmount();
});

test("a finger's press that ends with no click lets go 1 s after the lift, when its click is no longer awaited", () => {
  const view = render(<Words current="before" />);
  down(finger);
  view.rerender(<Words current="after" />);
  up(finger);
  pass(999);
  expect(button()).toHaveTextContent("before");
  pass(1);
  pass(0);
  expect(button()).toHaveTextContent("after");
  view.unmount();
});

test("a mouse's press that ends with no click lets go a task later, since its click comes at once or never", () => {
  const view = render(<Words current="before" />);
  down(mouse);
  view.rerender(<Words current="after" />);
  up(mouse);
  expect(button()).toHaveTextContent("before");
  pass(0);
  expect(button()).toHaveTextContent("after");
  view.unmount();
});

for (const [end, event] of [
  ["pointercancel", () => new PointerEvent("pointercancel", { bubbles: true, ...finger })],
  ["contextmenu", () => new PointerEvent("contextmenu", { bubbles: true, ...finger })],
  ["a contextmenu that names no pointer", () => new MouseEvent("contextmenu", { bubbles: true })],
] as const) {
  test(`a press that ends in ${end} lets go a task later, since no click follows it`, () => {
    const view = render(<Words current="before" />);
    down(finger);
    view.rerender(<Words current="after" />);
    send(event());
    expect(button()).toHaveTextContent("before");
    pass(0);
    expect(button()).toHaveTextContent("after");
    view.unmount();
  });
}

test("a press lets go when the window loses the focus, and not when a control in it does", () => {
  const view = render(<Words current="before" />);
  down();
  view.rerender(<Words current="after" />);
  send(new FocusEvent("blur"));
  pass(5_000);
  expect(button()).toHaveTextContent("before");
  send(new FocusEvent("blur"), window);
  pass(0);
  expect(button()).toHaveTextContent("after");
  view.unmount();
});

test("a press that begins before the last one let go holds what is drawn", () => {
  const view = render(<Words current="before" />);
  down();
  view.rerender(<Words current="after" />);
  send(new PointerEvent("pointerup", { bubbles: true }));
  pass(50);
  down();
  pass(5_000);
  expect(button()).toHaveTextContent("before");
  up();
  click();
  pass(0);
  expect(button()).toHaveTextContent("after");
  view.unmount();
});

test("a click no pointer of the press made, such as Enter on another control, does not let go", () => {
  const view = render(<Words current="before" />);
  down(mouse);
  view.rerender(<Words current="after" />);
  send(new MouseEvent("click", { bubbles: true }), document.body);
  click({ detail: 0, pointerId: -1, pointerType: "" }, document.body);
  pass(5_000);
  expect(button()).toHaveTextContent("before");
  up(mouse);
  click(mouse);
  pass(0);
  expect(button()).toHaveTextContent("after");
  view.unmount();
});

test("a tap elsewhere on a touch screen does not let go of a mouse's press", () => {
  const view = render(<Words current="before" />);
  down(mouse);
  view.rerender(<Words current="after" />);
  down({ ...finger, isPrimary: true }, document.body);
  up(finger, document.body);
  click(finger, document.body);
  pass(5_000);
  expect(button()).toHaveTextContent("before");
  up(mouse);
  expect(button()).toHaveTextContent("before");
  pass(0);
  expect(button()).toHaveTextContent("after");
  view.unmount();
});

for (const [first, second] of [
  [mouse, finger],
  [finger, mouse],
] as const) {
  for (const [lifted, stays] of [
    [first, second],
    [second, first],
  ] as const) {
    test(`a ${second.pointerType} pressed during a ${first.pointerType}'s press: the ${stays.pointerType} keeps the hold after the ${lifted.pointerType} is released and clicked`, () => {
      const view = render(<Words current="before" />);
      down(first);
      view.rerender(<Words current="after" />);
      if (second === mouse) hover(mouse);
      down(second);
      up(lifted);
      click(lifted);
      pass(5_000);
      expect(button()).toHaveTextContent("before");
      up(stays);
      click(stays);
      pass(0);
      expect(button()).toHaveTextContent("after");
      view.unmount();
    });
  }
}

test("a keyboard click after a finger lifts does not end the wait for the finger's click", () => {
  const view = render(<Words current="before" />);
  down(finger);
  view.rerender(<Words current="after" />);
  up(finger);
  send(new MouseEvent("click", { bubbles: true }), document.body);
  click({ detail: 0, pointerId: -1, pointerType: "" }, document.body);
  pass(LATEST_TAP_CLICK_MS / 2);
  expect(button()).toHaveTextContent("before");
  click(finger);
  expect(button()).toHaveTextContent("before");
  pass(0);
  expect(button()).toHaveTextContent("after");
  view.unmount();
});

test("after a mouse is released and clicked while a finger is down, the finger's late click is awaited", () => {
  const view = render(<Words current="before" />);
  down(mouse);
  view.rerender(<Words current="after" />);
  down(finger);
  up(mouse);
  click(mouse);
  pass(LATEST_TAP_CLICK_MS / 2);
  expect(button()).toHaveTextContent("before");
  up(finger);
  pass(LATEST_TAP_CLICK_MS / 2);
  expect(button()).toHaveTextContent("before");
  click(finger);
  pass(0);
  expect(button()).toHaveTextContent("after");
  view.unmount();
});

test("a mouse released after a finger lifts leaves the finger's wait, and the mouse's click, which names no lifted pointer, ends it", () => {
  const view = render(<Words current="before" />);
  down(mouse);
  view.rerender(<Words current="after" />);
  down(finger);
  up(finger);
  pass(LATEST_TAP_CLICK_MS / 2);
  expect(button()).toHaveTextContent("before");
  up(mouse);
  pass(0);
  expect(button()).toHaveTextContent("before");
  click(mouse);
  pass(0);
  expect(button()).toHaveTextContent("after");
  view.unmount();
});

test("a click that names one of two lifted fingers leaves the wait for the other's click", () => {
  const other = { pointerId: 3, pointerType: "touch" };
  const view = render(<Words current="before" />);
  down({ ...finger, isPrimary: true });
  view.rerender(<Words current="after" />);
  down(other);
  up(finger);
  up(other);
  click(finger);
  pass(LATEST_TAP_CLICK_MS / 2);
  expect(button()).toHaveTextContent("before");
  click(other);
  pass(0);
  expect(button()).toHaveTextContent("after");
  view.unmount();
});

for (const [lost, signal, after] of [
  [mouse, "a move of that mouse with no button down", () => hover(mouse)],
  [
    finger,
    "a new first touch",
    () => down({ ...finger, isPrimary: true, pointerId: 3 }, document.body),
  ],
  [pen, "a move of that pen with no button down", () => hover(pen)],
] as const) {
  test(`a ${lost.pointerType} press whose release never comes ends at ${signal}`, () => {
    const view = render(<Words current="before" />);
    down(lost);
    view.rerender(<Words current="after" />);
    pass(60_000);
    expect(button()).toHaveTextContent("before");
    after();
    pass(0);
    expect(button()).toHaveTextContent("after");
    view.unmount();
  });
}

for (const [held, other] of [
  [mouse, pen],
  [pen, mouse],
] as const) {
  for (const [where, target] of [
    ["on the card", button],
    ["elsewhere on the page", () => document.body],
  ] as const) {
    test(`a ${other.pointerType} pressed ${where} while a ${held.pointerType} is down on the card does not end the ${held.pointerType}'s press`, () => {
      const view = render(<Words current="before" />);
      down(held);
      view.rerender(<Words current="after" />);
      down(other, target());
      pass(5_000);
      expect(button()).toHaveTextContent("before");
      up(other, target());
      click(other, target());
      pass(5_000);
      expect(button()).toHaveTextContent("before");
      up(held);
      click(held);
      pass(0);
      expect(button()).toHaveTextContent("after");
      view.unmount();
    });
  }
}

test("a context menu after a finger lifts ends the wait for its click", () => {
  const view = render(<Words current="before" />);
  down(finger);
  view.rerender(<Words current="after" />);
  up(finger);
  send(new PointerEvent("contextmenu", { bubbles: true, ...finger }));
  pass(0);
  expect(button()).toHaveTextContent("after");
  view.unmount();
});
