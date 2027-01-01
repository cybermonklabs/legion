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

test("a date and a block, which the issue page does not draw as kinds, have shapes of their own", () => {
  const shapes = (["date", "document-block", "document"] as const).map((kind) =>
    render(<RefKindIcon kind={kind} />)
      .container.querySelector("path")
      ?.getAttribute("d")
  );
  expect(new Set(shapes).size).toBe(3);
  expect(shapes).not.toContain(null);
});
