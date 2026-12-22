import { expect, test } from "bun:test";
import { render, screen } from "@testing-library/react";
import { Badge } from "./Badge";

test("a badge draws its words in the label form: a full radius at the meta type", () => {
  render(<Badge>requirement</Badge>);
  const badge = screen.getByText("requirement");
  expect(badge.className).toContain("rounded-full");
  expect(badge.className).toContain("text-xs");
});
