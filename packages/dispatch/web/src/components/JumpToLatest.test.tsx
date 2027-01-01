import { expect, test } from "bun:test";
import { fireEvent, render, screen } from "@testing-library/react";

import { JumpToLatest } from "./JumpToLatest";

test("the press puts the focus on what the jump shows, and the count stands behind the words", () => {
  const { rerender } = render(
    <>
      <p>The newest message</p>
      <JumpToLatest fresh={2} jump={() => screen.getByText("The newest message")} />
    </>
  );
  const button = screen.getByRole("button", { name: "Jump to latest · 2 new" });
  fireEvent.click(button);
  expect(document.activeElement).toBe(screen.getByText("The newest message"));

  rerender(<JumpToLatest fresh={0} jump={() => null} />);
  const plain = screen.getByRole("button", { name: "Jump to latest" });
  plain.focus();
  fireEvent.click(plain);
  expect(document.activeElement).toBe(plain);
});
