import { expect, test } from "bun:test";
import { Checkbox } from "@legion/design/ui";
import { act, render } from "@testing-library/react";

import { disarm } from "../__tests__/armed-press";
import { ARM_ON_PRESS, armAtRowMarks } from "../lib/arm-hand-off";
import { pressOnRowMark } from "../lib/reader-press";

test("a press on a row's shared checkbox, on its tick or on a row's native checkbox arms at that checkbox, and one outside a row arms at no row", () => {
  const marks: string[] = [];
  const stopArming = armAtRowMarks((mark) => {
    marks.push(`${mark.tagName} ${mark.getAttribute("aria-label")}`);
    return true;
  });
  const { container, getByRole, unmount } = render(
    <section {...ARM_ON_PRESS}>
      <ul>
        <li>
          <Checkbox defaultChecked label="Select CORE-1" labelHidden />
        </li>
        <li>
          <input aria-label="Select Planner" defaultChecked type="checkbox" />
        </li>
      </ul>
      <Checkbox defaultChecked label="Show closed" labelHidden />
    </section>
  );
  const pressed = (target: Element | null) => {
    disarm();
    marks.length = 0;
    if (target === null) throw new Error("the press has no target");
    act(() => void target.dispatchEvent(new MouseEvent("click", { bubbles: true })));
    return { marks: [...new Set(marks)], onMark: pressOnRowMark() };
  };
  try {
    const shared = { marks: ["BUTTON Select CORE-1"], onMark: true };
    expect(pressed(container.querySelector('li [role="checkbox"] path'))).toEqual(shared);
    expect(pressed(getByRole("checkbox", { name: "Select CORE-1" }))).toEqual(shared);
    expect(pressed(getByRole("checkbox", { name: "Select Planner" }))).toEqual({
      marks: ["INPUT Select Planner"],
      onMark: true,
    });
    expect(pressed(getByRole("checkbox", { name: "Show closed" }))).toEqual({
      marks: [],
      onMark: false,
    });
  } finally {
    stopArming();
    disarm();
    unmount();
  }
});
