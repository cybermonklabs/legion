import { afterEach, expect, test } from "bun:test";
import { act, cleanup, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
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

function expectWidth(width: number): void {
  expect(handle().getAttribute("aria-valuenow")).toBe(String(width));
}

function pointersPressed(): number[] {
  const pressed: number[] = [];
  handle().addEventListener("pointerdown", ({ pointerId }) => pressed.push(pointerId));
  return pressed;
}

function tell(type: "lostpointercapture" | "pointercancel", pointerId: number | undefined): void {
  if (pointerId === undefined) throw new Error("no pointer was pressed");
  act(() => {
    handle().dispatchEvent(new PointerEvent(type, { bubbles: true, pointerId }));
  });
}

test.each([
  { left: 276, moved: 340, reversed: false },
  { left: 324, moved: 260, reversed: true },
])(
  "an arrow key moves it 24 px and a drag moves it with the pointer: reversed $reversed",
  async ({ left, moved, reversed }) => {
    const user = userEvent.setup();
    render(<Column reversed={reversed} />);
    await user.tab();
    await user.keyboard("{ArrowLeft}");
    expectWidth(left);
    await user.keyboard("{ArrowRight}");
    expectWidth(300);

    const pressed = pointersPressed();
    await user.pointer([
      { coords: { clientX: 50 }, keys: "[MouseLeft>]", target: handle() },
      { coords: { clientX: 90 }, target: handle() },
    ]);
    expectWidth(moved);
    tell("lostpointercapture", pressed[0]);
    await user.pointer({ coords: { clientX: 200 }, target: handle() });
    expectWidth(moved);
    await user.pointer({ keys: "[/MouseLeft]", target: handle() });
    await user.dblClick(handle());
    expectWidth(300);
  }
);

test("a second finger neither takes over a drag nor ends it, a drag that becomes a scroll goes back, and keys bound elsewhere move nothing here", async () => {
  const user = userEvent.setup();
  render(<Column arrowKeys={false} />);
  const pressed = pointersPressed();
  await user.pointer([
    { coords: { clientX: 50 }, keys: "[TouchA>]", target: handle() },
    { coords: { clientX: 400 }, keys: "[TouchB>]", target: handle() },
    { coords: { clientX: 500 }, pointerName: "TouchB", target: handle() },
  ]);
  expectWidth(300);
  await user.pointer({ keys: "[/TouchB]", target: handle() });
  tell("lostpointercapture", pressed[1]);
  await user.pointer({ coords: { clientX: 60 }, pointerName: "TouchA", target: handle() });
  expectWidth(310);
  tell("pointercancel", pressed[1]);
  expectWidth(310);
  tell("pointercancel", pressed[0]);
  expectWidth(300);
  await user.tab();
  expect(document.activeElement).toBe(handle());
  await user.keyboard("{ArrowLeft}");
  expectWidth(300);
});
