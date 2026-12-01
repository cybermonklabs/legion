import type { ReactNode, Ref } from "react";

import {
  askBlockPill,
  borderDefault,
  borderStrong,
  borderTransparent,
  controlHoverBorder,
  focusVisibleRing,
  forcedColorsPressedOutline,
  pageHairBorder,
  pageInkBorder,
  pageInkFill,
  pageMutedText,
  pagePaperBg,
  surfaceMutedBg,
  surfaceMutedStrongBg,
  textMutedOnSurfaceMuted,
  textSecondaryOnSurface,
} from "../theme/classes";
import { CONTROL, type ControlSize, controlPadding } from "./control-names";
import { TruncatedText } from "./TruncatedText";
import { useTooltips } from "./tooltips";

/** The fill a chip takes while selected: the neutral strong surface, or an ask urgency's badge
 *  (the margin composer's Urgency row). At rest every tone is the same quiet outlined pill. */
export type ChipTone = "neutral" | keyof typeof askBlockPill;

/** Outside `NoTooltips`: the chip's shape and type, and a chip at rest, the quiet outlined pill
 *  every tone shares. */
const chipShape =
  "inline-flex max-w-full shrink-0 items-center gap-1 rounded-full border text-xs font-medium whitespace-nowrap";
const restingChip = `${borderDefault} ${surfaceMutedBg} ${textMutedOnSurfaceMuted}`;

const selectedChip: Record<ChipTone, string> = {
  neutral: `${borderStrong} ${surfaceMutedStrongBg} ${textSecondaryOnSurface}`,
  blocking: `${borderTransparent} ${askBlockPill.blocking.bg} ${askBlockPill.blocking.text}`,
  high: `${borderTransparent} ${askBlockPill.high.bg} ${askBlockPill.high.text}`,
  low: `${borderTransparent} ${askBlockPill.low.bg} ${askBlockPill.low.text}`,
  med: `${borderTransparent} ${askBlockPill.med.bg} ${askBlockPill.med.text}`,
};

/** Inside `NoTooltips`: the page's own chip (the prototype's pill), its shape, type, focus ring
 *  and forced-colours mark, at rest and selected in the page's colours. */
const pageChipShape = `max-w-full rounded-full border px-3 py-0.5 text-sm leading-5 font-semibold ${focusVisibleRing} ${forcedColorsPressedOutline}`;
const pageChip = {
  resting: `${pageChipShape} ${pageHairBorder} ${pagePaperBg} ${pageMutedText}`,
  selected: `${pageChipShape} ${pageInkFill} ${pageInkBorder}`,
};

/**
 * The one interactive chip: a single element carrying the border and the fill, so the outline
 * is always the shaded shape (a border on a tall button wrapped around a small `Pill` draws a
 * bigger ring than the fill). `selected` renders `aria-pressed` and the selected fill;
 * `removable` appends a `×` glyph and the whole chip is the remove control, so the host names
 * the action in `aria-label` (`Remove Label: docs filter`). The chip is never wider than its
 * row. Inside `NoTooltips` it is the page's own chip, one shape of this one component chosen by
 * the page's context as `SearchBox` chooses `pageField`: the page's padding, type and colours,
 * its words wrapping, and no title. Elsewhere it carries the 44 px hit area, the words end in
 * an ellipsis if they do not fit, and the host can pass the whole text as `title`; there `size`
 * buys room back in a crowded row, and gives the touch target up only where a mouse is the
 * pointer. A chip that opens a panel - the control row's `+N more` - says so (`aria-expanded`,
 * `aria-haspopup`) and hands the panel its button as the anchor (`ref`). `hooks` are the host's
 * own `data-*` attributes, which its checks find it by (`data-verification-chip`,
 * `data-plan-view`); the chip's `data-control` stays its own.
 */
export function Chip({
  "aria-expanded": ariaExpanded,
  "aria-haspopup": ariaHasPopup,
  "aria-label": ariaLabel,
  children,
  hooks,
  onClick,
  ref,
  removable = false,
  selected,
  size = "comfortable",
  title,
  tone = "neutral",
}: {
  "aria-expanded"?: boolean;
  "aria-haspopup"?: "dialog";
  "aria-label"?: string;
  children: ReactNode;
  hooks?: { readonly [name: `data-${string}`]: string };
  onClick: () => void;
  ref?: Ref<HTMLButtonElement>;
  removable?: boolean;
  selected?: boolean;
  size?: ControlSize;
  title?: string;
  tone?: ChipTone;
}): ReactNode {
  const tooltips = useTooltips();
  const className = tooltips
    ? `${chipShape} ${controlPadding[size]} ${controlHoverBorder} ${
        selected === true ? selectedChip[tone] : restingChip
      }`
    : selected === true
      ? pageChip.selected
      : pageChip.resting;
  return (
    <button
      {...hooks}
      aria-expanded={ariaExpanded}
      aria-haspopup={ariaHasPopup}
      aria-label={ariaLabel}
      aria-pressed={selected}
      className={className}
      data-control={CONTROL.chip}
      onClick={onClick}
      ref={ref}
      type="button"
    >
      {tooltips ? (
        <TruncatedText title={title}>{children}</TruncatedText>
      ) : (
        <span className="min-w-0 [overflow-wrap:anywhere]">{children}</span>
      )}
      {removable ? <span aria-hidden="true">×</span> : null}
    </button>
  );
}
