import { Urgency } from "@legion/design/forms";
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

const ON_PAGE = {
  notch: pagePaperBg,
} as const;

const PAGE_URGENCY_NOTCH_TEXT: Record<AskUrgency, string> = {
  blocking: pageFailedText,
  high: pageInkText,
  low: pageQuietText,
  med: pageQuietText,
};

const ROW_TONES: Record<AskUrgency, string> = {
  blocking: dsRedText,
  high: textPrimaryOnSurface,
  low: textMutedOnSurfaceMuted,
  med: textMutedOnSurfaceMuted,
};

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

export const BLOCK_PILL_CLASS =
  "rounded-full px-2 py-0.5 text-[10px] font-semibold tracking-wide uppercase";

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

export function hasUrgencyNotch(ask: Pick<Ask, "urgency">, inBlock: boolean): boolean {
  return !inBlock && (ask.urgency === "blocking" || ask.urgency === "high");
}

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
  const notchClass = `rounded px-1 text-xs leading-4 font-semibold ${tooltips ? `${surfaceBg} ${ROW_TONES[urgency]}` : `${ON_PAGE.notch} ${PAGE_URGENCY_NOTCH_TEXT[urgency]}`}`;
  const notch = (
    <span
      aria-hidden="true"
      className={dense ? notchClass : `absolute -top-2 left-3 ${notchClass}`}
      data-ask-urgency-notch=""
      data-list-part="urgency"
      data-list-form="notch"
    >
      {URGENCY_LABELS[urgency]}
    </span>
  );
  return dense ? <StripMark>{notch}</StripMark> : notch;
}

export function UrgencyWord({
  compactRow = false,
  urgency,
  ...attributes
}: HTMLAttributes<HTMLSpanElement> & { compactRow?: boolean; urgency: AskUrgency }): ReactNode {
  if (compactRow) {
    return (
      <Urgency
        dataAttributes={{
          "data-inbox-urgency": urgency,
          "data-list-part": "urgency",
          "data-list-form": "word",
        }}
        value={urgency === "med" ? "medium" : urgency}
      />
    );
  }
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
