import { expect, test } from "bun:test";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { MarkCheckbox } from "./MarkCheckbox";

test("a press on a row's checkbox or on the padding around it marks the row once, and Shift takes the range", async () => {
  const user = userEvent.setup();
  const marks: [string, boolean][] = [];
  render(
    <MarkCheckbox
      id="ask-a"
      marked={false}
      name="CORE-1: Which owner?"
      onMark={(id, range) => marks.push([id, range])}
      pressSquare
    />
  );
  const box = screen.getByRole("checkbox", { name: "Select CORE-1: Which owner?" });
  const padding = box.closest("label");
  if (padding === null) throw new Error("the checkbox has no padding around it");
  for (const target of [box, padding]) {
    await user.click(target);
    await user.keyboard("{Shift>}");
    await user.click(target);
    await user.keyboard("{/Shift}");
  }
  box.focus();
  await user.keyboard(" ");
  expect(marks).toEqual([
    ["ask-a", false],
    ["ask-a", true],
    ["ask-a", false],
    ["ask-a", true],
    ["ask-a", false],
  ]);
});
