import { expect, test } from "bun:test";
import { render, screen } from "@testing-library/react";
import { Kbd } from "./Kbd";

test("a key hint draws the shift icon before its letter where the caller asks for it", () => {
  const { rerender } = render(<Kbd>J</Kbd>);
  const hint = screen.getByText("J");
  expect(hint.querySelector("svg")).toBeNull();
  rerender(<Kbd shift>J</Kbd>);
  expect(hint.textContent).toBe("J");
  expect(hint.querySelector("svg")?.getAttribute("data-icon")).toBe("shift");
  expect(hint.className).toContain("*:[svg]:size-3");
});
