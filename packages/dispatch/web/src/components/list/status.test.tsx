import { expect, test } from "bun:test";
import { render } from "@testing-library/react";

import { issueStatuses, statusText } from "../../features/project/board-model";
import {
  pageStatusDoneText,
  pageStatusIdleText,
  pageStatusProgressText,
} from "../../theme/classes";
import { StatusGlyph } from "./status";
import { drawnInProgress, statusGlyphElement } from "./status-glyph";

function markOf(svg: Element | null | undefined) {
  return {
    glyph: svg?.getAttribute("data-status-glyph"),
    hidden: svg?.getAttribute("aria-hidden") ?? null,
    name: svg?.getAttribute("aria-label") ?? null,
    role: svg?.getAttribute("role") ?? null,
    shapes: Array.from(svg?.children ?? [], (shape) =>
      shape.tagName.toLowerCase() === "path"
        ? ["path", `d=${shape.getAttribute("d")}`]
        : [
            "circle",
            `r=${shape.getAttribute("r")}`,
            `dash=${shape.getAttribute("stroke-dasharray") ?? "none"}`,
          ]
    ),
    sized: svg?.classList.contains("size-4"),
    testId: svg?.getAttribute("data-testid"),
    text: svg?.textContent,
    tone: [pageStatusDoneText, pageStatusIdleText, pageStatusProgressText].filter((tone) =>
      svg?.classList.contains(tone)
    ),
  };
}

test("each status draws a distinct, named ring, with the same geometry in React and the DOM", () => {
  const drawings = new Set<string>();
  for (const status of issueStatuses) {
    const expected = {
      glyph: status,
      hidden: null,
      name: statusText(status),
      role: "img",
      shapes: expect.any(Array),
      sized: true,
      testId: `status-icon-rings-${status}`,
      text: "",
      tone: [expect.any(String)],
    };
    const built = statusGlyphElement(document, status);
    expect(built.firstElementChild?.localName).toBe("circle");
    drawings.add(built.innerHTML);
    const view = render(<StatusGlyph status={status} />);
    try {
      expect({ status, ...markOf(view.container.firstElementChild) }).toEqual({
        status,
        ...expected,
      });
      expect(view.getByRole("img", { name: statusText(status) })).toBe(
        view.container.firstElementChild as HTMLElement
      );
      expect(built.namespaceURI).toBe("http://www.w3.org/2000/svg");
      expect({ status, ...markOf(built) }).toEqual({ status, ...expected });
      expect(built.outerHTML).toBe(
        view.container.innerHTML.replace('data-list-form="glyph"', 'data-list-form="dom-glyph"')
      );
    } finally {
      view.unmount();
    }
  }
  expect(drawings.size).toBe(issueStatuses.length);
});

test("done's check is drawn in the paper's colour over its disc", () => {
  const check = statusGlyphElement(document, "done").querySelector("path");
  expect(check?.getAttribute("class")).toBe("stroke-page-paper");
  expect(check?.getAttribute("fill")).toBe("none");
});

test("a status Dispatch does not know draws the plain ring, named by the status as written", () => {
  const plain = markOf(statusGlyphElement(document, "todo")).shapes;
  const view = render(<StatusGlyph status="blocked" />);
  try {
    expect(markOf(view.container.firstElementChild)).toMatchObject({
      glyph: "blocked",
      name: "blocked",
      role: "img",
      shapes: plain,
      tone: [pageStatusIdleText],
    });
  } finally {
    view.unmount();
  }
  expect(markOf(statusGlyphElement(document, "blocked"))).toMatchObject({
    glyph: "blocked",
    name: "blocked",
    shapes: plain,
  });
});

test("a decorative icon is hidden, names nothing and takes its slot's colour", () => {
  const view = render(<StatusGlyph decorative status="in_progress" />);
  try {
    expect(markOf(view.container.firstElementChild)).toEqual({
      glyph: "in_progress",
      hidden: "true",
      name: null,
      role: null,
      shapes: markOf(statusGlyphElement(document, "in_progress")).shapes,
      sized: true,
      testId: "status-icon-rings-in_progress",
      text: "",
      tone: [],
    });
  } finally {
    view.unmount();
  }
});

test("the yellow statuses are the moving ones and retro, the ones the mark draws yellow", () => {
  const yellow = issueStatuses.filter((status) => drawnInProgress(status));
  expect([...yellow].sort()).toEqual(["in_progress", "needs_review", "retro", "testing"]);
  for (const status of issueStatuses) {
    const glyph = statusGlyphElement(document, status);
    expect({ status, yellow: glyph.classList.contains(pageStatusProgressText) }).toEqual({
      status,
      yellow: drawnInProgress(status),
    });
  }
});
