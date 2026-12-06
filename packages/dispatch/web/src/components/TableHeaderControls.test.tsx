import { expect, test } from "bun:test";
import { render, screen } from "@testing-library/react";

import { TableSortButton } from "./TableHeaderControls";

/** A header cell as a Markdown table draws it: its words, then its icon-only sort control. */
function header(direction: "asc" | "desc" | false) {
  return (
    <table>
      <thead>
        <tr>
          <th>
            Count
            <TableSortButton
              ariaLabel="Sort by Count"
              direction={direction}
              iconOnly
              size="compact"
            />
          </th>
        </tr>
      </thead>
    </table>
  );
}

test("an icon-only sort control keeps its header's words and its name in every direction", () => {
  const view = render(header(false));
  try {
    const drawn = () => ({
      control: screen.getByRole("button", { name: "Sort by Count" }).textContent,
      header: screen.getByRole("columnheader").textContent,
    });
    const seen = [drawn()];
    for (const direction of ["asc", "desc", false] as const) {
      view.rerender(header(direction));
      seen.push(drawn());
    }
    const unchanged = { control: "", header: "Count" };
    expect(seen).toEqual([unchanged, unchanged, unchanged, unchanged]);
  } finally {
    view.unmount();
  }
});
