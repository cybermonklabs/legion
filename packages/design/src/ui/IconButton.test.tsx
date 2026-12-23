import { expect, mock, test } from "bun:test";
import { fireEvent, render, screen } from "@testing-library/react";
import { IconButton } from "./IconButton";

test("an icon button is named by its label and draws only its icon", () => {
  const press = mock(() => {});
  render(<IconButton icon="more" label="More" onClick={press} />);
  const button = screen.getByRole("button", { name: "More" });
  expect(button.textContent).toBe("");
  expect(button.querySelector("svg")?.getAttribute("data-icon")).toBe("more");
  fireEvent.click(button);
  expect(press).toHaveBeenCalledTimes(1);
});

test("a navigation icon preserves the real link and its accessible name", () => {
  render(<IconButton icon="question" label="Ask about this issue" href="/ask?root=DEMO-1" />);
  const link = screen.getByRole("link", { name: "Ask about this issue" });
  expect(link.getAttribute("href")).toBe("/ask?root=DEMO-1");
  expect(link.textContent).toBe("");
});

test("an icon button's type requires its label", () => {
  // @ts-expect-error: an icon button with no label has no accessible name.
  const unnamed = <IconButton icon="more" />;
  expect(unnamed.props).toEqual({ icon: "more" });
});

test("a refused icon button keeps its name and says why", () => {
  render(<IconButton icon="assign" label="Assign" refused="Only the owner assigns" />);
  const button = screen.getByRole("button", { name: "Assign" });
  expect(button.getAttribute("aria-disabled")).toBe("true");
  const reason = document.getElementById(button.getAttribute("aria-describedby") ?? "");
  expect(reason?.textContent).toBe("Only the owner assigns");
});
