import { expect, test } from "bun:test";
import { render, screen } from "@testing-library/react";
import { Count } from "./Count";

test("a normal count is muted and an attention count uses the attention text role", () => {
  render(
    <>
      <Count value={3} />
      <Count attention value={2} />
    </>
  );
  expect(screen.getByText("3").className).toContain("text-text-muted");
  expect(screen.getByText("2").className).toContain("text-attention-text");
});
