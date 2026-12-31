import { expect, mock, test } from "bun:test";
import { fireEvent, render, screen } from "@testing-library/react";
import { DisclosureButton } from "./DisclosureButton";

test("a disclosure button is a native button of type button that runs its press and says whether its content is open", () => {
  const press = mock(() => {});
  const { rerender } = render(
    <DisclosureButton onClick={press} open={false}>
      Ended tokens (2)
    </DisclosureButton>
  );
  const button = screen.getByRole("button", { name: "Ended tokens (2)" });
  expect(button.getAttribute("type")).toBe("button");
  expect(button.getAttribute("aria-expanded")).toBe("false");
  fireEvent.click(button);
  expect(press).toHaveBeenCalledTimes(1);
  rerender(
    <DisclosureButton onClick={press} open>
      Ended tokens (2)
    </DisclosureButton>
  );
  expect(button.getAttribute("aria-expanded")).toBe("true");
});
