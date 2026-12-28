import { afterEach, beforeEach, expect, jest, test } from "bun:test";
import { act, render, screen } from "@testing-library/react";
import type { ReactNode } from "react";

import { useHeldThroughPress } from "./useHeldThroughPress";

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
const down = () => send(new PointerEvent("pointerdown", { bubbles: true }));
const pass = (ms: number) => act(() => jest.advanceTimersByTime(ms));

beforeEach(() => {
  jest.useFakeTimers();
});

afterEach(() => {
  jest.useRealTimers();
});

test("what a press began on stays drawn until a task after its click", () => {
  const view = render(<Words current="before" />);
  down();
  view.rerender(<Words current="after" />);
  pass(5_000);
  send(new PointerEvent("pointerup", { bubbles: true }));
  pass(50);
  expect(button()).toHaveTextContent("before");
  send(new MouseEvent("click", { bubbles: true }));
  expect(button()).toHaveTextContent("before");
  pass(0);
  expect(button()).toHaveTextContent("after");
  view.unmount();
});

for (const end of ["pointerup", "pointercancel", "contextmenu"]) {
  test(`a press that ends in ${end} with no click lets go 100 ms later`, () => {
    const view = render(<Words current="before" />);
    down();
    view.rerender(<Words current="after" />);
    send(new PointerEvent(end, { bubbles: true }));
    pass(99);
    expect(button()).toHaveTextContent("before");
    pass(1);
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
  send(new MouseEvent("click", { bubbles: true }));
  pass(0);
  expect(button()).toHaveTextContent("after");
  view.unmount();
});
