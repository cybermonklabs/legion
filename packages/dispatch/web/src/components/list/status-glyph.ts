import { type IssueStatus, isIssueStatus, statusText } from "../../features/project/board-model";
import {
  dsStrokePaper,
  pageStatusDoneText,
  pageStatusIdleText,
  pageStatusProgressText,
} from "../../theme/classes";

/**
 * An issue's status mark, the rings set (Linear's convention): a dashed ring before the work is
 * taken on, a ring once it is to do, a pie inside the ring that fills a quarter at a time as the
 * work moves, and a check on a filled disc once it is done. Each status has its own icon, so no
 * two statuses read alike, and a status Dispatch does not know draws the plain ring. The shapes
 * are data here, so the React component (`status.tsx`) and the DOM builder below, which the
 * document editor's titles and the issue page's rows draw with, draw the same mark.
 *
 * The mark is a shape and not text, so it is the same on every machine and before the typeface
 * loads. It is 16 px square, the design language's one icon size, and it is an image named by
 * the status's words (`statusText`), or, beside words that already say the status, hidden from
 * assistive technology in its slot's colour (`StatusGlyph`'s `decorative`). Rows find it by its
 * test id, `status-icon-rings-<status>` (`statusIconTestId`).
 */

/** The statuses of work that moves: started, and not done. Typed by the status names, so a
 *  misspelt one fails the type check rather than leave an issue idle. The issue map draws a card
 *  in one of them bright (`issue-map/IssueMap.tsx`). */
export const MOVING_STATUSES: ReadonlySet<string> = new Set<IssueStatus>([
  "in_progress",
  "needs_review",
  "testing",
]);

/** Whether a status is drawn in the page's yellow (the design language's rule 7): while its work
 *  moves and in its retro. The status mark (`statusTone`) and Dashboard's children's bar
 *  (`dashboard/ProgressTiles.tsx`) read this one rule, so a retro child is yellow in both. */
export function drawnInProgress(status: string): boolean {
  return MOVING_STATUSES.has(status) || status === "retro";
}

/** The status's colour: the page's yellow while the work moves and in its retro
 *  (`drawnInProgress`), the passed green once it is done, and the not-run grey before it starts. */
export function statusTone(status: string): string {
  if (status === "done") return pageStatusDoneText;
  return drawnInProgress(status) ? pageStatusProgressText : pageStatusIdleText;
}

/** One shape of a mark: an svg element's tag and its attributes, by their names in the DOM. */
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

/** The ring a status that is to do or moves draws. */
const RING: GlyphShape = { tag: "circle", attributes: RING_ATTRIBUTES };

/** The dashed ring of a status whose work is not taken on yet. */
const DASHED_RING: GlyphShape = {
  tag: "circle",
  attributes: { ...RING_ATTRIBUTES, "stroke-dasharray": "2.45 1.83" },
};

/** The pie inside the ring: from twelve o'clock, clockwise, `quarters` quarters of it. */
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

/** Each status's shapes, in the 16 by 16 box `GLYPH_VIEW_BOX` names, drawn in the mark's colour;
 *  done's check is drawn in the paper's colour over its disc. */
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

/** The shapes of `status`'s mark: its own icon, or the plain ring for a status Dispatch does not
 *  know. */
export function statusShapes(status: string): readonly GlyphShape[] {
  return isIssueStatus(status) ? STATUS_SHAPES[status] : [RING];
}

export const GLYPH_VIEW_BOX = "0 0 16 16";

/** The box of a mark: 16 px square, on the middle of the line, never squeezed by a flex line. */
export const GLYPH_BOX = "inline-block size-4 shrink-0 align-middle";

/** The test id of `status`'s mark, which rows find each status's icon by. */
export function statusIconTestId(status: string): string {
  return `status-icon-rings-${status}`;
}

/** The classes of `status`'s mark: its box and its colour. */
export function statusGlyphClassName(status: string): string {
  return `${GLYPH_BOX} ${statusTone(status)}`;
}

const SVG = "http://www.w3.org/2000/svg";

/** `status`'s mark as an svg element of `document`, for a caller that draws DOM and not React:
 *  the document editor's reference titles and the issue page's rows. Apart from `data-list-form`,
 *  the same element `StatusGlyph` renders for a status: an image named by the status's words. */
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
