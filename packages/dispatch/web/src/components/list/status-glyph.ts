import { type IssueStatus, statusText } from "../../features/project/board-model";
import {
  pageStatusDoneText,
  pageStatusIdleText,
  pageStatusProgressText,
} from "../../theme/classes";

export const MOVING_STATUSES: ReadonlySet<string> = new Set<IssueStatus>([
  "in_progress",
  "needs_review",
  "testing",
]);

export function statusTone(status: string): string {
  if (status === "done") return pageStatusDoneText;
  return MOVING_STATUSES.has(status) ? pageStatusProgressText : pageStatusIdleText;
}

export type StatusGlyphText = "✓" | "◐" | "○";

export function statusGlyph(status: string): StatusGlyphText {
  if (status === "done") return "✓";
  return MOVING_STATUSES.has(status) ? "◐" : "○";
}

export interface GlyphShape {
  readonly tag: "circle" | "path";
  readonly attributes: Readonly<Record<string, string>>;
}

const RING: GlyphShape = {
  tag: "circle",
  attributes: {
    cx: "8",
    cy: "8",
    fill: "none",
    r: "5.25",
    stroke: "currentColor",
    "stroke-width": "1.5",
  },
};

const GLYPH_SHAPES: Readonly<Record<StatusGlyphText, readonly GlyphShape[]>> = {
  "✓": [
    {
      tag: "path",
      attributes: {
        d: "M3.5 8.5l3 3 6-7",
        fill: "none",
        stroke: "currentColor",
        "stroke-linecap": "round",
        "stroke-linejoin": "round",
        "stroke-width": "1.75",
      },
    },
  ],
  "◐": [
    RING,
    { tag: "path", attributes: { d: "M8 2.75a5.25 5.25 0 0 0 0 10.5z", fill: "currentColor" } },
  ],
  "○": [RING],
};

export function eachMark<T>(
  of: (shapes: readonly GlyphShape[]) => T
): Readonly<Record<StatusGlyphText, T>> {
  return { "✓": of(GLYPH_SHAPES["✓"]), "◐": of(GLYPH_SHAPES["◐"]), "○": of(GLYPH_SHAPES["○"]) };
}

export const GLYPH_VIEW_BOX = "0 0 16 16";

export const GLYPH_BOX = "inline-block size-[1em] shrink-0 align-middle";

export function statusGlyphClassName(status: string): string {
  return `${GLYPH_BOX} ${statusTone(status)}`;
}

const SVG = "http://www.w3.org/2000/svg";

export function statusGlyphElement(document: Document, status: string): SVGSVGElement {
  const glyph = statusGlyph(status);
  const svg = document.createElementNS(SVG, "svg");
  svg.setAttribute("aria-label", statusText(status));
  svg.setAttribute("class", statusGlyphClassName(status));
  svg.setAttribute("data-status-glyph", glyph);
  svg.setAttribute("data-list-part", "status");
  svg.setAttribute("data-list-form", "dom-glyph");
  svg.setAttribute("role", "img");
  svg.setAttribute("viewBox", GLYPH_VIEW_BOX);
  for (const shape of GLYPH_SHAPES[glyph]) {
    const drawn = document.createElementNS(SVG, shape.tag);
    for (const [name, value] of Object.entries(shape.attributes)) {
      drawn.setAttribute(name, value);
    }
    svg.append(drawn);
  }
  return svg;
}
