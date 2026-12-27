import { Urgency } from "@legion/design/forms";
import { type HTMLAttributes, type ReactNode, useContext } from "react";

import type { Ask, AskUrgency } from "../../api/types";
import { ReadingViewSlotsContext, StripMark } from "../../features/inbox/reading-view-slots";
import { askBlockPill, pageFailedText, pagePaperBg, pageStateText } from "../../theme/classes";
import { pageQuietText, surfaceBg } from "../../theme/shell-classes";
import { useTooltips } from "../tooltips";
import { askUrgency, URGENCY_BADGES, URGENCY_LABELS } from "./urgency-words";

const ON_PAGE = {
  notch: pagePaperBg,
} as const;

const PAGE_URGENCY_NOTCH_TEXT: Record<AskUrgency, string> = {
  blocking: pageFailedText,
  high: pageStateText.waiting,
  low: pageQuietText,
  med: "text-page-question",
};

export function UrgencyBadge({ urgency }: { urgency: AskUrgency | null }): ReactNode {
  if (urgency === null) return null;
  const tone = URGENCY_BADGES[urgency];
  return (
    <span
      // biome-ignore lint/plugin/literal-style: INFRA-8370 R4 legacy: main's class, kept as is so the shared list parts draw nothing differently
      className={`inline-flex shrink-0 items-center rounded-full px-2 py-0.5 text-xs font-medium whitespace-nowrap ${tone.bg} ${tone.text}`}
      data-inbox-urgency={urgency}
      data-list-part="urgency"
      data-list-form="badge"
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
  const notchClass = `rounded px-1.5 text-[10px] leading-4 font-semibold tracking-wide uppercase ${tooltips ? `${surfaceBg} ${URGENCY_BADGES[urgency].text}` : `${ON_PAGE.notch} ${PAGE_URGENCY_NOTCH_TEXT[urgency]}`}`;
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
