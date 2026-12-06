import { expect, test } from "bun:test";
import { render } from "@testing-library/react";

import { issueStatuses, statusText } from "../features/project/board-model";
import { PROTOTYPE_CHOICES, prototypeChoiceKey } from "../features/prototype/prototype-choices";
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

// A place whose words beside it say the status already draws the shape by its glyph alone: hidden
// from assistive technology rather than read twice, and in the colour of its slot. No place draws
// one now: the issue header's status control and the issue page's properties row draw the chosen
// set's icon, which names the status itself.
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

// The prototype's three sets of status icons, which the places
// that drew `StatusIcon` draw through `set`: each set draws one icon for each status, no two
// alike, an image named by the status's words, and `chosen` draws the set the reader chose in
// Settings.
test("each prototype set draws its own icon for every status, and `chosen` draws the reader's set", () => {
  for (const set of PROTOTYPE_CHOICES.statusIcons) {
    const shapes = new Set<string>();
    for (const status of issueStatuses) {
      const view = render(<StatusGlyph set={set} status={status} />);
      try {
        const icon = view.getByRole("img", { name: statusText(status) });
        shapes.add(icon.innerHTML.replace(/<title>.*?<\/title>/u, ""));
      } finally {
        view.unmount();
      }
    }
    expect(shapes.size, `${set}: no two statuses share an icon`).toBe(issueStatuses.length);
  }
  window.localStorage.setItem(prototypeChoiceKey("statusIcons"), "track");
  const chosen = render(<StatusGlyph set="chosen" status="testing" />);
  const track = render(<StatusGlyph set="track" status="testing" />);
  try {
    expect(chosen.container.innerHTML).toBe(track.container.innerHTML);
  } finally {
    chosen.unmount();
    track.unmount();
    window.localStorage.removeItem(prototypeChoiceKey("statusIcons"));
  }
});

test("a prototype set draws a status Dispatch does not know as its word", () => {
  const view = render(<StatusGlyph set="rings" status="blocked" />);
  try {
    expect(view.container.querySelector("svg")).toBeNull();
    expect(view.container.textContent).toBe("blocked");
  } finally {
    view.unmount();
  }
});
