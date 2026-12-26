import { type IssueStatus, isIssueStatus, statusText } from "../../features/project/board-model";
import {
  dsStrokePaper,
  pageStatusDoneText,
  pageStatusIdleText,
  pageStatusProgressText,
} from "../../theme/classes";

export const MOVING_STATUSES: ReadonlySet<string> = new Set<IssueStatus>([
  "in_progress",
  "needs_review",
  "testing",
]);

export function drawnInProgress(status: string): boolean {
  return MOVING_STATUSES.has(status) || status === "retro";
}

export function statusTone(status: string): string {
  if (status === "done") return pageStatusDoneText;
  return drawnInProgress(status) ? pageStatusProgressText : pageStatusIdleText;
}

export interface GlyphShape {
  readonly tag: "circle" | "path";
  readonly attributes: Readonly<Record<string, string>>;
}

const RING_ATTRIBUTES = {
  cx: "8",
  cy: "8",
  fill: "none",
  r: "6.25",
  stroke: "currentColor",
  "stroke-width": "1.5",
} as const;

const RING: GlyphShape = { tag: "circle", attributes: RING_ATTRIBUTES };

const DASHED_RING: GlyphShape = {
  tag: "circle",
  attributes: { ...RING_ATTRIBUTES, "stroke-dasharray": "2.45 1.83" },
};

function pie(quarters: 1 | 2 | 3 | 4): GlyphShape {
  if (quarters === 4) {
    return { tag: "circle", attributes: { cx: "8", cy: "8", fill: "currentColor", r: "3.75" } };
  }
  const end = { 1: "11.75 8", 2: "8 11.75", 3: "4.25 8" }[quarters];
  const largeArc = quarters === 3 ? "1" : "0";
  return {
    tag: "path",
    attributes: { d: `M8 8V4.25A3.75 3.75 0 ${largeArc} 1 ${end}Z`, fill: "currentColor" },
  };
}

const STATUS_SHAPES: Readonly<Record<IssueStatus, readonly GlyphShape[]>> = {
  triage: [
    DASHED_RING,
    { tag: "circle", attributes: { cx: "8", cy: "8", fill: "currentColor", r: "1.75" } },
  ],
  icebox: [
    DASHED_RING,
    {
      tag: "path",
      attributes: {
        d: "M5 8h6",
        stroke: "currentColor",
        "stroke-linecap": "round",
        "stroke-width": "1.5",
      },
    },
  ],
  backlog: [DASHED_RING],
  todo: [RING],
  in_progress: [RING, pie(1)],
  testing: [RING, pie(2)],
  needs_review: [RING, pie(3)],
  retro: [RING, pie(4)],
  done: [
    { tag: "circle", attributes: { cx: "8", cy: "8", fill: "currentColor", r: "7" } },
    {
      tag: "path",
      attributes: {
        class: dsStrokePaper,
        d: "M4.9 8.2l2.1 2.1 4.1-4.6",
        fill: "none",
        "stroke-linecap": "round",
        "stroke-linejoin": "round",
        "stroke-width": "1.6",
      },
    },
  ],
};

export function statusShapes(status: string): readonly GlyphShape[] {
  return isIssueStatus(status) ? STATUS_SHAPES[status] : [RING];
}

export const GLYPH_VIEW_BOX = "0 0 16 16";

export const GLYPH_BOX = "inline-block size-4 shrink-0 align-middle";

export function statusIconTestId(status: string): string {
  return `status-icon-rings-${status}`;
}

export function statusGlyphClassName(status: string): string {
  return `${GLYPH_BOX} ${statusTone(status)}`;
}

const SVG = "http://www.w3.org/2000/svg";

export function statusGlyphElement(document: Document, status: string): SVGSVGElement {
  const svg = document.createElementNS(SVG, "svg");
  svg.setAttribute("aria-label", statusText(status));
  svg.setAttribute("class", statusGlyphClassName(status));
  svg.setAttribute("data-status-glyph", status);
  svg.setAttribute("data-list-part", "status");
  svg.setAttribute("data-list-form", "dom-glyph");
  svg.setAttribute("data-testid", statusIconTestId(status));
  svg.setAttribute("role", "img");
  svg.setAttribute("viewBox", GLYPH_VIEW_BOX);
  for (const shape of statusShapes(status)) {
    const drawn = document.createElementNS(SVG, shape.tag);
    for (const [name, value] of Object.entries(shape.attributes)) {
      drawn.setAttribute(name, value);
    }
    svg.append(drawn);
  }
  return svg;
}
