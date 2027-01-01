import { expect, test } from "bun:test";
import { render, screen } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { NavRow } from "./NavRow";

test.each<{ count: number | undefined; drawn: string[] }>([
  { count: 0, drawn: ["0"] },
  { count: 1, drawn: ["1"] },
  { count: undefined, drawn: [] },
])("a row with the count $count draws $drawn", ({ count, drawn }) => {
  render(
    <MemoryRouter>
      <NavRow count={count} label="Priorities" onNavigate={undefined} to="/priorities" />
    </MemoryRouter>
  );
  const row = screen.getByRole("link", { name: ["Priorities", ...drawn].join(" ") });
  expect(
    [...row.querySelectorAll('[data-slot="count"]')].map((count) => count.textContent)
  ).toEqual(drawn);
});
