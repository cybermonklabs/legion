import { afterEach, expect, test } from "bun:test";

import { readColorToken } from "./color-tokens";

const root = document.documentElement.style;
const heldBefore = new Map<string, string>();

function setRootToken(name: string, value: string): void {
  if (!heldBefore.has(name)) heldBefore.set(name, root.getPropertyValue(name));
  root.setProperty(name, value);
}

afterEach(() => {
  for (const [name, value] of heldBefore) {
    if (value === "") root.removeProperty(name);
    else root.setProperty(name, value);
  }
  heldBefore.clear();
});

test("readColorToken reads a token set on the root element, trimmed", () => {
  setRootToken("--color-test-token", "  rebeccapurple ");
  expect(readColorToken("--color-test-token")).toBe("rebeccapurple");
});

test("readColorToken reads an empty string for a token nothing sets", () => {
  expect(root.getPropertyValue("--color-no-such-token")).toBe("");
  expect(readColorToken("--color-no-such-token")).toBe("");
});
