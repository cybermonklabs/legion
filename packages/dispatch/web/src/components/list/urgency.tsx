import { type HTMLAttributes, type ReactNode, useContext } from "react";

import type { Ask, AskUrgency } from "../../api/types";
import { ReadingViewSlotsContext, StripMark } from "../../features/inbox/reading-view-slots";
import {
  askBlockPill,
  askBlockTint,
  askUrgencyAccent,
  badgeHigh,
  badgeLow,
  badgeMed,
  pageFailedText,
  pagePaperBg,
  pageStateText,
} from "../../theme/classes";
import { badgeBlocking, pageQuietText, surfaceBg } from "../../theme/shell-classes";
import { useTooltips } from "../tooltips";
import { askUrgency, URGENCY_LABELS } from "./urgency-words";

/** The row badge's colour on the canvas; the block pill lifts the same hues one step. */
const URGENCY_BADGES: Record<AskUrgency, { bg: string; text: string }> = {
  blocking: badgeBlocking,
  high: badgeHigh,
  low: badgeLow,
  med: badgeMed,
};

/** The urgency notch's text colour, matching the urgency badge of the same level. */
const URGENCY_NOTCH_TEXT: Record<AskUrgency, string> = {
  blocking: badgeBlocking.text,
  high: badgeHigh.text,
  low: badgeLow.text,
  med: badgeMed.text,
};

/** The notch inside `NoTooltips` stands on the page's paper, separate from `main`'s ground so
 *  the page colour-pair test reads each branch against its own background. */
const ON_PAGE = {
  notch: pagePaperBg,
} as const;

/** The urgency notch's words inside `NoTooltips`, matching `PAGE_URGENCY_ACCENT` on the paper. */
const PAGE_URGENCY_NOTCH_TEXT: Record<AskUrgency, string> = {
  blocking: pageFailedText,
  high: pageStateText.waiting,
  low: pageQuietText,
  med: "text-page-question",
};

/** The card's urgency accent inside `NoTooltips`, in the new issue page's colours: blocking
 *  the failed red, high the waiting orange, med the questions' blue, low the hairline grey. */
const PAGE_URGENCY_ACCENT: Record<AskUrgency, string> = {
  blocking: "border-l-page-failed",
  high: "border-l-page-waiting",
  low: "border-l-page-hair",
  med: "border-l-page-question",
};

/** The ask's urgency, in its own colour and word; a thread has none and draws nothing. */
export function UrgencyBadge({ urgency }: { urgency: AskUrgency | null }): ReactNode {
  if (urgency === null) return null;
  const tone = URGENCY_BADGES[urgency];
  return (
    <span
      className={`inline-flex shrink-0 items-center rounded-full px-2 py-0.5 text-xs font-medium whitespace-nowrap ${tone.bg} ${tone.text}`}
      data-inbox-urgency={urgency}
      data-list-part="urgency"
      data-list-form="badge"
    >
      {URGENCY_LABELS[urgency]}
    </span>
  );
}

/** A decision block's header pill before its colours: the urgency pill's, and the Malformed
 *  pill's that `AskHeader` draws in its place. */
export const BLOCK_PILL_CLASS =
  "rounded-full px-2 py-0.5 text-[10px] font-semibold tracking-wide uppercase";

/** A decision block's urgency pill, on that block's tint. */
export function UrgencyBlockPill({ urgency }: { urgency: AskUrgency }): ReactNode {
  return (
    <span
      className={`${BLOCK_PILL_CLASS} ${askBlockPill[urgency].bg} ${askBlockPill[urgency].text}`}
      data-dispatch-ask-pill={urgency}
      data-list-part="urgency"
      data-list-form="block-pill"
    >
      {URGENCY_LABELS[urgency]}
    </span>
  );
}

/** Whether an ask draws its urgency notch, which hangs over the top edge of its card's own
 *  frame: that frame must be positioned and leave a row of room above it. A card inside a
 *  decision block draws none - the block's header has the urgency pill. */
export function hasUrgencyNotch(ask: Pick<Ask, "urgency">, inBlock: boolean): boolean {
  return !inBlock && (ask.urgency === "blocking" || ask.urgency === "high");
}

/** The urgency mark a record's frame wears (`hasUrgencyNotch`), each record's
 *  (`AskCompletionCard`, through the record's header), drawn as a child of the positioned frame
 *  it hangs over; an open card draws none (`AskCard`). In a phone's reading view it stands in the
 *  view's strip beside the title instead (`StripMark`), so the question starts under the strip
 *  whatever the urgency. */
export function UrgencyNotch({
  ask,
  inBlock,
}: {
  ask: Pick<Ask, "urgency">;
  inBlock: boolean;
}): ReactNode {
  const tooltips = useTooltips();
  const dense = useContext(ReadingViewSlotsContext) !== null;
  if (!hasUrgencyNotch(ask, inBlock)) return null;
  const urgency = askUrgency(ask.urgency);
  const notchClass = `rounded px-1.5 text-[10px] leading-4 font-semibold tracking-wide uppercase ${tooltips ? `${surfaceBg} ${URGENCY_NOTCH_TEXT[urgency]}` : `${ON_PAGE.notch} ${PAGE_URGENCY_NOTCH_TEXT[urgency]}`}`;
  const notch = (
    <span
      aria-hidden="true"
      className={dense ? notchClass : `absolute -top-2 left-3 ${notchClass}`}
      data-ask-urgency-notch=""
      data-list-part="urgency"
      data-list-form="notch"
    >
      {URGENCY_LABELS[urgency].toUpperCase()}
    </span>
  );
  return dense ? <StripMark>{notch}</StripMark> : notch;
}

/** The inline urgency word beside an ask's kind, with the host's text marks. */
export function UrgencyWord({
  urgency,
  ...attributes
}: HTMLAttributes<HTMLSpanElement> & { urgency: AskUrgency }): ReactNode {
  return (
    <span
      className="shrink-0 font-semibold"
      {...attributes}
      data-list-part="urgency"
      data-list-form="word"
    >
      {URGENCY_LABELS[urgency]}
    </span>
  );
}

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
