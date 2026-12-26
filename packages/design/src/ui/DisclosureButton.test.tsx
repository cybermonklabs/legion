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

test("a disclosure button's triangle stands before its label in the disclosure colour and turns down while its content is open", () => {
  const { rerender } = render(<DisclosureButton open={false}>Ended tokens (2)</DisclosureButton>);
  const button = screen.getByRole("button", { name: "Ended tokens (2)" });
  const triangle = button.firstElementChild;
  expect(triangle?.tagName.toLowerCase()).toBe("svg");
  expect(triangle?.getAttribute("aria-hidden")).toBe("true");
  expect(triangle?.classList.contains("text-text-disabled")).toBe(true);
  expect(triangle?.classList.contains("rotate-90")).toBe(false);
  rerender(<DisclosureButton open>Ended tokens (2)</DisclosureButton>);
  expect(button.firstElementChild?.classList.contains("rotate-90")).toBe(true);
});
