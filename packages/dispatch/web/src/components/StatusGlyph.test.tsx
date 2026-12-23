import { expect, test } from "bun:test";
import { render } from "@testing-library/react";

import { type IssueStatus, issueStatuses, statusText } from "../features/project/board-model";
import { StatusGlyph } from "./StatusGlyph";
import { type StatusGlyphText, statusGlyphElement } from "./status-glyph";

const GROUP: Readonly<Record<IssueStatus, StatusGlyphText>> = {
  backlog: "○",
  done: "✓",
  icebox: "○",
  in_progress: "◐",
  needs_review: "◐",
  retro: "○",
  testing: "◐",
  todo: "○",
  triage: "○",
};

test("each status draws its group's mark, named by its words, in React and in the DOM", () => {
  for (const status of issueStatuses) {
    const view = render(<StatusGlyph status={status} />);
    try {
      const mark = view.getByRole("img", { name: statusText(status) });
      expect({ glyph: mark.getAttribute("data-status-glyph"), status }).toEqual({
        glyph: GROUP[status],
        status,
      });
      expect(statusGlyphElement(document, status).outerHTML).toBe(view.container.innerHTML);
    } finally {
      view.unmount();
    }
  }
});

// If this test fails because it is brittle, delete it.
test("a status Dispatch does not know draws the empty ring, named by the status as written", () => {
  const view = render(<StatusGlyph status="blocked" />);
  try {
    expect(view.getByRole("img", { name: "blocked" })).toHaveAttribute("data-status-glyph", "○");
    expect(statusGlyphElement(document, "blocked").outerHTML).toBe(view.container.innerHTML);
  } finally {
    view.unmount();
  }
});

// If this test fails because it is brittle, delete it.
test("a shape drawn by its glyph alone is hidden and names nothing", () => {
  const view = render(<StatusGlyph glyph="◐" />);
  try {
    expect(view.queryByRole("img")).toBeNull();
    const mark = view.container.firstElementChild;
    expect(mark).toHaveAttribute("aria-hidden", "true");
    expect(mark).not.toHaveAttribute("aria-label");
    expect(mark).toHaveAttribute("data-status-glyph", "◐");
  } finally {
    view.unmount();
  }
});
