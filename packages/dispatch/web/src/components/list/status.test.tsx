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

const DASHED = ["circle", "r=6.25", "dash=2.45 1.83"];
const RING = ["circle", "r=6.25", "dash=none"];
const RINGS: Readonly<Record<string, string[][]>> = {
  triage: [DASHED, ["circle", "r=1.75", "dash=none"]],
  icebox: [DASHED, ["path", "d=M5 8h6"]],
  backlog: [DASHED],
  todo: [RING],
  in_progress: [RING, ["path", "d=M8 8V4.25A3.75 3.75 0 0 1 11.75 8Z"]],
  testing: [RING, ["path", "d=M8 8V4.25A3.75 3.75 0 0 1 8 11.75Z"]],
  needs_review: [RING, ["path", "d=M8 8V4.25A3.75 3.75 0 1 1 4.25 8Z"]],
  retro: [RING, ["circle", "r=3.75", "dash=none"]],
  done: [
    ["circle", "r=7", "dash=none"],
    ["path", "d=M4.9 8.2l2.1 2.1 4.1-4.6"],
  ],
};

const TONES: Readonly<Record<string, string>> = {
  triage: pageStatusIdleText,
  icebox: pageStatusIdleText,
  backlog: pageStatusIdleText,
  todo: pageStatusIdleText,
  in_progress: pageStatusProgressText,
  testing: pageStatusProgressText,
  needs_review: pageStatusProgressText,
  retro: pageStatusProgressText,
  done: pageStatusDoneText,
};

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

test("the rings table covers every status Dispatch knows, with no two icons alike", () => {
  expect(Object.keys(RINGS).sort()).toEqual([...issueStatuses].sort());
  expect(new Set(Object.values(RINGS).map((shapes) => JSON.stringify(shapes))).size).toBe(
    issueStatuses.length
  );
});

test("each status draws its rings icon in its colour, named by its words, in React and in the DOM", () => {
  for (const status of issueStatuses) {
    const expected = {
      glyph: status,
      hidden: null,
      name: statusText(status),
      role: "img",
      shapes: RINGS[status],
      sized: true,
      testId: `status-icon-rings-${status}`,
      text: "",
      tone: [TONES[status]],
    };
    const built = statusGlyphElement(document, status);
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
});

test("done's check is drawn in the paper's colour over its disc", () => {
  const check = statusGlyphElement(document, "done").querySelector("path");
  expect(check?.getAttribute("class")).toBe("stroke-page-paper");
  expect(check?.getAttribute("fill")).toBe("none");
});

test("a status Dispatch does not know draws the plain ring, named by the status as written", () => {
  const view = render(<StatusGlyph status="blocked" />);
  try {
    expect(markOf(view.container.firstElementChild)).toMatchObject({
      glyph: "blocked",
      name: "blocked",
      role: "img",
      shapes: [RING],
      tone: [pageStatusIdleText],
    });
  } finally {
    view.unmount();
  }
  expect(markOf(statusGlyphElement(document, "blocked"))).toMatchObject({
    glyph: "blocked",
    name: "blocked",
    shapes: [RING],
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
      shapes: RINGS.in_progress,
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
    expect({ status, yellow: TONES[status] === pageStatusProgressText }).toEqual({
      status,
      yellow: drawnInProgress(status),
    });
  }
});
