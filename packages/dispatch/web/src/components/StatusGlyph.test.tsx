import { expect, test } from "bun:test";
import { render } from "@testing-library/react";

import { issueStatuses, statusText } from "../features/project/board-model";
import { pageStatusDoneText, pageStatusIdleText, pageStatusProgressText } from "../theme/classes";
import { StatusGlyph } from "./StatusGlyph";
import { statusGlyph, statusGlyphElement, statusTone } from "./status-glyph";

const TICK = [["path", "none", "currentColor"]];
const HALF = [
  ["circle", "none", "currentColor"],
  ["path", "currentColor", null],
];
const RING = [["circle", "none", "currentColor"]];

const GROUPS: readonly [
  status: string,
  glyph: string,
  shapes: (string | null)[][],
  tone: string,
][] = [
  ["done", "✓", TICK, pageStatusDoneText],
  ["in_progress", "◐", HALF, pageStatusProgressText],
  ["testing", "◐", HALF, pageStatusProgressText],
  ["needs_review", "◐", HALF, pageStatusProgressText],
  ["triage", "○", RING, pageStatusIdleText],
  ["backlog", "○", RING, pageStatusIdleText],
  ["icebox", "○", RING, pageStatusIdleText],
  ["todo", "○", RING, pageStatusIdleText],
  ["retro", "○", RING, pageStatusIdleText],
];

function markOf(svg: Element | null | undefined) {
  return {
    glyph: svg?.getAttribute("data-status-glyph"),
    hidden: svg?.getAttribute("aria-hidden") ?? null,
    name: svg?.getAttribute("aria-label") ?? null,
    role: svg?.getAttribute("role") ?? null,
    shapes: Array.from(svg?.children ?? [], (shape) => [
      shape.tagName.toLowerCase(),
      shape.getAttribute("fill"),
      shape.getAttribute("stroke"),
    ]),
    sized: svg?.classList.contains("size-[1em]"),
    tag: svg?.tagName.toLowerCase(),
    text: svg?.textContent,
    tone: [pageStatusDoneText, pageStatusIdleText, pageStatusProgressText].filter((tone) =>
      svg?.classList.contains(tone)
    ),
  };
}

test("the groups cover every status Dispatch knows", () => {
  expect(GROUPS.map(([status]) => status).sort()).toEqual([...issueStatuses].sort());
});

test("each status draws its group's shape and colour, named by its words, in React and in the DOM", () => {
  for (const [status, glyph, shapes, tone] of GROUPS) {
    const expected = {
      glyph,
      hidden: null,
      name: statusText(status),
      role: "img",
      shapes,
      sized: true,
      tag: "svg",
      text: "",
      tone: [tone],
    };
    expect([status, statusGlyph(status), statusTone(status)]).toEqual([status, glyph, tone]);
    const built = statusGlyphElement(document, status);
    const view = render(<StatusGlyph status={status} />);
    try {
      expect(view.container.children).toHaveLength(1);
      expect({ status, ...markOf(view.container.firstElementChild) }).toEqual({
        status,
        ...expected,
      });
      expect(view.getByRole("img", { name: statusText(status) })).toBe(
        view.container.firstElementChild as HTMLElement
      );
      expect(built.namespaceURI).toBe("http://www.w3.org/2000/svg");
      expect({ status, ...markOf(built) }).toEqual({ status, ...expected });
      expect(built.outerHTML).toBe(view.container.innerHTML);
    } finally {
      view.unmount();
    }
  }
});

test("a status Dispatch does not know draws the empty ring, named by the status as written", () => {
  const view = render(<StatusGlyph status="blocked" />);
  try {
    expect(markOf(view.container.firstElementChild)).toMatchObject({
      glyph: "○",
      name: "blocked",
      role: "img",
      shapes: RING,
      tone: [pageStatusIdleText],
    });
  } finally {
    view.unmount();
  }
  expect(markOf(statusGlyphElement(document, "blocked"))).toMatchObject({
    glyph: "○",
    name: "blocked",
    shapes: RING,
  });
});

test("a shape drawn by its glyph alone is hidden, names nothing and takes its slot's colour", () => {
  const view = render(<StatusGlyph glyph="◐" />);
  try {
    expect(markOf(view.container.firstElementChild)).toEqual({
      glyph: "◐",
      hidden: "true",
      name: null,
      role: null,
      shapes: HALF,
      sized: true,
      tag: "svg",
      text: "",
      tone: [],
    });
  } finally {
    view.unmount();
  }
});
