import type { ReactNode } from "react";

import type { AskUrgency } from "../api/types";
import { ASK_CARD_WORDS } from "../features/ask-body/ask-body-words";
import { URGENCY_LABELS } from "../features/inbox/ask-urgency";
import { usePrototypeChoice } from "../features/prototype/prototype-choices";
import { dsOrangeText, dsRedText, textPrimaryOnSurface } from "../theme/classes";
import { pageInkText, pageMutedText, textMutedOnSurfaceMuted } from "../theme/shell-classes";
import { usePageWords } from "./tooltips";

/** The colour of each urgency's word in an Inbox row: Blocking in red, High in the ink, Medium
 *  and Low quiet. The quiet words take the stronger muted shade whether or not the row is
 *  selected: the selected row's background is the muted surface (`InboxRowShell`), on which the
 *  plain muted shade falls under 4.5:1. */
const ROW_TONES: Record<AskUrgency, string> = {
  blocking: dsRedText,
  high: textPrimaryOnSurface,
  low: textMutedOnSurfaceMuted,
  med: textMutedOnSurfaceMuted,
};

/**
 * An ask's urgency as one word (`URGENCY_LABELS`), 12 px weight 600, in its own colour and with
 * no chip around it: Blocking in red, High in the ink, Medium and Low quiet. The coloured pills
 * ("Medium" on blue, "High" on yellow) were a second filled badge beside the one the page allows
 * (the design's Part 5, 21.2 rule 7; the Inbox list's item 1). Each place keeps what it draws:
 *
 * - `card`, the ask card's head (`inbox/AskFrameHead.tsx`) and a document's ask block
 *   (`ask-body/AskHeader.tsx`): the word stands on the head's line of controls, 28 px tall and
 *   36 px below 768 px, in the page's ink and grey; it is an image named "Urgency: High", and
 *   inside `NoTooltips` it carries the mark of the page's own words (`pageChrome`); High is
 *   orange where the reader chose the coloured proposal in Settings (`prototype-choices.ts`,
 *   `colour`). Rows find it by `data-ask-urgency`.
 * - `row`, an Inbox row beside the reading pane and on a phone: the word alone, as tall as its
 *   text and never wrapped, in the row's ink and grey whatever the reader chose, read as the word
 *   it is. Rows find it by `data-inbox-urgency`.
 *
 * A thread has no urgency, so its row passes `null` and wears no word at all.
 */
export function UrgencyWord({
  place,
  urgency,
}: {
  place: "card" | "row";
  urgency: AskUrgency | null;
}): ReactNode {
  if (urgency === null) return null;
  if (place === "card") return <CardUrgencyWord urgency={urgency} />;
  return (
    <span
      className={`inline-flex shrink-0 items-center text-xs font-semibold whitespace-nowrap ${ROW_TONES[urgency]}`}
      data-inbox-urgency={urgency}
    >
      {URGENCY_LABELS[urgency]}
    </span>
  );
}

/** The word in a card's head, which reads the reader's colour choice and the page's words. */
function CardUrgencyWord({ urgency }: { urgency: AskUrgency }): ReactNode {
  const [colour] = usePrototypeChoice("colour");
  const page = usePageWords();
  const tone =
    urgency === "blocking"
      ? dsRedText
      : urgency === "high"
        ? colour === "coloured"
          ? dsOrangeText
          : pageInkText
        : pageMutedText;
  return (
    <span
      aria-label={`${ASK_CARD_WORDS.urgency} ${URGENCY_LABELS[urgency]}`}
      className={`inline-flex h-7 shrink-0 items-center text-xs font-semibold max-md:h-9 ${tone}`}
      data-ask-urgency={urgency}
      role="img"
      {...page?.pageChrome}
    >
      {URGENCY_LABELS[urgency]}
    </span>
  );
}
