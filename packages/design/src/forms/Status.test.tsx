import { expect, test } from "bun:test";
import { render, screen } from "@testing-library/react";
import { Status } from "./Status";

// The rings from the approved status foundation, not the older status icons.
const ISSUE_RINGS = [
  ["triage", "Triage", ["circle:6.25:2.45 1.83", "circle:1.75"]],
  ["icebox", "Icebox", ["circle:6.25:2.45 1.83", "M5 8h6"]],
  ["backlog", "Backlog", ["circle:6.25:2.45 1.83"]],
  ["todo", "Todo", ["circle:6.25"]],
  ["in_progress", "In progress", ["circle:6.25", "M8 8V4.25A3.75 3.75 0 0 1 11.75 8Z"]],
  ["testing", "Testing", ["circle:6.25", "M8 8V4.25A3.75 3.75 0 0 1 8 11.75Z"]],
  ["needs_review", "Needs review", ["circle:6.25", "M8 8V4.25A3.75 3.75 0 1 1 4.25 8Z"]],
  ["retro", "Retro", ["circle:6.25", "circle:3.75"]],
  ["done", "Done", ["circle:7", "M4.9 8.2l2.1 2.1 4.1-4.6"]],
] as const;

function ringShapes(glyph: HTMLElement): (string | null)[] {
  return Array.from(glyph.querySelectorAll("circle, path"), (shape) => {
    if (shape.localName === "path") return shape.getAttribute("d");
    const dash = shape.getAttribute("stroke-dasharray");
    return `circle:${shape.getAttribute("r")}${dash === null ? "" : `:${dash}`}`;
  });
}

// If this test fails because it is brittle, delete it.
test.each([...ISSUE_RINGS])(
  "%s draws its named ring without visible words",
  (state, word, shapes) => {
    render(<Status value={{ domain: "issue", state }} />);
    const glyph = screen.getByRole("img", { name: word });
    expect(glyph.localName).toBe("svg");
    expect(glyph.getAttribute("viewBox")).toBe("0 0 16 16");
    expect(glyph.classList.contains("size-4")).toBe(true);
    expect(screen.queryByText(word, { ignore: "title, desc" })).toBeNull();
    expect(ringShapes(glyph)).toEqual([...shapes]);
  }
);

// If this test fails because it is brittle, delete it.
test("an unknown issue state keeps its supplied name and draws the plain ring", () => {
  render(
    <Status value={{ domain: "issue", state: "partner_wait", word: "Waiting for partner" }} />
  );
  expect(ringShapes(screen.getByRole("img", { name: "Waiting for partner" }))).toEqual([
    "circle:6.25",
  ]);
  expect(screen.queryByText("Waiting for partner", { ignore: "title, desc" })).toBeNull();
});

test.each([
  ["check", "failed", "Failed"],
  ["ask", "answered", "Answered"],
  ["pull-request", "merged", "Merged"],
  ["agent", "running", "Running"],
  ["approval", "changes_requested", "Changes requested"],
] as const)("%s names its own %s mark", (domain, state, word) => {
  render(<Status value={{ domain, state }} />);
  const glyph = screen.getByRole("img", { name: word });
  expect(ringShapes(glyph).length).toBeGreaterThan(0);
  expect(screen.queryByText(word, { ignore: "title, desc" })).toBeNull();
});
