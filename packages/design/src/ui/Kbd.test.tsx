import { expect, test } from "bun:test";
import { render, screen } from "@testing-library/react";
import { Kbd } from "./Kbd";

test("a key is a kbd element holding its key", () => {
  render(<Kbd>J</Kbd>);
  expect(screen.getByText("J").tagName).toBe("KBD");
});
