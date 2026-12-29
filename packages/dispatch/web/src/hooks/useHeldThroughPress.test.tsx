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

test("a finger's press that ends with no click lets go when its click is no longer awaited", () => {
  const view = render(<Words current="before" />);
  down(finger);
  view.rerender(<Words current="after" />);
  up(finger);
  pass(LATEST_TAP_CLICK_MS - 1);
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

test("a second pointer pressing what is held keeps it until both presses have ended", () => {
  const view = render(<Words current="before" />);
  down(mouse);
  view.rerender(<Words current="after" />);
  down(finger);
  up(finger);
  click(finger);
  pass(5_000);
  expect(button()).toHaveTextContent("before");
  up(mouse);
  click(mouse);
  pass(0);
  expect(button()).toHaveTextContent("after");
  view.unmount();
});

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

for (const lifts of [
  [finger, mouse],
  [mouse, finger],
]) {
  test(`a ${lifts[0]?.pointerType} lifted first, then a ${lifts[1]?.pointerType}, hold until the finger's late click`, () => {
    const view = render(<Words current="before" />);
    down(mouse);
    view.rerender(<Words current="after" />);
    down(finger);
    for (const pointer of lifts) up(pointer);
    pass(LATEST_TAP_CLICK_MS / 2);
    expect(button()).toHaveTextContent("before");
    click(finger);
    pass(0);
    expect(button()).toHaveTextContent("after");
    view.unmount();
  });
}

for (const [lost, after] of [
  [mouse, () => send(new PointerEvent("pointermove", { bubbles: true, buttons: 0, ...mouse }))],
  [finger, () => down({ isPrimary: true, pointerId: 3, pointerType: "touch" }, document.body)],
] as const) {
  test(`a ${lost.pointerType} press whose release never comes ends at the next input that shows it is over`, () => {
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
