import { type HTMLAttributes, type ReactNode, useContext } from "react";

import type { Ask, AskUrgency } from "../../api/types";
import { ASK_CARD_WORDS } from "../../features/ask-body/ask-body-words";
import { ReadingViewSlotsContext, StripMark } from "../../features/inbox/reading-view-slots";
import {
  askBlockPill,
  dsRedText,
  pageFailedText,
  pagePaperBg,
  textPrimaryOnSurface,
} from "../../theme/classes";
import {
  pageInkText,
  pageMutedText,
  pageQuietText,
  surfaceBg,
  textMutedOnSurfaceMuted,
} from "../../theme/shell-classes";
import { dsHeight } from "../design-controls";
import { usePageWords, useTooltips } from "../tooltips";
import { askUrgency, URGENCY_LABELS } from "./urgency-words";

/** The notch inside `NoTooltips` stands on the page's paper, separate from `main`'s ground so
 *  the page colour-pair test reads each branch against its own background. */
const ON_PAGE = {
  notch: pagePaperBg,
} as const;

/** The urgency notch's words inside `NoTooltips`, on the paper: Blocking in the failed red, High in
 *  the page's ink, Medium and Low quiet, as the row's words are (`ROW_TONES`). */
const PAGE_URGENCY_NOTCH_TEXT: Record<AskUrgency, string> = {
  blocking: pageFailedText,
  high: pageInkText,
  low: pageQuietText,
  med: pageQuietText,
};

/** The colour of each urgency's word in a row: Blocking in red, High in the ink, Medium and Low
 *  quiet. The quiet words take the stronger muted shade, which reads on a selected row's muted
 *  surface as well as on the canvas. */
const ROW_TONES: Record<AskUrgency, string> = {
  blocking: dsRedText,
  high: textPrimaryOnSurface,
  low: textMutedOnSurfaceMuted,
  med: textMutedOnSurfaceMuted,
};

/** The ask's urgency in a row, as one 12 px word with no chip around it, in its own colour
 *  (`ROW_TONES`): grey but for Blocking's red, so no second filled badge stands in the row (the
 *  design's Part 5, rule 7). A thread has no urgency and draws nothing. */
export function UrgencyBadge({ urgency }: { urgency: AskUrgency | null }): ReactNode {
  if (urgency === null) return null;
  return (
    <span
      className={`inline-flex shrink-0 items-center text-xs font-semibold whitespace-nowrap ${ROW_TONES[urgency]}`}
      data-inbox-urgency={urgency}
      data-list-part="urgency"
      data-list-form="badge"
    >
      {URGENCY_LABELS[urgency]}
    </span>
  );
}

/** The ask's urgency in a card's head: one word on the head's line of controls, at the one
 *  control height (28 px with a mouse, 36 px with a finger), Blocking in red, High in the page's
 *  ink and the others muted; an image named "Urgency: High". Inside `NoTooltips` it carries the
 *  mark of the page's own words. Rows find it by `data-ask-urgency`. */
export function UrgencyHeadWord({ urgency }: { urgency: AskUrgency }): ReactNode {
  const page = usePageWords();
  const tone =
    urgency === "blocking" ? dsRedText : urgency === "high" ? pageInkText : pageMutedText;
  return (
    <span
      aria-label={`${ASK_CARD_WORDS.urgency} ${URGENCY_LABELS[urgency]}`}
      className={`inline-flex ${dsHeight} shrink-0 items-center text-xs font-semibold ${tone}`}
      data-ask-urgency={urgency}
      data-list-part="urgency"
      data-list-form="head"
      role="img"
      {...page?.pageChrome}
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

/** Whether a standalone record draws its urgency notch. Its positioned frame leaves room above
 *  it for the notch; decision-block records draw their block pill instead. Open cards draw no
 *  notch. */
export function hasUrgencyNotch(ask: Pick<Ask, "urgency">, inBlock: boolean): boolean {
  return !inBlock && (ask.urgency === "blocking" || ask.urgency === "high");
}

/** The urgency mark rendered by the record's header (`AskCompletionCard`), hanging over its
 *  positioned frame. In a phone's reading view `StripMark` portals it into the strip beside the
 *  title, so the question starts under the strip whatever the urgency. */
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
  const notchClass = `rounded px-1.5 text-[10px] leading-4 font-semibold tracking-wide uppercase ${tooltips ? `${surfaceBg} ${ROW_TONES[urgency]}` : `${ON_PAGE.notch} ${PAGE_URGENCY_NOTCH_TEXT[urgency]}`}`;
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
