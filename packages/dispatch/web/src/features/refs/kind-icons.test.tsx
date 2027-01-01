import { expect, test } from "bun:test";
import { render, screen } from "@testing-library/react";

import { RefKindIcon } from "./kind-icons";

test.each([
  ["ask", "question", "Ask"],
  ["message", "message", "Message"],
  ["person", "author-person", "Person"],
  ["role", "plan-role", "Role"],
] as const)("the icon of a found %s is the sign %s of the issue page", (kind, sign, word) => {
  render(
    <button type="button">
      <RefKindIcon kind={kind} /> CORE-1
    </button>
  );
  const row = screen.getByRole("button", { name: "CORE-1" });
  expect(row.querySelector("svg")?.getAttribute("data-sign")).toBe(sign);
  expect(row.querySelector("[title]")?.getAttribute("title")).toBe(word);
});
