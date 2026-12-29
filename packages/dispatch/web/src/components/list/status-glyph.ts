import { appendIssueRing } from "@legion/design/forms";
import { type IssueStatus, statusText } from "../../features/project/board-model";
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
  appendIssueRing(svg, status, dsStrokePaper);
  return svg;
}
