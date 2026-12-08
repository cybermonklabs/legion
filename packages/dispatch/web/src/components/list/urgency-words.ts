/**
 * The urgency part's words and its pure class and marker helpers: the frame's accent and tint
 * and the markers of its class-only form. They import no React, so a module that draws outside
 * React, such as a document's decision block (`features/doc/typed-block-drawing.ts`), takes them
 * without the components of `urgency.tsx`.
 */
import type { AskUrgency } from "../../api/types";
import {
  askBlockTint,
  askUrgencyAccent,
  badgeHigh,
  badgeLow,
  badgeMed,
} from "../../theme/classes";
import { badgeBlocking } from "../../theme/shell-classes";

/** The row badge's colour on the canvas; the block pill lifts the same hues one step. */
export const URGENCY_BADGES: Record<AskUrgency, { bg: string; text: string }> = {
  blocking: badgeBlocking,
  high: badgeHigh,
  low: badgeLow,
  med: badgeMed,
};

/** The human label of each ask urgency, shared by the Inbox card, the composer's urgency picker,
 * and a document's decision blocks. */
export const URGENCY_LABELS: Record<AskUrgency, string> = {
  blocking: "Blocking",
  high: "High",
  low: "Low",
  med: "Medium",
};

/** Urgencies in ascending order, for a picker. */
export const ASK_URGENCIES_ASCENDING = ["low", "med", "high", "blocking"] as const;

/** `value` as an urgency, or `med` where this dashboard knows no such level: an urgency reaches
 *  the browser as the string the route table declares, and `ASK_URGENCIES_ASCENDING` is the closed
 *  list that string is one of. Every surface that draws an urgency - its label, its accent, its
 *  notch - narrows here, so none of them has to say what an unknown word looks like. */
export function askUrgency(value: string): AskUrgency {
  return ASK_URGENCIES_ASCENDING.find((known) => known === value) ?? "med";
}

/** The card's urgency accent inside `NoTooltips`, in the new issue page's colours: blocking
 *  the failed red, high the waiting orange, med the questions' blue, low the hairline grey. */
const PAGE_URGENCY_ACCENT: Record<AskUrgency, string> = {
  blocking: "border-l-page-failed",
  high: "border-l-page-waiting",
  low: "border-l-page-hair",
  med: "border-l-page-question",
};

/** The frame's urgency accent on the main canvas or inside `NoTooltips`. */
export function urgencyAccent(urgency: AskUrgency, surface: "main" | "page"): string {
  return surface === "main" ? askUrgencyAccent[urgency] : PAGE_URGENCY_ACCENT[urgency];
}

/** The decision frame's tint, drawn on the same element as its accent. */
export function urgencyTint(urgency: AskUrgency): string {
  return askBlockTint[urgency];
}

/** Attributes of the frame that draws the urgency accent and, for a decision block, its tint. */
export interface UrgencyMarks {
  readonly "data-list-part": "urgency";
  readonly "data-list-form": "accent";
}

/** A class-only form's markers, stamped on the element that draws its class. */
export function urgencyMarks(form: "accent"): UrgencyMarks {
  return { "data-list-part": "urgency", "data-list-form": form };
}
