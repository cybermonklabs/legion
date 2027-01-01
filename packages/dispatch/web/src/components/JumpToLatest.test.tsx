import { expect, test } from "bun:test";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { JumpToLatest } from "./JumpToLatest";

test("the press puts the focus on what the jump shows, and the count stands behind the words", async () => {
  const user = userEvent.setup();
  const { rerender } = render(
    <>
      <p>The newest message</p>
      <JumpToLatest fresh={2} jump={() => screen.getByText("The newest message")} />
    </>
  );
  const button = screen.getByRole("button", { name: "Jump to latest · 2 new" });
  await user.click(button);
  expect(document.activeElement).toBe(screen.getByText("The newest message"));

  rerender(<JumpToLatest fresh={0} jump={() => null} />);
  const plain = screen.getByRole("button", { name: "Jump to latest" });
  await user.click(plain);
  expect(document.activeElement).toBe(plain);
});
