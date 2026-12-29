import { expect, mock, test } from "bun:test";
import { fireEvent, render, screen } from "@testing-library/react";
import { createRef } from "react";
import { JumpToLatest } from "./JumpToLatest";

test("Jump to latest says how many are new, and only its words while none is", () => {
  const { rerender } = render(<JumpToLatest newCount={0} />);
  const button = screen.getByRole("button", { name: "Jump to latest" });
  expect(button.textContent).toBe("Jump to latest");
  rerender(<JumpToLatest newCount={12} />);
  expect(button.textContent).toBe("Jump to latest · 12 new");
});

test("Jump to latest takes its place from the page, and hands on its press, its ref and its test id", () => {
  const press = mock(() => {});
  const ref = createRef<HTMLButtonElement>();
  render(
    <JumpToLatest
      className="absolute bottom-3"
      data-testid="jump"
      newCount={0}
      onClick={press}
      ref={ref}
    />
  );
  const button = screen.getByTestId("jump");
  expect(button).toBe(ref.current as HTMLButtonElement);
  expect(button.classList.contains("absolute")).toBe(true);
  expect(button.classList.contains("rounded-full")).toBe(true);
  expect(button.getAttribute("type")).toBe("button");
  fireEvent.click(button);
  expect(press).toHaveBeenCalledTimes(1);
});
