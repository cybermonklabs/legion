import { expect, test } from "bun:test";
import { render, screen } from "@testing-library/react";
import { Count } from "./Count";

test("a normal count is muted and an attention count uses warning text shades", () => {
  render(
    <>
      <Count value={3} />
      <Count attention value={2} />
    </>
  );
  expect(screen.getByText("3").className).toContain("text-text-muted");
  const attention = screen.getByText("2").classList;
  expect(attention.contains("text-amber-800")).toBe(true);
  expect(attention.contains("dark:text-amber-300")).toBe(true);
});
