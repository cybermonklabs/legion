import { expect, mock, test } from "bun:test";
import { fireEvent, render, screen } from "@testing-library/react";
import { TextButton } from "./TextButton";

const NAME = "Nightly release pipeline on the shared build cluster";

test("a text button is a native button of type button that runs its press", () => {
  const press = mock(() => {});
  render(<TextButton onClick={press}>{NAME}</TextButton>);
  const button = screen.getByRole("button", { name: NAME });
  expect(button.tagName).toBe("BUTTON");
  expect(button.getAttribute("type")).toBe("button");
  fireEvent.click(button);
  expect(press).toHaveBeenCalledTimes(1);
});

test("a text button's cut label shows its whole label on hover", () => {
  render(<TextButton>{NAME}</TextButton>);
  const button = screen.getByRole("button", { name: NAME });
  expect(screen.getByText(NAME).getAttribute("title")).toBe(NAME);
  expect(button.hasAttribute("title")).toBe(false);
});

test("a text button's title shows on hover and leaves its label its accessible name", () => {
  render(<TextButton title="Open the token">{NAME}</TextButton>);
  const button = screen.getByRole("button", { name: NAME });
  expect(screen.getByText(NAME).getAttribute("title")).toBe("Open the token");
  expect(button.hasAttribute("title")).toBe(false);
});
