import { expect, test } from "bun:test";
import { render, screen } from "@testing-library/react";
import { Count } from "./Count";

test("a count is muted words, and one that asks for attention stands in a box of its own colour", () => {
  render(
    <>
      <Count value={3} />
      <Count attention value={2} />
    </>
  );
  expect(screen.getByText("3").className).toContain("text-text-muted");
  expect(screen.getByText("2").className).toContain("bg-badge-danger");
  expect(screen.getByText("3").className).not.toContain("bg-");
});
