import { afterEach, expect, test } from "bun:test";
// biome-ignore lint/style/noRestrictedImports: a press that is held while a second pointer moves, and the loss of the capture that ends it, are events user-event has no form for
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { type ReactNode, useState } from "react";

import { ResizeHandle } from "./ResizeHandle";

afterEach(cleanup);

function Column({ arrowKeys, reversed }: { arrowKeys?: boolean; reversed?: boolean }): ReactNode {
  const [width, setWidth] = useState(300);
  return (
    <ResizeHandle
      arrowKeys={arrowKeys}
      className=""
      controls="column"
      label="Resize"
      max={900}
      min={100}
      onReset={() => setWidth(300)}
      onResize={setWidth}
      reversed={reversed}
      value={width}
    />
  );
}

function handle(): HTMLElement {
  return screen.getByRole("separator", { name: "Resize" });
}

function press(pointerId: number, clientX: number): void {
  fireEvent.pointerDown(handle(), { button: 0, clientX, pointerId });
}

function move(pointerId: number, clientX: number): void {
  fireEvent.pointerMove(handle(), { clientX, pointerId });
}

function expectWidth(width: number): void {
  expect(handle().getAttribute("aria-valuenow")).toBe(String(width));
}

test.each([
  { left: 276, moved: 340, reversed: false },
  { left: 324, moved: 260, reversed: true },
])(
  "an arrow key moves it 24 px and a drag moves it with the pointer: reversed $reversed",
  ({ left, moved, reversed }) => {
    render(<Column reversed={reversed} />);
    fireEvent.keyDown(handle(), { key: "ArrowLeft" });
    expectWidth(left);
    fireEvent.keyDown(handle(), { key: "ArrowRight" });
    expectWidth(300);

    press(1, 50);
    move(1, 90);
    expectWidth(moved);
    fireEvent.lostPointerCapture(handle(), { pointerId: 1 });
    move(1, 200);
    expectWidth(moved);
    fireEvent.doubleClick(handle());
    expectWidth(300);
  }
);

test("a second finger takes over no drag, and keys bound elsewhere move nothing here", () => {
  render(<Column arrowKeys={false} />);
  press(1, 50);
  press(2, 400);
  move(2, 500);
  expectWidth(300);
  move(1, 60);
  expectWidth(310);
  fireEvent.keyDown(handle(), { key: "ArrowLeft" });
  expectWidth(310);
});
