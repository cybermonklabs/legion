import { expect, mock, test } from "bun:test";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { AUTHOR_TEXT_ATTRIBUTE } from "./page-structure";
import { DASHBOARD_WORDS } from "./page-words";
import { ShowNext } from "./ShowNext";

const NEXT = { label: DASHBOARD_WORDS.next_twenty, variant: "secondary" } as const;

test("the control for the next rows marks the number left as a value, and while rows are read it says so, keeps the focus and takes no press", async () => {
  const user = userEvent.setup();
  const show = mock(() => {});
  const { rerender } = render(<ShowNext {...NEXT} left={7} onShow={show} />);
  const button = screen.getByRole("button", {
    name: `${DASHBOARD_WORDS.next_twenty} · 7 ${DASHBOARD_WORDS.left}`,
  });
  const values = [...button.querySelectorAll(`[${AUTHOR_TEXT_ATTRIBUTE}]`)];
  expect(values.map((value) => value.textContent)).toEqual(["7"]);
  expect(button.getAttribute("data-palette")).toBe("page");
  await user.click(button);
  expect(show).toHaveBeenCalledTimes(1);

  rerender(<ShowNext {...NEXT} busy left={7} onShow={show} />);
  expect(button.getAttribute("aria-busy")).toBe("true");
  expect(button.getAttribute("aria-disabled")).toBe("true");
  await user.click(button);
  await user.keyboard("{Enter}");
  expect(show).toHaveBeenCalledTimes(1);
  expect(document.activeElement).toBe(button);
});

test("the control for the next rows has the label and the look it is given, and breaks its words in both looks", () => {
  render(
    <>
      <ShowNext label="Show five" left={1} onShow={() => {}} variant="secondary" />
      <ShowNext label="Show twenty" left={1} onShow={() => {}} variant="secondary-small" />
    </>
  );
  const looks = ["Show five", "Show twenty"].map((label) => {
    const { classList } = screen.getByRole("button", {
      name: `${label} · 1 ${DASHBOARD_WORDS.left}`,
    });
    return { small: classList.contains("text-xs"), wraps: classList.contains("wrap-anywhere") };
  });
  expect(looks).toEqual([
    { small: false, wraps: true },
    { small: true, wraps: true },
  ]);
});

test("the control for the next rows is not drawn when none is left", () => {
  render(<ShowNext {...NEXT} left={0} onShow={() => {}} />);
  expect(screen.queryByRole("button")).toBeNull();
});
