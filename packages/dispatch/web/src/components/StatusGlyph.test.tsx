import { expect, test } from "bun:test";
import { render } from "@testing-library/react";

import { issueStatuses, statusText } from "../features/project/board-model";
import { pageStatusDoneText, pageStatusIdleText, pageStatusProgressText } from "../theme/classes";
import { StatusGlyph } from "./StatusGlyph";
import { statusGlyph, statusGlyphElement, statusTone } from "./status-glyph";

/** Each group's shapes, as tag, fill and stroke: a tick for done, a ring with its left half
 *  filled for the work that moves, an empty ring for every other status. */
const TICK = [["path", "none", "currentColor"]];
const HALF = [
  ["circle", "none", "currentColor"],
  ["path", "currentColor", null],
];
const RING = [["circle", "none", "currentColor"]];

/** Every status Dispatch knows, with the shape and the colour of its group. */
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

/** What a drawn mark shows a reader and assistive technology. */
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

// C2: the React component and the DOM builder draw one mark from one module's data.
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
      // One markup for both, so the editor's titles and the rows draw exactly what React draws.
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

// A shape drawn by its glyph alone is hidden from assistive technology and takes its slot's
// colour. Rings icons keep their own colour and are decorative only where nearby words say
// the status already.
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

// The rings set draws one icon for each status, no two alike, named by the status's words.
test("rings draws a distinct icon for every status", () => {
  const shapes = new Set<string>();
  for (const status of issueStatuses) {
    const view = render(<StatusGlyph set="rings" status={status} />);
    try {
      const icon = view.getByRole("img", { name: statusText(status) });
      expect(icon.getAttribute("data-status-icon")).toBe(status);
      expect(icon.getAttribute("data-status-icon-set")).toBe("rings");
      expect(icon.getAttribute("data-testid")).toBe(`status-icon-rings-${status}`);
      shapes.add(icon.innerHTML.replace(/<title>.*?<\/title>/u, ""));
    } finally {
      view.unmount();
    }
  }
  expect(shapes.size, "rings: no two statuses share an icon").toBe(issueStatuses.length);
});

test("rings draws a status Dispatch does not know as its word", () => {
  const view = render(<StatusGlyph set="rings" status="blocked" />);
  try {
    expect(view.container.querySelector("svg")).toBeNull();
    expect(view.container.textContent).toBe("blocked");
  } finally {
    view.unmount();
  }
});

test("decorative rings keeps every status's shapes, colour and markers without a spoken name", () => {
  for (const status of issueStatuses) {
    const view = render(<StatusGlyph className="mt-0.5" set="rings" status={status} />);
    try {
      const named = view.getByRole("img", { name: statusText(status) });
      const className = named.getAttribute("class");
      const viewBox = named.getAttribute("viewBox");
      const shapes = named.innerHTML.replace(/<title>.*?<\/title>/u, "");
      view.rerender(<StatusGlyph className="mt-0.5" decorative set="rings" status={status} />);
      const icon = view.getByTestId(`status-icon-rings-${status}`);
      expect(icon).toHaveAttribute("aria-hidden", "true");
      expect(icon).not.toHaveAttribute("aria-label");
      expect(icon).not.toHaveAttribute("role");
      expect(icon.querySelector("title")).toBeNull();
      expect(view.queryByRole("img")).toBeNull();
      expect(icon.getAttribute("class")).toBe(className);
      expect(icon.getAttribute("viewBox")).toBe(viewBox);
      expect(icon).toHaveAttribute("data-status-icon", status);
      expect(icon).toHaveAttribute("data-status-icon-set", "rings");
      expect(icon.innerHTML).toBe(shapes);
    } finally {
      view.unmount();
    }
  }
});

test("decorative rings hides an unknown status's word from assistive technology and gives it no title", () => {
  const view = render(<StatusGlyph decorative set="rings" status="blocked" />);
  try {
    const word = view.getByText("blocked");
    expect(view.container.querySelector("svg")).toBeNull();
    expect(word).toHaveAttribute("aria-hidden", "true");
    expect(word).not.toHaveAttribute("aria-label");
    expect(word).not.toHaveAttribute("role");
    expect(word).not.toHaveAttribute("title");
    expect(word).toBeVisible();
  } finally {
    view.unmount();
  }
});
