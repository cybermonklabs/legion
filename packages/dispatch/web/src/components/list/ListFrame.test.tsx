import { expect, test } from "bun:test";
import { render, screen } from "@testing-library/react";

import { ListGroupRow } from "./ListFrame";

function drawGroup(title: string | null): HTMLElement {
  render(
    <table>
      <tbody>
        <ListGroupRow
          columns={3}
          continued={false}
          expanded
          form="table"
          index={0}
          label="Collapse Platform"
          measure={() => {}}
          onToggle={() => {}}
          title={title}
          width={300}
        />
      </tbody>
    </table>
  );
  return screen.getByRole("button", { name: "Collapse Platform" });
}

test("a group title too long for its line is cut short and carries its whole text", () => {
  const title = "Platform ".repeat(20).trim();
  const button = drawGroup(title);
  const words = screen.getByTitle(title);
  expect(words.textContent).toBe(title);
  expect(words.className).toContain("truncate");
  expect(button).toContainElement(words);
});

test("a group heading without a title draws no empty words beside its triangle", () => {
  const button = drawGroup(null);
  expect(button.textContent).toBe("");
  expect(button.querySelector("span:not([aria-hidden])")).toBeNull();
});
