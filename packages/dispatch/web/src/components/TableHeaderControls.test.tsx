import { expect, test } from "bun:test";
import { render, screen } from "@testing-library/react";

import { TableSortButton } from "./TableHeaderControls";

for (const [direction, glyph] of [
  ["asc", "▲"],
  ["desc", "▼"],
  [false, "↕"],
] as const) {
  test(`the icon-only ${direction || "unsorted"} button draws ${glyph} without adding header text`, () => {
    render(
      <table>
        <thead>
          <tr>
            <th>
              Count
              <TableSortButton
                ariaLabel="Sort by Count"
                direction={direction}
                iconOnly
                title="Sort by Count"
              />
            </th>
          </tr>
        </thead>
      </table>
    );
    const button = screen.getByRole("button", { name: "Sort by Count" });
    expect(button.textContent).toBe("");
    expect(button).toHaveAttribute("aria-label", "Sort by Count");
    expect(button).toHaveAttribute("title", "Sort by Count");
    expect(button.querySelector('[aria-hidden="true"]')).toHaveClass(`before:content-['${glyph}']`);
    expect(screen.getByRole("columnheader").textContent).toBe("Count");
  });
}
